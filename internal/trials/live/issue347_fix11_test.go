package live

// issue347_fix11_test.go: PR #347 round 11, the bench round 6 smoke 4 on
// forever-test5.
//
// After a trial the bench's bot characters (and the player) were still in
// combat, so every kit removal and put-back was refused as in combat
// (EQUIP_ERR_NOT_IN_COMBAT, "cannot-unequip"), and the next setup failed on the
// leftover kit. A gear step now waits (bounded) for the character to leave
// combat, ends the fight with the core's `.combatstop <name>` through the GM
// guard when it does not, and sends the step again once when the module still
// refuses it as in combat. The setup's 20 s wait ends the fight the same way.
// A fight that cannot be ended keeps the journal, and the next setup replays it.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// fightBench is the bench's own bot in a fight. While inCombat is set the module
// refuses every equip, unequip and removal of the bot as the core does
// (EQUIP_ERR_NOT_IN_COMBAT) and `.tb state` reads the bot in combat. A
// `.combatstop <bot>` line through the guard ends the fight, unless stopFails
// is set (the stop is sent and changes nothing). stale keeps the serve's unit
// row reading out of combat while the module still refuses.
type fightBench struct {
	mu        sync.Mutex
	name      string
	inCombat  bool
	stale     bool
	stopFails bool
	refusals  int
	stops     int
}

// unitInCombat is the serve's unit row of the bot: in combat unless stale.
func (fb *fightBench) unitInCombat() bool {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	return fb.inCombat && !fb.stale
}

// hook counts the `.combatstop` the guard sends and ends the fight with it.
func (fb *fightBench) hook(method string, params map[string]any) {
	if method != "gm" {
		return
	}
	if text, _ := params["text"].(string); text == ".combatstop "+fb.name {
		fb.mu.Lock()
		defer fb.mu.Unlock()
		fb.stops++
		if !fb.stopFails {
			fb.inCombat = false
		}
	}
}

// answer wraps the bag fake's `.tb` answers with the fight.
func (fb *fightBench) answer(bags *bagModel) func(string) []string {
	return func(line string) []string {
		f := strings.Fields(line)
		fb.mu.Lock()
		fight := fb.inCombat
		fb.mu.Unlock()
		if len(f) < 3 || f[0] != ".tb" || !fight || f[2] != fb.name {
			return bags.answer(line)
		}
		switch f[1] {
		case "state":
			return benchStateAnswer(f[2], "combat", 1500, 1500)
		case "equip":
			fb.mu.Lock()
			fb.refusals++
			fb.mu.Unlock()
			return []string{"equip-begin #T",
				fmt.Sprintf("equip bot=%s guid=%s result=refused why=EQUIP_ERR_NOT_IN_COMBAT #T", f[2], f[4]),
				fmt.Sprintf("equip-end bot=%s count=1 records=1 #T", f[2])}
		case "unequip":
			fb.mu.Lock()
			fb.refusals++
			fb.mu.Unlock()
			return []string{fmt.Sprintf("unequip bot=%s guid=%s result=refused why=EQUIP_ERR_NOT_IN_COMBAT", f[2], f[4])}
		case "removeitem":
			fb.mu.Lock()
			fb.refusals++
			fb.mu.Unlock()
			return []string{fmt.Sprintf("TortoiseBots: %s is in combat (EQUIP_ERR_NOT_IN_COMBAT): the removal was refused.", f[2])}
		}
		return bags.answer(line)
	}
}

// fightKit stages the paladin's round-6 kit on Bnpal exactly as keptKit does,
// and keeps the setup fake so a test can put a fight on the bot.
func fightKit(t *testing.T) (*Provisioner, *setupFake, *fakeServe, *bagModel, string, string) {
	t.Helper()
	prov, s, bags := bagProv(t)
	prov.OnBench = func(name string) bool { return strings.EqualFold(name, "Bnpal") }
	prov.Baseline = NewRunBaseline()
	prov.ReviveWait, prov.RevivePoll = time.Millisecond, time.Millisecond
	bags.stateAnswers = true
	bags.setWorn(3, 45)
	bags.setWorn(6, 44)
	bags.setWorn(7, 43)
	bags.setWorn(15, 2361)
	ownMain := itemGUID(t, bags, 2361)
	ownLegs := itemGUID(t, bags, 44)
	bags.twoHandWorn = true
	bags.equipDisplaces = true
	kit := addPickupKit()
	for _, item := range kit {
		bags.itemSlot[item.Entry] = kitSlotIndex(item.Slot)
	}
	row, err := prov.wearKit(context.Background(), BotSpec{Class: "paladin", Gear: "blue", Level: 40}, "Bnpal", kit)
	if err != nil || row == nil || !rowOK(row) {
		t.Fatalf("the kit must be worn by the give's own instances: %v %v", row, err)
	}
	bags.lines = nil
	return prov, s, s.fake, bags, ownMain, ownLegs
}

// fightOn puts fb on the bot: the module's answers, the serve's unit row and the
// guard's `.combatstop` all read the same fight. CombatWait keeps the bounded
// waits short.
func fightOn(prov *Provisioner, s *setupFake, f *fakeServe, bags *bagModel, fb *fightBench) {
	prov.CombatWait = 20 * time.Millisecond
	prov.CombatPoll = time.Millisecond
	prov.CharGUIDs = map[string]string{"bnpal": gHire}
	s.tbFn = fb.answer(bags)
	f.unitsFn = func() []map[string]any {
		return []map[string]any{{"guid": gHire, "name": "Bnpal", "type": "player", "level": 40,
			"health": 1500, "max_health": 1500, "power": 2000, "max_power": 2000,
			"in_combat": fb.unitInCombat(), "auras": []any{}, "casting": nil, "target": ""}}
	}
	f.hook = fb.hook
}

// A bot still in combat after the trial is taken out of the fight before its
// put-back: the core's `.combatstop` is sent through the guard, the unit row
// proves it, and the own pieces are worn again by their instances. No put-back
// is ever refused as in combat.
func TestBotInCombatIsTakenOutOfCombatBeforeItsPutBack(t *testing.T) {
	prov, s, f, bags, ownMain, ownLegs := fightKit(t)
	fb := &fightBench{name: "Bnpal", inCombat: true}
	fightOn(prov, s, f, bags, fb)
	ev, ok := prov.ClearGiven(context.Background(), "Bnpal")
	if !ok {
		t.Fatalf("a bot in combat must be taken out of it and its own gear put back: %s", ev)
	}
	if fb.stops != 1 {
		t.Fatalf("the fight must be ended once with .combatstop, saw %d: %v", fb.stops, f.gmLines())
	}
	if fb.refusals != 0 {
		t.Fatalf("no gear step may be sent into the fight (the module refused %d): %v", fb.refusals, bags.lines)
	}
	if got := bags.wornGUIDAt(15); got != ownMain {
		t.Fatalf("the own two-hander must be worn again by its instance %s, got %q (%s)", ownMain, got, ev)
	}
	if got := bags.wornGUIDAt(6); got != ownLegs {
		t.Fatalf("the own legs must be worn again by their instance %s, got %q (%s)", ownLegs, got, ev)
	}
}

// The module refuses an equip as in combat while the unit row still reads out of
// combat: the equip is refused once, the fight is ended once with `.combatstop`,
// and the same equip is sent once more and goes through.
func TestEquipRefusedAsNotInCombatEndsTheFightAndRetriesOnce(t *testing.T) {
	prov, s, f, bags, ownMain, _ := fightKit(t)
	fb := &fightBench{name: "Bnpal", inCombat: true, stale: true}
	fightOn(prov, s, f, bags, fb)
	eres, err := prov.equipBench(context.Background(), "Bnpal", ownMain)
	if err != nil {
		t.Fatalf("the retry after the fight ends must go through: %v", err)
	}
	if eres.Result != "equipped" {
		t.Fatalf("the own two-hander must be worn after the retry, got %q (%s)", eres.Result, eres.Why)
	}
	// One refused equip (the fight's answer), one combat end, and one equip
	// that the module accepts once the fight is over.
	if fb.refusals != 1 || fb.stops != 1 || countLines(bags.lines, ".tb equip Bnpal guid") != 1 {
		t.Fatalf("one refusal, one combat end and one retry expected, saw %d refusal(s), %d end(s) and %d accepted equip(s): %v",
			fb.refusals, fb.stops, countLines(bags.lines, ".tb equip Bnpal guid"), bags.lines)
	}
	if got := bags.wornGUIDAt(15); got != ownMain {
		t.Fatalf("the own two-hander must be worn by its instance %s, got %q", ownMain, got)
	}
}

// A fight that `.combatstop` does not end keeps every record: nothing is put
// back on the bot, the clear fails with the reason, and the journal still holds
// every record. The next setup ends the fight, and the journal is replayed.
func TestFightThatWillNotEndKeepsTheJournalAndTheNextSetupReplaysIt(t *testing.T) {
	prov, s, f, bags, ownMain, ownLegs := fightKit(t)
	ctx := context.Background()
	fb := &fightBench{name: "Bnpal", inCombat: true, stopFails: true}
	fightOn(prov, s, f, bags, fb)
	before, err := prov.grants().forCharacter("test2", "Bnpal")
	if err != nil {
		t.Fatal(err)
	}
	ev, ok := prov.clearGivenReplayed(ctx, "Bnpal")
	if ok || !strings.Contains(ev, "still in combat") {
		t.Fatalf("a fight that does not end must fail the clear with the reason: ok=%v %s", ok, ev)
	}
	if got := bags.wornGUIDAt(15); got == ownMain {
		t.Fatalf("nothing may be put back on a bot still in combat: %s", ev)
	}
	kept, err := prov.grants().forCharacter("test2", "Bnpal")
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != len(before) {
		t.Fatalf("the journal must keep every record: %d before, %d after", len(before), len(kept))
	}
	// The next setup: the stop works now, and the journal is replayed to the end.
	fb.mu.Lock()
	fb.stopFails = false
	fb.mu.Unlock()
	// The next setup is a new provisioner: the stuck mark of the first one
	// (markStuck) does not carry over.
	prov.clearStuck("Bnpal")
	ev, ok = prov.clearGivenReplayed(ctx, "Bnpal")
	if !ok {
		t.Fatalf("the next setup must end the fight and replay the journal: %s", ev)
	}
	if got := bags.wornGUIDAt(15); got != ownMain {
		t.Fatalf("the own two-hander must be back by its instance %s after the replay, got %q (%s)", ownMain, got, ev)
	}
	if got := bags.wornGUIDAt(6); got != ownLegs {
		t.Fatalf("the own legs must be back by their instance %s after the replay, got %q (%s)", ownLegs, got, ev)
	}
}

// The setup's 20 s wait for a hire to leave combat ends the fight with the same
// `.combatstop` before it fails: a fight that ends is proceeded past, and one
// that does not is a failure that names the stop.
func TestHireFightOutlastingTheSetupWaitIsEndedWithCombatstop(t *testing.T) {
	prov, s, f, bags, _, _ := fightKit(t)
	ctx := context.Background()
	fb := &fightBench{name: "Bnpal", inCombat: true}
	fightOn(prov, s, f, bags, fb)
	if why := prov.waitOutOfCombatFor(ctx, "Bnpal"); why != "" {
		t.Fatalf("a fight the stop ends must not fail the setup: %s", why)
	}
	if fb.stops != 1 {
		t.Fatalf("the setup must end the fight once, saw %d", fb.stops)
	}
	stuck := &fightBench{name: "Bnpal", inCombat: true, stopFails: true}
	fightOn(prov, s, f, bags, stuck)
	why := prov.waitOutOfCombatFor(ctx, "Bnpal")
	if !strings.Contains(why, "still in combat") || !strings.Contains(why, "did not end it") {
		t.Fatalf("a fight the stop does not end must fail the setup and say so: %q", why)
	}
}

// The player's own fight at setup: the wait ends it with the guard's
// `.combatstop` on the session's own character, proved by a fresh status read.
func TestOwnFightIsEndedWithCombatstopAfterTheWait(t *testing.T) {
	_, f := newSetupFake(t)
	var mu sync.Mutex
	inCombat := true
	f.statusFn = func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": 2000, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": false, "in_combat": inCombat}
	}
	f.hook = func(method string, params map[string]any) {
		if method != "gm" {
			return
		}
		if text, _ := params["text"].(string); text == ".combatstop Acmd" {
			mu.Lock()
			inCombat = false
			mu.Unlock()
		}
	}
	setup := &LiveSetup{CombatWait: 20 * time.Millisecond, CombatPoll: time.Millisecond}
	g := NewGuard(NewClient(f.rpc()), GuardOptions{PlayerGUID: gTester})
	if why := setup.waitOwnCombat(context.Background(), NewClient(f.rpc()), g); why != "" {
		t.Fatalf("the player's fight must end with .combatstop and the setup go on: %s", why)
	}
	if got := f.gmLines(); !hasGMLine(got, ".combatstop Acmd") {
		t.Fatalf("the player's fight must be ended with .combatstop on the own character: %v", got)
	}
}

// The guard learns a bench character the provisioner names, and only that one:
// the session's own character keeps its self class, an empty guid changes
// nothing, and a second naming adds nothing.
func TestGuardAddBenchKeepsTheScopeOfTheBench(t *testing.T) {
	g := NewGuard(NewClient(nil), GuardOptions{PlayerGUID: gTester})
	g.AddBench(gHire)
	g.AddBench("")
	g.AddBench(gTester)
	g.AddBench(gHire)
	if got := g.where(gHire); got != "" {
		t.Fatalf("a bench character named for the fight end must not become a hire-class unit for the other hands, got %q", got)
	}
	if !g.allowedTarget("combatstop", TargetHire, gHire) {
		t.Fatal("the fight end on the named bench character must be allowed")
	}
	for _, kind := range []string{"modify_hp", "aura", "unaura", "cooldown"} {
		if g.allowedTarget(kind, TargetHire, gHire) {
			t.Fatalf("%s must stay refused on a bench character that is only named for the fight end", kind)
		}
	}
	if got := g.where(gTester); got != TargetSelf {
		t.Fatalf("the session's own character must keep its self class, got %q", got)
	}
	if got := g.where("0x00000000000000ff"); got != "" {
		t.Fatalf("a guid the bench never named must stay out of scope, got %q", got)
	}
	if scope := g.scope(); len(scope) != 2 {
		t.Fatalf("the scope must hold the player and the named hire once each, saw %v", scope)
	}
}

// hasGMLine reports whether lines holds want exactly.
func hasGMLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}
