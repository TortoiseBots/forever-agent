package live

// issue347_fix14_test.go: PR #347 round 14, smoke 6 (2026-12-04).
//
// Row 7 (tank-warrior-zero-rage-opening): Bnwar was still in combat at the
// trial teardown. The attacker was not a bench summon (the ledger's only
// summon was killed and verified dead): a Shadowmaw Panther (entry 684), a
// world mob that wandered into the arena, kept the fight alive, and no
// `.combatstop` ends a fight a live mob restarts. The teardown names the
// creatures fighting its characters (round 13, smoke 10: it never kills a
// world creature; see issue347_fix15_test.go).
//
// Rows 1 and 3: the kit record could not be cleared although the worn gear
// read the pre-trial state. The bot's item-push poll re-wears the hire's own
// piece the moment the bench's copy leaves its slot, and can wear a bag copy
// between the caller's gear read and its `.tb equip` (the equip then answers
// not-in-bags). A slot that holds the record's own displaced instance is
// restored, and an equip whose instance a fresh gear read shows worn is done.
//
// Row 8's setup: the give's copy was worn by the poll before the `.tb equip`,
// so the setup SKIPPED with not-in-bags and its own teardown then failed. The
// same already-worn rule closes it.

import (
	"context"
	"strings"
	"testing"
	"time"
)

// bagModel helpers for the poll races of this round.

// wearBagCopyLocked puts the bag instance with that GUID on, the way the
// module's item-push poll wears a bag piece it picked up; the model's mutex is
// held. It returns false for an unknown or already worn instance.
func (b *bagModel) wearBagCopyLocked(guid string) bool {
	it := b.itemByGUIDLocked(strings.TrimSpace(guid))
	if it == nil || it.worn {
		return false
	}
	slot, ok := b.itemSlot[it.item]
	if !ok {
		slot = int(it.item) % 19
	}
	if prev := b.wornItemLocked(slot); prev != nil {
		prev.worn, prev.bag, prev.slot = false, 255, b.freeBagSlotLocked()
		b.inv[prev.item]++
	}
	b.inv[it.item]--
	if b.inv[it.item] <= 0 {
		delete(b.inv, it.item)
	}
	it.worn, it.bag, it.slot, it.count = true, 255, slot, 1
	b.worn[slot] = it.item
	return true
}

// stageKitWorn stages a bench kit copy worn in slot and the hire's own piece
// in the bags (the give displaced it), and returns both instances.
func stageKitWorn(bags *bagModel, kitItem, ownItem uint32, slot int) (*fakeItem, *fakeItem) {
	bags.mu.Lock()
	defer bags.mu.Unlock()
	own := bags.newItemLocked(ownItem, 255, bags.freeBagSlotLocked(), 1, false)
	bags.inv[ownItem]++
	kit := bags.newItemLocked(kitItem, 255, slot, 1, true)
	bags.worn[slot] = kitItem
	bags.itemSlot[kitItem] = slot
	bags.itemSlot[ownItem] = slot
	return kit, own
}

// TestTheSlotHoldingTheHiresOwnPieceAgainCountsAsRestored is smoke 6's row 1:
// removing the bench's worn copy freed slot 4 and the bot's own item-push poll
// put the hire's piece (instance 18820) straight back on before the teardown
// read the slot. The record's displaced instance is what the slot holds, so
// the slot is restored, the piece is proved worn, and the record is cleared
// instead of failing with "which this record never moved".
func TestTheSlotHoldingTheHiresOwnPieceAgainCountsAsRestored(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.OnBench = func(string) bool { return true }
	prov.Baseline = NewRunBaseline()
	const kitItem, ownItem = uint32(9434), uint32(6098)
	slot := kitSlotIndex("chest")
	kit, own := stageKitWorn(bags, kitItem, ownItem, slot)
	writeGrants(t, prov.GrantPath, []ItemGrant{{
		Server: "test2", Character: "Bnpri", Item: kitItem, GUID: kit.guid, Units: 1, Baseline: 0,
		Worn: true, EquipSlot: slot + 1, Displaced: own.guid,
	}})
	prov.runBaseline().MarkGiven("Bnpri", kitItem)
	// The poll: the moment the bench's copy is destroyed, the hire's own piece
	// goes back on into the freed slot.
	bags.afterRemoveWorn = func(item uint32) {
		if item == kitItem {
			bags.wearBagCopyLocked(own.guid)
		}
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bnpri")
	if !ok {
		t.Fatalf("a slot holding the record's own displaced instance is restored: %s", ev)
	}
	if got := bags.wornAt(slot); got != ownItem {
		t.Fatalf("the hire's own piece must be worn in slot %d, got item %d (%s)", slot, got, ev)
	}
	grants, err := prov.grantsFor("Bnpri").forCharacter("test2", "Bnpri")
	if err != nil {
		t.Fatalf("journal: %v", err)
	}
	for _, g := range grants {
		if g.Item == kitItem && g.GUID == kit.guid && g.Displaced != "" {
			t.Fatalf("the disproved record must be cleared once the displaced piece is proved worn: %+v", g)
		}
	}
}

// TestADisplacedPieceWornBeforeTheEquipIsRestored is smoke 6's row 3: the
// put-back sent `.tb equip` for the hire's own instance and the module answered
// not-in-bags because the item-push poll had worn it in the meantime. A fresh
// gear read showing that instance worn proves the restore; the record clears.
func TestADisplacedPieceWornBeforeTheEquipIsRestored(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.OnBench = func(string) bool { return true }
	prov.Baseline = NewRunBaseline()
	const kitItem, ownItem = uint32(7921), uint32(18798)
	slot := kitSlotIndex("waist")
	kit, own := stageKitWorn(bags, kitItem, ownItem, slot)
	writeGrants(t, prov.GrantPath, []ItemGrant{{
		Server: "test2", Character: "Bnpal", Item: kitItem, GUID: kit.guid, Units: 1, Baseline: 0,
		Worn: true, EquipSlot: slot + 1, Displaced: own.guid,
	}})
	prov.runBaseline().MarkGiven("Bnpal", kitItem)
	// The poll wins the race: the equip arrives, the piece is already worn.
	bags.pollWearsOnEquip = true
	ev, ok := prov.ClearGiven(context.Background(), "Bnpal")
	if !ok {
		t.Fatalf("an equip whose instance a fresh read shows worn is done: %s", ev)
	}
	if got := bags.wornAt(slot); got != ownItem {
		t.Fatalf("the hire's own piece must be worn in slot %d, got item %d (%s)", slot, got, ev)
	}
	if got := bags.count(ownItem); got != 0 {
		t.Fatalf("the own piece must not stay in the bags, they hold %d (%s)", got, ev)
	}
}

// TestAWornKitCopyTheEquipFindsOnTheBodyIsWorn is smoke 6's row 8 setup: the
// give's copy waited in the bags at the gear read, the poll wore it while the
// setup waited, and the `.tb equip` answered not-in-bags. The setup must count
// it worn from the fresh read instead of skipping the trial.
func TestAWornKitCopyTheEquipFindsOnTheBodyIsWorn(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.OnBench = func(string) bool { return true }
	prov.Baseline = NewRunBaseline()
	const item = uint32(7921)
	slot := kitSlotIndex("waist")
	// The hire's own piece holds the slot, so the give's copy stays in the
	// bags and the setup has to equip it.
	bags.mu.Lock()
	own := bags.newItemLocked(18798, 255, slot, 1, true)
	bags.worn[slot] = own.item
	bags.itemSlot[item] = slot
	bags.itemSlot[own.item] = slot
	bags.mu.Unlock()
	bags.pollWearsOnEquip = true
	row, err := prov.wearKit(context.Background(), BotSpec{Class: "paladin", Gear: "blue", Level: 40},
		"Bnpal", []botKitItem{{Entry: item, Name: "Chromite Girdle", Slot: "waist"}})
	if err != nil {
		t.Fatalf("wearKit: %v", err)
	}
	if !boolOf(row["ok"]) {
		t.Fatalf("a copy the poll wore before its equip is worn, not a skipped kit: %v", row)
	}
	if got := bags.wornAt(slot); got != item {
		t.Fatalf("the given copy must be worn in slot %d, got item %d", slot, got)
	}
}

// TestASweepStopsOnADirtyCharacterFromThePreviousTeardown: a trial never starts
// while the previous trial's journal still owes items or a gear move, even when
// the next trial would use another character (smoke 6: row 8 ran while Bnwar's
// kit was still worn). The stop line names the characters.
func TestASweepStopsOnADirtyCharacterFromThePreviousTeardown(t *testing.T) {
	got := sweepStopAfter("t", &TeardownUnproven{Trial: "t", Blocked: map[string]string{
		"Bnwar": "items not cleared: remove refused",
		"Bnrog": "logout not confirmed",
	}})
	if !strings.Contains(got, "Bnrog, Bnwar") || !strings.Contains(got, "unrestored") {
		t.Fatalf("the stop line must name every dirty character and the unrestored journal: %q", got)
	}
	if got := sweepStopAfter("t", &TeardownUnproven{Trial: "t", Gear: true}); got != "gear of t not restored" {
		t.Fatalf("a gear difference keeps its own stop line: %q", got)
	}
	if got := sweepStopAfter("t", &TeardownUnproven{Trial: "t"}); got != "teardown of t not proven" {
		t.Fatalf("a teardown that named nothing stops with its own line: %q", got)
	}
}
