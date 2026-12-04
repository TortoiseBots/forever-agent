package live

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

func levelProv(s *setupFake) *Provisioner {
	return &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner),
		Guard:  NewGuard(s.runner.client, GuardOptions{PlayerGUID: "0x0000000000000001"}),
		Ledger: NewLedger(""), Player: "Atank"}
}

func partyN(s *setupFake, n int, names ...string) {
	for i := 0; i < n; i++ {
		s.scriptParty(names...)
	}
}

// Defect 2: on the live client player unit rows carry name "". The level
// comes from the bot's own row by guid (guid from the party roster), never 0
// from a nameless row.
func TestBotLevelReadByGuidFromNamelessRow(t *testing.T) {
	s, f := newSetupFake(t)
	f.units = []map[string]any{
		{"guid": "0x0000000000000003", "name": "", "type": "player", "level": 12},
		{"guid": "0x0000000000000002", "name": "", "type": "player", "level": 40},
	}
	partyN(s, 6, "Atank", "Bheal")
	s.scriptTB(".tb level Bheal 40", "TortoiseBots: Bheal is level 40.")
	row := levelProv(s).ensureLevel(context.Background(), BotSpec{Level: 40}, "Bheal")
	if row == nil || !rowOK(row) {
		t.Fatalf("level must read 40 by guid: %v", row)
	}
}

// A level that cannot be read is UNVERIFIED, never a 0 and never ok. A
// state record that names no level is no read either: the fallback does not
// invent one.
func TestBotLevelUnreadableIsUnverified(t *testing.T) {
	s, f := newSetupFake(t)
	f.units = []map[string]any{{"guid": "0x0000000000000009", "name": "", "type": "player", "level": 40}}
	partyN(s, 6, "Atank", "Bheal")
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb state") {
			return []string{"state-begin #T", "state-end count=0 records=0 resting=0 ready=yes target= #T"}
		}
		return nil
	}
	s.scriptTB(".tb level Bheal 40", "TortoiseBots: Bheal is level 40.")
	prov := levelProv(s)
	prov.CombatWait, prov.CombatPoll = 20*time.Millisecond, 5*time.Millisecond
	row := prov.ensureLevel(context.Background(), BotSpec{Level: 40}, "Bheal")
	if row == nil || rowOK(row) {
		t.Fatalf("unreadable level must fail the row: %v", row)
	}
	if !strings.Contains(rowEvidence(row), "UNVERIFIED") {
		t.Fatalf("evidence must say UNVERIFIED: %q", rowEvidence(row))
	}
	if v, _ := row["value"].(int); v == 0 && row["value"] != "unknown" {
		t.Fatalf("value must be unknown, not 0: %v", row["value"])
	}
}

// Defect 3: the arena quiet check must not count the tester itself, its own
// pet or the hired bots of this trial; a stranger still makes it not quiet.
func TestArenaQuietIgnoresTesterPetAndHires(t *testing.T) {
	f := newFakeServe(t)
	f.units = []map[string]any{
		{"guid": "0x0000000000000001", "name": "", "type": "active player", "distance": 0},
		{"guid": "0x0000000000000002", "name": "", "type": "player", "distance": 3},
		{"guid": "0x0000000000000004", "name": "", "type": "player", "distance": 4},
		{"guid": "0xF140000000000005", "name": "", "type": "pet", "distance": 2},
	}
	rep := &Repeat{Client: NewClient(f.rpc()), Guids: Guids{Player: "0x0000000000000001",
		Bot: "0x0000000000000002", Extras: []string{"0x0000000000000004"}, Pet: "0xF140000000000005"}}
	tr := &tankRun{r: rep}
	if !tr.quiet(context.Background()) {
		t.Fatal("the tester, its pet and the hires must not break the quiet check")
	}
	// The tester known only by guid (row type not "active player").
	f.units[0]["type"] = "player"
	if !tr.quiet(context.Background()) {
		t.Fatal("the tester's own guid must not count")
	}
	f.units = append(f.units, map[string]any{"guid": "0x0000000000000099", "name": "", "type": "player", "distance": 20})
	if tr.quiet(context.Background()) {
		t.Fatal("a stranger must still make the arena not quiet")
	}
}

// stanceFake is a player whose stance aura 71 appears only after `.learn 71`
// (the spell was unknown), like the live rerun's character.
func stanceFake(t *testing.T) (*PlayerSetup, *fakeServe) {
	t.Helper()
	f := newFakeServe(t)
	var mu sync.Mutex
	learned := false
	f.status = map[string]any{"state": "in_world", "guid": "0x0000000000000001", "character": "Atank", "level": 40, "mono_ms": 1000}
	f.unitsFn = func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		auras := []any{}
		if learned {
			auras = append(auras, map[string]any{"spell_id": 71})
		}
		return []map[string]any{{"guid": "0x0000000000000001", "name": "", "type": "active player", "level": 40, "auras": auras}}
	}
	f.hook = func(method string, params map[string]any) {
		if method == "gm" && strings.HasPrefix(strAny(params["text"]), ".learn") {
			mu.Lock()
			learned = true
			mu.Unlock()
		}
	}
	client := NewClient(f.rpc())
	ps := &PlayerSetup{Client: client, TB: tbcmd.NewClient(NewTBRunner(client)),
		Guard:  NewGuard(client, GuardOptions{PlayerGUID: "0x0000000000000001"}),
		Ledger: NewLedger(""), Player: "Atank", Timeout: 1500 * time.Millisecond, Poll: 20 * time.Millisecond}
	return ps, f
}

func stanceTrial() map[string]any {
	return map[string]any{"player": map[string]any{"level": float64(40), "stance": float64(71)}}
}

// Defect 5: slow aura reads before the .learn must not use up the step's
// budget: the cast, the .learn and the second cast each get their own wait.
func TestStanceWaitsAreNotOneSharedBudget(t *testing.T) {
	ps, _ := stanceFake(t)
	// Each aura read is slow enough that three failed casts (4 reads each)
	// pass the 1.5 s the old code gave the whole step.
	orig := ps.Poll
	ps.Poll = 150 * time.Millisecond // 3 casts x 4 reads x 150 ms = 1.8 s > 1.5 s
	defer func() { ps.Poll = orig }()
	row, err := ps.ensureStance(context.Background(), stanceTrial())
	if err != nil {
		t.Fatal(err)
	}
	if !rowOK(row) {
		t.Fatalf("stance must be held after .learn despite 1.8 s of earlier waits: %v", rowEvidence(row))
	}
}

// A cast that really hangs stays a typed timeout, not a "refused".
func TestStanceRealTimeoutIsTyped(t *testing.T) {
	ps, f := stanceFake(t)
	ps.Timeout = 150 * time.Millisecond
	prev := f.hook
	f.hook = func(method string, params map[string]any) {
		if method == "cast" {
			time.Sleep(600 * time.Millisecond)
		}
		prev(method, params)
	}
	cctx, cancel := ps.ctxOf(context.Background())
	defer cancel()
	err := ps.timedOut("cast", ps.Client.Cast(cctx, 71, "0x0000000000000001"))
	var to *OpTimeout
	if !errors.As(err, &to) || to.Op != "cast" {
		t.Fatalf("a hung cast must be an *OpTimeout, got %v", err)
	}
	row, _ := ps.ensureStance(context.Background(), stanceTrial())
	if rowOK(row) && !strings.Contains(rowEvidence(row), "after .learn") {
		t.Fatalf("unexpected row %v", row)
	}
	if strings.Contains(rowEvidence(row), "refused") {
		t.Fatalf("a timeout must not be reported as refused: %q", rowEvidence(row))
	}
}

func TestMain(m *testing.M) {
	// The recovery marks and arena locks live under the state dir: keep every
	// test off the real one.
	dir, err := os.MkdirTemp("", "trials-state-")
	if err == nil {
		os.Setenv("XDG_STATE_HOME", dir)
		defer os.RemoveAll(dir)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fakeItem is one copy (one item instance) the fake server holds: its own
// GUID, the item it is and where it sits (a bag slot, or an equipment slot
// when worn).
type fakeItem struct {
	guid  string
	item  uint32
	bag   int
	slot  int
	count int
	worn  bool
}

// bagModel is a hire's bags as the real module shows them: itemscan reports
// the carried count (inv=, never the instances), `.tb additem <bot> <id> [n]`
// adds n (bags full past cap) and names the instances it created by their
// counter, `.tb removeitem <bot> <id> [n]` destroys bag units of that id, and
// `.tb unequip <bot> guid <counter>` moves one named worn copy to the bags.
// The old negative-count additem is NOT a removal here.
type bagModel struct {
	mu       sync.Mutex
	inv      map[uint32]int
	worn     map[int]uint32
	itemSlot map[uint32]int
	cap      int
	bagSlots int
	lines    []string
	items    []*fakeItem
	nextGUID uint64
	// mergeAdds makes an additem merge into the hire's existing bag stack (no
	// new instance); refuseRemoval makes the removal answer a refusal;
	// ignoreRemoval acknowledges one but leaves the copies.
	mergeAdds     bool
	refuseRemoval bool
	ignoreRemoval bool
	// noCreated makes additem answer only the human line, without the
	// `additem ... created=` record (a module that does not name what a give
	// created); refuseAdd refuses every additem; lootDuringAdd puts a second,
	// unrelated copy of the same item into the bags while the give runs (a
	// loot or a mail landing between two reads): it is never in created=;
	// refuseUnequip answers the module's refusal for every `.tb unequip`;
	// swapBeforeUnequip makes a replacement copy of the worn item take its
	// slot (the recorded copy goes to the bags) the moment any unequip
	// command arrives, before the command acts.
	noCreated         bool
	noGearGUID        bool
	refuseAdd         bool
	lootDuringAdd     bool
	refuseUnequip     bool
	swapBeforeUnequip bool
	// equipDisplaces models the module's own item-push poll: the fresh copy
	// of an equippable give is worn even when its slot is taken, and the worn
	// piece goes to the bags (bench round 6, tank-paladin-add-pickup: additem
	// 9359 and 7921 displaced the hire's own 2361 and 44). Off by default so
	// the fixture can still stage a give whose copy waits in the bags.
	equipDisplaces bool
	// reEquipAfterUnequip makes the fake bot put an unequipped piece straight
	// back on, the way the real module's item-push poll does (a new bag GUID
	// runs `equip upgrades`): the old unequip-then-remove path then finds no
	// bag unit, while `.tb removeitem ... guid` destroys the worn instance.
	reEquipAfterUnequip bool
	// afterRemoveWorn runs right after a worn instance is destroyed by
	// `.tb removeitem ... guid`, with the item the removed copy was: a test
	// models the bot's item-push poll wearing the hire's own piece into the
	// slot the removal freed (smoke 6, 2026-12-04, row 1). The model's mutex
	// is held, so the callback uses the model's own helpers.
	afterRemoveWorn func(item uint32)
	// pollWearsOnEquip makes `.tb equip ... guid` wear that instance before
	// the command acts, the way the module's item-push poll can between the
	// caller's gear read and the equip: the command then answers not-in-bags
	// and the caller must prove the piece by a fresh gear read.
	pollWearsOnEquip bool
	// unknownRemoveItemGuid answers the guid form with the module's typed
	// error record (it read the word "guid" as the item id), the answer of a
	// module without the instance form.
	unknownRemoveItemGuid bool
	// mergeAfterAdd adds that many more units of the item to the instance
	// the give created, right after it was created and before the caller's
	// post-give scan: a loot or a mail merging into the new stack while the
	// give's answer is still being read.
	mergeAfterAdd int
	// twoHandWorn marks slot 15's item as a two-handed weapon: `.tb additem`
	// cannot put an off-hand piece on the body then (StoreNewItemInBestSlots'
	// CanEquipNewItem answers EQUIP_ERR_2HANDED_EQUIPPED) and `.tb equip guid`
	// refuses the off-hand, as Player::_CanEquipItem does (IsTwoHandUsed).
	twoHandWorn bool
	// stateAnswers makes `.tb state` answer the bot's row (benchStateAnswer);
	// dead makes the module refuse every equip, unequip, removal and hurt of
	// the bot as dead (EQUIP_ERR_PLAYER_DEAD, "is dead"); staleState keeps the
	// state row reading alive while the bot is dead, so the module's refusal
	// is the only word; reviveFails leaves the bot dead after `.tb revive`
	// (the raise answers but cannot be proved); refuseEquipsOnce refuses the
	// next guid equip once with a reason that is not a death (a transient
	// refusal).
	stateAnswers     bool
	dead             bool
	staleState       bool
	reviveFails      bool
	refuseEquipsOnce int
}

// wornItemLocked is the instance worn in slot, or nil when the slot is empty.
func (b *bagModel) wornItemLocked(slot int) *fakeItem {
	for _, it := range b.items {
		if it.worn && it.slot == slot {
			return it
		}
	}
	return nil
}

// itemByGUIDLocked is the instance with that GUID low part, or nil.
func (b *bagModel) itemByGUIDLocked(guid string) *fakeItem {
	for _, it := range b.items {
		if strings.EqualFold(it.guid, guid) {
			return it
		}
	}
	return nil
}

// equipGUIDLocked is `.tb equip <bot> guid <instance>`: the named BAG instance
// goes on (never a new copy), and the piece in the slot moves to the bags by
// its own GUID. A copy that is worn answers not-in-bags, one the model does
// not hold answers no-such-item (TB-COMMANDS.md).
func (b *bagModel) equipGUIDLocked(bot, raw string) []string {
	want := strings.ToLower(strings.TrimSpace(raw))
	refuse := func(why string) []string {
		return []string{"equip-begin #T",
			fmt.Sprintf("equip bot=%s guid=%s result=refused why=%s #T", bot, want, why),
			fmt.Sprintf("equip-end bot=%s count=1 records=1 #T", bot)}
	}
	it := b.itemByGUIDLocked(want)
	if it == nil {
		return refuse("no-such-item")
	}
	if it.worn {
		return refuse("not-in-bags")
	}
	slot, ok := b.itemSlot[it.item]
	if !ok {
		slot = int(it.item) % 19
	}
	if slot == kitSlotIndex("off_hand") && b.twoHandWorn && b.worn[15] != 0 {
		return refuse("EQUIP_ERR_2HANDED_EQUIPPED")
	}
	displaced := ""
	prev := b.wornItemLocked(slot)
	if prev != nil {
		// The worn main-hand two-hander's own swap: the piece that replaces it
		// is what IsTwoHandUsed then reads, and a one-hander leaves the off
		// hand free for the kit's shield.
		if slot == kitSlotIndex("main_hand") && b.twoHandWorn {
			b.twoHandWorn = false
		}
		prev.worn = false
		prev.bag = 255
		prev.slot = b.freeBagSlotLocked()
		b.inv[prev.item]++
		delete(b.worn, slot)
		displaced = prev.guid
	}
	b.inv[it.item]--
	if b.inv[it.item] <= 0 {
		delete(b.inv, it.item)
	}
	it.worn, it.bag, it.slot, it.count = true, 255, slot, 1
	b.worn[slot] = it.item
	rec := fmt.Sprintf("equip bot=%s guid=%s item=%d result=equipped slot=%d why= worn=%s", bot, want, it.item, slot, want)
	if displaced != "" {
		rec += fmt.Sprintf(" displaced=%s displaced_bag=255 displaced_slot=%d", displaced, prev.slot)
	}
	return []string{"equip-begin #T", rec + " #T", fmt.Sprintf("equip-end bot=%s count=1 records=1 #T", bot)}
}

// swapWornLocked replaces the worn copy in slot with a new copy of the same
// item and moves the old one into the bags. It returns the replacement.
func (b *bagModel) swapWornLocked(slot int) *fakeItem {
	for _, it := range b.items {
		if it.worn && it.slot == slot {
			it.worn = false
			it.bag = 255
			it.slot = b.freeBagSlotLocked()
			b.inv[it.item]++
			return b.newItemLocked(it.item, 255, slot, 1, true)
		}
	}
	return nil
}

func newBagModel() *bagModel {
	return &bagModel{inv: map[uint32]int{}, worn: map[int]uint32{}, itemSlot: map[uint32]int{}, cap: 1000}
}

// newItemLocked creates one instance with a deterministic, unique id, in the
// module's own form: the GUID low part, decimal.
func (b *bagModel) newItemLocked(item uint32, bag, slot, count int, worn bool) *fakeItem {
	b.nextGUID++
	it := &fakeItem{guid: strconv.FormatUint(b.nextGUID, 10), item: item, bag: bag, slot: slot, count: count, worn: worn}
	b.items = append(b.items, it)
	return it
}

// freeBagSlotLocked is the first bag slot (23 upward, as the fake's
// `.bot inv` shows them) no instance holds.
func (b *bagModel) freeBagSlotLocked() int {
	used := map[int]bool{}
	for _, it := range b.items {
		if !it.worn {
			used[it.slot] = true
		}
	}
	for slot := 23; ; slot++ {
		if !used[slot] {
			return slot
		}
	}
}

// dropItemLocked forgets every instance of item.
func (b *bagModel) dropItemLocked(item uint32) {
	keep := b.items[:0]
	for _, it := range b.items {
		if it.item != item {
			keep = append(keep, it)
		}
	}
	b.items = keep
}

func (b *bagModel) count(item uint32) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inv[item]
}

func (b *bagModel) wornCountLocked(item uint32) int {
	n := 0
	for _, e := range b.worn {
		if e == item {
			n++
		}
	}
	return n
}

func (b *bagModel) wornAt(slot int) uint32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.worn[slot]
}

// wornGUIDAt is the instance GUID of the copy worn in slot ("" when empty).
func (b *bagModel) wornGUIDAt(slot int) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if it := b.wornItemLocked(slot); it != nil {
		return it.guid
	}
	return ""
}

func (b *bagModel) setWorn(slot int, item uint32) {
	b.mu.Lock()
	if item == 0 {
		delete(b.worn, slot)
	} else {
		b.worn[slot] = item
		b.itemSlot[item] = slot
		keep := b.items[:0]
		for _, it := range b.items {
			if it.worn && it.slot == slot {
				continue
			}
			keep = append(keep, it)
		}
		b.items = keep
		b.newItemLocked(item, 255, slot, 1, true)
	}
	b.mu.Unlock()
}

func (b *bagModel) usedBagSlotsLocked() int {
	n := 0
	for _, c := range b.inv {
		if c > 0 {
			n++
		}
	}
	return n
}

func (b *bagModel) set(item uint32, n int) {
	b.mu.Lock()
	b.dropItemLocked(item)
	if n == 0 {
		delete(b.inv, item)
	} else {
		b.inv[item] = n
		b.newItemLocked(item, 255, b.freeBagSlotLocked(), n, false)
	}
	b.mu.Unlock()
}

// consume is the hire using n units of item (a potion drunk): the units leave
// the newest stack first, the one the give created (a hire uses what it was
// just handed).
func (b *bagModel) consume(item uint32, n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	left := n
	for i := len(b.items) - 1; i >= 0; i-- {
		if left == 0 {
			break
		}
		it := b.items[i]
		if it.worn || it.item != item {
			continue
		}
		take := min(it.count, left)
		it.count -= take
		left -= take
	}
	keep := b.items[:0]
	for _, it := range b.items {
		if it.count > 0 {
			keep = append(keep, it)
		}
	}
	b.items = keep
	b.inv[item] -= n
	if b.inv[item] <= 0 {
		delete(b.inv, item)
	}
}

// loot is a copy of item arriving from elsewhere (a loot or a mail): its own
// instance, never one a grant names.
func (b *bagModel) loot(item uint32, n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.newItemLocked(item, 255, b.freeBagSlotLocked(), n, false)
	b.inv[item] += n
}

func (b *bagModel) seen(prefix string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, l := range b.lines {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return out
}

// answer is a setupFake.tbFn: nil for a line the model does not own.
func (b *bagModel) answer(line string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	f := strings.Fields(line)
	if len(f) < 3 || f[0] != ".tb" {
		return fastTypedError(line)
	}
	num := func(i int) (int, bool) {
		if i >= len(f) {
			return 0, false
		}
		n, err := strconv.Atoi(f[i])
		return n, err == nil
	}
	switch f[1] {
	case "state":
		if !b.stateAnswers {
			return fastTypedError(line)
		}
		life := "non-combat"
		if b.dead && !b.staleState {
			life = "dead"
		}
		return benchStateAnswer(f[2], life, 1500, 1500)
	case "revive":
		if !b.stateAnswers {
			return fastTypedError(line)
		}
		b.lines = append(b.lines, line)
		if !b.reviveFails {
			b.dead = false
		}
		return []string{"revive-begin #T",
			fmt.Sprintf("revive bot=%s tag=PRACTICE status=revived practice=yes #T", f[2]),
			fmt.Sprintf("revive-end count=1 records=1 tag=PRACTICE target=%s bots=1 revived=1 refused=0 #T", f[2])}
	case "hurt":
		if !b.dead {
			return fastTypedError(line)
		}
		b.lines = append(b.lines, line)
		return []string{fmt.Sprintf("TortoiseBots: %s is dead.", f[2])}
	case "itemscan":
		b.lines = append(b.lines, line)
		out := []string{"itemscan-begin #T"}
		canEquip := 0
		for _, w := range f[3:] {
			id, err := strconv.Atoi(w)
			if err != nil {
				continue
			}
			// The core's itemscan inv is Player::GetItemCount over
			// equipment, bags and the reagent bank, so worn copies count.
			total := b.inv[uint32(id)] + b.wornCountLocked(uint32(id))
			if slot, ok := b.itemSlot[uint32(id)]; ok {
				canEquip++
				out = append(out, fmt.Sprintf("itemscan bot=%s item=%d exists=yes name=Item%%20%d class=4:1 inv=%d req=0 quality=3 ilvl=40 canequip=yes slot=%d why= #T", f[2], id, id, total, slot))
			} else {
				out = append(out, fmt.Sprintf("itemscan bot=%s item=%d exists=yes name=Item%%20%d class=0:5 inv=%d req=0 quality=1 ilvl=5 canequip=no why= #T", f[2], id, id, total))
			}
		}
		return append(out, fmt.Sprintf("itemscan-end bot=%s count=%d records=%d exist=%d canequip=%d #T", f[2], len(out)-1, len(out)-1, len(out)-1, canEquip))
	case "additem":
		b.lines = append(b.lines, line)
		id, ok1 := num(3)
		n, ok2 := num(4)
		if !ok2 {
			n = 1
		}
		if !ok1 || n < 1 {
			return []string{} // usage refusal: names no bot, nothing happens
		}
		item := uint32(id)
		if b.lootDuringAdd {
			// A foreign copy lands while the give runs: the bags hold it,
			// the give's own record never names it.
			b.newItemLocked(item, 255, b.freeBagSlotLocked(), 1, false)
			b.inv[item]++
		}
		if b.refuseAdd {
			return []string{"TortoiseBots: " + f[2] + ": the item was not stored (refused)."}
		}
		if b.inv[item]+n > b.cap || (b.bagSlots > 0 && b.inv[item] == 0 && b.usedBagSlotsLocked() >= b.bagSlots) {
			return []string{"TortoiseBots: " + f[2] + ": bags full, the item was not stored."}
		}
		merged := false
		if b.mergeAdds {
			for _, it := range b.items {
				if it.item == item && !it.worn {
					it.count += n
					merged = true
					break
				}
			}
		}
		created := ""
		if !merged {
			// The module's `.tb additem` goes through StoreNewItemInBestSlots:
			// it equips the new instance when the item's slot is free
			// (swap = false) and stores it in the main bag otherwise. The
			// module's own item-push poll can then wear the fresh copy over
			// the piece in its slot (equipDisplaces: the worn piece goes to
			// the bags). An off-hand piece cannot go on while a two-hander is
			// worn. A worn give is not a bag row: its units are carried,
			// never bagged.
			slot, equippable := b.itemSlot[item]
			if equippable && n == 1 && !(slot == kitSlotIndex("off_hand") && b.twoHandWorn && b.worn[15] != 0) {
				if b.equipDisplaces {
					if prev := b.wornItemLocked(slot); prev != nil && prev.item != item {
						prev.worn = false
						prev.bag = 255
						prev.slot = b.freeBagSlotLocked()
						b.inv[prev.item]++
					}
					if slot == kitSlotIndex("main_hand") {
						b.twoHandWorn = false
					}
				}
				if b.worn[slot] == 0 || b.equipDisplaces {
					created = b.newItemLocked(item, 255, slot, 1, true).guid
					b.worn[slot] = item
				} else {
					created = b.newItemLocked(item, 255, b.freeBagSlotLocked(), n, false).guid
					b.inv[item] += n
				}
			} else {
				created = b.newItemLocked(item, 255, b.freeBagSlotLocked(), n, false).guid
				b.inv[item] += n
			}
		} else {
			b.inv[item] += n
		}
		if b.mergeAfterAdd > 0 && created != "" {
			for _, it := range b.items {
				if it.guid == created {
					it.count += b.mergeAfterAdd
					b.inv[item] += b.mergeAfterAdd
					break
				}
			}
		}
		out := []string{fmt.Sprintf("TortoiseBots: %s now has %d of item %d.", f[2], b.inv[item]+b.wornCountLocked(item), item)}
		if !b.noCreated {
			out = append(out, fmt.Sprintf("additem bot=%s item=%d created=%s", f[2], item, created))
		}
		return out
	case "gear":
		// `.tb gear <bot> show`: the server's own occupied equipment slots,
		// one record per slot, never an instance.
		b.lines = append(b.lines, line)
		slots := make([]int, 0, len(b.worn))
		for slot, entry := range b.worn {
			if entry != 0 {
				slots = append(slots, slot)
			}
		}
		sort.Ints(slots)
		out := []string{"gear-begin #T"}
		for _, slot := range slots {
			guid := ""
			if it := b.wornItemLocked(slot); it != nil && !b.noGearGUID {
				guid = fmt.Sprintf(" guid=%s", it.guid)
			}
			out = append(out, fmt.Sprintf("gear bot=%s slot=%d item=%d%s ilvl=40 score=0 res=0,0,0,0,0,0 #T", f[2], slot, b.worn[slot], guid))
		}
		return append(out, fmt.Sprintf("gear-end count=%d records=%d bots=1 target=%s #T", len(slots), len(slots), f[2]))
	case "unequip":
		b.lines = append(b.lines, line)
		if b.dead && len(f) == 5 && f[3] == "guid" {
			return []string{fmt.Sprintf("unequip bot=%s guid=%s result=refused why=player_dead", f[2], f[4])}
		}
		if len(f) != 5 || f[3] != "guid" || b.refuseUnequip {
			return []string{"TortoiseBots: usage: .tb unequip <character> guid <item guid>"}
		}
		want := strings.ToLower(f[4])
		for _, it := range b.items {
			if it.worn && b.swapBeforeUnequip {
				b.swapWornLocked(it.slot)
				b.swapBeforeUnequip = false
				break
			}
		}
		// The module checks the named instance in the slot at the moment of
		// the move: a copy that is not worn answers not-worn.
		for _, it := range b.items {
			if !strings.EqualFold(it.guid, want) {
				continue
			}
			if !it.worn {
				return []string{fmt.Sprintf("unequip bot=%s guid=%s item=%d result=refused why=not-worn", f[2], want, it.item)}
			}
			slot := it.slot
			delete(b.worn, slot)
			b.inv[it.item]++
			it.worn = false
			it.bag = 255
			it.slot = b.freeBagSlotLocked()
			if b.reEquipAfterUnequip {
				// The bot's own item-push poll: the piece that just appeared
				// in the bags is a fresh pickup and `equip upgrades` wears it
				// again, the very race Forever #302 describes.
				b.inv[it.item]--
				if b.inv[it.item] <= 0 {
					delete(b.inv, it.item)
				}
				b.worn[slot] = it.item
				it.worn = true
				it.slot = slot
				it.bag = 255
			}
			return []string{fmt.Sprintf("unequip bot=%s guid=%s item=%d result=unequipped bag=255 slot=%d", f[2], want, it.item, it.slot)}
		}
		return []string{fmt.Sprintf("unequip bot=%s guid=%s result=refused why=no-such-item", f[2], want)}
	case "removeitem":
		b.lines = append(b.lines, line)
		if b.dead && len(f) >= 5 && f[3] == "guid" {
			return []string{fmt.Sprintf("TortoiseBots: %s is dead (player_dead): the removal was refused.", f[2])}
		}
		if len(f) >= 5 && f[3] == "guid" {
			if b.unknownRemoveItemGuid {
				return []string{"error code=bad-id cmd=removeitem msg=guid"}
			}
			want := strings.ToLower(f[4])
			it := b.itemByGUIDLocked(want)
			if it == nil {
				return []string{fmt.Sprintf("TortoiseBots: %s does not hold instance %s (no-such-item).", f[2], want)}
			}
			from := "bags"
			if it.worn {
				from = "worn"
			}
			if b.refuseRemoval {
				return []string{fmt.Sprintf("TortoiseBots: %s: the removal was refused.", f[2])}
			}
			if b.ignoreRemoval {
				return []string{fmt.Sprintf("removeitem bot=%s guid=%s item=%d removed=%d left=%d from=%s",
					f[2], want, it.item, it.count, b.inv[it.item], from)}
			}
			wasWorn := it.worn
			if wasWorn {
				delete(b.worn, it.slot)
			} else {
				b.inv[it.item] -= it.count
				if b.inv[it.item] <= 0 {
					delete(b.inv, it.item)
				}
			}
			removed := it.count
			// The instance is gone before the callback runs: a re-wear of the
			// hire's own piece must not find the removed copy still marked
			// worn in the model (it would count it back into the bags).
			it.worn = false
			keep := b.items[:0]
			for _, x := range b.items {
				if x != it {
					keep = append(keep, x)
				}
			}
			b.items = keep
			if wasWorn && b.afterRemoveWorn != nil {
				b.afterRemoveWorn(it.item)
			}
			return []string{fmt.Sprintf("removeitem bot=%s guid=%s item=%d removed=%d left=%d from=%s",
				f[2], want, it.item, removed, b.inv[it.item], from)}
		}
		id, ok := num(3)
		if !ok {
			return []string{"TortoiseBots: usage: .tb removeitem <character> <item id> [count]"}
		}
		item := uint32(id)
		want := b.inv[item]
		if n, has := num(4); has {
			if n < want {
				want = n
			}
		}
		if b.refuseRemoval {
			return []string{fmt.Sprintf("TortoiseBots: %s: the removal was refused.", f[2])}
		}
		if !b.ignoreRemoval {
			removed := 0
			keep := b.items[:0]
			for _, it := range b.items {
				if it.worn || it.item != item || removed >= want {
					keep = append(keep, it)
					continue
				}
				take := min(it.count, want-removed)
				removed += take
				if take < it.count {
					it.count -= take
					keep = append(keep, it)
				}
			}
			b.items = keep
			b.inv[item] -= removed
			if b.inv[item] <= 0 {
				delete(b.inv, item)
			}
			return []string{fmt.Sprintf("removeitem bot=%s item=%d removed=%d left=%d", f[2], item, removed, b.inv[item])}
		}
		return []string{fmt.Sprintf("removeitem bot=%s item=%d removed=%d left=%d", f[2], item, want, b.inv[item])}
	case "equip":
		b.lines = append(b.lines, line)
		if b.dead && len(f) == 5 && f[3] == "guid" {
			return []string{"equip-begin #T", fmt.Sprintf("equip bot=%s guid=%s result=refused why=EQUIP_ERR_PLAYER_DEAD #T", f[2], f[4]), fmt.Sprintf("equip-end bot=%s count=1 records=1 #T", f[2])}
		}
		if b.refuseEquipsOnce > 0 && len(f) == 5 && f[3] == "guid" {
			b.refuseEquipsOnce--
			return []string{"equip-begin #T", fmt.Sprintf("equip bot=%s guid=%s result=refused why=EQUIP_ERR_NOT_IN_COMBAT #T", f[2], f[4]), fmt.Sprintf("equip-end bot=%s count=1 records=1 #T", f[2])}
		}
		if len(f) == 5 && f[3] == "guid" {
			if b.pollWearsOnEquip {
				b.wearBagCopyLocked(f[4])
			}
			return b.equipGUIDLocked(f[2], f[4])
		}
		id, ok1 := num(3)
		if !ok1 {
			return []string{"equip-begin #T", fmt.Sprintf("equip bot=%s item=%d result=refused why=bad-id #T", f[2], id), fmt.Sprintf("equip-end bot=%s count=1 records=1 #T", f[2])}
		}
		if b.inv[uint32(id)] < 1 {
			// The module's own slot is free or taken: EquipNewItem creates the
			// piece when the slot is free, StoreNewItemInBestSlots + SwapItem
			// when it is taken (the displaced piece goes to the bags).
		}
		slot, hasSlot := b.itemSlot[uint32(id)]
		if !hasSlot {
			slot = int(id) % 19
		}
		// The first bag instance moves to the slot; the copy keeps its GUID.
		var moved *fakeItem
		for _, it := range b.items {
			if it.item == uint32(id) && !it.worn {
				moved = it
				break
			}
		}
		prev := b.worn[slot]
		if prev != 0 {
			b.inv[prev]++
			b.newItemLocked(prev, 255, b.freeBagSlotLocked(), 1, false)
			var keep []*fakeItem
			for _, it := range b.items {
				if it.worn && it.slot == slot {
					continue
				}
				keep = append(keep, it)
			}
			b.items = keep
		}
		b.worn[slot] = uint32(id)
		if moved != nil {
			b.inv[uint32(id)]--
			if b.inv[uint32(id)] == 0 {
				delete(b.inv, uint32(id))
			}
			moved.worn = true
			moved.slot = slot
			moved.count = 1
		} else {
			b.newItemLocked(uint32(id), 255, slot, 1, true)
		}
		return []string{"equip-begin #T", fmt.Sprintf("equip bot=%s item=%d result=equipped slot=%d why= #T", f[2], id, slot), fmt.Sprintf("equip-end bot=%s count=1 records=1 #T", f[2])}
	}
	return fastTypedError(line)
}

func (b *bagModel) botAnswer(line string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = append(b.lines, line)
	f := strings.Fields(line)
	if len(f) >= 3 && f[0] == ".bot" && f[1] == "inv" {
		bot := f[2]
		free := 16
		total := 16
		if b.bagSlots > 0 {
			total = b.bagSlots
			free = b.bagSlots - b.usedBagSlotsLocked()
			if free < 0 {
				free = 0
			}
		}
		lines := []string{fmt.Sprintf("TBM:INV_BEGIN|%s|0|%d|%d", bot, free, total)}
		for slot := 0; slot < 19; slot++ {
			if e := b.worn[slot]; e != 0 {
				lines = append(lines, fmt.Sprintf("TBM:INV_EQ|%d|%d|Item %d", slot, e, e))
			}
		}
		idx := 0
		for e, c := range b.inv {
			if c > 0 {
				lines = append(lines, fmt.Sprintf("TBM:INV_ITEM|255|%d|%d|%d|", 23+idx, e, c))
				idx++
			}
		}
		lines = append(lines, fmt.Sprintf("TBM:INV_END|%s", bot))
		return lines
	}
	if len(f) == 6 && f[0] == ".bot" && f[1] == "item" && f[3] == "unequip" {
		bot := f[2]
		if b.swapBeforeUnequip {
			if s, err := strconv.Atoi(f[5]); err == nil {
				b.swapWornLocked(s)
			}
			b.swapBeforeUnequip = false
		}
		bag, err1 := strconv.Atoi(f[4])
		slot, err2 := strconv.Atoi(f[5])
		if err1 != nil || err2 != nil || bag != 255 {
			return []string{"TBM:ACTION_ERR|item unequip|bad-slot|invalid slot"}
		}
		item := b.worn[slot]
		if item == 0 {
			return []string{"TBM:ACTION_ERR|item unequip|empty|nothing equipped there"}
		}
		if b.bagSlots > 0 && b.inv[item] == 0 && b.usedBagSlotsLocked() >= b.bagSlots {
			return []string{"TBM:ACTION_ERR|item unequip|bags-full|bags full"}
		}
		delete(b.worn, slot)
		b.inv[item]++
		for _, it := range b.items {
			if it.worn && it.slot == slot && it.item == item {
				it.worn = false
				it.bag = 255
				it.slot = b.freeBagSlotLocked()
				break
			}
		}
		return []string{fmt.Sprintf("TBM:ACTION_ACK|item unequip|bot:%s|1|%d", bot, item)}
	}
	return nil
}

func bagProv(t *testing.T) (*Provisioner, *setupFake, *bagModel) {
	t.Helper()
	s, f := newSetupFake(t)
	bags := newBagModel()
	s.tbFn = bags.answer
	f.botFn = bags.botAnswer
	prov := levelProv(s)
	prov.Server = "test2"
	prov.GrantPath = filepath.Join(t.TempDir(), "grants.json")
	return prov, s, bags
}
