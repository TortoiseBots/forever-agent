package live

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
	"github.com/pjerra/forever-agent/internal/trials/data"
	"github.com/pjerra/forever-agent/internal/trials/pyjson"
	"github.com/pjerra/forever-agent/internal/trials/spells"
)

// Bots.go: the hire pool and per-bot provisioning (trial["bot"] and
// trial["extra_bots"]): login, engine on, level, train, talent kit, the
// consumables luggage, role, party, and the read-backs each step proves
// itself with. The `blue` bot kit has no item source for most classes (the
// Forever overlay carries the priest level-40 kit only), so a spec that wants
// worn gear is SKIPPED with needs=bot_items (never a pass without a
// scan/equip read-back); consumables prove through `ItemScan` (exists=yes).
// For an extra hire a SKIPPED kit is noted on extra_bots_present and does not
// fail it: presence is the hire, the kit is a SKIP the main hire's bot_items
// row reports the same way, and a kit the overlay does carry still fails
// presence on a refusal.
//
// A bot is a pool character named in the slot config's `pool` block (D5:
// invented names `Atank Bheal Cmage Dcmd` style): the runner never invents
// one. Login is `.tb login <bot> <player>` (the player masters it),
// grouping `.tb group <bot> <player>` when the party read says otherwise,
// and every mutation is proved by a typed read: `State` for online and
// engine, the units model for level and hp, `Learn` for the talent kit
// (`learned|known` ok), `ItemScan` for the consumables, `Role` for
// the role, `Party` for grouped. A missing server capability —
// `.tb role <own character>` answered `not-a-bot` — makes the trial SKIPPED
// with needs=<check>, never a FAIL.

// Provisioner owns the `.tb` side of one repeat's bot provisioning: the
// typed client and the serve reads behind the read-backs.
type Provisioner struct {
	Client *Client
	TB     *tbcmd.Client
	Guard  *Guard
	Ledger *Ledger

	// Player is the slot character's name (the hire's master, the forced
	// role's target, the visiblity read's anchor). Pool lists the hire
	// pool by class (D5 bots); D5Name picks the pool bot for a class.
	Player string
	Pool   map[string][]string
	D5Name func(class string) string

	// Timeout bounds one provisioning step; 0 means 20 s.
	Timeout time.Duration

	// Step, when set, mints the fresh context of one teardown call. The
	// teardown sets it because a clear can issue dozens of calls (one itemscan
	// and one removal per recorded copy) and a budget shared by the whole
	// clear expired mid-way in the live 2026-12-03 smoke: every later call
	// then answered "cancelled: the call was aborted and the connection is
	// closed" and the bot's own gear and item copies stayed behind. With it,
	// each call is bounded only by Timeout, from its own start. A caller
	// without one keeps the context it was given (the setup path).
	Step func() (context.Context, context.CancelFunc)

	// CombatWait bounds the wait for a hire still in combat before its
	// equipment is touched (0 means 20 s); CombatPoll is one read interval
	// (0 means 1 s).
	CombatWait time.Duration
	CombatPoll time.Duration

	// stuckMu guards stuck: the bench characters whose fight could not be
	// ended once (lower-case name -> reason). Every later gear step on one of
	// them fails at once with the same botInCombat answer and nothing is sent
	// (see markStuck).
	stuckMu sync.Mutex
	stuck   map[string]string

	// LogoutWait and LogoutPoll bound the wait for a leftover session (a
	// pool bot found already online) to leave the party roster; 0 means 20 s
	// and 500 ms.
	LogoutWait time.Duration
	LogoutPoll time.Duration

	// Server names the test server the grants belong to (a character name
	// may exist on two servers); GrantPath is the item grant file of the
	// items this trial gives (see items.go); empty keeps the grants in
	// memory only. GrantPerCharacter keys the journal by the character the
	// items are on instead (GrantPathFor(server, character)): a pool bot is
	// shared by every slot player of the server, so its leftover records
	// must be visible to any of them, never hidden under the slot player's
	// name. Account is the slot's game account and SessionPath the
	// file of the sessions the bench started (see sessions.go): the setup
	// ends a leftover session only when both name it.
	Server            string
	GrantPath         string
	GrantPerCharacter bool
	Account           string
	SessionPath       string
	// Trial names the trial whose gives this provisioner records, so a
	// pending grant record can say which trial sent the give that never
	// answered. It is evidence only, never part of a match. Repeat is the
	// repeat index of that trial, carried the same way. Run names the run
	// that writes the records: the teardown's settleItem retires only its
	// own run's records, so a record from an earlier run is never settled by
	// this one. Empty in a bare provisioner means the records carry no run
	// stamp (the tests' direct use); the runner always sets it.
	Trial  string
	Repeat int
	Run    string

	// Baseline and OnBench are the run baseline of the slots file's
	// characters (baseline.go): a give on such a character resets to the run
	// baseline at the teardown, and only then is a nonzero or changed count
	// safe.
	Baseline *RunBaseline
	OnBench  func(string) bool
	// Blocked is the sweep's per-character block set (blocked.go): a
	// character an earlier teardown left dirty gets no give and SKIPs.
	Blocked *BlockedCharacters
	// SweepStart is the sweep's once-per-character start raise (sweep.go): a
	// character already dead when the sweep started is revived before its
	// first trial by startRevive. nil outside a sweep, where the per-trial
	// rules stand (a dead hire is refused, its teardown raises it).
	SweepStart *SweepStart

	// ReviveWait and RevivePoll bound the alive read-back of the start revive
	// (startRevive); 0 means the teardown's own 6 s and 500 ms.
	ReviveWait time.Duration
	RevivePoll time.Duration

	// GearBefore is the trial's pre-trial worn gear, slot -> instance, per
	// character (lower-case name), read once before the first kit give. The
	// teardown compares the character's worn slots with it and puts back every
	// instance that is not worn anymore; a slot that stays different makes
	// the trial INVALID and stops the sweep (round 6: a kit give displaced
	// the hire's own two-hander and nothing named it).
	GearBefore map[string]map[int]tbcmd.GearSlot

	// CharGUIDs maps a hire's lower-case name to the character GUID the
	// setup read, so a grant records the character beyond its name.
	CharGUIDs map[string]string

	// OnHire and OnExtra are told a hire's name as soon as it is logged in
	// (a confirmed login, never a session found already online), before any
	// later step can fail, so a failed setup can still log it out. OnHireGUID adds the character GUID
	// once the party roster proved it.
	OnHire     func(name string)
	OnExtra    func(name string)
	OnHireGUID func(name, guid string)

	markOnce   sync.Once
	grantLog   *grantFile
	sessionLog *sessionFile
	// grantLogs is the per-character journals of GrantPerCharacter mode,
	// keyed by the lower-case character; grantMu guards the map.
	grantLogs map[string]*grantFile
	grantMu   sync.Mutex
}

// BotSpec is trial["bot"] (or one extra_bots entry): what to provision.
type BotSpec struct {
	Class  string
	Spec   string
	Role   string
	Level  int
	Gear   string
	Items  []TrialItem
	Mana   *float64
	CCMark string
	raw    map[string]any
}

// TrialItem is one wanted inventory item (name + count).
type TrialItem struct {
	Name  string
	Count int
}

func botSpecOf(v any) BotSpec {
	m, _ := v.(map[string]any)
	out := BotSpec{raw: m}
	out.Class, _ = m["class"].(string)
	out.Spec, _ = m["spec"].(string)
	out.Role, _ = m["role"].(string)
	if f, ok := pyjson.Num(m["level"]); ok {
		out.Level = int(f)
	}
	out.Gear, _ = m["gear"].(string)
	if list, ok := m["items"].([]any); ok {
		for _, e := range list {
			em, _ := e.(map[string]any)
			name, _ := em["name"].(string)
			count := 1
			if f, ok := pyjson.Num(em["count"]); ok && f >= 1 {
				count = int(f)
			}
			if name != "" {
				out.Items = append(out.Items, TrialItem{Name: name, Count: count})
			}
		}
	}
	if m["mana_pct"] != nil {
		if f, ok := pyjson.Num(m["mana_pct"]); ok {
			out.Mana = &f
		}
	}
	out.CCMark, _ = m["cc_mark"].(string)
	return out
}

// ProvisionResult is one provisioned hire: its name, guid, and the rows it
// proved (bot_present, bot_level, bot_role, bot_spec, bot_items, bot_mana).
type ProvisionResult struct {
	Name string
	GUID string
}

// alreadyLoggedIn is the module's "that bot is already logged in or
// loading" answer: a session is online under the pool bot's name. The answer
// names no owner, so the name alone proves nothing: only a session the bench
// itself started and still holds the proof of (recorded in sessions.go with
// the character GUID the server gave that login, the master the login named,
// and the bench process that recorded it, all read again now) is the bench's
// to end. Any other online session is left alone and the trial SKIPS with the
// reason.
func alreadyLoggedIn(lines []string) bool {
	return strings.Contains(strings.ToLower(strings.Join(lines, " ")), "already logged in")
}

// loginOutcome is one pool login: the module's answer and error, the
// evidence of what happened to a leftover session (leftover, "" when there
// was none), and foreign: the reason an online session under the name is not
// one the bench started (the trial must not end it).
type loginOutcome struct {
	lines    []string
	err      error
	leftover string
	foreign  string
	// leftAlone names why a session the bench's record proved could not have
	// that proof shown again immediately before a logout send: the send was
	// skipped and the session left alone.
	leftAlone string
}

// loginPoolBot logs one pool bot in. A session already online under that
// pool name is ended first and the login is tried once more, but only when
// the bench's own record proves that login (ownsSession: this process wrote
// it, the server shows the character GUID it recorded, and the module reports
// the session as a bot bound to its master); anything else online is reported
// as foreign and left untouched. A login that succeeds is recorded before it is used, so a
// killed run's leftover is provable by the next one. The caller still checks
// alreadyLoggedIn on the returned lines, because a logout can race the
// module's own login.
func (p *Provisioner) loginPoolBot(ctx context.Context, name string) loginOutcome {
	login := func() ([]string, error) {
		loginCtx, cancel := p.ctxOf(ctx)
		defer cancel()
		l, e := p.TB.FreeTextLogin(loginCtx, name, p.Player)
		p.Ledger.Add(map[string]any{"kind": "login", "bot": name, "reply": firstLines(l), "error": errText(e)})
		return l, e
	}
	out := loginOutcome{}
	out.lines, out.err = login()
	if !alreadyLoggedIn(out.lines) {
		if out.err == nil {
			p.recordSession(name)
		}
		return out
	}
	owned, why := p.ownsSession(ctx, name, p.Player)
	if !owned {
		out.foreign = why
		return out
	}
	out.leftover, out.leftAlone = p.endLeftoverSession(ctx, name)
	out.lines, out.err = login()
	if out.err == nil && !alreadyLoggedIn(out.lines) {
		// The leftover session is gone (the retried login proved it) and this
		// login is a fresh one: the old record is settled, the new one
		// recorded.
		p.forgetSession(name)
		p.recordSession(name)
	}
	return out
}

// endLeftoverSession ends a pool bot's leftover session: `.tb logout` on
// that character (a transport failure gets a second send) and a wait for it
// to leave the party roster. It returns its evidence, and the reason the
// session was left alone when the bench's proof of the login could not be
// shown again immediately before a send (no send then goes out). The caller
// proves the end with the login that follows (the module's "logging in"
// answer), since a party roster alone cannot name a session. A refusal or an
// unreadable roster is reported, never read as "the session is gone".
func (p *Provisioner) endLeftoverSession(ctx context.Context, name string) (string, string) {
	var notes []string
	for send := 1; send <= 2; send++ {
		// The record and the module's live binding proved the login before
		// this call; re-read them now, because `.tb logout` acts on whatever
		// session holds the character at the moment of the send.
		if owned, why := p.ownsSession(ctx, name, p.Player); !owned {
			leftAlone := "left alone: the bench's proof of the login cannot be shown again immediately before the logout (" +
				why + "); no logout sent"
			notes = append(notes, leftAlone)
			return strings.Join(notes, "; "), leftAlone
		}
		tctx, cancel := p.ctxOf(ctx)
		lines, err := p.TB.FreeTextLogout(tctx, name)
		cancel()
		p.Ledger.Add(map[string]any{"kind": "leftover_logout", "bot": name, "send": send,
			"reply": firstLines(lines), "error": errText(err)})
		if err == nil {
			notes = append(notes, ".tb logout "+name+" sent")
			break
		}
		notes = append(notes, ".tb logout "+name+": "+tbErrText(err, lines))
		// A module refusal is its answer and ends the attempts; only a
		// transport failure (an aborted call, a closed connection) is no
		// answer at all and gets the second send.
		if tbcmd.IsRefusal(err) || send == 2 || ctx.Err() != nil {
			return strings.Join(notes, "; "), ""
		}
	}
	deadline := time.Now().Add(p.leftoverLogoutWait())
	var last string
	for {
		members, err := p.partyMembers(ctx)
		switch {
		case err != nil:
			last = "the party roster is unreadable: " + trimReason(err.Error())
		case !hasName(members, name):
			notes = append(notes, "the party roster no longer lists it")
			return strings.Join(notes, "; "), ""
		default:
			last = "still in the party roster"
		}
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			notes = append(notes, last+" after the wait")
			return strings.Join(notes, "; "), ""
		}
		select {
		case <-ctx.Done():
			notes = append(notes, last+" when the context ended")
			return strings.Join(notes, "; "), ""
		case <-time.After(p.leftoverLogoutPoll()):
		}
	}
}

func (p *Provisioner) leftoverLogoutWait() time.Duration {
	if p.LogoutWait > 0 {
		return p.LogoutWait
	}
	return 20 * time.Second
}

func (p *Provisioner) leftoverLogoutPoll() time.Duration {
	if p.LogoutPoll > 0 {
		return p.LogoutPoll
	}
	return 500 * time.Millisecond
}

// partyMembers reads the party roster's member names. A read failure is
// returned, never an empty roster: "nobody on it" must be a proved answer.
func (p *Provisioner) partyMembers(ctx context.Context) ([]string, error) {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	info, err := p.Client.Party(tctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(info.Members))
	for _, m := range info.Members {
		out = append(out, m.Name)
	}
	return out, nil
}

// timeoutOf bounds one step.
func (p *Provisioner) timeoutOf() time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return 20 * time.Second
}

// ctxOf bounds one call by the step timeout, from a fresh parent when the teardown supplies a Step factory: a call
// never runs on a budget an earlier call of the same clear spent.
func (p *Provisioner) ctxOf(ctx context.Context) (context.Context, context.CancelFunc) {
	base, baseCancel := ctx, context.CancelFunc(func() {})
	if p.Step != nil {
		base, baseCancel = p.Step()
	}
	tctx, cancel := context.WithTimeout(base, p.timeoutOf())
	return tctx, func() { cancel(); baseCancel() }
}

// BotContext carries the per-repeat hire names for teardown: the main hire
// and the index-aligned extra slots (nil for a slot that never got a name).
type BotContext struct {
	HireName   string
	HireGUID   string
	ExtraNames []string
	ExtraSlots []any
	// Skip is the extras' blocking capability SKIP (an item step the bench
	// cannot prove): the setup ends the trial SKIPPED with it even when
	// setup_checks does not list extra_bots_present. It is nil for the
	// benign "the overlay has no kit" SKIP, which leaves the extra present.
	Skip *SkipNeed
	// PlainFail reports an ordinary failure among the extras' steps (a
	// missing or unowned hire, a refused login, an ungrouped extra, or a
	// role/talent step that failed without naming a capability SKIP): the
	// setup ends the trial INVALID then, and a SKIP never hides it. The
	// extras' rows aggregate several steps' evidence, so the setup reads
	// this per-step outcome instead of re-parsing the rows.
	PlainFail bool
}

// SkipNeed is a capability SKIP the provisioning found: the check that
// cannot be done here and the row evidence naming it.
type SkipNeed struct {
	Needs string
	Why   string
}

// Provision hires and provisions the trial's main bot: pool login, engine
// on, level, train, talent kit, gear, role, party, and the power read for
// mana_pct. It returns the hire or the first fatal error; every row lands
// in rows (ok rows stay, failed rows are retried once by the setup round,
// never here). guids gains the hire's guid.
func (p *Provisioner) Provision(ctx context.Context, trial map[string]any, guids map[string]any, previous string) (BotContext, []map[string]any, error) {
	var out BotContext
	var rows []map[string]any
	spec := botSpecOf(trial["bot"])
	pool := p.D5Name
	if pool == nil {
		pool = p.defaultD5
	}
	name, reuse := "", false
	if previous != "" && p.partyHas(ctx, previous) {
		name, reuse = previous, true
	} else {
		name = pool(spec.Class)
		if name == "" {
			rows = append(rows, rowOf("bot_present", false, nil, "no pool bot for class "+spec.Class))
			return out, rows, nil
		}
	}
	// Ownership is decided once, here, before a single provisioning command.
	// A party-reused character belongs to the bench only when this process
	// started that session and can still prove it (ownsSession: its own
	// record, the server's GUID and the module's live binding). The slots
	// file and bot_pool name characters the bench may log in, not sessions it
	// started, so a reused character with no such record is another login:
	// nothing is hired, recorded, revived, healed or cleared on it, and the
	// trial SKIPs.
	if reuse {
		if owned, why := p.benchOwned(ctx, name); !owned {
			skip := reusedUnowned(spec.Role)
			if p.Ledger != nil {
				p.Ledger.Add(map[string]any{"kind": "reuse_unowned", "bot": name, "why": why})
			}
			rows = append(rows, rowOf("bot_present", false, nil, "SKIPPED needs=bot_present: "+skip+" ("+why+")"))
			return out, rows, &skippedTrial{needs: "bot_present", why: skip}
		}
	}
	// A character an earlier teardown left dirty is not logged in, revived,
	// levelled or given anything: the trial that needs it SKIPs with the
	// reason, before the first mutation on that character.
	if reason, blocked := p.Blocked.Reason(name); blocked {
		why := "character " + name + " is blocked by an earlier trial's teardown: " + reason + "; the trial does not start"
		rows = append(rows, rowOf("bot_present", false, nil, "SKIPPED needs=bot_present: "+why))
		return out, rows, &skippedTrial{needs: "bot_present", why: why}
	}
	if reuse {
		p.hired(name)
		rows = append(rows, rowOf("bot_present", true, previous, "reused hire "+previous+" from the previous repeat"))
	} else {
		res := p.loginPoolBot(ctx, name)
		if res.foreign != "" {
			rows = append(rows, rowOf("bot_present", false, nil, "SKIPPED needs=bot_present: .tb login "+name+
				": the character is online in a session this bench did not start ("+res.foreign+
				"); the setup ends only a session its own record and the module's live binding agree it started, so the pool bot is left alone"))
			return out, rows, nil
		}
		if alreadyLoggedIn(res.lines) {
			if res.leftAlone != "" {
				// The session was the bench's by its record, but the proof
				// could not be re-shown at the send: nothing was ended, and
				// the bag is left alone rather than logged out blindly.
				rows = append(rows, rowOf("bot_present", false, nil, "SKIPPED needs=bot_present: .tb login "+name+
					": the pool bot is still online; "+res.leftAlone))
				return out, rows, nil
			}
			rows = append(rows, rowOf("bot_present", false, nil, ".tb login "+name+
				": the character is still online in a session this trial did not start; ending it did not free the pool bot ("+res.leftover+")"))
			return out, rows, nil
		}
		if res.err != nil {
			rows = append(rows, rowOf("bot_present", false, nil, ".tb login "+name+": "+tbErrText(res.err, res.lines)))
			return out, rows, nil
		}
		// The login is confirmed: this trial acquired the session, so from
		// here on a failed setup must still log it out.
		p.hired(name)
		// The login is asynchronous: the hire appears in the party roster
		// (or the units model) a moment later. The party row is the
		// identity; a name in chat is not.
		guid, pg := "", ""
		deadline := time.Now().Add(20 * time.Second)
		for {
			pg = p.partyGUIDOf(ctx, name)
			if pg == "" {
				guid = p.unitGUIDOf(ctx, name)
			}
			if pg != "" || guid != "" || time.Now().After(deadline) {
				break
			}
			time.Sleep(time.Second)
		}
		if guid == "" && pg == "" {
			rows = append(rows, rowOf("bot_present", false, name, name+" logged in but is neither in the party roster nor in view after 20 s"))
			return out, rows, nil
		}
		// The server's identity for this login is readable even when the
		// party row is not: record the character GUID the roster or the unit
		// row gave, so a teardown can prove this login (sessions.go, rule 1).
		if guid == "" {
			guid = pg
		}
		p.setCharGUID(name, guid)
		p.recordSession(name)
		if pg == "" {
			rows = append(rows, rowOf("bot_present", false, name, name+" is in view but not a party member; no hire identity"))
			return out, rows, nil
		}
		rows = append(rows, rowOf("bot_present", true, name, ".tb login "+name+" (party guid "+pg+")"))
		p.Ledger.Add(map[string]any{"kind": "hire", "name": name, "class": spec.Class, "role": spec.Role, "level": spec.Level, "guid": pg})
	}
	out.HireName = name
	guid := p.partyGUIDOf(ctx, name)
	if guid == "" {
		guid = p.unitGUIDOf(ctx, name)
	}
	out.HireGUID = guid
	guids["bot"] = guid
	p.setCharGUID(name, guid)
	// The server's identity for this login is known now: the record carries
	// the character GUID the roster named, so a later proof can require the
	// server to show that same GUID (sessions.go, rule 1). An unreadable guid
	// keeps the identity the login wrote rather than overwriting it empty.
	if guid != "" {
		p.recordSession(name)
	}

	// A character already dead when the sweep started has no teardown of this
	// run to raise it: the sweep raises it once, before the first trial that
	// uses it, and a failed raise is this trial's INVALID reason rather than
	// a hurt or an equip on a corpse.
	if ok, why := p.startRevive(ctx, name); !ok {
		rows = append(rows, rowOf("bot_present", false, name, "character dead at sweep start: "+why+
			"; the trial does not hurt or equip it"))
		return out, rows, nil
	}
	// The pool bot is reused across runs and may be left dead: revive it and
	// refill it before anything is measured, proved by `.tb state`. Only a
	// bench-owned character reaches here: a reuse passed the gate above and a
	// fresh login is the bench's own session.
	if row := p.ensureAlive(ctx, name); row != nil {
		rows = append(rows, row)
		if !rowOK(row) {
			return out, rows, nil
		}
	}

	// Engine on: the spike behaviour never proves a trial.
	if ok, ev := p.engineOn(ctx, name); !ok {
		rows = append(rows, rowOf("bot_present", false, name, ev))
		return out, rows, nil
	}
	// Level, train, talent kit, gear, role, party, mana: each proved by a
	// typed read-back; the setup round retries a failed row once.
	if r := p.ensureLevel(ctx, spec, name); r != nil {
		rows = append(rows, r)
	}
	if r := p.ensureTrain(ctx, name); r != nil {
		rows = append(rows, r)
	}
	if r := p.ensureTalents(ctx, spec, name); r != nil {
		rows = append(rows, r)
	}
	if r, gerr := p.ensureBotGear(ctx, spec, name); r != nil || gerr != nil {
		if r != nil {
			rows = append(rows, r)
		}
		if gerr != nil {
			// A copy the give created but no grant names can never be
			// proved removed: the repeat stops here and the sweep stops
			// with it (see items.go).
			return out, rows, gerr
		}
	}
	if r := p.ensureRole(ctx, spec, name); r != nil {
		rows = append(rows, r)
	}
	if r := p.ensureGrouped(ctx, name); r != nil {
		rows = append(rows, r)
	}
	if r := p.ensureMana(ctx, spec, name); r != nil {
		rows = append(rows, r)
	}
	return out, rows, nil
}

// ProvisionExtras provisions every extra_bots entry: same path as the main
// hire (login, level, talents, items, role, party), aligned names/guids and
// the three extra rows.
func (p *Provisioner) ProvisionExtras(ctx context.Context, trial map[string]any, guids map[string]any, previous []string) (BotContext, []map[string]any, error) {
	var out BotContext
	var rows []map[string]any
	rawExtras, _ := trial["extra_bots"].([]any)
	names := []string{}
	guidList := []string{}
	presentOK := true
	// plainFail marks a presence failure the SKIP does not name (a missing
	// pool bot, a refused login, an unreadable state): the trial is INVALID
	// then, never SKIPPED, so the real cause stays in the setup report.
	plainFail := false
	// capSkip is a capability SKIP found while walking the extras (an
	// unowned reuse, a blocked character, a foreign session). It is returned
	// after the whole list is walked, so a plain presence failure on another
	// extra stays the verdict.
	var capSkip *skippedTrial
	var presentEv []string
	roleOK := true
	// rolePlain marks an ordinary role-side failure (a talent or role step
	// that failed without naming a capability SKIP). The role row keeps every
	// step's evidence joined, so the setup cannot tell a SKIP from an
	// ordinary failure by reading it; this flag carries the distinction.
	rolePlain := false
	var roleEv []string
	// skipSlot marks an extra the walk could not place for a capability
	// reason (an unowned reuse, a blocked character, a foreign session): its
	// empty name in the party roster is that SKIP's consequence, not an
	// ordinary group failure.
	skipSlot := map[int]bool{}
	for i, e := range rawExtras {
		spec := botSpecOf(e)
		prev := ""
		if i < len(previous) {
			prev = previous[i]
		}
		name, reuse := "", false
		if prev != "" && p.partyHas(ctx, prev) {
			name, reuse = prev, true
		} else {
			candidate := ""
			if p.D5Name != nil {
				candidate = p.D5Name(spec.Class)
			} else {
				candidate = p.defaultD5(spec.Class)
			}
			if candidate == "" {
				presentOK = false
				plainFail = true
				presentEv = append(presentEv, fmt.Sprintf("extra%d: no pool bot for class %s", i+1, spec.Class))
				names = append(names, "")
				guidList = append(guidList, "")
				continue
			}
			name = candidate
		}
		// Ownership is decided once, here, before a single provisioning
		// command: a reused extra belongs to the bench only when this process
		// started that session and can still prove it (ownsSession). A
		// slots-file or bot_pool name proves nothing about the session online
		// now, so an extra with no such record is another login: nothing is
		// hired, recorded, revived, healed or cleared on it, and the trial
		// SKIPs.
		if reuse {
			if owned, why := p.benchOwned(ctx, name); !owned {
				skip := fmt.Sprintf("extra%d: %s", i+1, reusedUnowned(spec.Role))
				if p.Ledger != nil {
					p.Ledger.Add(map[string]any{"kind": "reuse_unowned", "bot": name, "extra": i + 1, "why": why})
				}
				presentOK = false
				presentEv = append(presentEv, fmt.Sprintf("extra%d: SKIPPED needs=extra_bots_present: %s (%s)", i+1, skip, why))
				skipSlot[i] = true
				if capSkip == nil {
					capSkip = &skippedTrial{needs: "extra_bots_present", why: skip}
				}
				names = append(names, "")
				guidList = append(guidList, "")
				continue
			}
		}
		// A character an earlier teardown left dirty does not fight, with or
		// without a kit: the check is on the selection, before the login and
		// before anything is given, and the trial that needs it SKIPs.
		if reason, blocked := p.Blocked.Reason(name); blocked {
			why := fmt.Sprintf("extra%d: character %s is blocked by an earlier trial's teardown: %s; the trial does not start", i+1, name, reason)
			presentOK = false
			presentEv = append(presentEv, fmt.Sprintf("extra%d: SKIPPED needs=extra_bots_present: %s", i+1, why))
			skipSlot[i] = true
			if capSkip == nil {
				capSkip = &skippedTrial{needs: "extra_bots_present", why: why}
			}
			names = append(names, "")
			guidList = append(guidList, "")
			continue
		}
		if reuse {
			presentEv = append(presentEv, fmt.Sprintf("extra%d: reused hire %s", i+1, name))
		} else {
			res := p.loginPoolBot(ctx, name)
			if res.foreign != "" {
				// An extra's session this bench did not start is an
				// environment SKIP, like the main hire's unowned reuse: the
				// setup must not run the fight rows on a trial that cannot
				// provision its extra (setup.go's skippedNeed reads it).
				why := fmt.Sprintf("extra%d: .tb login %s: the character is online in a session this bench did not start (%s); the setup ends only a session its own record and the module's live binding agree it started, so the pool bot is left alone", i+1, name, res.foreign)
				presentOK = false
				presentEv = append(presentEv, fmt.Sprintf("extra%d: SKIPPED needs=extra_bots_present: %s", i+1, why))
				skipSlot[i] = true
				if capSkip == nil {
					capSkip = &skippedTrial{needs: "extra_bots_present", why: why}
				}
				names = append(names, "")
				guidList = append(guidList, "")
				continue
			}
			if alreadyLoggedIn(res.lines) {
				presentOK = false
				plainFail = true
				presentEv = append(presentEv, fmt.Sprintf("extra%d: .tb login %s: still online in a session this trial did not start; ending it did not free the pool bot (%s)", i+1, name, res.leftover))
				names = append(names, "")
				guidList = append(guidList, "")
				continue
			}
			if res.err != nil {
				presentOK = false
				plainFail = true
				presentEv = append(presentEv, fmt.Sprintf("extra%d: .tb login %s: %s", i+1, name, tbErrText(res.err, res.lines)))
				names = append(names, "")
				guidList = append(guidList, "")
				continue
			}
			p.Ledger.Add(map[string]any{"kind": "hire", "name": name, "class": spec.Class, "extra": i + 1, "reply": firstLines(res.lines)})
			presentEv = append(presentEv, fmt.Sprintf("extra%d: .tb login %s", i+1, name))
		}
		p.hiredExtra(name)
		// The login is asynchronous: the hire appears in the party roster a
		// moment later, the same reason the main hire's identity loop waits.
		// A one-shot read that landed before the roster update would fail a
		// hire that is online (the presence row is always fatal now).
		rctx, rcancel := context.WithTimeout(ctx, p.timeoutOf())
		guid := p.partyGUIDOf(rctx, name)
		for guid == "" && rctx.Err() == nil {
			sleepCtx(rctx, time.Second)
			if rctx.Err() != nil {
				break
			}
			guid = p.partyGUIDOf(rctx, name)
		}
		rcancel()
		if guid == "" {
			// The session's server identity is readable from its unit row
			// even when the party check fails: record it, so the teardown can
			// prove this login (sessions.go, rule 1). An unreadable guid
			// proves nothing: it is not recorded, and it never overwrites the
			// record of an owned reuse with empty (Provision's rule). The
			// roster was just polled under its own deadline; the fallback
			// gets a small budget and reads the units model only, so a stalled
			// roster endpoint is not asked again with a fresh timeout.
			uctx, uc := context.WithTimeout(ctx, 5*time.Second)
			if unit := p.unitGUIDOfName(uctx, name); unit != "" {
				p.setCharGUID(name, unit)
				p.recordSession(name)
			}
			uc()
		}
		if name != "" && (guid == "" || guid == out.HireGUID || hasGUID(guidList, guid)) {
			presentOK = false
			plainFail = true
			presentEv = append(presentEv, fmt.Sprintf("extra%d %s has no distinct party guid (%s)", i+1, name, guidOrNone(guid)))
			names = append(names, "")
			guidList = append(guidList, "")
			continue
		}
		names = append(names, name)
		guidList = append(guidList, guid)
		p.setCharGUID(name, guid)
		p.recordSession(name)
		// An extra the previous trial left dead is revived before anything
		// else: a corpse cannot fight (the AFTER-8 "caster dead" rows). A
		// sweep also raises an extra found dead at its start (startRevive).
		// Only a bench-owned extra reaches here: a reuse passed the gate above
		// and a fresh login is the bench's own session.
		if ok, why := p.startRevive(ctx, name); !ok {
			presentOK = false
			plainFail = true
			presentEv = append(presentEv, fmt.Sprintf("extra%d state: character dead at sweep start: %s; the trial does not hurt or equip it", i+1, why))
			// Nothing behind a known-invalid extra is provisioned: no engine,
			// level, talent, role or gear command touches the corpse. Its name
			// and recorded session stay in the lists, so the teardown still
			// releases what the login acquired.
			continue
		}
		if row := p.ensureAwake(ctx, name); row != nil && !rowOK(row) {
			presentOK = false
			plainFail = true
			presentEv = append(presentEv, fmt.Sprintf("extra%d state: %s", i+1, rowEvidence(row)))
			// A dead extra is not provisioned: no engine, level, talent, role
			// or gear command touches the corpse. Its name and recorded
			// session stay in the lists, so the teardown still releases what
			// the login acquired.
			continue
		}
		p.engineOn(ctx, name)
		if r := p.ensureLevel(ctx, spec, name); r != nil && !rowOK(r) {
			presentOK = false
			plainFail = true
			presentEv = append(presentEv, fmt.Sprintf("extra%d level: %s", i+1, rowEvidence(r)))
		}
		if r := p.ensureTalents(ctx, spec, name); r != nil && !rowOK(r) {
			roleOK = false
			if skippedIn(rowEvidence(r)) == "" {
				rolePlain = true
			}
			roleEv = append(roleEv, fmt.Sprintf("extra%d talents: %s", i+1, rowEvidence(r)))
		}
		if r := p.ensureRole(ctx, spec, name); r != nil {
			if !rowOK(r) {
				roleOK = false
				if skippedIn(rowEvidence(r)) == "" {
					rolePlain = true
				}
			}
			roleEv = append(roleEv, fmt.Sprintf("extra%d %s: %s", i+1, name, rowEvidence(r)))
		}
		if len(spec.Items) > 0 || spec.Gear != "" {
			if r, gerr := p.ensureBotGear(ctx, spec, name); gerr != nil {
				// An unrecorded grant stops the provisioning and the sweep.
				return out, rows, gerr
			} else if r != nil && !rowOK(r) {
				ev := rowEvidence(r)
				if skippedIn(ev) == "bot_items" && overlayKitSkip(ev) {
					// The overlay carries no such kit (no Forever item
					// source): a SKIP, not a missing hire. Presence is the
					// hire; the main hire's bot_items row is a SKIP too, and
					// a trial that does not list it still runs. Every other
					// bot_items SKIP refused an item step (an unproven run
					// baseline, a pending grant, a blocked character), so the
					// hire is not present for scoring.
					presentEv = append(presentEv, fmt.Sprintf("extra%d gear: %s", i+1, ev))
				} else {
					presentOK = false
					if skippedIn(ev) == "" {
						plainFail = true
					}
					line := fmt.Sprintf("extra%d items: %s", i+1, ev)
					presentEv = append(presentEv, line)
					// A blocking item SKIP ends the trial whatever the
					// setup's check list says; the plain failures beside it
					// stay failures (reviewer round 12: the aggregate row's
					// evidence must not turn another extra's missing hire
					// into a skip).
					if needs := skippedIn(ev); needs != "" && out.Skip == nil {
						out.Skip = &SkipNeed{Needs: needs, Why: line}
					}
				}
			}
		}
	}
	// A plain presence failure beside a blocking SKIP is the verdict: the
	// trial cannot start for a reason the SKIP does not name (and the
	// presence row keeps both).
	if plainFail {
		out.Skip = nil
	}
	rows = append(rows, rowOf("extra_bots_present", presentOK, compactNames(names), strings.Join(presentEv, "; ")))
	rows = append(rows, rowOf("extra_bots_role", roleOK, specRoles(rawExtras), strings.Join(roleEv, "; ")))
	grouped, members := p.partyGrouped(ctx, names)
	missing := []string{}
	plainMissing := false
	for i, n := range names {
		if n == "" || !hasName(members, n) {
			missing = append(missing, n)
			if !skipSlot[i] {
				plainMissing = true
			}
		}
	}
	rows = append(rows, rowOf("extra_bots_in_group", grouped && len(missing) == 0, len(members),
		"in_group="+boolWord(grouped)+", members="+strings.Join(members, ", ")+missingSuffix(missing)))
	// PlainFail is the per-step outcome the setup's SKIP gate reads: any
	// ordinary failure keeps the trial INVALID, and the aggregate rows'
	// evidence (which may also name a SKIP) cannot turn it into a SKIP. A
	// slot left empty by a capability SKIP is that SKIP's consequence, not an
	// ordinary group failure beside it.
	out.PlainFail = plainFail || rolePlain || plainMissing
	out.ExtraNames = compactNames(names)
	slots := make([]any, len(names))
	for i, n := range names {
		if n != "" {
			slots[i] = n
		}
	}
	out.ExtraSlots = slots
	guids["extras"] = guidsList(guidList)
	// A collected capability SKIP is the verdict unless an ordinary failure
	// elsewhere names a cause it does not (then that failure is the verdict
	// and both reasons stay in the rows). The setup's gate reads the same
	// PlainFail, so a SKIP never hides an ordinary role or group failure.
	if capSkip != nil && !out.PlainFail {
		return out, rows, capSkip
	}
	return out, rows, nil
}

// overlayKitSkip reports the only bot_items SKIP an extra may keep its seat
// for: the Forever overlay has no kit for its class, so it carries its own
// gear. Any other bot_items SKIP (an unproven run baseline, a pending grant, a
// blocked character) means the bench cannot account for what the character
// carries, so the hire must not fight and score.
func overlayKitSkip(evidence string) bool {
	return strings.Contains(evidence, " in the Forever overlay (nothing scanned or equipped)")
}

// hired tells the caller the hire's name the moment it is online.
func (p *Provisioner) hired(name string) {
	if p.OnHire != nil && name != "" {
		p.OnHire(name)
	}
}

func (p *Provisioner) hiredExtra(name string) {
	if p.OnExtra != nil && name != "" {
		p.OnExtra(name)
	}
}

// defaultD5 picks the first pool bot of a class.
func (p *Provisioner) defaultD5(class string) string {
	for _, n := range p.Pool[strings.ToLower(class)] {
		if n != "" {
			return n
		}
	}
	return ""
}

// partyHas reports whether name is in the party list now.
func (p *Provisioner) partyHas(ctx context.Context, name string) bool {
	_, members := p.partyGrouped(ctx, []string{name})
	return hasName(members, name)
}

// partyGUIDOf is the hire's guid from the serve's party roster, which names
// every member with its guid. The units model cannot answer this: this core
// sends no creature/player names in its unit rows.
func (p *Provisioner) partyGUIDOf(ctx context.Context, name string) string {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	info, err := p.Client.Party(tctx)
	if err != nil {
		return ""
	}
	for _, m := range info.Members {
		if strings.EqualFold(m.Name, name) {
			return normGUIDOf(m.GUID)
		}
	}
	return ""
}

// partyGrouped reads `Party`: the member names, grouped when the hire
// reads back in the roster (the report has no in_group flag: a roster
// that names the hire IS the proof).
func (p *Provisioner) partyGrouped(ctx context.Context, names []string) (bool, []string) {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	rep, err := p.TB.Party(tctx, p.Player)
	if err != nil {
		return false, nil
	}
	members := []string{}
	for _, m := range rep.Members {
		members = append(members, m.Name)
	}
	for _, n := range names {
		if n != "" && !hasName(members, n) {
			return false, members
		}
	}
	return len(members) > 0, members
}

// unitGUIDOf reads the hire's guid: the party roster first (it carries the
// guids), then the units model by name (a server that sends names).
func (p *Provisioner) unitGUIDOf(ctx context.Context, name string) string {
	if g := p.partyGUIDOf(ctx, name); g != "" {
		return g
	}
	return p.unitGUIDOfName(ctx, name)
}

// unitGUIDOfName reads the character's guid from the units model only: a
// caller that just polled the party roster does not ask it again (each roster
// call would spend a fresh timeout).
func (p *Provisioner) unitGUIDOfName(ctx context.Context, name string) string {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	units, err := p.Client.Units(tctx, 60)
	if err != nil {
		return ""
	}
	for _, u := range units {
		if strings.EqualFold(u.Name, name) {
			return normGUIDOf(u.GUID)
		}
	}
	return ""
}

// startRevive is the sweep's start raise: a bench character already dead when
// the sweep started has no teardown of this run to revive it, so the sweep
// raises it before its first trial with the teardown's own `.tb revive` and
// alive read-back (teardown.go reviveProvenDead), once per sweep. A live
// character sends nothing; an unreadable state is no proof of death, sends
// nothing either, and does not spend the sweep's one attempt, so a later trial
// reads the character again. The caller refuses the trial when the raise
// fails, so no hurt or equip follows on a corpse. Outside a sweep (nil set) no
// start raise happens: the per-trial rules stand.
func (p *Provisioner) startRevive(ctx context.Context, name string) (bool, string) {
	if p.SweepStart == nil || p.SweepStart.spent(name) {
		return true, ""
	}
	if p.TB == nil {
		p.SweepStart.spend(name)
		return true, ""
	}
	// The attempt is spent only on a readable state: an unreadable read is no
	// proof either way, so it sends nothing and leaves the sweep's one raise
	// for a later trial that can read the character.
	bots, err := p.TB.State(ctx, name)
	if err != nil {
		return true, ""
	}
	dead, found := false, false
	for _, b := range bots {
		if strings.EqualFold(b.Name, name) {
			dead, found = b.State == "dead", true
			break
		}
	}
	if !found {
		return true, ""
	}
	p.SweepStart.spend(name)
	if !dead {
		return true, ""
	}
	wait, poll := p.reviveTimes()
	// The read that proved the death is the proof this raise acts on: no
	// second death read stands between it and `.tb revive`, so a dropped read
	// cannot spend the sweep's one raise without sending the command.
	return reviveProvenDead(ctx, p.TB, p.Ledger, name, wait, poll)
}

// reviveTimes bounds the alive read-back of a bench raise (ReviveWait and
// RevivePoll), with the defaults the sweep start has always used.
func (p *Provisioner) reviveTimes() (time.Duration, time.Duration) {
	wait, poll := p.ReviveWait, p.RevivePoll
	if wait <= 0 {
		wait = 6 * time.Second
	}
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	return wait, poll
}

// raiseBench raises a bench bot before one of its gear or hurt steps with the
// module's own `.tb revive`, proved alive by `.tb state`. Without force only a
// state read that says dead sends the revive; with force (the step's own answer
// said dead, which outranks a state read that says alive) it is sent at once.
// It returns "" when the character is alive or nothing needed raising, else
// the reason it stays dead. Every caller is gated to the bench's own character.
func (p *Provisioner) raiseBench(ctx context.Context, name string, force bool) string {
	if p.TB == nil {
		return ""
	}
	wait, poll := p.reviveTimes()
	// The callers hand over their own context (a gear step's budget is minted
	// per call, see equipOnce), so the raise is bounded here.
	rctx, cancel := p.ctxOf(ctx)
	defer cancel()
	var ok bool
	var why string
	if force {
		ok, why = raiseForced(rctx, p.TB, p.Ledger, name, wait, poll)
	} else {
		ok, why = reviveDeadHire(rctx, p.TB, p.Ledger, name, wait, poll)
	}
	if ok {
		return ""
	}
	return why
}

// equipBench is EquipItemInstance for a bench bot. Before the equip the bot
// leaves combat (leaveCombatBench: bounded, then `.combatstop`). An answer that
// refuses the equip as in combat (EQUIP_ERR_NOT_IN_COMBAT) ends the fight once
// and sends the same equip again; a refusal that survives that, or a fight that
// cannot be ended, answers a botInCombat error and nothing more is sent. The
// dead rule (equipBenchRaised) is unchanged.
func (p *Provisioner) equipBench(ctx context.Context, name, guid string) (tbcmd.EquipReport, error) {
	if ic := p.stuckErr(name); ic != nil {
		return tbcmd.EquipReport{}, ic
	}
	if why := p.leaveCombatBench(ctx, name); why != "" {
		return tbcmd.EquipReport{}, p.markStuck(name, why, nil)
	}
	eres, err := p.equipBenchRaised(ctx, name, guid)
	if botCombatRefusal(err, eres.Why) {
		if why := p.endBenchFight(ctx, name); why != "" {
			// The fight may be one the client's unit model cannot see (a hire
			// left beyond 100 yd), so `.combatstop` cannot name it: wait its
			// own state out, then send the one retry (smoke 7 row 1).
			if why2 := p.waitHireStateOutOfCombatPhase(ctx, name); why2 != "" {
				return eres, p.markStuck(name, why2, err)
			}
		}
		eres, err = p.equipBenchRaised(ctx, name, guid)
		if botCombatRefusal(err, eres.Why) && p.hireInCombatNow(ctx, name) {
			return eres, p.markStuck(name, "still refused as in combat after the wait", err)
		}
	}
	return p.equipAlreadyWorn(ctx, name, guid, eres, err)
}

// equipAlreadyWorn turns a refused or unanswered equip into the proven state
// "already worn" when a fresh gear read shows that exact instance on the body.
// The bot's own item-push poll wears a bag copy by itself, and the equip runs
// after the combat wait (up to 60 s), so the copy the caller read in the bags
// can be on the character before the command is sent: the module then answers
// not-in-bags and the goal of the call, the instance worn, already holds.
// Only a read of the named instance proves it; a dead or fighting character
// keeps its own answer (nothing is claimed on it).
func (p *Provisioner) equipAlreadyWorn(ctx context.Context, name, guid string, eres tbcmd.EquipReport, err error) (tbcmd.EquipReport, error) {
	if err == nil && eres.Result == "equipped" {
		return eres, nil
	}
	if _, ok := asBotNotRaised(err); ok {
		return eres, err
	}
	if _, ok := asBotInCombat(err); ok {
		return eres, err
	}
	slots, serr := p.gearSlots(ctx, name)
	if serr != nil {
		return eres, err
	}
	slot, worn := wornSlotByGUID(slots, guid)
	if !worn {
		return eres, err
	}
	if p.Ledger != nil {
		p.Ledger.Add(map[string]any{"kind": "equip_already_worn", "bot": name, "item_guid": guid,
			"slot": slot, "answer": eres.Result, "why": eres.Why, "error": errText(err)})
	}
	return tbcmd.EquipReport{Bot: name, GUID: guid, HasGUID: true, Result: "equipped",
		Worn: guid, HasWorn: true, Slot: slot, HasSlot: true}, nil
}

// equipBenchRaised is one equip with the dead rule: an answer that refuses the
// equip because the bot is dead raises it once (forced) and sends the same
// equip again. A bot that cannot be raised answers a botNotRaised error and
// nothing is put on it.
func (p *Provisioner) equipBenchRaised(ctx context.Context, name, guid string) (tbcmd.EquipReport, error) {
	eres, err := p.equipOnce(ctx, name, guid)
	if !botDeadRefusal(err, eres.Why) {
		return eres, err
	}
	if why := p.raiseBench(ctx, name, true); why != "" {
		return eres, &botNotRaised{Name: name, Why: why, Cause: err}
	}
	return p.equipOnce(ctx, name, guid)
}

// equipOnce, unequipOnce and removeOnce send one gear step on a fresh
// per-step context (ctxOf): the caller's context is never the step's budget,
// so the combat wait that runs before the step cannot spend it.
func (p *Provisioner) equipOnce(ctx context.Context, name, guid string) (tbcmd.EquipReport, error) {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	return p.TB.EquipItemInstance(tctx, name, guid)
}

func (p *Provisioner) unequipOnce(ctx context.Context, name, guid string) (tbcmd.UnequipResult, []string, error) {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	return p.TB.UnequipItemInstance(tctx, name, guid)
}

func (p *Provisioner) removeOnce(ctx context.Context, name, guid string) (tbcmd.RemoveInstanceResult, []string, error) {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	return p.TB.RemoveItemInstance(tctx, name, guid)
}

// unequipBench is UnequipItemInstance for a bench bot, with equipBench's fight
// rule (leaveCombatBench, then one combat end and one retry on a refusal as in
// combat) and the dead rule of unequipBenchRaised.
func (p *Provisioner) unequipBench(ctx context.Context, name, guid string) (tbcmd.UnequipResult, []string, error) {
	if ic := p.stuckErr(name); ic != nil {
		return tbcmd.UnequipResult{}, nil, ic
	}
	if why := p.leaveCombatBench(ctx, name); why != "" {
		return tbcmd.UnequipResult{}, nil, p.markStuck(name, why, nil)
	}
	ures, lines, err := p.unequipBenchRaised(ctx, name, guid)
	if !botCombatRefusal(err, ures.Why, strings.Join(lines, " ")) {
		return ures, lines, err
	}
	if why := p.endBenchFight(ctx, name); why != "" {
		// The fight may be one the client's unit model cannot see (a hire left
		// beyond 100 yd), so `.combatstop` cannot name it: wait its own state
		// out, then send the one retry (smoke 7 row 1).
		if why2 := p.waitHireStateOutOfCombatPhase(ctx, name); why2 != "" {
			return ures, lines, p.markStuck(name, why2, err)
		}
	}
	ures, lines, err = p.unequipBenchRaised(ctx, name, guid)
	if botCombatRefusal(err, ures.Why, strings.Join(lines, " ")) && p.hireInCombatNow(ctx, name) {
		return ures, lines, p.markStuck(name, "still refused as in combat after the wait", err)
	}
	return ures, lines, err
}

// unequipBenchRaised is one unequip with the dead rule: a move refused as dead
// raises the bot once and is sent again.
func (p *Provisioner) unequipBenchRaised(ctx context.Context, name, guid string) (tbcmd.UnequipResult, []string, error) {
	ures, lines, err := p.unequipOnce(ctx, name, guid)
	if !botDeadRefusal(err, ures.Why, strings.Join(lines, " ")) {
		return ures, lines, err
	}
	if why := p.raiseBench(ctx, name, true); why != "" {
		return ures, lines, &botNotRaised{Name: name, Why: why, Cause: err}
	}
	return p.unequipOnce(ctx, name, guid)
}

const removeRefusalWait = 10 * time.Second

func (p *Provisioner) removeRefusalWaitOf() time.Duration {
	if p.CombatWait > 0 && p.CombatWait < removeRefusalWait {
		return p.CombatWait
	}
	return removeRefusalWait
}

func isNoSuchItemErr(err error) bool {
	return err != nil && tbcmd.IsRefusal(err) && strings.Contains(strings.ToLower(err.Error()), "no-such-item")
}

// hireInCombatNow reports whether name is currently in combat according to its
// unit row or `.tb state`.
func (p *Provisioner) hireInCombatNow(ctx context.Context, name string) bool {
	if p.Client != nil {
		if guid := p.benchGUIDOf(ctx, name); guid != "" {
			tctx, cancel := p.boundedOf(ctx)
			u, uerr := p.Client.Unit(tctx, guid)
			cancel()
			if uerr == nil {
				return u.InCombat
			}
		}
	}
	fighting, readable := p.hireStateFight(ctx, name)
	return readable && fighting
}

// waitBenchCalmAndAlive waits up to wait (~10 s) for name to be alive (raising
// via `.tb revive` if dead) and out of combat (polling Unit / `.tb state`, and
// running `.combatstop` if combat persists). Returns true once the bot reads
// calm and alive (or its state cannot be read), false if a fight outlasts wait
// or a dead bot cannot be raised.
func (p *Provisioner) waitBenchCalmAndAlive(ctx context.Context, name string, wait time.Duration) (bool, string) {
	cctx, cancel := p.combatCtx(ctx)
	defer cancel()
	if p.TB != nil {
		if bots, err := p.TB.State(cctx, name); err == nil {
			for _, b := range bots {
				if strings.EqualFold(b.Name, name) && b.State == "dead" {
					if why := p.raiseBench(cctx, name, true); why != "" {
						return false, why
					}
					break
				}
			}
		}
	}
	guid := ""
	if p.Client != nil {
		guid = p.benchGUIDOf(cctx, name)
	}
	deadline := time.Now().Add(wait)
	for {
		if cctx.Err() != nil {
			return false, cctx.Err().Error()
		}
		if p.TB != nil {
			if bots, err := p.TB.State(cctx, name); err == nil {
				for _, b := range bots {
					if strings.EqualFold(b.Name, name) && b.State == "dead" {
						if why := p.raiseBench(cctx, name, true); why != "" {
							return false, why
						}
						break
					}
				}
			}
		}
		inCombat := false
		readable := false
		if p.Client != nil && guid != "" {
			tctx, tcancel := p.boundedOf(cctx)
			u, uerr := p.Client.Unit(tctx, guid)
			tcancel()
			if uerr == nil {
				readable = true
				inCombat = u.InCombat
			}
		}
		if !readable {
			fighting, stateReadable := p.hireStateFight(cctx, name)
			readable = stateReadable
			inCombat = fighting
		} else if !inCombat {
			if fighting, stateReadable := p.hireStateFight(cctx, name); stateReadable && fighting {
				inCombat = true
			}
		}
		if !readable || !inCombat {
			return true, ""
		}
		if !time.Now().Before(deadline) {
			if why := p.endBenchFight(cctx, name); why == "" {
				return true, ""
			}
			return false, fmt.Sprintf("%s is still in combat after a %.0f s wait", name, wait.Seconds())
		}
		if sleepCtx(cctx, p.combatPollOf()); cctx.Err() != nil {
			return false, cctx.Err().Error()
		}
	}
}

// removeBench is RemoveItemInstance for a bench bot, with equipBench's fight
// rule, the dead rule of removeBenchRaised, and a bounded out-of-combat/alive
// wait + retry on any other refusal before returning it.
func (p *Provisioner) removeBench(ctx context.Context, name, guid string) (tbcmd.RemoveInstanceResult, []string, error) {
	if ic := p.stuckErr(name); ic != nil {
		return tbcmd.RemoveInstanceResult{}, nil, ic
	}
	if why := p.leaveCombatBench(ctx, name); why != "" {
		return tbcmd.RemoveInstanceResult{}, nil, p.markStuck(name, why, nil)
	}
	res, lines, err := p.removeBenchRaised(ctx, name, guid)
	if err == nil || errors.Is(err, tbcmd.ErrRemoveItemInstanceUnsupported) || isNoSuchItemErr(err) {
		return res, lines, err
	}
	if botCombatRefusal(err, strings.Join(lines, " ")) {
		if why := p.endBenchFight(ctx, name); why != "" {
			// The fight may be one the client's unit model cannot see (a hire
			// left beyond 100 yd), so `.combatstop` cannot name it: wait its own
			// state out, then send the one retry (smoke 7 row 1: the teardown's
			// kit removal was refused `cannot-unequip` for a hire 1236 yd away).
			if why2 := p.waitHireStateOutOfCombatPhase(ctx, name); why2 != "" {
				return res, lines, p.markStuck(name, why2, err)
			}
		}
		if p.TB != nil {
			if bots, serr := p.TB.State(ctx, name); serr == nil {
				for _, b := range bots {
					if strings.EqualFold(b.Name, name) && b.State == "dead" {
						if why := p.raiseBench(ctx, name, true); why != "" {
							return res, lines, &botNotRaised{Name: name, Why: why, Cause: err}
						}
						break
					}
				}
			}
		}
		res, lines, err = p.removeBenchRaised(ctx, name, guid)
		if err != nil && botCombatRefusal(err, strings.Join(lines, " ")) {
			if p.hireInCombatNow(ctx, name) {
				return res, lines, p.markStuck(name, "still refused as in combat after the wait", err)
			}
		}
		return res, lines, err
	}
	if tbcmd.IsRefusal(err) {
		if ok, why := p.waitBenchCalmAndAlive(ctx, name, p.removeRefusalWaitOf()); !ok {
			if why != "" {
				return res, lines, fmt.Errorf("%w (%s)", err, why)
			}
			return res, lines, err
		}
		res, lines, err = p.removeBenchRaised(ctx, name, guid)
	}
	return res, lines, err
}

// removeBenchRaised is one removal with the dead rule.
func (p *Provisioner) removeBenchRaised(ctx context.Context, name, guid string) (tbcmd.RemoveInstanceResult, []string, error) {
	res, lines, err := p.removeOnce(ctx, name, guid)
	if !botDeadRefusal(err, strings.Join(lines, " ")) {
		return res, lines, err
	}
	if why := p.raiseBench(ctx, name, true); why != "" {
		return res, lines, &botNotRaised{Name: name, Why: why, Cause: err}
	}
	return p.removeOnce(ctx, name, guid)
}

// Combat rule of the bench's gear steps. The core refuses an armor or shield
// change in a fight (EQUIP_ERR_NOT_IN_COMBAT) and the module answers an
// unequip or removal of a fighting bot the same way ("cannot-unequip"), so a
// bench character still in combat must leave it before its gear is touched.
// Only the bench's own characters are ended, with `.combatstop <name>` through
// the guard (the closed set refuses any guid outside the trial's scope).

// gearCombatWaitOf bounds the wait for a bench character to leave combat before
// one gear step: 60 s, or CombatWait when a test sets it.
func (p *Provisioner) gearCombatWaitOf() time.Duration {
	if p.CombatWait > 0 {
		return p.CombatWait
	}
	return 60 * time.Second
}

// combatProofOf bounds the wait that proves a `.combatstop` took, polling the
// character's own combat state: 20 s (fightEndWait), or CombatWait when a test
// sets it.
func (p *Provisioner) combatProofOf() time.Duration {
	if p.CombatWait > 0 {
		return p.CombatWait
	}
	return fightEndWait
}

// botCombatRefusal reports a gear step refused because the character is in
// combat: the core's EQUIP_ERR_NOT_IN_COMBAT, or the module's "cannot-unequip"
// answer to an unequip or removal of a fighting bot. The error and the answer
// lines are read together.
func botCombatRefusal(err error, texts ...string) bool {
	parts := append([]string{}, texts...)
	if err != nil {
		parts = append(parts, err.Error())
	}
	low := strings.ToLower(strings.Join(parts, " "))
	return strings.Contains(low, "not_in_combat") || strings.Contains(low, "cannot-unequip")
}

// benchGUIDOf is a bench character's guid: the setup's own table first, then
// the party roster, then the units in view ("" when none of them has it).
func (p *Provisioner) benchGUIDOf(ctx context.Context, name string) string {
	guid := p.charGUID(name)
	if guid == "" {
		guid = p.partyGUIDOf(ctx, name)
	}
	if guid == "" {
		guid = p.unitGUIDOf(ctx, name)
	}
	return guid
}

// combatCtx is the context of one combat phase (the wait, the `.combatstop`
// and its proof read): a context of its own, never the budget of a gear step.
// Its budget is the longest wait plus the proof read plus two calls, and it
// starts from the teardown's fresh base when Step is set, like ctxOf.
func (p *Provisioner) combatCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	base, baseCancel := ctx, context.CancelFunc(func() {})
	if p.Step != nil {
		base, baseCancel = p.Step()
	}
	wait := p.gearCombatWaitOf()
	if w := p.combatWaitOf(); w > wait {
		wait = w
	}
	if w := p.teardownCombatWaitOf(); w > wait {
		wait = w
	}
	cctx, cancel := context.WithTimeout(base, wait+p.combatProofOf()+2*p.timeoutOf())
	return cctx, func() { cancel(); baseCancel() }
}

// boundedOf bounds one call by the step timeout under ctx itself: unlike ctxOf
// it never swaps ctx for the teardown's fresh base, so a combat phase that ran
// out of its own budget stops reading instead of looping on a new context.
func (p *Provisioner) boundedOf(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, p.timeoutOf())
}

// waitBenchOutOfCombat polls the serve's unit row of guid for at most wait,
// under ctx (a combat phase context, combatCtx). It returns (true, true) when
// the row still reads in combat at the deadline, (false, true) when it reads
// out of combat, and (false, false) when no row can be read (or ctx ended): no
// proof of a fight, so nothing is waited out.
func (p *Provisioner) waitBenchOutOfCombat(ctx context.Context, guid string, wait time.Duration) (bool, bool) {
	deadline := time.Now().Add(wait)
	for {
		if ctx.Err() != nil {
			return false, false
		}
		tctx, cancel := p.boundedOf(ctx)
		u, err := p.Client.Unit(tctx, guid)
		cancel()
		if err != nil {
			return false, false
		}
		if !u.InCombat {
			return false, true
		}
		if !time.Now().Before(deadline) {
			return true, true
		}
		if sleepCtx(ctx, p.combatPollOf()); ctx.Err() != nil {
			return false, false
		}
	}
}

// hireCombatWaitOf bounds the wait for a hire to leave combat read from its own
// state (used when the client's unit model does not hold it): 20 s, or
// CombatWait when a test sets it.
func (p *Provisioner) hireCombatWaitOf() time.Duration {
	if p.CombatWait > 0 {
		return p.CombatWait
	}
	return hireCombatWait
}

// hireStateFight reads the hire's own `.tb state` row under ctx: whether it
// fights and whether a row for it was read at all.
func (p *Provisioner) hireStateFight(ctx context.Context, name string) (bool, bool) {
	if p.TB == nil {
		return false, false
	}
	tctx, cancel := p.boundedOf(ctx)
	defer cancel()
	return hireStateFight(tctx, p.TB, name)
}

// waitHireStateOutOfCombat polls a hire's own `.tb state` out of combat for
// hireCombatWaitOf. It returns "" when the hire reads out of combat, or when no
// state row can be read (no proof of a fight: the step's own answer decides),
// else the reason the fight is still on. The read works at any distance: the
// client's unit model holds 100 yd, and smoke 7's row 1 hire stood 1236 yd away
// when every gear step was refused as in combat.
func (p *Provisioner) waitHireStateOutOfCombat(ctx context.Context, name string) string {
	wait := p.hireCombatWaitOf()
	deadline := time.Now().Add(wait)
	var res fightCauseResult
	ended := false
	for {
		fighting, readable := p.hireStateFight(ctx, name)
		switch {
		case !readable:
			return ""
		case !fighting:
			return ""
		}
		if !ended {
			// The first read in combat ends the fight by its cause, not by the
			// wait: the creatures that keep it on are killed, and a character
			// whose guid is known gets `.combatstop` (fightcause.go).
			ended = true
			res = p.endFightByCause(ctx, name, true)
			continue
		}
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			break
		}
		sleepCtx(ctx, p.combatPollOf())
	}
	return fmt.Sprintf("%s is still in combat after a %.0f s wait; its own state reads combat, so the gear move is not proved%s",
		name, wait.Seconds(), stillAttacking(ctx, p.Client, p.Guard, res))
}

// endFightByCause is the first step of a bench fight end: it names the
// character to the guard when its guid is known, kills every creature that
// keeps the fight on (fightcause.go) and, when stop is set, sends `.combatstop`
// for the character. The caller's own wait proves the end.
func (p *Provisioner) endFightByCause(ctx context.Context, name string, stop bool) fightCauseResult {
	var res fightCauseResult
	if p.Client == nil || p.Guard == nil {
		return res
	}
	guid := p.benchGUIDOf(ctx, name)
	if guid != "" {
		p.Guard.AddBench(guid)
	}
	res = removeFightCauses(ctx, p.Client, p.Guard)
	if stop && guid != "" {
		gctx, cancel := p.boundedOf(ctx)
		if err := p.Guard.Send(gctx, "combatstop", TargetHire, guid, name); err != nil {
			p.Guard.Logf(".combatstop %s: %v", name, err)
		}
		cancel()
	}
	return res
}

// waitHireStateOutOfCombatPhase runs waitHireStateOutOfCombat on a combat phase
// context of its own, outside the gear step's budget (combatCtx).
func (p *Provisioner) waitHireStateOutOfCombatPhase(ctx context.Context, name string) string {
	cctx, cancel := p.combatCtx(ctx)
	defer cancel()
	return p.waitHireStateOutOfCombat(cctx, name)
}

// leaveCombatBench is the gear steps' fight rule: a bench character still in
// combat is waited on for gearCombatWaitOf and then ended (endBenchCombat). It
// returns "" when the character reads out of combat, or when no guid or row can
// be read and its own state cannot be read either (no proof of a fight: the
// step's own answer decides), else the reason the fight is still on. The wait
// and the end run on their own context (combatCtx), outside any gear step's
// budget. A character the client's unit model does not hold (beyond 100 yd: a
// hire left where its master stood before the arena teleport) is read from its
// own `.tb state`, which answers wherever it stands.
func (p *Provisioner) leaveCombatBench(ctx context.Context, name string) string {
	if p.Client == nil {
		return ""
	}
	cctx, cancel := p.combatCtx(ctx)
	defer cancel()
	guid := p.benchGUIDOf(cctx, name)
	if guid == "" {
		return p.waitHireStateOutOfCombat(cctx, name)
	}
	p.endFightAtOnce(cctx, name, guid)
	inCombat, readable := p.waitBenchOutOfCombat(cctx, guid, p.gearCombatWaitOf())
	if !readable {
		return p.waitHireStateOutOfCombat(cctx, name)
	}
	if !inCombat {
		return ""
	}
	return p.endBenchCombat(cctx, name, guid)
}

// endFightAtOnce ends a bench character's fight by its cause before any wait:
// when its unit row reads in combat, the creatures that keep it on are killed
// (endFightByCause); the wait that follows proves the end, and endBenchCombat
// sends `.combatstop` if it does not come. A row that cannot be read, or reads
// calm, sends nothing.
func (p *Provisioner) endFightAtOnce(ctx context.Context, name, guid string) {
	if p.Client == nil || p.Guard == nil || guid == "" {
		return
	}
	tctx, cancel := p.boundedOf(ctx)
	u, err := p.Client.Unit(tctx, guid)
	cancel()
	if err != nil || !u.InCombat {
		return
	}
	p.endFightByCause(ctx, name, false)
}

// endBenchFight ends a bench character's fight after a gear step was refused as
// in combat: one `.combatstop` and the proof read (endBenchCombat), on a combat
// phase context of its own. The caller sends the step once more only when it
// returns "".
func (p *Provisioner) endBenchFight(ctx context.Context, name string) string {
	if p.Client == nil {
		return "no unit client, so the fight cannot be read or ended"
	}
	cctx, cancel := p.combatCtx(ctx)
	defer cancel()
	guid := p.benchGUIDOf(cctx, name)
	if guid == "" {
		return "the character's guid is unknown, so .combatstop cannot be scoped to it"
	}
	return p.endBenchCombat(cctx, name, guid)
}

// endBenchCombat sends `.combatstop <name>` through the guard (CombatStop on
// that one character; the guard's hire scope refuses any other guid) and proves
// the end with the unit row. ctx is a combat phase context (combatCtx). "" means
// the row reads out of combat afterwards; anything else is the reason the fight
// is not proved over.
func (p *Provisioner) endBenchCombat(ctx context.Context, name, guid string) string {
	if p.Guard == nil {
		return "no GM guard is wired, so .combatstop cannot be sent"
	}
	// The provisioner handles bench characters only, so the guid is the
	// bench's own; the guard needs it named before it sends the line.
	p.Guard.AddBench(guid)
	// The fight ends by removing its cause first: every creature that keeps
	// it on is killed (fightcause.go), then `.combatstop`, then the wait. The
	// cheap unit-row read comes first, so a character that already reads calm
	// pays one row read and no kill pass.
	var res fightCauseResult
	if fightCauseNeeded(ctx, p.Client, guid) {
		res = removeFightCauses(ctx, p.Client, p.Guard)
	}
	gctx, cancel := p.boundedOf(ctx)
	err := p.Guard.Send(gctx, "combatstop", TargetHire, guid, name)
	cancel()
	if err != nil {
		return ".combatstop " + name + ": " + err.Error()
	}
	still, readable := p.waitFightOver(ctx, name, guid, p.combatProofOf())
	switch {
	case !readable:
		return "the unit row cannot be read after .combatstop, so the end is not proved"
	case still:
		return "still in combat after .combatstop" + stillAttacking(ctx, p.Client, p.Guard, res)
	}
	return ""
}

// waitFightOver polls the character's own combat state for at most wait: the
// serve's unit row of guid and its own `.tb state`. It returns (true, true)
// when either still reads combat at the deadline, (false, true) when every
// readable source reads out of combat, and (false, false) when none can be
// read. A unit row alone is not the whole proof: smoke 9 had a character whose
// own state read combat while its row did not.
func (p *Provisioner) waitFightOver(ctx context.Context, name, guid string, wait time.Duration) (bool, bool) {
	deadline := time.Now().Add(wait)
	for {
		if ctx.Err() != nil {
			return false, false
		}
		rowFight, rowOK := false, false
		tctx, cancel := p.boundedOf(ctx)
		u, err := p.Client.Unit(tctx, guid)
		cancel()
		if err == nil {
			rowOK, rowFight = true, u.InCombat
		}
		// The own state is read only when the row does not already say combat:
		// a row in combat decides the poll, and a state read costs a module call.
		stFight, stOK := false, false
		if !(rowOK && rowFight) {
			stFight, stOK = p.hireStateFight(ctx, name)
			if !rowOK && !stOK {
				return false, false
			}
			if !rowFight && !(stOK && stFight) {
				return false, true
			}
		}
		if !time.Now().Before(deadline) {
			return true, true
		}
		if sleepCtx(ctx, p.fightPollOf()); ctx.Err() != nil {
			return false, false
		}
	}
}

// fightPollOf is one poll step of waitFightOver: the short fightPoll, or
// CombatPoll when a test sets it.
func (p *Provisioner) fightPollOf() time.Duration {
	if p.CombatPoll > 0 {
		return p.CombatPoll
	}
	return fightPoll
}

// teardownCombatWaitOf bounds the trial teardown's wait for a fight to end: the
// teardownCombatWait constant, or CombatWait when a test sets it.
func (p *Provisioner) teardownCombatWaitOf() time.Duration {
	if p.CombatWait > 0 {
		return p.CombatWait
	}
	return teardownCombatWait
}

// teardownCombatWait bounds the trial teardown's wait for a bench character to
// leave the fight the bench itself started, once the trial's own summons are
// killed (smoke 5, 2026-12-03: tank-warrior-two-bot-tanks was still in combat
// at the kit removal, which the module refuses while the character fights).
const teardownCombatWait = 30 * time.Second

// settleBenchCombat is the trial teardown's fight end before any gear move. The
// runner kills the trial's own summons first (they are the bench's units); this
// polls the character's own unit row until it reads out of combat for at most
// teardownCombatWait. "" means the row reads out of combat, or no row can be
// read (no proof of a fight: the gear step's own rule decides). A fight that
// outlasts the bound is only reported here: the gear step keeps today's rule on
// it (its own 60 s wait, one `.combatstop`, then the mark and the kept journal),
// so a fight that ends a little later still gets its kit back.
func (p *Provisioner) settleBenchCombat(ctx context.Context, name string) string {
	if p.Client == nil {
		return ""
	}
	if ic := p.stuckErr(name); ic != nil {
		return ic.Error()
	}
	cctx, cancel := p.combatCtx(ctx)
	defer cancel()
	guid := p.benchGUIDOf(cctx, name)
	if guid == "" {
		return p.settleStateCombat(cctx, name)
	}
	inCombat, readable := p.waitBenchOutOfCombat(cctx, guid, p.teardownCombatWaitOf())
	if !readable {
		// The client's unit model holds 100 yd: a hire left beyond it (smoke 7
		// row 1: 1236 yd) is read from its own state, so the settle row does not
		// claim a calm the gear step is about to be refused for.
		return p.settleStateCombat(cctx, name)
	}
	if !inCombat {
		return ""
	}
	return fmt.Sprintf("%s is still in combat after the trial's summons were killed and a %.0f s wait; the gear step's own wait and .combatstop follow",
		name, p.teardownCombatWaitOf().Seconds())
}

// settleStateCombat is settleBenchCombat's own-state read: it waits the hire's
// `.tb state` out of combat and reports the same reason a still-fighting row
// does. "" means the state reads out of combat or cannot be read.
func (p *Provisioner) settleStateCombat(ctx context.Context, name string) string {
	if why := p.waitHireStateOutOfCombat(ctx, name); why != "" {
		return fmt.Sprintf("%s is still in combat after the trial's summons were killed and a %.0f s state wait; the gear step's own wait follows",
			name, p.hireCombatWaitOf().Seconds())
	}
	return ""
}

// markStuck records that name's fight could not be ended and returns the
// botInCombat answer for the step that found out. Every later gear step on the
// same character answers it at once (stuckErr): nothing is waited on or sent
// again, and the callers keep their journal records as for the first answer.
func (p *Provisioner) markStuck(name, why string, cause error) *botInCombat {
	p.stuckMu.Lock()
	if p.stuck == nil {
		p.stuck = map[string]string{}
	}
	p.stuck[strings.ToLower(name)] = why
	p.stuckMu.Unlock()
	return &botInCombat{Name: name, Why: why, Cause: cause}
}

// clearStuck lifts the mark of markStuck for name (a replay of the journal is a
// new attempt at the fight end).
func (p *Provisioner) clearStuck(name string) {
	p.stuckMu.Lock()
	delete(p.stuck, strings.ToLower(name))
	p.stuckMu.Unlock()
}

// stuckErr is the botInCombat answer for a character marked by markStuck, or
// nil for one that never failed to leave combat.
func (p *Provisioner) stuckErr(name string) *botInCombat {
	p.stuckMu.Lock()
	defer p.stuckMu.Unlock()
	why, ok := p.stuck[strings.ToLower(name)]
	if !ok {
		return nil
	}
	return &botInCombat{Name: name, Why: why + "; an earlier step already failed to end the fight, so nothing more is sent"}
}

// botInCombat is a bench character a gear step could not get out of combat
// for. The step is not sent again, nothing is put back or removed on the
// character, and the caller keeps its journal records for the next setup, which
// waits the fight out (or ends it) and replays them.
type botInCombat struct {
	Name  string
	Why   string
	Cause error
}

func (e *botInCombat) Error() string {
	msg := e.Name + " is still in combat and cannot be taken out of it (" + e.Why + ")"
	if e.Cause != nil {
		msg += ": " + e.Cause.Error()
	}
	return msg
}

func (e *botInCombat) Unwrap() error { return e.Cause }

// asBotInCombat reports whether err is, or wraps, a botInCombat.
func asBotInCombat(err error) (*botInCombat, bool) {
	var ic *botInCombat
	if errors.As(err, &ic) {
		return ic, true
	}
	return nil, false
}

// hurtBench is FreeTextHurt for a bench bot, with equipBench's rule.
func (p *Provisioner) hurtBench(ctx context.Context, name string, pct uint8) ([]string, error) {
	wait, poll := p.reviveTimes()
	return hurtRaised(ctx, p.TB, p.Ledger, name, pct, wait, poll)
}

// ensureAlive raises a hire the previous trial left dead and helps a live one
// to full health. A corpse cannot be provisioned: the core refuses every heal
// and equip on it. A hire the state reads dead is raised with the bench's own
// `.tb revive` before its heal (raiseBench), and a hire that cannot be raised
// ends the setup INVALID with "character dead at setup", its gear records kept
// for the next setup. A heal the module refuses as dead raises the hire once
// (hurtBench). An unproved state is no licence to hurt the character.
func (p *Provisioner) ensureAlive(ctx context.Context, name string) map[string]any {
	dead, known := false, false
	if bots, err := p.TB.State(ctx, name); err == nil {
		for _, b := range bots {
			if strings.EqualFold(b.Name, name) {
				dead, known = b.State == "dead", true
				break
			}
		}
	}
	if !known {
		// No readable row is no proof of death and no licence to send a hurt
		// at the character: the setup refuses instead of mutating a character
		// whose life it cannot prove.
		return rowOf("bot_present", false, name, "character state unproved at setup: .tb state "+name+
			" named no readable row, so the bench does not hurt or equip it")
	}
	if dead {
		// The raise comes before the heal: a corpse refuses it and every equip.
		rctx, rcancel := p.ctxOf(ctx)
		why := p.raiseBench(rctx, name, false)
		rcancel()
		if why != "" {
			return rowOf("bot_present", false, name, "character dead at setup: "+name+
				" is dead (.tb state) and cannot be revived ("+why+"); the trial is INVALID and its gear records are kept for the next setup")
		}
	}
	hctx, hcancel := p.ctxOf(ctx)
	_, err := p.hurtBench(hctx, name, 100)
	hcancel()
	if err != nil && !IsNoReply(err) {
		if nr, ok := asBotNotRaised(err); ok {
			return rowOf("bot_present", false, name, "character dead at setup: "+nr.Error()+
				"; the trial is INVALID and its gear records are kept for the next setup")
		}
		return rowOf("bot_present", false, name, ".tb hurt "+name+" 100: "+err.Error())
	}
	sctx, scancel := p.ctxOf(ctx)
	defer scancel()
	bots, err := p.TB.State(sctx, name)
	if err != nil {
		return rowOf("bot_present", false, name, ".tb state "+name+" after the heal: "+err.Error())
	}
	for _, b := range bots {
		if strings.EqualFold(b.Name, name) {
			if b.State == "dead" {
				return rowOf("bot_present", false, name, "character dead at setup: "+name+" is dead after the heal")
			}
			return nil
		}
	}
	return rowOf("bot_present", false, name, ".tb state lists no "+name)
}

// benchOwned is the one ownership gate for a party-reused character: it
// reports whether the session online under name now is one THIS bench process
// started, proved by its own session record and the module's live binding to
// that login (ownsSession). A slots-file or bot_pool name proves nothing about
// the session online now: the bench logs those names in and records each login
// it starts, so only that record (with the server's GUID and the module's
// binding still shown) makes the session the bench's to provision, revive,
// heal or clear. The record must also name the bench's own player as the
// login's master: a record of another player's session is not this bench's.
// The caller decides once, before any provisioning command, and touches
// nothing on a character the gate refuses.
func (p *Provisioner) benchOwned(ctx context.Context, name string) (bool, string) {
	return p.ownsSession(ctx, name, p.Player)
}

// reusedUnowned is the SKIP reason of a reused party character the bench does
// not own. role names the hire (the party role the trial needs); an empty
// role reads as "the hire".
func reusedUnowned(role string) string {
	if strings.TrimSpace(role) == "" {
		role = "the hire"
	}
	return "needs a bench-owned bot: " + role + " is a reused character the bench does not own"
}

// ensureAwake raises a hire the previous trial left dead, before the kit is
// given or worn: a corpse refuses every equip (EQUIP_ERR_PLAYER_DEAD, 2 of the
// AFTER-8 rows). A state that reads dead is raised with the bench's own
// `.tb revive` (raiseBench); one that cannot be raised ends the setup INVALID
// with "character dead at setup", its gear records kept for the next setup. An
// unreadable state is no proof of death, and the equip itself answers the
// core's refusal (equipBench raises a refusal as dead). Only the state's dead
// flag is death (a live character at 1 health is alive). A cancelled context
// ends the check at once.
func (p *Provisioner) ensureAwake(ctx context.Context, name string) map[string]any {
	if cerr := ctx.Err(); cerr != nil {
		return rowOf("bot_items", false, nil, "the state read before the kit: "+cerr.Error())
	}
	rctx, cancel := p.ctxOf(ctx)
	why := p.raiseBench(rctx, name, false)
	cancel()
	if why != "" {
		return rowOf("bot_items", false, nil, "character dead at setup: "+name+
			" is dead (.tb state) and cannot be revived ("+why+"); the trial is INVALID and its gear records are kept for the next setup")
	}
	return nil
}

// waitOutOfCombatFor waits (bounded) until the hire is out of combat, proved
// by the serve's own unit row: the core refuses an armor or shield change in
// a fight (EQUIP_ERR_NOT_IN_COMBAT, 2 of the AFTER-8 rows). A guid or unit row
// that cannot be read is no proof of a fight: nothing is waited out then, and
// the equipment call itself reports the server's refusal. A fight that outlasts
// the wait gets the same end as a gear step (`.combatstop`, endBenchCombat) and
// its row is read again before the setup fails.
func (p *Provisioner) waitOutOfCombatFor(ctx context.Context, name string) string {
	if p.Client == nil {
		return ""
	}
	if ic := p.stuckErr(name); ic != nil {
		return ic.Error()
	}
	cctx, cancel := p.combatCtx(ctx)
	defer cancel()
	guid := p.benchGUIDOf(cctx, name)
	if guid == "" {
		msg := p.waitHireStateOutOfCombat(cctx, name)
		if msg != "" {
			p.markStuck(name, msg, nil)
		}
		return msg
	}
	p.endFightAtOnce(cctx, name, guid)
	inCombat, readable := p.waitBenchOutOfCombat(cctx, guid, p.combatWaitOf())
	if !readable {
		msg := p.waitHireStateOutOfCombat(cctx, name)
		if msg != "" {
			p.markStuck(name, msg, nil)
		}
		return msg
	}
	if !inCombat {
		return ""
	}
	if why := p.endBenchCombat(cctx, name, guid); why != "" {
		msg := fmt.Sprintf("%s (%s) is still in combat after %s and .combatstop did not end it (%s); nothing is equipped while a bench character fights",
			name, guid, p.combatWaitOf(), why)
		p.markStuck(name, msg, nil)
		return msg
	}
	return ""
}

// combatWaitOf is the bounded wait for a hire's state; 0 means 20 s.
func (p *Provisioner) combatWaitOf() time.Duration {
	if p.CombatWait > 0 {
		return p.CombatWait
	}
	return 20 * time.Second
}

// combatPollOf is one wait read interval; 0 means 1 s.
func (p *Provisioner) combatPollOf() time.Duration {
	if p.CombatPoll > 0 {
		return p.CombatPoll
	}
	return time.Second
}

// engineOn runs `.tb engine <bot> on` and proves engine=yes in `State`.
//
// A bench bot left inside an instance by an earlier run cannot attach the engine where it stands: the module refuses
// the catch-up teleport for a bot in an instance (`stuck=blocked:bot in an instance`, TbBotMgr.cpp), so the state never
// turns engine=yes. That is not a missing bot engine, and the live 2026-12-03 smoke lost 7 of 8 trials to it reading
// as `SKIPPED needs=bot_engine`. The bot is brought out with the module's own `.tb tele <bot> to <master>` and the
// state is read again; when it stays parked, the trial reports that as an ordinary setup failure naming the block,
// never as a capability SKIP.
func (p *Provisioner) engineOn(ctx context.Context, name string) (bool, string) {
	tctx, cancel := p.ctxOf(ctx)
	lines, err := p.TB.FreeTextEngine(tctx, name, true)
	cancel()
	if err != nil {
		p.Ledger.Add(map[string]any{"kind": "engine", "bot": name, "reply": firstLines(lines)})
		return false, ".tb engine " + name + " on: " + tbErrText(err, lines)
	}
	p.Ledger.Add(map[string]any{"kind": "engine", "bot": name, "reply": firstLines(lines)})
	// The module acks the command; the engine itself attaches on its own
	// tick. Give it a moment, then read the state: engine=no with
	// stuck=noengine is a build without the bot engine (a spike-only
	// module), a missing server capability, not a failed hire.
	var last, parked string
	escaped := false
	for range 2 {
		parked = ""
		for range 5 {
			sctx, cancelState := p.ctxOf(ctx)
			st, serr := p.TB.State(sctx, name)
			cancelState()
			if serr != nil {
				return false, ".tb state " + name + " after engine on: " + serr.Error()
			}
			for _, b := range st {
				if !strings.EqualFold(b.Name, name) {
					continue
				}
				if b.Engine {
					return true, "engine on (state engine=yes)"
				}
				last = "engine=no"
				reason := strings.ToLower(b.Stuck.Reason)
				switch {
				case b.Stuck.Kind == "blocked" && reason == "bot in an instance":
					// The bot itself stands inside an instance: a teleport to
					// its master is the module's own way out.
					parked = b.Stuck.Raw
					last = "stuck=" + b.Stuck.Raw
				case b.Stuck.Kind == "blocked" && strings.Contains(reason, "instance"):
					// The commander (or another map's instance) is the reason,
					// not the bot: a teleport could move the bot INTO the
					// dungeon its master stands in, so nothing is moved and the
					// block is a setup failure.
					return false, fmt.Sprintf("%s: the module blocks its engine (stuck=%s): the trial cannot start its engine", name, b.Stuck.Raw)
				case b.Stuck.Kind == "noengine":
					last = "engine=no, stuck=noengine"
				}
			}
			if parked != "" {
				break // only a map change releases an instance block
			}
			time.Sleep(time.Second)
		}
		if parked == "" || escaped {
			break
		}
		if strings.TrimSpace(p.Player) == "" {
			return false, fmt.Sprintf("%s is parked in an instance (stuck=%s) and no player name is known to bring it out: the trial cannot start its engine", name, parked)
		}
		tctx, cancel = p.ctxOf(ctx)
		trep, terr := p.TB.TeleTo(tctx, name, p.Player)
		cancel()
		p.Ledger.Add(map[string]any{"kind": "engine_unescape", "bot": name, "to": p.Player, "stuck": parked,
			"reply": firstLines(trep.Raw), "error": errText(terr)})
		if terr != nil {
			return false, fmt.Sprintf("%s is parked in an instance (stuck=%s); the teleport to %s was refused: %s; the trial cannot start its engine",
				name, parked, p.Player, tbErrText(terr, trep.Raw))
		}
		escaped = true
	}
	if parked != "" {
		return false, fmt.Sprintf("%s stayed parked in an instance (stuck=%s) after a teleport to %s: the trial cannot start its engine; bring the bot out of the instance",
			name, parked, p.Player)
	}
	if escaped && last == "engine=no" {
		return false, fmt.Sprintf("%s was brought out of an instance to %s, but its engine did not attach (the state stays engine=no); the trial cannot start its engine",
			name, p.Player)
	}
	return false, "SKIPPED needs=bot_engine: .tb engine " + name + " on is acknowledged, but the state stays " + last +
		" (this module build has no bot engine, so the hire runs no strategies)"
}

// ensureLevel sets the hire's level via free text and reads it back from
// the hire's own unit record (by guid). A level that cannot be read back is
// UNVERIFIED and fails the row; it is never read as 0 and never ok.
func (p *Provisioner) ensureLevel(ctx context.Context, spec BotSpec, name string) map[string]any {
	if spec.Level <= 0 {
		return nil
	}
	have, known := p.hireLevelOf(ctx, name)
	if known && have == spec.Level {
		return rowOf("bot_level", true, have, fmt.Sprintf("%s level %d (target %d)", name, have, spec.Level))
	}
	tctx, cancel := p.ctxOf(ctx)
	lines, err := p.TB.FreeTextLevel(tctx, name, uint8(min(spec.Level, 60)))
	cancel()
	if err != nil {
		p.Ledger.Add(map[string]any{"kind": "level", "bot": name, "reply": firstLines(lines)})
		return rowOf("bot_level", false, levelValue(have, known), ".tb level "+name+": "+tbErrText(err, lines))
	}
	p.Ledger.Add(map[string]any{"kind": "level", "bot": name, "reply": firstLines(lines)})
	have, known = p.hireLevelOf(ctx, name)
	if !known {
		return rowOf("bot_level", false, "unknown", fmt.Sprintf("UNVERIFIED: %s level (target %d): no level readable from the bot's own unit record or its .tb state record", name, spec.Level))
	}
	return rowOf("bot_level", have == spec.Level, have, fmt.Sprintf("%s level %d (target %d)", name, have, spec.Level))
}

// hireLevelOf reads the hire's level from the two records the bench can
// prove: the hire's own unit row and the module's own `.tb state` record.
// The unit list only covers units near the player, and provisioning runs
// before the hire is brought to the arena: a hire that logged in at a saved
// spot hundreds of yards away has no row there (AFTER-13 trials 3 and 4),
// while the module's state record names the same bot wherever it stands. A
// level the first read cannot prove is waited for (bounded: the record is
// written by the login and the tick, and a server that never writes one is
// the caller's UNVERIFIED, never a 0).
func (p *Provisioner) hireLevelOf(ctx context.Context, name string) (int, bool) {
	read := func() (int, bool) {
		if lvl, ok := p.unitLevelOf(ctx, name); ok {
			return lvl, true
		}
		return p.stateLevelOf(ctx, name)
	}
	if lvl, ok := read(); ok {
		return lvl, true
	}
	deadline := time.Now().Add(p.combatWaitOf())
	for {
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			return 0, false
		}
		sleepCtx(ctx, p.combatPollOf())
		if lvl, ok := read(); ok {
			return lvl, true
		}
	}
}

// stateLevelOf reads the hire's level from the module's own `.tb state`
// record: the row whose bot name is the hire's and whose level is above 0.
// It never matches another bot's row and never reads a missing level as 0.
func (p *Provisioner) stateLevelOf(ctx context.Context, name string) (int, bool) {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	bots, err := p.TB.State(tctx, name)
	if err != nil {
		return 0, false
	}
	for _, b := range bots {
		if strings.EqualFold(b.Name, name) && b.Level > 0 {
			return b.Level, true
		}
	}
	return 0, false
}

// levelValue is a row value for a level that may be unknown.
func levelValue(level int, known bool) any {
	if !known {
		return "unknown"
	}
	return level
}

// unitLevelOf reads the hire's level from the hire's own unit record: the
// row whose guid is the hire's (guid from the party roster). Player rows can
// carry an empty name on this client, so a nameless row is never matched by
// name and never yields a level of its own. ok is false when the level cannot
// be read (no guid, no such row, no level on it): the caller reports
// UNVERIFIED, never 0.
func (p *Provisioner) unitLevelOf(ctx context.Context, name string) (int, bool) {
	guid := p.partyGUIDOf(ctx, name)
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	units, err := p.Client.Units(tctx, 60)
	if err != nil {
		return 0, false
	}
	for _, u := range units {
		byGUID := guid != "" && normGUIDOf(u.GUID) == guid
		byName := u.Name != "" && strings.EqualFold(u.Name, name)
		if !byGUID && !byName {
			continue
		}
		if lvl, ok := numOf(u.Raw["level"]); ok && lvl > 0 {
			return int(lvl), true
		}
	}
	return 0, false
}

// ensureTrain runs `.tb train <bot>`; the talent kit's Learn proves it.
func (p *Provisioner) ensureTrain(ctx context.Context, name string) map[string]any {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	lines, err := p.TB.FreeTextTrain(tctx, name)
	p.Ledger.Add(map[string]any{"kind": "train", "bot": name, "reply": firstLines(lines)})
	if err != nil {
		return rowOf("bot_spec", false, nil, ".tb train "+name+": "+tbErrText(err, lines))
	}
	return nil
}

// ensureTalents learns the spec's talent kit through typed `Learn`
// (`learned|known` ok) and proves the spec string through the co-strategy
// read: the bot lists the wanted strategy in its `Strategies:` line.
func (p *Provisioner) ensureTalents(ctx context.Context, spec BotSpec, name string) map[string]any {
	if spec.Spec == "" {
		return nil
	}
	ids := talentKit(spec.Class, spec.Spec)
	if len(ids) == 0 {
		return rowOf("bot_spec", false, spec.Spec, "no talent kit for "+spec.Class+"/"+spec.Spec+" (specs.json): the build cannot be proven")
	}
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	rep, err := p.TB.Learn(tctx, name, ids...)
	p.Ledger.Add(map[string]any{"kind": "bot_talents", "bot": name, "spec": spec.Spec, "reply": learnSummary(rep, err)})
	if err != nil {
		if ce, ok := err.(*tbcmd.CommandError); ok {
			return rowOf("bot_spec", false, spec.Spec, ".tb learn "+name+": error "+ce.Code)
		}
		return rowOf("bot_spec", false, spec.Spec, ".tb learn "+name+": "+err.Error())
	}
	// The server's own learn record is the evidence: a spell it answers
	// `unknown` for is one it cannot hold (2026-11-25: rogue combat's copied
	// 52507), so the row is a SKIP that names the ids. `invalid` and
	// `not-learned` stay failures: the server knows the spell and refused it.
	var unknown []uint32
	for _, r := range rep.Results {
		switch r.Result {
		case "learned", "known":
		case "unknown":
			unknown = append(unknown, r.Spell)
		default:
			return rowOf("bot_spec", false, spec.Spec, fmt.Sprintf(".tb learn %s: spell %d result %s", name, r.Spell, r.Result))
		}
	}
	if len(unknown) > 0 {
		return rowOf("bot_spec", false, spec.Spec, fmt.Sprintf(
			"SKIPPED needs=bot_spec: module/core gap — .tb learn answered unknown for spell(s) %s of the %s/%s kit; this server cannot learn them",
			spellIDNames(unknown), spec.Class, spec.Spec))
	}
	return rowOf("bot_spec", true, spec.Spec, fmt.Sprintf(".tb learn %s: %d spell(s) learned|known", name, len(rep.Results)))
}

// spellIDNames renders ids as "51328 (Righteous Defense), ...": the spell's
// name from the copied spell table when it holds one, the bare id otherwise.
func spellIDNames(ids []uint32) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		key := strconv.FormatUint(uint64(id), 10)
		if name := spells.NameFor(int64(id)); name != key {
			parts[i] = key + " (" + name + ")"
		} else {
			parts[i] = key
		}
	}
	return strings.Join(parts, ", ")
}

// talentKit reads specs.json (class -> spec -> spell ids) for the kit.
func talentKit(class, spec string) []uint32 {
	raw := data.Read("specs.json")
	doc, err := pyjson.Unmarshal(raw)
	if err != nil {
		return nil
	}
	obj, _ := doc.(map[string]any)
	cls, _ := obj[strings.ToLower(class)].(map[string]any)
	if cls == nil {
		return nil
	}
	list, _ := cls[strings.ToLower(spec)].([]any)
	// The Forever overlay's kit wins for the same class and spec: a marker
	// the live server proved replaces the copied one.
	if over, err := pyjson.Unmarshal(data.ReadOverlay("specs.json")); err == nil {
		list = specOverlay(over, class, spec, list)
	}
	var out []uint32
	for _, e := range list {
		if f, ok := pyjson.Num(e); ok && f >= 1 {
			out = append(out, uint32(f))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// specOverlay returns the overlay's kit for class/spec, else base.
func specOverlay(over any, class, spec string, base []any) []any {
	oobj, ok := pyjson.Object(over)
	if !ok {
		return base
	}
	ocls, ok := pyjson.Object(oobj[strings.ToLower(class)])
	if !ok {
		return base
	}
	olist, ok := pyjson.List(ocls[strings.ToLower(spec)])
	if !ok || len(olist) == 0 {
		return base
	}
	return olist
}

// ensureBotGear covers the trial's `bot_items` row: the consumable luggage
// AND the `blue` kit read-back. Trial items (e.g. Sweet Nectar) are luggage,
// granted by free-text additem and proved to exist by typed `ItemScan`
// (exists=yes). The `blue` kit is scanned the same way, then each piece's give
// must put its own instance on the body (the server's gear read proves it; no
// `.tb equip`, which would create a copy no grant names); the row is ok ONLY
// when the scans prove every expected id and every give's copy is worn. The
// overlay carries no kit for the other classes, so a spec that wants worn
// gear returns ok=false with a SKIPPED reason: a required row that is SKIPPED
// makes the trial SKIPPED, never PASS.
func (p *Provisioner) ensureBotGear(ctx context.Context, spec BotSpec, name string) (map[string]any, error) {
	if reason, blocked := p.Blocked.Reason(name); blocked {
		return nil, &skippedTrial{needs: "bot_items",
			why: "character " + name + " is blocked by an earlier trial's teardown: " + reason + "; nothing is given on it"}
	}
	if spec.Gear == "" && len(spec.Items) == 0 {
		return nil, nil
	}
	// A character the previous trial left dead or fighting cannot wear
	// anything: the core refuses an equip on a corpse (EQUIP_ERR_PLAYER_DEAD)
	// and an armor or shield in a fight (EQUIP_ERR_NOT_IN_COMBAT). Revive it
	// and wait the fight out before the first give, so the kit is not given
	// into a body that cannot wear it (AFTER-8: 2 + 2 SKIPPED rows). The
	// ownership gate at the top of Provision/ProvisionExtras already refused
	// another party's login before this step, so this character is the
	// bench's own.
	if row := p.ensureAwake(ctx, name); row != nil {
		return rowOf("bot_items", false, nil, rowEvidence(row)), nil
	}
	if why := p.waitOutOfCombatFor(ctx, name); why != "" {
		return rowOf("bot_items", false, nil, why), nil
	}
	// What an earlier trial (or a killed run) left behind is taken back
	// before the new items go in, but only the item instances those trials'
	// grants recorded: each grant is one instance the module named, and every
	// unit of that id is the bench's because the give only went out with a
	// zero baseline. A copy no record names is never touched: not the hire's
	// own stack, not a copy that merged. A clear that cannot be proved fails
	// this row closed instead of giving into bags it cannot certify. A
	// slots-file character's earlier-run records are handled by its run start
	// (items.go's benchStart), which runs before every give and stops on a
	// leftover it cannot prove; this clear is the non-slot rule's.
	clearEv, clearOK := p.clearGivenReplayed(ctx, name)
	if !clearOK {
		p.Ledger.Add(map[string]any{"kind": "items_clear_failed", "bot": name, "evidence": clearEv})
		if pendingGrantIn(clearEv) || grantsUnreadable(clearEv) {
			// An earlier give there was never recorded, or the journal that
			// records them cannot be read: the bench cannot say what the
			// character carries, so it gives nothing more into those bags and
			// leaves them to a human. Both are SKIPs, not setup failures.
			return rowOf("bot_items", false, itemIDs(spec.Items), "SKIPPED needs=bot_items: "+clearEv), nil
		}
		if p.leftoverGrantUnits(ctx, name) {
			// The character still carries units a grant names above that
			// grant's baseline: the next trial on it would start on those
			// bags, so the trial does not start and the sweep stops.
			return rowOf("bot_items", false, itemIDs(spec.Items), "leftover trial items not cleared: "+clearEv),
				&LeftoversNotCleared{Character: name, Why: clearEv}
		}
		// The clear failed on the character's own gear (a read or a restore),
		// not on a copy left behind: the row fails the setup, and the next
		// trial may retry the cleanup.
		return rowOf("bot_items", false, itemIDs(spec.Items), "leftover trial items not cleared: "+clearEv), nil
	}
	var kit []botKitItem
	missingKit := false
	if spec.Gear != "" {
		kit = botGearKit(spec.Class, spec.Gear, spec.Level)
		missingKit = len(kit) == 0
	}
	// The run start reads the run baseline of every item id this setup will
	// give, in one pass and before any give of the run (items.go's benchStart):
	// a loot or a use between two gives must not become the baseline. It also
	// runs when the overlay has no kit: an earlier run's record on a bench
	// character must be proved clean before this row may pass, or the hire
	// would score while its bags hold items the bench cannot account for.
	if p.isBench(name) {
		ids := make([]uint32, 0, len(spec.Items)+len(kit))
		for _, id := range itemIDs(spec.Items) {
			if id != 0 { // an unknown name is reported by its own give
				ids = append(ids, id)
			}
		}
		for _, item := range kit {
			ids = append(ids, item.Entry)
		}
		if err := p.benchStart(ctx, name, ids); err != nil {
			return rowOf("bot_items", false, ids, "SKIPPED needs=bot_items: "+err.Error()), nil
		}
	}
	if missingKit {
		return rowOf("bot_items", false, kitSummary(spec),
			"SKIPPED needs=bot_items: no "+spec.Gear+" kit for "+spec.Class+" level "+itoa(spec.Level)+" in the Forever overlay (nothing scanned or equipped)"), nil
	}
	// The pre-trial gear is recorded before ANY give that can equip,
	// including a free-text item give whose module may auto-equip it: the
	// teardown proves every slot back against this read even when a journal
	// record was lost to a failed gear read around the give.
	if row := p.snapshotGearBeforeGive(ctx, name); row != nil {
		return row, nil
	}
	if kit != nil {
		return p.wearKit(ctx, spec, name, kit)
	}
	for _, item := range spec.Items {
		id := mustItemID(item.Name)
		if id == 0 {
			return rowOf("bot_items", false, nil, "no item id for "+item.Name), nil
		}
		lines, err := p.giveItem(ctx, name, item.Name, id, uint32(item.Count))
		if err != nil {
			return p.giveFailedRow(ctx, name, item.Name, nil, err, lines), grantFailure(err)
		}
	}
	row := p.scanItems(ctx, name, itemIDs(spec.Items))
	if row != nil {
		return row, nil
	}
	return rowOf("bot_items", true, len(spec.Items), ".tb itemscan proves every consumable exists"), nil
}

// giveFailedRow is the bot_items row for a refused give. A full bag gets one
// more clearing pass first (what the marks say was given), then the row says
// SKIPPED needs=bot_bag_space with the clearing evidence.
func (p *Provisioner) giveFailedRow(ctx context.Context, bot, item string, ids any, err error, lines []string) map[string]any {
	ev, ok := "", true
	if isBagsFull(err, lines) {
		ev, ok = p.ClearGiven(ctx, bot)
	}
	return itemsGiveRow(bot, item, ids, err, lines, ev, ok)
}

// botKitProficiencies are the armor and shield proficiency spells a bot kit
// needs, by class. Cloth needs none, and a hire is levelled with `.tb level`,
// which does not train armor skills on every build; a GM-levelled paladin
// had no plate, so the plate pieces answered canequip=no. `.tb learn` on the
// bot is the module's own command (the same one the talent kit uses); a
// refusal is logged and the equip read-back still decides.
var botKitProficiencies = map[string][]uint32{
	"paladin": {750, 9116}, // plate, shields
	"warrior": {750, 9116},
	"druid":   {9077}, // leather
	"rogue":   {9077},
}

// wearKit gives and wears one bot kit by INSTANCE: each give's own copy is
// the piece that goes on. A give whose slot was free is already worn by the
// give (the server's own `.tb gear show` names that instance); a give whose
// slot was taken stays in the bags and is worn with `.tb equip <bot> guid
// <guid>`, which the module answers with the piece it displaced (the hire's
// own). Both facts are recorded on the grant, so the teardown can take the
// bench's copy off by that instance and put the hire's piece back before the
// run baseline removes the bench's units. No `.tb equip ... replace` is sent:
// it would create a second copy no grant names.
func (p *Provisioner) wearKit(ctx context.Context, spec BotSpec, name string, kit []botKitItem) (map[string]any, error) {
	// The main hand goes on first. The core refuses an off-hand piece while a
	// two-handed weapon is worn (Player::_CanEquipItem, IsTwoHandUsed:
	// EQUIP_ERR_2HANDED_EQUIPPED), and a kit with a shield must therefore name
	// the one-handed main-hand it is paired with: equipping that piece by its
	// own instance displaces the hire's own two-hander into the bags (the
	// grant records it, the teardown puts it back) and frees the off hand. The
	// order is set here, not by the JSON a kit happens to be written in.
	kit = orderedKitWear(kit)
	ids := make([]uint32, 0, len(kit))
	for _, item := range kit {
		ids = append(ids, item.Entry)
	}
	if spells := botKitProficiencies[strings.ToLower(spec.Class)]; len(spells) > 0 {
		tctx, cancel := p.ctxOf(ctx)
		rep, err := p.TB.Learn(tctx, name, spells...)
		cancel()
		p.Ledger.Add(map[string]any{"kind": "kit_proficiency", "bot": name, "spells": spells, "reply": learnSummary(rep, err)})
	}
	equipped, equippedByGive, equippedByCommand := 0, 0, 0
	for _, item := range kit {
		lines, gerr := p.giveItem(ctx, name, item.Name, item.Entry, 1)
		if gerr != nil {
			return p.giveFailedRow(ctx, name, item.Name, ids, gerr, lines), grantFailure(gerr)
		}
		created := p.grantedInstances(name, item.Entry)
		if len(created) != 1 {
			// An instance whose GUID no record names cannot be worn by
			// instance, and a copy by entry is a second copy no grant names.
			return rowOf("bot_items", false, ids, fmt.Sprintf(
				"SKIPPED needs=bot_items: item %d (%s): the give named %d item instance(s), so the bench cannot pick its own copy to wear by instance",
				item.Entry, item.Name, len(created))), nil
		}
		guid := created[0].GUID
		slots, serr := p.gearSlots(ctx, name)
		if serr != nil {
			return rowOf("bot_items", false, ids, ".tb gear "+name+" show: "+tbErrText(serr, nil)), nil
		}
		if wslot, worn := wornSlotByGUID(slots, guid); worn {
			// The give itself put its copy on: giveItem already recorded
			// what that displaced (markKit's Displaced/Seq), so only the slot
			// is restated here. Clearing those fields is what left the hire's
			// own two-hander in the bags in round 6.
			if merr := p.grantsFor(name).markKitWorn(p.Server, name, item.Entry, guid, wslot); merr != nil {
				return nil, fmt.Errorf("item %d (%s): the worn instance %s cannot be recorded for the teardown: %w", item.Entry, item.Name, guid, merr)
			}
			equipped++
			equippedByGive++
			continue
		}
		// The give's copy is in the bags (its slot was taken): wear exactly
		// that instance. The module names the piece it displaced, but the
		// server moves before the answer exists: the restore record (the
		// slot and the piece it will push into the bags) is written BEFORE
		// the send, so a lost answer cannot lose the hire's own piece.
		slot := kitSlotIndex(item.Slot)
		preDisplaced, preOffhand := "", ""
		if slot >= 0 {
			if old, ok := slots[slot]; ok && old.GUID != "" && !strings.EqualFold(old.GUID, guid) {
				preDisplaced = old.GUID
			}
		}
		if isTwoHandSlot(item.Slot) {
			if old, ok := slots[16]; ok && old.GUID != "" && !strings.EqualFold(old.GUID, guid) {
				preOffhand = old.GUID
			}
		}
		if merr := p.grantsFor(name).markKitPending(p.Server, name, item.Entry, guid, slot, preDisplaced, preOffhand); merr != nil {
			return nil, fmt.Errorf("item %d (%s): the equip of instance %s (displacing %s) cannot be recorded before the send: %w",
				item.Entry, item.Name, guid, preDisplaced, merr)
		}
		eres, eerr := p.equipBench(ctx, name, guid)
		p.Ledger.Add(map[string]any{"kind": "equip_instance", "bot": name, "item_id": item.Entry,
			"item_guid": guid, "result": eres.Result, "why": eres.Why, "worn": eres.Worn,
			"displaced": eres.Displaced, "error": errText(eerr)})
		if eerr != nil {
			if nr, ok := asBotNotRaised(eerr); ok {
				// The character could not be raised: nothing was worn, the
				// give's copy and its record stay for the next setup, and the
				// trial is INVALID (the kit was never refused by the module).
				return rowOf("bot_items", false, ids, fmt.Sprintf(
					"character dead at setup: %s; the trial is INVALID, the give's copy %s stays in the bags and its record is kept for the next setup",
					nr.Error(), guid)), nil
			}
			if ic, ok := asBotInCombat(eerr); ok {
				// The fight could not be ended: nothing was worn, the give's
				// copy and its record stay for the next setup, and the trial
				// is INVALID (the module never refused the kit itself).
				return rowOf("bot_items", false, ids, fmt.Sprintf(
					"character in combat at setup: %s; the trial is INVALID, the give's copy %s stays in the bags and its record is kept for the next setup",
					ic.Error(), guid)), nil
			}
			// No answer: the pending record stays, and the teardown resolves
			// it from a fresh gear read (restoreKitWear).
			return rowOf("bot_items", false, ids, fmt.Sprintf(
				"SKIPPED needs=bot_items: item %d (%s): .tb equip %s guid %s refused: %s; the give's copy stays in the bags",
				item.Entry, item.Name, name, guid, tbErrText(eerr, nil))), nil
		}
		if eres.Result != "equipped" {
			// The module answered that it moved nothing: the pending record
			// must not make the teardown restore a piece nothing displaced.
			if merr := p.grantsFor(name).markKit(p.Server, name, item.Entry, guid, false, -1, "", ""); merr != nil {
				return nil, fmt.Errorf("item %d (%s): the refused equip of instance %s cannot be cleared from the restore record: %w",
					item.Entry, item.Name, guid, merr)
			}
			why := eres.Why
			if why == "" {
				why = "no reason"
			}
			if why == "EQUIP_ERR_2HANDED_EQUIPPED" {
				// The core refuses an off-hand piece while a two-handed
				// weapon is worn (Player::_CanEquipItem, IsTwoHandUsed). The
				// kit names no one-handed pairing to go with its shield, and
				// the bench never takes off a piece it did not give, so this
				// is a kit-data problem with a stable reason, not a missing
				// server capability (the AFTER-8 tank-paladin row).
				return rowOf("bot_items", false, ids, fmt.Sprintf(
					"kit data: item %d (%s) cannot be worn in slot %d while the character's own two-handed weapon is equipped (EQUIP_ERR_2HANDED_EQUIPPED); the kit names no one-handed pairing and the bench never takes off a piece it did not give",
					item.Entry, item.Name, slot)), nil
			}
			return rowOf("bot_items", false, ids, fmt.Sprintf(
				"SKIPPED needs=bot_items: item %d (%s): .tb equip %s guid %s refused (%s); the give's copy stays in the bags",
				item.Entry, item.Name, name, guid, why)), nil
		}
		if eres.HasWorn && eres.Worn != guid {
			return rowOf("bot_items", false, ids, fmt.Sprintf(
				"UNVERIFIED: item %d (%s): .tb equip %s guid %s answered worn=%s, not the give's instance",
				item.Entry, item.Name, name, guid, eres.Worn)), nil
		}
		displaced, offhand := preDisplaced, preOffhand
		if eres.HasDisplaced {
			displaced = eres.Displaced
		}
		if displaced == "" && eres.HasSlot {
			// The module did not name a displaced piece; the gear read
			// taken just before the move still names the instance in that
			// slot (the hire's own), so it is not lost.
			if old, ok := slots[eres.Slot]; ok && old.GUID != "" && old.GUID != guid {
				displaced = old.GUID
			}
		}
		if eres.HasDisplacedOffhand {
			offhand = eres.DisplacedOffhand
		}
		if eres.HasSlot {
			slot = eres.Slot
		}
		if merr := p.grantsFor(name).markKit(p.Server, name, item.Entry, guid, true, slot, displaced, offhand); merr != nil {
			return nil, fmt.Errorf("item %d (%s): the worn instance %s (displaced %s) cannot be recorded for the teardown: %w",
				item.Entry, item.Name, guid, displaced, merr)
		}
		after, aerr := p.gearSlots(ctx, name)
		if aerr != nil {
			return rowOf("bot_items", false, ids, ".tb gear "+name+" show: "+tbErrText(aerr, nil)), nil
		}
		if _, worn := wornSlotByGUID(after, guid); !worn {
			return rowOf("bot_items", false, ids, fmt.Sprintf(
				"UNVERIFIED: item %d (%s): .tb equip %s guid %s answered equipped, but the gear read does not show that instance worn",
				item.Entry, item.Name, name, guid)), nil
		}
		equipped++
		equippedByCommand++
	}
	// The read-only scan proves the kit is what the server holds and can
	// equip; a refusal here is the core's own answer.
	tctx, cancel := p.ctxOf(ctx)
	rep, err := p.TB.ItemScan(tctx, name, ids...)
	cancel()
	p.Ledger.Add(map[string]any{"kind": "itemscan", "bot": name, "reply": itemScanSummary(rep, err)})
	if err != nil {
		return rowOf("bot_items", false, ids, ".tb itemscan "+name+": "+err.Error()), nil
	}
	byID := map[uint32]tbcmd.ItemScanResult{}
	for _, r := range rep.Results {
		byID[r.Item] = r
	}
	for _, item := range kit {
		r, ok := byID[item.Entry]
		if !ok || !r.Exists {
			return rowOf("bot_items", false, ids, fmt.Sprintf(".tb itemscan %s: item %d (%s) not proven to exist", name, item.Entry, item.Name)), nil
		}
		if r.HasCan && !r.CanEquip {
			return rowOf("bot_items", false, ids, fmt.Sprintf(".tb itemscan %s: item %d (%s) cannot be equipped", name, item.Entry, item.Name)), nil
		}
	}
	return rowOf("bot_items", true, ids, fmt.Sprintf("%s kit: %d piece(s) scanned exists and worn by the give's own instance (%d by the give, %d by .tb equip guid)",
		spec.Gear, equipped, equippedByGive, equippedByCommand)), nil
}

// orderedKitWear puts a kit's main-hand piece (slot 15, one- or two-handed)
// before its off-hand piece (slot 16): the off-hand equip is refused while a
// two-hander is worn, so the pairing the kit declares must free the off hand
// first. Every other piece keeps its kit order.
func orderedKitWear(kit []botKitItem) []botKitItem {
	out := make([]botKitItem, len(kit))
	copy(out, kit)
	rank := func(slot string) int {
		switch kitSlotIndex(slot) {
		case 15:
			return 0
		case 16:
			return 2
		}
		return 1
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i].Slot) < rank(out[j].Slot) })
	return out
}

// gearSlots reads the server's own occupied equipment slots for a character:
// `.tb gear <character> show`, slot -> the item and its instance GUID. It is
// the fresh read the kit uses to prove which copy a give put on, never the
// client's equipment snapshot (which keeps its old rows after a server-side
// move).
func (p *Provisioner) gearSlots(ctx context.Context, name string) (map[int]tbcmd.GearSlot, error) {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	rep, err := p.TB.GearShow(tctx, name)
	if p.Ledger != nil {
		p.Ledger.Add(map[string]any{"kind": "gear", "bot": name, "reply": gearSummary(rep, err)})
	}
	if err != nil {
		return nil, err
	}
	out := make(map[int]tbcmd.GearSlot, len(rep.Slots))
	for _, slot := range rep.Slots {
		out[slot.Slot] = slot
	}
	return out, nil
}

// wornSlotByGUID reports the slot that wears that instance. Both spellings
// the server and the module use for one instance (the full GUID text and the
// module's decimal counter) compare equal through instanceKey.
func wornSlotByGUID(slots map[int]tbcmd.GearSlot, guid string) (int, bool) {
	key := instanceKey(guid)
	if key == "" {
		return 0, false
	}
	for slot, s := range slots {
		if instanceKey(s.GUID) == key {
			return slot, true
		}
	}
	return 0, false
}

// gearSummary renders a gear read for the ledger.
func gearSummary(rep tbcmd.GearReport, err error) string {
	if err != nil {
		return err.Error()
	}
	parts := make([]string, 0, len(rep.Slots))
	for _, slot := range rep.Slots {
		parts = append(parts, fmt.Sprintf("%d=%d", slot.Slot, slot.Item))
	}
	return strings.Join(parts, " ")
}

// botKitItem is one piece of a bot gear kit.
type botKitItem struct {
	Entry uint32
	Name  string
	Slot  string
}

// botGearKit reads the Forever bot kit overlay (class -> gear -> level ->
// items) for the highest kit level at or below the bot's (at most 9 levels
// below, like the player kits). An empty result means the overlay has no
// kit and the row must stay SKIPPED, never guessed.
func botGearKit(class, gear string, level int) []botKitItem {
	return botGearKitFrom(data.ReadOverlay("gear_kits.json"), class, gear, level)
}

// botGearKitFrom is botGearKit over one overlay document (tests).
func botGearKitFrom(overlay []byte, class, gear string, level int) []botKitItem {
	doc, err := pyjson.Unmarshal(overlay)
	if err != nil {
		return nil
	}
	root, ok := pyjson.Object(doc)
	if !ok {
		return nil
	}
	byGear, _ := pyjson.Object(root[strings.ToLower(class)])
	byLevel, _ := pyjson.Object(byGear[strings.ToLower(gear)])
	best := -1
	for key := range byLevel {
		n, err := strconv.Atoi(key)
		if err != nil || n > level || n < level-9 {
			continue
		}
		if n > best {
			best = n
		}
	}
	if best < 0 {
		return nil
	}
	list, _ := pyjson.List(byLevel[strconv.Itoa(best)])
	out := []botKitItem{}
	for _, e := range list {
		item, _ := pyjson.Object(e)
		entry, ok := pyjson.Int64(item["entry"])
		if !ok || entry <= 0 {
			continue
		}
		name, _ := item["name"].(string)
		slot, _ := item["slot"].(string)
		out = append(out, botKitItem{Entry: uint32(entry), Name: name, Slot: slot})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Entry < out[j].Entry })
	return out
}

// itemIDs maps the spec's consumable names to ids (0 for an unknown name).
func itemIDs(items []TrialItem) []uint32 {
	ids := make([]uint32, 0, len(items))
	for _, item := range items {
		ids = append(ids, mustItemID(item.Name))
	}
	return ids
}

// scanItems proves every id exists through typed `ItemScan` (exists=yes).
// A refusal, a parse failure, or a missing/unknown id fails the row; an
func (p *Provisioner) scanItems(ctx context.Context, name string, ids []uint32) map[string]any {
	if len(ids) == 0 {
		return nil
	}
	for _, id := range ids {
		if id == 0 {
			return rowOf("bot_items", false, nil, "no item id for a trial consumable")
		}
	}
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	rep, err := p.TB.ItemScan(tctx, name, ids...)
	p.Ledger.Add(map[string]any{"kind": "itemscan", "bot": name, "reply": itemScanSummary(rep, err)})
	if err != nil {
		return rowOf("bot_items", false, ids, ".tb itemscan "+name+": "+err.Error())
	}
	byID := map[uint32]bool{}
	for _, r := range rep.Results {
		byID[r.Item] = r.Exists
	}
	for _, id := range ids {
		if !byID[id] {
			return rowOf("bot_items", false, ids, fmt.Sprintf(".tb itemscan %s: item %d not proven to exist", name, id))
		}
	}
	return nil
}

// itemScanSummary renders an ItemScan report for the ledger.
func itemScanSummary(rep tbcmd.ItemScanReport, err error) string {
	if err != nil {
		return err.Error()
	}
	parts := []string{}
	for _, r := range rep.Results {
		parts = append(parts, fmt.Sprintf("%d=exists:%v", r.Item, r.Exists))
	}
	return strings.Join(parts, " ")
}

// mustItemID maps a trial consumable name to its item id. The Forever
// overlay's name -> id map wins (a live `.lookup item`/`.tb itemscan` proved
// the id); the copied list is the fallback. Only Sweet Nectar appears in the
// 48 trials.
func mustItemID(name string) uint32 {
	key := strings.ToLower(strings.TrimSpace(name))
	if over, err := pyjson.Unmarshal(data.ReadOverlay("items.json")); err == nil {
		if obj, ok := pyjson.Object(over); ok {
			if n, ok := pyjson.Int64(obj[key]); ok && n > 0 {
				return uint32(n)
			}
		}
	}
	switch key {
	case "sweet nectar":
		return 17083
	}
	return 0
}

// ensureRole sets the bot's role through typed `Role` and proves it reads
// back in `State`: a queued/stored answer only confirms the command was
// accepted, so the row is ok ONLY when the State read-back shows the
// requested role in effect on that bot. `none` clears the forced role, and
// `.tb state` prints the role the bot RESOLVES to (tank, healer or dps), never
// an empty word: an explicit none is proved by rolesrc=auto, not by the role
// word, so a bot whose forced role is still stored fails the row. Anything
// else is UNVERIFIED-failed: a delayed, dropped, or unapplied change leaves
// the trial INVALID, never PASS.
func (p *Provisioner) ensureRole(ctx context.Context, spec BotSpec, name string) map[string]any {
	if spec.Role == "" {
		return nil
	}
	want := strings.ToLower(spec.Role)
	clear := want == "none"
	if clear {
		want = ""
	}
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	rep, err := p.TB.Role(tctx, name, strings.ToLower(spec.Role))
	p.Ledger.Add(map[string]any{"kind": "bot_role", "bot": name, "spec": spec.Spec, "reply": roleSummary(rep, err)})
	if err != nil {
		if ce, ok := err.(*tbcmd.CommandError); ok && ce.Code == "not-a-bot" {
			return rowOf("bot_role", false, spec.Spec, "SKIPPED needs=bot_role: .tb role refuses this server ("+ce.Code+")")
		}
		if tbcmd.IsRefusal(err) {
			return rowOf("bot_role", false, spec.Spec, ".tb role "+name+": "+err.Error())
		}
		return rowOf("bot_role", false, spec.Spec, ".tb role "+name+": "+err.Error())
	}
	if len(rep.Results) == 0 {
		return rowOf("bot_role", false, spec.Spec, ".tb role "+name+" answered no record")
	}
	status := rep.Results[0].Status
	bots, err := p.TB.State(tctx, name)
	p.Ledger.Add(map[string]any{"kind": "state", "bot": name, "reply": stateSummary(bots, err)})
	if err != nil {
		return rowOf("bot_role", false, spec.Spec, ".tb state "+name+" after .tb role: "+err.Error())
	}
	for _, b := range bots {
		if strings.EqualFold(b.Name, name) {
			if clear {
				if b.RoleSource == "auto" {
					return rowOf("bot_role", true, spec.Spec, ".tb role "+name+" none ("+status+"); state rolesrc=auto role="+b.Role)
				}
				return rowOf("bot_role", false, spec.Spec, fmt.Sprintf(
					"UNVERIFIED: .tb role %s none (%s); state reads rolesrc=%s role=%s, want rolesrc=auto",
					name, status, b.RoleSource, b.Role))
			}
			if strings.EqualFold(b.Role, want) {
				return rowOf("bot_role", true, spec.Spec, ".tb role "+name+" "+rep.Role+" ("+status+"); state role="+b.Role)
			}
			return rowOf("bot_role", false, spec.Spec, fmt.Sprintf("UNVERIFIED: .tb role %s %s (%s); state reads role=%s, want %s", name, rep.Role, status, b.Role, want))
		}
	}
	return rowOf("bot_role", false, spec.Spec, fmt.Sprintf("UNVERIFIED: .tb role %s %s (%s); state lists no such bot", name, rep.Role, status))
}

// ensureGrouped proves the hire is in the party list.
func (p *Provisioner) ensureGrouped(ctx context.Context, name string) map[string]any {
	ok, members := p.partyGrouped(ctx, []string{name})
	hit := hasName(members, name)
	return rowOf("grouped", ok && hit, len(members), "in_group="+boolWord(ok)+", members="+strings.Join(members, ", "))
}

// manaReadWait bounds the read-back after `.tb power`: the units snapshot can
// lag the command by a moment, and one immediate read once judged a 15% set at
// 19% (2026-11-25). manaPoll is the pause between those reads.
const (
	manaReadWait = 5 * time.Second
	manaPoll     = 100 * time.Millisecond
)

// ensureMana sets the bot's power through the module's own command and reads
// it back from the units model (within 3 points), polling that model for up
// to manaReadWait so a lagging snapshot is not read as a wrong set. The
// hire's row is matched by its party guid (player rows carry no name on this
// core); an unreadable power is UNKNOWN and fails the row, never a 0% that
// could satisfy a 0% target.
func (p *Provisioner) ensureMana(ctx context.Context, spec BotSpec, name string) map[string]any {
	if spec.Mana == nil {
		return rowOf("bot_mana", true, nil, "not a mana trial")
	}
	guid := p.unitGUIDOf(ctx, name)
	if guid == "" {
		return rowOf("bot_mana", false, nil, name+" not in view")
	}
	maxP, _, known := p.unitPower(ctx, guid)
	if !known {
		return rowOf("bot_mana", false, "unknown", "UNVERIFIED: "+name+" power is not readable from its unit row (guid "+guid+")")
	}
	if maxP <= 0 {
		return rowOf("bot_mana", false, nil, name+" has no power pool")
	}
	gctx, gcancel := p.ctxOf(ctx)
	defer gcancel()
	// The hire is another player: the serve's GM hands refuse it, so the
	// module's own power command sets the bar (proved by the same read).
	lines, err := p.TB.FreeTextPower(gctx, name, "mana", uint8(*spec.Mana))
	p.Ledger.Add(map[string]any{"kind": "power", "bot": name, "pct": *spec.Mana, "reply": firstLines(lines)})
	if err != nil {
		return rowOf("bot_mana", false, nil, ".tb power "+name+" mana: "+tbErrText(err, lines))
	}
	have, maxAfter, readable := p.awaitPower(ctx, guid, *spec.Mana)
	if !readable {
		return rowOf("bot_mana", false, "unknown", "UNVERIFIED: "+name+" power is not readable after .tb power")
	}
	ok := math.Abs(have-*spec.Mana) <= 3
	return rowOf("bot_mana", ok, math.Round(have*10)/10, fmt.Sprintf("power %.0f%% of %d (set %.0f%%)", have, maxAfter, *spec.Mana))
}

// awaitPower polls the units model after `.tb power` until the hire's power
// is within 3 points of want or manaReadWait ends, and returns the last
// readable percentage. readable is false when no read carried a power pool.
func (p *Provisioner) awaitPower(ctx context.Context, guid string, want float64) (have float64, maxP uint32, readable bool) {
	deadline := time.Now().Add(manaReadWait)
	for {
		maxP, power, known := p.unitPower(ctx, guid)
		if known && maxP > 0 {
			readable = true
			have = 100 * float64(power) / float64(maxP)
			if math.Abs(have-want) <= 3 {
				return have, maxP, true
			}
		}
		if !time.Now().Before(deadline) {
			return have, maxP, readable
		}
		select {
		case <-ctx.Done():
			return have, maxP, readable
		case <-time.After(manaPoll):
		}
	}
}

// unitPower reads one unit's max power and power by guid from the units
// model. known is false when the row is missing or carries no power fields
// (never a guessed 0).
func (p *Provisioner) unitPower(ctx context.Context, guid string) (maxP, power uint32, known bool) {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	units, err := p.Client.Units(tctx, 60)
	if err != nil {
		return 0, 0, false
	}
	for _, u := range units {
		if normGUIDOf(u.GUID) != normGUIDOf(guid) {
			continue
		}
		if _, ok := numOf(u.Raw["max_power"]); !ok {
			return 0, 0, false
		}
		if _, ok := numOf(u.Raw["power"]); !ok {
			return 0, 0, false
		}
		return u.MaxPower, u.Power, true
	}
	return 0, 0, false
}

// Helpers: rows, summaries, names.

func rowOf(id string, ok bool, value any, evidence string) map[string]any {
	return map[string]any{"id": id, "ok": ok, "value": anyValue(value), "evidence": evidence}
}

// anyValue renders a row value the document writer can carry: pyjson (like
// Python's json) has no typed Go slices, so an id list becomes []any.
// Unknown concrete types are returned as they are (the writer reports them).
func anyValue(v any) any {
	switch list := v.(type) {
	case []uint32:
		out := make([]any, 0, len(list))
		for _, e := range list {
			out = append(out, e)
		}
		return out
	case []int:
		out := make([]any, 0, len(list))
		for _, e := range list {
			out = append(out, e)
		}
		return out
	case []string:
		out := make([]any, 0, len(list))
		for _, e := range list {
			out = append(out, e)
		}
		return out
	case []map[string]any:
		out := make([]any, 0, len(list))
		for _, e := range list {
			out = append(out, e)
		}
		return out
	// Python has one int type: the document writer does too, so a typed Go
	// integer becomes int64 (uint64 above the int64 range becomes float64,
	// as Python would read such a number from JSON).
	case int:
		return int64(v.(int))
	case int8:
		return int64(v.(int8))
	case int16:
		return int64(v.(int16))
	case int32:
		return int64(v.(int32))
	case uint:
		return int64(v.(uint))
	case uint8:
		return int64(v.(uint8))
	case uint16:
		return int64(v.(uint16))
	case uint32:
		return int64(v.(uint32))
	case uint64:
		n := v.(uint64)
		if n <= math.MaxInt64 {
			return int64(n)
		}
		return float64(n)
	case float32:
		return float64(v.(float32))
	}
	return v
}

func rowOK(r map[string]any) bool { return boolOf(r["ok"]) }

func rowEvidence(r map[string]any) string {
	if s, _ := r["evidence"].(string); s != "" {
		return s
	}
	return strOf(r["id"])
}

func tbErrText(err error, lines []string) string {
	if ce, ok := err.(*tbcmd.CommandError); ok {
		if ce.HasMsg {
			return "error " + ce.Code + ": " + ce.Msg
		}
		return "error " + ce.Code
	}
	if tr, ok := asTestkitRefused(err); ok {
		_ = tr
		return firstLines(lines)
	}
	if err != nil {
		return err.Error()
	}
	return firstLines(lines)
}

func asTestkitRefused(err error) (*tbcmd.TestkitRefused, bool) {
	for e := err; e != nil; {
		if t, ok := e.(*tbcmd.TestkitRefused); ok {
			return t, true
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			return nil, false
		}
		e = u.Unwrap()
	}
	return nil, false
}

func firstLines(lines []string) string {
	joined := strings.Join(lines, " / ")
	if len(joined) > 300 {
		return joined[:300]
	}
	if joined == "" {
		return "no reply"
	}
	return joined
}

func learnSummary(rep tbcmd.LearnReport, err error) string {
	if err != nil {
		return err.Error()
	}
	parts := []string{}
	for _, r := range rep.Results {
		parts = append(parts, fmt.Sprintf("%d=%s", r.Spell, r.Result))
	}
	return strings.Join(parts, " ")
}

func roleSummary(rep tbcmd.RoleReport, err error) string {
	if err != nil {
		return err.Error()
	}
	return "role " + rep.Role
}

func kitSummary(spec BotSpec) any {
	return map[string]any{"gear": spec.Gear, "items": len(spec.Items)}
}

func boolWord(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func hasName(members []string, name string) bool {
	for _, m := range members {
		if strings.EqualFold(m, name) {
			return true
		}
	}
	return false
}

func hasGUID(guids []string, g string) bool {
	for _, e := range guids {
		if strings.EqualFold(e, g) && g != "" {
			return true
		}
	}
	return false
}

func compactNames(names []string) []string {
	out := []string{}
	for _, n := range names {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

func specRoles(rawExtras []any) []string {
	out := []string{}
	for _, e := range rawExtras {
		m, _ := e.(map[string]any)
		s, _ := m["spec"].(string)
		out = append(out, s)
	}
	return out
}

func missingSuffix(missing []string) string {
	kept := []string{}
	for _, m := range missing {
		if m != "" {
			kept = append(kept, m)
		}
	}
	if len(kept) == 0 {
		return ""
	}
	return "; not in the party: " + strings.Join(kept, ", ")
}

func guidOrNone(g string) string {
	if g == "" {
		return "none"
	}
	return g
}

func guidsList(guids []string) []any {
	out := make([]any, len(guids))
	for i, g := range guids {
		out[i] = g
	}
	return out
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
