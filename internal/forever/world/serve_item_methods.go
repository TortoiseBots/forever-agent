package world

// The D2 item methods: inventory, equipment, equip and use_item. The inventory row shape is TA's objects.Item
// JSON names plus the container byte (255 own slots, 30-33 a bag); the equipment rows carry the core's
// EQUIPMENT_SLOT_* names. Builds on D1's itemInfos for names: one DB batch per table, never one per row.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/pjerra/forever-agent/internal/forever/items"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/rpc"
)

// equipmentSlotNames is Player.h:739-757 EQUIPMENT_SLOT_* order (0 head .. 18 tabard). TA's list matches it.
var equipmentSlotNames = [...]string{
	"head", "neck", "shoulders", "body", "chest", "waist", "legs", "feet", "wrists", "hands",
	"finger1", "finger2", "trinket1", "trinket2", "back", "main_hand", "off_hand", "ranged", "tabard",
}

// serveInventoryParams is inventory's parameter object.
type serveInventoryParams struct {
	Bags  bool `json:"bags,omitempty"`
	Names bool `json:"names,omitempty"`
}

// serveEquipmentParams is equipment's parameter object.
type serveEquipmentParams struct {
	Names bool `json:"names,omitempty"`
}

// ServeEquipmentItem is one occupied equipment slot. Unconfirmed means the
// slot's item is one an own move touched and the server has not confirmed:
// the row is the client's guess, never the server's word.
type ServeEquipmentItem struct {
	Slot        int    `json:"slot"`
	SlotName    string `json:"slot_name"`
	GUID        GUID   `json:"guid"`
	ItemEntry   int32  `json:"item_entry"`
	Name        string `json:"name,omitempty"`
	Quality     *int8  `json:"quality,omitempty"`
	Unconfirmed bool   `json:"unconfirmed,omitempty"`
}

// ServeEquipment is equipment's result: the occupied slots, the slots whose
// view an unconfirmed own move touched (an empty slot among them may still
// hold an item on the server), and whether an equipment move this client makes
// can be confirmed at all. A reader that needs the server's word for a slot
// must skip both an unconfirmed row and a pending slot.
type ServeEquipment struct {
	Slots   []ServeEquipmentItem `json:"slots"`
	Pending []int                `json:"pending,omitempty"`
	// EquipMovesConfirmed reports whether the answer's own rows can confirm an
	// equipment move this client makes. The core answers an equipment change
	// with a PlayerData update (VisibleItems) and the ActivePlayerData InvSlots
	// behind it; this client steps over the VisibleItems entries and decodes the
	// slots, so on a realm whose layout it knows (objects.ActivePlayerSlotsLayout)
	// the answer confirms the move and the slot stops being pending. A reader
	// that must not move gear it cannot confirm reads this before it does.
	EquipMovesConfirmed bool `json:"equip_moves_confirmed"`
}

// serveEquipParams is equip's parameter object.
type serveEquipParams struct {
	ItemEntry *int32 `json:"item_entry,omitempty"`
	Bag       *int   `json:"bag,omitempty"`
	Slot      *int   `json:"slot,omitempty"`
	Dst       *int   `json:"dst,omitempty"`
	// ExpectGUID names the instance the caller proved in the row it named:
	// the row is re-resolved here, so another copy of the same entry could
	// have taken its place, and the move is refused rather than swapping
	// the wrong copy.
	ExpectGUID GUID `json:"expect_guid,omitempty"`
	// DstEmpty refuses the move when the destination slot holds a piece: a
	// repair must never push an occupant into the bags.
	DstEmpty bool `json:"dst_empty,omitempty"`
	// PosFromServer marks bag/slot as the position the SERVER's own answer
	// named for the instance (the test kit's `.tb unequip ... bag= slot=`),
	// for a piece this client's inventory cannot place. The swap is built
	// from that position instead of a resolved row; a destination holding
	// another instance is still refused with DstEmpty.
	PosFromServer bool `json:"pos_from_server,omitempty"`
}

// serveUseItemParams is use_item's parameter object.
type serveUseItemParams struct {
	ItemEntry *int32 `json:"item_entry,omitempty"`
	Bag       *int   `json:"bag,omitempty"`
	Slot      *int   `json:"slot,omitempty"`
	Target    GUID   `json:"target,omitempty"`
	SpellID   int32  `json:"spell_id,omitempty"`
}

// equipmentSlotName names one equipment slot.
func equipmentSlotName(slot int) string {
	if slot < 0 || slot >= len(equipmentSlotNames) {
		return "slot_" + strconv.Itoa(slot)
	}
	return equipmentSlotNames[slot]
}

// registerItemMethods wires the D2 item methods into the method table.
func registerItemMethods(srv *rpc.Server, st *serveState) {
	srv.Register("inventory", serveCallTyped(st, func(s *session, _ context.Context, p serveInventoryParams) ([]ServeInvItem, error) {
		return s.serveInventoryItems(p)
	}))
	srv.Register("equipment", serveCallTyped(st, func(s *session, _ context.Context, p serveEquipmentParams) (ServeEquipment, error) {
		return s.serveEquipment(p)
	}))
	srv.Register("equip", serveCallTyped(st, func(s *session, ctx context.Context, p serveEquipParams) (ServeInvItem, error) {
		return s.serveEquip(ctx, p)
	}))
	srv.Register("use_item", serveCallTyped(st, func(s *session, ctx context.Context, p serveUseItemParams) (ServeInvItem, error) {
		return s.serveUseItem(ctx, p)
	}))
}

// serveInvItem turns one model row into the method's row.
func serveInvItem(it items.Item) ServeInvItem {
	row := ServeInvItem{
		Bag: int(it.Container), Slot: int(it.Slot), GUID: GUID(it.GUID), ItemEntry: it.Entry,
		Count: it.Count, Durability: it.Durability, MaxDurability: it.MaxDurability,
		Placed: it.Placed(), Unconfirmed: it.Unconfirmed,
	}
	if !it.Placed() {
		row.Bag, row.Slot = int(items.BackpackContainer), int(items.SlotUnknown)
	}
	return row
}

// serveInventoryItems answers inventory: the placed backpack rows in slot order, the bag contents (bag, index)
// when bags is true, and the items the snapshot cannot place last. A stale inventory still answers; the `inv`
// method carries the stale flag. Names come from one itemInfos call, and a failed fetch leaves them off.
func (s *session) serveInventoryItems(p serveInventoryParams) ([]ServeInvItem, error) {
	inv := s.inventoryNow()
	if !inv.Known {
		return nil, errors.New("inventory: the character's own create has not arrived yet")
	}
	backpack := make([]ServeInvItem, 0, len(inv.Backpack))
	bagRows := make([]ServeInvItem, 0)
	loose := make([]ServeInvItem, 0)
	for _, it := range inv.Items {
		switch {
		case !it.Placed():
			loose = append(loose, serveInvItem(it))
		case it.Container == items.BackpackContainer && it.Slot >= items.FirstBackpackSlot && it.Slot <= items.LastBackpackSlot:
			backpack = append(backpack, serveInvItem(it))
		case p.Bags && it.Container >= items.FirstBagSlot && it.Container < items.FirstBagSlot+items.BagSlots:
			bagRows = append(bagRows, serveInvItem(it))
		}
	}
	sort.Slice(backpack, func(a, b int) bool { return backpack[a].Slot < backpack[b].Slot })
	sort.Slice(bagRows, func(a, b int) bool {
		if bagRows[a].Bag != bagRows[b].Bag {
			return bagRows[a].Bag < bagRows[b].Bag
		}
		return bagRows[a].Slot < bagRows[b].Slot
	})
	rows := make([]ServeInvItem, 0, len(backpack)+len(bagRows)+len(loose))
	rows = append(rows, backpack...)
	rows = append(rows, bagRows...)
	rows = append(rows, loose...)
	if p.Names {
		s.fillInvItemNames(rows)
	}
	return rows, nil
}

// fillInvItemNames names the rows with one itemInfos call; a fetch failure leaves them unnamed and is not an
// error (the positions are still right).
func (s *session) fillInvItemNames(rows []ServeInvItem) {
	if len(rows) == 0 {
		return
	}
	entries := make([]int32, 0, len(rows))
	for _, r := range rows {
		entries = append(entries, r.ItemEntry)
	}
	infos, err := s.itemInfos(entries)
	if err != nil {
		return
	}
	for i := range rows {
		info, ok := infos[rows[i].ItemEntry]
		if !ok || !info.Found {
			continue
		}
		rows[i].Name = info.Name
		q := info.Quality
		rows[i].Quality = &q
	}
}

// equipMovesConfirmed is whether the equipment answer can confirm an equipment move this client makes. The core
// answers an equipment change with a PlayerData update (VisibleItems) and the ActivePlayerData InvSlots behind it;
// this client steps over the VisibleItems entries and decodes the slots, so on a realm with a layout it knows the
// answer confirms the move and the slot stops being pending. A build without a layout (before 0.1.39.1) decodes
// neither block and leaves the move unconfirmed (objects.ActivePlayerSlotsLayout).
func (s *session) equipMovesConfirmed() bool {
	return objects.ActivePlayerSlotsLayout(s.opts.RealmBuild)
}

// serveEquipment answers equipment: the occupied slots 0-18 with the core's
// names, each row's confirmation state, the slots an unconfirmed own move
// touched, and whether a move this client makes can be confirmed at all.
func (s *session) serveEquipment(p serveEquipmentParams) (ServeEquipment, error) {
	inv := s.inventoryNow()
	if !inv.Known {
		return ServeEquipment{}, errors.New("equipment: the character's own create has not arrived yet")
	}
	out := ServeEquipment{Slots: make([]ServeEquipmentItem, 0, items.EquippedSlots),
		EquipMovesConfirmed: s.equipMovesConfirmed()}
	for slot, guid := range inv.Equipped {
		if guid.IsZero() {
			continue
		}
		row := ServeEquipmentItem{Slot: slot, SlotName: equipmentSlotName(slot), GUID: GUID(guid)}
		if it, ok := rowByGUID(inv, guid); ok {
			row.ItemEntry = it.Entry
			row.Unconfirmed = it.Unconfirmed
		}
		out.Slots = append(out.Slots, row)
	}
	if s.inv != nil {
		out.Pending = s.inv.PendingEquipSlots(s.transport().Now())
	}
	if p.Names && len(out.Slots) > 0 {
		entries := make([]int32, 0, len(out.Slots))
		for _, r := range out.Slots {
			if r.ItemEntry != 0 {
				entries = append(entries, r.ItemEntry)
			}
		}
		if infos, err := s.itemInfos(entries); err == nil {
			for i := range out.Slots {
				info, ok := infos[out.Slots[i].ItemEntry]
				if !ok || !info.Found {
					continue
				}
				out.Slots[i].Name = info.Name
				q := info.Quality
				out.Slots[i].Quality = &q
			}
		}
	}
	return out, nil
}

// itemStepArgs turns the method's item selector into the act step's entry= and slot= arguments. A caller may give
// both (the act step checks that the slot holds that entry); neither is an error before any packet.
func itemStepArgs(verb string, entry *int32, bag, slot *int) (map[string]string, error) {
	args := map[string]string{}
	if entry != nil {
		if *entry <= 0 {
			return nil, fmt.Errorf("%s: item_entry %d is not a positive item id", verb, *entry)
		}
		args["entry"] = strconv.Itoa(int(*entry))
	}
	if slot != nil {
		container := items.BackpackContainer
		if bag != nil {
			if *bag != int(items.BackpackContainer) && (*bag < int(items.FirstBagSlot) || *bag >= int(items.FirstBagSlot+items.BagSlots)) {
				return nil, fmt.Errorf("%s: bag %d is neither 255 nor a bag slot 30-33", verb, *bag)
			}
			container = uint8(*bag)
		}
		if *slot < 0 || *slot > 255 {
			return nil, fmt.Errorf("%s: slot %d is not 0-255", verb, *slot)
		}
		if container == items.BackpackContainer {
			args["slot"] = strconv.Itoa(*slot)
		} else {
			args["slot"] = fmt.Sprintf("%d:%d", container, *slot)
		}
	} else if bag != nil {
		return nil, fmt.Errorf("%s: bag= needs slot=", verb)
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("%s needs item_entry=<item id> or bag=<container> with slot=<slot>", verb)
	}
	return args, nil
}

// itemRowAfter answers the row of the item a step used, as the client knows it after the step.
func itemRowAfter(inv items.Inventory, before items.Item) ServeInvItem {
	if row, ok := rowByGUID(inv, before.GUID); ok {
		return serveInvItem(row)
	}
	return serveInvItem(before)
}

// serveEquip answers equip: it runs the act equip step (SwapInvItem/SwapItem
// when dst is named, otherwise AutoEquip where the server chooses the slot)
// and returns the item's row after the move. Neither item_entry nor slot is
// an error before any packet; the pos_from_server form (serveEquipServerPos)
// names the source position itself and needs item_entry, bag, slot, dst and
// expect_guid.
func (s *session) serveEquip(ctx context.Context, p serveEquipParams) (ServeInvItem, error) {
	if p.PosFromServer {
		return s.serveEquipServerPos(ctx, p)
	}
	args, err := itemStepArgs("equip", p.ItemEntry, p.Bag, p.Slot)
	if err != nil {
		return ServeInvItem{}, err
	}
	if p.Dst != nil {
		args["dst"] = strconv.Itoa(*p.Dst)
	}
	if p.DstEmpty {
		args["dst_empty"] = "1"
	}
	if p.ExpectGUID != (GUID{}) {
		// The act resolves the source again from a fresh inventory read: the
		// expectation travels with it, so the row the packet is built from is
		// the instance the caller proved.
		args["expect_guid"] = wire.GUID(p.ExpectGUID).String()
	}
	inv := s.inventoryNow()
	if !inv.Known {
		return ServeInvItem{}, errors.New("equip: the character's own create has not arrived yet")
	}
	it, err := s.actResolveItem(inv, ActStep{Verb: "equip", Args: args}, false, "slot")
	if err != nil {
		return ServeInvItem{}, err
	}
	if p.ExpectGUID != (GUID{}) && GUID(it.GUID) != p.ExpectGUID {
		return ServeInvItem{}, fmt.Errorf("equip: the named row holds another copy (%s), not the instance the caller proved", GUID(it.GUID))
	}
	if _, err := s.runMethodStep(ctx, s.methodState(), "equip", args); err != nil {
		return ServeInvItem{}, err
	}
	return itemRowAfter(s.inventoryNow(), it), nil
}

// serveEquipServerPos answers equip with pos_from_server: the caller names a bag position the SERVER's own answer gave
// for the instance (a test kit unequip's bag=/slot=), for a piece this client's inventory cannot place yet. The swap is
// built from that position, so no row is re-resolved from the snapshot; the instance, the position and the destination
// are still checked, and a destination holding another piece is still refused with dst_empty. The caller proves the
// position from the server's own reply, never from a guess: a position the model shows holding another instance is
// refused instead of swapped.
func (s *session) serveEquipServerPos(ctx context.Context, p serveEquipParams) (ServeInvItem, error) {
	if p.ItemEntry == nil || *p.ItemEntry <= 0 {
		return ServeInvItem{}, errors.New("equip: pos_from_server needs item_entry=<item id>")
	}
	if p.Bag == nil || p.Slot == nil {
		return ServeInvItem{}, errors.New("equip: pos_from_server needs bag= and slot=")
	}
	if p.Dst == nil {
		return ServeInvItem{}, errors.New("equip: pos_from_server needs dst=<equipment slot>")
	}
	if p.ExpectGUID == (GUID{}) {
		return ServeInvItem{}, errors.New("equip: pos_from_server needs expect_guid=<the instance the server named>")
	}
	dst := *p.Dst
	if dst < 0 || dst >= items.EquippedSlots {
		return ServeInvItem{}, fmt.Errorf("equip: dst=%d is not an equipment slot 0-18", dst)
	}
	bag, slot := *p.Bag, *p.Slot
	if bag != int(items.BackpackContainer) && (bag < int(items.FirstBagSlot) || bag >= int(items.FirstBagSlot+items.BagSlots)) {
		return ServeInvItem{}, fmt.Errorf("equip: bag %d is neither 255 nor a bag slot 30-33", bag)
	}
	if slot < 0 || slot > 255 {
		return ServeInvItem{}, fmt.Errorf("equip: slot %d is not 0-255", slot)
	}
	inv := s.inventoryNow()
	if !inv.Known {
		return ServeInvItem{}, errors.New("equip: the character's own create has not arrived yet")
	}
	if p.DstEmpty && inv.Stale {
		return ServeInvItem{}, fmt.Errorf("equip: the inventory is stale (%s); an empty destination cannot be proved", inv.StaleReason)
	}
	entry := *p.ItemEntry
	hold := items.Pos{Container: uint8(bag), Slot: uint8(slot)}
	// A position the model already shows holding ANOTHER instance is one the server has reused since it answered:
	// swapping it would move a piece the caller did not prove.
	if cur, ok := itemAt(inv, hold); ok && GUID(cur.GUID) != p.ExpectGUID {
		return ServeInvItem{}, fmt.Errorf("equip: the server's position %d/%d holds %s now, not the instance the caller proved (%s); nothing moved",
			bag, slot, cur.GUID, p.ExpectGUID)
	}
	// The rule actEquip follows: the core fills or merges same-entry items instead of swapping them.
	if occupant, ok := itemAt(inv, items.OwnPos(uint8(dst))); ok && GUID(occupant.GUID) != p.ExpectGUID {
		if occupant.Entry == entry {
			return ServeInvItem{}, fmt.Errorf("equip: slot %d holds another item of entry %d; the server merges or fills same-entry items instead of swapping them", dst, entry)
		}
		if p.DstEmpty {
			return ServeInvItem{}, fmt.Errorf("equip: destination slot %d is occupied by %s; nothing moved", dst, occupant.GUID)
		}
	}
	if p.DstEmpty {
		if g := inv.Equipped[uint8(dst)]; !g.IsZero() && GUID(g) != p.ExpectGUID {
			return ServeInvItem{}, fmt.Errorf("equip: destination slot %d is occupied by %s; nothing moved", dst, g)
		}
	}
	core := wire.CMSGSwapInvItem
	var payload []byte
	if hold.Container == items.BackpackContainer {
		payload = items.BuildSwapInvItem(hold.Slot, uint8(dst))
	} else {
		core = wire.CMSGSwapItem
		payload = items.BuildSwapItem(hold, items.OwnPos(uint8(dst)))
	}
	req := items.Req{
		Asked: []wire.GUID{wire.GUID(p.ExpectGUID)},
		Moves: []items.Move{{GUID: wire.GUID(p.ExpectGUID), To: items.OwnPos(uint8(dst))}},
		Slots: []items.Pos{hold, items.OwnPos(uint8(dst))},
		Equip: true,
	}
	seq, err := s.actSendItem(core, payload, req)
	if err != nil {
		return ServeInvItem{}, err
	}
	if _, err := s.actMoved(ctx, fmt.Sprintf("equip %d", entry), seq); err != nil {
		return ServeInvItem{}, err
	}
	return itemRowAfter(s.inventoryNow(), items.Item{
		GUID: wire.GUID(p.ExpectGUID), Entry: entry,
		Container: items.BackpackContainer, Slot: items.SlotUnknown,
	}), nil
}

// serveUseItem answers use_item: spell_id is required here because the on-use spell lives in ItemEffect, not in a
// queryable record. A target goes through a fresh act state, never the shared one, so a vendor or menu open in
// methodAct is not lost. A server refusal is the act's error (the cast failure's name).
func (s *session) serveUseItem(ctx context.Context, p serveUseItemParams) (ServeInvItem, error) {
	if p.SpellID <= 0 {
		return ServeInvItem{}, errors.New("use_item needs spell_id on this server (the item's on-use spell)")
	}
	args, err := itemStepArgs("use_item", p.ItemEntry, p.Bag, p.Slot)
	if err != nil {
		return ServeInvItem{}, err
	}
	args["spell"] = strconv.Itoa(int(p.SpellID))
	a := &actState{}
	if wire.GUID(p.Target).IsZero() {
		args["target"] = "self"
	} else {
		if s.world == nil {
			return ServeInvItem{}, fmt.Errorf("no unit %s in the world model", p.Target)
		}
		unit, ok := s.world.Object(wire.GUID(p.Target))
		if !ok || !unit.Info.HasUnit {
			return ServeInvItem{}, fmt.Errorf("no unit %s in the world model", p.Target)
		}
		a.npc, a.npcEntry, a.hasNPC = unit, unit.Info.Entry, true
		args["target"] = "npc"
	}
	inv := s.inventoryNow()
	if !inv.Known {
		return ServeInvItem{}, errors.New("use_item: the character's own create has not arrived yet")
	}
	it, err := s.actResolveItem(inv, ActStep{Verb: "use", Args: args}, false, "slot")
	if err != nil {
		return ServeInvItem{}, err
	}
	if _, err := s.runMethodStep(ctx, a, "use", args); err != nil {
		return ServeInvItem{}, err
	}
	return itemRowAfter(s.inventoryNow(), it), nil
}
