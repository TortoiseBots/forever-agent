package live

// issue347_fix13_test.go: PR #347 round 13, smoke 5 (2026-12-03).
//
// Row 7 (tank-warrior-zero-rage-opening): the trial's 20 s pre-pull wait ran
// after the summon, and the hire's own AI killed the summon during it; the
// pull then found no target and the scored fight started on a refill mob. The
// wait now runs before the summon.
//
// Row 6 (tank-warrior-two-bot-tanks): the bot was still in combat at the trial
// teardown, so its kit removal was refused. The teardown now kills the trial's
// own summons and polls the character out of combat, bounded, before the kit.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// TestThePrePullWaitRunsBeforeTheSummon: smoke 5 (2026-12-03,
// tank-warrior-zero-rage-opening) had the summoned mob aggroed by the hire at
// once and killed during the trial's 20 s pre-pull idle; the pull then found
// no target, so the trial's fight started on a refill mob and the readiness
// row stayed unproven. The wait is the trial's own idle (rage decay, a
// pre-pull form) and now runs while there is no mob yet.
func TestThePrePullWaitRunsBeforeTheSummon(t *testing.T) {
	fake := newFakeServe(t)
	world := newSim(2734, 41, 1000, 0)
	fake.statusFn = world.status
	fake.unitsFn = world.unitRows
	fake.hook = world.hook
	trial := trialA5("tank_damage", 1, map[string]any{
		"pull_after_s": float64(0.05),
		"mobs": map[string]any{"role": "melee", "count": float64(1),
			"level_delta": float64(1), "refill": false},
	})
	rep, marks, _ := newRepA5(t, fake, trial, gTester, "")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rep.Collect.Start(ctx)
	sit := &LiveSituation{Arenas: arenaA5(), ArenaStateDir: t.TempDir(),
		Now:  jumpClock(2 * time.Second),
		Mobs: MobTable{"melee": {{Entry: 2734, Name: "Test Stalker", LevelMin: 40, LevelMax: 42}}},
		Log:  func(line string) { t.Log(line) }}
	out, err := sit.Run(ctx, rep)
	rep.Collect.Stop()
	if err != nil {
		t.Fatalf("situation: %v", err)
	}
	if got := strOf(out["ended"]); got != "duration" {
		t.Fatalf("ended = %q, want duration", got)
	}
	waitAt, summonAt := -1, -1
	for i, row := range marks.Rows() {
		switch strOf(row["kind"]) {
		case "prepull_wait":
			waitAt = i
		case "summon":
			if summonAt < 0 {
				summonAt = i
			}
		}
	}
	if waitAt < 0 || summonAt < 0 {
		t.Fatalf("the wait and the summon must both be marked, wait at %d, summon at %d", waitAt, summonAt)
	}
	if waitAt > summonAt {
		t.Fatalf("the pre-pull wait must run before the summon (the hire kills a live summon while the bench waits); wait at row %d, summon at %d",
			waitAt, summonAt)
	}
}

// TestTrialTeardownEndsTheBenchsFightBeforeTheKit: smoke 5's row 6 left the
// bot in combat at the trial teardown, so every kit removal was refused as
// `cannot-unequip` and the trial ended INVALID. The teardown kills the trial's
// own summons first (the bench's units) and polls the character's unit row out
// of combat before the clear; the kit is then removed and the teardown proved.
func TestTrialTeardownEndsTheBenchsFightBeforeTheKit(t *testing.T) {
	prov, s, bags := bagProv(t)
	// A tokenless `.tb` reply ends on the runner's quiet window; a clock that
	// moves a second per read ends it at once (as the player-gear world does).
	s.runner.now = jumpClock(time.Second)
	prov.OnBench = func(name string) bool { return strings.EqualFold(name, "Bnpal") }
	prov.Baseline = NewRunBaseline()
	prov.ReviveWait, prov.RevivePoll = time.Millisecond, time.Millisecond
	bags.stateAnswers = true
	kit := addPickupKit()
	for _, item := range kit {
		bags.itemSlot[item.Entry] = kitSlotIndex(item.Slot)
	}
	if _, err := prov.wearKit(context.Background(), BotSpec{Class: "paladin", Gear: "blue", Level: 40}, "Bnpal", kit); err != nil {
		t.Fatalf("the kit must be worn by the give's own instances: %v", err)
	}
	bags.lines = nil

	// The world: the trial's summon keeps the hire in combat until the bench
	// kills it; the kill ends the fight and the hire leaves combat.
	const mob = "0x2001180000024400000000000000007777"
	var mu sync.Mutex
	alive, online, kills := true, true, 0
	s.fake.unitsFn = func() []map[string]any {
		mu.Lock()
		fighting, up := alive, online
		mu.Unlock()
		rows := []map[string]any{}
		if up {
			rows = append(rows, map[string]any{"guid": gHire, "name": "Bnpal", "type": "player",
				"level": 40, "health": 1500, "max_health": 1500, "power": 0, "max_power": 100,
				"in_combat": fighting, "auras": []any{}, "casting": nil, "target": ""})
		}
		if fighting {
			rows = append(rows, map[string]any{"guid": mob, "name": "Nagaz", "type": "creature", "entry": 2320,
				"level": 40, "health": 100, "max_health": 100, "in_combat": true, "dead": false})
		}
		return rows
	}
	s.fake.hook = func(method string, params map[string]any) {
		if method != "gm_kill" {
			return
		}
		if g, _ := params["guid"].(string); canonGUID(g) == canonGUID(mob) {
			mu.Lock()
			if alive {
				kills++
			}
			alive = false
			mu.Unlock()
		}
	}

	rep := &Repeat{Client: prov.Client, Ledger: prov.Ledger, Marks: NewMarks(""), TrialID: "t",
		BotName: "Bnpal", Player: "Atank", Server: "test2",
		Guids:       Guids{Bot: gHire, Player: gTester},
		RunBaseline: prov.Baseline, OnBench: prov.OnBench, GrantPath: prov.GrantPath}
	rep.TrialHires = &[]hireTarget{{name: "Bnpal", guid: gHire}}
	rep.Ledger.Add(map[string]any{"kind": "summon", "guid": mob, "entry": 2320, "wall": rep.Marks.NowISO()})
	guard := NewGuard(prov.Client, GuardOptions{Ledger: prov.Ledger, Marks: rep.Marks, PlayerGUID: gTester,
		Summons: func() []string { return prov.Ledger.SummonGUIDs() }})
	guard.AddBench(gHire)
	rep.Guard = guard
	// The module accepts the logout and the role clear: the roster drops and
	// the server stops answering the hire's unit, the teardown's proof of a
	// release. These answers are the innermost `.tb` reply, so the ownership
	// helper's roster wrapper reads them as the module's own words.
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb logout Bnpal"):
			mu.Lock()
			online = false
			mu.Unlock()
			return []string{"TortoiseBots: Bnpal is logging out."}
		case strings.HasPrefix(line, ".tb role clear"):
			return []string{"role-begin #T", "role bot=Atank role= seq=8 status=queued #T",
				"role-end role= target=Atank count=1 records=1 queued=1 #T"}
		}
		return inner(line)
	}
	proveHireSessions(t, s, rep, "test2", "Atank", "Bnpal")

	rep.GearBefore = map[string]map[int]tbcmd.GearSlot{"bnpal": {}}
	r := &Runner{Client: rep.Client, Ledger: rep.Ledger, Server: "test2", Account: "slot-acct",
		TeardownPoll: time.Millisecond, TeardownTimeout: 10 * time.Second, LogoutWait: 5 * time.Millisecond}
	r.tbRunner = s.runner
	problems, blocked := r.trialTeardownWith(context.Background(), rep, "t")
	if len(problems) != 0 {
		t.Fatalf("a fight ended by the trial's own summon's death must leave no teardown problem: %v", problems)
	}
	if len(blocked) != 0 {
		t.Fatalf("no character may be blocked after a proved teardown: %v", blocked)
	}
	mu.Lock()
	got := kills
	mu.Unlock()
	if got != 1 {
		t.Fatalf("the trial's summon must be killed once at the teardown, saw %d", got)
	}
	// The summon was killed and the settle row proved the fight over.
	settles := rep.Ledger.OfKind("combat_settle")
	if len(settles) != 1 || !boolOf(settles[0]["ok"]) {
		t.Fatalf("one proved combat_settle row expected: %v", settles)
	}
	if got := strOf(settles[0]["evidence"]); !strings.Contains(got, "out of combat") {
		t.Fatalf("the settle row must name the proved end: %v", settles[0])
	}
	// Every kit copy is gone and the hire's slots are empty again (the empty
	// pre-trial snapshot).
	for _, item := range kit {
		if got := bags.count(item.Entry); got != 0 {
			t.Fatalf("the kit copy of item %d must be removed, bags hold %d: %v", item.Entry, got, bags.lines)
		}
	}
}
