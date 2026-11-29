package live

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
	"github.com/pjerra/forever-agent/internal/trials/gear"
	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

// Setup.go: one function per setup-check id (22 ids), returning the Python
// row {id, ok, value, evidence}. The bench rule holds: a row is ok ONLY when
// the server confirmed the state by a read-back; anything not read back is
// UNVERIFIED and an unverifiable REQUIRED row makes the trial INVALID (never
// PASS). Failed rows are retried once, then the repeat is INVALID.
// `config_read` has no Forever source: ok=false, the 20/50/70 defaults
// (non-fatal, as Python). A row that cannot be done on Forever yet (no item
// source: the blue bot kit, the equipment read) is SKIPPED/failed with the
// reason, and a trial whose required rows are SKIPPED is SKIPPED, not PASS.
// A missing server capability (`.tb role <own character>` answered
// `not-a-bot`) makes the trial SKIPPED with needs=<check> in RUN.json —
// never a FAIL.

// CheckIDs is the full setup-check vocabulary (22 ids, in run_setup order).
var CheckIDs = []string{
	"player_level", "player_talents", "player_stance", "player_visible", "player_forced_role",
	"player_gear", "player_no_shield",
	"bot_present", "bot_level", "bot_role", "bot_spec", "bot_items", "bot_mana",
	"grouped",
	"extra_bots_present", "extra_bots_role", "extra_bots_in_group", "extra_bots_no_shield",
	"mob_caster_casts", "mobs_ready", "cc_mark_set",
	"config_read",
}

// skippedTrial marks a trial the server cannot run: every repeat ends
// SKIPPED with needs=<check> in RUN.json, never a FAIL.
type skippedTrial struct {
	needs string
	why   string
}

func (e *skippedTrial) Error() string { return e.why }

// IsSkipped reports whether err is a *skippedTrial; needs is the check.
func IsSkipped(err error) (string, bool) {
	for e := err; e != nil; {
		if s, ok := e.(*skippedTrial); ok {
			return s.needs, true
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			return "", false
		}
		e = u.Unwrap()
	}
	return "", false
}

// LiveSetup is the A3 real setup: player + bot provisioning with
// read-backs. It implements Runner.Setup. The Situation field stays nil
// until A4 (runRepeat skips a nil situation the way it skips --dry's).
type LiveSetup struct {
	Client *Client
	Guard  *Guard
	Ledger *Ledger

	// Player is the slot character's name; Pool the D5 hire pool by class.
	Player string
	Pool   map[string][]string

	// Previous carries the hire names across repeats (reuse by name).
	Previous       string
	PreviousExtras []string

	// Timeout bounds one check; 0 means 20 s. EquipWait and EquipPoll bound
	// inventory/equipment read-backs after item provisioning (0 means 2 s / 100 ms).
	Timeout   time.Duration
	EquipWait time.Duration
	EquipPoll time.Duration

	// Server is the test server's name (the item grants' word);
	// GrantPath is the item grant file of the items the trial gives; empty
	// means GrantPathFor(server, player) under the state dir. Account is the
	// slot's game account and SessionPath the file of the sessions the bench
	// started: empty means the repeat's account and
	// SessionPathFor(server, player).
	Server      string
	GrantPath   string
	Account     string
	SessionPath string
	// PlayerGearPath is the bench's record of its own moves on the player's
	// equipment (playergear.go); empty means playerGearPath(server, player).
	PlayerGearPath string

	// TBRunner overrides the `.tb` transport (tests inject the scripted
	// fake); nil means the serve-backed runner over Client.
	TBRunner *TBRunner

	// Console is the optional server-console backend (the SOAP endpoint):
	// ConsoleCommands run before the client-side setup, so an instance or a
	// save can be prepared with no login. A configured command that fails
	// makes the setup invalid; a command without a backend is invalid too,
	// never silently skipped.
	Console         Console
	ConsoleCommands []string
}

// Console runs one console-capable server command with no client session
// (the SOAP endpoint's executeCommand). The live setup's Console is one.
type Console interface {
	Run(ctx context.Context, command string) (string, error)
}

// consoleRow runs the configured console setup commands and answers their
// setup row ({id, ok, value, evidence}). Nothing configured is no row.
func consoleRow(ctx context.Context, console Console, commands []string) map[string]any {
	if len(commands) == 0 {
		return nil
	}
	row := map[string]any{"id": "server_console", "ok": true, "value": []any{}, "evidence": ""}
	var out []any
	for _, command := range commands {
		if console == nil {
			row["ok"] = false
			row["evidence"] = "console command " + command + " is configured but no SOAP backend is (server's slip: forever.soap)"
			break
		}
		text, err := console.Run(ctx, command)
		if err != nil {
			row["ok"] = false
			row["evidence"] = "console command " + command + ": " + err.Error()
			break
		}
		out = append(out, map[string]any{"command": command, "text": strings.TrimSpace(text)})
	}
	row["value"] = out
	return row
}

// Run builds setup.json's doc: {ok, bot_name, extra_names, guids, checks,
// config}. Failed rows are retried once (except config_read); a hard
// transport error aborts the repeat.
func (s *LiveSetup) Run(ctx context.Context, r *Repeat) (map[string]any, error) {
	trial := r.Trial
	// The console backend's setup commands run first: an instance boss state or a
	// save is prepared before any character logs in. A failed (or backend-less)
	// console row already invalidates the repeat: return now, so no character is
	// provisioned and no later row runs behind a setup that did not happen.
	consoleCheck := consoleRow(ctx, s.Console, s.ConsoleCommands)
	if consoleCheck != nil && !boolOf(consoleCheck["ok"]) {
		return map[string]any{
			"ok": false, "invalid_reason": checkEvidence(consoleCheck),
			"bot_name": "", "extra_names": []any{},
			"guids":  map[string]any{"player": "", "bot": nil, "pet": nil, "mobs": []any{}, "marked": nil},
			"checks": []any{consoleCheck},
			"config": map[string]any{"critical": 20, "low": 50, "medium": 70, "ok": false, "source": "default"},
		}, nil
	}
	wanted := wantedChecks(trial)
	tb := tbcmd.NewClient(s.runnerOr(r))
	grants := s.GrantPath
	if grants == "" {
		grants = GrantPathFor(s.Server, s.playerOr(r))
	}
	r.GrantPath = grants
	r.SessionPath = s.sessionPathOf(r)
	player := s.playerOr(r)
	prov := &Provisioner{Client: s.clientOr(r), TB: tb, Guard: r.Guard, Ledger: s.ledgerOr(r),
		Player: player, Pool: s.Pool, Timeout: s.Timeout, Server: s.Server, GrantPath: grants,
		Account: s.accountOf(r), SessionPath: r.SessionPath, CharGUIDs: map[string]string{}, Trial: r.TrialID}
	// The hires are known to the repeat the moment they log in: a setup that
	// fails or is SKIPPED later still gets them logged out and cleared, and
	// the guid joins the registry as soon as the party roster proves it. The
	// master this login named is recorded with each one, so the teardown can
	// tell the session it started from a later login of the same character
	// even when the session record file is not at hand.
	prov.OnHire = func(name string) { r.BotName = name; r.noteHireBy(name, "", player) }
	prov.OnExtra = func(name string) {
		for _, have := range r.ExtraNames {
			if have == name {
				return
			}
		}
		r.ExtraNames = append(r.ExtraNames, name)
		r.noteHireBy(name, "", player)
	}
	prov.OnHireGUID = func(name, guid string) { r.noteHire(name, guid) }
	ps := &PlayerSetup{Client: s.clientOr(r), TB: tb, Guard: r.Guard, Ledger: s.ledgerOr(r),
		Player: s.playerOr(r), Timeout: s.Timeout}

	guids := map[string]any{"player": playerGUIDOf(r, s), "bot": nil, "pet": nil, "mobs": []any{}, "marked": nil}
	checks := []any{}
	// Player side first (level, talents, stance, visible, forced role). The
	// visibility read-back needs the hire's name, so it finalizes after
	// provisioning below; here the row stays (failed, retried once) to keep
	// its trial order.
	playerRows, err := ps.SetupPlayer(ctx, trial)
	if err != nil {
		return nil, err
	}
	for _, row := range playerRows {
		id := strOf(row["id"])
		if !wanted[id] && id != "player_visible" {
			continue
		}
		checks = append(checks, retryOnce(func() map[string]any { return row }))
	}
	if skip := skippedNeed(checks); skip != "" {
		return nil, &skippedTrial{needs: skip, why: skipEvidence(checks, skip)}
	}
	// The hire (provision retries nothing itself; the setup round retries
	// each failed row once below).
	botCtx, botRows, err := prov.Provision(ctx, trial, guids, s.Previous)
	if err != nil {
		return nil, err
	}
	s.Previous = botCtx.HireName
	rowByID := map[string]map[string]any{}
	for _, row := range botRows {
		rowByID[strOf(row["id"])] = row
	}
	for _, id := range []string{"bot_present", "bot_level", "bot_role", "bot_spec", "bot_items", "bot_mana", "grouped"} {
		if !wanted[id] {
			continue
		}
		row, ok := rowByID[id]
		if !ok {
			// Not provisioned (e.g. bot_mana on a rage trial is
			// written by ensureMana itself): never invent a row.
			continue
		}
		checks = append(checks, retryOnce(func() map[string]any { return row }))
	}
	if skip := skippedNeed(checks); skip != "" {
		return nil, &skippedTrial{needs: skip, why: skipEvidence(checks, skip)}
	}
	// Visibility proves after the hire exists: re-run the State read-back
	// against the provisioned bot whenever the trial wants the row. The
	// retry keeps the bench rule (the first ok row stands).
	if wanted["player_visible"] && botCtx.HireName != "" {
		final := func() map[string]any {
			row, err := ps.ensureVisibleFor(ctx, botCtx.HireName)
			if err != nil {
				return rowOf("player_visible", false, nil, "visibility read-back: "+err.Error())
			}
			return row
		}
		for i, c := range checks {
			if m, _ := c.(map[string]any); m != nil && strOf(m["id"]) == "player_visible" {
				checks[i] = retryOnce(final)
			}
		}
	}
	var extraNames []any
	if hasExtras(trial) {
		exCtx, exRows, err := prov.ProvisionExtras(ctx, trial, guids, s.PreviousExtras)
		if err != nil {
			return nil, err
		}
		s.PreviousExtras = exCtx.ExtraNames
		for _, n := range exCtx.ExtraNames {
			extraNames = append(extraNames, n)
		}
		for _, row := range exRows {
			if wanted[strOf(row["id"])] {
				checks = append(checks, retryOnce(func() map[string]any { return row }))
			}
		}
		_ = exCtx
	}
	// Player gear / off-hand rows (each retried once on failure).
	for _, row := range s.playerGearRows(ctx, r, trial, wanted) {
		checks = append(checks, row)
	}
	// Config: no Forever source — ok=false, defaults assumed (Python path).
	if wanted["config_read"] {
		checks = append(checks, rowOf("config_read", false, nil,
			"thresholds unreadable; rules use defaults 20/50/70 (assumed)"))
	}
	if consoleCheck != nil {
		checks = append(checks, consoleCheck)
	}
	ok := true
	invalid := ""
	for _, c := range checks {
		m, _ := c.(map[string]any)
		if m == nil || strOf(m["id"]) == "config_read" {
			continue
		}
		if !boolOf(m["ok"]) {
			ok = false
			if invalid == "" {
				invalid = checkEvidence(m)
			}
		}
	}
	doc := map[string]any{
		"ok": ok, "invalid_reason": invalid,
		"bot_name": botCtx.HireName, "extra_names": extraNames,
		"guids": guids, "checks": checks,
		"config": map[string]any{"critical": 20, "low": 50, "medium": 70, "ok": false, "source": "default"},
	}
	return doc, nil
}

func (s *LiveSetup) runnerOr(r *Repeat) *TBRunner {
	if s.TBRunner != nil {
		return s.TBRunner
	}
	return NewTBRunner(s.clientOr(r))
}

func (s *LiveSetup) clientOr(r *Repeat) *Client {
	if s.Client != nil {
		return s.Client
	}
	return r.Client
}

// accountOf is the slot's game account: the setup's own when set (tests),
// else the repeat's, which the run fills from the leased slot record.
func (s *LiveSetup) accountOf(r *Repeat) string {
	if s.Account != "" {
		return s.Account
	}
	if r != nil {
		return r.Account
	}
	return ""
}

// sessionPathOf is the bench-session file of this server and slot character,
// beside the item grants; the setup's own when set.
func (s *LiveSetup) sessionPathOf(r *Repeat) string {
	if s.SessionPath != "" {
		return s.SessionPath
	}
	return SessionPathFor(s.Server, s.playerOr(r))
}

func (s *LiveSetup) ledgerOr(r *Repeat) *Ledger {
	if s.Ledger != nil {
		return s.Ledger
	}
	return r.Ledger
}

func (s *LiveSetup) playerOr(r *Repeat) string {
	if s.Player != "" {
		return s.Player
	}
	if st, err := r.Client.StatusOf(context.Background()); err == nil && st.Character != "" {
		return st.Character
	}
	return "Acmd"
}

func playerGUIDOf(r *Repeat, s *LiveSetup) string {
	st, err := s.clientOr(r).StatusOf(context.Background())
	if err != nil {
		return ""
	}
	return normGUIDOf(st.GUID)
}

// wantedChecks is the trial's setup_checks set.
func wantedChecks(trial map[string]any) map[string]bool {
	out := map[string]bool{}
	if list, ok := trial["setup_checks"].([]any); ok {
		for _, e := range list {
			if s, ok := e.(string); ok {
				out[s] = true
			}
		}
		return out
	}
	// Decoded through pyjson: []any of strings.
	if list, ok := pyjson.List(trial["setup_checks"]); ok {
		for _, e := range list {
			out[pyjson.Str(e)] = true
		}
	}
	return out
}

// retryOnce runs fn up to twice (the Python _retry): the first ok row
// stands, else the second row stands (failed or not). A nil row is kept.
func retryOnce(fn func() map[string]any) map[string]any {
	out := fn()
	if out == nil || boolOf(out["ok"]) {
		return out
	}
	return fn()
}

// skippedNeed scans rows for a SKIPPED marker: a failed row whose evidence
// names needs=<check> (the TB-1 capability path).
func skippedNeed(checks []any) string {
	for _, c := range checks {
		m, _ := c.(map[string]any)
		if m == nil || boolOf(m["ok"]) {
			continue
		}
		if needs := skippedIn(strOf(m["evidence"])); needs != "" {
			return needs
		}
	}
	return ""
}

// skippedIn extracts needs=<check> from evidence.
func skippedIn(evidence string) string {
	const marker = "SKIPPED needs="
	i := strings.Index(evidence, marker)
	if i < 0 {
		return ""
	}
	rest := evidence[i+len(marker):]
	end := strings.IndexAny(rest, ": ;")
	if end < 0 {
		return rest
	}
	return rest[:end]
}

func skipEvidence(checks []any, needs string) string {
	for _, c := range checks {
		m, _ := c.(map[string]any)
		if m == nil || boolOf(m["ok"]) {
			continue
		}
		if skippedIn(strOf(m["evidence"])) == needs {
			return strOf(m["evidence"])
		}
	}
	return "SKIPPED needs=" + needs
}

func hasExtras(trial map[string]any) bool {
	if list, ok := trial["extra_bots"].([]any); ok {
		return len(list) > 0
	}
	if list, ok := pyjson.List(trial["extra_bots"]); ok {
		return len(list) > 0
	}
	return false
}

func (s *LiveSetup) timeoutVal() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	return 20 * time.Second
}

func (s *LiveSetup) equipWaitVal() time.Duration {
	if s.EquipWait > 0 {
		return s.EquipWait
	}
	return 2 * time.Second
}

func (s *LiveSetup) equipPollVal() time.Duration {
	if s.EquipPoll > 0 {
		return s.EquipPoll
	}
	return 100 * time.Millisecond
}

func (s *LiveSetup) guardOr(r *Repeat) *Guard {
	if r != nil && r.Guard != nil {
		return r.Guard
	}
	return s.Guard
}

// playerGearRows runs the player gear and off-hand rows in trial order,
// retrying each failed row once just like the rest of Run.
func (s *LiveSetup) playerGearRows(ctx context.Context, r *Repeat, trial map[string]any, wanted map[string]bool) []map[string]any {
	var out []map[string]any
	if wanted["player_gear"] {
		out = append(out, retryOnce(func() map[string]any { return s.ensurePlayerGearFor(ctx, r, trial, wanted["player_no_shield"]) }))
	}
	if wanted["player_no_shield"] {
		out = append(out, retryOnce(func() map[string]any { return s.playerNoShield(ctx, r) }))
	}
	return out
}

// ensurePlayerGear provisions the player's tier gear kit: the kit's
// proficiencies are learned, then every piece the snapshot does not prove worn
// is put on with the test kit's `.tb equip <item id>` (the module's own swap:
// it reads the slot back inside the server and answers result=equipped with
// the slot). The move is not confirmed through the client's equipment snapshot,
// because this client does not decode the core's equipment update: after its
// own move the snapshot can only guess, then mark the slot pending for the
// session (see playergear.go). The bench's own record of the pieces it put on
// stands in for a later trial, so a sweep does not put a second copy of every
// piece into the bags. A bag copy of a piece is removed before the equip, so
// the move never leaves a duplicate behind.
func (s *LiveSetup) ensurePlayerGear(ctx context.Context, r *Repeat, trial map[string]any) map[string]any {
	return s.ensurePlayerGearFor(ctx, r, trial, wantedChecks(trial)["player_no_shield"])
}

func (s *LiveSetup) playerGearPathOf(r *Repeat) string {
	if strings.TrimSpace(s.PlayerGearPath) != "" {
		return s.PlayerGearPath
	}
	return playerGearPath(s.Server, s.playerOr(r))
}

func (s *LiveSetup) ensurePlayerGearFor(ctx context.Context, r *Repeat, trial map[string]any, noShield bool) map[string]any {
	player, _ := trial["player"].(map[string]any)
	gearName, _ := player["gear"].(string)
	if player["gear"] == nil || gearName == "" {
		return rowOf("player_gear", true, nil, "no player gear requested")
	}
	if gearName != "tier" {
		return rowOf("player_gear", false, gearName, "unknown player gear kind "+gearName)
	}
	var kit []gear.Kit
	var kitLevel int64
	var why string
	if noShield {
		kit, kitLevel, why = gear.PickKitNoShield(player)
	} else {
		kit, kitLevel, why = gear.PickKit(player)
	}
	if len(kit) == 0 {
		return rowOf("player_gear", false, nil, why)
	}
	entries := make([]uint32, 0, len(kit))
	for _, item := range kit {
		entries = append(entries, uint32(item.Entry))
	}
	path := s.playerGearPathOf(r)
	st, serr := loadPlayerGear(path)
	if serr != nil {
		return rowOf("player_gear", false, entries, "UNVERIFIED: the bench's player-gear record cannot be read ("+serr.Error()+"); a move it already landed would be repeated")
	}
	cl := s.clientOr(r)
	_, eq, readWhy := s.awaitConfirmedRead(ctx, cl)
	if readWhy != "" {
		return rowOf("player_gear", false, entries, readWhy)
	}
	placements := kitPlacements(kit)
	guard := s.guardOr(r)
	self := playerGUIDOf(r, s)
	if self == "" && guard != nil {
		self = guard.PlayerGUID()
	}
	if guard == nil || self == "" {
		return rowOf("player_gear", false, entries, "UNVERIFIED: no GM guard or player guid for gear setup")
	}
	for _, sp := range gear.ProficiencySpells(kit) {
		gctx, gcancel := context.WithTimeout(ctx, s.timeoutVal())
		err := guard.Send(gctx, "learn", TargetSelf, self, fmt.Sprint(sp))
		gcancel()
		if err != nil {
			return rowOf("player_gear", false, entries, fmt.Sprintf(".learn proficiency %d: %s", sp, err.Error()))
		}
	}
	playerName := s.playerOr(r)
	tb := tbcmd.NewClient(s.runnerOr(r))
	st.Server, st.Player, st.Level = s.Server, playerName, kitLevel
	proved, recorded, equipped := 0, 0, 0
	for i := range placements {
		pl := &placements[i]
		if _, state, _ := pl.proof(eq); state == placementWorn {
			proved++
			continue
		}
		if st.worn(pl.item.Entry) {
			recorded++
			continue
		}
		if pl.slot < 0 {
			return rowOf("player_gear", false, entries,
				fmt.Sprintf("the kit piece %d names slot %q, which maps to no equipment slot", pl.item.Entry, pl.item.Slot))
		}
		entry := uint32(pl.item.Entry)
		// A copy of the piece in the bags would stay there beside the one the
		// equip creates, so any bag copy goes first. The character is the
		// bench's own; the only copies of a kit piece are the ones it gave.
		rctx, rcancel := context.WithTimeout(ctx, s.timeoutVal())
		rres, _, rerr := tb.RemoveItemByID(rctx, playerName, entry, 0)
		rcancel()
		s.ledgerOr(r).Add(map[string]any{"kind": "player_item_clear", "player": playerName,
			"item": pl.item.Name, "item_id": entry, "removed": rres.Removed, "error": errText(rerr)})
		if rerr != nil && !tbcmd.IsRefusal(rerr) {
			return rowOf("player_gear", false, entries, fmt.Sprintf("remove a bag copy of %d (%s): %s", entry, pl.item.Name, rerr.Error()))
		}
		ectx, ecancel := context.WithTimeout(ctx, s.timeoutVal())
		res, eerr := tb.Equip(ectx, playerName, entry, false)
		ecancel()
		s.ledgerOr(r).Add(map[string]any{"kind": "equip", "player": playerName, "item": entry,
			"slot": res.Slot, "result": res.Result, "why": res.Why, "error": errText(eerr)})
		if eerr != nil {
			return rowOf("player_gear", false, entries, fmt.Sprintf(".tb equip %d (%s): %s", entry, pl.item.Name, eerr.Error()))
		}
		if res.Result != "equipped" || !res.HasSlot {
			reason := res.Why
			if reason == "" {
				reason = res.Result
			}
			return rowOf("player_gear", false, entries,
				fmt.Sprintf(".tb equip %d (%s) refused: %s (%s)", entry, pl.item.Name, reason, pl.item.Slot))
		}
		if res.Slot != pl.slot {
			return rowOf("player_gear", false, entries,
				fmt.Sprintf(".tb equip %d (%s) answered slot %d, not the kit slot %d", entry, pl.item.Name, res.Slot, pl.slot))
		}
		st.addWorn(pl.item.Entry)
		if pl.slot == 15 && hasOffHandRow(eq) {
			// The core's own swap puts the off-hand piece into the bags when a
			// two-hand weapon takes the main hand: the slot is then empty, and
			// the client can no longer see it (its own move reads pending).
			st.OffHandEmpty = true
		}
		if werr := st.save(path); werr != nil {
			return rowOf("player_gear", false, entries,
				fmt.Sprintf("the equip of %d (%s) landed but the bench record cannot be written (%s): a later trial would repeat it", entry, pl.item.Name, werr.Error()))
		}
		equipped++
	}
	return rowOf("player_gear", true, entries, fmt.Sprintf(
		"tier kit (level %d): %d piece(s) proved worn by the login snapshot, %d already recorded from this bench's own move, %d equipped now by the module's own answer",
		kitLevel, proved, recorded, equipped))
}

// playerNoShield makes sure the player's off-hand slot (16 / off_hand) is
// empty, and proves it. A piece the login snapshot shows there is taken off by
// its own instance GUID with the test kit's `.tb unequip <character> guid
// <instance>` (the module checks at the moment of the move that the slot still
// holds that very instance) and must then appear in the bags. Once the slot is
// empty the client cannot prove it: this client does not decode the core's
// equipment update, so its own move leaves the slot pending for the session.
// The bench's own record of that move (OffHandEmpty in playergear.go) stands in
// for the missing read, and a later login whose snapshot shows an empty,
// un-pending slot wins over the record. Anything else fails closed.
func (s *LiveSetup) playerNoShield(ctx context.Context, r *Repeat) map[string]any {
	path := s.playerGearPathOf(r)
	st, serr := loadPlayerGear(path)
	if serr != nil {
		return rowOf("player_no_shield", false, "unreadable",
			"UNVERIFIED: the bench's player-gear record cannot be read ("+serr.Error()+")")
	}
	_, eq, why := s.awaitConfirmedRead(ctx, s.clientOr(r))
	if why != "" {
		return rowOf("player_no_shield", false, "unreadable", why)
	}
	var worn *EquipmentItem
	for i := range eq.Slots {
		if eq.Slots[i].Slot == 16 || eq.Slots[i].SlotName == "off_hand" {
			worn = &eq.Slots[i]
			break
		}
	}
	if worn != nil {
		desc := fmt.Sprintf("slot 16 (%s) holds item %d", worn.SlotName, worn.ItemEntry)
		if worn.Name != "" {
			desc += " (" + worn.Name + ")"
		}
		if worn.Unconfirmed {
			return rowOf("player_no_shield", false, worn.ItemEntry,
				desc+", an unconfirmed move the server has not confirmed: its instance cannot be named")
		}
		if strings.TrimSpace(worn.GUID) == "" {
			return rowOf("player_no_shield", false, worn.ItemEntry,
				desc+", and the row names no item instance, so it cannot be taken off by instance")
		}
		playerName := s.playerOr(r)
		tb := tbcmd.NewClient(s.runnerOr(r))
		uctx, ucancel := context.WithTimeout(ctx, s.timeoutVal())
		ures, _, uerr := tb.UnequipItemInstance(uctx, playerName, worn.GUID)
		ucancel()
		s.ledgerOr(r).Add(map[string]any{"kind": "unequip", "player": playerName, "item_id": worn.ItemEntry,
			"item_guid": worn.GUID, "result": ures.Result, "why": ures.Why, "error": errText(uerr)})
		if uerr != nil {
			return rowOf("player_no_shield", false, worn.ItemEntry,
				fmt.Sprintf("%s; .tb unequip %s guid %s refused: %s", desc, playerName, worn.GUID, uerr.Error()))
		}
		if !ures.Moved() {
			reason := ures.Why
			if reason == "" {
				reason = ures.Result
			}
			return rowOf("player_no_shield", false, worn.ItemEntry,
				fmt.Sprintf("%s; .tb unequip %s guid %s did not move it to the bags (%s)", desc, playerName, worn.GUID, reason))
		}
		// The module's answer is the server's word that the instance left its
		// slot; the bag row then proves where it went. A read that cannot show
		// it leaves the check unproven rather than guessed. The slot itself
		// now reads pending (the client's own move), which is why the module's
		// answer and this bag row are the proof, not the snapshot.
		inv2, ierr := s.clientOr(r).Inv(ctx)
		if ierr != nil {
			return rowOf("player_no_shield", false, "-", "UNVERIFIED: the slot was emptied but the bags cannot be read: "+ierr.Error())
		}
		if !inv2.Known || inv2.Stale {
			return rowOf("player_no_shield", false, "-", "UNVERIFIED: the slot was emptied but the inventory read is not usable ("+inv2.StaleReason+")")
		}
		if !hasItemInstance(inv2, worn.GUID) {
			return rowOf("player_no_shield", false, worn.ItemEntry,
				fmt.Sprintf("%s; .tb unequip answered unequipped but no bag row names instance %s", desc, worn.GUID))
		}
		st.Server, st.Player = s.Server, playerName
		st.OffHandEmpty = true
		st.dropWorn(int64(worn.ItemEntry))
		if serr := st.save(path); serr != nil {
			return rowOf("player_no_shield", false, "unreadable",
				"the slot was emptied but the bench record cannot be written ("+serr.Error()+")")
		}
		return rowOf("player_no_shield", true, "none",
			fmt.Sprintf("%s was taken off by its own instance and is in the bags; the bench record holds the empty slot", desc))
	}
	if eq.pending(16) {
		if st.OffHandEmpty {
			return rowOf("player_no_shield", true, "none",
				"the bench's own record says it took the off-hand piece off (the slot's empty view is its own move, which this client cannot confirm)")
		}
		return rowOf("player_no_shield", false, "unconfirmed",
			"UNVERIFIED: slot 16 (off_hand) has an unconfirmed item move and no bench record says this bench emptied it")
	}
	st.Server, st.Player = s.Server, s.playerOr(r)
	if !st.OffHandEmpty {
		st.OffHandEmpty = true
		if serr := st.save(path); serr != nil {
			return rowOf("player_no_shield", false, "unreadable",
				"the slot is empty but the bench record cannot be written ("+serr.Error()+")")
		}
	}
	return rowOf("player_no_shield", true, "none", "equipment read confirms off-hand slot 16 is empty")
}

// awaitConfirmedRead waits/polls for a transient inventory read gap (a
// snapshot the session does not have yet, one the server called stale) and
// retries once at the deadline, failing closed if the gap remains.
func (s *LiveSetup) awaitConfirmedRead(ctx context.Context, cl *Client) (InvSnapshot, EquipmentSnapshot, string) {
	deadline := time.Now().Add(s.equipWaitVal())
	for {
		tctx, cancel := context.WithTimeout(ctx, s.timeoutVal())
		inv, eq, why := readConfirmedEquipment(tctx, cl)
		cancel()
		if why == "" {
			return inv, eq, ""
		}
		if !time.Now().Before(deadline) {
			sleepCtx(ctx, s.equipPollVal())
			tctx, cancel := context.WithTimeout(ctx, s.timeoutVal())
			inv2, eq2, why2 := readConfirmedEquipment(tctx, cl)
			cancel()
			return inv2, eq2, why2
		}
		sleepCtx(ctx, s.equipPollVal())
	}
}

func kitSlotIndex(slot string) int {
	switch strings.ToLower(strings.TrimSpace(slot)) {
	case "head":
		return 0
	case "neck":
		return 1
	case "shoulder", "shoulders":
		return 2
	case "shirt", "body":
		return 3
	case "chest":
		return 4
	case "waist":
		return 5
	case "legs":
		return 6
	case "feet":
		return 7
	case "wrist", "wrists":
		return 8
	case "hands":
		return 9
	case "back":
		return 14
	case "main_hand", "mainhand", "twohand", "two_hand", "two-handed":
		return 15
	case "off_hand", "offhand", "shield":
		return 16
	case "ranged":
		return 17
	case "tabard":
		return 18
	default:
		return -1
	}
}

// readConfirmedEquipment reads the inventory and the equipment snapshot. The
// snapshot is read of its own (the server's update fields), and it says which
// of its rows are the client's guess (an own move the server has not
// confirmed) and which slots such a move touched: a reader that needs the
// server's word must refuse both (an unconfirmed row is a guess, and an empty
// pending slot may still hold an item). The inventory is used only to place a
// piece that is still in the bags, and hasPlacedConfirmedItem still requires
// that piece's own confirmation. An unknown inventory, or one the server
// called stale, has no slots to place a piece in and is the failure.
func readConfirmedEquipment(ctx context.Context, cl *Client) (InvSnapshot, EquipmentSnapshot, string) {
	inv, err := cl.Inv(ctx)
	if err != nil {
		return InvSnapshot{}, EquipmentSnapshot{}, "UNVERIFIED: no inv read: " + err.Error()
	}
	if !inv.Known {
		return inv, EquipmentSnapshot{}, "UNVERIFIED: inventory not known yet (own create not arrived)"
	}
	if inv.Stale {
		return inv, EquipmentSnapshot{}, "UNVERIFIED: inventory is stale (" + inv.StaleReason + ")"
	}
	eq, err := cl.Equipment(ctx)
	if err != nil {
		return inv, EquipmentSnapshot{}, "UNVERIFIED: no equipment read: " + err.Error()
	}
	return inv, eq, ""
}

// hasOffHandRow reports whether the equipment snapshot shows a piece in the
// off-hand slot (16 / off_hand).
func hasOffHandRow(eq EquipmentSnapshot) bool {
	for _, row := range eq.Slots {
		if row.Slot == 16 || row.SlotName == "off_hand" {
			return true
		}
	}
	return false
}

// hasItemInstance reports whether the inventory snapshot holds the item
// instance the guid names (any container: a bag row or a worn one).
func hasItemInstance(inv InvSnapshot, guid string) bool {
	want := canonGUID(guid)
	if want == "" {
		return false
	}
	for _, it := range inv.Items {
		if canonGUID(it.GUID) == want {
			return true
		}
	}
	return false
}

func countInvEntry(inv InvSnapshot, entry int32) int {
	n := 0
	for _, it := range inv.Items {
		if it.Entry == entry {
			n++
		}
	}
	return n
}

func hasPlacedConfirmedItem(inv InvSnapshot, entry int32) bool {
	for _, it := range inv.Items {
		if it.Entry == entry && it.Placed && !it.Unconfirmed {
			return true
		}
	}
	return false
}

// pending reports whether an unconfirmed own move touched one slot.
func (e EquipmentSnapshot) pending(slot int) bool {
	for _, s := range e.Pending {
		if s == slot {
			return true
		}
	}
	return false
}

// kitPlacement is one kit piece's proof: the slot it belongs in, and the
// item instance this run's equip named for it ("" while the piece is one the
// snapshot already shows worn).
type kitPlacement struct {
	item gear.Kit
	slot int
	guid string
}

// kitPlacements maps every kit piece to its equipment slot. A slot name the
// client has no index for is -1: no snapshot row can prove it.
func kitPlacements(kit []gear.Kit) []kitPlacement {
	out := make([]kitPlacement, 0, len(kit))
	for _, item := range kit {
		out = append(out, kitPlacement{item: item, slot: kitSlotIndex(item.Slot)})
	}
	return out
}

// placementState is how far one kit placement is proved by the snapshot.
type placementState int

const (
	// placementWorn: the snapshot proves the piece in its slot.
	placementWorn placementState = iota
	// placementMissing: the slot holds no such piece; the piece can be given
	// and moved into it.
	placementMissing
	// placementUnknown: the snapshot cannot see the slot's true state (a move
	// the server has not confirmed, or no slot to move into); no read can
	// prove the piece worn, and a move on top of a guess is no better.
	placementUnknown
)

// proof finds the snapshot row that proves one placement: the kit slot, a
// server-confirmed row (never an unconfirmed guess), an instance GUID, the
// piece's entry, and the instance this run placed when it placed one. A row
// that only shares the entry (an earlier copy, an older slot view) is not a
// proof of this move.
func (p kitPlacement) proof(eq EquipmentSnapshot) (EquipmentItem, placementState, string) {
	if p.slot < 0 {
		return EquipmentItem{}, placementUnknown,
			fmt.Sprintf("the kit piece %d names slot %q, which maps to no equipment slot", p.item.Entry, p.item.Slot)
	}
	slotName := p.item.Slot
	if eq.pending(p.slot) {
		return EquipmentItem{}, placementUnknown,
			fmt.Sprintf("slot %d (%s) has an unconfirmed equipment move, so the snapshot cannot confirm it", p.slot, slotName)
	}
	for _, row := range eq.Slots {
		if row.Slot != p.slot {
			continue
		}
		if row.Unconfirmed {
			return EquipmentItem{}, placementUnknown, fmt.Sprintf("slot %d (%s) shows an unconfirmed item move (guid %s): the snapshot cannot confirm it",
				p.slot, slotName, row.GUID)
		}
		if row.ItemEntry != int32(p.item.Entry) {
			return EquipmentItem{}, placementMissing, fmt.Sprintf("slot %d (%s) holds item %d, not the kit piece %d",
				p.slot, slotName, row.ItemEntry, p.item.Entry)
		}
		if strings.TrimSpace(row.GUID) == "" {
			return EquipmentItem{}, placementUnknown,
				fmt.Sprintf("slot %d (%s) names no item instance GUID, so the worn copy is unknown", p.slot, slotName)
		}
		if p.guid != "" && normGUIDOf(row.GUID) != normGUIDOf(p.guid) {
			return EquipmentItem{}, placementUnknown, fmt.Sprintf("slot %d (%s) holds instance %s, not the instance %s this run placed",
				p.slot, slotName, row.GUID, p.guid)
		}
		return row, placementWorn, ""
	}
	return EquipmentItem{}, placementMissing, fmt.Sprintf("slot %d (%s) holds no item", p.slot, slotName)
}

// missingPlacements lists the reasons the snapshot does not prove the
// placements (a worn piece is no reason).
func missingPlacements(placements []kitPlacement, eq EquipmentSnapshot) []string {
	var missing []string
	for _, p := range placements {
		if _, state, why := p.proof(eq); state != placementWorn {
			missing = append(missing, why)
		}
	}
	return missing
}

// TrialNeeds extracts the SKIPPED needs of a setup doc ("" when none).
func TrialNeeds(setup map[string]any) string {
	list, _ := setup["checks"].([]any)
	rows := list
	if rows == nil {
		if l, ok := pyjson.List(setup["checks"]); ok {
			rows = l
		}
	}
	for _, c := range rows {
		m, _ := c.(map[string]any)
		if m == nil {
			continue
		}
		if needs := skippedIn(strOf(m["evidence"])); needs != "" {
			return needs
		}
	}
	return ""
}
