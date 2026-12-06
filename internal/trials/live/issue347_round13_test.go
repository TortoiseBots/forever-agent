package live

// issue347_round13_test.go: PR #347 round 13 (smoke 10, 2026-12-06). The bench
// only ever kills a unit it summoned: a guid with no `summon` row in the run's
// ledger is refused in the guard itself, logged and counted, and nothing is
// sent to the serve. A recording with no event row after a failed combat-log
// watch is marked log_incomplete so no rule on another unit's events is scored
// FAIL or PASS from nothing.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

const worldMob = "0x200118000000C10000000000000010D1"

// summonLedger is a ledger holding this run's summon rows for guids, all of one entry.
func summonLedger(entry int, guids ...string) *Ledger {
	l := NewLedger("")
	for _, g := range guids {
		l.Add(map[string]any{"kind": "summon", "guid": g, "entry": entry})
	}
	return l
}

// A kill on a guid that is not in the ledger is refused before anything is
// sent: the one gm_kill call site is Guard.Kill, and `.die` through Send is held
// to the same rule.
func TestTheGuardRefusesAKillOnAGuidThatIsNotInTheSummonLedger(t *testing.T) {
	f := newFakeServe(t)
	cl := NewClient(f.rpc())
	ledger := NewLedger("")
	var mu sync.Mutex
	var logs []string
	g := NewGuard(cl, GuardOptions{Ledger: ledger, PlayerGUID: gTester,
		Summons: func() []string { return ledger.SummonGUIDs() },
		Log: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		}})
	ledger.Add(map[string]any{"kind": "summon", "guid": causeMob, "entry": 2320})

	for _, guid := range []string{worldMob, gHire, gTester, "0x0000000000000099"} {
		err := g.Kill(context.Background(), guid)
		var refused *GmRefused
		if err == nil || !asGmRefused(err, &refused) {
			t.Fatalf("a kill on %s must be refused by the guard: %v", guid, err)
		}
	}
	if err := g.Send(context.Background(), "die", TargetSummon, worldMob); err == nil {
		t.Fatal("`.die` on a world creature must be refused")
	}
	if n := f.callCount("gm_kill") + f.callCount("gm"); n != 0 {
		t.Fatalf("a refused kill must never reach the serve, saw %d calls", n)
	}
	if got := g.RefusedKills(); got != 5 {
		t.Fatalf("every refused kill is counted: want 5, got %d", got)
	}
	rows := ledger.OfKind("kill_refused")
	if len(rows) != 5 || canonGUID(strOf(rows[0]["guid"])) != canonGUID(worldMob) {
		t.Fatalf("one kill_refused ledger row per refusal expected: %v", rows)
	}
	mu.Lock()
	logged := strings.Join(logs, "\n")
	mu.Unlock()
	if !strings.Contains(logged, "refused") || !strings.Contains(logged, canonGUID(worldMob)) {
		t.Fatalf("each refusal is logged with the guid: %q", logged)
	}

	// The ledgered summon is killed as before (the live unit is the ledgered entry).
	f.units = []map[string]any{{"guid": causeMob, "entry": 2320, "type": "creature", "distance": 5.0, "level": 40}}
	if err := g.Kill(context.Background(), causeMob); err != nil {
		t.Fatalf("a ledgered summon must be killed: %v", err)
	}
	if n := f.callCount("gm_kill"); n != 1 {
		t.Fatalf("exactly the summon's kill must reach the serve, saw %d", n)
	}
	if g.RefusedKills() != 5 {
		t.Fatalf("a kill of a summon is not a refusal: %d", g.RefusedKills())
	}
}

func asGmRefused(err error, out **GmRefused) bool {
	e, ok := err.(*GmRefused)
	if ok {
		*out = e
	}
	return ok
}

// A guard with no summon source (a bare guard) refuses every kill.
func TestAGuardWithoutALedgerKillsNothing(t *testing.T) {
	f := newFakeServe(t)
	g := NewGuard(NewClient(f.rpc()), GuardOptions{PlayerGUID: gTester})
	if err := g.Kill(context.Background(), causeMob); err == nil {
		t.Fatal("a guard with no ledger must refuse a kill")
	}
	if f.callCount("gm_kill") != 0 {
		t.Fatal("nothing may reach the serve")
	}
}

// The recording of a repeat whose combat-log watch failed and that holds no
// event row is marked log_incomplete; one that holds rows, a watch that
// started and a repeat already marked are left alone.
func TestNoEventsReasonMarksOnlyAFailedWatchWithAnEmptyRecording(t *testing.T) {
	if got := noEventsReason("rpc error -32003: gm_combatlog: You should select a character or a creature.", 0, ""); !strings.Contains(got, "no event row") ||
		!strings.Contains(got, "You should select") {
		t.Fatalf("a failed watch with an empty recording must be marked: %q", got)
	}
	if got := noEventsReason("", 0, ""); got != "" {
		t.Fatalf("a watch that started is never marked: %q", got)
	}
	if got := noEventsReason("rpc error", 12, ""); got != "" {
		t.Fatalf("a recording that holds rows keeps its in-range verdicts: %q", got)
	}
	if got := noEventsReason("rpc error", 0, "the core has no command"); got != "" {
		t.Fatalf("an already marked repeat keeps its reason: %q", got)
	}
}
