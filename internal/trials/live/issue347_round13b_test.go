package live

// issue347_round13b_test.go: PR #347 round 13, lead decisions on the review.
// A failed before-scan spawns nothing; only a new unit within the claim
// distance of the spawn point is ever a summon row; every ledger row carries a
// run id and only the current run's summon rows (with the live unit's entry
// matching) are ever killed; `trials cleanup` lists an earlier run's summons
// and never kills them; the combat-log watch names the hire, never the GM.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---- decisions 1 and 2: a failed before-scan spawns nothing -------------------

func TestTankSummonSpawnsNothingWhenTheBeforeScanFails(t *testing.T) {
	h := newTankHarness(t, 1, 1)
	// The stranger scan (the first units read) works; the entry scan fails.
	h.fake.errCodes["units"] = []int{0, -32000}
	tr := h.tank()
	if guid := tr.summonOne(context.Background(), "melee"); guid != "" {
		t.Fatalf("a summon was claimed after a failed before-scan: %s", guid)
	}
	for _, line := range h.world.lines {
		if strings.HasPrefix(line, ".npc add temp") {
			t.Fatalf("a spawn went out with no before-scan: %v", h.world.lines)
		}
	}
	if !tr.blocked || !strings.Contains(tr.blockedWhy, "nothing was spawned") {
		t.Fatalf("the step must stop INVALID with the reason: blocked=%v why=%q", tr.blocked, tr.blockedWhy)
	}
	if n := len(h.ledger.OfKind("summon")); n != 0 {
		t.Fatalf("summon rows = %d, want none", n)
	}
}

func TestDummySpawnsNothingWhenTheBeforeScanFails(t *testing.T) {
	h := newDummyHarness(t, 1)
	h.fake.errCodes["units"] = []int{0, -32000}
	run := &dummyRun{sit: h.sit, r: h.rep}
	if guid := run.summonDummy(context.Background(), 2734); guid != "" {
		t.Fatalf("a dummy was claimed after a failed before-scan: %s", guid)
	}
	for _, line := range h.world.lines {
		if strings.HasPrefix(line, ".npc add temp") {
			t.Fatalf("a spawn went out with no before-scan: %v", h.world.lines)
		}
	}
	if !strings.Contains(run.spawnInvalid, "nothing was spawned") {
		t.Fatalf("the step must stop INVALID with the reason: %q", run.spawnInvalid)
	}
	if n := len(h.ledger.OfKind("summon")); n != 0 {
		t.Fatalf("summon rows = %d, want none", n)
	}
}

// A lost spawn reply with the before-scan fine: new units are candidates, never summons.
func TestALostSpawnReplyWritesCandidateRowsNeverSummonRows(t *testing.T) {
	h := newDummyHarness(t, 1)
	h.ledger.beginRealmRead() // the run's one `.server info` read is done: the lost reply is the add's
	h.fake.errCodes["gm"] = []int{-32000}
	run := &dummyRun{sit: h.sit, r: h.rep}
	run.summonDummy(context.Background(), 2734)
	if n := len(h.ledger.OfKind("summon")); n != 0 {
		t.Fatalf("a lost reply wrote %d summon rows", n)
	}
	if n := len(h.ledger.OfKind("candidate")); n != 1 {
		t.Fatalf("candidate rows = %d, want 1", n)
	}
}

// ---- decision 1: a world mob of the same entry 10 yd away is a candidate ------

func TestASameEntryWorldMobBesideTheSpawnLeavesBothUnclaimedAndNeverKilled(t *testing.T) {
	h := newTankHarness(t, 1, 1)
	h.fake.hook = func(method string, params map[string]any) {
		if text, _ := params["text"].(string); method == "gm" && strings.HasPrefix(text, ".npc add temp ") {
			h.world.mu.Lock()
			// the real spawn at the caster's feet, and a world mob of the same entry that walked into the scan
			spawn, world := h.world.guid(), h.world.guid()
			for guid, d := range map[string]int{spawn: 0, world: 10} {
				h.world.mobs[guid] = map[string]any{"guid": guid, "name": "", "type": "unit", "entry": 2734,
					"level": 41, "distance": d, "in_combat": false, "dead": false, "health": 500, "max_health": 500}
			}
			h.world.mu.Unlock()
			return
		}
		h.world.hook(method, params)
	}
	h.sit.Now = jumpClock(3 * time.Second)
	tr := h.tank()
	// Round 15: two new units of the entry in the scan (one at the spawn point, one 10 yd away): none is provably
	// the spawn, so nothing is claimed, both are candidates and the step is INVALID.
	if guid := tr.summonOne(context.Background(), "melee"); guid != "" {
		t.Fatalf("two new units of the entry were in the scan, but %s was claimed", guid)
	}
	if n := len(h.ledger.Summons()); n != 0 {
		t.Fatalf("summon rows = %d with two new units in the scan", n)
	}
	if n := len(h.ledger.OfKind("candidate")); n != 2 {
		t.Fatalf("candidate rows = %d, want both new units", n)
	}
	if !tr.blocked || !strings.Contains(tr.blockedWhy, "summon not identified") {
		t.Fatalf("the step must be INVALID 'summon not identified': blocked=%v why=%q", tr.blocked, tr.blockedWhy)
	}
	fastTeardownRunner().repeatTeardown(context.Background(), h.rep)
	if len(h.world.killed) != 0 {
		t.Fatalf("teardown killed %v, want nothing", h.world.killed)
	}
	// and: only a world mob in view (nothing at the spawn point) is never claimed
	h2 := newTankHarness(t, 1, 1)
	h2.fake.hook = func(method string, params map[string]any) {
		if text, _ := params["text"].(string); method == "gm" && strings.HasPrefix(text, ".npc add temp ") {
			h2.world.mu.Lock()
			g := h2.world.guid()
			h2.world.mobs[g] = map[string]any{"guid": g, "name": "", "type": "unit", "entry": 2734,
				"level": 41, "distance": 10, "in_combat": false, "dead": false, "health": 500, "max_health": 500}
			h2.world.mu.Unlock()
			return
		}
		h2.world.hook(method, params)
	}
	h2.sit.Now = jumpClock(3 * time.Second)
	if g := h2.tank().summonOne(context.Background(), "melee"); g != "" {
		t.Fatalf("a lone unit 10 yd from the spawn point was claimed: %s", g)
	}
	if n := len(h2.ledger.Summons()); n != 0 {
		t.Fatalf("summon rows = %d for a unit 10 yd away", n)
	}
	if n := len(h2.ledger.OfKind("candidate")); n != 1 {
		t.Fatalf("candidate rows = %d, want 1", n)
	}
	fastTeardownRunner().repeatTeardown(context.Background(), h2.rep)
	if len(h2.world.killed) != 0 {
		t.Fatalf("a candidate was killed: %v", h2.world.killed)
	}
}

// ---- decision 3: run ids ------------------------------------------------------

func TestEveryLedgerRowCarriesTheRunIDAndAReopenStartsANewOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	first := NewLedger(path)
	first.Add(map[string]any{"kind": "summon", "guid": causeMob, "entry": 2320})
	first.Add(map[string]any{"kind": "gm", "line": ".die"})
	for _, r := range first.Rows() {
		if r["run"] != first.RunID() || first.RunID() == "" {
			t.Fatalf("row without the run id: %v", r)
		}
	}
	second := NewLedger(path)
	if second.RunID() == first.RunID() {
		t.Fatal("a reopened ledger must start a new run id")
	}
	if got := second.SummonGUIDs(); len(got) != 0 {
		t.Fatalf("the earlier run's summon is not this run's kill list: %v", got)
	}
	if got := second.OtherRunSummons(); len(got) != 1 {
		t.Fatalf("the earlier run's summon is kept as history: %v", got)
	}
	second.Add(map[string]any{"kind": "summon", "guid": worldMob, "entry": 1})
	if got := second.SummonGUIDs(); len(got) != 1 || got[0] != worldMob {
		t.Fatalf("only the new run's summon is a kill list: %v", got)
	}
	raw, _ := os.ReadFile(path)
	if strings.Count(string(raw), `"run"`) != 3 {
		t.Fatalf("every row on disk carries a run id: %s", raw)
	}
}

// An old run's summon row whose guid the core reused for a world creature: the
// guard refuses both hands and nothing reaches the serve.
func TestAnOldRunSummonRowWithAReusedGuidIsNeverKilled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	old, _ := json.Marshal(map[string]any{"kind": "summon", "guid": worldMob, "entry": 2320, "run": "an-older-run", "at": "2026-12-05T10:00:00Z"})
	noRun, _ := json.Marshal(map[string]any{"kind": "summon", "guid": gHire, "entry": 2320})
	if err := os.WriteFile(path, append(append(old, '\n'), append(noRun, '\n')...), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFakeServe(t)
	f.units = []map[string]any{{"guid": worldMob, "entry": 2320, "type": "creature", "distance": 5.0, "level": 40}}
	ledger := NewLedger(path)
	g := NewGuard(NewClient(f.rpc()), GuardOptions{Ledger: ledger, PlayerGUID: gTester, Summons: ledger.SummonGUIDs})
	if err := g.Kill(context.Background(), worldMob); err == nil {
		t.Fatal("a kill on an older run's summon guid must be refused")
	}
	if err := g.Send(context.Background(), "die", TargetSummon, worldMob); err == nil {
		t.Fatal("`.die` on an older run's summon guid must be refused")
	}
	if n := f.callCount("gm_kill") + f.callCount("gm"); n != 0 {
		t.Fatalf("nothing may reach the serve, saw %d calls", n)
	}
	// repeat teardown never lists it either
	if got := (&Runner{}).repeatMobs(&Repeat{Ledger: ledger}); len(got) != 0 {
		t.Fatalf("teardown's kill list holds an older run's guid: %v", got)
	}
}

// `trials cleanup` lists an earlier run's summon (guid, entry, last seen),
// never sends a kill, and reports a unit that still reads alive as a leftover.
func TestCleanupListsAnOlderRunsSummonsAndNeverKills(t *testing.T) {
	f := newFakeServe(t)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	prev := NewLedger(path)
	prev.Add(map[string]any{"kind": "summon", "guid": worldMob, "entry": 2320, "dir": f.server.URL, "at": "2026-12-05T10:00:00Z"})
	gone := "0x200118000000C10000000000000010D2"
	prev.Add(map[string]any{"kind": "summon", "guid": gone, "entry": 2320, "dir": f.server.URL})
	f.units = []map[string]any{{"guid": worldMob, "entry": 2320, "type": "creature", "distance": 5.0, "level": 40}}
	ledger := NewLedger(path) // the cleanup process: a new run, every row is an older run's
	rows, err := CleanupRun(context.Background(), t.TempDir(), ledger, func(dir string) (RPC, error) { return f.rpc(), nil }, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want one per older-run summon: %v", len(rows), rows)
	}
	var alive, goneRow map[string]any
	for _, r := range rows {
		if canonGUID(strOf(r["value"])) == canonGUID(worldMob) {
			alive = r
		} else {
			goneRow = r
		}
	}
	if alive == nil || RowOK(alive) {
		t.Fatalf("a unit that still reads alive is a leftover: %v", alive)
	}
	ev := RowEvidence(alive)
	for _, want := range []string{canonGUID(worldMob), "entry 2320", "2026-12-05T10:00:00Z", "by hand", "STILL ALIVE"} {
		if !strings.Contains(strings.ToLower(ev), strings.ToLower(want)) {
			t.Fatalf("the row must list %q: %s", want, ev)
		}
	}
	if goneRow == nil || !RowOK(goneRow) {
		t.Fatalf("a unit that is gone is a passing row: %v", goneRow)
	}
	if n := f.callCount("gm_kill") + f.callCount("gm"); n != 0 {
		t.Fatalf("cleanup sent %d kill/gm calls; it never kills another run's units", n)
	}
}

// ---- decision 3: the entry must match ------------------------------------------

func TestAKillOnALedgeredGuidWhoseLiveEntryDiffersIsRefused(t *testing.T) {
	f := newFakeServe(t)
	f.units = []map[string]any{{"guid": causeMob, "entry": 9999, "type": "creature", "distance": 5.0, "level": 40}}
	ledger := summonLedger(2320, causeMob)
	g := NewGuard(NewClient(f.rpc()), GuardOptions{Ledger: ledger, PlayerGUID: gTester, Summons: ledger.SummonGUIDs})
	err := g.Kill(context.Background(), causeMob)
	var refused *GmRefused
	if err == nil || !asGmRefused(err, &refused) || !strings.Contains(err.Error(), "entry 9999") {
		t.Fatalf("an entry mismatch must be refused and name both entries: %v", err)
	}
	if err := g.Send(context.Background(), "die", TargetSummon, causeMob); err == nil {
		t.Fatal("`.die` on an entry mismatch must be refused")
	}
	if n := f.callCount("gm_kill") + f.callCount("gm"); n != 0 {
		t.Fatalf("nothing may reach the serve, saw %d calls", n)
	}
	if g.RefusedKills() != 2 {
		t.Fatalf("refused kills = %d, want 2", g.RefusedKills())
	}
	// the matching entry is killed
	f.units = []map[string]any{{"guid": causeMob, "entry": 2320, "type": "creature", "distance": 5.0, "level": 40}}
	if err := g.Kill(context.Background(), causeMob); err != nil {
		t.Fatalf("a matching entry must be killed: %v", err)
	}
	if f.callCount("gm_kill") != 1 {
		t.Fatalf("gm_kill calls = %d, want 1", f.callCount("gm_kill"))
	}
}

// ---- LOW 5: world creatures do not use the kill budget ----------------------------

func TestWorldCreaturesDoNotUseTheKillBudget(t *testing.T) {
	fastCauses(t)
	f := newFakeServe(t)
	rows := []map[string]any{
		{"guid": gTester, "name": "Atank", "type": "player", "distance": 1.0, "in_combat": false},
	}
	world := make([]string, 0, maxCauseKills)
	for i := 0; i < maxCauseKills; i++ {
		g := fmt.Sprintf("0x2001180000000000000000000000%02x%02x", 0xc0+i, 0xaa)
		world = append(world, g)
		rows = append(rows, map[string]any{"guid": g, "name": "Wolf", "type": "creature", "entry": 100 + i,
			"distance": 10.0, "in_combat": true, "target": gHire})
	}
	own := "0x200118000000AB00000000000000188E"
	rows = append(rows, map[string]any{"guid": own, "name": "Mine", "type": "creature", "entry": 2320,
		"distance": 10.0, "in_combat": true, "target": gHire})
	alive := true
	f.unitsFn = func() []map[string]any {
		if alive {
			return rows
		}
		return rows[:len(rows)-1]
	}
	f.hook = func(method string, params map[string]any) {
		if g, _ := params["guid"].(string); method == "gm_kill" && canonGUID(g) == canonGUID(own) {
			alive = false
		}
	}
	cl := NewClient(f.rpc())
	sl := summonLedger(2320, own)
	g := NewGuard(cl, GuardOptions{PlayerGUID: gTester, Ledger: sl, Summons: sl.SummonGUIDs})
	g.AddBench(gHire)
	res := removeFightCauses(context.Background(), cl, g)
	if f.callCount("gm_kill") != 1 {
		t.Fatalf("the own summon after %d world creatures must still be killed, gm_kill=%d (res %+v)", maxCauseKills, f.callCount("gm_kill"), res)
	}
}

// ---- decision 6: the combat-log watch names the hire ------------------------------

func TestCombatLogModeIsGroupWhenTheHireIsInThePartyElseUnit(t *testing.T) {
	f := newFakeServe(t)
	cl := NewClient(f.rpc())
	f.script["party"] = []any{map[string]any{"in_group": true, "leader": gTester,
		"members": []any{map[string]any{"name": "Atank", "guid": gTester}, map[string]any{"name": "Hire", "guid": gHire}}}}
	if got := combatLogMode(context.Background(), cl, gHire); got != "group" {
		t.Fatalf("a hire in the party is watched as a group, got %q", got)
	}
	f.script["party"] = []any{map[string]any{"in_group": true, "leader": gTester,
		"members": []any{map[string]any{"name": "Atank", "guid": gTester}}}}
	if got := combatLogMode(context.Background(), cl, gHire); got != "unit" {
		t.Fatalf("a hire outside the party is watched as a unit, got %q", got)
	}
	f.errCodes["party"] = []int{-32000}
	if got := combatLogMode(context.Background(), cl, gHire); got != "unit" {
		t.Fatalf("an unreadable roster falls back to unit, got %q", got)
	}
}

func TestTheCombatLogWatchNamesTheHireNeverTheGM(t *testing.T) {
	for _, tc := range []struct {
		name    string
		members []any
		mode    string
	}{
		{"in party", []any{map[string]any{"name": "Atank", "guid": gTester}, map[string]any{"name": "Hire", "guid": gHire}}, "group"},
		{"not in party", []any{map[string]any{"name": "Atank", "guid": gTester}}, "unit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeServe(t)
			f.script["party"] = []any{map[string]any{"in_group": true, "leader": gTester, "members": tc.members}}
			cl := NewClient(f.rpc())
			r := &Runner{Client: cl}
			g := NewGuard(cl, GuardOptions{PlayerGUID: gTester, HireGUID: gHire})
			watchErr, incomplete := r.startCombatLogWatch(context.Background(), g, gHire, "trial", 1)
			if watchErr != "" || incomplete != "" {
				t.Fatalf("the watch must start: %q %q", watchErr, incomplete)
			}
			f.mu.Lock()
			calls := append([]fakeCall(nil), f.calls...)
			f.mu.Unlock()
			seen := 0
			for _, c := range calls {
				if c.method != "gm_combatlog" {
					continue
				}
				seen++
				var p map[string]any
				_ = json.Unmarshal(c.params, &p)
				if p["mode"] != tc.mode || canonGUID(strAny(p["guid"])) != canonGUID(gHire) {
					t.Fatalf("watch request %v must name the hire in mode %s", p, tc.mode)
				}
				if canonGUID(strAny(p["guid"])) == canonGUID(gTester) {
					t.Fatal("the watch named the GM itself")
				}
			}
			if seen != 1 {
				t.Fatalf("gm_combatlog calls = %d, want 1", seen)
			}
		})
	}
}

// ---- LOW 6: combatstop before an INVALID stop with a world creature -----------------

func TestAnInvalidStopWithAWorldCreatureSendsCombatstopForTheBenchCharacter(t *testing.T) {
	fastCauses(t)
	_, f := newSetupFake(t)
	w := &causeWorld{alive: true, canKill: false, target: gTester}
	f.statusFn = func() map[string]any {
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": 2000, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": false, "in_combat": true}
	}
	f.unitsFn = func() []map[string]any { return []map[string]any{w.mobRow()} }
	f.hook = w.hook
	ledger := NewLedger("")
	cl := NewClient(f.rpc())
	g := NewGuard(cl, GuardOptions{PlayerGUID: gTester, Ledger: ledger, Log: w.log})
	r := &Runner{TeardownWait: 50 * time.Millisecond, TeardownPoll: time.Millisecond}
	rep := &Repeat{Client: cl, Guard: g, Ledger: ledger, Guids: Guids{Player: gTester}, Player: "Acmd"}
	// the player's fight wait is the fixed 20 s: the test bounds the context instead
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	blocked := r.endTeardownFight(ctx, rep, nil, nil)
	if len(blocked) == 0 {
		t.Fatalf("a world creature that keeps the fight on must stop the run INVALID")
	}
	if f.callCount("gm_kill") != 0 {
		t.Fatalf("a world creature is never killed: %d", f.callCount("gm_kill"))
	}
	found := false
	for _, row := range ledger.OfKind("fight_end") {
		if row["action"] == "combatstop_on_invalid" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a .combatstop before the INVALID stop must be ledgered: %v", ledger.Rows())
	}
}
