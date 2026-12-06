package live

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
	"github.com/pjerra/forever-agent/internal/trials/events"
	"github.com/pjerra/forever-agent/internal/trials/pyjson"
	"github.com/pjerra/forever-agent/internal/trials/scenario"
	"github.com/pjerra/forever-agent/internal/trials/score"
	"github.com/pjerra/forever-agent/internal/trials/trialdefs"
)

// logIncompleteReason reports whether a combat-log watch failure proves the
// core has no such command, and names it. Only that answer means the recording
// is in-range only (setup.json's log_incomplete, which makes the scorer mark a
// rule that reads another unit's events INVALID). A transient failure says
// nothing about what the core can do: the rule is scored from the rows the
// recording does hold.
func logIncompleteReason(err error) (string, bool) {
	var ce *tbcmd.CommandError
	if errors.As(err, &ce) && ce.Code == "unsupported-core" {
		return err.Error(), true
	}
	return "", false
}

// combatLogMode is the combat-log watch mode for the hire: "group" when the
// serve's party roster lists the hire (the watch then covers every member),
// "unit" when it does not or the roster cannot be read.
func combatLogMode(ctx context.Context, c *Client, hire string) string {
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, err := c.Party(rctx)
	if err != nil || !info.InGroup {
		return "unit"
	}
	for _, m := range info.Members {
		if normGUIDOf(m.GUID) == hire {
			return "group"
		}
	}
	return "unit"
}

// startCombatLogWatch starts the core's GM combat-log watch on the hire (mode
// "group" when the hire is in the bench party, else "unit") and returns the
// watch error text ("" when it started) and the setup.json `log_incomplete`
// text ("" unless the core has no such command). It never watches the GM.
func (r *Runner) startCombatLogWatch(ctx context.Context, guard *Guard, hire, id string, index int) (watchErr, incomplete string) {
	mode := combatLogMode(ctx, r.Client, hire)
	err := guard.CombatLogWatch(ctx, hire, mode)
	if err == nil || IsDisconnected(err) {
		return "", ""
	}
	if reason, no := logIncompleteReason(err); no {
		r.logf("%s rep%d: combat-log watch: %v (the core has no command; the log is in range only)", id, index, err)
		return err.Error(), trimLen(reason, 200)
	}
	r.logf("%s rep%d: combat-log watch failed: %v (the repeat goes on; the log may be in range only)", id, index, err)
	return err.Error(), ""
}

// noEventsReason is the setup.json `log_incomplete` text for a repeat whose
// combat-log watch failed and whose recording holds no event row: "" when the
// watch started, when the recording holds rows, or when log_incomplete is
// already set.
func noEventsReason(watchErr string, rawRows int, already string) string {
	if watchErr == "" || rawRows > 0 || already != "" {
		return ""
	}
	return "the watch failed (" + trimLen(watchErr, 120) + ") and the recording holds no event row"
}

// Setup is one repeat's setup phase: read-backs that build setup.json
// ({bot_name, extra_names, checks}). The A2 round ships only the --dry
// scripted setup; A3 ports the real one.
type Setup interface {
	Run(ctx context.Context, r *Repeat) (setup map[string]any, err error)
}

// Situation is one repeat's situation phase: setup → collect → teardown
// around it. The A2 round ships only the --dry scripted situation; A4
// ports tank_damage and the rest.
type Situation interface {
	Run(ctx context.Context, r *Repeat) (outcome map[string]any, err error)
}

// Repeat is one trial repeat: its dirs, trial doc, client, guard, marks,
// collector, ledger and live state the setup/situation scripts share.
type Repeat struct {
	Index   int
	Dir     string
	Trial   map[string]any
	TrialID string
	Client  *Client
	Guard   *Guard
	Marks   *Marks
	Collect *Collector
	Ledger  *Ledger
	Guids   Guids

	// BotName and ExtraNames are the hires the setup provisioned and proved
	// (the situation brings them into the arena); Hires is every character
	// the repeat acquired, keyed by name and filled when the login
	// succeeded, before any later check can fail. The teardown works from
	// Hires, never from the setup document: a hire whose party identity was
	// never proved is still logged out and cleared. TrialHires is the same
	// registry at trial scope (every repeat's hires), which the teardown
	// uses: a hire persists between repeats, so a repeat that fails before
	// provisioning must still release the earlier repeats'.
	BotName    string
	ExtraNames []string
	Hires      []hireTarget
	TrialHires *[]hireTarget

	// Account is the leased slot's game account: the bench-owned account
	// the module runs under, which the setup keys its session records by.
	Account string

	// Player is the player's character name the setup used (the slots file's
	// `player`, or the serve's own status): the teardown restores the gear
	// record by this name when the live status cannot be read.
	Player string

	// GrantPath is the item grant file of the items the setup gave; the
	// teardown clears them (see items.go). Empty: in-memory grants only,
	// unless GrantPerCharacter keys one journal per character
	// (GrantPathFor(server, character)) as the live setup does.
	// SessionPath is the file of the sessions the bench started (sessions.go):
	// the teardown removes each hire's record once its logout is proved.
	// PlayerGearPath is the record of the player gear moves this trial made
	// (playergear.go); empty means playerGearPath(server, player).
	GrantPath         string
	GrantPerCharacter bool
	SessionPath       string
	PlayerGearPath    string
	// GearLandings is where this process's module unequip answers put the
	// pieces the bench took off (playergear.go): the put-back reads it when the
	// client's inventory cannot place the piece, and it dies with the run so a
	// later one never swaps a position the server has reused.
	GearLandings *gearLandings

	// RunBaseline is this run's per-character, per-item baseline, and OnBench
	// says whether a character is named in the slots file (baseline.go): the
	// teardown resets what the run gave such a character to that baseline.
	// Run is this run's stamp: the grant records it writes carry it, so a
	// later run's teardown never settles them.
	RunBaseline *RunBaseline
	OnBench     func(string) bool
	Run         string

	// Blocked is the sweep's set of characters an earlier teardown left
	// dirty: a block stops only the trials that would use that character.
	Blocked *BlockedCharacters

	// SweepStart is the sweep's once-per-character start raise (sweep.go): a
	// character already dead when the sweep started is revived before its
	// first trial, because no teardown of this run will raise it. nil outside
	// a sweep.
	SweepStart *SweepStart

	// GearBefore is the trial's pre-trial worn gear per character (lower-case
	// name -> slot -> instance), read before the first kit give. The teardown
	// proves every slot back and restores what a journal missed; a slot that
	// stays different makes the trial INVALID and stops the sweep.
	GearBefore map[string]map[int]tbcmd.GearSlot

	// Server is the test server's name (item grants are per server).
	Server string

	// Unidentified counts spawns the situation could not identify (an
	// `.npc add temp` that worked but whose unit was never claimed and had no
	// candidate): teardown cannot kill them and says so.
	Unidentified int

	// ExtraChecks are the situation's own read-backs (mobs_ready); the
	// repeat appends them to setup.json's checks when the situation ends.
	ExtraChecks []map[string]any
}

// gearLandings is this repeat's landing store, created on first use.
func (r *Repeat) gearLandings() *gearLandings {
	if r.GearLandings == nil {
		r.GearLandings = newGearLandings()
	}
	return r.GearLandings
}

// Runner owns one trials run: the out dir, the client, and the interfaces
// the round wires (scripted in --dry).
type Runner struct {
	Out    string
	Server string
	Label  string
	Client *Client
	Ledger *Ledger
	Hold   *Hold

	// Account is the leased slot's game account (the bench-owned account a
	// bot session is recorded under, see sessions.go): the setup and the
	// teardown key their session records by it.
	Account string

	Setup     Setup
	Situation Situation

	// tbRunner overrides the `.tb` transport of the teardown (tests); nil
	// means the serve-backed runner over the repeat's client.
	tbRunner *TBRunner

	Log func(line string)
	Now func() time.Time

	// TeardownTimeout bounds one teardown (0 is two minutes); TeardownWait and
	// TeardownPoll bound the heal read-back (0 is 6 s and 500 ms);
	// LogoutWait bounds the wait for a hire to leave the party roster after
	// `.tb logout` (0 is 20 s), polled every TeardownPoll;
	// TeardownAbort, when set, is the only abort the teardown's GM hands
	// honour (nil: none, so Ctrl-C cannot cancel the kills).
	TeardownTimeout time.Duration
	// TeardownStep bounds ONE teardown call (a bot gear read, an itemscan, a
	// removal); 0 is the provisioner's own 20 s. Every call gets a fresh
	// context, so a clear that needs many calls cannot run out of a shared
	// budget before its last copy is removed.
	TeardownStep  time.Duration
	TeardownWait  time.Duration
	TeardownPoll  time.Duration
	LogoutWait    time.Duration
	TeardownAbort func() string

	// Abort reports why the run must stop (a lost lease renewal, an
	// interrupt): runRepeat checks it before every repeat and the guard
	// checks it before every GM line.
	Abort func() string

	// Bench names the slot characters of this server (the slots file), whose
	// carried items are bench property: the teardown resets every item id the
	// run gave them to the run baseline (baseline.go). Baseline is that
	// baseline, one per run; nil is created on first use. Blocked is the
	// sweep's per-character block set (blocked.go); nil is created on first
	// use.
	Bench    map[string]bool
	Baseline *RunBaseline
	Blocked  *BlockedCharacters
	// SweepStart is the sweep's set of bench characters whose start revive
	// was already attempted (sweep.go); RunSweep sets it on every runner, and
	// it reaches the repeat as Repeat.SweepStart. nil in a single trial run.
	SweepStart *SweepStart

	// trialGear is this trial's pre-trial worn gear, shared by every repeat
	// (a later repeat must not overwrite the state before the first kit give).
	// gearNotRestored names the characters whose own gear the teardown could
	// not prove back: the trial's verdict is INVALID and the sweep stops.
	trialGear       map[string]map[int]tbcmd.GearSlot
	gearNotRestored map[string]string
	gearUnproved    map[string]string

	started    string
	runID      string
	repLog     []map[string]any
	trials     map[string]map[string]any
	trialIDs   []string
	repeats    map[string]int
	skipped    map[string]string
	lastRep    *Repeat
	trialHires []hireTarget    // every hire this trial acquired, across its repeats
	reaped     map[string]bool // summon guids a repeat teardown proved dead or gone
	unproven   map[string][]string
}

// findTrial resolves a TRIAL arg: an embedded path, an embedded id, or a
// file on disk (plus @variant).
func findTrial(arg string) (map[string]any, error) {
	if strings.Contains(arg, "@") {
		parts := strings.SplitN(arg, "@", 2)
		base, err := findTrial(parts[0])
		if err != nil {
			return nil, err
		}
		return applyVariant(base, parts[1])
	}
	if strings.HasSuffix(arg, ".json") {
		raw, err := readFile(arg)
		if err == nil {
			doc, derr := pyjson.Unmarshal(raw)
			if derr != nil {
				return nil, derr
			}
			if obj, ok := pyjson.Object(doc); ok {
				return obj, nil
			}
			return nil, errf("trial %s: not an object", arg)
		}
	}
	for _, p := range trialdefs.Paths() {
		if p == arg || strings.TrimSuffix(p, ".json") == arg {
			raw, err := trialdefs.Read(p)
			if err != nil {
				return nil, err
			}
			doc, err := pyjson.Unmarshal(raw)
			if err != nil {
				return nil, err
			}
			if obj, ok := pyjson.Object(doc); ok {
				return obj, nil
			}
			return nil, errf("trial %s: not an object", arg)
		}
	}
	if t := scenario.FindTrialByID(arg); t != nil {
		out := map[string]any{}
		for k, v := range t {
			out[k] = v
		}
		return out, nil
	}
	if t := scenario.FindFixtureByID(arg); t != nil {
		out := map[string]any{}
		for k, v := range t {
			out[k] = v
		}
		return out, nil
	}
	return nil, errf("unknown trial %q", arg)
}

// applyVariant merges a variant over its trial through
// scenario.MergeVariant: variants keyed by "name" with an "override" object,
// validated the way the scorer validates them.
func applyVariant(base map[string]any, variant string) (map[string]any, error) {
	variants, _ := pyjson.List(base["variants"])
	for _, v := range variants {
		obj, ok := pyjson.Object(v)
		if !ok || pyjson.Str(obj["name"]) != variant {
			continue
		}
		merged, errs := scenario.MergeVariant(base, obj)
		if len(errs) > 0 {
			return nil, errf("variant %q invalid: %s", variant, errs[0])
		}
		if merged == nil {
			continue
		}
		out := map[string]any{}
		for k, val := range merged {
			out[k] = val
		}
		out["id"] = pyjson.Str(base["id"]) + scenario.VariantSep + variant
		delete(out, "variants")
		return out, nil
	}
	return nil, errf("unknown variant %q", variant)
}

// trialRepeats is the trial's own repeat count (--repeats 0 means this):
// the `repeats` field, 1 when absent or bad.
func trialRepeats(trial map[string]any) int {
	if n, ok := pyjson.Int64(trial["repeats"]); ok && n >= 1 && n <= 100 {
		return int(n)
	}
	if f, ok := pyjson.Num(trial["repeats"]); ok && f >= 1 && f <= 100 {
		return int(f)
	}
	return 1
}

// RunTrial runs trialID repeats times into Out/<id>/, writing
// trial.effective.json first, then per repeat setup → situation → collect →
// teardown, RUN.json, and finally normalise + score. It returns the trial
// verdict doc.
func (r *Runner) RunTrial(ctx context.Context, trialArg string, repeats int) (map[string]any, error) {
	trial, err := findTrial(trialArg)
	if err != nil {
		return nil, err
	}
	id := pyjson.Str(trial["id"])
	if id == "" {
		return nil, errf("trial %q has no id", trialArg)
	}
	if repeats <= 0 {
		repeats = trialRepeats(trial)
	}
	trialDir := TrialDirOf(r.Out, id)
	if err := mkdirAll(trialDir); err != nil {
		return nil, err
	}
	// Trial.effective.json: the complete trial as it runs (merged variant).
	if err := dumpDoc(joinPath(trialDir, scenario.SnapshotName), trial); err != nil {
		return nil, err
	}
	// The hires, items and summons of this trial are cleaned on EVERY way out
	// (an error, SKIPPED, a disconnect, a panic) on a teardown context of its
	// own, not only after the last repeat finished normally. The registry is
	// per trial: a hire of an earlier repeat is still released when a later
	// repeat never provisions one.
	r.trialHires = nil
	r.trialGear = map[string]map[int]tbcmd.GearSlot{}
	r.gearNotRestored = nil
	r.gearUnproved = nil
	tornDown := false
	var unproven []string
	var teardownBlocked map[string]string
	teardownTrial := func() {
		if tornDown {
			return
		}
		tornDown = true
		if rep := r.lastRep; rep != nil && rep.TrialID == id {
			tctx, cancel := r.teardownCtx(ctx)
			defer cancel()
			unproven, teardownBlocked = r.trialTeardownWith(tctx, rep, id)
			for name, why := range teardownBlocked {
				r.blockedOf().Block(name, why)
			}
			if len(unproven) > 0 {
				r.noteTeardownUnproven(id, unproven)
			}
		}
	}
	defer teardownTrial()
	// The gear check is pending until this attempt's teardown has published
	// (or cleared) its verdict: a process killed in between leaves the marker
	// beside the repeats, and a score (the runner's own, the sweep's card
	// pass, a later offline rescore) reads it and keeps the trial INVALID
	// instead of passing evidence whose gear was never proved back.
	if err := writeGearCheckPending(trialDir); err != nil {
		return nil, err
	}
	clearGearCheck := func() error {
		return removeFile(joinPath(trialDir, score.GearCheckPendingFile))
	}
	var trialErr error
	skipNeeds := ""
	for i := 1; i <= repeats; i++ {
		if err := r.runRepeat(ctx, trial, trialArg, id, i); err != nil {
			// SKIPPED stops the trial after rep 1: every repeat
			// would skip identically (the capability is per
			// server, not per rep), so running on wastes leases.
			if needs, ok := IsSkipped(err); ok {
				r.logf("%s: SKIPPED needs=%s", id, needs)
				skipNeeds = needs
				break
			}
			trialErr = err
			break
		}
		// min_rep_gap_s: the hire's item cooldowns are per character and
		// survive a repeat, so the next repeat waits the trial's gap out.
		if i < repeats {
			if gap := RepGap(trial); gap > 0 {
				r.waitGap(ctx, gap)
			}
		}
	}
	if skipNeeds != "" {
		// The teardown runs on every way out of the trial. Its problems are
		// recorded in RUN.json and handed back with the result: a SKIP whose
		// slot is still dirty must stop a sweep, never read as success.
		teardownTrial()
		if werr := r.writeRUN(); werr != nil {
			r.logf("%s: RUN.json after a skip: %v", id, werr)
		}
		doc := map[string]any{"trial": id, "verdict": "SKIPPED", "needs": skipNeeds}
		if reason, gearFailed := r.gearScoreReason(); gearFailed {
			// The kit was given before the skip and the teardown could not
			// prove the character's own gear back: that outranks the skip.
			doc["verdict"] = "INVALID"
			doc["verdict_reason"] = reason
			if werr := r.writeGearFailure(trialDir); werr != nil {
				return nil, r.trialFailure(id, werr, unproven, teardownBlocked)
			}
		}
		if werr := clearGearCheck(); werr != nil {
			return nil, r.trialFailure(id, werr, unproven, teardownBlocked)
		}
		// A skipped attempt does not clear an earlier run's gear note: the
		// folder may still hold earlier repeats the scorer reads.
		if len(unproven) > 0 {
			return doc, r.teardownUnproven(id, nil, unproven, teardownBlocked)
		}
		return doc, nil
	}
	teardownTrial()
	// The gear verdict is published (or a clean teardown clears an earlier
	// run's note) BEFORE the rest of the way out: an aborted repeat and a
	// normal score must leave the same invalidation behind, and a failed
	// write is a stop, not a note in the log.
	if _, gearFailed := r.gearScoreReason(); gearFailed {
		if werr := r.writeGearFailure(trialDir); werr != nil {
			return nil, r.trialFailure(id, werr, unproven, teardownBlocked)
		}
	}
	// The teardown ran and its gear verdict is on disk (or cleared below):
	// the check is no longer pending, whatever the trial's own outcome.
	if werr := clearGearCheck(); werr != nil {
		return nil, r.trialFailure(id, werr, unproven, teardownBlocked)
	}
	if trialErr != nil {
		// The repeat ended early (an aborted call, a lost session). The
		// teardown still ran: its problems must not vanish with the early
		// return, so RUN.json records them and the error carries them (a
		// sweep stops instead of starting the next trial on a dirty slot).
		r.noteTrial(trial, id, repeats)
		if werr := r.writeRUN(); werr != nil {
			r.logf("%s: RUN.json after an aborted trial: %v", id, werr)
		}
		if len(unproven) > 0 {
			return nil, r.teardownUnproven(id, trialErr, unproven, teardownBlocked)
		}
		return nil, trialErr
	}
	if _, gearFailed := r.gearScoreReason(); !gearFailed && !extraRepEntries(trialDir, repeats) {
		// A completed, clean attempt clears an earlier run's gear note before
		// its score reads it — but only when it replaced every repeat the
		// scorer can consume. An aborted attempt, or one that left a repeat of
		// an earlier run behind, keeps the note: a failed rerun must not strip
		// the invalidation off evidence it did not replace.
		if werr := removeFile(joinPath(trialDir, score.GearNotRestoredFile)); werr != nil {
			return nil, r.trialFailure(id, werr, unproven, teardownBlocked)
		}
	}
	var doc map[string]any
	if kindOf(trial) == "dummy" {
		doc, err = scoreDummyTrial(trialDir, trialArg, trial)
	} else {
		doc, err = score.ScoreTrialE(trialDir, trial)
	}
	if err != nil {
		return nil, r.trialFailure(id, err, unproven, teardownBlocked)
	}
	if reason, gearFailed := r.gearScoreReason(); gearFailed {
		// A character's own gear is not back (or the teardown could not prove
		// it): the fight cannot stand as evidence for this trial, so every rule
		// row (and the trial itself) reads INVALID. A gear DIFFERENCE also
		// stops the sweep (TeardownUnproven.Gear); an unproved check does not.
		invalidateTrialVerdicts(doc, reason)
		if werr := dumpDoc(joinPath(trialDir, "trial.json"), doc); werr != nil {
			r.logf("%s: trial.json after the gear check: %v", id, werr)
		}
	}
	r.noteTrial(trial, id, repeats)
	if err := r.writeRUN(); err != nil {
		return nil, r.trialFailure(id, err, unproven, teardownBlocked)
	}
	if len(unproven) > 0 {
		// The trial was scored, but the slot is not provably clean: the
		// verdict stays and the caller blocks the characters named in
		// Blocked for their next trial (a sweep runs the others). A gear
		// failure is different: its verdict is INVALID and it stops the sweep.
		return doc, r.teardownUnproven(id, nil, unproven, teardownBlocked)
	}
	return doc, nil
}

// trialFailure is the error of a trial that failed after its teardown ran: a
// teardown problem must travel with the failure, never be swallowed by the
// scoring or report-writing error, or a caller that stops on a plain error
// cannot see that the slot was left dirty (TeardownUnproven's Cause names
// both).
func (r *Runner) trialFailure(id string, err error, unproven []string, blocked map[string]string) error {
	if len(unproven) == 0 {
		return err
	}
	return r.teardownUnproven(id, err, unproven, blocked)
}

// trialFailure is the runner-free form of the same error (a caller that has
// no gear state to report).
func trialFailure(id string, err error, unproven []string, blocked map[string]string) error {
	if len(unproven) == 0 {
		return err
	}
	return &TeardownUnproven{Trial: id, Problems: unproven, Blocked: blocked, Cause: err}
}

// teardownUnproven builds the error every way out of a trial reports, tagging
// a character whose own gear is not back so the caller stops the sweep.
func (r *Runner) teardownUnproven(id string, cause error, unproven []string, blocked map[string]string) error {
	return &TeardownUnproven{Trial: id, Problems: unproven, Blocked: blocked,
		Gear: len(r.gearNotRestored) > 0, Cause: cause}
}

// extraRepEntries reports whether the trial folder holds any entry the
// scorer's own repeat enumeration (every name with the "rep" prefix) reads
// beyond the repeats this attempt ran: an earlier run's rep4 after a 3-repeat
// run, a rep-prefixed file or a symlink. The scorer consumes those entries, so
// a clean attempt that did not replace them must not clear an earlier run's
// gear note. An unreadable folder counts as extra (keep the note).
func extraRepEntries(trialDir string, repeats int) bool {
	entries, err := os.ReadDir(trialDir)
	if err != nil {
		return true
	}
	want := make(map[string]bool, repeats)
	for i := 1; i <= repeats; i++ {
		want["rep"+strconv.Itoa(i)] = true
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "rep") {
			continue
		}
		// The exact name the runner writes, never a rep01 or a rep2.txt that
		// also parses as a replaced number.
		if !want[name] {
			return true
		}
	}
	return false
}

// writeGearCheckPending marks a trial's gear check unfinished. It is written
// before the first repeat and removed once the teardown's verdict is on disk,
// so a score of a killed attempt is INVALID, never a PASS on evidence whose
// gear was never proved back.
func writeGearCheckPending(trialDir string) error {
	return dumpDoc(joinPath(trialDir, score.GearCheckPendingFile), map[string]any{
		"started": time.Now().UTC().Format(time.RFC3339)})
}

// writeGearFailure records this trial's gear failures beside its repeats, the
// input every score (now, the sweep's card, a later rescore) reads.
func (r *Runner) writeGearFailure(trialDir string) error {
	reason, ok := r.gearScoreReason()
	if !ok {
		return nil
	}
	return dumpDoc(joinPath(trialDir, score.GearNotRestoredFile), map[string]any{"reason": reason})
}

// gearScoreReason renders every gear failure of this trial for the durable
// score input: a slot that is still different (the sweep stops) and a check a
// teardown gate could not run (the trial is INVALID, the other trials run).
func (r *Runner) gearScoreReason() (string, bool) {
	var parts []string
	if len(r.gearNotRestored) > 0 {
		parts = append(parts, gearFailureReason(r.gearNotRestored))
	}
	if len(r.gearUnproved) > 0 {
		names := make([]string, 0, len(r.gearUnproved))
		for name := range r.gearUnproved {
			names = append(names, name)
		}
		sort.Strings(names)
		var unproved []string
		for _, name := range names {
			unproved = append(unproved, name+": "+r.gearUnproved[name])
		}
		parts = append(parts, "the character's own gear could not be proved back: "+strings.Join(unproved, "; "))
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, "; "), true
}

// gearFailureReason renders the per-character gear failures, sorted, for the
// INVALID verdict and the teardown problem.
func gearFailureReason(failures map[string]string) string {
	names := make([]string, 0, len(failures))
	for name := range failures {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+": "+failures[name])
	}
	return "the character's own gear is not back after the trial: " + strings.Join(parts, "; ")
}

// invalidateTrialVerdicts turns every rule row of a scored trial INVALID with
// the gear reason and stamps the trial itself, so the card reads INVALID
// instead of scoring a fight on a character whose own gear was left off.
func invalidateTrialVerdicts(doc map[string]any, reason string) {
	doc["verdict"] = "INVALID"
	doc["verdict_reason"] = reason
	rows, _ := pyjson.List(doc["verdicts"])
	for _, raw := range rows {
		row, ok := pyjson.Object(raw)
		if !ok {
			continue
		}
		row["verdict"] = "INVALID"
		row["reason"] = reason
	}
}

// TeardownUnproven is a trial whose teardown could not be proven (items not
// cleared, a hire not logged out, the forced role not cleared): the next
// trial would start on a dirty slot, so a sweep stops here. Cause is the
// error that ended the trial early, when the teardown ran on that way out.
type TeardownUnproven struct {
	Trial    string
	Problems []string
	// Blocked names the characters this teardown left dirty (name -> why).
	// The trial keeps its verdict; the sweep stops instead of starting a
	// later trial while that character's journal still owes items or a gear
	// move, whatever character the later trial would use.
	Blocked map[string]string
	// Gear is set when a character's own pre-trial gear could not be proved
	// back after the restore: the trial's verdict is INVALID (its reason names
	// the slot and instance) and the sweep stops, because no later trial may
	// start on a character whose own gear is not back.
	Gear  bool
	Cause error
}

func (e *TeardownUnproven) Error() string {
	msg := "teardown of " + e.Trial + " not proven: " + strings.Join(e.Problems, "; ")
	if e.Cause != nil {
		msg += " (after: " + e.Cause.Error() + ")"
	}
	return msg
}

func (e *TeardownUnproven) Unwrap() error { return e.Cause }

// noteTeardownUnproven records the unproven teardown in RUN.json's
// `teardown_unproven`.
func (r *Runner) noteTeardownUnproven(id string, problems []string) {
	if r.unproven == nil {
		r.unproven = map[string][]string{}
	}
	r.unproven[id] = append([]string(nil), problems...)
}

// waitGap sleeps gap in one-second steps, stopping at once on an abort.
func (r *Runner) waitGap(ctx context.Context, gap time.Duration) {
	end := time.Now().Add(gap)
	for time.Now().Before(end) {
		if r.Abort != nil {
			if why := r.Abort(); why != "" {
				return
			}
		}
		step := time.Second
		if left := time.Until(end); left < step {
			step = left
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(step):
		}
	}
}

// runRepeat runs one repeat: setup, marks start, collect, situation,
// teardown, setup.json, normalise + score.
func (r *Runner) runRepeat(ctx context.Context, trial map[string]any, trialArg, id string, index int) error {
	if r.Abort != nil {
		if why := r.Abort(); why != "" {
			return &Disconnected{err: fmt.Errorf("%s", why)}
		}
	}
	repDir := joinPath(joinPath(r.Out, id), "rep"+itoa(index))
	if err := mkdirAll(repDir); err != nil {
		return err
	}
	if r.trialGear == nil {
		r.trialGear = map[string]map[int]tbcmd.GearSlot{}
	}
	r.logf("%s rep%d: setup", id, index)
	marks := NewMarks(joinPath(repDir, "marks.jsonl"))
	marks.Start("")
	// The guard's "self" class is the session's own character: one status
	// read, so a GM line for "self" can never name another player.
	playerGUID := ""
	startMap, startX, startY, startZ := -1, 0.0, 0.0, 0.0
	if st, serr, _ := statusReadWithRetry(ctx, r.Client); serr == nil {
		playerGUID = normGUIDOf(st.GUID)
		if st.HasMap {
			startMap, startX, startY, startZ = st.Map, float64(st.X), float64(st.Y), float64(st.Z)
		}
	} else if IsDisconnected(serr) {
		return errDisconnected(serr)
	}
	rep := &Repeat{Index: index, Dir: repDir, Trial: trial, TrialID: id,
		Client: r.Client, Marks: marks, Ledger: r.Ledger,
		TrialHires: &r.trialHires, Account: r.Account,
		RunBaseline: r.baselineOf(), OnBench: r.onBench, Run: r.runIDOf(),
		Blocked: r.blockedOf(), SweepStart: r.SweepStart, GearBefore: r.trialGear}
	collect := NewCollector(r.Client, repDir, marks, &rep.Guids, r.Ledger)
	guard := NewGuard(r.Client, GuardOptions{Ledger: r.Ledger, Marks: marks,
		PlayerGUID: playerGUID, DryRun: r.dry(), Abort: r.Abort, Log: r.logf,
		Summons: func() []string { return r.Ledger.SummonGUIDs() }})
	rep.Guard, rep.Collect = guard, collect
	// The trial's start spot: where the session's character stood when the
	// repeat began. A world creature is only ever killed as a proven fight cause
	// near it (worldkill.go).
	guard.AddStartSpot(startMap, startX, startY, startZ)
	rep.Server = r.Server
	r.lastRep = rep
	// Whatever way this repeat ends, its summons are torn down (on a context
	// of their own) and the situation lets go of its arena AFTER that.
	situationStarted, tornDown := false, false
	defer func() {
		if situationStarted && !tornDown {
			tctx, cancel := r.teardownCtx(ctx)
			rows := r.repeatTeardown(tctx, rep)
			cancel()
			marks.Add(map[string]any{"kind": "teardown", "rows": rows})
		}
		if fin, ok := r.Situation.(interface{ Finish() }); ok {
			fin.Finish()
		}
	}()
	// The serve confirms the GM channel once per session, and that probe's
	// help text can leak into the first command's reply: spend it here on a
	// line the setup sends anyway, before any module command is read.
	if !r.dry() && playerGUID != "" {
		_ = guard.Send(ctx, "gm_visible_on", TargetSelf, playerGUID)
		// The probe's help block is about 100 lines and trickles in after
		// the call: give it the quiet window to drain, or the first module
		// reply reads "### USAGE" as a refusal.
		sleepCtx(ctx, 2*time.Second)
	}

	var setupDoc map[string]any = map[string]any{"ok": true, "checks": []any{}}
	setupFailed := false
	if r.Setup != nil {
		doc, err := r.Setup.Run(ctx, rep)
		if err != nil {
			// A missing server capability (TB-1 not live) SKIPs the
			// whole trial: every repeat ends SKIPPED with
			// needs=<check> in RUN.json, never a FAIL. The doc
			// carries the needs and the run stops before collect.
			if needs, ok := IsSkipped(err); ok {
				why := err.Error()
				if !strings.HasPrefix(why, "SKIPPED needs=") {
					why = "SKIPPED needs=" + needs + ": " + why
				}
				// A setup that read rows before the gap keeps them (the
				// extras' rows, the player's): the partial document is the
				// repeat's evidence, with the skip reason as its verdict. Only
				// a setup that returned nothing gets the bare document.
				if doc == nil {
					doc = map[string]any{"ok": false, "checks": []any{},
						"invalid_reason": why,
						"bot_name":       nil, "extra_names": []any{},
						"guids": map[string]any{"player": nil, "bot": nil, "pet": nil, "mobs": []any{}, "marked": nil}}
				}
				setupDoc = doc
				setupDoc["ok"] = false
				setupDoc["invalid_reason"] = why
				setupDoc["skipped"] = map[string]any{"needs": needs}
				if werr := r.writeSetup(repDir, setupDoc); werr != nil {
					return werr
				}
				r.noteRep(id, index, false, "skipped")
				marks.Add(map[string]any{"kind": "teardown", "rows": []any{}})
				r.noteSkipped(trial, id, trialRepeats(trial), needs)
				if werr := r.writeRUN(); werr != nil {
					return werr
				}
				return &skippedTrial{needs: needs, why: err.Error()}
			}
			return err
		}
		if doc != nil {
			setupDoc = doc
		}
		setupFailed = !boolOf(setupDoc["ok"])
	}
	rep.Guids = GuidsOf(setupDoc)
	collect.SetGuids(&rep.Guids)
	guard.SetHire(rep.Guids.Bot)
	guard.SetExtras(rep.Guids.Extras)
	rep.BotName, _ = setupDoc["bot_name"].(string)
	rep.ExtraNames = nil
	if list, ok := setupDoc["extra_names"].([]any); ok {
		for _, e := range list {
			if name, ok := e.(string); ok && name != "" {
				rep.ExtraNames = append(rep.ExtraNames, name)
			}
		}
	}
	// rep.Hires (the teardown list) is filled by the provisioner's callbacks
	// as each character logs in and its guid is read, never from this
	// filtered document: a hire that failed its party identity check is
	// still released.
	if err := r.writeSetup(repDir, setupDoc); err != nil {
		return err
	}

	if setupFailed {
		// A failed setup check means the repeat cannot score: there is no
		// fight to run (the Python returns before the situation).
		marks.Add(map[string]any{"kind": "setup_failed", "reason": setupDoc["invalid_reason"]})
		setupDoc["outcome"] = map[string]any{"ended": "setup_failed", "ok": false}
		if err := r.writeSetup(repDir, setupDoc); err != nil {
			return err
		}
		r.noteRep(id, index, false, "setup_failed")
		r.logf("%s rep%d: setup failed: %s", id, index, strOf(setupDoc["invalid_reason"]))
		return nil
	}
	marks.Add(map[string]any{"kind": "setup_ok", "guids": setupDoc["guids"]})
	// The core's GM combat-log watch on the hire: the serve then collects the fight's rows from any distance, which
	// is what the hurt-and-heal situations need when the healer stands off. The core's `.gm combatlog` reads the
	// SELECTED unit and refuses the GM itself (cs_gm.cpp: no target, or the target is the GM), so the watch never
	// names the session's own character. The mode is "group" when the hire is in the bench party (that covers
	// every member) and "unit" on the hire otherwise. Only a core that has no such command makes the recording
	// in-range only: that is the case setup.json marks `log_incomplete`, so the scorer marks a rule that reads
	// another unit's events INVALID instead of calling a working hire idle. A transient failure (a timeout, a lost
	// reply) is reported as itself: it says nothing about what this core can do, and marking the log incomplete
	// would hide the in-range FAILs the recording does hold.
	watchErr := ""
	if hire := normGUIDOf(rep.Guids.Bot); hire != "" && !r.dry() {
		var incomplete string
		watchErr, incomplete = r.startCombatLogWatch(ctx, guard, hire, id, index)
		if incomplete != "" {
			setupDoc["log_incomplete"] = incomplete
		}
	}
	collect.Start(ctx)
	outcome := map[string]any{"ended": "dry"}
	if r.Situation != nil {
		situationStarted = true
		got, err := r.Situation.Run(ctx, rep)
		if err != nil {
			collect.Stop()
			if IsDisconnected(err) {
				r.noteRep(id, index, false, "disconnected")
				if werr := r.writeSetup(repDir, setupDoc); werr != nil {
					return werr
				}
				return err
			}
			return err
		}
		if got != nil {
			outcome = got
		}
		if len(rep.ExtraChecks) > 0 {
			if list, ok := setupDoc["checks"].([]any); ok {
				for _, c := range rep.ExtraChecks {
					list = append(list, c)
				}
				setupDoc["checks"] = list
			}
		}
	}
	collect.Stop()
	if lost := collect.Lost(); lost != "" {
		setupDoc["ok"] = false
		setupDoc["invalid_reason"] = lost
		if err := r.writeSetup(repDir, setupDoc); err != nil {
			return err
		}
		r.noteRep(id, index, false, "disconnected")
		marks.Add(map[string]any{"kind": "teardown", "rows": []any{}})
		return &Disconnected{err: fmt.Errorf("%s", lost)}
	}
	// A watch that failed AND a recording with no event row at all (smoke 10: the core answered every
	// watch "You should select a character or a creature", raw-ta.jsonl stayed empty and a hire's Maul
	// was scored 0 in 185 s) holds nothing to judge a rule on another unit's events by: the scorer marks
	// those rules INVALID, never FAIL or PASS. A watch that failed while the recording still holds rows
	// keeps the in-range FAILs the comment above protects.
	if reason := noEventsReason(watchErr, collect.RawRows(), strOf(setupDoc["log_incomplete"])); reason != "" {
		setupDoc["log_incomplete"] = reason
		r.logf("%s rep%d: %s", id, index, reason)
	}
	// The situation added the mobs it summoned: setup.json's guid table is
	// the scorer's role map, so it is rewritten from the repeat's own table.
	setupDoc["guids"] = guidsDoc(rep.Guids)
	tornDown = true
	tctx, tcancel := r.teardownCtx(ctx)
	teardown := r.repeatTeardown(tctx, rep)
	tcancel()
	marks.Add(map[string]any{"kind": "teardown", "rows": teardown})
	failed := failedChecks(setupDoc)
	reason := outcomeInvalid(outcome)
	setupDoc["ok"] = len(failed) == 0 && reason == ""
	// No arena / no mobs / an unported option = no scored fight happened: the
	// failed mobs_ready row (and anything the missing fight left unproved) is
	// its consequence, so the reason says WHY there was no fight.
	if noFightEnd(strOf(outcome["ended"])) && reason != "" {
		setupDoc["invalid_reason"] = reason
	} else if len(failed) > 0 {
		setupDoc["invalid_reason"] = checkEvidence(failed[0])
	} else if reason != "" {
		setupDoc["invalid_reason"] = reason
	}
	setupDoc["outcome"] = outcome
	if err := r.writeSetup(repDir, setupDoc); err != nil {
		return err
	}
	if _, err := events.Normalise(repDir, trial); err != nil {
		return err
	}
	if kindOf(trial) == "dummy" {
		if _, _, err := scoreDummyRep(repDir, trial, trialArg); err != nil {
			return err
		}
	} else if _, err := score.ScoreRepE(repDir, trial, nil); err != nil {
		return err
	}
	r.noteRep(id, index, boolOf(setupDoc["ok"]), strOf(outcome["ended"]))
	r.logf("%s rep%d: %s", id, index, strOf(outcome["ended"]))
	return nil
}

func (r *Runner) writeSetup(repDir string, doc map[string]any) error {
	doc["slot"] = r.slotID()
	return dumpDoc(joinPath(repDir, "setup.json"), doc)
}

func (r *Runner) slotID() string {
	if r.Hold != nil {
		return r.Hold.Slot
	}
	return ""
}

// noteSkipped records a SKIPPED trial: RUN.json names it with its needs so
// a card reader never mistakes it for a FAIL.
func (r *Runner) noteSkipped(trial map[string]any, id string, n int, needs string) {
	r.noteTrial(trial, id, n)
	if r.skipped == nil {
		r.skipped = map[string]string{}
	}
	r.skipped[id] = needs
}

func (r *Runner) noteRep(trial string, rep int, valid bool, ended string) {
	r.repLog = append(r.repLog, map[string]any{"trial": trial, "rep": rep,
		"slot": r.slotID(), "valid": valid, "ended": ended})
}

// noteTrial records one finished trial for the run card: RUN.json lists
// every trial the run completed, not just the last one.
func (r *Runner) noteTrial(trial map[string]any, id string, repeats int) {
	if r.trials == nil {
		r.trials = map[string]map[string]any{}
	}
	if r.repeats == nil {
		r.repeats = map[string]int{}
	}
	if _, ok := r.trials[id]; !ok {
		r.trialIDs = append(r.trialIDs, id)
	}
	r.trials[id] = trial
	r.repeats[id] = repeats
}

func (r *Runner) logf(format string, args ...any) {
	if r.Log != nil {
		r.Log(fmt.Sprintf(format, args...))
	}
}

func (r *Runner) dry() bool { return r.Setup != nil && isDrySetup(r.Setup) }

// onBench reports whether name is a character the slots file names for this
// server: the bench-owned accounts whose carried items the teardown resets.
func (r *Runner) onBench(name string) bool {
	if len(r.Bench) == 0 {
		return false
	}
	return r.Bench[strings.ToLower(strings.TrimSpace(name))]
}

// baselineOf returns the run's baseline, creating it on first use. One
// Runner is one run, and every repeat of it shares the baseline.
func (r *Runner) baselineOf() *RunBaseline {
	if r.Baseline == nil {
		r.Baseline = NewRunBaseline()
	}
	return r.Baseline
}

// blockedOf returns the per-character block set of this run, creating it on
// first use. A sweep shares one set across its per-trial runners.
func (r *Runner) blockedOf() *BlockedCharacters {
	if r.Blocked == nil {
		r.Blocked = NewBlockedCharacters()
	}
	return r.Blocked
}

// runIDOf names this runner's run: the stamp its grant records carry, so a
// later run's teardown never settles them (items.go). One Runner is one run,
// and every repeat of it shares the stamp.
func (r *Runner) runIDOf() string {
	if r.runID == "" {
		r.runID = newRunID()
	}
	return r.runID
}

// writeRUN rewrites RUN.json with every trial finished so far, so the run
// record names the whole card even when the next trial has not run yet.
func (r *Runner) writeRUN() error {
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	started := r.started
	if started == "" {
		started = now.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")
		r.started = started
	}
	trials := make([]any, 0, len(r.trialIDs))
	for _, id := range r.trialIDs {
		trials = append(trials, id)
	}
	repeats := map[string]any{}
	for id, n := range r.repeats {
		repeats[id] = n
	}
	doc := map[string]any{
		"name": "forever-trials", "label": r.Label, "server": r.Server,
		"trials": trials, "repeats_run": repeats,
		"reps": repLogAny(r.repLog), "started": started,
		"ended":           now.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"),
		"trial_snapshots": true,
	}
	if len(r.unproven) > 0 {
		up := map[string]any{}
		for id, problems := range r.unproven {
			list := make([]any, 0, len(problems))
			for _, p := range problems {
				list = append(list, p)
			}
			up[id] = list
		}
		doc["teardown_unproven"] = up
	}
	if len(r.skipped) > 0 {
		sk := map[string]any{}
		for id, needs := range r.skipped {
			sk[id] = "needs=" + needs
		}
		doc["skipped"] = sk
	}
	return dumpDoc(joinPath(r.Out, "RUN.json"), doc)
}

// guidsDoc renders a Guids table the way setup.json carries it.
func guidsDoc(g Guids) map[string]any {
	nilStr := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	extras := make([]any, 0, len(g.Extras))
	for _, e := range g.Extras {
		extras = append(extras, e)
	}
	mobs := make([]any, 0, len(g.Mobs))
	for _, m := range g.Mobs {
		mobs = append(mobs, m)
	}
	return map[string]any{
		"player": nilStr(g.Player), "bot": nilStr(g.Bot), "pet": nilStr(g.Pet),
		"extras": extras, "mobs": mobs, "marked": nilStr(g.Marked),
	}
}

// repLogAny converts the rep log to []any: pyjson.Marshal rejects typed slices.
func repLogAny(rows []map[string]any) []any {
	out := make([]any, 0, len(rows))
	for _, r := range rows {
		out = append(out, r)
	}
	return out
}

func outcomeInvalid(outcome map[string]any) string {
	s, _ := outcome["invalid_reason"].(string)
	return s
}

func failedChecks(setup map[string]any) []map[string]any {
	var out []map[string]any
	list, _ := setup["checks"].([]any)
	for _, c := range list {
		m, _ := c.(map[string]any)
		if m == nil || pyjson.Str(m["id"]) == "config_read" {
			continue
		}
		if !boolOf(m["ok"]) {
			out = append(out, m)
		}
	}
	return out
}

func checkEvidence(m map[string]any) string {
	if s, _ := m["evidence"].(string); s != "" {
		return s
	}
	return pyjson.Str(m["id"])
}

func strOf(v any) string { return pyjson.Str(v) }

// TrialIDs lists the embedded trial ids matching args (ids or paths).
func TrialIDs(args []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, arg := range args {
		trial, err := findTrial(arg)
		if err != nil {
			return nil, err
		}
		id := pyjson.Str(trial["id"])
		if id == "" {
			return nil, errf("trial %q has no id", arg)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}
