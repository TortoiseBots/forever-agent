package live

// issue347_fix15_test.go: PR #347 round 15 (2026-12-04), reworked in round 13
// (smoke 10, 2026-12-06).
//
// Round 14 made the trial teardown end a fight a world mob kept alive with an
// evade/leash; smoke 9 showed that never ended the fight, and round 12 then
// killed the creature. Smoke 10 killed two WORLD creatures on a fight-cause
// proof, which the bench must never do: it only kills the units it summoned (a
// `summon` row in the run's ledger). A world creature that fights a bench
// character is named (log line, fight_cause row with action world_creature),
// the fight is waited out, and when it is still on the character is marked
// with its journal kept and the sweep stops with a line "world creature in the
// fight: entry N" naming the creature (entry, guid).

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// TestAWorldMobIsNeverKilledAndMakesTheRowInvalidNamingIt: a world mob
// fights the hire and keeps fighting. The teardown must send no gm_kill, mark
// the hire (its journal kept), and stop the sweep with a line that names the
// creature's entry and guid. A direct kill attempt on it is refused in the
// guard, logged and counted.
func TestAWorldMobIsNeverKilledAndMakesTheRowInvalidNamingIt(t *testing.T) {
	prov, s, bags := bagProv(t)
	// A tokenless `.tb` reply ends on the runner's quiet window; a clock that
	// moves a second per read ends it at once (as the player-gear world does).
	s.runner.now = jumpClock(time.Second)
	prov.OnBench = func(name string) bool { return strings.EqualFold(name, "Bnwar") }
	prov.Baseline = NewRunBaseline()
	prov.ReviveWait, prov.RevivePoll = time.Millisecond, time.Millisecond
	bags.stateAnswers = true
	kit := addPickupKit()
	for _, item := range kit {
		bags.itemSlot[item.Entry] = kitSlotIndex(item.Slot)
	}
	if _, err := prov.wearKit(context.Background(), BotSpec{Class: "paladin", Gear: "blue", Level: 40}, "Bnwar", kit); err != nil {
		t.Fatalf("the kit must be worn by the give's own instances: %v", err)
	}
	bags.lines = nil

	const mob = "0x200118000000AB00000000000000188D"
	var mu sync.Mutex
	online := true
	s.fake.unitsFn = func() []map[string]any {
		mu.Lock()
		up := online
		mu.Unlock()
		rows := []map[string]any{}
		if up {
			rows = append(rows, map[string]any{"guid": gHire, "name": "Bnwar", "type": "player",
				"level": 40, "health": 1500, "max_health": 1500, "power": 0, "max_power": 100,
				"in_combat": true, "auras": []any{}, "casting": nil, "target": mob})
		}
		rows = append(rows, map[string]any{"guid": mob, "name": "Shadowmaw Panther", "type": "creature",
			"entry": 684, "level": 38, "health": 100, "max_health": 100, "in_combat": true,
			"dead": false, "target": gHire})
		return rows
	}
	// The creature keeps fighting and the bench does not kill it: no fresh
	// read can prove the fight ended, so only the mark-and-stop path is left.

	rep := &Repeat{Client: prov.Client, Ledger: prov.Ledger, Marks: NewMarks(""), TrialID: "t",
		BotName: "Bnwar", Player: "Atank", Server: "test2",
		Guids:       Guids{Bot: gHire, Player: gTester},
		RunBaseline: prov.Baseline, OnBench: prov.OnBench, GrantPath: prov.GrantPath}
	rep.TrialHires = &[]hireTarget{{name: "Bnwar", guid: gHire}}
	guard := NewGuard(prov.Client, GuardOptions{Ledger: prov.Ledger, Marks: rep.Marks, PlayerGUID: gTester,
		Summons: func() []string { return prov.Ledger.SummonGUIDs() }})
	guard.AddBench(gHire)
	rep.Guard = guard
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb logout Bnwar"):
			mu.Lock()
			online = false
			mu.Unlock()
			return []string{"TortoiseBots: Bnwar is logging out."}
		case strings.HasPrefix(line, ".tb role clear"):
			return []string{"role-begin #T", "role bot=Atank role= seq=8 status=queued #T",
				"role-end role= target=Atank count=1 records=1 queued=1 #T"}
		}
		return inner(line)
	}
	proveHireSessions(t, s, rep, "test2", "Atank", "Bnwar")

	rep.GearBefore = map[string]map[int]tbcmd.GearSlot{"bnwar": {}}
	r := &Runner{Client: rep.Client, Ledger: rep.Ledger, Server: "test2", Account: "slot-acct",
		TeardownPoll: time.Millisecond, TeardownTimeout: 60 * time.Second, LogoutWait: 5 * time.Millisecond}
	r.tbRunner = s.runner
	problems, blocked := r.trialTeardownWith(context.Background(), rep, "t")

	if n := s.fake.callCount("gm_kill"); n != 0 {
		t.Fatalf("the bench must never send gm_kill to a world creature, saw %d", n)
	}
	causes := rep.Ledger.OfKind("fight_cause")
	if len(causes) != 1 || boolOf(causes[0]["ok"]) || strOf(causes[0]["action"]) != "world_creature" {
		t.Fatalf("exactly one unproved world_creature row for the world mob expected: %v", causes)
	}
	if g := strOf(causes[0]["guid"]); canonGUID(g) != canonGUID(mob) {
		t.Fatalf("the fight_cause row must name the world mob, got %q", g)
	}
	if !strings.Contains(strOf(causes[0]["evidence"]), "entry 684") {
		t.Fatalf("the row must name the creature's entry: %v", causes[0])
	}
	var settle map[string]any
	for _, row := range rep.Ledger.OfKind("fight_settle") {
		if canonGUID(strOf(row["guid"])) == canonGUID(gHire) {
			settle = row
		}
	}
	if settle == nil || boolOf(settle["ok"]) {
		t.Fatalf("one unproved combat_settle row for the hire expected: %v", rep.Ledger.OfKind("fight_settle"))
	}
	if !strings.Contains(strOf(settle["evidence"]), "entry 684") ||
		!strings.Contains(strOf(settle["evidence"]), canonGUID(mob)) {
		t.Fatalf("the settle row must name the creature (entry, guid): %v", settle)
	}
	// The character is marked and its journal kept: the teardown says so and
	// the sweep stops on the fight, naming the creature.
	if len(problems) == 0 {
		t.Fatal("a fight whose cause cannot be killed must leave a teardown problem")
	}
	found := false
	for _, p := range problems {
		if strings.Contains(p, "entry 684") && strings.Contains(p, canonGUID(mob)) {
			found = true
		}
	}
	if !found {
		t.Fatalf("a teardown problem must name the creature (entry, guid): %v", problems)
	}
	why := blocked["Bnwar"]
	if !strings.Contains(why, "world creature in the fight: entry 684") || !strings.Contains(why, canonGUID(mob)) {
		t.Fatalf("the blocked character's reason must name the creature (entry, guid): %q", why)
	}
	// The summon hand refuses a world creature in the guard itself: nothing
	// reaches the serve, and the refusal is logged in the ledger and counted.
	before := guard.RefusedKills()
	if err := guard.Kill(context.Background(), mob); err == nil {
		t.Fatal("the summon hand accepted gm_kill on a world creature")
	}
	if s.fake.callCount("gm_kill") != 0 {
		t.Fatal("a refused gm_kill still reached the serve")
	}
	if guard.RefusedKills() != before+1 {
		t.Fatalf("the refused kill must be counted: before %d, after %d", before, guard.RefusedKills())
	}
	if refused := rep.Ledger.OfKind("kill_refused"); len(refused) == 0 || canonGUID(strOf(refused[len(refused)-1]["guid"])) != canonGUID(mob) {
		t.Fatalf("a kill_refused ledger row naming the creature expected: %v", refused)
	}
}

// TestTheSweepStopLineKeepsTheCreatureWhenGearIsAlsoUnrestored: a fight whose
// cause cannot be killed also leaves the gear check unproved, and the sweep's own
// stop line must still name the creature (entry, guid), not only the gear.
func TestTheSweepStopLineKeepsTheCreatureWhenGearIsAlsoUnrestored(t *testing.T) {
	const mob = "0x200118000000AB00000000000000188D"
	why := "Benchhire is still in combat with Shadowmaw Panther (entry 684, guid " + canonGUID(mob) + "): the kill did not end it"
	got := sweepStopAfter("t", &TeardownUnproven{Trial: "t", Gear: true,
		Blocked: map[string]string{"Bnwar": why}})
	if !strings.Contains(got, "gear of t not restored") {
		t.Fatalf("the stop line must keep the gear reason: %q", got)
	}
	if !strings.Contains(got, "entry 684") || !strings.Contains(got, canonGUID(mob)) {
		t.Fatalf("the stop line must name the creature (entry, guid): %q", got)
	}
}
