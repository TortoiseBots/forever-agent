package live

// issue302_round6_fix1_test.go: bench round 6, the HIGH from the live sweep.
// A hire's own gear was pushed off by a kit give that the module itself
// equipped (tank-paladin-add-pickup: additem 9359 put Wirt's Third Leg in
// slot 15 over the hire's own two-hander 2361, additem 7921 put Heavy Mithril
// Pants in slot 6 over the hire's own 44), no journal record named the
// displaced copies, and the teardown only removed the bench's copies, so the
// hire ended with slots 15 and 6 empty and its own items in the backpack.
// Item 1: the give records what it displaced, and the teardown puts it back by
// its own instance.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

// addPickupKit models the round-6 paladin kit: the pieces the ledger gave in
// tank-paladin-add-pickup before the cloak's equip was refused.
func addPickupKit() []botKitItem {
	kit := botGearKit("paladin", "blue", 40)
	want := map[uint32]bool{9359: true, 7921: true, 7922: true, 7928: true, 7938: true}
	var out []botKitItem
	for _, item := range kit {
		if want[item.Entry] {
			out = append(out, item)
		}
	}
	return out
}

// The ledger replay: the hire wears its own two-hander and legs, the kit's
// give auto-equips over both (the module's item-push poll), and the teardown
// must end with the hire's own instances back in slots 15 and 6, not empty.
func TestAddPickupGivesRestoreTheHiresOwnGear(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.OnBench = func(name string) bool { return strings.EqualFold(name, "Bnpal") }
	prov.Baseline = NewRunBaseline()
	// The hire's own gear, as gear-pre-r6.txt: slot 3=45, 6=44, 7=43, 15=2361.
	bags.setWorn(3, 45)
	bags.setWorn(6, 44)
	bags.setWorn(7, 43)
	bags.setWorn(15, 2361)
	ownMain := itemGUID(t, bags, 2361)
	ownLegs := itemGUID(t, bags, 44)
	bags.twoHandWorn = true
	// The additem auto-equips over the worn piece (round-6 evidence), and the
	// kit's own slot for every piece is its equipment slot.
	bags.equipDisplaces = true
	kit := addPickupKit()
	if len(kit) == 0 {
		t.Fatal("the paladin blue kit names none of the round-6 pieces")
	}
	for _, item := range kit {
		bags.itemSlot[item.Entry] = kitSlotIndex(item.Slot)
	}
	row, err := prov.wearKit(context.Background(), BotSpec{Class: "paladin", Gear: "blue", Level: 40}, "Bnpal", kit)
	if err != nil {
		t.Fatalf("the kit must provision: %v", err)
	}
	if row == nil || !rowOK(row) {
		t.Fatalf("the kit must be worn by the give's own instances: %v", row)
	}
	if got := bags.wornAt(15); got != 9359 {
		t.Fatalf("the give's one-hander must be worn in slot 15, got %d", got)
	}
	if got := bags.wornAt(6); got != 7921 {
		t.Fatalf("the give's legs must be worn in slot 6, got %d", got)
	}
	// The journal named each displaced piece BEFORE the teardown read it: the
	// restore proves it from the record, not from a guess at the bags.
	grants, gerr := prov.grants().forCharacter("test2", "Bnpal")
	if gerr != nil {
		t.Fatal(gerr)
	}
	seen := map[uint32]string{}
	for _, g := range grants {
		if g.Item == 9359 || g.Item == 7921 {
			seen[g.Item] = g.Displaced
		}
	}
	if seen[9359] != ownMain {
		t.Fatalf("the give of 9359 must record the displaced own two-hander %s: %+v", ownMain, grants)
	}
	if seen[7921] != ownLegs {
		t.Fatalf("the give of 7921 must record the displaced own legs %s: %+v", ownLegs, grants)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bnpal")
	if !ok {
		t.Fatalf("the teardown must restore the hire's own gear: %s", ev)
	}
	if got := bags.wornAt(15); got != 2361 {
		t.Fatalf("the hire's own two-hander must be worn again in slot 15, got %d (%s)", got, ev)
	}
	if got := bags.wornGUIDAt(15); got != ownMain {
		t.Fatalf("the own two-hander must be back by the same instance %s, got %q", ownMain, got)
	}
	if got := bags.wornAt(6); got != 44 {
		t.Fatalf("the hire's own legs must be worn again in slot 6, got %d (%s)", got, ev)
	}
	if got := bags.wornGUIDAt(6); got != ownLegs {
		t.Fatalf("the own legs must be back by the same instance %s, got %q", ownLegs, got)
	}
	if got := bags.count(2361); got != 0 {
		t.Fatalf("the own two-hander must be worn, not left in the bags: bags=%d (%s)", got, ev)
	}
	if got := bags.count(44); got != 0 {
		t.Fatalf("the own legs must be worn, not left in the bags: bags=%d (%s)", got, ev)
	}
	if got := bags.count(9359); got != 0 {
		t.Fatalf("the bench's one-hander must be destroyed, bags=%d (%s)", got, ev)
	}
	if got := bags.count(7921); got != 0 {
		t.Fatalf("the bench's legs must be destroyed, bags=%d (%s)", got, ev)
	}
}

// The teardown ends by proving the character's own gear back against the
// pre-trial snapshot, not just against the journals: a piece the journals
// missed (here the restore record was cleared, as the round-6 journal had no
// displaced entry at all) is put back by its own instance from the bags.
func TestTrialGearSnapshotPutsBackAPieceTheJournalMissed(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.OnBench = func(name string) bool { return strings.EqualFold(name, "Bnpal") }
	prov.Baseline = NewRunBaseline()
	prov.GearBefore = map[string]map[int]tbcmd.GearSlot{}
	bags.setWorn(3, 45)
	bags.setWorn(15, 2361)
	own := itemGUID(t, bags, 2361)
	if row := prov.snapshotGearBeforeGive(context.Background(), "Bnpal"); row != nil {
		t.Fatalf("the pre-trial read must pass: %v", row)
	}
	before := prov.GearBefore["bnpal"]
	if len(before) != 2 || before[15].GUID != own {
		t.Fatalf("the snapshot must name slot 15's own instance %s: %+v", own, before)
	}
	// The module's give puts its copy over the own two-hander, and the
	// journal loses what it displaced (the round-6 record shape).
	bags.equipDisplaces = true
	bags.itemSlot[9359] = kitSlotIndex("main_hand")
	row, err := prov.wearKit(context.Background(), BotSpec{Class: "paladin", Gear: "blue", Level: 40}, "Bnpal",
		[]botKitItem{{Entry: 9359, Name: "Wirt's Third Leg", Slot: "main_hand"}})
	if err != nil || !rowOK(row) {
		t.Fatalf("the kit give must pass: %v %v", row, err)
	}
	kitGUID := bags.wornGUIDAt(15)
	if err := prov.grantsFor("Bnpal").markKit("test2", "Bnpal", 9359, kitGUID, true, 15, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := prov.grantsFor("Bnpal").clearGearBefore("test2", "Bnpal", 9359, kitGUID); err != nil {
		t.Fatal(err)
	}
	if ev, ok := prov.ClearGiven(context.Background(), "Bnpal"); !ok {
		t.Fatalf("the item clear must remove the bench's copy: %s", ev)
	}
	if got := bags.wornAt(15); got != 0 {
		t.Fatalf("without the journal record the slot stays empty (the round-6 state), got %d", got)
	}
	checked, ev := prov.restoreTrialGear(context.Background(), "Bnpal", before, true)
	if checked != gearRestored {
		t.Fatalf("the snapshot check must put the own two-hander back: %s", ev)
	}
	if got := bags.wornAt(15); got != 2361 {
		t.Fatalf("the own two-hander must be worn again, slot 15 holds %d (%s)", got, ev)
	}
	if got := bags.wornGUIDAt(15); got != own {
		t.Fatalf("the own two-hander must be back by the same instance %s, got %q", own, got)
	}
	if pos := lineAt(bags, ".tb equip Bnpal guid "+own); pos < 0 {
		t.Fatalf("the snapshot's instance must be equipped by its GUID: %v", bags.seen(".tb equip"))
	}
}

// The pending record written BEFORE the give carries the same pre-give worn
// slots: when the answer is lost (and the confirmed grant never exists), the
// journal still names the instance the give may have pushed out, so the record
// a human or the run start acts on is not empty.
func TestPendingGiveRecordKeepsThePreGiveGear(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.setWorn(15, 2361)
	own := itemGUID(t, bags, 2361)
	bags.equipDisplaces = true
	bags.itemSlot[9359] = kitSlotIndex("main_hand")
	bags.noCreated = true // the module answers the human line only
	// Not a slots-file character: a give whose answer names no instance is an
	// unrecorded grant and its pending record stays.
	_, err := prov.giveItem(context.Background(), "Bnpal", "Wirt's Third Leg", 9359, 1)
	if _, ok := asUnrecordedGrant(err); !ok {
		t.Fatalf("a give whose answer names no instance is an unrecorded grant: %v", err)
	}
	all := readGrants(t, prov.GrantPath)
	if len(all) != 1 || !all[0].Pending {
		t.Fatalf("the pending record must stay: %+v", all)
	}
	if got := all[0].GearBefore["15"]; got != own {
		t.Fatalf("the pending record must keep the pre-give instance of slot 15 (%s): %+v", own, all[0])
	}
}

// A give whose post-give gear read is lost still journals the worn slots read
// BEFORE it: a later run (a crash, a restart) finds the give's copy worn, takes
// it off and puts the character's own piece back by that record.
func TestJournaledGearBeforeRestoresAfterARestart(t *testing.T) {
	prov, s, bags := bagProv(t)
	prov.OnBench = func(string) bool { return true }
	prov.Baseline = NewRunBaseline()
	bags.setWorn(3, 45)
	bags.setWorn(15, 2361)
	own := itemGUID(t, bags, 2361)
	bags.equipDisplaces = true
	bags.itemSlot[9359] = kitSlotIndex("main_hand")
	if row := prov.snapshotGearBeforeGive(context.Background(), "Bnpal"); row != nil {
		t.Fatalf("the pre-trial read must pass: %v", row)
	}
	// The read right AFTER the give is lost (a transient module timeout).
	var mu sync.Mutex
	failGear := false
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(line, ".tb additem") {
			failGear = true
			return inner(line)
		}
		if strings.HasPrefix(line, ".tb gear") && failGear {
			failGear = false
			return []string{"error code=gateway cmd=gear msg=timeout #T"}
		}
		return inner(line)
	}
	if _, err := prov.giveItem(context.Background(), "Bnpal", "Wirt's Third Leg", 9359, 1); err != nil {
		t.Fatalf("the give itself must stand: %v", err)
	}
	grants := readGrants(t, prov.GrantPath)
	if len(grants) != 1 || grants[0].Worn {
		t.Fatalf("the give must be recorded unworn, with its pre-give gear: %+v", grants)
	}
	if got := grants[0].GearBefore["15"]; got != own {
		t.Fatalf("the record must name the pre-give instance of slot 15 (%s): %+v", own, grants[0])
	}
	// A new process (a restart) with the same journal: the next run's setup
	// clear restores the piece from the record alone.
	next := levelProv(s)
	next.Server, next.GrantPath = "test2", prov.GrantPath
	next.OnBench = func(string) bool { return true }
	next.Baseline = NewRunBaseline()
	ev, ok := next.ClearGiven(context.Background(), "Bnpal")
	if !ok {
		t.Fatalf("the next run must restore the journaled original: %s", ev)
	}
	if got := bags.wornAt(15); got != 2361 {
		t.Fatalf("the own two-hander must be worn again, slot 15 holds %d (%s)", got, ev)
	}
	if got := bags.wornGUIDAt(15); got != own {
		t.Fatalf("the own two-hander must be back by the same instance %s, got %q", own, got)
	}
	if got := bags.count(9359); got != 0 {
		t.Fatalf("the bench's copy must be gone, bags=%d (%s)", got, ev)
	}
}

// A slot the snapshot cannot get back is the trial's INVALID reason and names
// BOTH the slot and the instance, so a reader can repair it by hand.
func TestTrialGearSnapshotFailureNamesSlotAndInstance(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.setWorn(15, 2361)
	own := itemGUID(t, bags, 2361)
	before, err := prov.gearSlots(context.Background(), "Bnpal")
	if err != nil {
		t.Fatal(err)
	}
	// The instance cannot be worn and is not in the bags: the snapshot check
	// must not report the character restored.
	bags.setWorn(15, 0)
	checked, ev := prov.restoreTrialGear(context.Background(), "Bnpal", before, true)
	if checked != gearMismatch {
		t.Fatalf("a slot that still differs must be a mismatch, got %d", checked)
	}
	if !strings.Contains(ev, "slot 15") || !strings.Contains(ev, own) {
		t.Fatalf("the failure must name slot 15 and instance %s: %q", own, ev)
	}
}

// A piece left on a character that wore nothing is proved back by its own
// instance: the pre-trial snapshot stays the truth, the teardown takes the
// piece off into the bags (never destroyed), and only that fresh read passes
// the trial.
func TestTrialGearEmptySnapshotMovesThePieceBack(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.setWorn(15, 9359)
	checked, ev := prov.restoreTrialGear(context.Background(), "Bnpal", map[int]tbcmd.GearSlot{}, true)
	if checked != gearRestored || ev != "" {
		t.Fatalf("the piece must be taken off the empty slot: got %d, %q", checked, ev)
	}
	if got := bags.wornAt(15); got != 0 {
		t.Fatalf("slot 15 must be empty again, got %d", got)
	}
	if n := bags.count(9359); n != 1 {
		t.Fatalf("the piece must be in the bags, not destroyed: count=%d", n)
	}
}

// A gear read that fails is not a difference: the check is unproved (the
// trial is INVALID, the character blocked), and the sweep is not stopped as if
// a slot had changed.
func TestTrialGearReadFailureIsUnprovedNotAMismatch(t *testing.T) {
	prov, s, bags := bagProv(t)
	bags.setWorn(15, 2361)
	before, err := prov.gearSlots(context.Background(), "Bnpal")
	if err != nil {
		t.Fatal(err)
	}
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb gear") {
			return []string{"error code=gateway cmd=gear msg=timeout #T"}
		}
		return inner(line)
	}
	checked, ev := prov.restoreTrialGear(context.Background(), "Bnpal", before, true)
	if checked != gearUnproved {
		t.Fatalf("an unreadable gear read is unproved, got %d (%s)", checked, ev)
	}
	if !strings.Contains(ev, "failed") {
		t.Fatalf("the evidence must say the read failed: %q", ev)
	}
}

// A run start that retired a record before its original could be proved (a
// crash between the item clear and the restore) leaves a durable sidecar; the
// next start wears the pieces from it and removes it once they are proved.
func TestGearRecoverySidecarRestoresAfterACrash(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.Server = "test2-recovery"
	prov.Baseline = NewRunBaseline()
	bags.set(2361, 1)
	own := itemGUID(t, bags, 2361)
	path := gearRecoveryPath(prov.Server, "Brec")
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := saveGearRecovery(path, gearRecoveryFile{Server: prov.Server, Character: "Brec",
		Pieces: []gearRecoveryPiece{{Item: 9359, Slot: 15, GUID: own}}}); err != nil {
		t.Fatal(err)
	}
	if err := prov.benchStart(context.Background(), "Brec", []uint32{9359}); err != nil {
		t.Fatalf("the start must wear the recorded original and settle: %v", err)
	}
	if _, err := os.Stat(gearRecoveryPath(prov.Server, "Brec")); !os.IsNotExist(err) {
		t.Fatalf("the sidecar must be removed once every piece is proved worn (%v)", err)
	}
	found := false
	bags.mu.Lock()
	for _, it := range bags.items {
		if it.guid == own && it.worn {
			found = true
		}
	}
	bags.mu.Unlock()
	if !found {
		t.Fatalf("the recorded instance %s must be worn again", own)
	}
}

// A start that cannot prove a recorded original back keeps the sidecar for
// the next run and fails the baseline closed.
func TestGearRecoverySidecarStaysWhenTheRestoreFails(t *testing.T) {
	prov, _, _ := bagProv(t)
	prov.Server = "test2-recovery-fail"
	prov.Baseline = NewRunBaseline()
	path := gearRecoveryPath(prov.Server, "Brec")
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := saveGearRecovery(path, gearRecoveryFile{Server: prov.Server, Character: "Brec",
		Pieces: []gearRecoveryPiece{{Item: 9359, Slot: 15, GUID: "999999"}}}); err != nil {
		t.Fatal(err)
	}
	if err := prov.benchStart(context.Background(), "Brec", []uint32{9359}); err == nil {
		t.Fatal("an original that cannot be worn must fail the run start")
	}
	rec, found, err := loadGearRecovery(path)
	if err != nil || !found || len(rec.Pieces) != 1 || rec.Pieces[0].GUID != "999999" {
		t.Fatalf("the sidecar must stay for the next run: %+v found=%v err=%v", rec, found, err)
	}
}

// A scored trial whose character's own gear is not back is INVALID with that
// reason, not a scored PASS/FAIL: the fight's evidence does not stand for a
// trial that left the hire on the wrong gear.
func TestGearFailureInvalidatesTheScoredTrial(t *testing.T) {
	doc := map[string]any{
		"trial": "tank-paladin-add-pickup",
		"verdicts": []any{
			map[string]any{"id": "TNK-PAL-ADD-PICKUP", "verdict": "PASS"},
			map[string]any{"id": "TNK-PAL-ADD-STANCE", "verdict": "FAIL"},
		},
	}
	invalidateTrialVerdicts(doc, "slot 15: instance 00000000000000f0 is not worn")
	if got := pyjson.Str(doc["verdict"]); got != "INVALID" {
		t.Fatalf("the trial verdict must be INVALID, got %q", got)
	}
	rows, _ := pyjson.List(doc["verdicts"])
	for _, raw := range rows {
		row, _ := pyjson.Object(raw)
		if got := pyjson.Str(row["verdict"]); got != "INVALID" {
			t.Fatalf("every rule row must be INVALID, got %q (%v)", got, row)
		}
		if !strings.Contains(pyjson.Str(row["reason"]), "slot 15") {
			t.Fatalf("the rule reason must name the slot: %v", row)
		}
	}
}

// The teardown revives a hire the trial left dead and proves it alive before
// the item clear touches it; a hire left dead made every later trial fail
// setup in round 6.
func TestTrialTeardownRevivesAHireLeftDead(t *testing.T) {
	s, f := newSetupFake(t)
	f.units = []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
		"health": 1500, "max_health": 1500, "auras": []any{}}}
	s.scriptParty("Atank")
	var mu sync.Mutex
	dead, revives := true, 0
	var lines []string
	s.tbFn = func(line string) []string {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, line)
		switch {
		case line == ".tb state Bheal":
			if dead {
				return benchStateAnswer("Bheal", "dead", 0, 1500)
			}
			return benchStateAnswer("Bheal", "non-combat", 1500, 1500)
		case line == ".tb revive Bheal":
			dead = false
			revives++
			return []string{"revive-begin #T",
				"revive bot=Bheal tag=PRACTICE status=revived practice=yes #T",
				"revive-end count=1 records=1 tag=PRACTICE target=Bheal bots=1 revived=1 refused=0 #T"}
		case strings.HasPrefix(line, ".tb logout"):
			f.units = nil
			return []string{"TortoiseBots: Bheal is logging out."}
		case strings.HasPrefix(line, ".tb role clear"):
			return []string{"role-begin #T", "role bot=Acmd role= seq=8 status=queued #T",
				"role-end role= target=Acmd count=1 records=1 queued=1 #T"}
		}
		return nil
	}
	r := &Runner{Client: s.runner.client, Ledger: NewLedger(""), Server: "test2",
		TeardownPoll: time.Millisecond, LogoutWait: time.Millisecond}
	r.tbRunner = s.runner
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, BotName: "Bheal", TrialID: "t",
		Guids: Guids{Bot: gHire}}
	proveHireSessions(t, s, rep, "test2", "Acmd", "Bheal")
	problems := r.trialTeardown(context.Background(), rep, "t")
	mu.Lock()
	gotRevives, gotLines := revives, append([]string(nil), lines...)
	mu.Unlock()
	if gotRevives != 1 {
		t.Fatalf("the teardown must revive the dead hire exactly once, saw %d", gotRevives)
	}
	for _, p := range problems {
		if strings.Contains(p, "revive") || strings.Contains(p, "dead") {
			t.Fatalf("a revived hire leaves no problem: %v", problems)
		}
	}
	// The revive precedes every destructive line, and a fresh state read
	// proves the hire alive.
	reviveAt, clearAt := -1, -1
	for i, line := range gotLines {
		if line == ".tb revive Bheal" && reviveAt < 0 {
			reviveAt = i
		}
		if strings.HasPrefix(line, ".tb removeitem") && clearAt < 0 {
			clearAt = i
		}
	}
	if reviveAt < 0 || (clearAt >= 0 && clearAt < reviveAt) {
		t.Fatalf("the revive must precede the clear (revive=%d clear=%d): %v", reviveAt, clearAt, gotLines)
	}
}

// A teardown gate that stops before the gear check does not hide it: the
// problem says the proof could not run, and the character is blocked for its
// next trial. (A session the bench does not own must never be read or touched,
// so this is not a gear DIFFERENCE and does not stop the whole sweep.)
func TestTeardownNamesAGearCheckItCouldNotRun(t *testing.T) {
	s, _ := newSetupFake(t)
	r := &Runner{Client: s.runner.client, Ledger: NewLedger(""), Server: "test2",
		TeardownPoll: time.Millisecond, LogoutWait: time.Millisecond}
	r.tbRunner = s.runner
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, BotName: "Bheal", TrialID: "t",
		Guids: Guids{Bot: gHire},
		GearBefore: map[string]map[int]tbcmd.GearSlot{
			"bheal": {15: {Slot: 15, GUID: "240"}},
		}}
	// No session record and no roster proof: the ownership gate refuses.
	problems, blocked := r.trialTeardownWith(context.Background(), rep, "t")
	found := false
	for _, p := range problems {
		if strings.Contains(p, "gear of Bheal not proved") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the unrun gear check must be named: %v", problems)
	}
	if blocked["Bheal"] == "" {
		t.Fatalf("the character must be blocked for its next trial: %v", blocked)
	}
	if len(r.gearNotRestored) != 0 {
		t.Fatalf("an unrun check is no gear difference: %v", r.gearNotRestored)
	}
	if r.gearUnproved["Bheal"] == "" {
		t.Fatalf("the unrun check must be recorded for the durable verdict: %v", r.gearUnproved)
	}
}

// A repeat directory an earlier run left beyond this attempt's count is not
// replaced by it, so a clean attempt must keep the earlier gear note (the
// scorer reads that repeat too).
func TestExtraRepEntriesFindsAnEarlierRunsRepeat(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"rep1", "rep2"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The scorer's own enumeration reads every "rep"-prefixed entry, files and
	// symlinks included, not just integer directories.
	if err := os.WriteFile(filepath.Join(dir, "rep3"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "rep01"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !extraRepEntries(dir, 2) {
		t.Fatal("rep3 beyond a two-repeat attempt must be found")
	}
	if !extraRepEntries(dir, 1) {
		t.Fatal("rep2 beyond a one-repeat attempt must be found")
	}
	if extraRepEntries(dir, 2) == false {
		t.Fatal("a rep01 alias is not the rep1 this attempt replaced")
	}
	// The exact names the runner writes are the only ones a clean attempt
	// replaced.
	clean := t.TempDir()
	for _, name := range []string{"rep1", "rep2"} {
		if err := os.Mkdir(filepath.Join(clean, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if extraRepEntries(clean, 2) {
		t.Fatal("an attempt that ran both repeats replaced them all")
	}
}

// The gear failure is a sweep stop: the error says so, so no later trial
// starts on a character whose own gear is not back.
func TestGearFailureIsASweepStop(t *testing.T) {
	r := &Runner{gearNotRestored: map[string]string{"Bnpal": "slot 15: instance 240 is not worn"}}
	err := r.teardownUnproven("t", nil, []string{"gear of Bnpal not restored: slot 15: instance 240 is not worn"},
		map[string]string{"Bnpal": "gear not restored: slot 15"})
	var td *TeardownUnproven
	if !errors.As(err, &td) || !td.Gear {
		t.Fatalf("the teardown error must carry the gear stop: %v", err)
	}
	if !strings.Contains(err.Error(), "slot 15") {
		t.Fatalf("the error must name the slot: %v", err)
	}
}

// A sidecar whose stored identity is not this run's is refused: the file
// name folds both keys, so a collision must never make one server act on the
// other's pieces or retire its only recovery record.
func TestGearRecoverySidecarRefusesAnotherIdentity(t *testing.T) {
	prov, _, _ := bagProv(t)
	prov.Server = "test2-recovery-own"
	prov.Baseline = NewRunBaseline()
	path := gearRecoveryPath(prov.Server, "Brec")
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := saveGearRecovery(path, gearRecoveryFile{Server: "test2-recovery-other", Character: "Brec",
		Pieces: []gearRecoveryPiece{{Item: 9359, Slot: 15, GUID: "240"}}}); err != nil {
		t.Fatal(err)
	}
	err := prov.benchStart(context.Background(), "Brec", []uint32{9359})
	if err == nil || !strings.Contains(err.Error(), "another identity") {
		t.Fatalf("a sidecar of another identity must refuse the start: %v", err)
	}
	rec, found, lerr := loadGearRecovery(path)
	if lerr != nil || !found || rec.Server != "test2-recovery-other" {
		t.Fatalf("the other identity's sidecar must stay untouched: %+v found=%v err=%v", rec, found, lerr)
	}
}

// A recorded original whose slot another instance now holds is not equipped:
// the module's equip-by-GUID would push the holder out, so the start fails
// closed and keeps the sidecar for a human.
func TestGearRecoveryDoesNotDisplaceTheSlotHolder(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.Server = "test2-recovery-occupied"
	prov.Baseline = NewRunBaseline()
	bags.setWorn(15, 44)
	bags.set(2361, 1)
	own := itemGUID(t, bags, 2361)
	path := gearRecoveryPath(prov.Server, "Brec")
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := saveGearRecovery(path, gearRecoveryFile{Server: prov.Server, Character: "Brec",
		Pieces: []gearRecoveryPiece{{Item: 9359, Slot: 15, GUID: own}}}); err != nil {
		t.Fatal(err)
	}
	err := prov.benchStart(context.Background(), "Brec", []uint32{9359})
	if err == nil || !strings.Contains(err.Error(), "which holds instance") {
		t.Fatalf("an occupied slot must refuse the start: %v", err)
	}
	if got := bags.wornAt(15); got != 44 {
		t.Fatalf("the slot holder must stay worn in slot 15, got %d", got)
	}
	if _, found, _ := loadGearRecovery(path); !found {
		t.Fatal("the sidecar must stay when nothing was put back")
	}
}

// The pre-give note is durable evidence for the next run: a restore that
// cannot prove the hire's own piece back keeps it instead of retiring it.
func TestGearBeforeStaysWhenTheRestoreCannotBeProved(t *testing.T) {
	prov, s, bags := bagProv(t)
	prov.OnBench = func(string) bool { return true }
	prov.Baseline = NewRunBaseline()
	bags.setWorn(15, 2361)
	own := itemGUID(t, bags, 2361)
	bags.itemSlot[9359] = kitSlotIndex("main_hand")
	if row := prov.snapshotGearBeforeGive(context.Background(), "Bnpal"); row != nil {
		t.Fatalf("the pre-trial read must pass: %v", row)
	}
	// The give stays in the bags (its slot is taken) and the read after it
	// is lost, so the record keeps gear_before and no displaced instance.
	var mu sync.Mutex
	failGear := false
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(line, ".tb additem") {
			failGear = true
			return inner(line)
		}
		if strings.HasPrefix(line, ".tb gear") && failGear {
			failGear = false
			return []string{"error code=gateway cmd=gear msg=timeout #T"}
		}
		return inner(line)
	}
	if _, err := prov.giveItem(context.Background(), "Bnpal", "Wirt's Third Leg", 9359, 1); err != nil {
		t.Fatalf("the give itself must stand: %v", err)
	}
	// The hire's own piece is gone from the character: the final proof
	// cannot find it, so the restore must fail without retiring the note.
	bags.set(2361, 0)
	if ev, ok := prov.ClearGiven(context.Background(), "Bnpal"); ok {
		t.Fatalf("a restore that cannot prove the own piece back must fail: %s", ev)
	}
	grants := readGrants(t, prov.GrantPath)
	if len(grants) != 1 || grants[0].GearBefore["15"] != own {
		t.Fatalf("the pre-give note must stay for the next run: %+v", grants)
	}
}

// A guidless gear read still shows which slots are occupied: a piece the
// module does not name must not be pushed out by the run-start recovery.
func TestGearRecoveryRefusesAGuidlessSlotHolder(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.Server = "test2-recovery-occupied-noguid"
	prov.Baseline = NewRunBaseline()
	bags.setWorn(15, 44)
	bags.set(2361, 1)
	own := itemGUID(t, bags, 2361)
	bags.noGearGUID = true
	path := gearRecoveryPath(prov.Server, "Brec")
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := saveGearRecovery(path, gearRecoveryFile{Server: prov.Server, Character: "Brec",
		Pieces: []gearRecoveryPiece{{Item: 9359, Slot: 15, GUID: own}}}); err != nil {
		t.Fatal(err)
	}
	err := prov.benchStart(context.Background(), "Brec", []uint32{9359})
	if err == nil || !strings.Contains(err.Error(), "the module did not name") {
		t.Fatalf("an occupied guidless slot must refuse the start: %v", err)
	}
	if got := bags.wornAt(15); got != 44 {
		t.Fatalf("the slot holder must stay worn in slot 15, got %d", got)
	}
	if _, found, _ := loadGearRecovery(path); !found {
		t.Fatal("the sidecar must stay when nothing was put back")
	}
}

// A hire's pre-trial gear read without an instance cannot be the baseline:
// two copies of one entry are indistinguishable by the entry, so the give
// fails closed instead of letting a replacement copy pass as the character's
// own at teardown.
func TestTrialGearSnapshotRefusesAGuidlessOccupiedSlot(t *testing.T) {
	prov, s, _ := bagProv(t)
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb gear") {
			return []string{"gear-begin #T",
				"gear bot=Brec slot=15 item=2361 ilvl=40 score=0 res=0,0,0,0,0,0 #T",
				"gear-end count=1 records=1 bots=1 target=Brec #T"}
		}
		return inner(line)
	}
	row := prov.snapshotGearBeforeGive(context.Background(), "Brec")
	if row == nil || !strings.Contains(strOf(row["evidence"]), "with no instance") {
		t.Fatalf("a guidless occupied slot must refuse the pre-trial read: %v", row)
	}
}

// TestTrialGearRestoreRefusesAGuidlessBaseline: a baseline recorded without
// an instance cannot prove the character's own copy back, so the teardown
// reports it unproved rather than accepting the entry.
func TestTrialGearRestoreRefusesAGuidlessBaseline(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.setWorn(15, 2361)
	state, why := prov.restoreTrialGear(context.Background(), "Brec", map[int]tbcmd.GearSlot{
		15: {Slot: 15, Item: 2361},
	}, true)
	if state != gearUnproved || !strings.Contains(why, "named no instance") {
		t.Fatalf("a guidless baseline must be unproved: state=%v why=%q", state, why)
	}
}

// TestTrialGearRestoreDoesNotRepairAfterAFailedClear: when the ordered undo
// fails, the snapshot pass only compares; it never equips a piece into a slot
// whose occupant the guarded undo left alone.
func TestTrialGearRestoreDoesNotRepairAfterAFailedClear(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.setWorn(16, 44) // the occupant the guarded undo left alone
	bags.set(2361, 1)    // the original piece, in the bags
	own := itemGUID(t, bags, 2361)
	before := map[int]tbcmd.GearSlot{16: {Slot: 16, Item: 2361, GUID: own}}
	state, why := prov.restoreTrialGear(context.Background(), "Brec", before, false)
	if state != gearMismatch || !strings.Contains(why, "slot 16") {
		t.Fatalf("the occupied slot must be a mismatch, not a repair: state=%v why=%q", state, why)
	}
	if got := bags.wornAt(16); got != 44 {
		t.Fatalf("the occupant must stay worn, slot16=%d", got)
	}
	if bags.count(2361) != 1 {
		t.Fatalf("the original must stay in the bags, count=%d", bags.count(2361))
	}
}

// TestTrialGearRestoreKeepsTheFirstReadMismatch: with repairs disabled the
// first gear read already proves the difference; no second read may replace
// it with an unproved state.
func TestTrialGearRestoreKeepsTheFirstReadMismatch(t *testing.T) {
	prov, s, bags := bagProv(t)
	bags.setWorn(16, 44) // the occupant the guarded undo left alone
	bags.set(2361, 1)    // the original piece, in the bags
	own := itemGUID(t, bags, 2361)
	calls := 0
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb gear") {
			calls++
			if calls > 1 {
				return []string{"error code=gateway cmd=gear msg=timeout #T"}
			}
		}
		return inner(line)
	}
	state, why := prov.restoreTrialGear(context.Background(), "Brec", map[int]tbcmd.GearSlot{
		16: {Slot: 16, Item: 2361, GUID: own},
	}, false)
	if state != gearMismatch || !strings.Contains(why, "slot 16") {
		t.Fatalf("the first read's mismatch must stand: state=%v why=%q", state, why)
	}
	if calls != 1 {
		t.Fatalf("a disabled repair must need one gear read, took %d", calls)
	}
}

// TestTrialGearRestoreDoesNotDisplaceTheOccupiedSlot: a repair never equips a
// missing original into a slot another piece now holds; the holder is not
// pushed into the bags without a record.
func TestTrialGearRestoreDoesNotDisplaceTheOccupiedSlot(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.setWorn(16, 44)
	bags.set(2361, 1)
	own := itemGUID(t, bags, 2361)
	state, why := prov.restoreTrialGear(context.Background(), "Brec", map[int]tbcmd.GearSlot{
		16: {Slot: 16, Item: 2361, GUID: own},
	}, true)
	if state != gearMismatch || !strings.Contains(why, "slot 16") {
		t.Fatalf("an occupied destination must stay a mismatch: state=%v why=%q", state, why)
	}
	if got := bags.wornAt(16); got != 44 {
		t.Fatalf("the holder must stay worn, slot16=%d", got)
	}
	if bags.count(2361) != 1 {
		t.Fatalf("the original must stay in the bags, count=%d", bags.count(2361))
	}
}

// TestTrialGearRestoreUnequipsAPieceFromAnEmptySlot: a piece that ended worn
// in a slot the pre-trial read had empty (the bot's own item-push poll wore a
// bag piece) goes back to the bags by its instance, never destroyed, and the
// fresh read proves the slot empty again. The fake answers the live module's
// gear format, guid=<counter>.
func TestTrialGearRestoreUnequipsAPieceFromAnEmptySlot(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.setWorn(16, 44) // a piece in a slot the baseline had empty
	guid := bags.wornGUIDAt(16)
	state, why := prov.restoreTrialGear(context.Background(), "Brec", map[int]tbcmd.GearSlot{}, true)
	if state != gearRestored || why != "" {
		t.Fatalf("an empty-slot holder must be put back into the bags: state=%v why=%q", state, why)
	}
	if got := bags.wornAt(16); got != 0 {
		t.Fatalf("slot 16 must be empty again, got %d", got)
	}
	if n := bags.count(44); n != 1 {
		t.Fatalf("the piece must be in the bags, not destroyed: count=%d", n)
	}
	got := bags.seen(".tb unequip")
	if len(got) != 1 || !strings.Contains(got[0], "guid "+guid) {
		t.Fatalf("the move must name the instance %s, saw %v", guid, got)
	}
}

// TestTrialGearRestoreUnequipsTheBenchCopyFromAnEmptySlot: the same move for a
// copy the bench's journal names: the teardown's own copy is moved to the
// bags, never destroyed, and the slot is proved empty.
func TestTrialGearRestoreUnequipsTheBenchCopyFromAnEmptySlot(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.setWorn(4, 9359)
	guid := bags.wornGUIDAt(4)
	if err := prov.grantsFor("Brec").add([]ItemGrant{{Server: prov.Server, Character: "Brec",
		Item: 9359, GUID: guid, Run: prov.runID()}}); err != nil {
		t.Fatal(err)
	}
	state, why := prov.restoreTrialGear(context.Background(), "Brec", map[int]tbcmd.GearSlot{}, true)
	if state != gearRestored || why != "" {
		t.Fatalf("a bench copy in an empty slot must be put back into the bags: state=%v why=%q", state, why)
	}
	if got := bags.wornAt(4); got != 0 {
		t.Fatalf("slot 4 must be empty again, got %d", got)
	}
	if n := bags.count(9359); n != 1 {
		t.Fatalf("the bench copy must be in the bags, not destroyed: count=%d", n)
	}
}

// TestTrialGearRestoreLeavesAGuidlessEmptySlotHolder: without an instance the
// holder cannot be named to the module, so nothing is moved and the first
// read's difference stands; no second read may replace it.
func TestTrialGearRestoreLeavesAGuidlessEmptySlotHolder(t *testing.T) {
	prov, s, bags := bagProv(t)
	bags.setWorn(16, 44)
	bags.noGearGUID = true
	calls := 0
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb gear") {
			calls++
			if calls > 1 {
				return []string{"error code=gateway cmd=gear msg=timeout #T"}
			}
		}
		return inner(line)
	}
	state, why := prov.restoreTrialGear(context.Background(), "Brec", map[int]tbcmd.GearSlot{}, true)
	if state != gearMismatch || !strings.Contains(why, "slot 16") {
		t.Fatalf("a guidless holder must stay a mismatch: state=%v why=%q", state, why)
	}
	if calls != 1 {
		t.Fatalf("a check that sent no move must need one gear read, took %d", calls)
	}
	if got := bags.seen(".tb unequip"); len(got) != 0 {
		t.Fatalf("nothing may be unequipped without an instance: %v", got)
	}
	if got := bags.wornAt(16); got != 44 {
		t.Fatalf("the holder must stay worn, slot16=%d", got)
	}
}

// TestTrialGearRestoreLeavesAnAmbiguousRingSlot: a ring or trinket can go into
// either of its two slots, and the module's equip chooses, so the repair never
// sends one whose destination it cannot prove; the other finger's ring is a
// piece in a slot the snapshot had empty and goes back to the bags.
func TestTrialGearRestoreLeavesAnAmbiguousRingSlot(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.setWorn(11, 44) // the other finger holds a ring
	bags.set(2361, 1)
	own := itemGUID(t, bags, 2361)
	state, why := prov.restoreTrialGear(context.Background(), "Brec", map[int]tbcmd.GearSlot{
		10: {Slot: 10, Item: 2361, GUID: own},
	}, true)
	if state != gearMismatch || !strings.Contains(why, "slot 10") {
		t.Fatalf("an ambiguous ring repair must stay a mismatch: state=%v why=%q", state, why)
	}
	if got := bags.wornAt(11); got != 0 {
		t.Fatalf("the empty-slot ring must go back to the bags, slot11=%d", got)
	}
	if n := bags.count(44); n != 1 {
		t.Fatalf("the empty-slot ring must stay in the bags, count=%d", n)
	}
	if bags.count(2361) != 1 {
		t.Fatalf("the original must stay in the bags, count=%d", bags.count(2361))
	}
	if got := bags.seen(".tb equip"); len(got) != 0 {
		t.Fatalf("an ambiguous destination must never be equipped into: %v", got)
	}
}
