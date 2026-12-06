package live

// fightcause_test.go: PR #347 round 12 (smoke 9, 2026-12-05), tightened by
// round 13 (smoke 10, 2026-12-06). A bench character still in combat is no
// longer waited on or stopped alone: the fight ends by removing its cause, but
// the bench only ever kills a unit it summoned (a `summon` row in the run's
// ledger). A world mob with a bench character in its attack list is named (log
// line, fight_cause row with action world_creature) and never killed; the
// fight is waited out and, when it is still on, the reason is "world creature
// in the fight: entry N". The fake mob restarts the fight the moment a
// `.combatstop` clears it, as a live mob does, so only its death ends it.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	causeMob     = "0x200118000000AB00000000000000188D"
	causeBenchOf = "Benchhire"
)

// fastCauses shortens the kill proof's waits for the duration of a test.
func fastCauses(t *testing.T) {
	t.Helper()
	oldSettle, oldPoll := causeSettle, causePoll
	causeSettle, causePoll = 200*time.Millisecond, time.Millisecond
	t.Cleanup(func() { causeSettle, causePoll = oldSettle, oldPoll })
}

// causeWorld is a mob that attacks the bench hire (or the player) and keeps
// the fight on until a gm_kill reaches it. canKill false makes the serve
// refuse every kill.
type causeWorld struct {
	mu      sync.Mutex
	alive   bool
	kills   int
	stops   int
	target  string
	logs    []string
	canKill bool
}

func (w *causeWorld) isAlive() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.alive
}

func (w *causeWorld) mobRow() map[string]any {
	return map[string]any{"guid": causeMob, "name": "Shadowmaw Panther", "type": "creature",
		"entry": 684, "level": 38, "health": 100, "max_health": 100, "in_combat": true,
		"dead": false, "target": w.target, "distance": 12.0}
}

func (w *causeWorld) hook(method string, params map[string]any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch method {
	case "gm_kill":
		if g, _ := params["guid"].(string); canonGUID(g) == canonGUID(causeMob) && w.canKill {
			w.kills++
			w.alive = false
		} else if canonGUID(g) == canonGUID(causeMob) {
			w.kills++
		}
	case "gm":
		if text, _ := params["text"].(string); strings.HasPrefix(text, ".combatstop") {
			w.stops++
		}
	}
}

func (w *causeWorld) log(format string, args ...any) {
	w.mu.Lock()
	w.logs = append(w.logs, fmt.Sprintf(format, args...))
	w.mu.Unlock()
}

func (w *causeWorld) logged() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Join(w.logs, "\n")
}

// hireProv is a provisioner over a fake serve in which the hire (benchhire)
// is in combat for as long as the mob lives.
func hireProv(t *testing.T, canKill bool) (*Provisioner, *fakeServe, *causeWorld) {
	t.Helper()
	fastCauses(t)
	s, f := newSetupFake(t)
	w := &causeWorld{alive: true, canKill: canKill, target: gHire}
	f.unitsFn = func() []map[string]any {
		w.mu.Lock()
		defer w.mu.Unlock()
		rows := []map[string]any{{"guid": gHire, "name": causeBenchOf, "type": "player", "level": 40,
			"health": 1500, "max_health": 1500, "power": 0, "max_power": 100, "distance": 5.0,
			"in_combat": w.alive, "auras": []any{}, "casting": nil, "target": ""}}
		if w.alive {
			rows = append(rows, w.mobRow())
		}
		return rows
	}
	f.hook = w.hook
	if !canKill {
		f.errCodes["gm_kill"] = []int{-32000, -32000, -32000, -32000, -32000, -32000, -32000, -32000}
		f.errMsg["gm_kill"] = "gm refused: die"
	}
	ledger := NewLedger("")
	prov := &Provisioner{Client: s.runner.client, Ledger: ledger, Player: "Atank",
		Guard:      NewGuard(s.runner.client, GuardOptions{Ledger: ledger, PlayerGUID: gTester, Log: w.log}),
		CharGUIDs:  map[string]string{strings.ToLower(causeBenchOf): gHire},
		CombatWait: 50 * time.Millisecond, CombatPoll: time.Millisecond}
	return prov, f, w
}

// A world mob (no summon row in the ledger) keeps the hire in combat and
// restarts the fight after every `.combatstop`. The bench does NOT kill it
// (smoke 10: two world creatures were killed on a fight-cause proof): no
// gm_kill goes out, the mob is named in a log line and a fight_cause row, and
// the setup fails with "world creature in the fight: entry 684". Before round
// 13 the bench sent gm_kill to the mob.
func TestSetupNeverKillsAWorldMobThatKeepsAHireInCombat(t *testing.T) {
	prov, f, w := hireProv(t, true)
	why := prov.waitOutOfCombatFor(context.Background(), causeBenchOf)
	if !strings.Contains(why, "world creature in the fight: entry 684") || !strings.Contains(why, canonGUID(causeMob)) {
		t.Fatalf("a fight a world mob keeps on must fail the setup naming the creature: %q", why)
	}
	if !w.isAlive() || f.callCount("gm_kill") != 0 {
		t.Fatalf("a world creature must never be killed: alive=%v gm_kill=%d", w.isAlive(), f.callCount("gm_kill"))
	}
	if n := f.callCount("fight_units"); n != 0 {
		t.Fatalf("the bench no longer registers a fight allowlist, saw %d fight_units calls", n)
	}
	rows := prov.Ledger.OfKind("fight_cause")
	if len(rows) != 1 || boolOf(rows[0]["ok"]) || strOf(rows[0]["action"]) != "world_creature" ||
		canonGUID(strOf(rows[0]["guid"])) != canonGUID(causeMob) {
		t.Fatalf("one unproved world_creature row naming the mob expected: %v", rows)
	}
	if got := w.logged(); !strings.Contains(got, "world creature in the fight") || !strings.Contains(got, "entry 684") ||
		!strings.Contains(got, canonGUID(causeMob)) {
		t.Fatalf("a named log line with entry and guid must record the creature: %q", got)
	}
}

// The player's own fight at setup: a mob that keeps the session's character in
// combat and is a ledgered summon is killed, and the character reads calm
// without a bare wait.
func TestOwnFightIsEndedByKillingTheTrialsOwnSummon(t *testing.T) {
	fastCauses(t)
	_, f := newSetupFake(t)
	w := &causeWorld{alive: true, canKill: true, target: gTester}
	f.statusFn = func() map[string]any {
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": 2000, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": false, "in_combat": w.isAlive()}
	}
	f.unitsFn = func() []map[string]any {
		if w.isAlive() {
			return []map[string]any{w.mobRow()}
		}
		return nil
	}
	f.hook = w.hook
	setup := &LiveSetup{CombatWait: 50 * time.Millisecond, CombatPoll: time.Millisecond}
	sl := summonLedger(684, causeMob)
	g := NewGuard(NewClient(f.rpc()), GuardOptions{PlayerGUID: gTester, Log: w.log, Ledger: sl,
		Summons: sl.SummonGUIDs})
	if why := setup.waitOwnCombat(context.Background(), NewClient(f.rpc()), g); why != "" {
		t.Fatalf("the player's fight must end once its summoned cause is killed: %s", why)
	}
	if f.callCount("gm_kill") != 1 {
		t.Fatalf("the summon must be killed once, saw %d", f.callCount("gm_kill"))
	}
	if !strings.Contains(w.logged(), "entry 684") {
		t.Fatalf("a named log line must record the kill: %q", w.logged())
	}
}

// The same fight with a world mob (no summon row): never killed, the setup
// fails and names the creature.
func TestOwnFightNeverKillsAWorldMob(t *testing.T) {
	fastCauses(t)
	_, f := newSetupFake(t)
	w := &causeWorld{alive: true, canKill: true, target: gTester}
	f.statusFn = func() map[string]any {
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": 2000, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": false, "in_combat": w.isAlive()}
	}
	f.unitsFn = func() []map[string]any { return []map[string]any{w.mobRow()} }
	f.hook = w.hook
	// A wider wait than the other tests: under a loaded host the first status read
	// must finish inside it, or the reason would be the read timeout instead.
	setup := &LiveSetup{CombatWait: 600 * time.Millisecond, CombatPoll: time.Millisecond}
	g := NewGuard(NewClient(f.rpc()), GuardOptions{PlayerGUID: gTester, Log: w.log})
	why := setup.waitOwnCombat(context.Background(), NewClient(f.rpc()), g)
	if !strings.Contains(why, "world creature in the fight: entry 684") {
		t.Fatalf("the reason must name the world creature: %q", why)
	}
	if f.callCount("gm_kill") != 0 || !w.isAlive() {
		t.Fatalf("a world creature must never be killed, gm_kill=%d alive=%v", f.callCount("gm_kill"), w.isAlive())
	}
}

// A creature the trial itself spawned and that is still attacking is killed by
// the same pass, through the trial's own summon hand (trial_units).
func TestATrialSummonStillAttackingIsKilledAsACause(t *testing.T) {
	fastCauses(t)
	_, f := newSetupFake(t)
	w := &causeWorld{alive: true, canKill: true, target: gHire}
	f.unitsFn = func() []map[string]any {
		w.mu.Lock()
		defer w.mu.Unlock()
		rows := []map[string]any{{"guid": gHire, "name": causeBenchOf, "type": "player", "level": 40,
			"distance": 5.0, "in_combat": w.alive, "target": ""}}
		if w.alive {
			rows = append(rows, w.mobRow())
		}
		return rows
	}
	f.hook = w.hook
	cl := NewClient(f.rpc())
	sl := summonLedger(684, causeMob)
	g := NewGuard(cl, GuardOptions{PlayerGUID: gTester, Log: w.log, Ledger: sl,
		Summons: sl.SummonGUIDs})
	g.AddBench(gHire)
	res := removeFightCauses(context.Background(), cl, g)
	if len(res.Killed) != 1 || len(res.Remaining) != 0 {
		t.Fatalf("the summon must be killed and proved: %+v", res)
	}
	if f.callCount("gm_kill") != 1 || f.callCount("fight_units") != 0 || len(res.World) != 0 {
		t.Fatalf("a summon is killed through trial_units, not fight_units: kill=%d fight_units=%d",
			f.callCount("gm_kill"), f.callCount("fight_units"))
	}
}

// A creature that is not near the bench, not in combat, or that no bench
// character fights is never a cause: only the attack list counts.
func TestOnlyCreaturesFightingTheBenchAreCauses(t *testing.T) {
	_, f := newSetupFake(t)
	f.unitsFn = func() []map[string]any {
		return []map[string]any{
			{"guid": gHire, "name": causeBenchOf, "type": "player", "level": 40, "distance": 5.0, "in_combat": true,
				"target": "0x200118000000AB000000000000001999"},
			// Selected by the hire but out of combat: no cause.
			{"guid": "0x200118000000AB000000000000001999", "name": "Mottled Boar", "type": "creature", "entry": 3098,
				"distance": 6.0, "in_combat": false, "target": ""},
			// In combat but fighting someone else far away: no cause.
			{"guid": "0x200118000000AB000000000000001A00", "name": "Elsewhere", "type": "creature", "entry": 1,
				"distance": 30.0, "in_combat": true, "target": "0x0000000000000099"},
			// Attacks the hire but stands 55 yd away: out of range.
			{"guid": "0x200118000000AB000000000000001A01", "name": "Far", "type": "creature", "entry": 2,
				"distance": 55.0, "in_combat": true, "target": gHire},
			// A dead one: no cause.
			{"guid": "0x200118000000AB000000000000001A02", "name": "Corpse", "type": "creature", "entry": 3,
				"distance": 5.0, "in_combat": true, "dead": true, "target": gHire},
			// The cause: in combat, 20 yd, targets the hire.
			{"guid": causeMob, "name": "Shadowmaw Panther", "type": "creature", "entry": 684,
				"distance": 20.0, "in_combat": true, "target": gHire},
		}
	}
	cl := NewClient(f.rpc())
	g := NewGuard(cl, GuardOptions{PlayerGUID: gTester})
	g.AddBench(gHire)
	got, err := findFightCauses(context.Background(), cl, g)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || canonGUID(got[0].GUID) != canonGUID(causeMob) || got[0].Entry != 684 {
		t.Fatalf("only the creature fighting the hire within 40 yd is a cause: %+v", got)
	}
}
