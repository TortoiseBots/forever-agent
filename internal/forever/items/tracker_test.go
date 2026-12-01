package items

// The live inventory: a push result places a gain, an own move bridges the gap until the server confirms it with its
// slots (the client's guess after the failure window, "unknown" after the confirm window), a refusal that names its
// items cancels it, and the server's slots are the one truth for the slots they name. The world is built from objects.Info blocks through World.Apply, so the snapshot is the real
// one and the tracker is the only new code under test.

import (
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

var trackerLateGUID = wire.GUID{Low: 0x0808, High: 0x4000000000000000}

// trackerWorld returns a model holding the character, the sword at 15 and the potion stack at 36.
func trackerWorld(t *testing.T) *objects.World {
	t.Helper()
	w := objects.NewWorld(0)
	apply(t, w,
		selfCreate(map[int]wire.GUID{15: swordGUID, 36: potionGUID}, 0),
		itemCreate(swordGUID, 25, 1, 1, 1, selfGUID, selfGUID),
		itemCreate(potionGUID, 118, 5, 0, 0, selfGUID, selfGUID),
	)
	return w
}

// moveSlot is the one request most tests make: the potion from slot 36 to the empty slot 35.
func moveSlot(t *testing.T, tr *Tracker, at time.Time) uint64 {
	t.Helper()
	seq, err := tr.Begin(at, Req{
		Asked: []wire.GUID{potionGUID},
		Moves: []Move{{GUID: potionGUID, To: OwnPos(35)}},
		Slots: []Pos{OwnPos(36)},
	})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	return seq
}

// TestTrackerMoveBridgesThenIsUnknown proves an own move is a bridge, not a fact: the snapshot's place stands inside
// the failure window, the client's guess stands until the confirm window, and with no confirmation the item is
// unknown (never silently at the guess). The server's slots then confirm it and the move is gone.
func TestTrackerMoveBridgesThenIsUnknown(t *testing.T) {
	w := trackerWorld(t)
	tr := NewTracker()
	start := time.Unix(1000, 0)
	tr.Sync(w, selfGUID, start)
	seq := moveSlot(t, tr, start)
	row := tr.Sync(w, selfGUID, start.Add(MoveWindow/2)).Find(118)[0]
	if row.Slot != 36 || !row.Unconfirmed {
		t.Fatalf("inside the failure window the potion is %+v, want slot 36 and unconfirmed", row)
	}
	if st, _ := tr.State(seq, start.Add(MoveWindow/2)); st != MovePending {
		t.Fatalf("state %v inside the window", st)
	}
	inv := tr.Sync(w, selfGUID, start.Add(MoveWindow))
	if row := inv.Find(118)[0]; row.Slot != 35 || !row.Unconfirmed || inv.Backpack[0] != potionGUID {
		t.Fatalf("on the bridge the potion is %+v (backpack %v), want the guess 35", row, inv.Backpack[0])
	}
	if st, _ := tr.State(seq, start.Add(MoveWindow)); st != MoveUnconfirmed {
		t.Fatalf("state %v after the window, want unconfirmed", st)
	}
	inv = tr.Sync(w, selfGUID, start.Add(ConfirmWindow))
	row = inv.Find(118)[0]
	if row.Placed() || !row.Unconfirmed {
		t.Fatalf("past the confirm window the potion is %+v, want unknown", row)
	}
	if _, ok := inv.FreeSlot(); ok {
		t.Fatal("a free slot is offered while an unknown item may sit in one")
	}
	// The server's answer: the model holds the new slots, the tracker is told which were named.
	apply(t, w, selfCreate(map[int]wire.GUID{15: swordGUID, 35: potionGUID}, 0))
	tr.ServerSlots(start.Add(ConfirmWindow), map[int]wire.GUID{35: potionGUID, 36: {}})
	inv = tr.Sync(w, selfGUID, start.Add(ConfirmWindow+time.Second))
	if row := inv.Find(118)[0]; row.Slot != 35 || row.Unconfirmed {
		t.Fatalf("after the server's slots the potion is %+v, want confirmed at 35", row)
	}
	if st, _ := tr.State(seq, start.Add(ConfirmWindow+time.Second)); st != MoveConfirmed {
		t.Fatalf("state %v after the confirmation", st)
	}
	// A later update about other slots changes nothing about it.
	tr.ServerSlots(start.Add(5*time.Second), map[int]wire.GUID{50: {}})
	if row := tr.Sync(w, selfGUID, start.Add(6*time.Second)).Find(118)[0]; row.Slot != 35 || row.Unconfirmed {
		t.Fatalf("a later unrelated update moved the potion: %+v", row)
	}
}

// TestTrackerRefusalCancelsTheMove proves an INVENTORY_CHANGE_FAILURE that names the move's item drops it and is
// reported, with its tail, and the inventory shows the old place and no unconfirmed mark.
func TestTrackerRefusalCancelsTheMove(t *testing.T) {
	w := trackerWorld(t)
	tr := NewTracker()
	start := time.Unix(2000, 0)
	tr.Sync(w, selfGUID, start)
	seq := moveSlot(t, tr, start)
	level := int32(12)
	tr.Fail(ChangeFailure{Result: InventoryResultCantEquipLevel, Item: [2]wire.GUID{potionGUID}, RequiredLevel: &level}, start.Add(100*time.Millisecond))
	st, failure := tr.State(seq, start.Add(200*time.Millisecond))
	if st != MoveRefused || failure == nil || failure.RequiredLevel == nil || *failure.RequiredLevel != 12 {
		t.Fatalf("state %v failure %+v", st, failure)
	}
	inv := tr.Sync(w, selfGUID, start.Add(ConfirmWindow))
	if row := inv.Find(118)[0]; row.Slot != 36 || row.Unconfirmed {
		t.Fatalf("a refused move changed the inventory: %+v", row)
	}
}

// TestTrackerFailuresAreCorrelatedToTheirRequest is the medium finding: a refusal naming one request's items
// refuses only that request, an unrelated one refuses nothing, and a failure naming no item refuses the newest.
func TestTrackerFailuresAreCorrelatedToTheirRequest(t *testing.T) {
	w := trackerWorld(t)
	tr := NewTracker()
	start := time.Unix(2500, 0)
	tr.Sync(w, selfGUID, start)
	first := moveSlot(t, tr, start)
	second, err := tr.Begin(start.Add(10*time.Millisecond), Req{Asked: []wire.GUID{swordGUID}, Touch: []wire.GUID{swordGUID}, Slots: []Pos{OwnPos(15)}})
	if err != nil {
		t.Fatal(err)
	}
	// A refusal for an item neither request asked about changes nothing.
	tr.Fail(ChangeFailure{Result: InventoryResultCantEquipLevel, Item: [2]wire.GUID{trackerLateGUID}}, start.Add(50*time.Millisecond))
	if st, _ := tr.State(first, start.Add(60*time.Millisecond)); st != MovePending {
		t.Fatalf("an unrelated refusal changed the first request: %v", st)
	}
	if st, _ := tr.State(second, start.Add(60*time.Millisecond)); st != MovePending {
		t.Fatalf("an unrelated refusal changed the second request: %v", st)
	}
	// A refusal that names the sword refuses the second request only.
	tr.Fail(ChangeFailure{Result: InventoryResultCantEquipLevel, Item: [2]wire.GUID{swordGUID}}, start.Add(70*time.Millisecond))
	if st, _ := tr.State(second, start.Add(80*time.Millisecond)); st != MoveRefused {
		t.Fatalf("the second request is %v, want refused", st)
	}
	if st, _ := tr.State(first, start.Add(80*time.Millisecond)); st != MovePending {
		t.Fatalf("the first request is %v, want pending", st)
	}
}

// TestTrackerPartialSlotUpdateKeepsUnrelatedPlacements is the high finding: a slot update names some slots, and
// a push placement for another slot survives it; one for a named slot gives way to the server's word.
func TestTrackerPartialSlotUpdateKeepsUnrelatedPlacements(t *testing.T) {
	w := trackerWorld(t)
	tr := NewTracker()
	start := time.Unix(3000, 0)
	tr.Sync(w, selfGUID, start)
	apply(t, w, itemCreate(trackerLateGUID, 2070, 5, 0, 0, selfGUID, selfGUID))
	if err := tr.Push(PushResult{PlayerGUID: selfGUID, Slot: BackpackContainer, SlotInBag: 37, ItemGUID: trackerLateGUID}, start); err != nil {
		t.Fatal(err)
	}
	tr.ServerSlots(start.Add(10*time.Millisecond), map[int]wire.GUID{40: {}})
	if rows := tr.Sync(w, selfGUID, start.Add(20*time.Millisecond)).Find(2070); len(rows) != 1 || rows[0].Slot != 37 {
		t.Fatalf("an unrelated slot update erased the placement: %+v", rows)
	}
	tr.ServerSlots(start.Add(30*time.Millisecond), map[int]wire.GUID{37: {}})
	if rows := tr.Sync(w, selfGUID, start.Add(40*time.Millisecond)).Find(2070); len(rows) != 1 || rows[0].Placed() {
		t.Fatalf("the server named slot 37 and the placement stayed: %+v", rows)
	}
}

// TestTrackerPlacementsExpireAndTheCapIsAnError covers finding 3's expiry and finding 9: a placement the server never
// confirmed does not outlive its time to live, and the 513th is an error that marks the inventory stale.
func TestTrackerPlacementsExpireAndTheCapIsAnError(t *testing.T) {
	w := trackerWorld(t)
	tr := NewTracker()
	start := time.Unix(3500, 0)
	apply(t, w, itemCreate(trackerLateGUID, 2070, 5, 0, 0, selfGUID, selfGUID))
	if err := tr.Push(PushResult{PlayerGUID: selfGUID, Slot: BackpackContainer, SlotInBag: 37, ItemGUID: trackerLateGUID}, start); err != nil {
		t.Fatal(err)
	}
	if rows := tr.Sync(w, selfGUID, start).Find(2070); rows[0].Slot != 37 {
		t.Fatalf("the placement did not apply: %+v", rows)
	}
	if rows := tr.Sync(w, selfGUID, start.Add(placementTTL)).Find(2070); rows[0].Placed() {
		t.Fatalf("a used placement outlived its time to live: %+v", rows)
	}
	var last error
	for n := range maxPlacements + 1 {
		g := wire.GUID{Low: 0xA000 + uint64(n), High: 0x4000000000000000}
		last = tr.Push(PushResult{PlayerGUID: selfGUID, Slot: BackpackContainer, SlotInBag: 36, ItemGUID: g}, start.Add(time.Hour))
	}
	if last != ErrPlacementsFull {
		t.Fatalf("the 513th placement returned %v, want ErrPlacementsFull", last)
	}
	if reason, stale := tr.Stale(); !stale || reason == "" {
		t.Fatal("the inventory is not stale after a dropped placement")
	}
	tr.Reset()
	if _, stale := tr.Stale(); stale {
		t.Fatal("Reset left the inventory stale")
	}
}

// TestTrackerBagToBagStoreShowsTheNewSlotOnly proves finding 3 at the tracker: a store drops the push placement of
// the item (so 30:2 is not shown again), and the bags' own slot updates confirm it.
func TestTrackerBagToBagStoreShowsTheNewSlotOnly(t *testing.T) {
	w := objects.NewWorld(0)
	bag2 := wire.GUID{Low: 0x0909, High: 0x4000000000000000}
	apply(t, w,
		selfCreate(map[int]wire.GUID{30: bagGUID, 31: bag2}, 0),
		bagCreate(bagGUID, 4496, selfGUID, selfGUID, nil),
		bagCreate(bag2, 4496, selfGUID, selfGUID, nil),
		itemCreate(bagItemGUID, 159, 1, 0, 0, selfGUID, bagGUID),
	)
	tr := NewTracker()
	start := time.Unix(3600, 0)
	if err := tr.Push(PushResult{PlayerGUID: selfGUID, Slot: 30, SlotInBag: 2, ItemGUID: bagItemGUID}, start); err != nil {
		t.Fatal(err)
	}
	if row := tr.Sync(w, selfGUID, start).Find(159)[0]; row.Container != 30 || row.Slot != 2 {
		t.Fatalf("the push placed the item at %d/%d", row.Container, row.Slot)
	}
	seq, err := tr.Begin(start, Req{Asked: []wire.GUID{bagItemGUID}, Touch: []wire.GUID{bagItemGUID}, Slots: []Pos{{Container: 30, Slot: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	if row := tr.Sync(w, selfGUID, start.Add(time.Millisecond)).Find(159)[0]; row.Container == 30 && row.Slot == 2 {
		t.Fatalf("the store left the item at its old bag slot: %+v", row)
	}
	// The bags' own updates: bag 30 emptied slot 2, bag 31 took the item into slot 1. The model holds them too.
	apply(t, w,
		itemCreate(bagItemGUID, 159, 1, 0, 0, selfGUID, bag2),
		bagCreate(bag2, 4496, selfGUID, selfGUID, map[int]wire.GUID{1: bagItemGUID}),
	)
	tr.ServerBag(start.Add(10*time.Millisecond), bagGUID, map[int]wire.GUID{2: {}})
	tr.ServerBag(start.Add(10*time.Millisecond), bag2, map[int]wire.GUID{1: bagItemGUID})
	row := tr.Sync(w, selfGUID, start.Add(20*time.Millisecond)).Find(159)[0]
	if row.Container != 31 || row.Slot != 1 || row.Unconfirmed {
		t.Fatalf("after the bag updates the item is %+v, want confirmed at 31/1", row)
	}
	if st, _ := tr.State(seq, start.Add(20*time.Millisecond)); st != MoveConfirmed {
		t.Fatalf("the store is %v, want confirmed", st)
	}
}

// TestTrackerBankBagStoreConfirms proves a bank move confirms from the bank bag's own update: the bag in slot 63 is
// not one of the four carried bags, and without the bank bags resolved a deposit or a withdraw would stay unconfirmed
// for the rest of the session (the bank layer's answer reads them, issue #220).
func TestTrackerBankBagStoreConfirms(t *testing.T) {
	w := objects.NewWorld(0)
	bankBag := wire.GUID{Low: 0x6300, High: 0x4000000000000000}
	apply(t, w,
		selfCreate(map[int]wire.GUID{35: potionGUID, 63: bankBag}, 0),
		bagCreate(bankBag, 242709, selfGUID, selfGUID, nil),
		itemCreate(potionGUID, 118, 5, 0, 0, selfGUID, selfGUID),
	)
	tr := NewTracker()
	start := time.Unix(7200, 0)
	if inv := tr.Sync(w, selfGUID, start); len(inv.Bank()) != 1 || inv.Bank()[0].GUID != bankBag {
		t.Fatalf("the bank bag is not in the snapshot: %+v", inv.Bank())
	}
	seq, err := tr.Begin(start, Req{Asked: []wire.GUID{potionGUID}, Touch: []wire.GUID{potionGUID}, Slots: []Pos{{Container: BackpackContainer, Slot: 35}}})
	if err != nil {
		t.Fatal(err)
	}
	// The deposit: the backpack slot emptied, the bank bag's own update names the potion, and the item names the bag.
	apply(t, w,
		selfCreate(map[int]wire.GUID{63: bankBag}, 0),
		bagCreate(bankBag, 242709, selfGUID, selfGUID, map[int]wire.GUID{0: potionGUID}),
		itemCreate(potionGUID, 118, 5, 0, 0, selfGUID, bankBag),
	)
	tr.ServerSlots(start.Add(10*time.Millisecond), map[int]wire.GUID{35: {}})
	tr.ServerBag(start.Add(10*time.Millisecond), bankBag, map[int]wire.GUID{0: potionGUID})
	inv := tr.Sync(w, selfGUID, start.Add(20*time.Millisecond))
	bank := inv.Bank()
	if len(bank) != 2 || bank[1].GUID != potionGUID || bank[1].Container != 63 || bank[1].Slot != 0 || bank[1].Unconfirmed {
		t.Fatalf("the deposited potion is %+v", bank)
	}
	if st, _ := tr.State(seq, start.Add(20*time.Millisecond)); st != MoveConfirmed {
		t.Fatalf("the deposit is %v, want confirmed", st)
	}
	if rows := inv.Find(118); len(rows) != 0 {
		t.Fatalf("the deposited potion is still carried: %+v", rows)
	}
}

// TestTrackerUndecodedUpdatesAreNeverSilent covers finding 4 at the tracker: slots lost to an undecoded update mark
// the inventory stale; an update behind an equipment change is explained by a live own move and is stale without one.
func TestTrackerUndecodedUpdatesAreNeverSilent(t *testing.T) {
	w := trackerWorld(t)
	start := time.Unix(4500, 0)
	tr := NewTracker()
	tr.Sync(w, selfGUID, start)
	tr.ServerUndecoded(start, true)
	if inv := tr.Sync(w, selfGUID, start); !inv.Stale || inv.StaleReason == "" {
		t.Fatal("slots lost to an undecoded update left the inventory fresh")
	}
	tr.Reset()
	tr.ServerUndecoded(start, false)
	if _, stale := tr.Stale(); !stale {
		t.Fatal("an equipment update with no move of its own left the inventory fresh")
	}
	tr.Reset()
	moveSlot(t, tr, start)
	tr.ServerUndecoded(start.Add(100*time.Millisecond), false)
	if _, stale := tr.Stale(); stale {
		t.Fatal("an equipment update the client's own move explains marked the inventory stale")
	}
}

// TestTrackerAnnouncedServerItemMoveExplainsTheUndecodedUpdate pins the AFTER-7 failure at the tracker: a server-side
// item command the agent announced before sending (ExpectOwnItemMove: the test kit's `.tb unequip guid`, a GM
// `.additem`) produces the ActivePlayerData update the client cannot decode, and that update is the command's own. An
// update with nothing announced, or one past the announcement's window, still marks the inventory stale, and a lost
// inventory slot is never excused.
func TestTrackerAnnouncedServerItemMoveExplainsTheUndecodedUpdate(t *testing.T) {
	w := trackerWorld(t)
	start := time.Unix(4600, 0)
	tr := NewTracker()
	tr.Sync(w, selfGUID, start)
	tr.ExpectOwnItemMove(start)
	tr.ServerUndecoded(start.Add(300*time.Millisecond), false)
	if _, stale := tr.Stale(); stale {
		t.Fatal("an update the client's own announced server-side item move explains marked the inventory stale")
	}
	tr.Reset()
	tr.ExpectOwnItemMove(start)
	tr.ServerUndecoded(start.Add(ExpectedMoveWindow), false)
	if _, stale := tr.Stale(); !stale {
		t.Fatal("an update after the announced move's window left the inventory fresh")
	}
	tr.Reset()
	tr.ExpectOwnItemMove(start)
	tr.ServerUndecoded(start.Add(100*time.Millisecond), true)
	if _, stale := tr.Stale(); !stale {
		t.Fatal("an update that lost inventory slots was excused by an announcement")
	}
}

// TestTrackerMoveListIsBounded proves 64 live requests are the most, and the 65th is an error, not growth.
func TestTrackerMoveListIsBounded(t *testing.T) {
	tr := NewTracker()
	start := time.Unix(5500, 0)
	for n := range maxMoves {
		if _, err := tr.Begin(start, Req{Asked: []wire.GUID{potionGUID}, Touch: []wire.GUID{potionGUID}, Slots: []Pos{OwnPos(uint8(35 + n%16))}}); err != nil {
			t.Fatalf("request %d: %v", n, err)
		}
	}
	if _, err := tr.Begin(start, Req{Touch: []wire.GUID{potionGUID}}); err != ErrTooManyMoves {
		t.Fatalf("the 65th request returned %v, want ErrTooManyMoves", err)
	}
	// Once the oldest has expired, a new request makes room and says the inventory is stale.
	if _, err := tr.Begin(start.Add(ConfirmWindow), Req{Touch: []wire.GUID{potionGUID}}); err != nil {
		t.Fatalf("a request after the confirm window: %v", err)
	}
	if _, stale := tr.Stale(); !stale {
		t.Fatal("dropping an unconfirmed move left the inventory fresh")
	}
}

// TestTrackerEquipMovesRetireInsteadOfStale is the bench's session: an equipment move's answer is a block this
// client does not decode, so the move never confirms. Past maxMoves such moves must not drop one to make room and
// mark the whole inventory stale (the bench's setup then refuses every read until a relog); after ConfirmWindow
// each is retired into the unknown-items and pending-slots overlays, which carry the same facts for the rest of the
// session without holding a move slot.
func TestTrackerEquipMovesRetireInsteadOfStale(t *testing.T) {
	// One equip, read right after its confirm window: the move is retired, still reported unconfirmed, and its slot
	// stays pending.
	w := trackerWorld(t)
	one := NewTracker()
	start := time.Unix(6000, 0)
	one.Sync(w, selfGUID, start)
	if _, err := one.Begin(start, Req{
		Asked: []wire.GUID{potionGUID},
		Moves: []Move{{GUID: potionGUID, To: OwnPos(15)}},
		Slots: []Pos{OwnPos(15), OwnPos(36)},
		Equip: true,
	}); err != nil {
		t.Fatal(err)
	}
	one.Sync(w, selfGUID, start.Add(ConfirmWindow))
	if st, _ := one.State(1, start.Add(ConfirmWindow)); st != MoveUnconfirmed {
		t.Fatalf("the retired move is %v, want unconfirmed", st)
	}
	slots := one.PendingEquipSlots(start.Add(ConfirmWindow))
	found := false
	for _, s := range slots {
		found = found || s == 15
	}
	if !found {
		t.Fatalf("the retired move's slot is not pending: %v", slots)
	}
	// The server naming the slot is its word: the slot is no longer pending.
	one.ServerSlots(start.Add(ConfirmWindow), map[int]wire.GUID{15: potionGUID})
	for _, s := range one.PendingEquipSlots(start.Add(ConfirmWindow)) {
		if s == 15 {
			t.Fatal("a slot the server named is still pending")
		}
	}

	// A session of equip moves: never a dropped move and a stale inventory, however many go past maxMoves.
	tr := NewTracker()
	for n := range maxMoves + 8 {
		g := wire.GUID{Low: uint64(0x900 + n), High: 0x4000000000000000}
		at := start.Add(time.Duration(n) * (ConfirmWindow + time.Second))
		if _, err := tr.Begin(at, Req{
			Asked: []wire.GUID{g},
			Moves: []Move{{GUID: g, To: OwnPos(15)}},
			Slots: []Pos{OwnPos(15), OwnPos(35)},
			Equip: true,
		}); err != nil {
			t.Fatalf("equip move %d: %v", n, err)
		}
		if _, stale := tr.Stale(); stale {
			t.Fatalf("equip move %d marked the inventory stale", n)
		}
	}
	if _, stale := tr.Stale(); stale {
		t.Fatal("a session of equip moves left the inventory stale")
	}
}

// TestTrackerRetiredEquipKeepsItsItemsUnknown proves retirement does not hand an item back to a snapshot row the
// equipment move already invalidated: the item stays unconfirmed and unknown, and a free slot is never offered.
func TestTrackerRetiredEquipKeepsItsItemsUnknown(t *testing.T) {
	w := trackerWorld(t)
	tr := NewTracker()
	start := time.Unix(6500, 0)
	fifth := start.Add(4 * 3 * time.Second)
	tr.Sync(w, selfGUID, start)
	// Slot 36 holds the first potion; the equip names it into slot 15.
	if _, err := tr.Begin(start, Req{
		Asked: []wire.GUID{potionGUID},
		Moves: []Move{{GUID: potionGUID, To: OwnPos(15)}},
		Slots: []Pos{OwnPos(15), OwnPos(36)},
		Equip: true,
	}); err != nil {
		t.Fatal(err)
	}
	inv := tr.Sync(w, selfGUID, fifth)
	potion, ok := findGUID(inv.Items, potionGUID)
	if !ok {
		t.Fatal("the potion left the inventory")
	}
	if potion.Placed() || !potion.Unconfirmed {
		t.Fatalf("after retirement the potion is %+v, want unconfirmed and unknown", potion)
	}
	if _, ok := inv.FreeSlot(); ok {
		t.Fatal("a free slot is offered while a retired move's item is unknown")
	}
}

// TestTrackerRetireAtTheCapFailsClosed is the unknown overlay's bound: a request that does not fit must not be
// retired partially, because a retired item the overlay no longer names looks placed and confirmed again to every
// reader that skips the stale check. It is not retired at all: the move stays live (its own verdicts keep its items
// unknown) and the inventory is marked stale, so a by-slot step refuses it.
func TestTrackerRetireAtTheCapFailsClosed(t *testing.T) {
	w := trackerWorld(t)
	tr := NewTracker()
	start := time.Unix(7100, 0)
	tr.Sync(w, selfGUID, start)
	// One request fills the overlay to its bound with items the snapshot does not hold; the second names the two
	// items the snapshot places and does not fit.
	filler := make([]wire.GUID, 0, maxPlacements-1)
	for n := range maxPlacements - 1 {
		filler = append(filler, wire.GUID{Low: uint64(0x1000 + n), High: 0x4000000000000000})
	}
	if _, err := tr.Begin(start, Req{Asked: filler, Touch: filler, Equip: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Begin(start, Req{
		Asked: []wire.GUID{swordGUID, potionGUID},
		Touch: []wire.GUID{swordGUID, potionGUID},
		Slots: []Pos{OwnPos(15), OwnPos(36)},
		Equip: true,
	}); err != nil {
		t.Fatal(err)
	}
	inv := tr.Sync(w, selfGUID, start.Add(ConfirmWindow))
	if !inv.Stale {
		t.Fatal("the request that did not fit the unknown overlay did not mark the inventory stale")
	}
	for _, g := range []wire.GUID{swordGUID, potionGUID} {
		it, ok := findGUID(inv.Items, g)
		if !ok {
			t.Fatalf("item %v left the inventory", g)
		}
		if it.Placed() || !it.Unconfirmed {
			t.Fatalf("item %v is %+v: a request that did not fit the unknown overlay was retired and its item looks confirmed", g, it)
		}
	}
}

// TestTrackerDroppedEquipMoveStaysUnconfirmed proves a retired equipment request that left the move list still reads
// unconfirmed: prune drops it after moveKeep and Begin drops it to make room, but its items are unknown for the
// session, so a caller asking about its sequence must never be told the server confirmed it.
func TestTrackerDroppedEquipMoveStaysUnconfirmed(t *testing.T) {
	w := trackerWorld(t)
	start := time.Unix(7200, 0)
	// Prune's drop after moveKeep.
	tr := NewTracker()
	tr.Sync(w, selfGUID, start)
	seq, err := tr.Begin(start, Req{
		Asked: []wire.GUID{potionGUID},
		Moves: []Move{{GUID: potionGUID, To: OwnPos(15)}},
		Slots: []Pos{OwnPos(15), OwnPos(36)},
		Equip: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dropped := start.Add(ConfirmWindow + moveKeep + time.Second)
	tr.Sync(w, selfGUID, dropped)
	if st, _ := tr.State(seq, dropped); st != MoveUnconfirmed {
		t.Fatalf("the pruned equipment move is %v, want unconfirmed", st)
	}
	// Begin making room: a full list of retired equipment moves drops its oldest.
	tr = NewTracker()
	tr.Sync(w, selfGUID, start)
	var first uint64
	for n := range maxMoves {
		g := wire.GUID{Low: uint64(0x2000 + n), High: 0x4000000000000000}
		s, err := tr.Begin(start, Req{Asked: []wire.GUID{g}, Touch: []wire.GUID{g}, Slots: []Pos{OwnPos(15)}, Equip: true})
		if err != nil {
			t.Fatalf("move %d: %v", n, err)
		}
		if n == 0 {
			first = s
		}
	}
	at := start.Add(ConfirmWindow)
	tr.Sync(w, selfGUID, at)
	if _, err := tr.Begin(at, Req{}); err != nil {
		t.Fatalf("Begin at the bound: %v", err)
	}
	if st, _ := tr.State(first, at); st != MoveUnconfirmed {
		t.Fatalf("the evicted equipment move is %v, want unconfirmed", st)
	}
}

// findGUID returns the inventory row of one item.
func findGUID(rows []Item, g wire.GUID) (Item, bool) {
	for _, it := range rows {
		if it.GUID == g {
			return it, true
		}
	}
	return Item{}, false
}

// TestTrackerPushPlacesAGainAndItsFreeSlot proves a push result places an item the snapshot cannot, and that the
// free slot follows.
func TestTrackerPushPlacesAGainAndItsFreeSlot(t *testing.T) {
	w := trackerWorld(t)
	tr := NewTracker()
	start := time.Unix(4000, 0)
	tr.Sync(w, selfGUID, start)
	// The item's own block arrives first, then the push result that names its slot.
	apply(t, w, itemCreate(trackerLateGUID, 2070, 5, 0, 0, selfGUID, selfGUID))
	if inv := tr.Sync(w, selfGUID, start); inv.Find(2070)[0].Placed() {
		t.Fatalf("the new item is placed without a push: %+v", inv.Find(2070))
	}
	if _, ok := tr.Sync(w, selfGUID, start).FreeSlot(); ok {
		t.Fatal("a free slot is offered while an item is unplaced")
	}
	if err := tr.Push(PushResult{PlayerGUID: selfGUID, Slot: BackpackContainer, SlotInBag: 37, ItemGUID: trackerLateGUID, Quantity: 5}, start); err != nil {
		t.Fatal(err)
	}
	inv := tr.Sync(w, selfGUID, start)
	rows := inv.Find(2070)
	if len(rows) != 1 || rows[0].Slot != 37 || !rows[0].Placed() {
		t.Fatalf("the pushed item is %+v", rows)
	}
	if slot, ok := inv.FreeSlot(); !ok || slot != 35 {
		t.Fatalf("FreeSlot = %d (%v), want 35", slot, ok)
	}
	// A merged gain names no slot and must not move anything.
	tr.Push(PushResult{PlayerGUID: selfGUID, Slot: BackpackContainer, SlotInBag: -1, ItemGUID: trackerLateGUID}, start)
	if rows := tr.Sync(w, selfGUID, start).Find(2070); rows[0].Slot != 37 {
		t.Fatalf("a merged gain moved the stack: %+v", rows)
	}
}

// TestTrackerPushIntoTheKeyRingKeepsItOutOfItems proves a gain the push result names in the key ring (slot 112) is
// routed there and never listed as a carried row, even before the next own create: it does not hide the free
// backpack slot and Find does not see it.
func TestTrackerPushIntoTheKeyRingKeepsItOutOfItems(t *testing.T) {
	w := trackerWorld(t)
	tr := NewTracker()
	start := time.Unix(4500, 0)
	tr.Sync(w, selfGUID, start)
	key := wire.GUID{Low: 0x0909, High: 0x4000000000000000}
	apply(t, w, itemCreate(key, 1234, 1, 0, 0, selfGUID, selfGUID))
	if err := tr.Push(PushResult{PlayerGUID: selfGUID, Slot: BackpackContainer, SlotInBag: int32(FirstKeyringSlot), ItemGUID: key, Quantity: 1}, start); err != nil {
		t.Fatal(err)
	}
	inv := tr.Sync(w, selfGUID, start)
	if rows := inv.Find(1234); len(rows) != 0 {
		t.Fatalf("the key is listed as carried: %+v", rows)
	}
	for _, it := range inv.Items {
		if it.GUID == key {
			t.Fatalf("the key is in Items: %+v", it)
		}
	}
	keys := inv.Keyring()
	if len(keys) != 1 || keys[0].GUID != key || keys[0].Slot != FirstKeyringSlot ||
		keys[0].Location != LocationKeyring || !keys[0].Placed() {
		t.Fatalf("Keyring %+v", keys)
	}
	if slot, ok := inv.FreeSlot(); !ok || slot != FirstBackpackSlot {
		t.Fatalf("FreeSlot = %d (%v), want %d", slot, ok, FirstBackpackSlot)
	}
	// The placement's slot guess expires, but the kind it named stays: a key ring slot update the client cannot
	// decode must not return the key to the carried rows.
	inv = tr.Sync(w, selfGUID, start.Add(placementTTL))
	if rows := inv.Find(1234); len(rows) != 0 {
		t.Fatalf("the key returned to the carried rows after the placement expired: %+v", rows)
	}
	keys = inv.Keyring()
	if len(keys) != 1 || keys[0].GUID != key || keys[0].Placed() || keys[0].Location != LocationKeyring {
		t.Fatalf("Keyring after the placement expired %+v", keys)
	}
	if slot, ok := inv.FreeSlot(); !ok || slot != FirstBackpackSlot {
		t.Fatalf("FreeSlot = %d (%v), want %d", slot, ok, FirstBackpackSlot)
	}
	// The server's own position for the item wins: a slot outside the key ring clears the kind for good.
	tr.ServerSlots(start.Add(placementTTL+time.Second), map[int]wire.GUID{36: key})
	if keys = tr.Sync(w, selfGUID, start.Add(placementTTL+2*time.Second)).Keyring(); len(keys) != 0 {
		t.Fatalf("a carried server slot left the key in the key ring: %+v", keys)
	}
	// A server slot that is emptied or replaced takes the kind away too: the key moved somewhere the client did
	// not decode, so an unplaced row is not a key-ring row unless a push said so.
	again := start.Add(placementTTL + 3*time.Second)
	if err := tr.Push(PushResult{PlayerGUID: selfGUID, Slot: BackpackContainer, SlotInBag: int32(FirstKeyringSlot), ItemGUID: key, Quantity: 1}, again); err != nil {
		t.Fatal(err)
	}
	if keys = tr.Sync(w, selfGUID, again.Add(time.Second)).Keyring(); len(keys) != 1 {
		t.Fatalf("the second push did not put the key back in the key ring: %+v", keys)
	}
	tr.ServerSlots(again.Add(2*time.Second), map[int]wire.GUID{int(FirstKeyringSlot): {}})
	if keys = tr.Sync(w, selfGUID, again.Add(3*time.Second)).Keyring(); len(keys) != 0 {
		t.Fatalf("an emptied key ring slot left the key there: %+v", keys)
	}
	// The item's own container contradicts the position the push named: it goes back to the carried rows.
	if err := tr.Push(PushResult{PlayerGUID: selfGUID, Slot: BackpackContainer, SlotInBag: int32(FirstKeyringSlot), ItemGUID: key, Quantity: 1}, again.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	apply(t, w, itemCreate(key, 1234, 1, 0, 0, selfGUID, bagGUID))
	inv = tr.Sync(w, selfGUID, again.Add(5*time.Second))
	if keys = inv.Keyring(); len(keys) != 0 {
		t.Fatalf("a bag container left the key in the key ring: %+v", keys)
	}
	if rows := inv.Find(1234); len(rows) != 1 || rows[0].Placed() {
		t.Fatalf("the key whose own container is a bag is %+v", rows)
	}
	// The same item's own container returns to the character with no decoded slot: the spent kind must not come
	// back and hide it from the carried rows.
	apply(t, w, itemCreate(key, 1234, 1, 0, 0, selfGUID, selfGUID))
	inv = tr.Sync(w, selfGUID, again.Add(6*time.Second))
	if keys = inv.Keyring(); len(keys) != 0 {
		t.Fatalf("a spent key-ring kind came back: %+v", keys)
	}
	if rows := inv.Find(1234); len(rows) != 1 || rows[0].Placed() {
		t.Fatalf("the key back in the character's own container is %+v", rows)
	}
}

// TestTrackerItemContainerSpendsTheKeyRingKind proves an item's own container update spends a pushed key-ring kind
// at once, so two contradictory updates between two inventory reads cannot leave a key classified as key-ring.
func TestTrackerItemContainerSpendsTheKeyRingKind(t *testing.T) {
	w := trackerWorld(t)
	tr := NewTracker()
	start := time.Unix(4700, 0)
	tr.Sync(w, selfGUID, start)
	key := wire.GUID{Low: 0x0A0A, High: 0x4000000000000000}
	apply(t, w, itemCreate(key, 2345, 1, 0, 0, selfGUID, selfGUID))
	if err := tr.Push(PushResult{PlayerGUID: selfGUID, Slot: BackpackContainer, SlotInBag: int32(FirstKeyringSlot), ItemGUID: key, Quantity: 1}, start); err != nil {
		t.Fatal(err)
	}
	// The item's own blocks put it inside a bag and back in the character before any inventory read; neither move
	// produced a slot this client could decode.
	tr.ItemMoved(key, bagGUID)
	tr.ItemMoved(key, selfGUID)
	inv := tr.Sync(w, selfGUID, start.Add(time.Second))
	if keys := inv.Keyring(); len(keys) != 0 {
		t.Fatalf("the item's own container did not spend the kind: %+v", keys)
	}
	if rows := inv.Find(2345); len(rows) != 1 || rows[0].Placed() {
		t.Fatalf("the key after its container moved back is %+v", rows)
	}
}

// TestTrackerPlacementAgreementAndReset proves a bag placement for an item the item's own block says the character
// contains is not applied, a destroy forgets the guess, and Reset clears every guess.
func TestTrackerPlacementAgreementAndReset(t *testing.T) {
	w := objects.NewWorld(0)
	apply(t, w,
		selfCreate(map[int]wire.GUID{30: bagGUID, 36: potionGUID}, 0),
		itemCreate(potionGUID, 118, 5, 0, 0, selfGUID, selfGUID),
		bagCreate(bagGUID, 4496, selfGUID, selfGUID, nil),
	)
	tr := NewTracker()
	start := time.Unix(5000, 0)
	tr.Sync(w, selfGUID, start)
	// The item's own block says the character contains it, so a bag placement does not agree.
	tr.Push(PushResult{PlayerGUID: selfGUID, Slot: 30, SlotInBag: 2, ItemGUID: potionGUID}, start)
	if rows := tr.Sync(w, selfGUID, start).Find(118); len(rows) != 1 || rows[0].Slot != 36 {
		t.Fatalf("a disagreeing bag placement was applied: %+v", rows)
	}
	// The same push is right once the item says it is inside the bag; the bag's own slots place it anyway.
	apply(t, w,
		itemCreate(potionGUID, 118, 5, 0, 0, selfGUID, bagGUID),
		bagCreate(bagGUID, 4496, selfGUID, selfGUID, map[int]wire.GUID{2: potionGUID}),
	)
	tr.Push(PushResult{PlayerGUID: selfGUID, Slot: 30, SlotInBag: 2, ItemGUID: potionGUID}, start)
	if rows := tr.Sync(w, selfGUID, start).Find(118); len(rows) != 1 || rows[0].Container != 30 || rows[0].Slot != 2 {
		t.Fatalf("the bag placement is %+v", rows)
	}
	tr.Destroyed([]wire.GUID{potionGUID})
	if rows := tr.Sync(w, selfGUID, start).Find(118); len(rows) != 1 || rows[0].Slot != 2 || rows[0].Container != 30 {
		t.Fatalf("the destroy moved a row the snapshot still places: %+v", rows)
	}
	// A local move of the potion (inside the bag, so the bag placement agrees) is a guess Reset can forget.
	if _, err := tr.Begin(start, Req{Asked: []wire.GUID{potionGUID}, Moves: []Move{{GUID: potionGUID, To: Pos{Container: 30, Slot: 3}}}}); err != nil {
		t.Fatal(err)
	}
	if rows := tr.Sync(w, selfGUID, start.Add(MoveWindow+time.Millisecond)).Find(118); len(rows) != 1 || rows[0].Container != 30 || rows[0].Slot != 3 {
		t.Fatalf("the local move is %+v, want bag slot 30/3", rows)
	}
	tr.Reset()
	if rows := tr.Sync(w, selfGUID, start.Add(2*MoveWindow)).Find(118); len(rows) != 1 || rows[0].Container != 30 || rows[0].Slot != 2 {
		t.Fatalf("Reset kept a guess: %+v", rows)
	}
}
