package live

import (
	"context"
	"errors"
	"fmt"
	"sort"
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

// CheckIDs is the full setup-check vocabulary (23 ids, in run_setup order).
// player_state is the pre-setup readiness row of the player (alive and out of
// combat); it always runs before the trial's own checks.
var CheckIDs = []string{
	"player_state",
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

	// CombatWait bounds the wait for a bench character to leave combat before
	// its equipment is touched (0 means 20 s); CombatPoll is one read interval
	// (0 means 1 s). A character still in combat at the deadline makes the
	// trial INVALID with the reason, never an equip the core refuses.
	CombatWait time.Duration
	CombatPoll time.Duration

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
	// A journal the caller pinned is this run's one file. Otherwise the
	// journal is keyed by the character the items are on (GrantPathFor), so a
	// pool bot shared by the server's slot players carries its records where
	// any player's next run start can see them (items.go, rule 3).
	grants := s.GrantPath
	perCharacter := grants == ""
	r.GrantPath = grants
	r.GrantPerCharacter = perCharacter
	player := s.playerOr(r)
	r.Player = player
	if strings.TrimSpace(s.SessionPath) != "" {
		r.SessionPath = s.SessionPath
	} else {
		r.SessionPath = SessionPathFor(s.Server, player)
	}
	if reason, blocked := r.Blocked.Reason(player); blocked {
		return nil, &skippedTrial{needs: "bot_items",
			why: "character " + player + " is blocked by an earlier trial's teardown: " + reason + "; the trial does not start"}
	}
	prov := &Provisioner{Client: s.clientOr(r), TB: tb, Guard: r.Guard, Ledger: s.ledgerOr(r),
		Player: player, Pool: s.Pool, Timeout: s.Timeout, CombatWait: s.CombatWait, CombatPoll: s.CombatPoll,
		Server: s.Server, GrantPath: grants, GrantPerCharacter: perCharacter,
		Account: s.accountOf(r), SessionPath: r.SessionPath, CharGUIDs: map[string]string{}, Trial: r.TrialID, Repeat: r.Index,
		Baseline: r.RunBaseline, OnBench: r.OnBench, Run: r.Run, Blocked: r.Blocked,
		SweepStart: r.SweepStart, GearBefore: r.GearBefore}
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
		Player: player, Timeout: s.Timeout}

	guids := map[string]any{"player": "", "bot": nil, "pet": nil, "mobs": []any{}, "marked": nil}
	checks := []any{}
	// The character the previous trial left dead or fighting is made ready
	// before any setup step: a corpse refuses the stance cast (the AFTER-8
	// rows "cast refused (caster dead)"/"target gone" were this death) and
	// every equip, and a fighting character refuses armor and shields
	// (EQUIP_ERR_NOT_IN_COMBAT). A player still dead or in combat after the
	// bounded wait is the trial's INVALID reason, and nothing is provisioned.
	if row := s.ensurePlayerReady(ctx, r); row != nil {
		checks = append(checks, row)
		if !rowOK(row) {
			return map[string]any{
				"ok": false, "invalid_reason": rowEvidence(row),
				"bot_name": "", "extra_names": []any{},
				"guids":  guids,
				"checks": checks,
				"config": map[string]any{"critical": 20, "low": 50, "medium": 70, "ok": false, "source": "default"},
			}, nil
		}
	}
	guids["player"] = playerGUIDOf(r, s)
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
		row, ok := rowByID[id]
		if !ok {
			// Not provisioned (e.g. bot_mana on a rage trial is
			// written by ensureMana itself): never invent a row.
			continue
		}
		if !wanted[id] {
			// A failed presence row is never dropped, the rule the extras'
			// rows follow: a hire the bench could not prove (a dead character
			// at the sweep start whose revive failed) must end the setup
			// INVALID even when the trial's setup_checks omits bot_present,
			// never leave a setup that passes and fights on it.
			if id != "bot_present" || rowOK(row) {
				continue
			}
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
	// skipped keeps the rows read so far in the setup document a SKIPPED
	// trial records: the runner persists this partial document (with the
	// skip reason) instead of an empty one, so the evidence that named the
	// gap — and the other extras' rows — survive in setup.json.
	skipped := func() map[string]any {
		return map[string]any{
			"ok": false, "invalid_reason": "",
			"bot_name": botCtx.HireName, "extra_names": extraNames,
			"guids": guids, "checks": checks,
			"config": map[string]any{"critical": 20, "low": 50, "medium": 70, "ok": false, "source": "default"},
		}
	}
	if hasExtras(trial) {
		exCtx, exRows, err := prov.ProvisionExtras(ctx, trial, guids, s.PreviousExtras)
		if err != nil {
			return nil, err
		}
		s.PreviousExtras = exCtx.ExtraNames
		for _, n := range exCtx.ExtraNames {
			extraNames = append(extraNames, n)
		}
		// Every row the provisioning wrote (present, role, in_group) joins
		// the document, listed or not: a failed or SKIPPED one can never be
		// dropped and let the repeat score on an extra the bench could not
		// put in place or configure.
		extraChecks := make([]any, 0, len(exRows))
		for _, row := range exRows {
			extraChecks = append(extraChecks, retryOnce(func() map[string]any { return row }))
		}
		checks = append(checks, extraChecks...)
		// A blocking item SKIP the extras found (an unproven baseline, a
		// refused item step) ends the trial whatever setup_checks lists:
		// the row is not the only carrier, so an unlisted extra_bots_present
		// cannot drop it and let the trial score on an inventory the bench
		// cannot account for. The benign missing-overlay-kit SKIP leaves
		// Skip nil and the hire present.
		if skip := exCtx.Skip; skip != nil && !exCtx.PlainFail {
			return skipped(), &skippedTrial{needs: skip.Needs, why: skip.Why}
		}
		// One gate over all the extras' rows, the main-bot setup's shape
		// (skippedNeed above): a row naming a SKIPPED need ends the trial
		// SKIPPED with it, whatever setup_checks lists. Any ordinary failure
		// among the rows is the verdict instead (INVALID, never SKIPPED), so
		// a skip cannot hide a missing, unowned or ungrouped extra, or a
		// role or talent step that failed for a reason the server did not
		// name as a gap: the provisioning reports that per step
		// (BotContext.PlainFail), never by re-reading the aggregate rows'
		// evidence.
		if !exCtx.PlainFail {
			if skip := skippedNeed(extraChecks); skip != "" {
				return skipped(), &skippedTrial{needs: skip, why: skipEvidence(extraChecks, skip)}
			}
		}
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
	ok, invalid := setupVerdict(checks)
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
	if st, err, _ := statusReadWithRetry(context.Background(), r.Client); err == nil && st.Character != "" {
		return st.Character
	}
	return "Acmd"
}

func playerGUIDOf(r *Repeat, s *LiveSetup) string {
	st, err, _ := statusReadWithRetry(context.Background(), s.clientOr(r))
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

// setupVerdict folds the setup rows into the document's ok flag and its
// invalid_reason. The first ordinary failure is the reason: a row that only
// names a capability SKIP never supplies it while an ordinary failure exists,
// because the extras' aggregate rows name both a SKIP and an ordinary failure
// and the failure is the verdict (the trial is INVALID, never SKIPPED, then).
func setupVerdict(checks []any) (bool, string) {
	ok := true
	invalid, plain := "", ""
	for _, c := range checks {
		m, _ := c.(map[string]any)
		if m == nil || strOf(m["id"]) == "config_read" {
			continue
		}
		if boolOf(m["ok"]) {
			continue
		}
		ok = false
		if invalid == "" {
			invalid = checkEvidence(m)
		}
		if plain == "" && skippedIn(strOf(m["evidence"])) == "" {
			plain = checkEvidence(m)
		}
	}
	if plain != "" {
		invalid = plain
	}
	return ok, invalid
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

func (s *LiveSetup) combatWaitVal() time.Duration {
	if s.CombatWait > 0 {
		return s.CombatWait
	}
	return 20 * time.Second
}

func (s *LiveSetup) combatPollVal() time.Duration {
	if s.CombatPoll > 0 {
		return s.CombatPoll
	}
	return time.Second
}

const (
	statusReadTimeoutReason = "status read timed out"
	statusSetupAttempts     = 2
	playerDeadSetupReason   = "player dead at setup"
	playerReviveDefaultWait = 6 * time.Second
)

func (s *LiveSetup) reviveWaitVal() time.Duration {
	if s.CombatWait > 0 {
		return s.CombatWait
	}
	return playerReviveDefaultWait
}

// reviveDeadPlayer sends `.revive` for the session's own dead character and
// waits within a short cap until alive, returning a failure reason if the
// guard refuses or the character stays dead or unreadable.
func (s *LiveSetup) reviveDeadPlayer(ctx context.Context, r *Repeat, cl *Client, guid string) string {
	g := s.guardOr(r)
	if g == nil {
		return "no GM guard is wired, so .revive cannot be sent"
	}
	if serr := g.Send(ctx, "revive", TargetSelf, guid); serr != nil {
		return ".revive: " + serr.Error()
	}
	return s.waitPlayerAlive(ctx, cl)
}

// ensurePlayerAlive checks if the player is dead before gear steps; if dead,
// it sends `.revive` and waits within a short cap until alive, returning
// playerDeadSetupReason if the death persists or the error cause otherwise.
func (s *LiveSetup) ensurePlayerAlive(ctx context.Context, r *Repeat) string {
	cl := s.clientOr(r)
	st, err, _ := statusReadWithRetry(ctx, cl)
	if err != nil || !st.Dead {
		return ""
	}
	return s.reviveDeadPlayer(ctx, r, cl, st.GUID)
}

// isStatusTimeout reports whether err from StatusOf is a call timeout or
// aborted call while the parent context is still live.
func isStatusTimeout(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if CallAborted(err) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "timed out") || strings.Contains(low, "timeout")
}

// statusReadWithRetry reads StatusOf up to statusSetupAttempts times on a
// fresh call when a read times out. timedOut is true when the last failure was
// a timeout.
func statusReadWithRetry(ctx context.Context, cl *Client) (Status, error, bool) {
	return statusReadWithRetryUntil(ctx, cl, time.Time{})
}

// statusReadWithRetryUntil reads StatusOf up to statusSetupAttempts times,
// bounding each read by deadline (when non-zero) and never starting a second
// try once deadline has passed.
func statusReadWithRetryUntil(ctx context.Context, cl *Client, deadline time.Time) (Status, error, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	var lastErr error
	timedOut := false
	for attempt := 0; attempt < statusSetupAttempts; attempt++ {
		if ctx.Err() != nil {
			if lastErr != nil {
				return Status{}, lastErr, timedOut
			}
			return Status{}, ctx.Err(), false
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			if lastErr != nil {
				return Status{}, lastErr, timedOut
			}
			return Status{}, context.DeadlineExceeded, true
		}
		readCtx := ctx
		var cancel context.CancelFunc
		if !deadline.IsZero() {
			readCtx, cancel = context.WithDeadline(ctx, deadline)
		}
		st, err := cl.StatusOf(readCtx)
		if cancel != nil {
			cancel()
		}
		if err == nil {
			return st, nil, false
		}
		lastErr = err
		timedOut = isStatusTimeout(ctx, err)
		if !timedOut {
			return Status{}, err, false
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return Status{}, lastErr, timedOut
		}
	}
	return Status{}, lastErr, timedOut
}

func sleepPoll(ctx context.Context, poll time.Duration, deadline time.Time) {
	if poll <= 0 {
		return
	}
	if !deadline.IsZero() {
		rem := time.Until(deadline)
		if rem <= 0 {
			return
		}
		if rem < poll {
			poll = rem
		}
	}
	sleepCtx(ctx, poll)
}

func deadOrStatusReason(err error, timedOut bool) string {
	if err == nil {
		return playerDeadSetupReason
	}
	if timedOut {
		return statusReadTimeoutReason
	}
	return "UNVERIFIED: the player's status cannot be read: " + err.Error()
}

// ensurePlayerReady revives the slot character when a dead read names it (the
// GM's own `.revive`: with no name it raises the sender, cs_misc.cpp
// HandleReviveCommand) and waits until it is out of combat. A nil row means
// it was already alive and free; a failed row is the trial's INVALID reason
// and nothing behind it may be provisioned. A dead player is proven alive by
// a fresh status read, never by the command's answer alone. Only the status'
// dead flag is death: a live character at 1 health is alive, and `.revive`
// does not raise a live character's health.
func (s *LiveSetup) ensurePlayerReady(ctx context.Context, r *Repeat) map[string]any {
	cl := s.clientOr(r)
	st, err, timedOut := statusReadWithRetry(ctx, cl)
	if err != nil {
		if timedOut {
			return rowOf("player_state", false, "unreadable", statusReadTimeoutReason)
		}
		return rowOf("player_state", false, "unreadable", "UNVERIFIED: the player's status cannot be read: "+err.Error())
	}
	name := st.Character
	if name == "" {
		name = s.playerOr(r)
	}
	if st.Dead {
		if why := s.reviveDeadPlayer(ctx, r, cl, st.GUID); why != "" {
			return rowOf("player_state", false, "dead", why)
		}
	}
	if why := s.waitOwnCombat(ctx, cl, s.guardOr(r)); why != "" {
		return rowOf("player_state", false, "in_combat", why)
	}
	return rowOf("player_state", true, "alive", name+" is alive and out of combat")
}

// waitPlayerAlive polls the player's own status until it is alive.
func (s *LiveSetup) waitPlayerAlive(ctx context.Context, cl *Client) string {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(s.reviveWaitVal())
	var last Status
	known := false
	for {
		st, err, timedOut := statusReadWithRetryUntil(ctx, cl, deadline)
		if err == nil {
			last, known = st, true
			if !st.Dead {
				return ""
			}
		}
		if cerr := ctx.Err(); cerr != nil {
			return "the revive cannot be proved: " + cerr.Error()
		}
		if !time.Now().Before(deadline) {
			// A read the deadline cut cannot undo the death the last answer
			// proved: after the cap that is the persistent death, not a
			// timeout.
			if known && last.Dead && timedOut {
				return playerDeadSetupReason
			}
			return deadOrStatusReason(err, timedOut)
		}
		sleepPoll(ctx, s.combatPollVal(), deadline)
		if cerr := ctx.Err(); cerr != nil {
			return "the revive cannot be proved: " + cerr.Error()
		}
		if !time.Now().Before(deadline) {
			if known && last.Dead && timedOut {
				return playerDeadSetupReason
			}
			return deadOrStatusReason(err, timedOut)
		}
	}
}

// waitOwnCombat waits (bounded) until the player's own status reads out of
// combat. The core refuses an armor or shield change in a fight
// (EQUIP_ERR_NOT_IN_COMBAT), so a waiting character is never equipped; a
// status read that fails is UNVERIFIED, never a pass. A fight that outlasts
// the wait gets one `.combatstop` through the guard (endOwnCombat) and a fresh
// status read before the wait fails.
func (s *LiveSetup) waitOwnCombat(ctx context.Context, cl *Client, g *Guard) string {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(s.combatWaitVal())
	var last Status
	known := false
	causesRemoved := false
	endFight := func(st Status) string {
		name := st.Character
		if name == "" {
			name = "the player"
		}
		if why := endOwnFight(ctx, cl, g, st, s.combatWaitVal(), s.combatPollVal()); why != "" {
			return name + " is still in combat after " + s.combatWaitVal().String() + " and .combatstop did not end it (" + why + "); nothing is equipped while a bench character fights"
		}
		return ""
	}
	for {
		st, err, timedOut := statusReadWithRetryUntil(ctx, cl, deadline)
		if err != nil {
			// The loop's own deadline cuts the read: a fight the last read
			// proved is still the reason the wait failed, so it is ended and
			// named instead of being reported as a status timeout.
			if known && last.InCombat && ctx.Err() == nil && !time.Now().Before(deadline) {
				return endFight(last)
			}
			if timedOut {
				return statusReadTimeoutReason
			}
			return "UNVERIFIED: the player's status cannot be read: " + err.Error()
		}
		last, known = st, true
		if !st.InCombat {
			return ""
		}
		if !causesRemoved {
			// The first read in combat removes what keeps the fight on, not
			// only waits for it (fightcause.go). The status read above is that
			// pass's own row: it is never read a second time.
			causesRemoved = true
			removeFightCausesWith(ctx, cl, g, &st)
		}
		if !time.Now().Before(deadline) {
			return endFight(st)
		}
		sleepPoll(ctx, s.combatPollVal(), deadline)
		if cerr := ctx.Err(); cerr != nil {
			return "UNVERIFIED: the player's status cannot be read: " + cerr.Error()
		}
		if !time.Now().Before(deadline) {
			return endFight(st)
		}
	}
}

// endOwnFight ends the session's own character's fight the GM way the bench
// allows: `.combatstop <name>` through the guard (TargetSelf, CombatStop on
// that one player), proved by a fresh status read within wait. "" means the
// status reads out of combat afterwards. The player's gear steps use it too
// (playerGearIO.leaveCombat).
func endOwnFight(ctx context.Context, cl *Client, g *Guard, st Status, wait, poll time.Duration) string {
	if ctx == nil {
		ctx = context.Background()
	}
	if g == nil {
		return "no GM guard is wired, so .combatstop cannot be sent"
	}
	if st.GUID == "" || st.Character == "" {
		return "the character's guid or name is not readable"
	}
	// The fight ends by removing its cause first: every creature that keeps it
	// on is killed (fightcause.go), then `.combatstop`, then the wait. The
	// status read that named the fight is the cheap check: a calm status costs
	// no kill pass, and the pass uses that same row instead of reading `status`
	// again (a blocked status port can never hold this step).
	var res fightCauseResult
	if st.InCombat {
		res = removeFightCausesWith(ctx, cl, g, &st)
	}
	if err := g.Send(ctx, "combatstop", TargetSelf, st.GUID, st.Character); err != nil {
		return ".combatstop " + st.Character + ": " + err.Error()
	}
	deadline := time.Now().Add(wait)
	for {
		after, err, timedOut := statusReadWithRetryUntil(ctx, cl, deadline)
		if err != nil {
			if timedOut {
				return statusReadTimeoutReason
			}
			return "the status cannot be read after .combatstop: " + err.Error()
		}
		if !after.InCombat {
			return ""
		}
		if !time.Now().Before(deadline) {
			return "still in combat after .combatstop" + stillAttackingWith(ctx, cl, g, res, &st)
		}
		sleepPoll(ctx, poll, deadline)
		if cerr := ctx.Err(); cerr != nil {
			return "the status cannot be read after .combatstop: " + cerr.Error()
		}
		if !time.Now().Before(deadline) {
			return "still in combat after .combatstop" + stillAttackingWith(ctx, cl, g, res, &st)
		}
	}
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
	if !wanted["player_gear"] && !wanted["player_no_shield"] {
		return out
	}
	// The player may enter a fight while the hire is provisioned (a leftover
	// mob, a pet): the core refuses an armor or shield change then
	// (EQUIP_ERR_NOT_IN_COMBAT), so the gear rows wait the fight out first.
	// The failed wait is the gear rows' own failure: the readiness row
	// (`player_state`) is the pre-setup check's and is never appended twice.
	if why := s.ensurePlayerAlive(ctx, r); why != "" {
		if wanted["player_gear"] {
			out = append(out, rowOf("player_gear", false, nil, why))
		}
		if wanted["player_no_shield"] {
			out = append(out, rowOf("player_no_shield", false, nil, why))
		}
		return out
	}
	if why := s.waitOwnCombat(ctx, s.clientOr(r), s.guardOr(r)); why != "" {
		if wanted["player_gear"] {
			out = append(out, rowOf("player_gear", false, nil, why))
		}
		if wanted["player_no_shield"] {
			out = append(out, rowOf("player_no_shield", false, nil, why))
		}
		return out
	}
	if wanted["player_gear"] {
		out = append(out, retryOnce(func() map[string]any { return s.ensurePlayerGearFor(ctx, r, trial, wanted["player_no_shield"]) }))
	}
	if wanted["player_no_shield"] {
		out = append(out, retryOnce(func() map[string]any { return s.playerNoShield(ctx, r) }))
	}
	return out
}

// ensurePlayerGear provisions the player's tier gear kit: the kit's
// proficiencies are learned, then every piece the module's own gear read does
// not show in its slot is put on from a bag instance through the serve's
// equip, and the module's read-only `.tb gear <character> show` proves the
// slot afterwards (see playergear.go). The client's equipment snapshot is
// never the proof: this client does not decode the core's equipment update, so
// after any move the snapshot keeps its old rows and marks only its own move
// pending. Every move is recorded with what it takes to undo it, and the
// trial teardown puts the player's own gear back and removes only the copies
// this bench gave. A piece the character already carries is worn as it is and
// never deleted; a give happens only at a zero baseline.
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
	if r != nil {
		r.PlayerGearPath = path
	}
	st, serr := loadPlayerGear(path)
	if serr != nil {
		return rowOf("player_gear", false, entries, "UNVERIFIED: the bench's player-gear record cannot be read ("+serr.Error()+"); a move it already landed would be repeated")
	}
	_, eq, readWhy := s.awaitConfirmedRead(ctx, s.clientOr(r))
	if readWhy != "" {
		return rowOf("player_gear", false, entries, readWhy)
	}
	playerName := s.playerOr(r)
	st.Server, st.Player, st.Level = s.Server, playerName, kitLevel
	// The login snapshot names the worn instances until the bench's own first
	// move; it is kept for the slots the record does not already know.
	st.seedKnown(eq)
	if err := st.save(path); err != nil {
		return rowOf("player_gear", false, entries, "UNVERIFIED: the bench's player-gear record cannot be written ("+err.Error()+")")
	}
	io := s.playerGearIOOf(r, playerName)
	if why := s.beginPlayerGear(ctx, r, io, path, &st, eq); why != "" {
		return rowOf("player_gear", false, entries, why)
	}
	wornPieces, gerr := io.wornPieces(ctx)
	if gerr != nil {
		return rowOf("player_gear", false, entries, "UNVERIFIED: "+gerr.Error())
	}
	worn := wornEntries(wornPieces)
	placements := kitPlacements(kit)
	guard := s.guardOr(r)
	self := playerGUIDOf(r, s)
	if self == "" && guard != nil {
		self = guard.PlayerGUID()
	}
	for _, sp := range gear.ProficiencySpells(kit) {
		if guard == nil || self == "" {
			return rowOf("player_gear", false, entries, "UNVERIFIED: no GM guard or player guid for the kit's proficiencies")
		}
		gctx, gcancel := context.WithTimeout(ctx, s.timeoutVal())
		err := guard.Send(gctx, "learn", TargetSelf, self, fmt.Sprint(sp))
		gcancel()
		if err != nil {
			return rowOf("player_gear", false, entries, fmt.Sprintf(".learn proficiency %d: %s", sp, err.Error()))
		}
	}
	proved, equipped, given := 0, 0, 0
	for i := range placements {
		pl := &placements[i]
		if pl.slot < 0 {
			return rowOf("player_gear", false, entries,
				fmt.Sprintf("the kit piece %d names slot %q, which maps to no equipment slot", pl.item.Entry, pl.item.Slot))
		}
		entry := pl.item.Entry
		if worn[pl.slot] == entry {
			// The server's own read has the kit piece in its slot.
			proved++
			continue
		}
		// Whatever the slot holds now is not this kit piece: it is the
		// player's own piece, or an older trial's leftover. It must go to the
		// bags by its own instance (so the teardown can put it back), never by
		// entry and never destroyed.
		var orig playerGearPiece
		if cur := worn[pl.slot]; cur != 0 {
			// The server's own read names the instance in the slot; the
			// bench's record is only the fallback for a module that does not.
			o, ok := wornPieces[pl.slot]
			if !ok || o.GUID == "" {
				o, ok = s.pieceForSlot(st, pl.slot, cur, "", eq)
			}
			if !ok {
				return rowOf("player_gear", false, entries, fmt.Sprintf(
					"UNVERIFIED: the module reads item %d in slot %d (%s), but no read names its instance, so the bench cannot take it off and put it back",
					cur, pl.slot, pl.item.Slot))
			}
			orig = o
		}
		// The kit piece is given into the bags, whatever the slot holds: the
		// GM's `.additem` (cs_misc.cpp HandleAddItemCommand) stores through
		// CanStoreNewItem and StoreNewItem and never equips, so the inventory
		// names the instance and the bench wears exactly it with the serve's
		// equip. An empty slot is therefore as safe as a taken one; the old
		// fail-closed rule assumed the give would put the piece on the body.
		piece, needGive, why := s.bagPieceForKit(ctx, io, st, entry, pl.slot)
		if why != "" {
			return rowOf("player_gear", false, entries, why)
		}
		// A first attempt's give whose answer was lost (a timeout, an
		// unreadable placement) left its record without an instance. The
		// retry either finds the copy in the bags — then that instance is
		// pinned on the same record, so the teardown can remove it — or gives
		// again on the same record, never a second phantom move.
		givenIdx, retried := st.givenMove(pl.slot, entry)
		if needGive && !retried {
			// The give's record goes down BEFORE the send: if this run dies
			// after the item is in the bags, its units can still be removed.
			st.addMove(playerGearMove{Slot: pl.slot, Entry: entry, Kind: "given", Units: 1, Baseline: 0})
			givenIdx = len(st.Moves) - 1
			if err := st.save(path); err != nil {
				return rowOf("player_gear", false, entries,
					"the give's record cannot be written ("+err.Error()+"); nothing was given")
			}
		}
		if !needGive && retried && strings.TrimSpace(piece.GUID) != "" {
			st.Moves[givenIdx].GUID = instanceKey(piece.GUID)
			if err := st.save(path); err != nil {
				return rowOf("player_gear", false, entries,
					"item "+fmt.Sprint(entry)+" is in the bags but the bench record cannot be written ("+err.Error()+")")
			}
		}
		if needGive {
			io.Reason = fmt.Sprintf("player_gear: give the kit's %s at a zero baseline", pl.item.Name)
			guid, gerr := io.give(ctx, guard, self, entry)
			if gerr != nil {
				// The record stays without an instance: if the give landed,
				// the retry pins it; if it did not, the teardown fails closed
				// on the unit it cannot name.
				return rowOf("player_gear", false, entries, fmt.Sprintf("give item %d (%s): %s", entry, pl.item.Name, gerr.Error()))
			}
			st.Moves[givenIdx].GUID = guid
			if err := st.save(path); err != nil {
				return rowOf("player_gear", false, entries,
					"item "+fmt.Sprint(entry)+" is in the bags but the bench record cannot be written ("+err.Error()+")")
			}
			piece = playerGearPiece{Slot: pl.slot, Entry: entry, GUID: guid}
			given++
		}
		// Empty the slot by its own instance. The move is on the record
		// BEFORE it is sent: a lost proof after the module took the piece off
		// must not leave the player's own piece unjournaled.
		if orig.Entry != 0 {
			mv := playerGearMove{Slot: pl.slot, Entry: orig.Entry, GUID: orig.GUID, Kind: "unequipped"}
			if !st.hasMove(mv) {
				st.addMove(mv)
				if err := st.save(path); err != nil {
					return rowOf("player_gear", false, entries,
						"the move that frees slot "+fmt.Sprint(pl.slot)+" cannot be recorded ("+err.Error()+"); nothing was moved")
				}
			}
			io.Reason = fmt.Sprintf("player_gear: free slot %d for the kit's %s", pl.slot, pl.item.Name)
			moved, uwhy, landing, uerr := io.unequip(ctx, orig)
			// The module named where the server put the piece; keep it for the
			// teardown before any later read can fail (nil is a no-op).
			io.recordLanding(orig.GUID, pl.slot, landing)
			if uerr != nil {
				if errors.Is(uerr, errPlayerDeadAtSetup) || isPlayerDeadErr(uerr) {
					return rowOf("player_gear", false, entries, playerDeadSetupReason)
				}
				return rowOf("player_gear", false, entries, fmt.Sprintf("take item %d off slot %d: %s (the move is recorded for the teardown)", orig.Entry, pl.slot, uerr.Error()))
			}
			if !moved {
				if st.dropMove(mv) {
					_ = st.save(path)
				}
				st.setKnown(orig)
				return rowOf("player_gear", false, entries, fmt.Sprintf(
					"the module reads item %d in slot %d but did not take the recorded instance %s off (%s)",
					orig.Entry, pl.slot, orig.GUID, uwhy))
			}
			st.clearKnown(pl.slot)
			if err := st.save(path); err != nil {
				return rowOf("player_gear", false, entries,
					"the slot was emptied but the bench record cannot be written ("+err.Error()+"); a later run could not put the piece back")
			}
			if wornPieces, gerr = io.wornPieces(ctx); gerr != nil {
				return rowOf("player_gear", false, entries, "UNVERIFIED: "+gerr.Error())
			}
			worn = wornEntries(wornPieces)
			if worn[pl.slot] != 0 {
				return rowOf("player_gear", false, entries, fmt.Sprintf(
					"the module's gear read still shows item %d in slot %d after the unequip", worn[pl.slot], pl.slot))
			}
		}
		// A two-hander releases the off hand as part of its own swap. The
		// displaced piece is recorded BEFORE the equip (the same rule as the
		// bot kit): a crash right after the move still leaves the undo. The
		// post-equip read only confirms which way it went.
		beforeOff := worn[16]
		var offPre playerGearMove
		if pl.slot == 15 && beforeOff != 0 && isTwoHandSlot(pl.item.Slot) {
			offPiece, ok := wornPieces[16]
			if !ok || offPiece.Entry != beforeOff || offPiece.GUID == "" {
				offPiece, ok = s.pieceForSlot(st, 16, beforeOff, "", eq)
			}
			if !ok {
				return rowOf("player_gear", false, entries, fmt.Sprintf(
					"UNVERIFIED: the two-hander will release item %d in slot 16 and no read names its instance, so it could not be put back",
					beforeOff))
			}
			offPre = playerGearMove{Slot: 16, Entry: beforeOff, GUID: offPiece.GUID, Kind: "unequipped"}
			if !st.hasMove(offPre) {
				st.addMove(offPre)
				if err := st.save(path); err != nil {
					return rowOf("player_gear", false, entries,
						"the off-hand move cannot be recorded ("+err.Error()+"); nothing was equipped")
				}
			}
		}
		// The equip is on the record before the server is asked to put the
		// piece on: a crash after the move still leaves an undo.
		st.addMove(playerGearMove{Slot: pl.slot, Entry: entry, GUID: piece.GUID, Kind: "equipped"})
		idx := len(st.Moves) - 1
		if err := st.save(path); err != nil {
			return rowOf("player_gear", false, entries,
				"the piece for slot "+fmt.Sprint(pl.slot)+" is known but the bench record cannot be written ("+err.Error()+")")
		}
		io.Reason = fmt.Sprintf("player_gear: wear the kit's %s in slot %d", pl.item.Name, pl.slot)
		moved, _, eerr := io.equip(ctx, piece, nil)
		if moved != "" {
			st.Moves[idx].GUID = moved
			_ = st.save(path)
		}
		if eerr != nil {
			if errors.Is(eerr, errPlayerDeadAtSetup) || isPlayerDeadErr(eerr) {
				return rowOf("player_gear", false, entries, playerDeadSetupReason)
			}
			return rowOf("player_gear", false, entries, fmt.Sprintf("put item %d (%s) in slot %d: %s", entry, pl.item.Name, pl.slot, eerr.Error()))
		}
		equipped++
		if pl.slot == 15 {
			// The module's gear read is what says the off hand was released
			// (or that the piece stayed). A pre-recorded move the read shows
			// was not needed is dropped; a two-hander the kit data did not
			// name as one is recorded here.
			released, releasedOK := wornPieces[16]
			if beforeOff == 0 || !isTwoHandSlot(pl.item.Slot) {
				releasedOK = false
			}
			if releasedOK && (released.Entry != beforeOff || released.GUID == "") {
				releasedOK = false
			}
			afterPieces, aerr := io.wornPieces(ctx)
			if aerr != nil {
				return rowOf("player_gear", false, entries, "UNVERIFIED: "+aerr.Error())
			}
			after := wornEntries(afterPieces)
			if beforeOff != 0 && after[16] == 0 {
				if offPre.Kind == "" {
					// The piece is not worn any more, so its instance comes
					// from the read taken before the equip, never from a
					// remembered record.
					if !releasedOK {
						released, releasedOK = s.pieceForSlot(st, 16, beforeOff, "", eq)
					}
					if !releasedOK {
						return rowOf("player_gear", false, entries, fmt.Sprintf(
							"UNVERIFIED: item %d was in slot 16 before the two-hander and no read names its instance, so it cannot be put back", beforeOff))
					}
					mv := playerGearMove{Slot: 16, Entry: beforeOff, GUID: released.GUID, Kind: "unequipped"}
					if !st.hasMove(mv) {
						st.insertMoveAt(idx, mv)
						idx++
					}
				}
				st.clearKnown(16)
				if err := st.save(path); err != nil {
					return rowOf("player_gear", false, entries,
						"the off-hand moved to the bags but the bench record cannot be written ("+err.Error()+")")
				}
			} else if offPre.Kind != "" && after[16] != 0 {
				// The equip did not release the off hand: the recorded move
				// would undo nothing, so drop it.
				if st.dropMove(offPre) {
					_ = st.save(path)
				}
			}
			wornPieces, worn = afterPieces, after
		}
		if worn[pl.slot] != entry {
			if freshPieces, ferr := io.wornPieces(ctx); ferr == nil {
				wornPieces, worn = freshPieces, wornEntries(freshPieces)
			}
			if worn[pl.slot] != entry {
				return rowOf("player_gear", false, entries, fmt.Sprintf(
					"the module's gear read does not show item %d in slot %d after the equip", entry, pl.slot))
			}
		}
		guid := ""
		if idx >= 0 && idx < len(st.Moves) {
			guid = st.Moves[idx].GUID
		}
		st.setKnown(playerGearPiece{Slot: pl.slot, Entry: entry, GUID: guid})
		if err := st.save(path); err != nil {
			return rowOf("player_gear", false, entries,
				"the equip landed but the bench record cannot be written ("+err.Error()+")")
		}
	}
	return rowOf("player_gear", true, entries, fmt.Sprintf(
		"tier kit (level %d): %d piece(s) already worn on the server's own gear read, %d equipped now and proved by it, %d of them given at a zero baseline",
		kitLevel, proved, equipped, given))
}

// bagPieceForKit finds the instance a kit placement will wear: this bench's
// own recorded copy if it is back in the bags (a killed run's leftover), or a
// placed bag copy the character carries. needGive is true only when the
// character carries none of the item, so the caller may give one at a zero
// baseline; it is the caller that records and sends the give, because the
// give's record must be on disk before the send (see ensurePlayerGearFor).
// why is set when the carried copy cannot be moved: the kit never removes or
// replaces a copy it did not create.
func (s *LiveSetup) bagPieceForKit(ctx context.Context, io *playerGearIO, st playerGearState, entry int64, slot int) (piece playerGearPiece, needGive bool, why string) {
	if mv, ok := st.newestMove(slot); ok && mv.Entry == entry && strings.TrimSpace(mv.GUID) != "" {
		if _, err := io.placedBagRow(ctx, entry, mv.GUID); err == nil {
			return playerGearPiece{Slot: slot, Entry: entry, GUID: mv.GUID}, false, ""
		}
	}
	items, err := io.items(ctx)
	if err != nil {
		return playerGearPiece{}, false, "UNVERIFIED: " + err.Error()
	}
	var placed []InvItem
	carried := 0
	for _, it := range items {
		if it.Entry != int32(entry) {
			continue
		}
		carried += int(it.Count)
		if _, worn := wornSlot(it); worn {
			continue
		}
		if it.Placed && !it.Unconfirmed && strings.TrimSpace(it.GUID) != "" {
			placed = append(placed, it)
		}
	}
	if len(placed) == 1 {
		return playerGearPiece{Slot: slot, Entry: entry, GUID: placed[0].GUID}, false, ""
	}
	if carried != 0 {
		return playerGearPiece{}, false, fmt.Sprintf(
			"the character carries %d unit(s) of item %d that this bench did not give and cannot move (%d placed bag copy/copies); the kit gives only at a zero baseline, so nothing was given",
			carried, entry, len(placed))
	}
	return playerGearPiece{Slot: slot, Entry: entry}, true, ""
}

// playerGearIOOf builds the gear handles over this repeat's session.
func (s *LiveSetup) playerGearIOOf(r *Repeat, player string) *playerGearIO {
	var landings *gearLandings
	if r != nil {
		landings = r.gearLandings()
	}
	io := &playerGearIO{Client: s.clientOr(r), TB: tbcmd.NewClient(s.runnerOr(r)), Player: player,
		Ledger: s.ledgerOr(r), Wait: s.equipWaitVal(), Poll: s.equipPollVal(), Timeout: s.timeoutVal(),
		Landings: landings, Guard: s.guardOr(r), CombatWait: s.CombatWait}
	io.Revive = playerRevive(io.Client, s.guardOr(r), io.Ledger, player, s.reviveWaitVal(), s.combatPollVal())
	return io
}

// beginPlayerGear makes the player's record ready for this trial's moves. An
// earlier trial, an earlier run of this one, or a killed run that left moves or
// a snapshot has its gear restored and proved first; then the server's own worn
// read is stored as this trial's pre-trial snapshot BEFORE anything is moved, so
// the teardown can prove every slot back even when a move's record is lost. The
// same run and trial continues its own record (a later repeat, or the trial's
// next player-gear step in the same repeat) instead of restoring in between.
func (s *LiveSetup) beginPlayerGear(ctx context.Context, r *Repeat, io *playerGearIO, path string, st *playerGearState, eq EquipmentSnapshot) string {
	trial, repeat, run := "", 0, ""
	if r != nil {
		trial, repeat, run = r.TrialID, r.Index, r.Run
	}
	if st.SnapshotSet {
		// A later repeat of the same run and trial continues its snapshot (the
		// kit is already on, and the next repeat must not undo it between
		// repeats); the same repeat's own record continues too, because the
		// trial's player steps run one after another (the gear kit, then the
		// off-hand). Any other snapshot is a leftover: an earlier trial's or an
		// earlier run's record (or one a killed run left) is cleaned BEFORE
		// this trial starts, so the sweep never starts a trial on a character
		// whose bags or slots the bench changed and did not prove back. The
		// cleanup destroys only the instances the journal names. A record with
		// moves but no snapshot is a same-attempt lost give the retry pins (or
		// an older release's), and its own trial's teardown settles it.
		continues := st.SnapshotSet && st.SnapshotTrial == trial && st.SnapshotRun == run && repeat >= st.SnapshotRepeat
		if !continues {
			summary, ok, diff := recoverPlayerGear(ctx, io, path, st)
			if diff != "" {
				return "the previous trial left the player's own gear different: " + summary
			}
			if !ok {
				return "the previous trial's player gear could not be restored: " + summary
			}
		}
	}
	if st.SnapshotSet {
		return ""
	}
	slots, err := io.gearSlots(ctx)
	if err != nil {
		return "UNVERIFIED: " + err.Error()
	}
	pieces := map[int]playerGearPiece{}
	for slot, rec := range slots {
		if rec.Item == 0 {
			continue
		}
		if rec.GUID == "" {
			// A remembered instance is no proof of the copy the server
			// wears: the player may have swapped in another copy of the same
			// item. Without the server's own instance the baseline cannot be
			// saved, so an older module fails the read closed.
			return fmt.Sprintf("UNVERIFIED: the module's gear read names no instance for item %d in slot %d, so the pre-trial gear cannot be recorded",
				rec.Item, slot)
		}
		p, ok := s.pieceForSlot(*st, slot, int64(rec.Item), rec.GUID, eq)
		if !ok {
			return fmt.Sprintf("UNVERIFIED: the pre-trial gear read names item %d in slot %d with no instance, so the teardown could not prove it back",
				rec.Item, slot)
		}
		pieces[slot] = p
	}
	st.setSnapshot(pieces, trial, repeat, run)
	if err := st.save(path); err != nil {
		return "the pre-trial gear read cannot be recorded (" + err.Error() + "); nothing was moved"
	}
	return ""
}

// pieceForSlot names the instance in a slot: the fresh server gear read when
// it names one (never a record that may predate a swap of two copies of the
// same entry), this bench's own record next (never a stale snapshot row), then
// the login snapshot row when it names the same entry.
func (s *LiveSetup) pieceForSlot(st playerGearState, slot int, entry int64, worn string, eq EquipmentSnapshot) (playerGearPiece, bool) {
	if g := instanceKey(worn); g != "" {
		return playerGearPiece{Slot: slot, Entry: entry, GUID: g}, true
	}
	if p, ok := st.knownPiece(slot); ok && p.Entry == entry && strings.TrimSpace(p.GUID) != "" {
		return p, true
	}
	if mv, ok := st.newestMove(slot); ok && mv.Entry == entry && strings.TrimSpace(mv.GUID) != "" {
		return playerGearPiece{Slot: slot, Entry: entry, GUID: mv.GUID}, true
	}
	for _, row := range eq.Slots {
		if row.Slot == slot && !row.Unconfirmed && !eq.pending(slot) &&
			int64(row.ItemEntry) == entry && strings.TrimSpace(row.GUID) != "" {
			return playerGearPiece{Slot: slot, Entry: entry, GUID: row.GUID}, true
		}
	}
	return playerGearPiece{}, false
}

// playerNoShield makes sure the player's off-hand slot (16 / off_hand) is
// empty, and proves it from the server's own read. The test kit's read-only
// `.tb gear <character> show` reports the item in every occupied slot from the
// server's Player, so it sees the bench's own moves (a `.tb equip`, a swap)
// that the client's `equipment` snapshot cannot: the snapshot keeps its old
// rows after such a move and marks only the client's own move pending. A piece
// the gear read shows is taken off by its own instance GUID (`.tb unequip
// <character> guid <instance>`, which the module checks against the slot at the
// moment of the move) and must then appear in the bags; the instance comes from
// the bench's own record or the login snapshot, never from a stale row. An
// empty slot on the gear read is the server's word: no record is needed.
func (s *LiveSetup) playerNoShield(ctx context.Context, r *Repeat) map[string]any {
	path := s.playerGearPathOf(r)
	if r != nil {
		r.PlayerGearPath = path
	}
	st, serr := loadPlayerGear(path)
	if serr != nil {
		return rowOf("player_no_shield", false, "unreadable",
			"UNVERIFIED: the bench's player-gear record cannot be read ("+serr.Error()+")")
	}
	_, eq, why := s.awaitConfirmedRead(ctx, s.clientOr(r))
	if why != "" {
		return rowOf("player_no_shield", false, "unreadable", why)
	}
	playerName := s.playerOr(r)
	st.Server, st.Player = s.Server, playerName
	st.seedKnown(eq)
	io := s.playerGearIOOf(r, playerName)
	if why := s.beginPlayerGear(ctx, r, io, path, &st, eq); why != "" {
		return rowOf("player_no_shield", false, "unreadable", why)
	}
	wornPieces, gerr := io.wornPieces(ctx)
	if gerr != nil {
		return rowOf("player_no_shield", false, "unreadable", "UNVERIFIED: "+gerr.Error())
	}
	piece, ok := wornPieces[16]
	if !ok {
		if serr := st.save(path); serr != nil {
			return rowOf("player_no_shield", false, "unreadable",
				"the slot is empty but the bench record cannot be written ("+serr.Error()+")")
		}
		return rowOf("player_no_shield", true, "none",
			"the module's own gear read reports off-hand slot 16 empty")
	}
	entry := piece.Entry
	desc := fmt.Sprintf("slot 16 (off_hand) holds item %d", entry)
	// The server's own read names the instance whenever the module writes
	// one; only a module without it needs the bench's record or the login row.
	if piece.GUID == "" {
		piece, ok = s.pieceForSlot(st, 16, entry, "", eq)
	}
	if !ok {
		return rowOf("player_no_shield", false, entry,
			"UNVERIFIED: the module reads item "+fmt.Sprint(entry)+" in slot 16, but no read names its instance, so it cannot be taken off by instance")
	}
	// The move is on the record BEFORE it is sent: the HIGH of bench round 6
	// was an unequip the module answered but whose bag proof was lost, and
	// the teardown then had no move to put the player's own shield back.
	mv := playerGearMove{Slot: 16, Entry: entry, GUID: piece.GUID, Kind: "unequipped"}
	if !st.hasMove(mv) {
		st.addMove(mv)
		if serr := st.save(path); serr != nil {
			return rowOf("player_no_shield", false, "unreadable",
				"the off-hand move cannot be recorded ("+serr.Error()+"); nothing was moved")
		}
	}
	io.Reason = "player_no_shield: the trial needs the off-hand slot empty"
	moved, uwhy, landing, uerr := io.unequip(ctx, piece)
	// The module named where the server put the piece; keep it for the teardown
	// before any later read can fail (nil is a no-op).
	io.recordLanding(piece.GUID, 16, landing)
	if uerr != nil {
		if errors.Is(uerr, errPlayerDeadAtSetup) || isPlayerDeadErr(uerr) {
			return rowOf("player_no_shield", false, entry, playerDeadSetupReason)
		}
		// The move may have landed (a lost answer or bag proof): the record
		// stays so the teardown can put the piece back or prove it still on.
		return rowOf("player_no_shield", false, entry, fmt.Sprintf("%s; %s (the move is recorded for the teardown)", desc, uerr.Error()))
	}
	if !moved {
		if st.dropMove(mv) {
			_ = st.save(path)
		}
		return rowOf("player_no_shield", false, entry,
			fmt.Sprintf("%s; the module did not take the recorded instance %s off (%s)", desc, piece.GUID, uwhy))
	}
	if werr := io.waitGear(ctx, nil, map[int]bool{16: true}); werr != nil {
		return rowOf("player_no_shield", false, entry, "UNVERIFIED: "+werr.Error()+" (the move is recorded for the teardown)")
	}
	st.clearKnown(16)
	if serr := st.save(path); serr != nil {
		return rowOf("player_no_shield", false, "unreadable",
			"the slot was emptied but the bench record cannot be written ("+serr.Error()+")")
	}
	return rowOf("player_no_shield", true, "none",
		fmt.Sprintf("%s; it was taken off by its own instance and is in the bags, and the module's gear read now reports the slot empty", desc))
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

// isTwoHandSlot reports whether a kit piece's slot name is a two-handed
// weapon's (the main-hand slot holds both; only a two-hander also displaces
// the off hand and cannot go there).
func isTwoHandSlot(slot string) bool {
	s := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(slot), "-", ""))
	return strings.Contains(s, "two") || strings.Contains(s, "2h")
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
// pending slot may still hold an item). The player gear path uses it only to
// seed the instances a fresh login proves worn; every check of a slot the
// bench moved comes from the module's own gear read (playergear.go). An
// unknown inventory, or one the server called stale, is the failure.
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

// kitPlacement is one kit piece and the equipment slot it belongs in.
type kitPlacement struct {
	item gear.Kit
	slot int
}

// kitPlacements maps every kit piece to its equipment slot. A slot name the
// client has no index for is -1. The off-hand piece comes first, so a
// one-handed main-hand is never given while its off hand is empty (the core's
// additem could put it there, where no read names it).
func kitPlacements(kit []gear.Kit) []kitPlacement {
	out := make([]kitPlacement, 0, len(kit))
	for _, item := range kit {
		out = append(out, kitPlacement{item: item, slot: kitSlotIndex(item.Slot)})
	}
	rank := func(slot int) int {
		switch slot {
		case 16:
			return 0
		case 15:
			return 1
		}
		return 2
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i].slot) < rank(out[j].slot) })
	return out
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
