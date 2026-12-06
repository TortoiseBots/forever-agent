package live

// issue347_fix12_test.go: PR #347 round 12.
//
// The combat wait of a gear step (60 s) ran inside the step's own 20 s context,
// so a bot that stayed in combat for the whole wait left the step with a dead
// context (teardown: the step went out on an expired context and failed
// INVALID again; setup: the unit read failed and `.combatstop` was never sent).
// The wait and the combat end now run on a context of their own and the gear
// step gets a fresh per-step context. These tests keep the wait LONGER than
// the step's own timeout, as the live values are, and drive the same callers
// the teardown uses (ClearGiven).
//
// A character whose fight could not be ended once is marked: its later steps
// answer botInCombat at once and send nothing.

import (
	"context"
	"strings"
	"testing"
	"time"
)

// longWaits sets the live shape in small numbers: a combat wait several times
// the step timeout (60 s against 20 s live).
func longWaits(prov *Provisioner) {
	prov.Timeout = 300 * time.Millisecond
	prov.CombatWait = 900 * time.Millisecond
	prov.CombatPoll = 5 * time.Millisecond
	// A tokenless removal answer ends at the collector's quiet window (seconds
	// by default), which is not what these tests time.
	prov.TB.Base.Quiet = 20 * time.Millisecond
}

// A bot in combat for the whole combat wait, which is longer than a step's
// timeout, is combat-stopped and its gear put back within the step's own
// timeout: teardown shape (a Step factory) and setup shape (none).
func TestCombatWaitLongerThanTheStepTimeoutStillEndsTheFightAndPutsTheGearBack(t *testing.T) {
	for _, teardown := range []bool{true, false} {
		name := "setup"
		if teardown {
			name = "teardown"
		}
		t.Run(name, func(t *testing.T) {
			prov, s, f, bags, ownMain, ownLegs := fightKit(t)
			fb := &fightBench{name: "Bnpal", inCombat: true}
			fightOn(prov, s, f, bags, fb)
			longWaits(prov)
			if teardown {
				prov.Step = func() (context.Context, context.CancelFunc) {
					return context.WithCancel(context.Background())
				}
			}
			start := time.Now()
			ev, ok := prov.ClearGiven(context.Background(), "Bnpal")
			if !ok {
				t.Fatalf("a fight that outlasts the step timeout must still be ended and the gear put back: %s", ev)
			}
			if fb.stops != 1 {
				t.Fatalf("the fight must be ended once with .combatstop, saw %d", fb.stops)
			}
			if fb.refusals != 0 {
				t.Fatalf("no gear step may be sent into the fight (refused %d)", fb.refusals)
			}
			if time.Since(start) < prov.CombatWait {
				t.Fatalf("the wait must have run its full %s before the stop, took %s", prov.CombatWait, time.Since(start))
			}
			if got := bags.wornGUIDAt(15); got != ownMain {
				t.Fatalf("the own two-hander must be worn again by its instance %s, got %q (%s)", ownMain, got, ev)
			}
			if got := bags.wornGUIDAt(6); got != ownLegs {
				t.Fatalf("the own legs must be worn again by their instance %s, got %q (%s)", ownLegs, got, ev)
			}
		})
	}
}

// One equip, the setup's caller shape: the combat wait outlasts the step
// timeout and the equip still goes out on a fresh step context.
func TestEquipAfterACombatWaitLongerThanTheStepTimeout(t *testing.T) {
	prov, s, f, bags, ownMain, _ := fightKit(t)
	fb := &fightBench{name: "Bnpal", inCombat: true}
	fightOn(prov, s, f, bags, fb)
	longWaits(prov)
	eres, err := prov.equipBench(context.Background(), "Bnpal", ownMain)
	if err != nil || eres.Result != "equipped" {
		t.Fatalf("the equip after the combat end must go through: %v %+v", err, eres)
	}
	if fb.stops != 1 {
		t.Fatalf("one .combatstop expected, saw %d", fb.stops)
	}
}

// After a combat end failed once, the character is marked: every later step
// answers botInCombat at once, nothing is waited on and nothing is sent, and
// the journal is kept (the first answer's own rule).
func TestStuckFightFailsTheLaterStepsOfTheSameBotFast(t *testing.T) {
	prov, s, f, bags, ownMain, _ := fightKit(t)
	fb := &fightBench{name: "Bnpal", inCombat: true, stopFails: true}
	fightOn(prov, s, f, bags, fb)
	prov.CombatWait = 200 * time.Millisecond
	prov.CombatPoll = 5 * time.Millisecond
	ctx := context.Background()
	if _, err := prov.equipBench(ctx, "Bnpal", ownMain); err == nil {
		t.Fatal("a fight that cannot be ended must fail the step")
	} else if _, ok := asBotInCombat(err); !ok {
		t.Fatalf("the answer must be a botInCombat error: %v", err)
	}
	if fb.stops != 1 {
		t.Fatalf("one .combatstop expected, saw %d", fb.stops)
	}
	linesBefore := len(bags.lines)
	start := time.Now()
	_, err1 := prov.equipBench(ctx, "Bnpal", ownMain)
	_, _, err2 := prov.unequipBench(ctx, "Bnpal", ownMain)
	_, _, err3 := prov.removeBench(ctx, "Bnpal", ownMain)
	if took := time.Since(start); took > prov.CombatWait/2 {
		t.Fatalf("the later steps must fail at once, they took %s", took)
	}
	for i, err := range []error{err1, err2, err3} {
		ic, ok := asBotInCombat(err)
		if !ok || !strings.Contains(ic.Error(), "nothing more is sent") {
			t.Fatalf("step %d must answer the marked botInCombat: %v", i, err)
		}
	}
	if fb.stops != 1 || len(bags.lines) != linesBefore {
		t.Fatalf("nothing more may be sent: %d stops, lines %v", fb.stops, bags.lines[linesBefore:])
	}
	// Another character is not marked.
	if prov.stuckErr("Other") != nil {
		t.Fatal("only the character whose fight failed is marked")
	}
}
