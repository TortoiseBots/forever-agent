package live

// a4_grants_test.go: the item provenance of a trial is the GUID the server
// named for each copy it created, on the character it went to. A copy no
// grant names is never deleted; a deletion that cannot be proved is reported
// and left in place; a hire that failed its party identity check is still
// released. Every scenario here failed before the GUID rewrite.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// readGrants reads the item grant file (nil when it does not exist).
func readGrants(t *testing.T, path string) []ItemGrant {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the item grants: %v", err)
	}
	var out []ItemGrant
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("the item grant file is not a JSON list: %v\n%s", err, raw)
	}
	return out
}

func writeGrants(t *testing.T, path string, list []ItemGrant) {
	t.Helper()
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// bagGUIDs lists the fake server's instance GUIDs of an item.
func bagGUIDs(b *bagModel, item uint32) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, it := range b.items {
		if it.item == item {
			out = append(out, it.guid)
		}
	}
	return out
}

// Rule 1: every item a trial grants is recorded at grant time by the GUID the
// server named, together with the character it went to.
func TestGiveRecordsTheServerNamedGuidAndTheCharacter(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.setCharGUID("Bheal", "0x0000000000000002")
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	guids := bagGUIDs(bags, 1708)
	if len(guids) != 1 {
		t.Fatalf("the fake must hold one created stack, got %v", guids)
	}
	got, err := prov.grants().forCharacter("test2", "Bheal")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("one created instance must be one grant: %+v", got)
	}
	if got[0].GUID != guids[0] || got[0].Item != 1708 || got[0].Server != "test2" {
		t.Fatalf("the grant must name the server's instance %s: %+v", guids[0], got[0])
	}
	if !strings.EqualFold(got[0].Character, "Bheal") || got[0].CharGUID != "0x0000000000000002" {
		t.Fatalf("the grant must name the character it went to: %+v", got[0])
	}
	// The record is on disk: a killed run loses nothing.
	if disk := readGrants(t, prov.GrantPath); len(disk) != 1 || disk[0].GUID != guids[0] {
		t.Fatalf("the grant must be on disk, got %+v", disk)
	}
}

// The 2026-11-29 sweep's finding: the module's `.tb itemscan` names the
// carried count (inv=) and no item instances, so the bench must not require an
// instances= list. Before this fix every kit give answered
// "SKIPPED needs=bot_items: module/core gap — nothing given: item 7720:
// UNVERIFIED (itemscan Bnmag named no item instance list...)", and 31 of the
// 50 trials stopped at setup. The give now reads the count, records the
// instances the answer's created= names (the module's own low-part form), and
// the clear takes them back by id while the count proves they are the bench's.
func TestGiveNeedsNoInstanceListTheModuleDoesNotName(t *testing.T) {
	prov, _, bags := bagProv(t)
	lines, err := prov.giveItem(context.Background(), "Bheal", "Whitemane's Chapeau", 7720, 1)
	if err != nil {
		t.Fatalf("a module that names the carried count must still take a give: %v (%v)", err, lines)
	}
	granted := readGrants(t, prov.GrantPath)
	if len(granted) != 1 || granted[0].Item != 7720 || granted[0].Units != 1 || granted[0].Baseline != 0 {
		t.Fatalf("the give must record the instance the answer created: %+v", granted)
	}
	if ids := bagGUIDs(bags, 7720); len(ids) != 1 || ids[0] != granted[0].GUID {
		t.Fatalf("the recorded instance must be the created one: grant %+v bags %v", granted[0], ids)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok || !strings.Contains(ev, "cleared") {
		t.Fatalf("the clear must take the give back: ok=%v %q", ok, ev)
	}
	if got := bags.count(7720); got != 0 {
		t.Fatalf("the granted copy must be gone, bags=%d", got)
	}
	if rm := bags.seen(".tb removeitem"); len(rm) != 1 || !strings.Contains(rm[0], " guid ") {
		t.Fatalf("the clear must use the module's instance form, saw %v", rm)
	}
	if left := readGrants(t, prov.GrantPath); len(left) != 0 {
		t.Fatalf("the settled grant must be retired: %+v", left)
	}
}

// Rule 1, the negative: a hire that already carries the item gets no give at
// all. A copy this give added could never be told apart from the hire's own
// under an id-based removal, so nothing is given and nothing is deleted.
func TestGiveToAHireThatAlreadyCarriesTheItemGivesNothing(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.set(1708, 5)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err == nil || !strings.Contains(err.Error(), "already carries 5") {
		t.Fatalf("a give over the hire's own stack must be refused: %v", err)
	}
	if got := bags.seen(".tb additem"); len(got) != 0 {
		t.Fatalf("nothing may be given: %v", got)
	}
	if got := readGrants(t, prov.GrantPath); len(got) != 0 {
		t.Fatalf("no grant may be written: %+v", got)
	}
	if got := bags.count(1708); got != 5 {
		t.Fatalf("the hire's own stack must stay whole, bags=%d", got)
	}
}

// Rule 2: the clear removes the item's units by id only because the give had
// a zero baseline, and only while the carried count still equals what the give
// put there. The removal destroys the exact instance the give's answer named,
// wherever it lies, so the bot's own re-equip poll cannot race it.
func TestClearDestroysTheInstanceTheGiveNamed(t *testing.T) {
	prov, _, bags := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	granted := readGrants(t, prov.GrantPath)
	if len(granted) != 1 {
		t.Fatalf("one created instance must be one grant: %+v", granted)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok || !strings.Contains(ev, "cleared") {
		t.Fatalf("the clear must be proved: %q", ev)
	}
	if got := bags.count(1708); got != 0 {
		t.Fatalf("the granted 20 must go, bags=%d", got)
	}
	rm := bags.seen(".tb removeitem")
	if len(rm) != 1 || rm[0] != ".tb removeitem Bheal guid "+granted[0].GUID {
		t.Fatalf("the clear must destroy the instance the give named, saw %v", rm)
	}
	if left := readGrants(t, prov.GrantPath); len(left) != 0 {
		t.Fatalf("the settled grant must be retired: %+v", left)
	}
}

// A hire that used part of a give and then looted the same id reads like a
// whole stack: the count equals what the give put there, but one unit is not
// the bench's. Nothing may be removed (the old clear accepted `now <= units`
// and deleted 18, the looted unit included).
func TestClearLeavesAStackThatWasUsedAndLooted(t *testing.T) {
	prov, _, bags := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	bags.consume(1708, 3)
	bags.loot(1708, 1)
	if got := bags.count(1708); got != 18 {
		t.Fatalf("the fake must carry 18 units (20 given, 3 used, 1 looted), has %d", got)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok || !strings.Contains(ev, "no longer proves every unit") {
		t.Fatalf("a used-then-looted stack must be left and reported: ok=%v %q", ok, ev)
	}
	if got := bags.count(1708); got != 18 {
		t.Fatalf("nothing may be removed while units were used and added, bags=%d", got)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("no removal may go out: %v", got)
	}
	if got := readGrants(t, prov.GrantPath); len(got) != 1 {
		t.Fatalf("the grant must stay for the report: %+v", got)
	}
}

// A grant left by a killed run whose units the hire used up, followed by a
// later loot of the same id: the stale grant does not own the looted units,
// so the count (2) is neither the give's nor zero and nothing is removed.
func TestClearLeavesALootAfterAStaleGrantFellToZero(t *testing.T) {
	prov, _, bags := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	bags.consume(1708, 20)
	bags.loot(1708, 2)
	if got := bags.count(1708); got != 2 {
		t.Fatalf("the fake must carry the 2 looted units, has %d", got)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok || !strings.Contains(ev, "no longer proves every unit") {
		t.Fatalf("a loot after a stale grant must be left and reported: ok=%v %q", ok, ev)
	}
	if got := bags.count(1708); got != 2 {
		t.Fatalf("the looted units must stay, bags=%d", got)
	}
	if got := readGrants(t, prov.GrantPath); len(got) != 1 {
		t.Fatalf("the unproved grant must stay: %+v", got)
	}
}

// A grant whose units are all gone names copies that are no longer there:
// its record is retired without a removal (nothing is carried).
func TestClearRetiresAGrantWhoseCountFellToZero(t *testing.T) {
	prov, _, bags := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	bags.consume(1708, 20)
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("a grant with nothing carried must retire cleanly: %q", ev)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("nothing is carried, so nothing may be removed: %v", got)
	}
	if got := readGrants(t, prov.GrantPath); len(got) != 0 {
		t.Fatalf("the gone grant must be retired: %+v", got)
	}
}

// The 2026-11-29 sweep's exact answer: the Forever module answers a give with
// its own human line carrying created=<low part> (`TortoiseBots: Bnwar now has
// 1 of item 7921. created=3519`). The give must record that instance and
// retire its pending record; the parser required an `additem bot=...` record,
// so every give was an UnrecordedGrant, its pending record stayed, and the
// trial's own teardown then reported "an unresolved pending grant blocks the
// clear (item 7921, 1 unit(s) granted)" for every later trial on that hire.
func TestGiveReadsTheModulesOwnAddItemAnswer(t *testing.T) {
	prov, s, bags := bagProv(t)
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		out := inner(line)
		f := strings.Fields(line)
		if len(f) >= 4 && f[0] == ".tb" && f[1] == "additem" {
			item, _ := strconv.Atoi(f[3])
			return []string{fmt.Sprintf("TortoiseBots: %s now has %d of item %d. created=%s",
				f[2], bags.count(uint32(item)), item, strings.Join(bagGUIDs(bags, uint32(item)), ";"))}
		}
		return out
	}
	lines, err := prov.giveItem(context.Background(), "Bheal", "Heavy Mithril Pants", 7921, 1)
	if err != nil {
		t.Fatalf("the module's own answer must resolve the give: %v (%v)", err, lines)
	}
	got := readGrants(t, prov.GrantPath)
	if len(got) != 1 || got[0].Item != 7921 || got[0].GUID == "" || got[0].Pending {
		t.Fatalf("the give must record the instance the answer named: %+v", got)
	}
	if pending, _ := prov.grants().pendingFor("test2", "Bheal"); len(pending) != 0 {
		t.Fatalf("the give's pending record must be resolved: %+v", pending)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok || !strings.Contains(ev, "cleared") {
		t.Fatalf("the trial's own give must clear at its teardown: ok=%v %q", ok, ev)
	}
	if got := bags.count(7921); got != 0 {
		t.Fatalf("the given copy must be gone, bags=%d", got)
	}
}

// An unanswered pending record whose item the character no longer carries has
// nothing left to name and nothing left to remove: the clear retires it
// instead of blocking every later trial on it.
func TestClearRetiresAPendingGrantWithNothingCarried(t *testing.T) {
	prov, _, bags := bagProv(t)
	pg := ItemGrant{Server: "test2", Character: "Bheal", Item: 7921, Units: 1,
		Baseline: 0, Grant: nextGrant(), Pending: true}
	if err := prov.grants().beginPending(pg); err != nil {
		t.Fatal(err)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok || !strings.Contains(ev, "retired 1 unanswered pending grant") {
		t.Fatalf("a pending whose item is gone must retire: ok=%v %q", ok, ev)
	}
	if pending, _ := prov.grants().pendingFor("test2", "Bheal"); len(pending) != 0 {
		t.Fatalf("the retired pending record must be gone: %+v", pending)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("nothing is carried, so nothing may be removed: %v", got)
	}
	if _, err := prov.giveItem(context.Background(), "Bheal", "Heavy Mithril Pants", 7921, 1); err != nil {
		t.Fatalf("the retired record must not block the next give: %v", err)
	}
}

// A pending record whose item the character still carries names no instance:
// it stays, nothing is removed, and the clear says why.
func TestClearKeepsAPendingGrantWhoseItemIsCarried(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.set(7921, 1)
	pg := ItemGrant{Server: "test2", Character: "Bheal", Item: 7921, Units: 1,
		Baseline: 0, Grant: nextGrant(), Pending: true}
	if err := prov.grants().beginPending(pg); err != nil {
		t.Fatal(err)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok || !strings.Contains(ev, "unresolved pending grant blocks the clear") {
		t.Fatalf("a carried pending must block the clear: ok=%v %q", ok, ev)
	}
	if pending, _ := prov.grants().pendingFor("test2", "Bheal"); len(pending) != 1 {
		t.Fatalf("the carried pending record must stay: %+v", pending)
	}
	if got := bags.count(7921); got != 1 {
		t.Fatalf("nothing may be removed on a carried pending, bags=%d", got)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("no removal may go out: %v", got)
	}
}

// The live sweep's exact sequence: the give's answer reached the ledger
// ("TortoiseBots: Bnwar now has 1 of item 7921. created=3519") but the journal
// write did not happen. At its own teardown the clear records the instances
// from that answer and removes them, instead of reporting an unresolved
// pending grant that blocks every later trial on the hire.
func TestClearResolvesAPendingFromTheGivesOwnAnswerInTheLedger(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.mu.Lock()
	it := bags.newItemLocked(7921, 255, bags.freeBagSlotLocked(), 1, false)
	it.guid = "3519"
	bags.inv[7921] = 1
	bags.mu.Unlock()
	pg := ItemGrant{Server: "test2", Character: "Bheal", Item: 7921, Units: 1,
		Baseline: 0, Grant: nextGrant(), Pending: true}
	if err := prov.grants().beginPending(pg); err != nil {
		t.Fatal(err)
	}
	prov.Ledger.Add(map[string]any{"kind": "additem", "bot": "Bheal", "item": "Heavy Mithril Pants",
		"item_id": 7921, "count": 1, "grant": grantStamp(pg.Grant), "trial": "t", "repeat": 0,
		"reply": "TortoiseBots: Bheal now has 1 of item 7921. created=3519 / TortoiseBots: Bheal now has 1 of item 7921. created=3519"})
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok || !strings.Contains(ev, "recorded 1 unresolved pending grant") || !strings.Contains(ev, "cleared") {
		t.Fatalf("the ledger's own answer must resolve the pending and clear it: ok=%v %q", ok, ev)
	}
	if got := bags.count(7921); got != 0 {
		t.Fatalf("the recovered instance must be removed, bags=%d", got)
	}
	if pending, _ := prov.grants().pendingFor("test2", "Bheal"); len(pending) != 0 {
		t.Fatalf("the pending record must be gone: %+v", pending)
	}
	if left := readGrants(t, prov.GrantPath); len(left) != 0 {
		t.Fatalf("the recovered grant must retire with the removal: %+v", left)
	}
}

// Two trials on one hire give the same consumable in the same shape: the
// ledger keeps one additem row per give and no row's character, item and units
// can tell the trials apart. The second give's pending record must be answered
// only by the row carrying its own grant id, never by the first trial's row
// and its dead instance.
func TestLedgerFallbackRefusesAnotherTrialsSameShapeRow(t *testing.T) {
	prov, s, bags := bagProv(t)
	ctx := context.Background()
	if _, err := prov.giveItem(ctx, "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	t1 := bagGUIDs(bags, 1708)
	if ev, ok := prov.ClearGiven(ctx, "Bheal"); !ok {
		t.Fatalf("the first trial's give must clear: %q", ev)
	}
	// The second trial's give is answered with its own instance, but the
	// carried count cannot be read back after that answer: its pending
	// record stays.
	inner := s.tbFn
	giveSent := false
	countFailed := false
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb additem"):
			giveSent = true
		case giveSent && !countFailed && strings.HasPrefix(line, ".tb itemscan"):
			countFailed = true
			return []string{"itemscan-begin #T",
				"itemscan bot=Bheal item=1708 exists=yes name=Item%201708 class=0:5 req=0 quality=1 ilvl=5 canequip=no why= #T",
				"itemscan-end bot=Bheal count=1 records=1 exist=1 canequip=0 #T"}
		}
		return inner(line)
	}
	if _, err := prov.giveItem(ctx, "Bheal", "Sweet Nectar", 1708, 20); err == nil {
		t.Fatal("a give whose count cannot be read back must be reported")
	}
	t2 := bagGUIDs(bags, 1708)
	if len(t1) != 1 || len(t2) != 1 || canonGUID(t1[0]) == canonGUID(t2[0]) {
		t.Fatalf("the fixture must hold two distinct gives, first %v second %v", t1, t2)
	}
	pending, _ := prov.grants().pendingFor("test2", "Bheal")
	if len(pending) != 1 {
		t.Fatalf("the second give's pending record must stay: %+v", pending)
	}
	gs, ok := prov.pendingFromLedger(pending[0])
	if !ok || len(gs) != 1 {
		t.Fatalf("the pending record must be answered by its own row, got ok=%v %+v", ok, gs)
	}
	if canonGUID(gs[0].GUID) != canonGUID(t2[0]) {
		t.Fatalf("the pending record was answered with instance %s, not this give's %s", gs[0].GUID, t2[0])
	}
	ev, ok := prov.ClearGiven(ctx, "Bheal")
	if !ok || !strings.Contains(ev, "recorded 1 unresolved pending grant") || !strings.Contains(ev, "cleared") {
		t.Fatalf("the second give's own row must let the clear take its units back: ok=%v %q", ok, ev)
	}
	if got := bags.count(1708); got != 0 {
		t.Fatalf("the second give's units must be gone, bags=%d", got)
	}
}

// The second trial's give answer is lost: its row carries no created= list.
// Another trial's row for the same item and shape is in the same ledger, and
// it must not answer the pending record: the clear may not remove units on the
// strength of a give answer that was not this give's.
func TestLedgerFallbackIgnoresAnEarlierTrialsRowOnALostAnswer(t *testing.T) {
	prov, s, bags := bagProv(t)
	ctx := context.Background()
	if _, err := prov.giveItem(ctx, "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	t1 := bagGUIDs(bags, 1708)
	if ev, ok := prov.ClearGiven(ctx, "Bheal"); !ok {
		t.Fatalf("the first trial's give must clear: %q", ev)
	}
	inner := s.runner.bot
	s.runner.bot = func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		res, err := inner(ctx, line, waitMS, maxLines)
		if strings.HasPrefix(line, ".tb additem") {
			// The server applied the give; the answer is lost.
			return BotResult{}, fmt.Errorf("timed out: the answer was lost")
		}
		return res, err
	}
	if _, err := prov.giveItem(ctx, "Bheal", "Sweet Nectar", 1708, 20); err == nil {
		t.Fatal("a give whose answer is lost must fail")
	}
	s.runner.bot = inner
	if got := bags.count(1708); got != 20 {
		t.Fatalf("the fixture must model a give the server applied, bags=%d", got)
	}
	removals := len(bags.seen(".tb removeitem"))
	ev, ok := prov.ClearGiven(ctx, "Bheal")
	if ok || !strings.Contains(ev, "unresolved pending grant blocks the clear") {
		t.Fatalf("a lost answer with only another trial's row must block, not clear: ok=%v %q", ok, ev)
	}
	if got := len(bags.seen(".tb removeitem")); got != removals {
		t.Fatalf("no removal may rest on another trial's give answer: %v", bags.seen(".tb removeitem"))
	}
	if len(t1) != 1 || canonGUID(t1[0]) == "" {
		t.Fatalf("the first trial's instance must be known: %v", t1)
	}
}

// Rule 2: a grant is scoped to the character and the server it was made on.
func TestClearTouchesNoOtherCharacterOrServer(t *testing.T) {
	prov, s, bags := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	if ev, ok := prov.ClearGiven(context.Background(), "Betty"); !ok || !strings.Contains(ev, "no items to clear") {
		t.Fatalf("another character's clear must do nothing: ok=%v %q", ok, ev)
	}
	other := levelProv(s)
	other.Server, other.GrantPath = "test3", prov.GrantPath
	if ev, ok := other.ClearGiven(context.Background(), "Bheal"); !ok || !strings.Contains(ev, "no items to clear") {
		t.Fatalf("another server's clear must do nothing: ok=%v %q", ok, ev)
	}
	if got := bags.count(1708); got != 20 {
		t.Fatalf("Bheal's granted copies must be untouched, bags=%d", got)
	}
	if GrantPathFor("test2", "Atank") == GrantPathFor("test3", "Atank") {
		t.Fatal("the grant file path must carry the server")
	}
}

// A grant file that cannot be read or parsed fails the clear closed: nothing
// is deleted and the setup gives nothing.
func TestCorruptGrantFileFailsClosed(t *testing.T) {
	spec := BotSpec{Class: "priest", Level: 40, Items: []TrialItem{{Name: "Sweet Nectar", Count: 20}}}
	for name, breakIt := range map[string]func(t *testing.T, path string){
		"malformed": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("{not a list"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"unreadable": func(t *testing.T, path string) {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"no guid": func(t *testing.T, path string) {
			writeGrants(t, path, []ItemGrant{{Server: "test2", Character: "Bheal", Item: 1708}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			prov, _, bags := bagProv(t)
			bags.set(1708, 20)
			breakIt(t, prov.GrantPath)
			ev, ok := prov.ClearGiven(context.Background(), "Bheal")
			if ok || !strings.Contains(ev, "item grants") {
				t.Fatalf("an unreadable grant file must fail the clear closed: ok=%v %q", ok, ev)
			}
			if got := bags.count(1708); got != 20 {
				t.Fatalf("nothing may be removed on an unreadable grant file, bags=%d", got)
			}
			row, _ := prov.ensureBotGear(context.Background(), spec, "Bheal")
			if row == nil || rowOK(row) {
				t.Fatalf("the setup must fail closed on an unreadable grant file: %v", row)
			}
			if got := bags.seen(".tb additem"); len(got) != 0 {
				t.Fatalf("the setup must not give into bags it cannot certify: %v", got)
			}
		})
	}
}

// Rule 3: a deletion the module refuses is retried once after the character is
// waited out (alive, out of combat), then reported and left in place; the clear
// does not take another copy in its place.
func TestFailedDeletionIsRetriedOnceThenReportedLeft(t *testing.T) {
	prov, _, bags := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	bags.refuseRemoval = true
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok || !strings.Contains(ev, "remove refused") {
		t.Fatalf("a refused deletion must be reported: ok=%v %q", ok, ev)
	}
	if got := bags.count(1708); got != 20 {
		t.Fatalf("the copy must stay in place, bags=%d", got)
	}
	if got := readGrants(t, prov.GrantPath); len(got) != 1 {
		t.Fatalf("the unproved grant must stay for the next run: %+v", got)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 2 {
		t.Fatalf("a failed deletion is sent once and retried once: saw %d removal(s): %v", len(got), got)
	}
}

// Rule 3: an answer is not the proof. The module may say removed=1 while the
// instance list still holds the copy; the clear reports that and leaves it.
func TestDeletionTheReadBackDoesNotProveIsReportedAndLeft(t *testing.T) {
	prov, _, bags := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	bags.ignoreRemoval = true
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok || !strings.Contains(ev, "UNVERIFIED") {
		t.Fatalf("an unproved deletion must not read ok: ok=%v %q", ok, ev)
	}
	if got := bags.count(1708); got != 20 {
		t.Fatalf("the copy must stay, bags=%d", got)
	}
	if got := readGrants(t, prov.GrantPath); len(got) != 1 {
		t.Fatalf("the grant must stay: %+v", got)
	}
}

// Rule 3: a deletion whose read-back cannot be made is reported and its
// grant kept: the clear never assumes the deletion landed, and a later run
// reads the carried count before deciding again.
func TestUnreadableReadBackAfterDeletionIsReported(t *testing.T) {
	prov, s, bags := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	inner := s.tbFn
	removed, failReads := false, true
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb removeitem") {
			removed = true
		}
		if removed && failReads && strings.HasPrefix(line, ".tb itemscan") {
			return fastTypedError(line)
		}
		return inner(line)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok || !strings.Contains(ev, "UNVERIFIED") {
		t.Fatalf("an unreadable read-back must not read ok: ok=%v %q", ok, ev)
	}
	if got := readGrants(t, prov.GrantPath); len(got) != 1 {
		t.Fatalf("the unproved grant must stay: %+v", got)
	}
	// The module's removal did land: the next clear reads the count (now the
	// baseline) and retires the grant without repeating the removal.
	failReads = false
	before := len(bags.seen(".tb removeitem"))
	ev, ok = prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("a copy proved gone must retire its grant: %q", ev)
	}
	if got := readGrants(t, prov.GrantPath); len(got) != 0 {
		t.Fatalf("a copy proved gone must retire its grant: %+v", got)
	}
	if after := len(bags.seen(".tb removeitem")); after != before {
		t.Fatalf("the removal must not be repeated: %d -> %d (first clear: %q, lines %v)", before, after, ev, bags.seen(".tb removeitem"))
	}
}

// Rule 2 and the worn path: a recorded worn copy is destroyed by the instance
// the answer named (never by slot, and never through an unequip the bot's own
// re-equip poll could undo); the hire's own worn piece is never touched.
func TestWornGrantIsDestroyedByItsInstance(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.setWorn(14, 5555) // the hire's own cloak, no grant names it
	bags.itemSlot[7720] = 0
	if _, err := prov.giveItem(context.Background(), "Bheal", "Whitemane's Chapeau", 7720, 1); err != nil {
		t.Fatal(err)
	}
	// `.tb additem` equipped the piece when its slot was free: the give's
	// instance is the worn copy, and no `.tb equip` (which would create an
	// unrecorded second copy) is sent.
	if got := bags.wornAt(0); got != 7720 {
		t.Fatalf("the give must leave its instance worn, slot0=%d", got)
	}
	granted := readGrants(t, prov.GrantPath)
	if len(granted) != 1 {
		t.Fatalf("the worn piece's grant must exist: %+v", granted)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("the worn grant must clear: %q", ev)
	}
	if got := bags.wornAt(0); got != 0 {
		t.Fatalf("the recorded piece must be off the body, slot0=%d", got)
	}
	if got := bags.wornAt(14); got != 5555 {
		t.Fatalf("the hire's own cloak must stay worn, slot14=%d", got)
	}
	if ids := bagGUIDs(bags, 7720); len(ids) != 0 {
		t.Fatalf("the recorded instance must be gone, held %v", ids)
	}
	removals := bags.seen(".tb removeitem")
	if len(removals) != 1 || removals[0] != ".tb removeitem Bheal guid "+granted[0].GUID {
		t.Fatalf("only the recorded instance may be destroyed, saw %v", removals)
	}
	if got := bags.seen(".tb unequip"); len(got) != 0 {
		t.Fatalf("no unequip may hand the piece to the re-equip poll, saw %v", got)
	}
	if got := bags.seen(".bot item"); len(got) != 0 {
		t.Fatalf("nothing may be unequipped by slot: %v", got)
	}
}

// The setup takes back an earlier trial's worn kit piece before it gives any
// of the new kit: the clear (unequip by GUID, then remove by GUID) lands
// before the first `.tb additem` of this setup. A pool priest whose bags were
// full from an earlier run's worn gear failed `.tb equip` with "bags full" on
// every later priest trial until the instance clear ran at setup.
func TestSetupClearsWornLeftoversBeforeItGivesNewGear(t *testing.T) {
	prov, _, bags := bagProv(t)
	kit := botGearKit("priest", "blue", 40)
	if len(kit) == 0 {
		t.Fatal("no priest blue kit")
	}
	for i, item := range kit {
		bags.itemSlot[item.Entry] = i
	}
	first := kit[0].Entry
	if _, err := prov.giveItem(context.Background(), "Bheal", "given item", first, 1); err != nil {
		t.Fatal(err)
	}
	if got := bags.wornAt(0); got != first {
		t.Fatalf("the earlier trial's give must leave its piece worn, slot0=%d", got)
	}
	start := len(bags.lines)
	row, gerr := prov.ensureBotGear(context.Background(), BotSpec{Class: "priest", Gear: "blue", Level: 40}, "Bheal")
	if gerr != nil {
		t.Fatalf("the new kit must provision after the leftover clear: %v", gerr)
	}
	if !rowOK(row) {
		t.Fatalf("the new kit must provision after the leftover clear: %v", row)
	}
	clearIdx, giveIdx := -1, -1
	for i, line := range bags.lines[start:] {
		if strings.HasPrefix(line, ".tb removeitem Bheal guid ") && clearIdx < 0 {
			clearIdx = i
		}
		if strings.HasPrefix(line, ".tb additem Bheal ") && giveIdx < 0 {
			giveIdx = i
		}
	}
	if clearIdx < 0 {
		t.Fatalf("the worn leftover must be destroyed by its instance GUID: %v", bags.lines)
	}
	if giveIdx < 0 || clearIdx > giveIdx {
		t.Fatalf("the leftover clear must run before the first give (clear=%d give=%d): %v", clearIdx, giveIdx, bags.lines)
	}
	if left := readGrants(t, prov.GrantPath); len(left) == 0 {
		t.Fatalf("the new kit's give must be recorded as grants")
	}
}

// A plate or leather kit learns the armor and shield proficiencies through
// the module's own learn before the pieces are given: a hire levelled with
// `.tb level` is not guaranteed to have them (the player tier path learns
// them for the same reason), and an equip without the proficiency answers
// canequip=no.
func TestKitLearnsItsArmorProficienciesBeforeItGives(t *testing.T) {
	prov, s, bags := bagProv(t)
	kit := botGearKit("paladin", "blue", 40)
	if len(kit) == 0 {
		t.Fatal("no paladin blue kit")
	}
	for i, item := range kit {
		bags.itemSlot[item.Entry] = i
	}
	var mu sync.Mutex
	var lines []string
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		mu.Lock()
		lines = append(lines, line)
		mu.Unlock()
		return inner(line)
	}
	_, _ = prov.ensureBotGear(context.Background(), BotSpec{Class: "paladin", Gear: "blue", Level: 40}, "Bheal")
	mu.Lock()
	defer mu.Unlock()
	learn, give := -1, -1
	for i, line := range lines {
		if strings.HasPrefix(line, ".tb learn Bheal 750 9116") && learn < 0 {
			learn = i
		}
		if strings.HasPrefix(line, ".tb additem Bheal ") && give < 0 {
			give = i
		}
	}
	if learn < 0 {
		t.Fatalf("the plate and shield proficiencies must be learned: %v", lines)
	}
	if give < 0 || learn > give {
		t.Fatalf("the proficiency learn must run before the first give (learn=%d give=%d): %v", learn, give, lines)
	}
}

// A module without the instance form whose `.tb unequip` is also refused
// leaves the worn grant worn, pending and reported: no slot-based unequip
// stands in for it, and no id-form removal is sent while the copy is still
// worn.
func TestWornGrantWithoutTheGuidFormAndRefusedUnequipIsLeftWorn(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.itemSlot[7720] = 0
	if _, err := prov.giveItem(context.Background(), "Bheal", "Whitemane's Chapeau", 7720, 1); err != nil {
		t.Fatal(err)
	}
	// The give's own instance is worn: `.tb additem` equipped it when its
	// slot was free. The module has no instance removal, and the fallback's
	// unequip by instance is refused too.
	bags.unknownRemoveItemGuid = true
	bags.refuseUnequip = true
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok {
		t.Fatalf("a worn grant the module cannot unequip must not read ok: %q", ev)
	}
	if !strings.Contains(ev, "unequip by instance refused") {
		t.Fatalf("the refused unequip must be reported: %q", ev)
	}
	if got := bags.wornAt(0); got != 7720 {
		t.Fatalf("the worn copy must stay worn, slot0=%d", got)
	}
	if got := bags.seen(".bot item"); len(got) != 0 {
		t.Fatalf("no slot-based unequip may be sent: %v", got)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 1 || !strings.Contains(got[0], " guid ") {
		t.Fatalf("only the instance form may be tried, never the id form, saw %v", got)
	}
	if got := readGrants(t, prov.GrantPath); len(got) != 1 {
		t.Fatalf("the grant must stay: %+v", got)
	}
}

// Review finding (medium): a replacement copy of the same item takes the slot
// (the bot's own equip, an unrecorded loot) before the clear acts. The carried
// count no longer proves which units are the give's, so nothing is touched:
// the replacement stays worn and no instance is destroyed.
func TestAReplacementInTheSlotIsNeverTouched(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.itemSlot[7720] = 0
	if _, err := prov.giveItem(context.Background(), "Bheal", "Whitemane's Chapeau", 7720, 1); err != nil {
		t.Fatal(err)
	}
	// The give's own instance is worn: `.tb additem` equipped it when its
	// slot was free.
	recorded := readGrants(t, prov.GrantPath)[0].GUID
	bags.mu.Lock()
	bags.swapWornLocked(0) // the bot puts an unrecorded copy on
	bags.mu.Unlock()
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok {
		t.Fatalf("a copy replaced under the clear must not read ok: %q", ev)
	}
	bags.mu.Lock()
	var replacement *fakeItem
	for _, it := range bags.items {
		if it.item == 7720 && it.guid != recorded {
			replacement = it
		}
	}
	bags.mu.Unlock()
	if replacement == nil {
		t.Fatalf("the replacement copy must still exist: %q", ev)
	}
	if !replacement.worn || replacement.slot != 0 || bags.wornAt(0) != 7720 {
		t.Fatalf("the unrecorded replacement must stay worn in slot 0: %+v (%q)", *replacement, ev)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("nothing may be destroyed while the units cannot be attributed: %v", got)
	}
	if got := bags.seen(".bot item"); len(got) != 0 {
		t.Fatalf("nothing may be unequipped by slot: %v", got)
	}
}

// Review finding (high): a copy of the same item that lands while the give
// runs (a loot, a mail) is not the trial's. Only the instance the give's own
// answer names is recorded, and the count mismatch it causes is reported: the
// clear leaves the item in place rather than deleting the foreign copy.
func TestForeignSameEntryCopyDuringAGiveIsNeverDeleted(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.lootDuringAdd = true
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err == nil || !strings.Contains(err.Error(), "carried count reads") {
		t.Fatalf("a give whose count the foreign copy changed must be reported: %v", err)
	}
	held := bagGUIDs(bags, 1708)
	if len(held) != 2 {
		t.Fatalf("the fake must hold the foreign copy and the given stack: %v", held)
	}
	foreign := held[0]
	got := readGrants(t, prov.GrantPath)
	if len(got) != 1 || got[0].GUID != held[1] {
		t.Fatalf("only the instance the give named may be recorded (foreign %s): %+v", foreign, got)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok || !strings.Contains(ev, "no longer proves every unit") {
		t.Fatalf("a count the give did not leave must be left and reported: ok=%v %q", ok, ev)
	}
	if ids := bagGUIDs(bags, 1708); len(ids) != 2 {
		t.Fatalf("nothing may be deleted while the units cannot be attributed, held %v", ids)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("no removal may go out: %v", got)
	}
}

// Review finding (high), the failed-grant half: a give the module refused
// records nothing, even when a foreign copy of the same item arrived during
// it. The old code wrote that copy as a grant before returning the error.
func TestRefusedGiveRecordsNothingEvenWhenACopyArrives(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.lootDuringAdd = true
	bags.refuseAdd = true
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err == nil {
		t.Fatal("a refused give must fail")
	}
	if got := readGrants(t, prov.GrantPath); len(got) != 0 {
		t.Fatalf("a refused give may record nothing: %+v", got)
	}
	foreign := bagGUIDs(bags, 1708)
	if ev, ok := prov.ClearGiven(context.Background(), "Bheal"); !ok || !strings.Contains(ev, "no items to clear") {
		t.Fatalf("nothing recorded, nothing to clear: ok=%v %q", ok, ev)
	}
	if ids := bagGUIDs(bags, 1708); len(ids) != 1 || ids[0] != foreign[0] {
		t.Fatalf("the foreign copy must stay, held %v", ids)
	}
}

// A give whose answer names no created instance (a module without the
// created= record) applied the copy and cannot record it: the copy is on the
// hire and no grant names its GUID, so no clear can ever prove it removed.
// That stops the trial AND the sweep (an *UnrecordedGrant), and the pending
// record written before the send stays: the next run gives nothing more into
// those bags and SKIPs with the record named.
func TestGiveWithoutACreatedRecordStopsTheTrial(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.noCreated = true
	_, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20)
	if _, ok := asUnrecordedGrant(err); !ok {
		t.Fatalf("a give with no created= record is an unrecorded grant, got %v", err)
	}
	got := readGrants(t, prov.GrantPath)
	if len(got) != 1 || !got[0].Pending {
		t.Fatalf("no grant may be written, and the pending record must stay: %+v", got)
	}
	if got := bags.count(1708); got != 20 {
		t.Fatalf("the unrecorded copy stays where it is, bags=%d", got)
	}
	spec := BotSpec{Class: "priest", Level: 40, Items: []TrialItem{{Name: "Sweet Nectar", Count: 20}}}
	row, gerr := prov.ensureBotGear(context.Background(), spec, "Bheal")
	if gerr != nil {
		t.Fatalf("the pending record blocks the next give as a SKIP, not a provisioning stop: %v", gerr)
	}
	if row == nil || rowOK(row) || skippedIn(rowEvidence(row)) != "bot_items" {
		t.Fatalf("the row must be SKIPPED needs=bot_items: %v", row)
	}
	if !strings.Contains(rowEvidence(row), "unresolved pending grant") {
		t.Fatalf("the SKIP must name the pending record: %q", rowEvidence(row))
	}
}

// A killed run's grants (a file) are cleared by the next run.
func TestNextRunClearsAKilledRunsGrants(t *testing.T) {
	first, s, bags := bagProv(t)
	if _, err := first.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	next := levelProv(s)
	next.Server, next.GrantPath = "test2", first.GrantPath
	if got := readGrants(t, next.GrantPath); len(got) != 1 {
		t.Fatalf("the killed run's grant must be on disk: %+v", got)
	}
	if _, ok := next.ClearGiven(context.Background(), "Bheal"); !ok || bags.count(1708) != 0 {
		t.Fatalf("the next run must clear the killed run's copies (bags=%d)", bags.count(1708))
	}
}

// Rule 4: a hire that logged in and then failed its party identity check is
// still in the teardown list, keyed by its character, and is released.
func TestHireThatFailedPartyVerificationIsStillReleased(t *testing.T) {
	prov, s, _ := bagProv(t)
	// The login succeeded; the party roster never names the hire, so its
	// party guid is empty and the setup row fails. Its unit row still names
	// it, which is the server identity the session record carries.
	s.fake.units = []map[string]any{{"guid": gExtra, "name": "Bx", "type": "player",
		"level": 40, "health": 1500, "max_health": 1500, "auras": []any{}}}
	s.scriptTB(".tb login", "TortoiseBots: Bx is logging in.")
	rep := &Repeat{Client: s.runner.client, Ledger: NewLedger(""), TrialID: "t"}
	r := &Runner{Client: s.runner.client, Ledger: NewLedger(""), Server: "test2"}
	r.tbRunner = s.runner
	prov.Client, prov.TB, prov.Ledger = s.runner.client, tbcmd.NewClient(s.runner), r.Ledger
	prov.Pool = map[string][]string{"priest": {"Bx"}}
	prov.OnExtra = func(name string) { rep.noteHire(name, "") }
	prov.OnHireGUID = func(name, guid string) { rep.noteHire(name, guid) }
	trial := map[string]any{"extra_bots": []any{map[string]any{
		"class": "priest", "role": "healer", "level": float64(40)}}}
	s.scriptParty("Atank") // the hire is never in the roster
	var sent []string
	outer := s.tbFn
	s.tbFn = func(line string) []string {
		sent = append(sent, line)
		if strings.HasPrefix(line, ".tb logout") {
			return []string{"TortoiseBots: Bx is logging out."}
		}
		return outer(line)
	}
	_, rows, err := prov.ProvisionExtras(context.Background(), trial, map[string]any{"player": "0x0000000000000001"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	failed := false
	for _, row := range rows {
		if strOf(row["id"]) == "extra_bots_present" && !rowOK(row) {
			failed = true
		}
	}
	if !failed {
		t.Fatalf("the fake must fail the hire's party identity: %v", rows)
	}
	if names := acquiredHires(rep); len(names) != 1 || !strings.EqualFold(names[0].name, "Bx") {
		t.Fatalf("the failed hire must stay in the teardown list: %+v", names)
	}
	proveHireSessions(t, s, rep, "test2", "Acmd", "Bx")
	_ = r.trialTeardown(context.Background(), rep, "t")
	loggedOut := false
	for _, l := range sent {
		if strings.HasPrefix(l, ".tb logout Bx") {
			loggedOut = true
		}
	}
	if !loggedOut {
		t.Fatalf("the failed hire must still be logged out: %v", sent)
	}
}

// unrecordedGrantSetup is a setup whose give cannot be recorded: the sweep
// must stop on it, because every later trial would give into bags no clear can
// certify.
type unrecordedGrantSetup struct{}

func (unrecordedGrantSetup) Run(context.Context, *Repeat) (map[string]any, error) {
	return nil, &UnrecordedGrant{Item: 1708, Character: "Bheal",
		Why: "the additem answer named no created item instance list, so no copy's GUID is known"}
}

// A trial that stops on an unrecorded grant stops the sweep: the trials after
// it are not run, so the sweep never reads as complete.
func TestRunSweepStopsOnAnUnrecordedGrant(t *testing.T) {
	fake := sweepFakeServe(t)
	base := t.TempDir()
	var plan []SweepTrial
	for _, id := range []string{"sw-1", "sw-2", "sw-3"} {
		if err := writeTrialFile(filepath.Join(base, id), sweepTrialDoc(id, ">= 0")); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, SweepTrial{ID: id, Arg: trialFilePath(filepath.Join(base, id), id)})
	}
	rows := RunSweep(context.Background(), base, plan, 1, func(dir string) *Runner {
		r := sweepFakeRunner(t, fake, dir)
		if strings.HasSuffix(dir, "sw-2") {
			r.Setup = unrecordedGrantSetup{}
		}
		return r
	}, nil)
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want one per planned trial", len(rows))
	}
	if rows[0].Verdict != "PASS" || rows[1].Verdict != "INVALID" {
		t.Fatalf("the unrecorded grant must make its trial INVALID: %+v", rows)
	}
	if rows[2].Verdict != "SKIPPED" || !strings.Contains(rows[2].Reason, "sweep stopped (an item grant of sw-2") {
		t.Fatalf("the sweep must stop after an unrecorded grant: %+v", rows[2])
	}
	if SweepExit(rows, 3) == 0 {
		t.Fatal("a stopped sweep exits 0")
	}
}

// A give the server applies is only the trial's to take back when one record per
// created instance is on disk. The journal is proved writable before the give,
// so a run whose state dir cannot hold a record stops with NOTHING given: before
// this fix it sent `.tb additem`, the server created the copies, and only then
// did the failed write leave GUIDs no clear could ever name.
func TestGiveStopsBeforeTheServerWhenTheJournalCannotBeWritten(t *testing.T) {
	s, _ := newSetupFake(t)
	prov := levelProv(s)
	prov.Server = "test2"
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The journal's parent is a regular file: no record can be written there.
	prov.GrantPath = filepath.Join(blocker, "grants.json")
	var mu sync.Mutex
	var sent []string
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		if inner != nil {
			return inner(line)
		}
		return nil
	}
	_, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 1)
	if err == nil || !strings.Contains(err.Error(), "grant journal cannot be written") {
		t.Fatalf("a give with no writable journal must stop before the server: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb additem") {
			t.Fatalf("the server must not be asked for an item whose GUIDs cannot be recorded: %v", sent)
		}
	}
}

// benchGrants marks a provisioner's character as a bench character (a slots
// file character) with a fresh run baseline.
func benchGrants(prov *Provisioner, character string) {
	prov.Baseline = NewRunBaseline()
	prov.OnBench = func(name string) bool { return strings.EqualFold(name, character) }
}

// A bench character's used consumables return to the run baseline: 20 given on
// 0, 11 used, 9 removed. The exact-count rule refused this stack and blocked
// every later setup.
func TestClearResetsAUsedConsumableToTheRunBaseline(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	bags.consume(1708, 11)
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("a used consumable must reset to the run baseline: %q", ev)
	}
	if got := bags.count(1708); got != 0 {
		t.Fatalf("the 9 units left above the baseline must be gone, bags=%d", got)
	}
	if !strings.Contains(ev, "removed 9 unit(s) above it") {
		t.Fatalf("the evidence must name the 9 units above the baseline: %q", ev)
	}
}

// A bench character that already carries the item keeps its run baseline: the
// give goes on top of the count read before the run's first give, and the clear
// removes only what is above it. The zero-baseline refusal was the live
// "leftover trial items not cleared" block.
func TestClearKeepsANonzeroRunBaseline(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	bags.set(1708, 5)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatalf("a give over the run baseline must go: %v", err)
	}
	if got := bags.count(1708); got != 25 {
		t.Fatalf("the give must land on top of the baseline, bags=%d", got)
	}
	bags.consume(1708, 11)
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("the clear must reset to the baseline: %q", ev)
	}
	if got := bags.count(1708); got != 5 {
		t.Fatalf("the baseline must stay, bags=%d want 5", got)
	}
}

// A kit piece the give created and the module put on is one instance worn in
// its slot: `.tb additem` equips it, and no `.tb equip ... replace` may add a
// second, unrecorded copy. The bench clear takes the recorded worn instance
// off by its GUID and removes its one unit, so the item id returns to the run
// baseline (0).
func TestClearResetsADoubleKitPieceToTheRunBaseline(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	bags.itemSlot[9420] = 0
	if _, err := prov.giveItem(context.Background(), "Bheal", "Adventurer's Pith Helmet", 9420, 1); err != nil {
		t.Fatal(err)
	}
	if got := bags.wornAt(0); got != 9420 {
		t.Fatalf("the give's piece must be worn, slot0=%d", got)
	}
	if got := bags.count(9420); got != 0 {
		t.Fatalf("a worn give must not stack a bag copy, bags=%d", got)
	}
	if got := bags.seen(".tb equip"); len(got) != 0 {
		t.Fatalf("no equip may create a second copy: %v", got)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("a worn kit piece must reset to the run baseline: %q", ev)
	}
	if got := bags.wornAt(0); got != 0 {
		t.Fatalf("the worn piece must be off the body, slot0=%d", got)
	}
	if ids := bagGUIDs(bags, 9420); len(ids) != 0 {
		t.Fatalf("the recorded instance must be gone: %v", ids)
	}
}

// The bench reset touches only the item ids the run gave: another item the
// character carries is left alone.
func TestClearResetsOnlyTheItemIDsThisRunGave(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	bags.set(9420, 1) // carried before, never given
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	bags.consume(1708, 11)
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("the given item id must reset: %q", ev)
	}
	if got := bags.count(9420); got != 1 {
		t.Fatalf("an item id the run did not give must be untouched, bags=%d", got)
	}
	if got := bags.count(1708); got != 0 {
		t.Fatalf("the given item id must reset, bags=%d", got)
	}
	for _, line := range bags.seen(".tb removeitem") {
		if strings.Contains(line, " 9420") {
			t.Fatalf("no removal may name an item id the run did not give: %v", line)
		}
	}
}

// A character outside the slots file keeps the exact-count rule: a used stack
// no longer proves every unit is the bench's, so it is left in place.
func TestClearLeavesANonBenchCharacterToTheExactCountRule(t *testing.T) {
	prov, _, bags := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	bags.consume(1708, 11)
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok || !strings.Contains(ev, "the count no longer proves every unit is the bench's") {
		t.Fatalf("a non-slot character must keep the exact-count rule: ok=%v %q", ok, ev)
	}
	if got := bags.count(1708); got != 9 {
		t.Fatalf("the stack must be left in place, bags=%d", got)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("no removal may go out for a non-slot character: %v", got)
	}
}

// A kit piece whose recorded instance the module no longer holds (a replace
// destroyed it) must not block the run-baseline reset: there is nothing to
// unequip, and the count still goes back to the baseline.
func TestClearResetsAnItemWhoseRecordedInstanceIsGone(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	if _, err := prov.giveItem(context.Background(), "Bheal", "Adventurer's Pith Helmet", 9420, 1); err != nil {
		t.Fatal(err)
	}
	bags.set(9420, 2) // the given instance is gone; two other copies are carried
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("a gone recorded instance must not block the reset: %q", ev)
	}
	if got := bags.count(9420); got != 0 {
		t.Fatalf("the item id must reset, bags=%d", got)
	}
}

// seedEarlierGrant writes one give's record as an earlier run left it: no run
// stamp, so no run of this process can call it its own.
func seedEarlierGrant(t *testing.T, path string, rec map[string]any) {
	t.Helper()
	list := []any{}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatalf("the seeded journal is not a JSON list: %v", err)
		}
	}
	list = append(list, rec)
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A killed run's leftovers are cleared at the next run's start, before its
// first give: the strict rule removes exactly the units the earlier give
// proves (baseline + units now), and those records are retired. The give then
// lands on the cleaned bags, never on top of the earlier run's stack.
func TestBenchStartClearsALeftoverGiveFromAnEarlierRun(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Run = "run-b"
	bags.set(1708, 20)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "1",
		"units": 20, "baseline": 0, "grant": 7001})
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatalf("the give must start on bags the earlier run's units were cleared from: %v", err)
	}
	if got := bags.count(1708); got != 20 {
		t.Fatalf("the earlier run's 20 units must be gone before the give: bags=%d want the give's 20", got)
	}
	left := readGrants(t, prov.GrantPath)
	if len(left) != 1 || left[0].Units != 20 {
		t.Fatalf("only this give's record may stay: %+v", left)
	}
}

// A bench character is bench property. An earlier run's give whose units the
// exact-count rule can no longer prove (the hire used part of the stack) is
// still the bench's own item: the run start resets the item id to the baseline
// the earlier give recorded, retires the record, and the new give lands on the
// clean baseline. The AFTER-8 sweep's 20 healer trials stopped here.
func TestBenchStartResetsAnEarlierGivesUsedStack(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Run = "run-b"
	bags.set(1708, 18) // the earlier give put 20 there; two were drunk since
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "1",
		"units": 20, "baseline": 0, "grant": 7002})
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatalf("a used stack the bench gave must be reset, not stop the give: %v", err)
	}
	if got := bags.count(1708); got != 20 {
		t.Fatalf("the earlier 18 units must be cleared before this give's 20 land, bags=%d", got)
	}
	left := readGrants(t, prov.GrantPath)
	if len(left) != 1 || left[0].Units != 20 || left[0].Run != "run-b" {
		t.Fatalf("only this run's give may stay recorded: %+v", left)
	}
}

// The same rule covers an earlier give whose answer was lost: the pending
// record names the item, and on a bench character every unit above the
// baseline the pending record carries is the bench's own. It is removed by
// id, the pending record is retired, and the new give goes out.
func TestBenchStartResetsAnEarlierPendingGiveItCanClear(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Run = "run-b"
	bags.set(1708, 5)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708,
		"units": 5, "baseline": 0, "grant": 7002, "pending": true})
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatalf("the pending give's units must be reset, not stop the give: %v", err)
	}
	if got := bags.count(1708); got != 20 {
		t.Fatalf("the pending give's 5 units must be gone before the give's 20 land, bags=%d", got)
	}
	pending, perr := prov.grants().pendingFor("test2", "Bheal")
	if perr != nil {
		t.Fatal(perr)
	}
	if len(pending) != 0 {
		t.Fatalf("the cleared pending record must be retired: %+v", pending)
	}
}

// Not everything is provable: a legacy record with no unit count names no
// number the bench could act on, so nothing is removed, nothing is given, and
// the trial SKIPs — items the bench cannot prove it gave stay untouched.
func TestBenchStartStopsOnALegacyRecordWithNoUnits(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Run = "run-b"
	bags.set(1708, 5)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "1", "grant": 7003})
	_, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20)
	if err == nil || !strings.Contains(err.Error(), "polluted baseline: Bheal item 1708") {
		t.Fatalf("a record that names no units must stop the give: %v", err)
	}
	if got := bags.seen(".tb additem"); len(got) != 0 {
		t.Fatalf("nothing may be given over an unproven record: %v", got)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("nothing may be removed on a record that names no units: %v", got)
	}
	if got := bags.count(1708); got != 5 {
		t.Fatalf("an unproven baseline is read, never taken: bags=%d want 5", got)
	}
	left := readGrants(t, prov.GrantPath)
	if len(left) != 1 {
		t.Fatalf("the unproven record must stay for a human: %+v", left)
	}
	row, gerr := prov.ensureBotGear(context.Background(), BotSpec{Class: "priest",
		Items: []TrialItem{{Name: "Sweet Nectar", Count: 20}}}, "Bheal")
	if gerr != nil {
		t.Fatalf("a polluted baseline is a SKIP, not a stop of the sweep: %v", gerr)
	}
	if row == nil || skippedIn(rowEvidence(row)) != "bot_items" {
		t.Fatalf("the trial that needs the character must SKIP needs=bot_items: %v", row)
	}
}

// The run baseline is one read per character at the run's start, not a read at
// each item id's first give: units of an item that arrive between trials do
// not become the bench's baseline.
func TestBenchBaselineIsTakenAtRunStartNotAtEachGivesFirst(t *testing.T) {
	prov, s, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	// The run start reads every id the trial will give, before its first give.
	if err := prov.benchStart(context.Background(), "Bheal", []uint32{9420, 1708}); err != nil {
		t.Fatal(err)
	}
	if _, err := prov.giveItem(context.Background(), "Bheal", "Adventurer's Pith Helmet", 9420, 1); err != nil {
		t.Fatal(err)
	}
	bags.loot(1708, 3) // a loot of an item whose first give comes later
	next := levelProv(s)
	next.Server, next.GrantPath = prov.Server, prov.GrantPath
	next.Baseline, next.OnBench = prov.Baseline, prov.OnBench
	if _, err := next.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	if got := bags.count(1708); got != 23 {
		t.Fatalf("the give must land on the looted units, bags=%d", got)
	}
	ev, ok := next.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("the run baseline must reset the given id: %q", ev)
	}
	if got := bags.count(1708); got != 0 {
		t.Fatalf("the looted 3 units are not the bench's baseline: bags=%d want 0", got)
	}
}

// The clear of this run never retires an earlier run's record: settleItem acts
// only on the grants and pending records this run wrote.
func TestSettleItemKeepsAnEarlierRunsRecords(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "99",
		"units": 5, "baseline": 0, "grant": 7003, "run": "earlier-run"})
	if _, ok := prov.ClearGiven(context.Background(), "Bheal"); !ok {
		t.Fatalf("this run's give must clear")
	}
	if got := bags.count(1708); got != 0 {
		t.Fatalf("this run's 20 units must be gone, bags=%d", got)
	}
	left := readGrants(t, prov.GrantPath)
	if len(left) != 1 {
		t.Fatalf("the earlier run's record must stay and this run's must retire: %+v", left)
	}
	raw, err := os.ReadFile(prov.GrantPath)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || strOf(rows[0]["run"]) != "earlier-run" {
		t.Fatalf("the earlier run's record must stay and this run's must retire: %s", raw)
	}
}

// The give's own instance is the worn one when the module's `.tb additem`
// equipped it: wearKit proves that with the server's gear read and sends no
// `.tb equip`, which would store and swap in an unrecorded second copy.
func TestWearKitKeepsThePieceTheGivePutOn(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.itemSlot[9420] = 0
	kit := []botKitItem{{Entry: 9420, Name: "Adventurer's Pith Helmet", Slot: "head"}}
	row, err := prov.wearKit(context.Background(), BotSpec{Class: "priest", Gear: "blue", Level: 40}, "Bheal", kit)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || !rowOK(row) {
		t.Fatalf("a piece the give put on must pass the kit row: %v", row)
	}
	if got := bags.seen(".tb equip"); len(got) != 0 {
		t.Fatalf("no equip may create a second copy: %v", got)
	}
	if got := bags.wornAt(0); got != 9420 {
		t.Fatalf("the give's instance must stay worn, slot0=%d", got)
	}
	if got := bags.count(9420); got != 0 {
		t.Fatalf("a worn give must not leave a bag copy, bags=%d", got)
	}
}
