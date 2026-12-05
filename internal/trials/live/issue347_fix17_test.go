package live

// issue347_fix17_test.go: PR #347 round 17, bench round 6 smoke 7 (2026-12-05).
//
// Row 1 (priest-holy-pws-battle-control) started with the hire Bnpri in
// combat: the arena teleport was refused `in-combat (tele)`, so the row ended
// INVALID, and the teardown could not get the hire's kit back — the module
// refused every removal `cannot-unequip`, and the fight could not be ended
// because the hire stood 1236 yd from the player, outside the serve's unit
// model, so `.combatstop Bnpri` was refused. The arena teleport now waits a
// hire's own `.tb state` out of combat (bounded, after dropping its orders),
// and the teardown's gear steps fall back to that state wait and retry once
// after it.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// hireStateAt is one `.tb state` answer for a hire standing in the arena.
func hireStateAt(name, life string) []string {
	incombat := "no"
	if life == "combat" {
		incombat = "yes"
	}
	return []string{"state-begin #T",
		"state bot=" + name + " role=healer rolesrc=forced class=priest level=40 hp=1500 hpmax=1500 hppct=100 " +
			"power=mana pw=2000 pwmax=2000 st=" + life + " incombat=" + incombat + " tgt= tgtentry= tgthp= victim= hold=no mv=follow " +
			"stuck= engine=yes pos=-11926,-1283,85 map=0 inst=0 dl=self dm=0.4 " +
			"ord=7:ok lastorder=follow co=heal nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 " +
			"eating=no drinking=no resting=no rest_why= #T",
		"state-end count=1 records=1 resting=0 ready=yes target= #T"}
}

// tbStamp replaces the placeholder token in a scripted reply with the call's
// token.
func tbStamp(tok string, lines ...string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.ReplaceAll(l, " #T", " #"+tok)
	}
	return out
}

// tbSplit separates the run token the runner appends from a scripted line.
func tbSplit(raw string) (line, tok string) {
	if i := strings.LastIndex(raw, " #"); i >= 0 {
		return raw[:i], raw[i+2:]
	}
	return raw, ""
}

// TestHireInCombatIsWaitedOutBeforeTheArenaTeleport: smoke 7's row 1 hire was
// in combat when the bench teleported it, and the module refused the teleport.
// A hire whose own state reads combat is told to drop its orders and is waited
// out (bounded) before the teleport; the row then starts.
func TestHireInCombatIsWaitedOutBeforeTheArenaTeleport(t *testing.T) {
	h, d := hireHarness(t, 3, 3)
	oldWait, oldPoll := hireCombatWait, hireCombatPoll
	hireCombatWait, hireCombatPoll = 200*time.Millisecond, time.Millisecond
	t.Cleanup(func() { hireCombatWait, hireCombatPoll = oldWait, oldPoll })

	var mu sync.Mutex
	states := map[string]int{}
	var lines []string
	h.fake.botFn = func(raw string) []string {
		line, tok := tbSplit(raw)
		fields := strings.Fields(line)
		mu.Lock()
		lines = append(lines, line)
		mu.Unlock()
		if len(fields) < 3 || fields[0] != ".tb" {
			return nil
		}
		switch fields[1] {
		case "state":
			name := fields[2]
			mu.Lock()
			states[name]++
			n := states[name]
			mu.Unlock()
			life := "non-combat"
			if name == "Bmage" && n == 1 {
				life = "combat"
			}
			return tbStamp(tok, hireStateAt(name, life)...)
		case "order":
			name := fields[2]
			verb := fields[3]
			return tbStamp(tok,
				"order-begin #T",
				"order bot="+name+" verb="+verb+" status=queued #T",
				"order-end verb="+verb+" target="+name+" count=1 records=1 queued=1 refused=0 #T")
		case "tele":
			name := fields[2]
			return tbStamp(tok,
				"tele-begin #T",
				"tele bot="+name+" status=started map=0 pos=-11926,-1283,85 #T",
				"tele-end count=1 records=1 target="+name+" bots=1 started=1 refused=0 #T")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if why := d.bringHire(ctx, "Bmage"); why != "" {
		t.Fatalf("a hire whose fight ends before the wait must be teleported: %s", why)
	}

	freeAt, teleAt := -1, -1
	for i, line := range lines {
		switch {
		case line == ".tb order Bmage free" && freeAt < 0:
			freeAt = i
		case strings.HasPrefix(line, ".tb tele Bmage ") && teleAt < 0:
			teleAt = i
		}
	}
	if freeAt < 0 {
		t.Fatalf("a hire in combat must be told to drop its orders (attack and follow) before the teleport: %v", lines)
	}
	if teleAt < 0 {
		t.Fatalf("the hire must be teleported after its fight ends: %v", lines)
	}
	if freeAt > teleAt {
		t.Fatalf("the stop order must come before the teleport (free at %d, tele at %d): %v", freeAt, teleAt, lines)
	}
	waited := false
	for _, m := range h.marks.Rows() {
		if strOf(m["kind"]) == "hire_combat" && strOf(m["bot"]) == "Bmage" && boolOf(m["ok"]) {
			waited = true
		}
	}
	if !waited {
		t.Fatalf("the wait out of combat must be marked: %v", h.marks.Rows())
	}
}

// TestHireStillInCombatMakesTheRowInvalid: a hire whose own state still reads
// combat after the bounded wait is the row's INVALID reason and no teleport is
// sent (the row does not run its trial; its teardown still restores the kit).
func TestHireStillInCombatMakesTheRowInvalid(t *testing.T) {
	h, d := hireHarness(t, 3, 3)
	oldWait, oldPoll := hireCombatWait, hireCombatPoll
	hireCombatWait, hireCombatPoll = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		hireCombatWait, hireCombatPoll = oldWait, oldPoll
	})
	var mu sync.Mutex
	var lines []string
	h.fake.botFn = func(raw string) []string {
		line, tok := tbSplit(raw)
		fields := strings.Fields(line)
		mu.Lock()
		lines = append(lines, line)
		mu.Unlock()
		if len(fields) < 3 || fields[0] != ".tb" {
			return nil
		}
		switch fields[1] {
		case "state":
			return tbStamp(tok, hireStateAt(fields[2], "combat")...)
		case "order":
			name, verb := fields[2], fields[3]
			return tbStamp(tok,
				"order-begin #T",
				"order bot="+name+" verb="+verb+" status=queued #T",
				"order-end verb="+verb+" target="+name+" count=1 records=1 queued=1 refused=0 #T")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	why := d.bringHire(ctx, "Bmage")
	want := "hire Bmage in combat at setup"
	if !strings.Contains(why, want) {
		t.Fatalf("a hire still in combat after the wait must end the row INVALID with %q, got %q", want, why)
	}
	for _, line := range lines {
		if strings.HasPrefix(line, ".tb tele") {
			t.Fatalf("nothing may be teleported while the hire still fights: %v", lines)
		}
	}
	out := hireNotBrought(why)
	if boolOf(out["ok"]) || strOf(out["ended"]) != "hire_not_brought" || !strings.Contains(strOf(out["invalid_reason"]), want) {
		t.Fatalf("the outcome must be INVALID with the reason, got %v", out)
	}
}

// TestTeardownWaitsTheHiresOwnStateOutAndRetriesTheRemoval: smoke 7's row 1
// teardown: the client's unit model read the hire out of combat (or held no row
// for it, 1236 yd away) while the module still refused the kit removal
// `cannot-unequip`, and the `.combatstop` could not be sent because the hire was
// not in the serve's model. The gear step now waits the hire's own `.tb state`
// out of combat and sends the one retry after it.
func TestTeardownWaitsTheHiresOwnStateOutAndRetriesTheRemoval(t *testing.T) {
	prov, s, _ := bagProv(t)
	const hireGUID = "0x00000000000000aa"
	prov.CharGUIDs = map[string]string{"bnpal": hireGUID}
	prov.CombatWait, prov.CombatPoll = 20*time.Millisecond, time.Millisecond
	prov.Guard = nil // the serve cannot name a far hire, so no .combatstop goes out
	s.runner.now = jumpClock(time.Second)

	var mu sync.Mutex
	fighting := true
	refusals, removes := 0, 0
	s.tbFn = func(line string) []string {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != ".tb" {
			return nil
		}
		switch fields[1] {
		case "state":
			mu.Lock()
			fight := fighting
			mu.Unlock()
			life := "non-combat"
			if fight {
				life = "combat"
			}
			return benchStateAnswer(fields[2], life, 1500, 1500)
		case "removeitem":
			mu.Lock()
			removes++
			fight := fighting
			if fight {
				// The fight ends with the refused removal: the next state
				// read (the wait's) is out of combat.
				refusals++
				fighting = false
			}
			mu.Unlock()
			if fight {
				return []string{"TortoiseBots: " + fields[2] + " is in combat (EQUIP_ERR_NOT_IN_COMBAT): the removal was refused."}
			}
			return []string{"removeitem bot=" + fields[2] + " guid=" + fields[4] + " item=7720 removed=1 left=0 from=worn #T"}
		}
		return nil
	}
	// The client's unit row reads out of combat while the module refuses: the
	// stale read is why the own state decides.
	s.fake.unitsFn = func() []map[string]any {
		return []map[string]any{{"guid": hireGUID, "name": "Bnpal", "type": "player", "level": 40,
			"health": 1500, "max_health": 1500, "power": 2000, "max_power": 2000,
			"in_combat": false, "auras": []any{}, "casting": nil, "target": ""}}
	}
	res, _, err := prov.removeBench(context.Background(), "Bnpal", hireGUID)
	if err != nil {
		t.Fatalf("the retry after the hire's fight ends must go through: %v", err)
	}
	if res.Removed != 1 {
		t.Fatalf("the retried removal must remove the instance, got %+v", res)
	}
	if refusals != 1 || removes != 2 {
		t.Fatalf("one refusal, one wait and one retry expected, saw %d refusal(s) and %d removal(s)", refusals, removes)
	}
}

// TestTeardownHireStillInCombatAfterTheWaitIsNotProven: a hire whose own state
// still reads combat after the wait sends nothing more and the step fails with
// the wait in its reason (the teardown then reports it NOT PROVEN).
func TestTeardownHireStillInCombatAfterTheWaitIsNotProven(t *testing.T) {
	prov, s, _ := bagProv(t)
	const hireGUID = "0x00000000000000aa"
	prov.CharGUIDs = map[string]string{"bnpal": hireGUID}
	prov.CombatWait, prov.CombatPoll = 10*time.Millisecond, time.Millisecond
	prov.Guard = nil
	s.runner.now = jumpClock(time.Second)

	var mu sync.Mutex
	removes := 0
	s.tbFn = func(line string) []string {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != ".tb" {
			return nil
		}
		switch fields[1] {
		case "state":
			return benchStateAnswer(fields[2], "combat", 1500, 1500)
		case "removeitem":
			mu.Lock()
			removes++
			mu.Unlock()
			return []string{"TortoiseBots: " + fields[2] + " is in combat (EQUIP_ERR_NOT_IN_COMBAT): the removal was refused."}
		}
		return nil
	}
	s.fake.unitsFn = func() []map[string]any {
		return []map[string]any{{"guid": hireGUID, "name": "Bnpal", "type": "player", "level": 40,
			"health": 1500, "max_health": 1500, "power": 2000, "max_power": 2000,
			"in_combat": false, "auras": []any{}, "casting": nil, "target": ""}}
	}
	_, _, err := prov.removeBench(context.Background(), "Bnpal", hireGUID)
	if err == nil {
		t.Fatal("a removal the hire keeps refusing as in combat after the wait must fail")
	}
	if !strings.Contains(err.Error(), "still in combat after") {
		t.Fatalf("the failure must name the wait, got %q", err.Error())
	}
	if removes != 1 {
		t.Fatalf("nothing may be sent again after the wait fails, saw %d removal(s)", removes)
	}
}
