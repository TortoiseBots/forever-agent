package live

// playergear_test.go: the player's kit is worn from bag instances the bench
// gives at a zero baseline (or the character's own copies, which are never
// deleted), and every slot is known from the test kit's read-only
// `.tb gear <character> show` — the server's own equipment — never the
// client's `equipment` snapshot, which cannot see the bench's moves. The trial
// teardown puts the player's own gear back and removes only the copies the
// bench gave.

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
	"github.com/pjerra/forever-agent/internal/trials/gear"
)

type gearPiece struct {
	entry int32
	guid  string
	count int
}

// playerGearWorld models the two reads a bench must keep apart: the server's
// own equipment (`server`, what `.tb gear ... show` reads) and the client's
// `equipment` snapshot (`snapshot`), which never sees a move the bench makes
// server-side. `.tb` moves change only the server; the client's own equip
// changes both (and marks the slot pending). The inventory read shows the
// server's bags and worn pieces, because item placements are decoded.
type playerGearWorld struct {
	mu              sync.Mutex
	f               *fakeServe
	sf              *setupFake
	server          map[int]gearPiece
	bags            []gearPiece
	snapshot        map[int]gearPiece
	snapshotUnconf  map[int]bool
	snapshotPending []int
	slotOf          map[int32]int
	twoHand         map[int32]bool
	nextGUID        int
	learned         []int
	gmLines         []string
	tbLines         []string
	noGearShow      bool
	noGearGUID      bool
	refuseUnequip   bool
	// dead makes the module refuse every item move player_dead (the corpse
	// cannot wear or take off anything) and the status read name it dead; the
	// GM's `.revive` clears it unless reviveFails is set.
	dead        bool
	reviveFails bool
	target      string
	// stale is the client's inventory stale flag (the `inv` answer's stale_reason), and expects is how many
	// expect_item_change announcements the serve holds. A server-side item command on the player produces an
	// ActivePlayerData update the client cannot decode: announced as the bench's own move it never marks the
	// inventory stale (the serve's Tracker.ExpectOwnItemMove), unannounced it does, exactly as the AFTER-7 sweep saw.
	stale   string
	expects int
	t       *testing.T
	// hiddenBags are bag instances the inventory read does not show yet (the
	// lost bag proof after an unequip the module already answered).
	hiddenBags map[string]bool
	// bagPos is where one bag instance sits when a test places it: the player's
	// own slot array (255, 35-62) or a worn bag's contents (30-33, index). A
	// row with no entry sits at (255, 35+i), the fake's default.
	bagPos map[string]invPos
	// bagLag is how many inventory reads omit the bag rows, modelling a
	// server-side move whose slot update the client has not applied yet.
	bagLag int
}

// invPos is one inventory position in the serve's own form.
type invPos struct {
	container int
	slot      int
}

// staleUnexplainedUpdate is the tracker's own reason for an ActivePlayerData update with no move of its own; the
// serve run's 2026-11-29 sweep answered it on nine of ten trials' first gear read.
const staleUnexplainedUpdate = "a server update the client could not read (it came behind a PlayerData update) arrived with no move of its own to explain it"

func newPlayerGearWorld(t *testing.T) *playerGearWorld {
	t.Helper()
	sf, f := newSetupFake(t)
	gw := &playerGearWorld{
		f:              f,
		sf:             sf,
		server:         map[int]gearPiece{},
		snapshot:       map[int]gearPiece{},
		snapshotUnconf: map[int]bool{},
		slotOf:         map[int32]int{},
		twoHand:        map[int32]bool{},
		hiddenBags:     map[string]bool{},
		bagPos:         map[string]invPos{},
		t:              t,
	}
	for _, roles := range gear.LoadKits() {
		for _, levels := range roles {
			for _, items := range levels {
				for _, it := range items {
					gw.slotOf[int32(it.Entry)] = kitSlotIndex(it.Slot)
					if strings.EqualFold(it.Slot, "twohand") || strings.EqualFold(it.Slot, "two_hand") {
						gw.twoHand[int32(it.Entry)] = true
					}
				}
			}
		}
	}
	sf.tbFn = gw.tbAnswer
	// The tokenless `.tb` replies (unequip, removeitem) end on a quiet
	// window; a clock that moves a second per read ends it at once.
	sf.runner.now = jumpClock(time.Second)
	f.statusFn = func() map[string]any {
		gw.mu.Lock()
		target, dead := gw.target, gw.dead
		gw.mu.Unlock()
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Atank", "level": 40, "mono_ms": 1000, "target": target, "dead": dead}
	}
	f.hook = gw.hook
	return gw
}

// newGUID mints one item instance in the serve's own text form.
func (gw *playerGearWorld) newGUIDLocked() string {
	gw.nextGUID++
	return fmt.Sprintf("0x%016x", uint64(0x7000000000000000)+uint64(gw.nextGUID))
}

// wear puts an item on the server AND in the login snapshot (a fresh login).
func (gw *playerGearWorld) wear(slot int, entry int32) string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	guid := gw.newGUIDLocked()
	gw.server[slot] = gearPiece{entry: entry, guid: guid, count: 1}
	gw.snapshot[slot] = gearPiece{entry: entry, guid: guid, count: 1}
	return guid
}

// putBag adds one copy to the bags (the character's own piece).
func (gw *playerGearWorld) putBag(entry int32, count int) string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	guid := gw.newGUIDLocked()
	gw.bags = append(gw.bags, gearPiece{entry: entry, guid: guid, count: count})
	return guid
}

// putBagAt adds one copy to the bags at a named server position (the player's
// own slot array 255/35-62, or a worn bag 30-33 with an index inside it).
func (gw *playerGearWorld) putBagAt(entry int32, container, slot int) string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	guid := gw.newGUIDLocked()
	gw.bags = append(gw.bags, gearPiece{entry: entry, guid: guid, count: 1})
	gw.bagPos[canonGUID(guid)] = invPos{container: container, slot: slot}
	return guid
}

// bagAt puts an instance the test already names into the bags at a position.
func (gw *playerGearWorld) bagAt(guid string, entry int32, container, slot int) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	gw.bags = append(gw.bags, gearPiece{entry: entry, guid: guid, count: 1})
	gw.bagPos[canonGUID(guid)] = invPos{container: container, slot: slot}
}

// unwear takes a piece off the server without touching the login snapshot
// (the server-side unequip the bench asked for).
func (gw *playerGearWorld) unwear(slot int) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	delete(gw.server, slot)
}

// lagBags makes the next n inventory reads omit every bag row (a server-side
// move whose slot update the client has not applied yet).
func (gw *playerGearWorld) lagBags(n int) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	gw.bagLag = n
}

// bagPosLocked is where one bag row sits.
func (gw *playerGearWorld) bagPosLocked(i int) invPos {
	if p, ok := gw.bagPos[canonGUID(gw.bags[i].guid)]; ok {
		return p
	}
	return invPos{container: 255, slot: 35 + i}
}

func (gw *playerGearWorld) wornEntry(slot int) int32 {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	return gw.server[slot].entry
}

func (gw *playerGearWorld) wornGUID(slot int) string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	return gw.server[slot].guid
}

func (gw *playerGearWorld) bagUnits(entry int32) int {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	n := 0
	for _, it := range gw.bags {
		if it.entry == entry {
			n += it.count
		}
	}
	return n
}

// bagUnitsLocked is bagUnits for a caller already holding gw.mu (tbAnswer).
func (gw *playerGearWorld) bagUnitsLocked(entry int32) int {
	n := 0
	for _, it := range gw.bags {
		if it.entry == entry {
			n += it.count
		}
	}
	return n
}

func (gw *playerGearWorld) bagHasGUID(guid string) bool {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	for _, it := range gw.bags {
		if canonGUID(it.guid) == canonGUID(guid) {
			return true
		}
	}
	return false
}

// wearOwnGear wears a distinct "own" piece in every equipment slot except the
// slots named. The GM give the player kit uses stores into the bags whatever
// the slot holds, so an empty slot is as safe as a taken one.
func (gw *playerGearWorld) wearOwnGear(except ...int) {
	skip := map[int]bool{}
	for _, slot := range except {
		skip[slot] = true
	}
	for slot := 0; slot <= 18; slot++ {
		if skip[slot] {
			continue
		}
		gw.wear(slot, int32(1000+slot))
	}
}

// ownEntry is the "own" piece wearOwnGear puts in a slot.
func ownEntry(slot int) int32 { return int32(1000 + slot) }

// staleSnapshot models the client after the bench moved a slot: its rows still
// show the pre-move state, confirmed and not pending.
func (gw *playerGearWorld) staleSnapshot(state map[int]gearPiece) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	gw.snapshot = map[int]gearPiece{}
	for slot, p := range state {
		gw.snapshot[slot] = p
	}
	gw.snapshotPending = nil
	gw.snapshotUnconf = map[int]bool{}
}

func (gw *playerGearWorld) gmAdds(entry int32) []string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	var out []string
	for _, l := range gw.gmLines {
		if strings.HasPrefix(l, fmt.Sprintf(".additem %d ", entry)) {
			out = append(out, l)
		}
	}
	return out
}

// gmAddsAll lists the GM's additem lines (the gives), not every GM line.
func (gw *playerGearWorld) gmAddsAll() []string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	var out []string
	for _, l := range gw.gmLines {
		if strings.HasPrefix(l, ".additem ") {
			out = append(out, l)
		}
	}
	return out
}

// ownMoveUpdateLocked is the client's after-effect of one server-side item command on the player. The serve excuses
// it only when the bench announced the command first (expect_item_change); an unannounced update leaves the real
// client stale.
func (gw *playerGearWorld) ownMoveUpdateLocked() {
	if gw.expects > 0 {
		gw.expects--
		return
	}
	if gw.stale == "" {
		gw.stale = staleUnexplainedUpdate
	}
}

// staleFlag is the client's inventory stale reason (empty when fresh).
func (gw *playerGearWorld) staleFlag() string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	return gw.stale
}

// setStale marks the client's inventory stale for a reason of the test's own (an update nobody announced).
func (gw *playerGearWorld) setStale(reason string) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	gw.stale = reason
}

// hideBag makes one bag instance invisible to the inventory read, modelling a
// bag proof lost after the move landed.
func (gw *playerGearWorld) hideBag(guid string) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	gw.hiddenBags[canonGUID(guid)] = true
}

// showBag lets the inventory read name the instance again.
func (gw *playerGearWorld) showBag(guid string) {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	delete(gw.hiddenBags, canonGUID(guid))
}

func (gw *playerGearWorld) hook(method string, params map[string]any) {
	switch method {
	case "expect_item_change":
		gw.mu.Lock()
		gw.expects++
		gw.mu.Unlock()
	case "target":
		gw.mu.Lock()
		gw.target, _ = params["guid"].(string)
		gw.mu.Unlock()
	case "gm":
		text, _ := params["text"].(string)
		gw.mu.Lock()
		defer gw.mu.Unlock()
		gw.gmLines = append(gw.gmLines, text)
		switch {
		case text == ".revive":
			if !gw.reviveFails {
				gw.dead = false
			}
		case strings.HasPrefix(text, ".learn "):
			var sp int
			if _, err := fmt.Sscanf(text, ".learn %d", &sp); err == nil {
				gw.learned = append(gw.learned, sp)
			}
		case strings.HasPrefix(text, ".additem "):
			var entry, count int
			if _, err := fmt.Sscanf(text, ".additem %d %d", &entry, &count); err == nil && count > 0 {
				guid := gw.newGUIDLocked()
				// The GM's `.additem` (cs_misc.cpp HandleAddItemCommand) stores
				// through CanStoreNewItem and StoreNewItem: into the bags, never
				// on the body, whether the piece's slot is free or taken. The
				// bench wears the instance it names from the bags.
				gw.bags = append(gw.bags, gearPiece{entry: int32(entry), guid: guid, count: count})
				gw.ownMoveUpdateLocked()
			}
		}
	case "inv":
		gw.mu.Lock()
		items := []any{}
		slots := make([]int, 0, len(gw.server))
		for slot := range gw.server {
			slots = append(slots, slot)
		}
		sort.Ints(slots)
		for _, slot := range slots {
			it := gw.server[slot]
			items = append(items, map[string]any{
				"guid": it.guid, "container": 255, "slot": slot, "entry": it.entry,
				"count": it.count, "placed": true, "unconfirmed": false,
			})
		}
		lag := gw.bagLag > 0
		if lag {
			gw.bagLag--
		}
		for i, it := range gw.bags {
			if lag || gw.hiddenBags[canonGUID(it.guid)] {
				continue
			}
			pos := gw.bagPosLocked(i)
			items = append(items, map[string]any{
				"guid": it.guid, "container": pos.container, "slot": pos.slot, "entry": it.entry,
				"count": it.count, "placed": true, "unconfirmed": false,
			})
		}
		ans := map[string]any{"known": true, "stale": gw.stale != "", "stale_reason": gw.stale, "items": items}
		gw.f.mu.Lock()
		gw.f.script["inv"] = append(gw.f.script["inv"], ans)
		gw.f.mu.Unlock()
		gw.mu.Unlock()
	case "equipment":
		gw.mu.Lock()
		rows := []any{}
		slots := make([]int, 0, len(gw.snapshot))
		for slot := range gw.snapshot {
			slots = append(slots, slot)
		}
		sort.Ints(slots)
		for _, slot := range slots {
			it := gw.snapshot[slot]
			rows = append(rows, map[string]any{
				"slot": slot, "slot_name": gearSlotName(slot), "guid": it.guid,
				"item_entry": it.entry, "unconfirmed": gw.snapshotUnconf[slot],
			})
		}
		ans := map[string]any{"slots": rows, "equip_moves_confirmed": false}
		if len(gw.snapshotPending) > 0 {
			ans["pending"] = append([]int(nil), gw.snapshotPending...)
		}
		gw.f.mu.Lock()
		gw.f.script["equipment"] = append(gw.f.script["equipment"], ans)
		gw.f.mu.Unlock()
		gw.mu.Unlock()
	case "equip":
		gw.mu.Lock()
		entry := int32(numOrZero(params["item_entry"]))
		dst := -1
		if _, ok := params["dst"]; ok {
			dst = int(numOrZero(params["dst"]))
		}
		if dst < 0 {
			dst = gw.slotOf[entry]
		}
		idx := -1
		if raw, ok := params["slot"]; ok {
			// The bench named the bag row by position: the serve resolves
			// that exact row, never another copy of the same entry.
			slot := int(numOrZero(raw))
			container := 255
			if rawBag, has := params["bag"]; has {
				container = int(numOrZero(rawBag))
			}
			for i, it := range gw.bags {
				pos := gw.bagPosLocked(i)
				if it.entry == entry && pos.container == container && pos.slot == slot {
					idx = i
					break
				}
			}
		} else {
			for i, it := range gw.bags {
				if it.entry == entry {
					idx = i
					break
				}
			}
		}
		if idx < 0 || dst < 0 {
			gw.f.mu.Lock()
			gw.f.errCodes["equip"] = append(gw.f.errCodes["equip"], -32003)
			gw.f.errMsg["equip"] = "no bag copy of that item"
			gw.f.mu.Unlock()
			gw.mu.Unlock()
			return
		}
		moved := gw.bags[idx]
		gw.bags = append(gw.bags[:idx], gw.bags[idx+1:]...)
		if prev, ok := gw.server[dst]; ok {
			gw.bags = append(gw.bags, prev)
		}
		gw.server[dst] = moved
		if gw.twoHand[entry] {
			if off, ok := gw.server[16]; ok && dst != 16 {
				gw.bags = append(gw.bags, off)
				delete(gw.server, 16)
			}
		}
		// The client's own move: the snapshot shows the new item, unconfirmed,
		// and the slot pending for the session.
		gw.snapshot[dst] = moved
		gw.snapshotUnconf[dst] = true
		gw.snapshotPending = append(gw.snapshotPending, dst)
		ans := map[string]any{"bag": 255, "slot": dst, "guid": moved.guid, "item_entry": entry,
			"placed": true, "unconfirmed": false}
		gw.f.mu.Lock()
		gw.f.script["equip"] = append(gw.f.script["equip"], ans)
		gw.f.mu.Unlock()
		gw.mu.Unlock()
	}
}

// tbAnswer answers the test kit's lines from the server's own state.
func (gw *playerGearWorld) tbAnswer(line string) []string {
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != ".tb" {
		return fastTypedError(line)
	}
	gw.mu.Lock()
	defer gw.mu.Unlock()
	gw.tbLines = append(gw.tbLines, line)
	num := func(i int) (int, bool) {
		if i >= len(f) {
			return 0, false
		}
		n, err := strconv.Atoi(f[i])
		return n, err == nil
	}
	if gw.dead && (f[1] == "unequip" || f[1] == "equip" || f[1] == "removeitem") {
		return []string{fmt.Sprintf("%s bot=%s guid=%s result=refused why=player_dead", f[1], f[2], f[len(f)-1])}
	}
	switch f[1] {
	case "gear":
		if gw.noGearShow {
			return []string{"error code=unsupported-core cmd=gear msg=the%20core%20has%20no%20gear%20read #T"}
		}
		if len(f) != 4 || f[3] != "show" {
			return []string{"TortoiseBots: usage: .tb gear <character> show"}
		}
		slots := make([]int, 0, len(gw.server))
		for slot := range gw.server {
			slots = append(slots, slot)
		}
		sort.Ints(slots)
		out := []string{"gear-begin #T"}
		for _, slot := range slots {
			// The live module names the worn instance by its low-part counter
			// (guid=10), never the client's full GUID text: the snapshot and
			// the module read meet only through that counter. An older module
			// writes the record without it (noGearGUID).
			guid := ""
			if !gw.noGearGUID {
				guid = fmt.Sprintf(" guid=%s", itemCounter(gw.server[slot].guid))
			}
			out = append(out, fmt.Sprintf("gear bot=%s slot=%d item=%d%s ilvl=40 score=1 res=0,0,0,0,0,0 #T",
				f[2], slot, gw.server[slot].entry, guid))
		}
		return append(out, fmt.Sprintf("gear-end count=%d records=%d target=%s bots=1 #T", len(slots), len(slots), f[2]))
	case "unequip":
		if gw.refuseUnequip {
			return []string{fmt.Sprintf("unequip bot=%s guid=%s result=refused why=not-worn", f[2], f[len(f)-1])}
		}
		if len(f) != 5 || f[3] != "guid" {
			return []string{"TortoiseBots: usage: .tb unequip <character> guid <guid>"}
		}
		want := itemCounter(f[4])
		for slot, it := range gw.server {
			if itemCounter(it.guid) == want {
				delete(gw.server, slot)
				gw.bags = append(gw.bags, it)
				pos := gw.bagPosLocked(len(gw.bags) - 1)
				gw.ownMoveUpdateLocked()
				return []string{fmt.Sprintf("unequip bot=%s guid=%s item=%d result=unequipped bag=%d slot=%d", f[2], want, it.entry, pos.container, pos.slot)}
			}
		}
		for _, it := range gw.bags {
			if itemCounter(it.guid) == want {
				return []string{fmt.Sprintf("unequip bot=%s guid=%s item=%d result=refused why=not-worn", f[2], want, it.entry)}
			}
		}
		return []string{fmt.Sprintf("unequip bot=%s guid=%s result=refused why=no-such-item", f[2], want)}
	case "removeitem":
		if len(f) < 4 {
			return []string{"TortoiseBots: usage: .tb removeitem <character> <item id> [count]"}
		}
		if len(f) >= 5 && f[3] == "guid" {
			// The module's instance form: it destroys that one instance
			// wherever it lies, worn or in the bags.
			want := itemCounter(f[4])
			for slot, it := range gw.server {
				if itemCounter(it.guid) != want {
					continue
				}
				delete(gw.server, slot)
				gw.ownMoveUpdateLocked()
				return []string{fmt.Sprintf("removeitem bot=%s guid=%s item=%d removed=1 left=%d from=worn",
					f[2], want, it.entry, gw.bagUnitsLocked(it.entry))}
			}
			for i, it := range gw.bags {
				if itemCounter(it.guid) != want {
					continue
				}
				take := it.count
				if take < 1 {
					take = 1
				}
				gw.bags = append(gw.bags[:i], gw.bags[i+1:]...)
				gw.ownMoveUpdateLocked()
				return []string{fmt.Sprintf("removeitem bot=%s guid=%s item=%d removed=%d left=%d from=bags",
					f[2], want, it.entry, take, gw.bagUnitsLocked(it.entry))}
			}
			return []string{fmt.Sprintf("TortoiseBots: %s does not hold instance %s (no-such-item).", f[2], want)}
		}
		id, ok := num(3)
		if !ok {
			return []string{"TortoiseBots: usage: .tb removeitem <character> <item id> [count]"}
		}
		entry := int32(id)
		left := 0
		for _, it := range gw.bags {
			if it.entry == entry {
				left += it.count
			}
		}
		take := left
		if n, has := num(4); has && n < take {
			take = n
		}
		removed, want := 0, take
		keep := gw.bags[:0]
		for _, it := range gw.bags {
			if it.entry != entry || removed >= want {
				keep = append(keep, it)
				continue
			}
			t := want - removed
			if t > it.count {
				t = it.count
			}
			removed += t
			if t < it.count {
				it.count -= t
				keep = append(keep, it)
			}
		}
		gw.bags = keep
		if removed > 0 {
			gw.ownMoveUpdateLocked()
		}
		return []string{fmt.Sprintf("removeitem bot=%s item=%d removed=%d left=%d", f[2], entry, removed, left-removed)}
	case "equip":
		// The old path's `.tb equip <character> <item id> [replace]`: the
		// module creates the item in the slot (or swaps a taken slot) on the
		// server, and this client never sees the move.
		if len(f) < 4 {
			return []string{"TortoiseBots: usage: .tb equip <character> <item id>"}
		}
		id, ok := num(3)
		if !ok {
			return []string{"equip-begin #T", "equip bot=X item=0 result=refused why=bad-id #T", "equip-end bot=X count=1 records=1 #T"}
		}
		entry := int32(id)
		slot, ok := gw.slotOf[entry]
		if !ok {
			return []string{"equip-begin #T", fmt.Sprintf("equip bot=%s item=%d result=refused why=unknown-item #T", f[2], entry), "equip-end bot=" + f[2] + " count=1 records=1 #T"}
		}
		// The module creates a fresh instance; a taken slot's piece goes to
		// the bags.
		if prev, ok := gw.server[slot]; ok {
			gw.bags = append(gw.bags, prev)
		}
		gw.server[slot] = gearPiece{entry: entry, guid: gw.newGUIDLocked(), count: 1}
		if gw.twoHand[entry] {
			if off, ok := gw.server[16]; ok {
				gw.bags = append(gw.bags, off)
				delete(gw.server, 16)
			}
		}
		gw.ownMoveUpdateLocked()
		return []string{"equip-begin #T", fmt.Sprintf("equip bot=%s item=%d result=equipped slot=%d why= #T", f[2], entry, slot), "equip-end bot=" + f[2] + " count=1 records=1 #T"}
	case "role":
		return []string{"role-begin #T",
			fmt.Sprintf("role bot=%s role= seq=1 status=queued #T", gw.sfPlayer()),
			"role-end role= target=" + gw.sfPlayer() + " count=1 records=1 queued=1 #T"}
	}
	return fastTypedError(line)
}

// sfPlayer is the session character's name in the fake world.
func (gw *playerGearWorld) sfPlayer() string { return "Atank" }

// itemCounter is the item instance as the module names it (the GUID low
// part), so a 0x... serve GUID and the decimal command form compare equal.
func itemCounter(guid string) string {
	c, err := tbcmd.ItemInstanceGUID(guid)
	if err != nil {
		return canonGUID(guid)
	}
	return c
}

// gearSlotName mirrors the serve's slot names for the snapshot rows.
func gearSlotName(slot int) string {
	names := []string{
		"head", "neck", "shoulders", "body", "chest", "waist", "legs", "feet", "wrists", "hands",
		"finger1", "finger2", "trinket1", "trinket2", "back", "main_hand", "off_hand", "ranged", "tabard",
	}
	if slot >= 0 && slot < len(names) {
		return names[slot]
	}
	return fmt.Sprintf("slot_%d", slot)
}

// gearSetup builds the setup over one world.
func gearSetup(gw *playerGearWorld) (*LiveSetup, *Repeat) {
	cl := NewClient(gw.f.rpc())
	led := NewLedger("")
	rep := &Repeat{
		Client:  cl,
		Ledger:  led,
		Marks:   NewMarks(""),
		Guard:   NewGuard(cl, GuardOptions{Ledger: led, Marks: NewMarks(""), PlayerGUID: gTester}),
		TrialID: "t",
	}
	s := &LiveSetup{
		Client:         cl,
		Guard:          rep.Guard,
		Ledger:         led,
		Player:         "Atank",
		Server:         "test2",
		EquipWait:      40 * time.Millisecond,
		EquipPoll:      5 * time.Millisecond,
		TBRunner:       gw.sf.runner,
		PlayerGearPath: filepath.Join(gw.t.TempDir(), "player-gear.json"),
	}
	return s, rep
}

// teardown runs the trial teardown over the world (the player gear restore is
// part of it).
func (gw *playerGearWorld) teardown(t *testing.T, rep *Repeat) []string {
	t.Helper()
	r := &Runner{Client: rep.Client, Ledger: rep.Ledger, Server: "test2", TeardownPoll: time.Millisecond}
	r.tbRunner = gw.sf.runner
	rep.Guids.Player = gTester
	return r.trialTeardown(context.Background(), rep, "t")
}

// kitTrial is a tier-kit trial of the class, role and level.
func kitTrial(class, role string, level int, checks ...string) map[string]any {
	list := make([]any, 0, len(checks))
	for _, c := range checks {
		list = append(list, c)
	}
	return map[string]any{
		"player": map[string]any{
			"class": class, "level": float64(level), "forced_role": role, "gear": "tier",
		},
		"setup_checks": list,
	}
}

// TestPlayerGearGivesAtAZeroBaselineAndTeardownTakesTheCopiesBack: every kit
// piece is given through the GM's own additem (the character carried none),
// worn, and the teardown removes exactly those given instances and leaves the
// character as it found it.
func TestPlayerGearGivesAtAZeroBaselineAndTeardownTakesTheCopiesBack(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear()
	trial := kitTrial("warrior", "dps", 40, "player_gear")
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("the kit must provision: %v", row)
	}
	player, _ := trial["player"].(map[string]any)
	kit, _, _ := gear.PickKit(player)
	for _, item := range kit {
		slot := kitSlotIndex(item.Slot)
		if got := gw.wornEntry(slot); got != int32(item.Entry) {
			t.Fatalf("slot %d (%s) holds %d, want %d", slot, item.Slot, got, item.Entry)
		}
		if adds := gw.gmAdds(int32(item.Entry)); len(adds) != 1 {
			t.Fatalf("item %d must be given once at a zero baseline, saw %v", item.Entry, adds)
		}
	}
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("the teardown must restore the player's gear: %v", problems)
	}
	for slot := 0; slot <= 18; slot++ {
		if got := gw.wornEntry(slot); got != ownEntry(slot) {
			t.Fatalf("slot %d must hold the player's own %d after the teardown, holds %d", slot, ownEntry(slot), got)
		}
	}
	for _, item := range kit {
		if got := gw.bagUnits(int32(item.Entry)); got != 0 {
			t.Fatalf("the given copy of item %d must be gone, bags hold %d", item.Entry, got)
		}
	}
}

// TestPlayerGearOwnMovesDoNotStaleTheClientInventory replays the AFTER-7 sequence: the bench's own server-side item
// commands (the GM give, the instance unequip and the removal of the restore) reach this client as an
// ActivePlayerData update it cannot decode. Announced as the bench's own move, that update never marks the client's
// inventory stale, so the trial's own gear checks and the next trial's first gear read pass on one session.
func TestPlayerGearOwnMovesDoNotStaleTheClientInventory(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear()
	trial := kitTrial("warrior", "dps", 40, "player_gear")
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("the kit must provision: %v", row)
	}
	if stale := gw.staleFlag(); stale != "" {
		t.Fatalf("the bench's own give left the client inventory stale: %s", stale)
	}
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("the teardown must restore the player's gear: %v", problems)
	}
	if stale := gw.staleFlag(); stale != "" {
		t.Fatalf("the bench's own restore left the client inventory stale: %s", stale)
	}
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("the next trial's gear read must pass on the same session: %v", row)
	}
}

// TestPlayerGearInstanceUnequipKeepsTheInventoryFresh replays the sweep's own restore line (`.tb unequip
// <character> guid <instance>`): the module moves the worn piece on the server, the client receives an
// ActivePlayerData update it cannot read, and the bench's announcement keeps its inventory fresh, so the next
// confirmed read passes.
func TestPlayerGearInstanceUnequipKeepsTheInventoryFresh(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const twoHand = 11702
	guid := gw.wear(15, twoHand)
	io := s.playerGearIOOf(rep, "Atank")
	moved, why, _, err := io.unequip(context.Background(), playerGearPiece{Slot: 15, Entry: twoHand, GUID: guid})
	if err != nil || !moved {
		t.Fatalf("the module must take the worn instance off: moved=%v why=%q err=%v", moved, why, err)
	}
	if stale := gw.staleFlag(); stale != "" {
		t.Fatalf("the bench's own .tb unequip left the client inventory stale: %s", stale)
	}
	if _, _, why := readConfirmedEquipment(context.Background(), rep.Client); why != "" {
		t.Fatalf("the next confirmed read must pass: %s", why)
	}
}

// TestPlayerGearUnannouncedStaleUpdateStaysUnverified pins the other half: a stale flag no bench move explains is
// still the trial's UNVERIFIED, never excused by the bench having moved items earlier in the session.
func TestPlayerGearUnannouncedStaleUpdateStaysUnverified(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.setStale(staleUnexplainedUpdate)
	row := s.ensurePlayerGear(context.Background(), rep, kitTrial("warrior", "dps", 40, "player_gear"))
	if rowOK(row) {
		t.Fatalf("an unexplained stale update must not pass: %v", row)
	}
	if !strings.Contains(strOf(row["evidence"]), "inventory is stale") {
		t.Fatalf("the row must name the stale inventory: %v", row)
	}
}

// TestPlayerGearWearsAnExistingCopyAndNeverDeletesIt: the character carries a
// kit piece in its bags (its own, no grant names it). The bench wears it as it
// is (the old code deleted the bag copy and made a fresh one) and the teardown
// puts it back, never removing it.
func TestPlayerGearWearsAnExistingCopyAndNeverDeletesIt(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const head = 7922
	gw.wearOwnGear(0)
	own := gw.putBag(head, 1)
	trial := kitTrial("warrior", "dps", 40, "player_gear")
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("the kit must provision: %v", row)
	}
	if gw.wornEntry(0) != head || canonGUID(gw.wornGUID(0)) != canonGUID(own) {
		t.Fatalf("the character's own copy must be worn as it is: slot0=%d guid %s (own %s)", gw.wornEntry(0), gw.wornGUID(0), own)
	}
	if adds := gw.gmAdds(head); len(adds) != 0 {
		t.Fatalf("a copy the character already carries is never given again: %v", adds)
	}
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("the teardown must restore the player's gear: %v", problems)
	}
	if gw.bagUnits(head) != 1 || !gw.bagHasGUID(own) {
		t.Fatalf("the character's own copy must be back in the bags, untouched: %v", gw.bagUnits(head))
	}
	if gw.wornEntry(0) != 0 {
		t.Fatalf("slot 0 must be empty after the teardown, holds %d", gw.wornEntry(0))
	}
}

// TestPlayerGearRestoresTheOriginalWornPiece: the character's own head piece
// is worn at the trial start; the teardown puts that very instance back and
// removes the kit's copy.
func TestPlayerGearRestoresTheOriginalWornPiece(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear(0)
	own := gw.wear(0, 1111)
	if row := s.ensurePlayerGear(context.Background(), rep, kitTrial("warrior", "dps", 40, "player_gear")); !rowOK(row) {
		t.Fatalf("the kit must provision: %v", row)
	}
	if gw.wornEntry(0) != 7922 {
		t.Fatalf("the kit's head piece must be worn, slot0=%d", gw.wornEntry(0))
	}
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("the teardown must restore the player's gear: %v", problems)
	}
	if gw.wornEntry(0) != 1111 || canonGUID(gw.wornGUID(0)) != canonGUID(own) {
		t.Fatalf("the original instance must be worn again: slot0=%d guid %s (own %s)", gw.wornEntry(0), gw.wornGUID(0), own)
	}
	if gw.bagUnits(7922) != 0 {
		t.Fatalf("the kit's head piece must be gone, bags hold %d", gw.bagUnits(7922))
	}
	if gw.bagUnits(1111) != 0 {
		t.Fatalf("the original piece must not be duplicated in the bags, holds %d", gw.bagUnits(1111))
	}
}

// TestPlayerNoShieldTakesOffTheKitShieldTheStaleSnapshotCannotSee: a shield
// kit trial puts the module's shield on, and the client's snapshot still shows
// the slot empty (it never decodes the move). `player_no_shield` must read the
// server's own equipment and take the shield off; the stale snapshot is no
// proof of an empty slot.
func TestPlayerNoShieldTakesOffTheKitShieldTheStaleSnapshotCannotSee(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear()
	if row := s.ensurePlayerGear(context.Background(), rep, kitTrial("warrior", "tank", 40, "player_gear")); !rowOK(row) {
		t.Fatalf("the shield kit must provision: %v", row)
	}
	shield := int32(9404)
	if gw.wornEntry(16) != shield {
		t.Fatalf("the shield kit must put item %d on, slot16=%d", shield, gw.wornEntry(16))
	}
	shieldGUID := gw.wornGUID(16)
	// The client never saw the move: its snapshot still holds the pre-move
	// state (an empty off-hand), confirmed and not pending.
	gw.staleSnapshot(map[int]gearPiece{})
	row := s.playerNoShield(context.Background(), rep)
	if !rowOK(row) {
		t.Fatalf("player_no_shield must take the shield off: %v", row)
	}
	if gw.wornEntry(16) != 0 {
		t.Fatalf("slot 16 must be empty on the server, still holds %d", gw.wornEntry(16))
	}
	if !gw.bagHasGUID(shieldGUID) {
		t.Fatalf("the shield instance %s must be in the bags", shieldGUID)
	}
}

// TestPlayerNoShieldThenShieldWearsTheShieldAgain: the character's own shield
// is the kit's shield. A no-shield trial takes it off; the next shield trial
// must see the server's empty slot (the stale snapshot still shows it worn) and
// put the same instance back, giving nothing.
func TestPlayerNoShieldThenShieldWearsTheShieldAgain(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const shield = int32(9404)
	gw.wearOwnGear(16)
	own := gw.wear(16, shield)
	if row := s.playerNoShield(context.Background(), rep); !rowOK(row) {
		t.Fatalf("the off-hand must come off: %v", row)
	}
	if gw.wornEntry(16) != 0 || !gw.bagHasGUID(own) {
		t.Fatalf("the own shield must be in the bags: slot16=%d own=%v", gw.wornEntry(16), gw.bagHasGUID(own))
	}
	// The snapshot is stale: it still shows the own shield worn.
	gw.staleSnapshot(map[int]gearPiece{16: {entry: shield, guid: own, count: 1}})
	if row := s.ensurePlayerGear(context.Background(), rep, kitTrial("warrior", "tank", 40, "player_gear")); !rowOK(row) {
		t.Fatalf("the shield kit must provision: %v", row)
	}
	if gw.wornEntry(16) != shield || canonGUID(gw.wornGUID(16)) != canonGUID(own) {
		t.Fatalf("the own shield must be worn again: slot16=%d guid %s (own %s)", gw.wornEntry(16), gw.wornGUID(16), own)
	}
	if adds := gw.gmAdds(shield); len(adds) != 0 {
		t.Fatalf("the character's own shield must not be given again: %v", adds)
	}
}

// TestTwoHanderDisplacesTheOffHandAndTeardownPutsItBack: a two-hander takes
// the main hand and releases the off-hand into the bags. The teardown takes the
// two-hander off first and then puts the off-hand back, the whole way to the
// original instances.
func TestTwoHanderDisplacesTheOffHandAndTeardownPutsItBack(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear()
	mainGUID := gw.wear(15, 1111)
	offGUID := gw.wear(16, 9403)
	if row := s.ensurePlayerGear(context.Background(), rep, kitTrial("warrior", "dps", 40, "player_gear")); !rowOK(row) {
		t.Fatalf("the two-hander kit must provision: %v", row)
	}
	if gw.wornEntry(15) != 10758 {
		t.Fatalf("the two-hander must be worn, slot15=%d", gw.wornEntry(15))
	}
	if gw.wornEntry(16) != 0 || !gw.bagHasGUID(offGUID) {
		t.Fatalf("the two-hander must release the off-hand: slot16=%d off in bags=%v", gw.wornEntry(16), gw.bagHasGUID(offGUID))
	}
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("the teardown must restore the player's gear: %v", problems)
	}
	if gw.wornEntry(15) != 1111 || canonGUID(gw.wornGUID(15)) != canonGUID(mainGUID) {
		t.Fatalf("the original main hand must be worn again: slot15=%d guid %s", gw.wornEntry(15), gw.wornGUID(15))
	}
	if gw.wornEntry(16) != 9403 || canonGUID(gw.wornGUID(16)) != canonGUID(offGUID) {
		t.Fatalf("the original off-hand must be worn again: slot16=%d guid %s", gw.wornEntry(16), gw.wornGUID(16))
	}
	if gw.bagUnits(10758) != 0 {
		t.Fatalf("the given two-hander must be gone, bags hold %d", gw.bagUnits(10758))
	}
}

// TestPlayerGearRefusesAPieceItCannotMove: the character wears the kit's head
// piece in another slot (a copy the bench cannot move). The kit gives only at
// a zero baseline, so nothing is given, nothing is deleted, and the row fails.
func TestPlayerGearRefusesAPieceItCannotMove(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear(0, 1)
	gw.wear(1, 7922) // the head kit piece, worn as a neck piece: not moveable
	row := s.ensurePlayerGear(context.Background(), rep, kitTrial("warrior", "dps", 40, "player_gear"))
	if rowOK(row) || !strings.Contains(rowEvidence(row), "gives only at a zero baseline") {
		t.Fatalf("a carried copy the bench cannot move must fail the row with the rule: %v", row)
	}
	if got := gw.wornEntry(1); got != 7922 {
		t.Fatalf("the character's piece must not be touched, slot1=%d", got)
	}
	if adds := gw.gmAdds(7922); len(adds) != 0 {
		t.Fatalf("nothing may be given while the character carries the item: %v", adds)
	}
	if got := gw.bagUnits(7922); got != 0 {
		t.Fatalf("no copy may be created or deleted, bags hold %d", got)
	}
}

// An empty kit slot with no copy the character carries is provisioned: the
// GM's `.additem` stores the piece in the bags (it never equips, whether the
// slot is empty or taken), the inventory names the instance, and the bench
// wears exactly that instance into the slot. The AFTER-8 sweep's 15 tank
// trials stopped here because the old rule assumed the give would put the
// piece on the body and refused to give at all.
func TestPlayerGearGivesIntoAnEmptySlotAndWearsTheGivenInstance(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear(0) // the head slot is empty; the other kit slots are taken
	trial := kitTrial("warrior", "dps", 40, "player_gear")
	row := s.ensurePlayerGear(context.Background(), rep, trial)
	if !rowOK(row) {
		t.Fatalf("an empty kit slot must be given and worn: %v", row)
	}
	if got := gw.wornEntry(0); got != 7922 {
		t.Fatalf("slot 0 must hold the kit's head piece 7922, holds %d", got)
	}
	if adds := gw.gmAdds(7922); len(adds) != 1 {
		t.Fatalf("the head piece must be given once into the empty slot, saw %v", adds)
	}
	worn := gw.wornGUID(0)
	if strings.TrimSpace(worn) == "" {
		t.Fatal("the worn head piece must name its instance")
	}
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("the teardown must take the given copy off and remove it: %v", problems)
	}
	if gw.wornEntry(0) != 0 {
		t.Fatalf("slot 0 must be empty again after the teardown, holds %d", gw.wornEntry(0))
	}
	if got := gw.bagUnits(7922); got != 0 {
		t.Fatalf("the given head piece must be gone, bags hold %d", got)
	}
}

// TestPlayerNoShieldFailsClosedWithoutAGearRead: a module without the gear
// read leaves the slot unproven; the row fails closed rather than trusting the
// snapshot.
func TestPlayerNoShieldFailsClosedWithoutAGearRead(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wear(16, 9404)
	gw.mu.Lock()
	gw.noGearShow = true
	gw.mu.Unlock()
	row := s.playerNoShield(context.Background(), rep)
	if rowOK(row) || !strings.Contains(rowEvidence(row), "UNVERIFIED") {
		t.Fatalf("a missing gear read must fail the row closed: %v", row)
	}
	if gw.wornEntry(16) != 9404 {
		t.Fatalf("nothing may move without a server read, slot16=%d", gw.wornEntry(16))
	}
}

// Item 5 of the review: only a core with no combat-log command makes the
// recording in-range only; a transient failure is no evidence about the core.
func TestLogIncompleteOnlyForACoreWithoutTheWatch(t *testing.T) {
	if _, ok := logIncompleteReason(&tbcmd.CommandError{Code: "unsupported-core", Cmd: "gm combatlog"}); !ok {
		t.Fatal("unsupported-core must mark the log incomplete")
	}
	if _, ok := logIncompleteReason(fmt.Errorf("gm_combatlog: timeout")); ok {
		t.Fatal("a transient failure must not mark the log incomplete")
	}
	if _, ok := logIncompleteReason(&tbcmd.CommandError{Code: "no-character", Cmd: "gm combatlog"}); ok {
		t.Fatal("another refusal must not mark the log incomplete")
	}
	wrapped := fmt.Errorf("watch: %w", &tbcmd.CommandError{Code: "unsupported-core", Cmd: "gm combatlog"})
	if reason, ok := logIncompleteReason(wrapped); !ok || !strings.Contains(reason, "unsupported-core") {
		t.Fatalf("a wrapped unsupported-core must be found: %q %v", reason, ok)
	}
}

// TestPlayerGearSecondTrialInOneSessionDoesNotRepeatTheMoves: the kit is
// already worn (the server's own read says so), so a later repeat of the same
// trial gives and equips nothing, and the trial's teardown still restores
// everything. (A later TRIAL does not continue the snapshot: it restores the
// earlier trial's moves first, so it never starts on leftovers.)
func TestPlayerGearSecondTrialInOneSessionDoesNotRepeatTheMoves(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear()
	trial := kitTrial("warrior", "dps", 40, "player_gear")
	rep.Index = 1
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("first trial: %v", row)
	}
	first := len(gw.gmAddsAll())
	// The client's view is stale: nothing it shows may make the bench repeat a
	// move (the server's gear read is the only proof).
	gw.staleSnapshot(map[int]gearPiece{})
	rep.Index = 2 // the next repeat of the same trial continues its snapshot
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("second trial: %v", row)
	}
	if got := len(gw.gmAddsAll()); got != first {
		t.Fatalf("the server's gear read must stop a second give/equip, saw %d -> %d", first, got)
	}
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("the teardown must restore the player's gear: %v", problems)
	}
	for slot := 0; slot <= 18; slot++ {
		if got := gw.wornEntry(slot); got != ownEntry(slot) {
			t.Fatalf("slot %d must hold the player's own %d after the teardown, holds %d", slot, ownEntry(slot), got)
		}
	}
}

// A "given" move names the instance the give created, so only that instance
// is removed: the module's instance answer (destroyed, or no-such-item) is the
// proof, never a bag count. A stack that holds other copies of the item, or
// an occupied gear row the read does not name, never loses a unit to it.
func TestRemoveUnitsNeedsTheGivesInstanceInTheBags(t *testing.T) {
	newIO := func(gw *playerGearWorld) *playerGearIO {
		return &playerGearIO{Client: NewClient(gw.f.rpc()), TB: tbcmd.NewClient(gw.sf.runner),
			Player: "Atank", Ledger: NewLedger("")}
	}
	gw := newPlayerGearWorld(t)
	gw.putBag(1708, 1)
	if n, err := newIO(gw).removeUnits(context.Background(), 1708, 1, "0x0000000000000000000000000000dead"); err != nil || n != 0 {
		t.Fatalf("an instance the module does not hold is gone, not an error: n=%d err=%v", n, err)
	}
	if got := gw.bagUnits(1708); got != 1 {
		t.Fatalf("the other copy must stay in place, bags=%d", got)
	}
	sent := false
	for _, line := range gw.tbLines {
		if strings.HasPrefix(line, ".tb removeitem Atank guid ") {
			sent = true
		}
	}
	if !sent {
		t.Fatalf("the removal must name the instance: %v", gw.tbLines)
	}

	ok := newPlayerGearWorld(t)
	given := ok.putBag(1708, 1)
	if n, err := newIO(ok).removeUnits(context.Background(), 1708, 1, given); err != nil || n != 1 {
		t.Fatalf("the give's own instance must be removed: n=%d err=%v", n, err)
	}
	if got := ok.bagUnits(1708); got != 0 {
		t.Fatalf("the given copy must be gone, bags=%d", got)
	}
}

// TestPlayerNoShieldUnequipSurvivesALostBagProof replays the bench round 6
// HIGH #2: the module answers the unequip of the player's own shield, the bag
// proof after it is lost, retryOnce's second attempt sees the slot empty and
// passes, and the teardown must still put the shield back by its instance.
func TestPlayerNoShieldUnequipSurvivesALostBagProof(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear(16)
	const shield = int32(2362)
	own := gw.wear(16, shield)
	gw.hideBag(own)
	trial := kitTrial("warrior", "dps", 40, "player_no_shield")
	rows := s.playerGearRows(context.Background(), rep, trial, map[string]bool{"player_no_shield": true})
	if len(rows) == 0 || !rowOK(rows[len(rows)-1]) {
		t.Fatalf("the retry must pass on the module's empty slot: %v", rows)
	}
	// The move was on the record before the first attempt: the lost bag proof
	// cannot leave it unjournaled.
	st, err := loadPlayerGear(s.PlayerGearPath)
	if err != nil {
		t.Fatal(err)
	}
	if !st.hasMove(playerGearMove{Slot: 16, Entry: int64(shield), GUID: own, Kind: "unequipped"}) {
		t.Fatalf("the unequip must be journaled before the move: %+v", st.Moves)
	}
	why := ""
	for _, row := range rep.Ledger.OfKind("unequip") {
		if strOf(row["why"]) != "" {
			why = strOf(row["why"])
		}
	}
	if why == "" {
		t.Fatalf("the unequip's ledger line must carry a reason: %v", rep.Ledger.OfKind("unequip"))
	}
	gw.showBag(own)
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("the teardown must put the player's own shield back: %v", problems)
	}
	if gw.wornEntry(16) != shield || canonGUID(gw.wornGUID(16)) != canonGUID(own) {
		t.Fatalf("slot 16 must wear the same instance %s again, holds %d (%s)", own, gw.wornEntry(16), gw.wornGUID(16))
	}
}

// TestPlayerGearDifferenceNeverReportsRestored: a worn slot that differs from
// the pre-trial snapshot can never produce player_gear_restored ok; it is the
// trial's gear failure (INVALID, sweep stop) and the differing piece is not
// pushed out.
func TestPlayerGearDifferenceNeverReportsRestored(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear(16)
	const shield = int32(2362)
	own := gw.wear(16, shield)
	if row := s.playerNoShield(context.Background(), rep); !rowOK(row) {
		t.Fatalf("the off-hand must come off first: %v", row)
	}
	// The HIGH: the move is lost from the record, and another item now holds
	// the slot the pre-trial snapshot names.
	st, err := loadPlayerGear(s.PlayerGearPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Moves = nil
	if err := st.save(s.PlayerGearPath); err != nil {
		t.Fatal(err)
	}
	const other = int32(9403)
	gw.wear(16, other)
	r := &Runner{Client: rep.Client, Ledger: rep.Ledger, Server: "test2", TeardownPoll: time.Millisecond}
	r.tbRunner = gw.sf.runner
	rep.Guids.Player = gTester
	problems := r.trialTeardown(context.Background(), rep, "t")
	if len(problems) == 0 {
		t.Fatal("a differing worn slot must be a teardown problem")
	}
	rows := rep.Ledger.OfKind("player_gear_restored")
	if len(rows) == 0 {
		t.Fatal("the teardown must log its player gear result")
	}
	last := rows[len(rows)-1]
	if last["ok"] == true {
		t.Fatalf("a differing worn slot must never read as restored: %v", last)
	}
	evidence := strOf(last["evidence"])
	if !strings.Contains(evidence, "slot 16") || !strings.Contains(evidence, itemCounter(own)) {
		t.Fatalf("the failure must name slot 16 and instance %s: %s", itemCounter(own), evidence)
	}
	if _, failed := r.gearScoreReason(); !failed {
		t.Fatal("a worn-slot difference must invalidate the trial and stop the sweep")
	}
	if got := gw.wornEntry(16); got != other {
		t.Fatalf("the differing item must not be pushed out of slot 16, holds %d", got)
	}
}

// TestPlayerGearSnapshotComparesTheModuleInstanceForm replays the bench round
// 6 HIGH: the client's login snapshot names an item instance by its full GUID
// text (0xc01180000000000000000000000000a) and the module's gear read the same
// instance by its low-part counter (guid=10). Comparing the two texts made
// every worn slot read as a different instance, so every player-gear trial
// would fail its snapshot proof and stop the sweep. The counter makes the same
// instance compare equal, and a different copy of the item still differs.
func TestPlayerGearSnapshotComparesTheModuleInstanceForm(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const entry = int32(2362)
	client := gw.wear(16, entry) // the client's own form, as the login snapshot holds it
	io := s.playerGearIOOf(rep, "Atank")

	// The pre-trial snapshot as the login read names it: the client text.
	st := playerGearState{SnapshotSet: true, Snapshot: map[string]playerGearPiece{
		slotKey(16): {Slot: 16, Entry: int64(entry), GUID: client},
	}}
	diff, proved, unproved := io.proveSnapshot(context.Background(), &st)
	if unproved != "" || !proved || diff != "" {
		t.Fatalf("the same instance in the client snapshot and the module read must prove back: diff=%q proved=%v unproved=%q",
			diff, proved, unproved)
	}

	// A snapshot this bench recorded keeps the module's own form.
	rec := playerGearState{}
	rec.setSnapshot(map[int]playerGearPiece{16: {Slot: 16, Entry: int64(entry), GUID: client}}, "t", 0, "")
	if got, _ := rec.snapshotPiece(16); got.GUID != itemCounter(client) {
		t.Fatalf("the record must keep the module's instance form %q, holds %q", itemCounter(client), got.GUID)
	}
	if diff, proved, unproved := io.proveSnapshot(context.Background(), &rec); unproved != "" || !proved || diff != "" {
		t.Fatalf("the recorded form and the module read must prove back: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}

	// Another copy of the same item is a different instance, also in the
	// module's own form.
	gw.mu.Lock()
	gw.server[16] = gearPiece{entry: entry, guid: gw.newGUIDLocked(), count: 1}
	gw.mu.Unlock()
	diff, proved, unproved = io.proveSnapshot(context.Background(), &st)
	if unproved != "" || proved || !strings.Contains(diff, "slot 16") || !strings.Contains(diff, "instance") {
		t.Fatalf("a different instance in slot 16 must still be a difference: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
}

// TestPlayerGearSnapshotUsesTheFreshInstanceOverAStaleRecord: a piece the
// bench saw in a slot last trial is not the piece the server wears after two
// copies of the same entry were swapped between trials. The pre-trial snapshot
// must take the instance the fresh gear read names, never the older record.
func TestPlayerGearSnapshotUsesTheFreshInstanceOverAStaleRecord(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const entry = int32(2362)
	stale := gw.wear(16, entry) // what an earlier trial recorded
	fresh := gw.wear(16, entry) // the server now wears another copy of it
	st, err := loadPlayerGear(s.PlayerGearPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Server, st.Player = "test2", gw.sfPlayer()
	st.setKnown(playerGearPiece{Slot: 16, Entry: int64(entry), GUID: stale})
	io := s.playerGearIOOf(rep, "Atank")
	_, eq, why := s.awaitConfirmedRead(context.Background(), rep.Client)
	if why != "" {
		t.Fatal(why)
	}
	if why := s.beginPlayerGear(context.Background(), rep, io, s.PlayerGearPath, &st, eq); why != "" {
		t.Fatalf("the snapshot must be taken: %s", why)
	}
	got, ok := st.snapshotPiece(16)
	if !ok || got.GUID != instanceKey(fresh) {
		t.Fatalf("the snapshot must name the fresh instance %s, holds %+v (was %s)", instanceKey(fresh), got, instanceKey(stale))
	}
	if diff, proved, unproved := io.proveSnapshot(context.Background(), &st); unproved != "" || !proved || diff != "" {
		t.Fatalf("the fresh snapshot must prove back: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
}

// TestPlayerGearSnapshotRepairEquipsTheNamedInstance: the repair puts the
// snapshot's instance back from the bags by THE BAG ROW it is in, not by the
// item entry: with a second copy of the same entry in the bags, the serve must
// move the snapshot's own instance and leave the other copy where it is.
func TestPlayerGearSnapshotRepairEquipsTheNamedInstance(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const entry = int32(2362)
	wrong := gw.putBag(entry, 1) // an earlier copy of the same entry
	own := gw.putBag(entry, 1)   // the snapshot's own instance, second in the bags
	st := playerGearState{SnapshotSet: true, Snapshot: map[string]playerGearPiece{
		slotKey(16): {Slot: 16, Entry: int64(entry), GUID: own},
	}}
	io := s.playerGearIOOf(rep, "Atank")
	diff, proved, unproved := io.proveSnapshot(context.Background(), &st)
	if unproved != "" || !proved || diff != "" {
		t.Fatalf("the snapshot instance in the bags must be put back: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
	if got := gw.wornEntry(16); got != entry {
		t.Fatalf("slot 16 must hold the item again, holds %d", got)
	}
	if canonGUID(gw.wornGUID(16)) != canonGUID(own) {
		t.Fatalf("slot 16 must wear the snapshot instance %s, wears %s", own, gw.wornGUID(16))
	}
	if !gw.bagHasGUID(wrong) {
		t.Fatalf("the other copy of entry %d must stay in the bags", entry)
	}
}

// TestTwoHanderJournalsTheFreshOffHandInstance: the off-hand piece a
// two-hander releases is journaled from the server's fresh gear read, not
// from an instance an earlier trial remembered for the same item entry.
func TestTwoHanderJournalsTheFreshOffHandInstance(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear()
	gw.wear(15, 1111)
	off := gw.wear(16, 9403)
	gw.mu.Lock()
	stale := gw.newGUIDLocked()
	gw.mu.Unlock()
	st, err := loadPlayerGear(s.PlayerGearPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Server, st.Player = "test2", gw.sfPlayer()
	st.setKnown(playerGearPiece{Slot: 16, Entry: 9403, GUID: stale})
	if err := st.save(s.PlayerGearPath); err != nil {
		t.Fatal(err)
	}
	if row := s.ensurePlayerGear(context.Background(), rep, kitTrial("warrior", "dps", 40, "player_gear")); !rowOK(row) {
		t.Fatalf("the two-hander kit must provision: %v", row)
	}
	rec, err := loadPlayerGear(s.PlayerGearPath)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, mv := range rec.Moves {
		if mv.Slot == 16 && mv.Entry == 9403 && mv.Kind == "unequipped" {
			found = true
			if mv.GUID != itemCounter(off) {
				t.Fatalf("the off-hand move must name the fresh instance %s, names %s (stale %s)",
					itemCounter(off), mv.GUID, itemCounter(stale))
			}
		}
	}
	if !found {
		t.Fatalf("the released off hand must be journaled: %+v", rec.Moves)
	}
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("the teardown must restore the player's gear: %v", problems)
	}
	if gw.wornEntry(16) != 9403 || canonGUID(gw.wornGUID(16)) != canonGUID(off) {
		t.Fatalf("the original off-hand instance must be worn again: slot16=%d guid %s (own %s)",
			gw.wornEntry(16), gw.wornGUID(16), off)
	}
}

// TestPlayerGearSnapshotGuidlessGearReadNeedsTheClientRow: a module whose
// gear read names no instance leaves the worn copy to the client's equipment
// row, and only while that row is the server's word. An unconfirmed row (the
// bench's own move) proves nothing: the slot is unproved and the snapshot is
// kept, never accepted because the snapshot's copy is absent from the bags.
func TestPlayerGearSnapshotGuidlessGearReadNeedsTheClientRow(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.noGearGUID = true
	const entry = int32(2362)
	own := gw.wear(16, entry)
	io := s.playerGearIOOf(rep, "Atank")
	st := playerGearState{SnapshotSet: true, Snapshot: map[string]playerGearPiece{
		slotKey(16): {Slot: 16, Entry: int64(entry), GUID: own},
	}}
	diff, proved, unproved := io.proveSnapshot(context.Background(), &st)
	if unproved != "" || !proved || diff != "" {
		t.Fatalf("a confirmed client row must name the worn copy: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
	gw.mu.Lock()
	gw.snapshotUnconf[16] = true
	gw.snapshotPending = append(gw.snapshotPending, 16)
	gw.mu.Unlock()
	diff, proved, unproved = io.proveSnapshot(context.Background(), &st)
	if proved || diff != "" || !strings.Contains(unproved, "slot 16") {
		t.Fatalf("an unconfirmed client row must leave the slot unproved: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
}

// TestPlayerGearTeardownKeepsAProvedMismatchBesideAnUnprovedSlot: one slot
// with a proved wrong instance is a gear failure (INVALID, sweep stop) even
// when another slot cannot be read at all.
func TestPlayerGearTeardownKeepsAProvedMismatchBesideAnUnprovedSlot(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.noGearGUID = true
	const (
		entry0  = int32(1111)
		entry16 = int32(2362)
	)
	gw.wear(0, entry0)
	gw.wear(16, entry16)
	gw.mu.Lock()
	other := gw.newGUIDLocked()
	gw.mu.Unlock()
	st := playerGearState{SnapshotSet: true, Snapshot: map[string]playerGearPiece{
		slotKey(0):  {Slot: 0, Entry: int64(entry0), GUID: other},
		slotKey(16): {Slot: 16, Entry: int64(entry16), GUID: gw.wornGUID(16)},
	}}
	gw.mu.Lock()
	gw.snapshotUnconf[16] = true
	gw.snapshotPending = append(gw.snapshotPending, 16)
	gw.mu.Unlock()
	io := s.playerGearIOOf(rep, "Atank")
	diff, proved, unproved := io.proveSnapshot(context.Background(), &st)
	if diff == "" || proved || !strings.Contains(unproved, "slot 16") {
		t.Fatalf("a wrong instance and an unreadable slot must both be reported: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
	_, ok, reason := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if ok || reason == "" || !strings.Contains(reason, "slot 0") {
		t.Fatalf("the proved mismatch must stay the teardown's reason: ok=%v reason=%q", ok, reason)
	}
}

// TestPlayerGearSnapshotRefusesAGuidlessOccupiedSlot: without the server's
// own instance for an occupied slot, the pre-trial baseline cannot be saved:
// a remembered instance may be another copy of the same item, so the read
// fails closed instead of journaling it.
func TestPlayerGearSnapshotRefusesAGuidlessOccupiedSlot(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.noGearGUID = true
	const entry = int32(2362)
	own := gw.wear(16, entry)
	st, err := loadPlayerGear(s.PlayerGearPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Server, st.Player = "test2", gw.sfPlayer()
	st.setKnown(playerGearPiece{Slot: 16, Entry: int64(entry), GUID: own})
	io := s.playerGearIOOf(rep, "Atank")
	_, eq, why := s.awaitConfirmedRead(context.Background(), rep.Client)
	if why != "" {
		t.Fatal(why)
	}
	why = s.beginPlayerGear(context.Background(), rep, io, s.PlayerGearPath, &st, eq)
	if !strings.Contains(why, "names no instance") {
		t.Fatalf("a guidless occupied slot must refuse the baseline: %q", why)
	}
	if st.SnapshotSet {
		t.Fatal("no snapshot may be saved without the server's instance")
	}
}

// TestPlayerGearSnapshotKeepsAMismatchWhenTheClientReadFails: a slot the
// module can already prove wrong is a gear failure even when the client
// equipment read that another guidless slot would need fails.
func TestPlayerGearSnapshotKeepsAMismatchWhenTheClientReadFails(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.noGearGUID = true
	const (
		entry0  = int32(1111)
		entry16 = int32(2362)
	)
	gw.wear(16, entry16) // slot 0 stays empty
	gw.mu.Lock()
	other := gw.newGUIDLocked()
	gw.mu.Unlock()
	st := playerGearState{SnapshotSet: true, Snapshot: map[string]playerGearPiece{
		slotKey(0):  {Slot: 0, Entry: int64(entry0), GUID: other},
		slotKey(16): {Slot: 16, Entry: int64(entry16), GUID: gw.wornGUID(16)},
	}}
	gw.f.errCodes["equipment"] = []int{-32000, -32000}
	io := s.playerGearIOOf(rep, "Atank")
	diff, proved, unproved := io.proveSnapshot(context.Background(), &st)
	if proved || !strings.Contains(diff, "slot 0") || !strings.Contains(unproved, "equipment read failed") {
		t.Fatalf("the missing item must stay a mismatch: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
	_, ok, reason := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if ok || !strings.Contains(reason, "slot 0") {
		t.Fatalf("the mismatch must stay the teardown's reason: ok=%v reason=%q", ok, reason)
	}
}

// TestPlayerGearSnapshotRepairsNothingAfterAFailedUndo: when an ordered undo
// fails, the snapshot check is read-only: a repair could equip into a gear
// state the record was not written against.
func TestPlayerGearSnapshotRepairsNothingAfterAFailedUndo(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const entry = int32(2362)
	own := gw.putBag(entry, 1) // the snapshot's piece waits in the bags
	st := playerGearState{
		SnapshotSet: true,
		Snapshot:    map[string]playerGearPiece{slotKey(0): {Slot: 0, Entry: int64(entry), GUID: own}},
		Moves:       []playerGearMove{{Slot: 15, Entry: 9403, GUID: "12345", Kind: "unequipped"}},
	}
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, diff := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if ok || diff == "" {
		t.Fatalf("a failed undo must leave the check unproved, not repair it: ok=%v diff=%q ev=%q", ok, diff, ev)
	}
	if gw.wornEntry(0) != 0 {
		t.Fatalf("nothing may be repaired after a failed undo, slot0=%d", gw.wornEntry(0))
	}
	if !gw.bagHasGUID(own) {
		t.Fatal("the snapshot's piece must stay in the bags")
	}
}

// TestPlayerGearSnapshotRepairDoesNotDisplaceTheOffHand: a two-hander put
// back from the bags releases the off hand, so the repair never does it while
// a piece the snapshot does not account for holds that slot.
func TestPlayerGearSnapshotRepairDoesNotDisplaceTheOffHand(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const (
		twoHand = int32(10758)
		off     = int32(9403)
	)
	gw.wear(16, off)                // an off-hand piece the snapshot does not know
	bagged := gw.putBag(twoHand, 1) // the snapshot's two-hander, in the bags
	st := playerGearState{SnapshotSet: true, Snapshot: map[string]playerGearPiece{
		slotKey(15): {Slot: 15, Entry: int64(twoHand), GUID: bagged},
	}}
	io := s.playerGearIOOf(rep, "Atank")
	diff, proved, unproved := io.proveSnapshot(context.Background(), &st)
	if unproved != "" || proved || !strings.Contains(diff, "slot 15") {
		t.Fatalf("the two-hander must not be put back over an accounted-offhand: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
	if gw.wornEntry(15) != 0 {
		t.Fatalf("nothing may be put back while the off hand holds a piece, slot15=%d", gw.wornEntry(15))
	}
	if !gw.bagHasGUID(bagged) {
		t.Fatal("the two-hander must stay in the bags")
	}
	if gw.wornEntry(16) != off {
		t.Fatalf("the off-hand piece must stay worn, slot16=%d", gw.wornEntry(16))
	}
}

// TestPlayerGearSnapshotKeepsAnUntouchedMismatchWhenTheRepairProofFails: a
// repair of one slot and a failed proof read must not erase a difference the
// first read already proved in another slot.
func TestPlayerGearSnapshotKeepsAnUntouchedMismatchWhenTheRepairProofFails(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const (
		wornEntry   = int32(1111)
		repairEntry = int32(2362)
	)
	gw.wear(0, wornEntry)
	bagged := gw.putBag(repairEntry, 1)
	gw.mu.Lock()
	other := gw.newGUIDLocked()
	gw.mu.Unlock()
	st := playerGearState{SnapshotSet: true, Snapshot: map[string]playerGearPiece{
		slotKey(0): {Slot: 0, Entry: int64(wornEntry), GUID: other},    // wrong instance, untouched
		slotKey(5): {Slot: 5, Entry: int64(repairEntry), GUID: bagged}, // empty slot, repairable
	}}
	calls := 0
	inner := gw.sf.tbFn
	gw.sf.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb gear") {
			calls++
			if calls >= 3 {
				return []string{"error code=gateway cmd=gear msg=timeout #T"}
			}
		}
		return inner(line)
	}
	io := s.playerGearIOOf(rep, "Atank")
	diff, proved, unproved := io.proveSnapshot(context.Background(), &st)
	if proved || !strings.Contains(diff, "slot 0") || !strings.Contains(unproved, "after putting a pre-trial piece back failed") {
		t.Fatalf("the untouched mismatch must survive the failed proof read: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
	if gw.wornEntry(5) != repairEntry {
		t.Fatalf("the repair itself must still have run, slot5=%d", gw.wornEntry(5))
	}
}

// TestPlayerGearSnapshotRepairsAOneHanderBesideItsShield: the main-hand repair
// is allowed when the off hand still wears exactly the piece the snapshot
// names, because a one-handed weapon leaves it in place.
func TestPlayerGearSnapshotRepairsAOneHanderBesideItsShield(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const (
		mainEntry = int32(1111)
		offEntry  = int32(9403)
	)
	off := gw.wear(16, offEntry)      // the snapshot's off hand, still worn
	bagged := gw.putBag(mainEntry, 1) // the snapshot's main hand, in the bags
	st := playerGearState{SnapshotSet: true, Snapshot: map[string]playerGearPiece{
		slotKey(15): {Slot: 15, Entry: int64(mainEntry), GUID: bagged},
		slotKey(16): {Slot: 16, Entry: int64(offEntry), GUID: off},
	}}
	io := s.playerGearIOOf(rep, "Atank")
	diff, proved, unproved := io.proveSnapshot(context.Background(), &st)
	if unproved != "" || !proved || diff != "" {
		t.Fatalf("a one-hander must be put back beside its shield: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
	if gw.wornEntry(15) != mainEntry {
		t.Fatalf("the main hand must wear the snapshot's weapon, slot15=%d", gw.wornEntry(15))
	}
	if gw.wornEntry(16) != offEntry || canonGUID(gw.wornGUID(16)) != canonGUID(off) {
		t.Fatalf("the shield must stay worn, slot16=%d guid %s", gw.wornEntry(16), gw.wornGUID(16))
	}
}

// TestPlayerGearSnapshotUnprovesARegisteredRepairWhenTheProofFails: a repair
// whose equip landed but whose proof read failed is unproved, never the
// pre-equip state reported as a current mismatch.
func TestPlayerGearSnapshotUnprovesARegisteredRepairWhenTheProofFails(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const repairEntry = int32(2362)
	bagged := gw.putBag(repairEntry, 1)
	st := playerGearState{SnapshotSet: true, Snapshot: map[string]playerGearPiece{
		slotKey(5): {Slot: 5, Entry: int64(repairEntry), GUID: bagged},
	}}
	calls := 0
	inner := gw.sf.tbFn
	gw.sf.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb gear") {
			calls++
			if calls >= 3 {
				return []string{"error code=gateway cmd=gear msg=timeout #T"}
			}
		}
		return inner(line)
	}
	io := s.playerGearIOOf(rep, "Atank")
	diff, proved, unproved := io.proveSnapshot(context.Background(), &st)
	if proved || diff != "" || !strings.Contains(unproved, "the repair could not be proved") {
		t.Fatalf("a landed repair without its proof must be unproved: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
	if gw.wornEntry(5) != repairEntry {
		t.Fatalf("the repair itself must have landed, slot5=%d", gw.wornEntry(5))
	}
}

// TestPlayerGearEquipReportsAnAnsweredRefusalAsUnsent: a daemon that answers
// with an RPC error refused or changed nothing, so the slot is not "maybe
// changed" and the caller keeps its observed difference.
func TestPlayerGearEquipReportsAnAnsweredRefusalAsUnsent(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const entry = int32(2362)
	bagged := gw.putBag(entry, 1)
	gw.f.errCodes["equip"] = []int{-32000}
	io := s.playerGearIOOf(rep, "Atank")
	_, sent, err := io.equip(context.Background(), playerGearPiece{Slot: 5, Entry: int64(entry), GUID: bagged}, nil)
	if err == nil {
		t.Fatal("the answered refusal must be an error")
	}
	if sent {
		t.Fatal("an answered refusal must not count as a sent move")
	}
}
