package live

// issue302_test.go: the bench-round-3 fixes on the live item path.
//
// A kit piece the give stored in the bags (its slot was taken) is worn by
// that very instance; the piece it displaced is recorded and put back at the
// teardown before the run baseline removes the bench's units. A character the
// slots file names in its bot pool is bench property, so a partly used stack
// is reset instead of refused. A finished fight's verdict survives a failed
// teardown, and the failure blocks only the character it left dirty.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/slots"
)

// itemGUID is the fake model's instance GUID low part of the first copy of
// item (worn or bagged).
func itemGUID(t *testing.T, b *bagModel, item uint32) string {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if it.item == item {
			return it.guid
		}
	}
	t.Fatalf("the fake holds no instance of item %d", item)
	return ""
}

// lineAt is the index of the first recorded line with prefix, or -1.
func lineAt(b *bagModel, prefix string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, l := range b.lines {
		if strings.HasPrefix(l, prefix) {
			return i
		}
	}
	return -1
}

// Item 1: a give whose slot is taken leaves its copy in the bags; the kit
// wears exactly that instance with `.tb equip <bot> guid <guid>` and records
// the bot's own displaced piece, never a `.tb equip ... replace` (which would
// create a second copy no grant names).
func TestWearKitEquipsTheGivesCopyWhenTheSlotIsTaken(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.itemSlot[9420] = 0
	bags.setWorn(0, 5555)
	own := itemGUID(t, bags, 5555)
	kit := []botKitItem{{Entry: 9420, Name: "Adventurer's Pith Helmet", Slot: "head"}}
	row, err := prov.wearKit(context.Background(), BotSpec{Class: "priest", Gear: "blue", Level: 40}, "Bheal", kit)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || !rowOK(row) {
		t.Fatalf("a piece the module can wear by instance must pass the kit row: %v", row)
	}
	if got := bags.seen(".tb equip Bheal guid"); len(got) != 1 {
		t.Fatalf("the give's own instance must be worn by guid: %v", bags.seen(".tb equip"))
	}
	if strings.Contains(strings.Join(bags.seen(".tb equip"), " "), "replace") {
		t.Fatalf("a `.tb equip ... replace` creates a copy no grant names: %v", bags.seen(".tb equip"))
	}
	if got := bags.wornAt(0); got != 9420 {
		t.Fatalf("the give's copy must be worn, slot0=%d", got)
	}
	grants, gerr := prov.grants().forCharacter("test2", "Bheal")
	if gerr != nil {
		t.Fatal(gerr)
	}
	if len(grants) != 1 || !grants[0].Worn {
		t.Fatalf("the worn copy must be recorded as worn: %+v", grants)
	}
	if grants[0].GUID != itemGUID(t, bags, 9420) || grants[0].Displaced != own {
		t.Fatalf("the record must name the worn instance and the displaced piece: %+v (own %s)", grants[0], own)
	}
}

// Item 2: the teardown takes the bench's worn copy off by its recorded
// instance, re-equips the recorded displaced piece, and only then resets the
// run baseline (which removes the bench's units and never the bot's own
// piece).
func TestTeardownRestoresTheDisplacedPieceBeforeTheBaselineReset(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.OnBench = func(name string) bool { return strings.EqualFold(name, "Bheal") }
	prov.Baseline = NewRunBaseline()
	prov.Baseline.Prime("Bheal", map[uint32]int{9420: 0})
	bags.itemSlot[9420] = 0
	bags.setWorn(0, 5555)
	own := itemGUID(t, bags, 5555)
	kit := []botKitItem{{Entry: 9420, Name: "Adventurer's Pith Helmet", Slot: "head"}}
	row, err := prov.wearKit(context.Background(), BotSpec{Class: "priest", Gear: "blue", Level: 40}, "Bheal", kit)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || !rowOK(row) {
		t.Fatalf("setup must wear the kit: %v", row)
	}
	bench := itemGUID(t, bags, 9420)
	if got := bags.wornAt(0); got != 9420 {
		t.Fatalf("the bench's copy must be worn before the teardown, slot0=%d", got)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("the teardown must restore the bench character: %s", ev)
	}
	if got := bags.wornAt(0); got != 5555 {
		t.Fatalf("the bot's own displaced piece must be worn again, slot0=%d (%s)", got, ev)
	}
	if got := bags.count(9420); got != 0 {
		t.Fatalf("the bench's kit copy must be gone, bags=%d (%s)", got, ev)
	}
	if got := bags.count(5555); got != 0 {
		t.Fatalf("the bot's own piece must be worn, not duplicated in the bags: bags=%d (%s)", got, ev)
	}
	if pos := lineAt(bags, ".tb equip Bheal guid "+own); pos < 0 {
		t.Fatalf("the displaced piece must be re-equipped by its instance: %v", bags.seen(".tb equip"))
	} else if rm := lineAt(bags, ".tb removeitem Bheal guid "+bench); rm < 0 || rm > pos {
		t.Fatalf("the bench's copy must be destroyed by its instance before the displaced piece goes back: %v", bags.lines)
	}
	if pos := lineAt(bags, ".tb removeitem Bheal guid "+bench); pos < 0 {
		t.Fatalf("the bench's worn copy must be destroyed by its instance: %v", bags.seen(".tb removeitem"))
	}
}

// Item 3a: the hire pool's characters live in the slots file's bot_pool
// block; they are bench-owned accounts, not another player's characters.
func TestBenchCharactersNamesTheBotPool(t *testing.T) {
	sf := &SlotsFile{
		Servers: []slots.Server{{Name: "test2", Slots: []slots.Slot{{ID: "1", Character: "Atank"}}}},
		Forever: map[string]ServerExt{"test2": {Player: "Atank", BotPool: map[string][]string{
			"priest": {"Bheal"}, "warrior": {"Bnwar", "Bntank"},
		}}},
	}
	got := sf.BenchCharacters("test2")
	for _, want := range []string{"atank", "bheal", "bnwar", "bntank"} {
		if !got[want] {
			t.Fatalf("a character the slots file names must be on the bench: %q not in %v", want, got)
		}
	}
}

// Item 3b: the live case (a pool hire given 20, carried 19). The pool bot is
// bench property, so the teardown resets the used stack to its run baseline
// instead of refusing it on a count that no longer equals the give.
func TestUsedConsumableOnAPoolBotResetsToTheRunBaseline(t *testing.T) {
	prov, _, bags := bagProv(t)
	sf := &SlotsFile{
		Servers: []slots.Server{{Name: "test2", Slots: []slots.Slot{{ID: "1", Character: "Atank"}}}},
		Forever: map[string]ServerExt{"test2": {Player: "Atank", BotPool: map[string][]string{"priest": {"Bheal"}}}},
	}
	bench := sf.BenchCharacters("test2")
	prov.OnBench = func(name string) bool { return bench[strings.ToLower(strings.TrimSpace(name))] }
	prov.Baseline = NewRunBaseline()
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	bags.consume(1708, 1)
	if got := bags.count(1708); got != 19 {
		t.Fatalf("the hire must have used one unit, bags=%d", got)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("a partly used stack on a bench character must reset, got %q", ev)
	}
	if got := bags.count(1708); got != 0 {
		t.Fatalf("the used stack must be back at its run baseline, bags=%d (%s)", got, ev)
	}
}

// Item 4b: a character an earlier teardown left dirty gets no give and SKIPs
// with the reason; another character is provisioned as usual.
func TestABlockedCharacterIsSkippedAndAnotherStillRuns(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.Blocked = NewBlockedCharacters()
	prov.Blocked.Block("Bheal", "items not cleared: item 9420: unequip refused")
	spec := BotSpec{Items: []TrialItem{{Name: "Sweet Nectar", Count: 1}}}
	_, err := prov.ensureBotGear(context.Background(), spec, "Bheal")
	if needs, ok := IsSkipped(err); !ok || needs != "bot_items" {
		t.Fatalf("a blocked character must SKIP needs=bot_items, got %v", err)
	} else if !strings.Contains(err.Error(), "blocked by an earlier trial's teardown") {
		t.Fatalf("the block must name its reason: %v", err)
	}
	if got := bags.count(1708); got != 0 {
		t.Fatalf("nothing may be given on a blocked character, bags=%d", got)
	}
	row, err := prov.ensureBotGear(context.Background(), spec, "Cmage")
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || !rowOK(row) {
		t.Fatalf("another character must still be provisioned: %v", row)
	}
	if got := bags.count(1708); got != 1 {
		t.Fatalf("the other character must get its item, bags=%d", got)
	}
}

// teardownFailSetup is a live setup that finishes (setup ok, no situation) and
// leaves one hire with a grant the module then refuses to remove: the trial is
// scored, its teardown fails.
type teardownFailSetup struct{}

func (teardownFailSetup) Run(ctx context.Context, r *Repeat) (map[string]any, error) {
	path := filepath.Join(r.Dir, "grants.json")
	r.GrantPath = path
	r.noteHire("Bheal", "0x0000000000000002")
	grants := []ItemGrant{{Server: r.Server, Character: "Bheal", Item: 1708, GUID: "1",
		Units: 1, Baseline: 0, Run: r.Run, Trial: r.TrialID, Repeat: r.Index}}
	raw, _ := json.Marshal(grants)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "bot_name": "Bheal", "extra_names": []any{},
		"guids": map[string]any{"player": "", "bot": "0x0000000000000002", "pet": nil,
			"mobs": []any{}, "marked": nil},
		"checks": []any{}}, nil
}

// Item 4a: a trial whose fight finished and scored keeps its verdict when its
// teardown then fails; the teardown names Bheal (its items were not cleared),
// so the sweep stops instead of starting the next trial while that journal is
// unrestored (smoke 6, 2026-12-04).
func TestRunSweepKeepsAScoredVerdictWhenTheTeardownFails(t *testing.T) {
	s, f := newSetupFake(t)
	f.status = map[string]any{"state": "in_world", "guid": ""}
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb itemscan Bheal 1708"):
			return []string{"itemscan-begin #T",
				"itemscan bot=Bheal item=1708 exists=yes name=Item class=0:5 inv=1 req=0 quality=1 ilvl=5 canequip=no why= #T",
				"itemscan-end bot=Bheal count=1 records=1 exist=1 canequip=0 #T"}
		case strings.HasPrefix(line, ".tb removeitem Bheal guid"):
			return []string{"TortoiseBots: Bheal: the removal was refused."}
		case strings.HasPrefix(line, ".tb removeitem Bheal 1708"):
			return []string{"TortoiseBots: Bheal: the removal was refused."}
		case strings.HasPrefix(line, ".tb unequip Bheal guid"):
			return []string{"unequip-begin #T", "unequip bot=Bheal guid=1 item=1708 result=refused why=not-worn #T", "unequip-end bot=Bheal count=1 records=1 #T"}
		}
		return nil
	}
	base := t.TempDir()
	plan := []SweepTrial{}
	for _, id := range []string{"sw-td-1", "sw-td-2"} {
		if err := writeTrialFile(filepath.Join(base, id), sweepTrialDoc(id, ">= 0")); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, SweepTrial{ID: id, Arg: trialFilePath(filepath.Join(base, id), id)})
	}
	rows := RunSweep(context.Background(), base, plan, 1, func(dir string) *Runner {
		if strings.HasSuffix(dir, "sw-td-1") {
			r := &Runner{Out: dir, Server: "test2", Client: NewClient(f.rpc()),
				Ledger: NewLedger(filepath.Join(dir, "ledger.jsonl")), Setup: teardownFailSetup{},
				TeardownPoll: time.Millisecond, TeardownTimeout: 2 * time.Second, LogoutWait: 5 * time.Millisecond}
			r.tbRunner = s.runner
			return r
		}
		return sweepFakeRunner(t, f, dir)
	}, nil)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0].Verdict != "PASS" {
		t.Fatalf("a finished fight's verdict must survive its failed teardown: %+v", rows[0])
	}
	if rows[1].Verdict != "SKIPPED" || !strings.Contains(rows[1].Reason, "sweep stopped") || !strings.Contains(rows[1].Reason, "Bheal") {
		t.Fatalf("the dirty character must stop the next trial and be named: %+v", rows[1])
	}
	// The verdict is the fight's, but the unproven teardown must reach the
	// summary and the exit status: a consumer that reads only those must not
	// take a dirty slot for a clean PASS.
	if rows[0].Teardown == "" {
		t.Fatalf("the row must carry the teardown failure: %+v", rows[0])
	}
	if SweepExit(rows, len(plan)) == 0 {
		t.Fatal("a PASS whose teardown was not proven must not exit 0")
	}
	if md := SweepMarkdown(rows, nil); !strings.Contains(md, "| teardown |") ||
		!strings.Contains(md, "| not proven: teardown of") {
		t.Fatalf("sweep.md must show the teardown failure:\n%s", md)
	}
}

// Finding 1: the server moves the kit copy before `.tb equip guid` answers.
// A lost answer must not lose the hire's own piece: the restore record (slot
// and displaced instance) is written before the send, and a fresh gear read
// that shows the copy on the body proves the move (the answer is not the
// proof), so the kit row passes and the teardown resolves the record and puts
// the original back.
func TestLostEquipAnswerStillRestoresTheDisplacedPiece(t *testing.T) {
	prov, s, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Baseline.Prime("Bheal", map[uint32]int{9420: 0})
	bags.itemSlot[9420] = 0
	bags.setWorn(0, 5555)
	kit := []botKitItem{{Entry: 9420, Name: "Adventurer's Pith Helmet", Slot: "head"}}
	inner := s.runner.bot
	s.runner.bot = func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		res, err := inner(ctx, line, waitMS, maxLines)
		if strings.HasPrefix(line, ".tb equip Bheal guid") {
			// The server applied the move; its answer is lost.
			return BotResult{}, fmt.Errorf("timed out: the answer was lost")
		}
		return res, err
	}
	row, err := prov.wearKit(context.Background(), BotSpec{Class: "priest", Gear: "blue", Level: 40}, "Bheal", kit)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || !rowOK(row) {
		t.Fatalf("a lost answer whose move a fresh gear read proves is worn, not a failed kit: %v", row)
	}
	if got := bags.wornAt(0); got != 9420 {
		t.Fatalf("the fixture must model a move the server applied, slot0=%d", got)
	}
	grants, gerr := prov.grantsFor("Bheal").forCharacter("test2", "Bheal")
	if gerr != nil {
		t.Fatalf("journal: %v", gerr)
	}
	recorded := false
	for _, g := range grants {
		if g.Item == 9420 && g.Displaced != "" {
			recorded = true
		}
	}
	if !recorded {
		t.Fatalf("the move's displaced piece must be journaled even when the answer was lost: %+v", grants)
	}
	s.runner.bot = inner
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("the teardown must still restore the displaced piece: %q", ev)
	}
	if got := bags.wornAt(0); got != 5555 {
		t.Fatalf("the hire's own piece must be worn again, slot0=%d (%s)", got, ev)
	}
	if got := bags.count(9420); got != 0 {
		t.Fatalf("the bench's kit copy must be gone, bags=%d (%s)", got, ev)
	}
}

// Finding 2: a piece acquired during play replaced the bench's kit copy. The
// teardown must prove by a fresh gear read that the worn instance is the one
// this record put on; otherwise it touches nothing and reports.
func TestRestoreLeavesAnUnrelatedReplacementAlone(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Baseline.Prime("Bheal", map[uint32]int{9420: 0})
	bags.itemSlot[9420] = 0
	bags.setWorn(0, 5555)
	own := itemGUID(t, bags, 5555)
	kit := []botKitItem{{Entry: 9420, Name: "Adventurer's Pith Helmet", Slot: "head"}}
	row, err := prov.wearKit(context.Background(), BotSpec{Class: "priest", Gear: "blue", Level: 40}, "Bheal", kit)
	if err != nil || row == nil || !rowOK(row) {
		t.Fatalf("setup must wear the kit: %v %v", row, err)
	}
	benchCopy := itemGUID(t, bags, 9420)
	equipsOfOwn := len(bags.seen(".tb equip Bheal guid " + own))
	unequipsOfBench := len(bags.seen(".tb unequip Bheal guid " + benchCopy))
	bags.mu.Lock()
	replacement := bags.swapWornLocked(0)
	bags.mu.Unlock()
	if replacement == nil {
		t.Fatal("the fixture must put a replacement in the slot")
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok {
		t.Fatalf("a restore that cannot prove its own copy is worn must fail: %q", ev)
	}
	if got := bags.wornAt(0); got != replacement.item {
		t.Fatalf("the unrelated replacement must stay worn, slot0=%d (%s)", got, ev)
	}
	if got := len(bags.seen(".tb equip Bheal guid " + own)); got != equipsOfOwn {
		t.Fatalf("nothing may put the old piece back over the replacement: %v", bags.seen(".tb equip Bheal guid "+own))
	}
	if got := len(bags.seen(".tb unequip Bheal guid " + benchCopy)); got != unequipsOfBench {
		t.Fatalf("nothing may be unequipped on a gear read that does not show it worn: %v", bags.seen(".tb unequip Bheal guid "+benchCopy))
	}
}

// Finding 3: two repeats each wear their own kit copy over the one before.
// The teardown must undo the newest move first (C off, B on, B off, A on) and
// prove the hire's original piece worn again; oldest-first leaves A bagged.
func TestTwoRepeatsUndoTheKitInReverseOrder(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Baseline.Prime("Bheal", map[uint32]int{9420: 0})
	bags.itemSlot[9420] = 0
	bags.setWorn(0, 5555)
	kit := []botKitItem{{Entry: 9420, Name: "Adventurer's Pith Helmet", Slot: "head"}}
	for repeat := 1; repeat <= 2; repeat++ {
		prov.Repeat = repeat
		row, err := prov.wearKit(context.Background(), BotSpec{Class: "priest", Gear: "blue", Level: 40}, "Bheal", kit)
		if err != nil || row == nil || !rowOK(row) {
			t.Fatalf("repeat %d must wear its kit: %v %v", repeat, row, err)
		}
	}
	// The second repeat's copy is the one worn now; the first repeat's copy
	// sits in the bags, and the hire's own piece was pushed out by the first.
	if got := bags.wornAt(0); got != 9420 {
		t.Fatalf("the second repeat's kit copy must be worn, slot0=%d", got)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("the two-repeat undo must prove the original worn again: %q", ev)
	}
	if got := bags.wornAt(0); got != 5555 {
		t.Fatalf("the hire's own piece must be worn after the undo, slot0=%d (%s)", got, ev)
	}
	if got := bags.count(9420); got != 0 {
		t.Fatalf("both bench kit copies must be gone, bags=%d (%s)", got, ev)
	}
}

// Finding 4: an extra without items or gear never reached the block check.
// The selection itself is checked, before the login, and the trial SKIPs.
func TestBlockedGearlessExtraSkipsTheTrial(t *testing.T) {
	s, _ := newSetupFake(t)
	var sent []string
	s.tbFn = func(line string) []string {
		sent = append(sent, line)
		return nil
	}
	trial := map[string]any{
		"id":         "extras-blocked",
		"extra_bots": []any{map[string]any{"class": "hunter", "role": "dps"}},
	}
	rep := &Repeat{Trial: trial, TrialID: "extras-blocked", Client: s.runner.client,
		Ledger: NewLedger(""), Marks: NewMarks(t.TempDir() + "/marks.jsonl"),
		Blocked: NewBlockedCharacters()}
	rep.Blocked.Block("Dru", "items not cleared: unequip refused")
	rep.Guard = NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester})
	setup := &LiveSetup{Player: "Acmd", Pool: map[string][]string{"hunter": {"Dru"}},
		Timeout: time.Second, TBRunner: s.runner, Server: "test2",
		GrantPath: filepath.Join(t.TempDir(), "grants.json")}
	_, err := setup.Run(context.Background(), rep)
	if needs, ok := IsSkipped(err); !ok || needs != "extra_bots_present" {
		t.Fatalf("a blocked gearless extra must SKIP needs=extra_bots_present, got %v", err)
	}
	if !strings.Contains(err.Error(), "blocked by an earlier trial's teardown") {
		t.Fatalf("the skip must name the block: %v", err)
	}
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb login Dru") {
			t.Fatalf("a blocked extra must not be logged in: %v", sent)
		}
	}
}

// Finding 4: the main hire is checked on selection too, before the login.
func TestBlockedMainHireSkipsBeforeLogin(t *testing.T) {
	s, _ := newSetupFake(t)
	var sent []string
	s.tbFn = func(line string) []string {
		sent = append(sent, line)
		return nil
	}
	trial := map[string]any{"id": "main-blocked",
		"bot": map[string]any{"class": "priest", "role": "heal"}}
	rep := &Repeat{Trial: trial, TrialID: "main-blocked", Client: s.runner.client,
		Ledger: NewLedger(""), Marks: NewMarks(t.TempDir() + "/marks.jsonl"),
		Blocked: NewBlockedCharacters()}
	rep.Blocked.Block("Bheal", "player gear not restored")
	rep.Guard = NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester})
	setup := &LiveSetup{Player: "Acmd", Pool: map[string][]string{"priest": {"Bheal"}},
		Timeout: time.Second, TBRunner: s.runner, Server: "test2",
		GrantPath: filepath.Join(t.TempDir(), "grants.json")}
	_, err := setup.Run(context.Background(), rep)
	if needs, ok := IsSkipped(err); !ok || needs != "bot_present" {
		t.Fatalf("a blocked main hire must SKIP needs=bot_present, got %v", err)
	}
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb login Bheal") {
			t.Fatalf("a blocked main hire must not be logged in: %v", sent)
		}
	}
}

// kitRecord writes one grant record as an earlier run would have left it.
func kitRecord(t *testing.T, prov *Provisioner, record ItemGrant) {
	t.Helper()
	raw, err := json.Marshal([]ItemGrant{record})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prov.GrantPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// kitRecordOf returns the stored record of item on character.
func kitRecordOf(t *testing.T, prov *Provisioner, character string, item uint32) (ItemGrant, bool) {
	t.Helper()
	grants, err := prov.grants().forCharacter(prov.Server, character)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range grants {
		if g.Item == item {
			return g, true
		}
	}
	return ItemGrant{}, false
}

// A two-hander's restore moves two pieces: the main hand and the off hand.
// When the main-hand piece cannot be put back but the off-hand one can, the
// off-hand's success must not erase the main-hand record: that record is the
// only thing that still knows the hire's own piece is bagged.
func TestTwoHanderKeepsTheUnrestoredMainHandRecord(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	bags.itemSlot[9440] = 15
	bags.itemSlot[9441] = 16
	bags.setWorn(15, 9440)
	bags.set(9441, 1)
	twoGUID := itemGUID(t, bags, 9440)
	shieldGUID := itemGUID(t, bags, 9441)
	// The piece a replace destroyed: the module no longer holds it, so the
	// main-hand putBack is refused while the off-hand putBack lands.
	missingMain := "999999"
	kitRecord(t, prov, ItemGrant{Server: "test2", Character: "Bheal", Item: 9440, GUID: twoGUID,
		Units: 1, Baseline: 0, Worn: true, EquipSlot: 15 + 1,
		Displaced: missingMain, DisplacedOffhand: shieldGUID})
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok {
		t.Fatalf("a restore that cannot prove the main-hand piece worn must not pass: %q", ev)
	}
	if got := bags.wornAt(16); got != 9441 {
		t.Fatalf("the off-hand restore must still land, slot16=%d (%s)", got, ev)
	}
	rec, found := kitRecordOf(t, prov, "Bheal", 9440)
	if !found {
		t.Fatalf("the two-hander's record must stay: %s", ev)
	}
	if rec.Displaced != missingMain {
		t.Fatalf("the off-hand restore erased the un-restored main-hand record: %+v (%s)", rec, ev)
	}
	if rec.DisplacedOffhand != "" {
		t.Fatalf("the proven off-hand record must be cleared: %+v", rec)
	}
}

// Finding: a lost equip answer is resolved from a fresh gear read per piece.
// A piece the read still shows worn was never displaced (its record is
// cleared); a piece it does not show worn stays recorded and is restored.
// Neither outcome may decide the other piece's record.
func TestLostEquipAnswerResolvesEachDisplacedPieceOnItsOwn(t *testing.T) {
	t.Run("off-hand alone", func(t *testing.T) {
		prov, _, bags := bagProv(t)
		benchGrants(prov, "Bheal")
		bags.itemSlot[9440] = 15
		bags.itemSlot[9441] = 16
		bags.setWorn(15, 9442) // another weapon holds the main hand now
		bags.set(9441, 1)
		shieldGUID := itemGUID(t, bags, 9441)
		kitRecord(t, prov, ItemGrant{Server: "test2", Character: "Bheal", Item: 9440, GUID: "777777",
			Units: 1, Baseline: 0, Worn: true, EquipPending: true, EquipSlot: 15 + 1,
			DisplacedOffhand: shieldGUID})
		ev, ok := prov.ClearGiven(context.Background(), "Bheal")
		if !ok {
			t.Fatalf("the off-hand record must be restored on its own proof: %q", ev)
		}
		if got := bags.wornAt(16); got != 9441 {
			t.Fatalf("the off-hand piece must be back on, slot16=%d (%s)", got, ev)
		}
		if rec, found := kitRecordOf(t, prov, "Bheal", 9440); found && (rec.DisplacedOffhand != "" || rec.EquipPending) {
			t.Fatalf("the restored off-hand record must be settled: %+v", rec)
		}
	})

	t.Run("with a proven main-hand", func(t *testing.T) {
		prov, _, bags := bagProv(t)
		benchGrants(prov, "Bheal")
		bags.itemSlot[9441] = 16
		bags.setWorn(15, 5555) // the piece the lost send would have displaced is still worn
		bags.set(9441, 1)      // the off-hand piece was moved during play
		mainGUID := itemGUID(t, bags, 5555)
		shieldGUID := itemGUID(t, bags, 9441)
		kitRecord(t, prov, ItemGrant{Server: "test2", Character: "Bheal", Item: 9440, GUID: "777777",
			Units: 1, Baseline: 0, Worn: true, EquipPending: true, EquipSlot: 15 + 1,
			Displaced: mainGUID, DisplacedOffhand: shieldGUID})
		ev, ok := prov.ClearGiven(context.Background(), "Bheal")
		if !ok {
			t.Fatalf("the proven main-hand must not condemn the off-hand record: %q", ev)
		}
		if got := bags.wornAt(16); got != 9441 {
			t.Fatalf("the off-hand piece must be back on, slot16=%d (%s)", got, ev)
		}
		if got := bags.wornAt(15); got != 5555 {
			t.Fatalf("the proven main-hand piece must stay worn, slot15=%d (%s)", got, ev)
		}
		if rec, found := kitRecordOf(t, prov, "Bheal", 9440); found {
			if rec.Displaced != "" || rec.DisplacedOffhand != "" || rec.EquipPending {
				t.Fatalf("both pieces are proved, so the record must be settled: %+v", rec)
			}
		}
	})
}

// roleClearFailSetup finishes a trial with no hire and no player, so the only
// problem its teardown finds is the forced role it cannot clear: the teardown
// is unproven and names no character to block.
type roleClearFailSetup struct{}

func (roleClearFailSetup) Run(ctx context.Context, r *Repeat) (map[string]any, error) {
	return map[string]any{"ok": true, "bot_name": "", "extra_names": []any{},
		"guids":  map[string]any{"player": "", "bot": "", "pet": nil, "mobs": []any{}, "marked": nil},
		"checks": []any{}}, nil
}

// A score that fails must not hide the teardown the run left unproven: the
// row keeps the teardown result and the sweep stops when the teardown named
// no character, rather than start the next trial on a dirty slot.
func TestRunSweepReportsTheTeardownWhenTheScoreFails(t *testing.T) {
	s, f := newSetupFake(t)
	f.status = map[string]any{"state": "in_world", "guid": ""}
	base := t.TempDir()
	plan := []SweepTrial{}
	for _, id := range []string{"sw-sc-1", "sw-sc-2"} {
		if err := writeTrialFile(filepath.Join(base, id), sweepTrialDoc(id, ">= 0")); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, SweepTrial{ID: id, Arg: trialFilePath(filepath.Join(base, id), id)})
	}
	// The score of the first trial cannot read its snapshot. Its runner writes
	// its own trial elsewhere, so this dir keeps the RUN.json written here.
	scored := filepath.Join(base, "sw-sc-1")
	if err := os.MkdirAll(filepath.Join(scored, "sw-sc-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scored, "RUN.json"),
		[]byte(`{"trials":["sw-sc-1"],"trial_snapshots":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	rows := RunSweep(context.Background(), base, plan, 1, func(dir string) *Runner {
		if strings.HasSuffix(dir, "sw-sc-1") {
			r := &Runner{Out: elsewhere, Server: "test2", Client: NewClient(f.rpc()),
				Ledger: NewLedger(filepath.Join(elsewhere, "ledger.jsonl")), Setup: roleClearFailSetup{},
				TeardownPoll: time.Millisecond, TeardownTimeout: 2 * time.Second, LogoutWait: 5 * time.Millisecond}
			r.tbRunner = s.runner
			return r
		}
		return sweepFakeRunner(t, f, dir)
	}, nil)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0].Verdict != "INVALID" {
		t.Fatalf("a trial whose score failed is INVALID: %+v", rows[0])
	}
	if rows[0].Teardown == "" {
		t.Fatalf("a score failure must still report the unproven teardown: %+v", rows[0])
	}
	if got := SweepTeardowns(rows); got != 1 {
		t.Fatalf("the sweep must count the unproven teardown, got %d (%+v)", got, rows)
	}
	if rows[1].Verdict != "SKIPPED" || !strings.Contains(rows[1].Reason, "sweep stopped") {
		t.Fatalf("an unattributed dirty teardown must stop the sweep: %+v", rows[1])
	}
	if SweepExit(rows, len(plan)) == 0 {
		t.Fatal("a sweep with an unproven teardown must not exit 0")
	}
}

// errAfterGrantSetup provisions the hire and its grant exactly as the
// teardown-failing setup does, then ends the repeat with a plain error: the
// trial fails on its own and its teardown is also unproven (trialFailure's
// Cause path, not a scored trial whose teardown failed).
type errAfterGrantSetup struct{}

func (errAfterGrantSetup) Run(ctx context.Context, r *Repeat) (map[string]any, error) {
	if _, err := (teardownFailSetup{}).Run(ctx, r); err != nil {
		return nil, err
	}
	return nil, errors.New("the repeat aborted after its setup")
}

// A trial that fails on its own and whose teardown is also not proven is
// INVALID with the teardown in its row (the manual promises both), and the
// sweep stops: the teardown named Bheal, whose journal still owes items, so no
// later trial starts on the bench while that is owed (smoke 6, 2026-12-04).
func TestRunSweepReportsAFailedTrialsTeardownAndStops(t *testing.T) {
	s, f := newSetupFake(t)
	f.status = map[string]any{"state": "in_world", "guid": ""}
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb itemscan Bheal 1708"):
			return []string{"itemscan-begin #T",
				"itemscan bot=Bheal item=1708 exists=yes name=Item class=0:5 inv=1 req=0 quality=1 ilvl=5 canequip=no why= #T",
				"itemscan-end bot=Bheal count=1 records=1 exist=1 canequip=0 #T"}
		case strings.HasPrefix(line, ".tb removeitem Bheal guid"):
			return []string{"TortoiseBots: Bheal: the removal was refused."}
		case strings.HasPrefix(line, ".tb removeitem Bheal 1708"):
			return []string{"TortoiseBots: Bheal: the removal was refused."}
		}
		return nil
	}
	base := t.TempDir()
	plan := []SweepTrial{}
	for _, id := range []string{"sw-ft-1", "sw-ft-2"} {
		if err := writeTrialFile(filepath.Join(base, id), sweepTrialDoc(id, ">= 0")); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, SweepTrial{ID: id, Arg: trialFilePath(filepath.Join(base, id), id)})
	}
	rows := RunSweep(context.Background(), base, plan, 1, func(dir string) *Runner {
		if strings.HasSuffix(dir, "sw-ft-1") {
			r := &Runner{Out: dir, Server: "test2", Client: NewClient(f.rpc()),
				Ledger: NewLedger(filepath.Join(dir, "ledger.jsonl")), Setup: errAfterGrantSetup{},
				TeardownPoll: time.Millisecond, TeardownTimeout: 2 * time.Second, LogoutWait: 5 * time.Millisecond}
			r.tbRunner = s.runner
			return r
		}
		return sweepFakeRunner(t, f, dir)
	}, nil)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0].Verdict != "INVALID" {
		t.Fatalf("a trial that failed on its own is INVALID: %+v", rows[0])
	}
	if !strings.Contains(rows[0].Teardown, "not proven:") {
		t.Fatalf("the row must carry the unproven teardown: %+v", rows[0])
	}
	if got := SweepTeardowns(rows); got != 1 {
		t.Fatalf("the sweep must count the unproven teardown, got %d (%+v)", got, rows)
	}
	if rows[1].Verdict != "SKIPPED" || !strings.Contains(rows[1].Reason, "sweep stopped") || !strings.Contains(rows[1].Reason, "Bheal") {
		t.Fatalf("a teardown that named a character with an unrestored journal must stop the sweep and name it: %+v", rows[1])
	}
	if SweepExit(rows, len(plan)) == 0 {
		t.Fatal("a sweep with an unproven teardown must not exit 0")
	}
}
