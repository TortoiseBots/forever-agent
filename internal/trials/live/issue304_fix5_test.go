package live

// issue304_fix5_test.go: the four setup failures of the AFTER-8 sweep (PR
// #304, round 3). Fix 1 (an earlier run's items on a bench character) lives
// in a4_grants_test.go, fix 2 (the player kit at an empty slot) in
// playergear_test.go; this file covers fix 3 (a dead or fighting bench
// character) and fix 4 (a shield kit over the character's own two-hander).

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// preflightTrial is a small trial: its player is at the level the status row
// reports, with no stance, talents or gear, so the setup reaches the
// provisioning steps without a second fixture.
func preflightTrial() map[string]any {
	return map[string]any{
		"player":       map[string]any{"class": "warrior", "level": float64(40)},
		"setup_checks": []any{"player_level"},
	}
}

// preflightSetup builds one LiveSetup over the fake, with a short combat wait.
func preflightSetup(t *testing.T, s *setupFake) (*LiveSetup, *Repeat) {
	t.Helper()
	trial := preflightTrial()
	rep := &Repeat{Trial: trial, TrialID: "t", Client: s.runner.client, Ledger: NewLedger(""),
		Marks: NewMarks(filepath.Join(t.TempDir(), "marks.jsonl"))}
	rep.Guard = NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester})
	setup := &LiveSetup{Client: s.runner.client, Guard: rep.Guard, Ledger: rep.Ledger,
		Player: "Acmd", TBRunner: s.runner, Timeout: 2 * time.Second,
		Server: "test2", GrantPath: filepath.Join(t.TempDir(), "grants.json"),
		SessionPath: filepath.Join(t.TempDir(), "bench-sessions.json"),
		CombatWait:  500 * time.Millisecond, CombatPoll: time.Millisecond}
	return setup, rep
}

// checkRow finds one setup row by id.
func checkRow(doc map[string]any, id string) map[string]any {
	list, _ := doc["checks"].([]any)
	for _, c := range list {
		if m, ok := c.(map[string]any); ok && strOf(m["id"]) == id {
			return m
		}
	}
	return nil
}

// The player the previous trial left dead is revived before any setup step,
// and its fight is waited out: the AFTER-8 sweep's "cast refused (caster
// dead)" and "target gone" rows were the player's own corpse.
func TestSetupRevivesADeadPlayerAndWaitsOutOfCombat(t *testing.T) {
	s, f := newSetupFake(t)
	var mu sync.Mutex
	alive, combat := false, true
	reads := 0
	selected := ""
	f.statusFn = func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		reads++
		if reads >= 3 { // the dead read, the revived read, then the fight ends
			combat = false
		}
		hp := 0
		if alive {
			hp = 2000
		}
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": hp, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": !alive, "in_combat": combat, "target": selected}
	}
	f.hook = func(method string, params map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		if method == "target" {
			selected, _ = params["guid"].(string)
			return
		}
		if method != "gm" {
			return
		}
		if text, _ := params["text"].(string); text == ".revive" {
			alive = true
		}
	}
	setup, rep := preflightSetup(t, s)
	f.ownUnit = map[string]any{"guid": gTester, "name": "Acmd", "level": 40, "health": 2000,
		"max_health": 2000, "power": 100, "max_power": 100, "in_combat": false, "auras": []any{}}
	doc, err := setup.Run(context.Background(), rep)
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	row := checkRow(doc, "player_state")
	if row == nil || !rowOK(row) {
		t.Fatalf("the player's state must be proved before the setup: %v", doc["checks"])
	}
	revive := -1
	gmSeen := 0
	for _, line := range f.gmLines() {
		gmSeen++
		if line == ".revive" {
			revive = gmSeen
			break
		}
	}
	if revive < 0 {
		t.Fatalf("a dead player must be revived with .revive: %v", f.gmLines())
	}
	// Nothing may be provisioned before the revive: the setup's first `.tb`
	// line must come after it.
	f.mu.Lock()
	reviveAt, botAt := -1, -1
	for i, c := range f.calls {
		switch {
		case c.method == "gm" && reviveAt < 0:
			var p map[string]string
			_ = json.Unmarshal(c.params, &p)
			if p["text"] == ".revive" {
				reviveAt = i
			}
		case c.method == "bot" && botAt < 0:
			botAt = i
		}
	}
	f.mu.Unlock()
	if reviveAt < 0 || (botAt >= 0 && botAt < reviveAt) {
		t.Fatalf("the revive must precede every .tb line (revive=%d bot=%d)", reviveAt, botAt)
	}
}

// A player that does not leave combat within the bounded wait makes the trial
// INVALID with that reason, before any character is provisioned or equipped.
func TestSetupIsInvalidWhenThePlayerStaysInCombat(t *testing.T) {
	s, f := newSetupFake(t)
	f.statusFn = func() map[string]any {
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": 2000, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": false, "in_combat": true}
	}
	setup, rep := preflightSetup(t, s)
	setup.CombatWait = 20 * time.Millisecond
	doc, err := setup.Run(context.Background(), rep)
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	if boolOf(doc["ok"]) {
		t.Fatalf("a player still in combat must not pass the setup: %v", doc)
	}
	if reason := strOf(doc["invalid_reason"]); !strings.Contains(reason, "still in combat") {
		t.Fatalf("the invalid reason must name the fight: %q", reason)
	}
	if n := len(f.botLines()); n != 0 {
		t.Fatalf("nothing may be provisioned while the player fights, saw %d .tb line(s): %v", n, f.botLines())
	}
	for _, line := range f.gmLines() {
		if strings.HasPrefix(line, ".additem") {
			t.Fatalf("no item may be given while the player fights: %v", f.gmLines())
		}
	}
}

// benchStateAnswer is one `.tb state` answer for a hire, alive or dead.
func benchStateAnswer(name, life string, hp, hpmax int) []string {
	incombat := "no"
	if life == "combat" {
		incombat = "yes"
	}
	hppct := 0
	if hpmax > 0 && hp > 0 {
		hppct = hp * 100 / hpmax
	}
	return []string{"state-begin #T",
		fmt.Sprintf("state bot=%s role=healer rolesrc=forced class=priest level=40 hp=%d hpmax=%d hppct=%d "+
			"power=mana pw=2000 pwmax=2000 st=%s incombat=%s tgt= tgtentry= tgthp= victim= hold=no mv=follow "+
			"stuck= engine=yes pos=1.0,2.0,3.0 map=0 inst=0 dl=self dm=2.4 ord=7:ok lastorder=stay co=heal nc= "+
			"cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 eating=no drinking=no resting=no "+
			"rest_why= #T", name, hp, hpmax, hppct, life, incombat),
		"state-end count=1 records=1 resting=0 ready=yes target= #T"}
}

// The hire the previous trial left dead is revived before its kit is given or
// worn: a corpse refuses every equip (EQUIP_ERR_PLAYER_DEAD, 2 of the
// AFTER-8 rows).
func TestHireGearRevivesADeadCharacterBeforeItGives(t *testing.T) {
	prov, s, _ := bagProv(t)
	benchGrants(prov, "Bheal")
	var mu sync.Mutex
	dead, revives := true, 0
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case line == ".tb state Bheal":
			if dead {
				return benchStateAnswer("Bheal", "dead", 0, 1500)
			}
			return benchStateAnswer("Bheal", "non-combat", 1500, 1500)
		case line == ".tb revive Bheal":
			dead = false
			revives++
			return []string{"revive-begin #T",
				"revive bot=Bheal tag=PRACTICE status=revived practice=yes #T",
				"revive-end count=1 records=1 tag=PRACTICE target=Bheal bots=1 revived=1 refused=0 #T"}
		}
		return inner(line)
	}
	row, gerr := prov.ensureBotGear(context.Background(),
		BotSpec{Class: "priest", Items: []TrialItem{{Name: "Sweet Nectar", Count: 20}}}, "Bheal")
	if gerr != nil {
		t.Fatalf("the gear step must not stop on a revived hire: %v", gerr)
	}
	if !rowOK(row) {
		t.Fatalf("a dead hire must be revived before its give: %v", row)
	}
	mu.Lock()
	got := revives
	mu.Unlock()
	if got != 1 {
		t.Fatalf("exactly one .tb revive must go out, saw %d", got)
	}
}

// A hire still in combat is waited out (bounded) before its give: the core
// refuses an equip then (EQUIP_ERR_NOT_IN_COMBAT, 2 of the AFTER-8 rows).
func TestHireGearWaitsOutOfCombatBeforeItGives(t *testing.T) {
	prov, s, _ := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.CharGUIDs = map[string]string{"bheal": gHire}
	prov.CombatWait = 500 * time.Millisecond
	prov.CombatPoll = time.Millisecond
	f := s.fake
	var mu sync.Mutex
	combatReads := 0
	f.unitsFn = func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
			"health": 1500, "max_health": 1500, "power": 2000, "max_power": 2000,
			"in_combat": combatReads < 2, "auras": []any{}, "casting": nil, "target": ""}}
	}
	f.hook = func(method string, _ map[string]any) {
		if method == "unit" {
			mu.Lock()
			combatReads++
			mu.Unlock()
		}
	}
	row, gerr := prov.ensureBotGear(context.Background(),
		BotSpec{Class: "priest", Items: []TrialItem{{Name: "Sweet Nectar", Count: 20}}}, "Bheal")
	if gerr != nil {
		t.Fatalf("the gear step must not stop after the fight ends: %v", gerr)
	}
	if !rowOK(row) {
		t.Fatalf("a hire's fight must be waited out before the give: %v", row)
	}
	mu.Lock()
	got := combatReads
	mu.Unlock()
	if got < 2 {
		t.Fatalf("the setup must read the fight until it ends, saw %d live read(s)", got)
	}
}

// A shield the kit names while the hire's own two-handed weapon is worn is a
// kit-data problem, reported as INVALID with the reason: the kit carries no
// one-handed pairing, and the bench never takes off a piece it did not give.
func TestShieldKitWithTheOwnTwoHanderIsAKitDataInvalid(t *testing.T) {
	prov, _, bags := bagProv(t)
	kit := botGearKit("paladin", "blue", 40)
	if len(kit) == 0 {
		t.Fatal("no paladin blue kit")
	}
	for _, item := range kit {
		bags.itemSlot[item.Entry] = kitSlotIndex(item.Slot)
	}
	bags.setWorn(15, 999) // the hire's own two-hander
	bags.twoHandWorn = true
	row, gerr := prov.ensureBotGear(context.Background(),
		BotSpec{Class: "paladin", Gear: "blue", Level: 40}, "Bheal")
	if gerr != nil {
		t.Fatalf("a kit-data refusal is a row, not a stop of the sweep: %v", gerr)
	}
	if row == nil || rowOK(row) {
		t.Fatalf("the shield must not pass while a two-hander is worn: %v", row)
	}
	ev := rowEvidence(row)
	if strings.Contains(ev, "SKIPPED needs=") {
		t.Fatalf("a two-hander is kit data, not a missing server capability: %q", ev)
	}
	if !strings.Contains(ev, "kit data") || !strings.Contains(ev, "EQUIP_ERR_2HANDED_EQUIPPED") {
		t.Fatalf("the row must name the kit-data cause: %q", ev)
	}
	if got := bags.wornAt(15); got != 999 {
		t.Fatalf("the hire's own two-hander must stay worn, slot15=%d", got)
	}
}
