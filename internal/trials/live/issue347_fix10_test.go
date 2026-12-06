package live

// issue347_fix10_test.go: PR #347 round 10, the bench round 6 smoke 3 on
// forever-test5.
//
// The bench's bot characters died in fights and stayed dead: the module refused
// every equip and put-back on them (EQUIP_ERR_PLAYER_DEAD), `.tb hurt` said
// "is dead", and the next trials' setups failed on "leftover trial items not
// cleared". A dead bot is now raised with the bench's own `.tb revive` before
// its gear steps, a refusal as dead raises it once and sends the step again,
// and a bot that cannot be raised keeps its journal for the next setup, which
// raises it and replays the journal before it declares anything leftover.

import (
	"context"
	"strings"
	"testing"
	"time"
)

// keptKit stages the paladin's round-6 kit on Bnpal: its own two-hander and
// legs are worn, then wearKit gives the kit (the module's item push displaces
// the own pieces into the bags) and the journal records what each give
// displaced. It returns the provisioner, the bags and the own pieces' instances.
func keptKit(t *testing.T) (*Provisioner, *bagModel, string, string) {
	t.Helper()
	prov, _, bags := bagProv(t)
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
	return prov, bags, ownMain, ownLegs
}

// countLines counts the bag fake's lines that start with prefix.
func countLines(lines []string, prefix string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// A bot the state reads dead is raised before any of its pieces go back on:
// the revive precedes the first put-back, and the own gear is worn again by its
// own instances.
func TestDeadBotIsRaisedBeforeItsPutBack(t *testing.T) {
	prov, bags, ownMain, ownLegs := keptKit(t)
	bags.dead = true
	ev, ok := prov.ClearGiven(context.Background(), "Bnpal")
	if !ok {
		t.Fatalf("a dead bot must be raised and its own gear put back: %s", ev)
	}
	revive, firstEquip := -1, -1
	for i, line := range bags.lines {
		if line == ".tb revive Bnpal" && revive < 0 {
			revive = i
		}
		if strings.HasPrefix(line, ".tb equip Bnpal guid") && firstEquip < 0 {
			firstEquip = i
		}
	}
	if revive < 0 {
		t.Fatalf("the dead bot must be raised with .tb revive: %v", bags.lines)
	}
	if firstEquip >= 0 && firstEquip < revive {
		t.Fatalf("the raise must precede the first put-back (revive=%d equip=%d): %v", revive, firstEquip, bags.lines)
	}
	if got := bags.wornGUIDAt(15); got != ownMain {
		t.Fatalf("the own two-hander must be worn again by its instance %s, got %q (%s)", ownMain, got, ev)
	}
	if got := bags.wornGUIDAt(6); got != ownLegs {
		t.Fatalf("the own legs must be worn again by their instance %s, got %q (%s)", ownLegs, got, ev)
	}
}

// The module refuses an equip on a bot as dead while the state row still reads
// it alive (a stale read): the equip is sent, the bot is raised once (forced)
// and the same equip is sent again and goes through. One retry, no more.
func TestEquipRefusedAsDeadRetriesOnceAfterARevive(t *testing.T) {
	prov, bags, ownMain, _ := keptKit(t)
	bags.dead, bags.staleState = true, true
	eres, err := prov.equipBench(context.Background(), "Bnpal", ownMain)
	if err != nil {
		t.Fatalf("the retry after the forced revive must go through: %v", err)
	}
	if eres.Result != "equipped" {
		t.Fatalf("the own two-hander must be worn after the retry, got %q (%s)", eres.Result, eres.Why)
	}
	if revives, equips := countLines(bags.lines, ".tb revive Bnpal"), countLines(bags.lines, ".tb equip Bnpal guid"); revives != 1 || equips != 2 {
		t.Fatalf("one forced revive and one retry expected, saw %d revive(s) and %d equip(s): %v", revives, equips, bags.lines)
	}
	if got := bags.wornGUIDAt(15); got != ownMain {
		t.Fatalf("the own two-hander must be worn by its instance %s, got %q", ownMain, got)
	}
}

// A bot that cannot be raised keeps every record: no put-back or removal is
// sent on it, the clear fails with the reason, and the journal still holds
// every record. The next setup raises the bot and replays the journal to the
// same end.
func TestUnrevivableBotKeepsItsJournalAndTheNextSetupReplaysIt(t *testing.T) {
	prov, bags, ownMain, ownLegs := keptKit(t)
	ctx := context.Background()
	before, err := prov.grants().forCharacter("test2", "Bnpal")
	if err != nil {
		t.Fatal(err)
	}
	bags.dead, bags.reviveFails = true, true
	ev, ok := prov.clearGivenReplayed(ctx, "Bnpal")
	if ok || !notRaisedIn(ev) {
		t.Fatalf("a bot that cannot be raised must fail the clear with the reason: ok=%v %s", ok, ev)
	}
	if n := countLines(bags.lines, ".tb equip") + countLines(bags.lines, ".tb unequip") + countLines(bags.lines, ".tb removeitem"); n != 0 {
		t.Fatalf("nothing may be put back or removed on a bot that cannot be raised: %v", bags.lines)
	}
	kept, err := prov.grants().forCharacter("test2", "Bnpal")
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != len(before) {
		t.Fatalf("the journal must keep every record: %d before, %d after", len(before), len(kept))
	}
	// The next setup: the bot is raised, and the journal is replayed.
	bags.reviveFails = false
	ev, ok = prov.clearGivenReplayed(ctx, "Bnpal")
	if !ok {
		t.Fatalf("the next setup must raise the bot and replay its journal: %s", ev)
	}
	if got := bags.wornGUIDAt(15); got != ownMain {
		t.Fatalf("the own two-hander must be back by its instance %s after the replay, got %q (%s)", ownMain, got, ev)
	}
	if got := bags.wornGUIDAt(6); got != ownLegs {
		t.Fatalf("the own legs must be back by their instance %s after the replay, got %q (%s)", ownLegs, got, ev)
	}
}

// The setup's leftover check replays the journal once before it declares the
// setup failed: a put-back the module refuses once (not a death) goes through
// on the replay, and the own gear is worn at the end.
func TestSetupReplaysTheJournalBeforeItFails(t *testing.T) {
	prov, bags, ownMain, ownLegs := keptKit(t)
	bags.refuseEquipsOnce = 1
	ev, ok := prov.clearGivenReplayed(context.Background(), "Bnpal")
	if !ok {
		t.Fatalf("the replayed clear must put the own pieces back: %s", ev)
	}
	if bags.refuseEquipsOnce != 0 {
		t.Fatalf("the refused put-back was never sent, so no replay was needed: %s", ev)
	}
	if got := bags.wornGUIDAt(15); got != ownMain {
		t.Fatalf("the own two-hander must be worn after the replay, got %q (%s)", got, ev)
	}
	if got := bags.wornGUIDAt(6); got != ownLegs {
		t.Fatalf("the own legs must be worn after the replay, got %q (%s)", got, ev)
	}
}
