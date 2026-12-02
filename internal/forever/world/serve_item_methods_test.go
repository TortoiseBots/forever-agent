package world

// D2: the method frame and the inventory, equipment, equip and use_item serve methods over the handler-boundary
// fake (the inventory tests' builders). The failing first case is the inventory row set: two backpack stacks, one
// bag item, and an item that arrived after the login snapshot.

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/items"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/tables"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

var itemPotion2 = wire.GUID{Low: 0x7D7D, High: 0x4000000000000000}

func testInt(v int) *int { return &v }

func testGUIDBytes(g wire.GUID) []byte {
	b := wire.NewWriter()
	wire.WritePackedGUID(b, g)
	return b.Bytes()
}

// containerWithChild writes one bag create whose slot index names child.
func containerWithChild(guid wire.GUID, entry int32, index int, child wire.GUID) objects.WorldFragment {
	info := objects.Info{Type: objects.TypeContainer, Item: &objects.ItemData{Owner: itemSelf, ContainedIn: itemSelf}, Container: &objects.ContainerData{NumSlots: 16}}
	info.Entry = entry
	info.Container.Slots[index] = child
	info.Complete()
	return objects.WorldFragment{GUID: guid, ObjectType: objects.TypeContainer, Info: info, ValuesComplete: true}
}

func TestServeInventoryRows(t *testing.T) {
	f := newItemWorld(t)
	rows, err := f.s.serveInventoryItems(serveInventoryParams{})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("%d rows, want the two backpack stacks: %+v", len(rows), rows)
	}
	if rows[0].ItemEntry != 118 || rows[0].Bag != 255 || rows[0].Slot != 35 || !rows[0].Placed {
		t.Fatalf("first row %+v", rows[0])
	}
	if rows[1].ItemEntry != 26 || rows[1].Bag != 255 || rows[1].Slot != 36 || !rows[1].Placed {
		t.Fatalf("second row %+v", rows[1])
	}

	// One item inside the bag at 30: it joins only when bags are asked for.
	f.apply(
		containerWithChild(itemBag, 4496, 0, itemPotion2),
		fragmentItemIn(itemPotion2, 118, 3, itemBag),
	)
	rows, err = f.s.serveInventoryItems(serveInventoryParams{})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("without bags: %d rows, want 2: %+v", len(rows), rows)
	}
	rows, err = f.s.serveInventoryItems(serveInventoryParams{Bags: true})
	if err != nil {
		t.Fatalf("inventory bags: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("with bags: %d rows, want 3: %+v", len(rows), rows)
	}
	if rows[2].Bag != 30 || rows[2].Slot != 0 || rows[2].ItemEntry != 118 || !rows[2].Placed {
		t.Fatalf("bag row %+v", rows[2])
	}

	// An item that arrived after the snapshot is listed last, unplaced at 255/255.
	f.apply(fragmentItem(itemLate, 118, 1))
	rows, err = f.s.serveInventoryItems(serveInventoryParams{Bags: true})
	if err != nil {
		t.Fatalf("inventory late: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("with a late item: %d rows, want 4: %+v", len(rows), rows)
	}
	last := rows[3]
	if last.Placed || last.Bag != 255 || last.Slot != 255 || last.GUID != GUID(itemLate) {
		t.Fatalf("late row %+v", last)
	}
}

func TestServeInventoryUnknown(t *testing.T) {
	s := &session{report: &Report{}}
	if _, err := s.serveInventoryItems(serveInventoryParams{}); err == nil || !strings.Contains(err.Error(), "has not arrived") {
		t.Fatalf("unknown inventory answered %v", err)
	}
	ported, refusedNames := ServeRPCMethods()
	for _, name := range []string{"inventory", "equipment", "equip", "use_item"} {
		if slices.Contains(refusedNames, name) {
			t.Fatalf("%s is listed as refused", name)
		}
		if !slices.Contains(ported, name) {
			t.Fatalf("%s is not registered", name)
		}
	}
}

func TestServeEquipmentSlotNames(t *testing.T) {
	f := newItemWorld(t)
	snap, err := f.s.serveEquipment(serveEquipmentParams{})
	if err != nil {
		t.Fatalf("equipment: %v", err)
	}
	if len(snap.Slots) != 1 || snap.Slots[0].Slot != 15 || snap.Slots[0].SlotName != "main_hand" || snap.Slots[0].ItemEntry != 25 {
		t.Fatalf("equipment rows %+v", snap.Slots)
	}
	want := []string{
		"head", "neck", "shoulders", "body", "chest", "waist", "legs", "feet", "wrists", "hands",
		"finger1", "finger2", "trinket1", "trinket2", "back", "main_hand", "off_hand", "ranged", "tabard",
	}
	for slot, name := range want {
		if got := equipmentSlotName(slot); got != name {
			t.Fatalf("slot %d is %q, want %q", slot, got, name)
		}
	}
}

func TestServeEquipmentReadsOffHandAndRefusesUnknown(t *testing.T) {
	s := &session{report: &Report{}}
	if _, err := s.serveEquipment(serveEquipmentParams{}); err == nil || !strings.Contains(err.Error(), "has not arrived") {
		t.Fatalf("unknown equipment answered %v", err)
	}
	f := newItemWorld(t)
	itemShield := wire.GUID{Low: 0x7F7F, High: 0x4000000000000000}
	f.apply(
		fragmentPlayer(map[int]wire.GUID{15: itemSword, 16: itemShield, 30: itemBag, 35: itemPotion, 36: itemSword2}),
		fragmentItem(itemShield, 9404, 1),
	)
	snap, err := f.s.serveEquipment(serveEquipmentParams{})
	if err != nil {
		t.Fatalf("equipment with off-hand: %v", err)
	}
	var offHand *ServeEquipmentItem
	for i := range snap.Slots {
		if snap.Slots[i].Slot == 16 {
			offHand = &snap.Slots[i]
		}
	}
	if offHand == nil || offHand.SlotName != "off_hand" || offHand.ItemEntry != 9404 {
		t.Fatalf("off-hand row = %+v, rows = %+v", offHand, snap.Slots)
	}
	if len(snap.Pending) != 0 {
		t.Fatalf("a snapshot with no own move must name no pending slot: %v", snap.Pending)
	}
}

// An equipment move this core never confirms (its answer is an ActivePlayerData update behind a PlayerData one the
// client does not decode) must not look confirmed in the equipment snapshot: the slot it touched is named pending,
// its row is marked unconfirmed while the client guesses, and it stays pending once the guess expires and the row
// leaves the snapshot. A reader that needs the server's word for an empty off-hand has to see the second case.
func TestServeEquipmentShowsAnUnconfirmedMove(t *testing.T) {
	f := newItemWorld(t)
	// No answer: the equip's own request stays pending (the live case).
	if _, err := f.s.serveEquip(context.Background(), serveEquipParams{ItemEntry: testI32(26), Dst: testInt(16)}); err != nil {
		t.Fatalf("equip: %v", err)
	}
	// The failure window has passed (actMoved waits it out): the item sits at its predicted slot, flagged
	// unconfirmed, and the slot it went to is pending.
	snap, err := f.s.serveEquipment(serveEquipmentParams{})
	if err != nil {
		t.Fatalf("equipment: %v", err)
	}
	if !slices.Contains(snap.Pending, 16) {
		t.Fatalf("the off-hand slot the move touched must be pending: %+v", snap.Pending)
	}
	var offHand *ServeEquipmentItem
	for i := range snap.Slots {
		if snap.Slots[i].Slot == 16 {
			offHand = &snap.Slots[i]
		}
	}
	if offHand == nil || offHand.ItemEntry != 26 || !offHand.Unconfirmed {
		t.Fatalf("the predicted off-hand row must be marked unconfirmed: %+v", snap.Slots)
	}
	// Past the confirmation window the client's guess expires: the row leaves the snapshot, and the slot must still
	// be pending, because the server may still have the item there.
	f.now = f.now.Add(items.ConfirmWindow)
	snap, err = f.s.serveEquipment(serveEquipmentParams{})
	if err != nil {
		t.Fatalf("equipment after the guess expired: %v", err)
	}
	for _, row := range snap.Slots {
		if row.Slot == 16 {
			t.Fatalf("an expired guess must not be listed as worn: %+v", row)
		}
	}
	if !slices.Contains(snap.Pending, 16) {
		t.Fatalf("an empty slot an unconfirmed move touched must stay pending: %+v", snap.Pending)
	}
	// The answer says the layout's equipment answer confirms a move (the InvSlots behind the PlayerData block are
	// decoded); this move itself got no answer, so its row stays unconfirmed and its slot pending.
	if !snap.EquipMovesConfirmed {
		t.Fatal("a realm whose layout this client decodes must report equipment moves as confirmable")
	}
}

func TestServeEquipSendsAutoEquip(t *testing.T) {
	f := newItemWorld(t)
	var got []byte
	f.onSend = func(f *itemWorld, core uint32, payload []byte) {
		if core != wire.CMSGAutoEquipItem {
			t.Fatalf("equip sent %s", wire.ClientName(core))
		}
		got = append([]byte(nil), payload...)
	}
	row, err := f.s.serveEquip(context.Background(), serveEquipParams{Slot: testInt(36)})
	if err != nil {
		t.Fatalf("equip: %v", err)
	}
	if len(got) < 2 || got[len(got)-2] != 255 || got[len(got)-1] != 36 {
		t.Fatalf("equip payload % X", got)
	}
	if row.ItemEntry != 26 || row.GUID != GUID(itemSword2) {
		t.Fatalf("equip row %+v", row)
	}
	before := len(f.sent)
	if _, err := f.s.serveEquip(context.Background(), serveEquipParams{}); err == nil {
		t.Fatal("equip with no item passed")
	}
	if len(f.sent) != before {
		t.Fatal("the refused equip sent a packet")
	}

	// A bag item is named bag=<container> slot=<index>.
	f2 := newItemWorld(t)
	f2.apply(containerWithChild(itemBag, 4496, 0, itemPotion2), fragmentItemIn(itemPotion2, 118, 3, itemBag))
	var bagPayload []byte
	f2.onSend = func(f *itemWorld, core uint32, payload []byte) {
		if core != wire.CMSGAutoEquipItem {
			t.Fatalf("bag equip sent %s", wire.ClientName(core))
		}
		bagPayload = append([]byte(nil), payload...)
	}
	if _, err := f2.s.serveEquip(context.Background(), serveEquipParams{Bag: testInt(30), Slot: testInt(0)}); err != nil {
		t.Fatalf("bag equip: %v", err)
	}
	if len(bagPayload) < 2 || bagPayload[len(bagPayload)-2] != 30 || bagPayload[len(bagPayload)-1] != 0 {
		t.Fatalf("bag equip payload % X", bagPayload)
	}

	// Passing dst targets a specific equipment slot via SwapInvItem and never marks
	// unrelated equipped slots (such as a starter shirt in slot 3) unconfirmed.
	f3 := newItemWorld(t)
	shirt := wire.GUID{Low: 0x9999, High: 0x0100}
	f3.apply(
		fragmentPlayer(map[int]wire.GUID{3: shirt, 30: itemBag, 35: itemPotion, 36: itemSword2}),
		fragmentItem(shirt, 38, 1),
	)
	var swapCore uint32
	f3.onSend = func(f *itemWorld, core uint32, payload []byte) {
		swapCore = core
	}
	if _, err := f3.s.serveEquip(context.Background(), serveEquipParams{Slot: testInt(36), Dst: testInt(0)}); err != nil {
		t.Fatalf("dst equip: %v", err)
	}
	if swapCore != wire.CMSGSwapInvItem {
		t.Fatalf("dst equip sent %s, want CMSGSwapInvItem", wire.ClientName(swapCore))
	}
	inv3, err := f3.s.serveInventoryItems(serveInventoryParams{})
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	for _, it := range inv3 {
		if it.ItemEntry == 38 && it.Unconfirmed {
			t.Fatalf("unrelated equipped entry 38 became unconfirmed: %+v", it)
		}
	}
}

func TestServeUseItemNeedsSpell(t *testing.T) {
	f := newItemWorld(t)
	if _, err := f.s.serveUseItem(context.Background(), serveUseItemParams{Slot: testInt(35)}); err == nil || !strings.Contains(err.Error(), "spell_id") {
		t.Fatalf("use without spell answered %v", err)
	}
	if len(f.sent) != 0 {
		t.Fatalf("use without spell sent %d packets", len(f.sent))
	}
}

func TestServeUseItemSends(t *testing.T) {
	f := newItemWorld(t)
	var got []byte
	f.onSend = func(f *itemWorld, core uint32, payload []byte) {
		if core != wire.CMSGUseItem {
			t.Fatalf("use sent %s", wire.ClientName(core))
		}
		got = append([]byte(nil), payload...)
	}
	row, err := f.s.serveUseItem(context.Background(), serveUseItemParams{Slot: testInt(35), SpellID: 433})
	if err != nil {
		t.Fatalf("use: %v", err)
	}
	if len(got) < 2 || got[0] != 255 || got[1] != 35 {
		t.Fatalf("use payload % X", got)
	}
	if row.ItemEntry != 118 {
		t.Fatalf("use row %+v", row)
	}

	// A targeting use goes through a fresh act state; the shared methodAct is untouched.
	f.s.methodAct = &actState{npcEntry: 999, hasNPC: true}
	unit := wire.GUID{Low: 0x4242, High: 0x4000000000000000}
	f.server(wire.SMSGUpdateObject, fakeUnitCreateBlock(testGUIDBytes(unit), 0, 1, 1, 1, 0, 123, 100, 100, 1, 0))
	if _, err := f.s.serveUseItem(context.Background(), serveUseItemParams{Slot: testInt(36), SpellID: 433, Target: GUID(unit)}); err != nil {
		t.Fatalf("targeted use: %v", err)
	}
	if f.s.methodAct.npcEntry != 999 {
		t.Fatal("use_item reused the shared methodAct")
	}
}

func TestServeUseItemRefusal(t *testing.T) {
	f := newItemWorld(t)
	f.onSend = func(f *itemWorld, core uint32, payload []byte) {
		if core != wire.CMSGUseItem {
			return
		}
		f.server(wire.SMSGCastFailed, buildCastFailed(wire.EmptyGUID, 433, 5))
	}
	_, err := f.s.serveUseItem(context.Background(), serveUseItemParams{Slot: testInt(35), SpellID: 433})
	if err == nil || !strings.Contains(err.Error(), "cast failed") {
		t.Fatalf("a refused use answered %v", err)
	}
}

func TestServeNamesUsesOneQueryBatch(t *testing.T) {
	fake := &dbFake{t: t}
	s := dbSession(t, fake)
	w := objects.NewWorld(0)
	s.world, s.self, s.selfSeen, s.inv = w, itemSelf, true, items.NewTracker()
	u := &objects.Update{Blocks: []objects.WorldFragment{
		fragmentPlayer(map[int]wire.GUID{30: itemBag, 35: itemPotion, 36: itemSword2}),
		fragmentItem(itemPotion, 118, 5),
		fragmentItem(itemSword2, 26, 1),
		fragmentContainer(itemBag, 4496),
	}}
	s.applyUpdate(u)
	w.Apply(u, time.Now())
	s.noteSelfTaxi()
	go func() {
		cases := []struct {
			id   uint32
			name string
			q    int8
		}{
			{118, "Minor Healing Potion", 1},
			{26, "Longsword", 2},
		}
		for _, c := range cases {
			dbAnswer(t, s, tables.TableItemSparse, c.id, tables.StatusValid, itemSparseRecord(c.name, c.q))
		}
		for _, c := range cases {
			dbAnswer(t, s, tables.TableItem, c.id, tables.StatusValid, itemRecord(4, 1))
		}
	}()
	rows, err := s.serveInventoryItems(serveInventoryParams{Names: true})
	if err != nil {
		t.Fatalf("inventory names: %v", err)
	}
	if len(rows) != 2 || rows[0].Name != "Minor Healing Potion" || rows[1].Name != "Longsword" {
		t.Fatalf("named rows %+v", rows)
	}
	if rows[0].Quality == nil || *rows[0].Quality != 1 || rows[1].Quality == nil || *rows[1].Quality != 2 {
		t.Fatalf("named qualities %+v", rows)
	}
	if len(fake.asked) != 2 {
		t.Fatalf("asked %v, want one batch per table", fake.asked)
	}
	for _, ids := range fake.asked {
		if len(ids) != 2 {
			t.Fatalf("a batch asked %v, want both entries together", ids)
		}
	}
	if _, err := s.serveInventoryItems(serveInventoryParams{Names: true}); err != nil {
		t.Fatalf("cached inventory names: %v", err)
	}
	if len(fake.asked) != 2 {
		t.Fatalf("the cached call asked %d more", len(fake.asked)-2)
	}
}

// A caller that proved one instance in a named row gets a refusal, not a
// swap of another copy, when that row holds a different instance by the time
// the move is dispatched.
func TestServeEquipRefusesAnotherCopyThanTheProvedOne(t *testing.T) {
	f := newItemWorld(t)
	before := len(f.sent)
	_, err := f.s.serveEquip(context.Background(), serveEquipParams{
		Slot: testInt(36), ExpectGUID: GUID(wire.GUID{Low: 0xdeadbeef, High: 0x4000000000000000}),
	})
	if err == nil || !strings.Contains(err.Error(), "another copy") {
		t.Fatalf("a different copy than the proved instance must be refused: %v", err)
	}
	if len(f.sent) != before {
		t.Fatal("the refused equip sent a packet")
	}
}

// The act resolves the source row itself from a fresh inventory read; the
// expectation travels with the step, so a row that holds another copy by then
// is refused before any packet.
func TestActEquipRefusesAnotherCopyThanTheProvedOne(t *testing.T) {
	f := newItemWorld(t)
	before := len(f.sent)
	err := f.s.actEquip(context.Background(), &actState{}, ActStep{Verb: "equip", Args: map[string]string{
		"slot": "36", "dst": "15", "expect_guid": "0xdeadbeef",
	}})
	if err == nil || !strings.Contains(err.Error(), "another copy") {
		t.Fatalf("a different copy than the proved instance must be refused: %v", err)
	}
	if len(f.sent) != before {
		t.Fatal("the refused equip sent a packet")
	}
}

// A repair asks for an empty destination; the act's own fresh inventory
// resolution refuses when a piece is there, before any packet.
func TestActEquipRefusesAnOccupiedDestinationForARepair(t *testing.T) {
	f := newItemWorld(t)
	before := len(f.sent)
	err := f.s.actEquip(context.Background(), &actState{}, ActStep{Verb: "equip", Args: map[string]string{
		"slot": "36", "dst": "15", "dst_empty": "1",
	}})
	if err == nil || !strings.Contains(err.Error(), "occupied") {
		t.Fatalf("an occupied repair destination must be refused: %v", err)
	}
	if len(f.sent) != before {
		t.Fatal("the refused equip sent a packet")
	}
}

// TestServeEquipServerPosSendsTheNamedPosition proves equip's pos_from_server path: a piece this client's inventory
// cannot place is equipped from the position the caller's server answer named (the test kit's unequip bag=/slot=),
// the swap is built from that position without resolving a snapshot row, and the returned row is honest about the
// position the client does not know (bag 255, slot 255).
func TestServeEquipServerPosSendsTheNamedPosition(t *testing.T) {
	f := newItemWorld(t)
	// The item's own block is still held, but the player's slot array no longer places it (the equipment answer the
	// client could not read): the potion is an owned, unplaced row.
	f.apply(fragmentPlayer(map[int]wire.GUID{15: itemSword, 30: itemBag, 36: itemSword2}))
	var core uint32
	var got []byte
	f.onSend = func(f *itemWorld, c uint32, payload []byte) {
		core, got = c, append([]byte(nil), payload...)
	}
	row, err := f.s.serveEquip(context.Background(), serveEquipParams{
		ItemEntry: testI32(118), Bag: testInt(255), Slot: testInt(35), Dst: testInt(16),
		ExpectGUID: GUID(itemPotion), PosFromServer: true,
	})
	if err != nil {
		t.Fatalf("pos_from_server equip: %v", err)
	}
	if core != wire.CMSGSwapInvItem {
		t.Fatalf("the backpack position must send CMSG_SWAP_INV_ITEM, sent %s", wire.ClientName(core))
	}
	if len(got) < 2 || got[len(got)-2] != 16 || got[len(got)-1] != 35 {
		t.Fatalf("the swap must name destination 16 and source 35, payload % X", got)
	}
	if row.GUID != GUID(itemPotion) || row.ItemEntry != 118 {
		t.Fatalf("the answer must name the instance: %+v", row)
	}
	// The move's own request predicts the destination until the server confirms it: the row is that guess
	// (slot 16, unconfirmed), not a placement the answer claims.
	if !row.Unconfirmed || row.Slot != 16 {
		t.Fatalf("the answer must carry the move's own unconfirmed guess: %+v", row)
	}

	// A bag position sends CMSG_SWAP_ITEM with both containers.
	f2 := newItemWorld(t)
	f2.apply(fragmentPlayer(map[int]wire.GUID{15: itemSword, 30: itemBag, 36: itemSword2}))
	var bagCore uint32
	f2.onSend = func(f *itemWorld, c uint32, payload []byte) {
		bagCore = c
	}
	if _, err := f2.s.serveEquip(context.Background(), serveEquipParams{
		ItemEntry: testI32(118), Bag: testInt(30), Slot: testInt(2), Dst: testInt(16),
		ExpectGUID: GUID(itemPotion), PosFromServer: true,
	}); err != nil {
		t.Fatalf("pos_from_server bag equip: %v", err)
	}
	if bagCore != wire.CMSGSwapItem {
		t.Fatalf("a bag position must send CMSG_SWAP_ITEM, sent %s", wire.ClientName(bagCore))
	}
}

// TestServeEquipServerPosRefusals proves the pos_from_server path refuses a position the model shows holding another
// instance and a same-entry destination, before any packet.
func TestServeEquipServerPosRefusals(t *testing.T) {
	f := newItemWorld(t)
	f.apply(fragmentPlayer(map[int]wire.GUID{15: itemSword, 30: itemBag, 35: itemSword2, 36: itemPotion}))
	before := len(f.sent)
	// Item 35 now holds the second sword, not the potion the caller proved.
	if _, err := f.s.serveEquip(context.Background(), serveEquipParams{
		ItemEntry: testI32(118), Bag: testInt(255), Slot: testInt(35), Dst: testInt(16),
		ExpectGUID: GUID(itemPotion), PosFromServer: true,
	}); err == nil || !strings.Contains(err.Error(), "holds") {
		t.Fatalf("a position holding another instance must be refused: %v", err)
	}
	// Slot 15 wears the sword (entry 25); a second entry-25 piece named from the bags would merge, not swap.
	f2 := newItemWorld(t)
	f2.apply(
		fragmentPlayer(map[int]wire.GUID{15: itemSword, 30: itemBag, 36: itemPotion}),
		fragmentItem(itemPotion, 25, 1),
	)
	if _, err := f2.s.serveEquip(context.Background(), serveEquipParams{
		ItemEntry: testI32(25), Bag: testInt(255), Slot: testInt(36), Dst: testInt(15),
		ExpectGUID: GUID(itemPotion), PosFromServer: true,
	}); err == nil || !strings.Contains(err.Error(), "same-entry") {
		t.Fatalf("a same-entry destination must be refused: %v", err)
	}
	if len(f.sent) != before {
		t.Fatalf("a refused pos_from_server equip sent %d packet(s)", len(f.sent)-before)
	}
}
