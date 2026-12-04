package live

// sweep.go: `trials sweep --classes warrior,priest,mage,rogue`. A class
// sweep runs the trials whose hired bot class is asked, tanks first, one
// repeat per trial, and writes one card per trial plus sweep.md. A class
// whose trials are not asked is skipped BY FLAG, never silently dropped:
// druid, paladin, shaman, hunter and warlock join the sweep as their TB
// slices land.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/pjerra/forever-agent/internal/trials/pyjson"
	"github.com/pjerra/forever-agent/internal/trials/score"
)

// SweepTrial is one planned trial of a class sweep.
type SweepTrial struct {
	// Arg is what RunTrial is asked for (the trial id unless a test runs a
	// trial file); empty means ID.
	Arg       string
	ID        string
	Class     string
	Role      string
	Title     string
	Situation string
	Trial     map[string]any
}

// SweepSkip is a trial the classes did not ask for, with the reason.
type SweepSkip struct {
	ID     string
	Class  string
	Reason string
}

// SweepPlan is the sweep's order and its skips: the asked trials, tanks
// first (a tank trial's fights are the ones a class problem shows in first),
// then the rest, each group by id; and every trial whose class is not asked.
func SweepPlan(classes []string, trials []map[string]any, args []string) ([]SweepTrial, []SweepSkip) {
	want := map[string]bool{}
	for _, c := range classes {
		if c = strings.ToLower(strings.TrimSpace(c)); c != "" {
			want[c] = true
		}
	}
	matches := func(id string) bool {
		if len(args) == 0 {
			return true
		}
		for _, a := range args {
			if a == id {
				return true
			}
			if ok, _ := matchGlob(a, id); ok {
				return true
			}
		}
		return false
	}
	var picked []SweepTrial
	var skipped []SweepSkip
	for _, trial := range trials {
		id := pyjson.Str(trial["id"])
		if id == "" {
			continue
		}
		class := trialClass(trial)
		role := ""
		if bot, _ := pyjson.Object(trial["bot"]); bot != nil {
			role = pyjson.Str(bot["role"])
		}
		if !want[class] {
			skipped = append(skipped, SweepSkip{ID: id, Class: class,
				Reason: "class " + orDash(class) + " not requested (join by flag)"})
			continue
		}
		if !matches(id) {
			skipped = append(skipped, SweepSkip{ID: id, Class: class, Reason: "not matched by the trial arguments"})
			continue
		}
		situation := ""
		if sit, _ := pyjson.Object(trial["situation"]); sit != nil {
			situation = pyjson.Str(sit["kind"])
			if situation == "" {
				situation = "tank_damage"
			}
		}
		picked = append(picked, SweepTrial{ID: id, Class: class, Role: role,
			Title: pyjson.Str(trial["title"]), Situation: situation, Trial: trial})
	}
	sort.SliceStable(picked, func(i, j int) bool {
		ti, tj := picked[i].Role == "tank", picked[j].Role == "tank"
		if ti != tj {
			return ti
		}
		return picked[i].ID < picked[j].ID
	})
	sort.SliceStable(skipped, func(i, j int) bool { return skipped[i].ID < skipped[j].ID })
	return picked, skipped
}

// trialClass is the hired bot's class (the class a sweep asks about); a
// trial without a bot falls back to the player's class.
func trialClass(trial map[string]any) string {
	if bot, _ := pyjson.Object(trial["bot"]); bot != nil {
		if c := strings.ToLower(pyjson.Str(bot["class"])); c != "" {
			return c
		}
	}
	if player, _ := pyjson.Object(trial["player"]); player != nil {
		return strings.ToLower(pyjson.Str(player["class"]))
	}
	return ""
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// matchGlob is a small `*`/`?` matcher (no import of path/filepath so the
// id pattern stays platform-neutral).
func matchGlob(pattern, s string) (bool, error) {
	var rec func(p, t string) bool
	rec = func(p, t string) bool {
		for len(p) > 0 {
			switch p[0] {
			case '*':
				for len(p) > 0 && p[0] == '*' {
					p = p[1:]
				}
				if p == "" {
					return true
				}
				for i := 0; i <= len(t); i++ {
					if rec(p, t[i:]) {
						return true
					}
				}
				return false
			case '?':
				if t == "" {
					return false
				}
				p, t = p[1:], t[1:]
			default:
				if t == "" || p[0] != t[0] {
					return false
				}
				p, t = p[1:], t[1:]
			}
		}
		return t == ""
	}
	return rec(pattern, s), nil
}

// SweepRow is one sweep.md row. Teardown carries the reason a finished
// trial's teardown could not prove its characters clean; the verdict stays
// the fight's, and the failure is shown beside it and fails the sweep's exit.
type SweepRow struct {
	Trial    SweepTrial
	Verdict  string
	Reason   string
	Teardown string
	Card     string
}

// SweepMarkdown renders sweep.md: the order, one row per trial with its
// verdict, teardown state and card path, and the trials the class flag skipped.
func SweepMarkdown(rows []SweepRow, skipped []SweepSkip) string {
	var b strings.Builder
	b.WriteString("# Trials sweep\n\n")
	b.WriteString("Tanks first, then the rest, each group by trial id; one repeat and one card per trial.\n\n")
	b.WriteString("| # | trial | class | role | situation | verdict | notes | teardown | card |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	for i, row := range rows {
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s | %s | %s |\n",
			i+1, row.Trial.ID, orDash(row.Trial.Class), orDash(row.Trial.Role),
			orDash(row.Trial.Situation), orDash(row.Verdict), mdCell(row.Reason),
			mdCell(row.Teardown), row.Card)
	}
	if len(skipped) > 0 {
		b.WriteString("\nSkipped by the class flag:\n\n")
		for _, s := range skipped {
			fmt.Fprintf(&b, "- %s (%s): %s\n", s.ID, orDash(s.Class), s.Reason)
		}
	}
	return b.String()
}

// TrialDirOf is the dir RunTrial writes one trial's repeats and scored
// trial.json into: Out/<id>. The runner and the sweep's reader both go
// through it, so they can never name two different paths.
func TrialDirOf(out, id string) string { return joinPath(out, id) }

// TrialJSONPath is the scored trial file RunTrial leaves for id under out.
func TrialJSONPath(out, id string) string { return joinPath(TrialDirOf(out, id), "trial.json") }

// RunJSONPath is the run record RunTrial rewrites under out.
func RunJSONPath(out string) string { return joinPath(out, "RUN.json") }

// TrialResult reads one trial's result from the paths RunTrial wrote under
// out (the runner's Out, RUN.json there and trial.json under Out/<id>) and
// returns the sweep's single verdict: a teardown-stamped gear failure
// (trial.json INVALID with the gear record present) first, then SKIPPED from
// RUN.json, INVALID when a repeat was invalid (its reason is the first
// invalid repeat's), FAIL when a rule failed, PASS only when at least one rule
// passed and none was INCONCLUSIVE or INVALID, else INCONCLUSIVE. A file that
// is missing or unreadable is INCONCLUSIVE with that reason: never PASS. The
// gear verdict outranks the skip because the scorer's own trial.json carries
// it: a setup that skipped after a kit give and left the character's gear
// unproven is INVALID, and a sweep row that said SKIPPED would hide that.
func TrialResult(out, id string) (verdict, reason string) {
	run := map[string]any{}
	if raw, err := readFile(RunJSONPath(out)); err == nil {
		if doc, derr := pyjson.Unmarshal(raw); derr == nil {
			run, _ = pyjson.Object(doc)
		}
	}
	raw, terr := readFile(TrialJSONPath(out, id))
	var trial map[string]any
	var perr error
	if terr == nil {
		doc, derr := pyjson.Unmarshal(raw)
		if derr != nil {
			perr = derr
		} else {
			trial, _ = pyjson.Object(doc)
		}
	}
	if trial != nil && pyjson.Str(trial["verdict"]) == "INVALID" &&
		score.GearNotRestoredReason(TrialDirOf(out, id)) != "" {
		return "INVALID", pyjson.Str(trial["verdict_reason"])
	}
	if skipped, ok := pyjson.Object(run["skipped"]); ok {
		for sid, why := range skipped {
			if pyjson.Truthy(why) {
				return "SKIPPED", sid + ": " + pyjson.Str(why)
			}
		}
	}
	rows, _ := pyjson.List(run["reps"])
	invalid, invalidWhy := false, ""
	for _, raw := range rows {
		m, _ := pyjson.Object(raw)
		if m == nil || pyjson.Str(m["trial"]) != id {
			continue
		}
		if !pyjson.Truthy(m["valid"]) {
			invalid = true
			if invalidWhy == "" {
				invalidWhy = pyjson.Str(m["ended"])
			}
		}
	}
	if invalid {
		if invalidWhy == "" {
			invalidWhy = "no valid repeat"
		}
		return "INVALID", invalidWhy
	}
	if terr != nil {
		return "INCONCLUSIVE", "no scored trial file: " + trimLen(terr.Error(), 120)
	}
	if perr != nil {
		return "INCONCLUSIVE", "scored trial file unreadable: " + trimLen(perr.Error(), 120)
	}
	// A trial the teardown stamped INVALID (its character's own gear is not
	// back) keeps that verdict and its reason, whatever its rule rows say.
	if v := pyjson.Str(trial["verdict"]); v == "INVALID" {
		return v, pyjson.Str(trial["verdict_reason"])
	}
	fail, pass, open := false, false, ""
	verdicts, _ := pyjson.List(trial["verdicts"])
	for _, raw := range verdicts {
		m, _ := pyjson.Object(raw)
		switch pyjson.Str(m["verdict"]) {
		case "FAIL":
			fail = true
			if reason == "" {
				reason = pyjson.Str(m["id"]) + ": " + pyjson.Str(m["reason"])
			}
		case "PASS":
			pass = true
		case "INCONCLUSIVE", "INVALID":
			if open == "" {
				open = pyjson.Str(m["id"]) + " " + pyjson.Str(m["verdict"])
			}
		}
	}
	switch {
	case fail:
		return "FAIL", reason
	case open != "":
		return "INCONCLUSIVE", "rule not scored: " + open
	case pass:
		return "PASS", ""
	default:
		return "INCONCLUSIVE", "no rule was scored"
	}
}

// SweepStart is the sweep's once-per-character start raise: a bench character
// a crashed run, a stopped gate or an earlier manual session left dead has no
// teardown in this sweep to revive it, so the sweep revives it before its
// first trial (Provisioner.startRevive) and every later trial of the same
// character reads that attempt's outcome instead of raising it again.
type SweepStart struct {
	raised map[string]bool
}

// NewSweepStart returns an empty set.
func NewSweepStart() *SweepStart { return &SweepStart{raised: map[string]bool{}} }

// spent reports whether the sweep already handled name's start raise.
func (s *SweepStart) spent(name string) bool {
	if s == nil {
		return true
	}
	key := strings.ToLower(strings.TrimSpace(name))
	return key == "" || s.raised[key]
}

// spend records that name's start raise was handled: a readable state proved
// the character alive, or the raise was attempted. An unreadable state spends
// nothing, so the next trial of that character reads its state again.
func (s *SweepStart) spend(name string) {
	if s == nil {
		return
	}
	if key := strings.ToLower(strings.TrimSpace(name)); key != "" {
		s.raised[key] = true
	}
}

// RunSweep runs the plan trial by trial, one run dir (base/<id>) and one
// runner each, and returns one row per planned trial: the ones that ran with
// their verdict, and every one that did not run as SKIPPED with why the
// sweep stopped. It stops at an interrupt, a lost session or a teardown that
// could not be proven (the next trial would start on a dirty slot).
func RunSweep(ctx context.Context, base string, plan []SweepTrial, repeats int,
	newRunner func(dir string) *Runner, logf func(string)) []SweepRow {
	if logf == nil {
		logf = func(string) {}
	}
	rows := make([]SweepRow, 0, len(plan))
	stopped := ""
	// One block set for the whole sweep: a teardown failure blocks only the
	// characters it left dirty (blocked.go), never the trials using another.
	blocked := NewBlockedCharacters()
	// One start set for the whole sweep: a character found dead at the sweep
	// start is raised once, before its first trial, and never again.
	starts := NewSweepStart()
	for _, st := range plan {
		card := joinPath(st.ID, "card.md")
		if stopped == "" && ctx.Err() != nil {
			stopped = "interrupted"
		}
		if stopped != "" {
			rows = append(rows, SweepRow{Trial: st, Verdict: "SKIPPED",
				Reason: "not run: sweep stopped (" + stopped + ")", Card: "-"})
			continue
		}
		dir := joinPath(base, st.ID)
		runner := newRunner(dir)
		runner.Blocked = blocked
		runner.SweepStart = starts
		arg := st.Arg
		if arg == "" {
			arg = st.ID
		}
		if _, err := runner.RunTrial(ctx, arg, repeats); err != nil {
			var d *Disconnected
			var td *TeardownUnproven
			var ug *UnrecordedGrant
			var lc *LeftoversNotCleared
			// A trial that was scored keeps its verdict when only its
			// teardown failed: the fight is the trial's, the dirty character
			// is the next trial's problem (blocked above).
			if errors.As(err, &td) && td.Cause == nil && !errors.As(err, &d) && !errors.As(err, &ug) {
				logf("trials sweep: " + st.ID + ": verdict kept, teardown not proven: " + err.Error())
				if _, serr := ScoreCard(dir); serr != nil {
					logf("trials sweep: " + st.ID + ": score: " + serr.Error())
					rows = append(rows, SweepRow{Trial: st, Verdict: "INVALID", Reason: trimLen(serr.Error(), 200),
						Teardown: "not proven: " + trimLen(err.Error(), 200), Card: card})
					stopped = sweepStopAfter(st.ID, td)
					continue
				}
				verdict, reason := TrialResult(dir, st.ID)
				rows = append(rows, SweepRow{Trial: st, Verdict: verdict, Reason: reason,
					Teardown: "not proven: " + trimLen(err.Error(), 200), Card: card})
				stopped = sweepStopAfter(st.ID, td)
				continue
			}
			logf("trials sweep: " + st.ID + ": " + err.Error())
			// A trial that failed on its own (a scoring or report error, an
			// aborted repeat) is INVALID, never scored: but a teardown that
			// ran on the way out and could not be proven still belongs in
			// the row, and the characters it named are blocked for their
			// next trial, so the sweep runs the trials that use another one
			// (trials.md: a trial whose card cannot be scored is INVALID and
			// its row still carries not proven; only a teardown that named
			// no character stops the sweep).
			row := SweepRow{Trial: st, Verdict: "INVALID", Reason: trimLen(err.Error(), 200), Card: card}
			if errors.As(err, &td) {
				row.Teardown = "not proven: " + trimLen(err.Error(), 200)
			}
			rows = append(rows, row)
			switch {
			case errors.As(err, &lc):
				// A character's bags hold items the clear could not prove
				// removed: no later trial may start on them, whatever
				// character the teardown also named.
				stopped = "leftovers on " + lc.Character + " not cleared"
			case errors.As(err, &d):
				stopped = "session lost after " + st.ID
			case errors.As(err, &ug):
				// The trial's own reason (it can be wrapped by a teardown
				// problem): the grant is what stops the sweep.
				stopped = "an item grant of " + st.ID + " could not be recorded"
			case errors.As(err, &td):
				stopped = sweepStopAfter(st.ID, td)
			case ctx.Err() != nil:
				stopped = "interrupted"
			}
			continue
		}
		if _, err := ScoreCard(dir); err != nil {
			logf("trials sweep: " + st.ID + ": score: " + err.Error())
			rows = append(rows, SweepRow{Trial: st, Verdict: "INVALID", Reason: trimLen(err.Error(), 200), Card: card})
			continue
		}
		verdict, reason := TrialResult(dir, st.ID)
		rows = append(rows, SweepRow{Trial: st, Verdict: verdict, Reason: reason, Card: card})
	}
	return rows
}

// sweepStopAfter is the line an unproven teardown leaves the sweep with. A
// trial NEVER starts while the previous trial left a character's journal
// unrestored: the blocked character's kit or items are still on it, and a
// later trial on another character still starts on a bench that owes the
// server those items (smoke 6, 2026-12-04: row 8 ran while Bnwar's kit was
// still worn). An empty line means the teardown named nothing the sweep must
// stop for.
func sweepStopAfter(trialID string, td *TeardownUnproven) string {
	if td == nil {
		return ""
	}
	dirty := ""
	if len(td.Blocked) > 0 {
		names := make([]string, 0, len(td.Blocked))
		for name := range td.Blocked {
			names = append(names, name)
		}
		sort.Strings(names)
		dirty = "teardown of " + trialID + " left " + strings.Join(names, ", ") + " dirty (" +
			td.Blocked[names[0]] + "); no later trial starts while a journal is unrestored"
	}
	if td.Gear {
		// The character's own gear is not back: a later trial on it would
		// fight on the wrong gear. A blocked reason is kept beside it: it
		// names the creature a fight could not end, which the gear line alone
		// would lose.
		if dirty != "" {
			return "gear of " + trialID + " not restored; " + dirty
		}
		return "gear of " + trialID + " not restored"
	}
	if dirty != "" {
		return dirty
	}
	return "teardown of " + trialID + " not proven"
}

// SweepCounts tallies the rows by verdict.
func SweepCounts(rows []SweepRow) map[string]int {
	counts := map[string]int{}
	for _, row := range rows {
		counts[row.Verdict]++
	}
	return counts
}

// SweepExit is the sweep's exit code: 0 only when every planned trial ran,
// PASSed and left its characters provably clean. A FAIL, an INVALID, an
// INCONCLUSIVE, a SKIPPED or an unrun trial all fail the sweep, and so does a
// trial whose teardown could not be proven even when its fight scored: none
// of them is a clean PASS.
func SweepExit(rows []SweepRow, planned int) int {
	if len(rows) != planned {
		return 1
	}
	for _, row := range rows {
		if row.Verdict != "PASS" || row.Teardown != "" {
			return 1
		}
	}
	return 0
}

// SweepTeardowns counts the rows whose teardown could not be proven, for the
// summary line beside the verdict counts.
func SweepTeardowns(rows []SweepRow) int {
	n := 0
	for _, row := range rows {
		if row.Teardown != "" {
			n++
		}
	}
	return n
}

// mdCell keeps a table cell on one line and makes a pipe safe.
func mdCell(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", "/")
	if s == "" {
		return "-"
	}
	return s
}
