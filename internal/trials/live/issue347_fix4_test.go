package live

// issue347_fix4_test.go: PR #347, the two live gaps of the round-6b sweep
// (2026-12-02, trials 1-25 of the order file).
//
// Item 1: tank-paladin-add-pickup's teardown left two kit copies in Bnpal's
// bags (7921 instance 1580, 9359 instance 1577) because the kit restore
// stopped at a displaced piece the core refused to wear again, and every
// later paladin trial then failed its setup on those leftovers. The teardown
// must destroy every given copy by its own instance, wherever it lies (worn
// or in the bags), and a sweep must clean leftovers before the next trial or
// stop.
//
// Item 2: trials 1 and 4 ended INVALID "own gear not back (bag pieces ended
// worn)": a piece that sat in the bags before the trial was worn after it,
// either because an ordered undo stopped at an earlier failure, or because
// the same ENTRY in the journaled slot was taken for the same INSTANCE. The
// restore must put each instance into its journaled slot (not a twin slot)
// and move a bag piece that ended worn back to the bags.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
	"github.com/pjerra/forever-agent/internal/trials/score"
)

// The given copy is one instance among others of the same item: a copy that
// arrived after the give (a loot, a mail) must never be the one the removal
// takes, and a stack count alone cannot tell them apart. The instance form
// destroys exactly the give's copy.
func TestRemoveUnitsDestroysTheGivenInstanceBeneathAnotherCopy(t *testing.T) {
	gw := newPlayerGearWorld(t)
	io := &playerGearIO{Client: NewClient(gw.f.rpc()), TB: tbcmd.NewClient(gw.sf.runner), Player: "Atank", Ledger: NewLedger("")}
	const entry = int32(1708)
	given := gw.putBag(entry, 1)
	other := gw.putBag(entry, 1)
	n, err := io.removeUnits(context.Background(), int64(entry), 1, given)
	if err != nil || n != 1 {
		t.Fatalf("the given instance must be destroyed by its own id: n=%d err=%v", n, err)
	}
	if gw.bagHasGUID(given) {
		t.Fatalf("the give's own instance %s must be gone", given)
	}
	if !gw.bagHasGUID(other) {
		t.Fatalf("the other copy %s of the same item must stay in the bags", other)
	}
	found := false
	for _, line := range gw.tbLines {
		if strings.HasPrefix(line, ".tb removeitem Atank guid ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the removal must use the module's instance form: %v", gw.tbLines)
	}
}

// A give's copy the trial left on the body is destroyed by its own instance:
// the "given" undo cannot take a piece off by entry (another copy of the item
// may be worn), but the instance form destroys it where it lies.
func TestWornGivenCopyIsDestroyedByItsInstance(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const entry = int32(7922)
	given := gw.wear(0, entry)
	st := playerGearState{Server: "test2", Player: "Atank", Moves: []playerGearMove{
		{Slot: 0, Entry: int64(entry), GUID: given, Kind: "given", Units: 1},
	}}
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, diff := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if !ok || diff != "" {
		t.Fatalf("the worn given copy must be destroyed: ev=%q ok=%v diff=%q", ev, ok, diff)
	}
	if gw.wornEntry(0) != 0 {
		t.Fatalf("slot 0 must be empty after the given copy is destroyed, holds %d", gw.wornEntry(0))
	}
	if gw.bagUnits(entry) != 0 {
		t.Fatalf("no copy of the given item may stay in the bags, holds %d", gw.bagUnits(entry))
	}
	if len(st.Moves) != 0 {
		t.Fatalf("the undone move must leave the record: %+v", st.Moves)
	}
}

// Round 6b: a displaced piece the core refuses to wear again stops the
// ordered undo, and the give copies older in the list were then never
// removed. Every recorded given copy is destroyed by its own instance even
// after a failed undo; the failed move itself stays for a later run.
func TestRecoveryDestroysEveryGivenCopyAfterAFailedUndo(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const (
		head = int32(7922)
		legs = int32(7921)
	)
	headGUID := gw.wear(0, head)
	legsGUID := gw.wear(5, legs)
	st := playerGearState{Server: "test2", Player: "Atank", Moves: []playerGearMove{
		{Slot: 0, Entry: int64(head), GUID: headGUID, Kind: "given", Units: 1},
		{Slot: 0, Entry: int64(head), GUID: headGUID, Kind: "equipped"},
		{Slot: 5, Entry: int64(legs), GUID: legsGUID, Kind: "given", Units: 1},
		{Slot: 5, Entry: int64(legs), GUID: legsGUID, Kind: "equipped"},
		// The displaced own piece the core refused (EQUIP_ERR_CLIENT_LOCKED_OUT
		// in the sweep): its instance is neither worn nor in the bags.
		{Slot: 16, Entry: 234, GUID: "424242", Kind: "unequipped"},
	}}
	io := s.playerGearIOOf(rep, "Atank")
	ev, _, _ := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if gw.bagUnits(head) != 0 || gw.bagUnits(legs) != 0 {
		t.Fatalf("every given copy must be destroyed after a failed undo: head=%d legs=%d (%s)", gw.bagUnits(head), gw.bagUnits(legs), ev)
	}
	if gw.wornEntry(0) != 0 || gw.wornEntry(5) != 0 {
		t.Fatalf("the kit pieces must not stay worn: slot0=%d slot5=%d (%s)", gw.wornEntry(0), gw.wornEntry(5), ev)
	}
	kept := false
	for _, mv := range st.Moves {
		if mv.Kind == "unequipped" && mv.GUID == "424242" {
			kept = true
		}
	}
	if !kept {
		t.Fatalf("the failed undo must stay recorded for a later run: %+v", st.Moves)
	}
}

// The journaled instance was taken off slot 16; the gear read does not show
// it, but the slot wears ANOTHER instance of the same item (a twin copy).
// That is not this move undone: the journaled instance stays in the bags, and
// the teardown says so instead of claiming the slot back.
func TestRestoreNeverTakesATwinInstanceForTheJournaledOne(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const entry = int32(2362)
	journaled := gw.putBag(entry, 1)
	twin := gw.wear(16, entry)
	st := playerGearState{Server: "test2", Player: "Atank", Moves: []playerGearMove{
		{Slot: 16, Entry: int64(entry), GUID: journaled, Kind: "unequipped"},
	}}
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, diff := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if ok {
		t.Fatalf("a twin instance in the slot is not the move undone: %s", ev)
	}
	if len(st.Moves) != 1 {
		t.Fatalf("the unproved move must stay recorded: %+v", st.Moves)
	}
	if canonGUID(gw.wornGUID(16)) != canonGUID(twin) {
		t.Fatalf("the twin instance must stay worn, slot16=%s (twin %s)", gw.wornGUID(16), twin)
	}
	if !gw.bagHasGUID(journaled) {
		t.Fatalf("the journaled instance %s must stay in the bags", journaled)
	}
	if ev == "" || diff != "" {
		t.Fatalf("the teardown must report the unproved move: ev=%q diff=%q", ev, diff)
	}
}

// The journaled instance is worn, but in ANOTHER slot than the one the
// journal names (a ring or a swapped piece can land in its twin slot). The
// restore puts it into its own slot, not wherever the server left it.
func TestRestorePutsAJournaledInstanceIntoItsOwnSlot(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const (
		entry   = int32(9404)
		ownSlot = 16
	)
	gw.wearOwnGear(ownSlot)
	journaled := gw.wear(15, entry) // the server left it in the main hand
	st := playerGearState{Server: "test2", Player: "Atank", Moves: []playerGearMove{
		{Slot: ownSlot, Entry: int64(entry), GUID: journaled, Kind: "unequipped"},
	}}
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, diff := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if !ok || diff != "" {
		t.Fatalf("the journaled instance must be put into its own slot: ev=%q ok=%v diff=%q", ev, ok, diff)
	}
	if gw.wornEntry(ownSlot) != entry || canonGUID(gw.wornGUID(ownSlot)) != canonGUID(journaled) {
		t.Fatalf("slot %d must wear the journaled instance %s, holds %d (%s)", ownSlot, journaled, gw.wornEntry(ownSlot), gw.wornGUID(ownSlot))
	}
	if gw.wornEntry(15) != 0 {
		t.Fatalf("slot 15 must be empty again, holds %d", gw.wornEntry(15))
	}
	if got := gw.bagUnits(entry); got != 0 {
		t.Fatalf("the instance must not be duplicated in the bags, holds %d", got)
	}
}

// Item 2 of the round-6b sweep: a piece that sat in the bags before the
// trial ended worn (trials 1 and 4) because an earlier undo stopped the
// ordered pass. The bench's own kit move is undone even then, and the
// pre-trial snapshot (the slot was empty) proves the character back.
func TestBagPieceEndedWornGoesBackToTheBags(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const entry = int32(2362)
	// The character's own shield was in the bags at the trial start; the
	// bench wore it from there into slot 16.
	own := gw.wear(16, entry)
	st := playerGearState{Server: "test2", Player: "Atank",
		SnapshotSet: true,
		Snapshot:    map[string]playerGearPiece{},
		Moves: []playerGearMove{
			{Slot: 16, Entry: int64(entry), GUID: own, Kind: "equipped"},
			// Newest: an undo that fails, so the ordered pass cannot go past
			// it as it did in the sweep.
			{Slot: 5, Entry: 1, GUID: "999999", Kind: "unequipped"},
		}}
	io := s.playerGearIOOf(rep, "Atank")
	ev, _, diff := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if gw.wornEntry(16) != 0 || !gw.bagHasGUID(own) {
		t.Fatalf("the bag piece must be back in the bags: slot16=%d bag=%v (%s)", gw.wornEntry(16), gw.bagHasGUID(own), ev)
	}
	if diff != "" {
		t.Fatalf("the slot must prove back against the empty snapshot: %q (%s)", diff, ev)
	}
	if len(st.Moves) != 1 || st.Moves[0].GUID != "999999" {
		t.Fatalf("only the failed move may stay recorded: %+v", st.Moves)
	}
}

// The pre-trial snapshot names the instance in slot 16; the server left it
// worn in another slot and its own slot empty. The repair puts the snapshot's
// instance into ITS slot, never accepting the twin placement.
func TestSnapshotRepairMovesTheInstanceOutOfATwinSlot(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const entry = int32(2362)
	own := gw.wear(15, entry) // the pre-trial state had it worn in slot 16
	st := playerGearState{}
	st.setSnapshot(map[int]playerGearPiece{16: {Slot: 16, Entry: int64(entry), GUID: own}}, "t", 1, "run1")
	io := s.playerGearIOOf(rep, "Atank")
	diff, proved, unproved := io.proveSnapshot(context.Background(), &st)
	if unproved != "" || !proved || diff != "" {
		t.Fatalf("the snapshot instance must be put back in its own slot: diff=%q proved=%v unproved=%q", diff, proved, unproved)
	}
	if canonGUID(gw.wornGUID(16)) != canonGUID(own) {
		t.Fatalf("slot 16 must wear the snapshot instance %s, wears %s", own, gw.wornGUID(16))
	}
	if gw.wornEntry(15) != 0 {
		t.Fatalf("slot 15 must be empty again, holds %d", gw.wornEntry(15))
	}
}

// The sweep's side of item 1: a setup that cannot clean a character's
// leftovers stops the sweep instead of starting the next trial on those bags.
func TestSweepStopsOnLeftoversItCannotClean(t *testing.T) {
	s, f := newSetupFake(t)
	f.status = map[string]any{"state": "in_world", "guid": ""}
	base := t.TempDir()
	plan := []SweepTrial{}
	for _, id := range []string{"sw-lo-1", "sw-lo-2"} {
		if err := writeTrialFile(filepath.Join(base, id), sweepTrialDoc(id, ">= 0")); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, SweepTrial{ID: id, Arg: trialFilePath(filepath.Join(base, id), id)})
	}
	rows := RunSweep(context.Background(), base, plan, 1, func(dir string) *Runner {
		if strings.HasSuffix(dir, "sw-lo-1") {
			r := &Runner{Out: dir, Server: "test2", Client: NewClient(f.rpc()),
				Ledger: NewLedger(filepath.Join(dir, "ledger.jsonl")), Setup: leftoversSetup{},
				TeardownPoll: time.Millisecond, TeardownTimeout: 2 * time.Second, LogoutWait: 5 * time.Millisecond}
			r.tbRunner = s.runner
			return r
		}
		return sweepFakeRunner(t, f, dir)
	}, nil)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0].Verdict != "INVALID" || !strings.Contains(strings.ToLower(rows[0].Reason), "could not be proved removed") {
		t.Fatalf("a leftover the clear cannot prove is the trial's INVALID reason: %+v", rows[0])
	}
	if rows[1].Verdict != "SKIPPED" || !strings.Contains(rows[1].Reason, "sweep stopped") {
		t.Fatalf("the sweep must stop instead of starting the next trial on the leftovers: %+v", rows[1])
	}
}

// leftoversSetup is a setup whose character carries items the clear cannot
// prove removed.
type leftoversSetup struct{}

func (leftoversSetup) Run(ctx context.Context, r *Repeat) (map[string]any, error) {
	return nil, &LeftoversNotCleared{Character: "Bheal",
		Why: "item 1708: the removal was refused; left in place"}
}

// addBagCopy puts one bag instance into the kit model and returns its GUID.
func addBagCopy(bags *bagModel, item uint32) string {
	bags.mu.Lock()
	defer bags.mu.Unlock()
	it := bags.newItemLocked(item, 255, bags.freeBagSlotLocked(), 1, false)
	bags.inv[item]++
	return it.guid
}

// Round 6b's first leftover: the kit record says its copy went on, the fresh
// gear read does not show it (the equip never landed) and the copy sits in
// the bags. The restore destroys it by its instance, and the clear is proved.
func TestKitRestoreDestroysACopyTheGearReadDoesNotShowWorn(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.OnBench = func(name string) bool { return true }
	prov.Baseline = NewRunBaseline()
	const item = uint32(7921)
	guid := addBagCopy(bags, item)
	writeGrants(t, prov.GrantPath, []ItemGrant{{
		Server: "test2", Character: "Bnpal", Item: item, GUID: guid, Units: 1, Baseline: 0, Worn: true, EquipSlot: 6,
	}})
	prov.runBaseline().MarkGiven("Bnpal", item)
	ev, ok := prov.ClearGiven(context.Background(), "Bnpal")
	if !ok {
		t.Fatalf("the copy the gear read does not show worn must be destroyed: %s", ev)
	}
	if got := bags.count(item); got != 0 {
		t.Fatalf("the given copy must be gone, bags hold %d (%s)", got, ev)
	}
	if got := bags.wornCountLocked(item); got != 0 {
		t.Fatalf("nothing of the item may be worn, worn=%d", got)
	}
}

// Round 6b's own-gear half: the displaced off-hand the core refuses to wear
// again (a two-hander holds the main hand) leaves the restore unproved, but
// the bench's given copies are still destroyed by their instances: the clear
// reports both, and the leftover never reaches the next trial.
func TestClearDestroysTheBenchCopiesWhenTheRestoreFails(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.OnBench = func(name string) bool { return true }
	prov.Baseline = NewRunBaseline()
	const (
		kitItem = uint32(9359)
		offHand = uint32(2362)
	)
	ownShield := addBagCopy(bags, offHand)
	kitGUID := addBagCopy(bags, kitItem)
	bags.itemSlot[offHand] = kitSlotIndex("off_hand")
	bags.setWorn(15, 9359)
	bags.twoHandWorn = true
	writeGrants(t, prov.GrantPath, []ItemGrant{{
		Server: "test2", Character: "Bnpal", Item: kitItem, GUID: kitGUID, Units: 1, Baseline: 0,
		Worn: true, DisplacedOffhand: ownShield,
	}})
	prov.runBaseline().MarkGiven("Bnpal", kitItem)
	ev, ok := prov.ClearGiven(context.Background(), "Bnpal")
	if ok {
		t.Fatalf("a restore the core refuses cannot be proved clean: %s", ev)
	}
	if got := bags.count(kitItem); got != 0 {
		t.Fatalf("the bench's given copy must be destroyed whatever the restore did, bags hold %d (%s)", got, ev)
	}
	if !strings.Contains(strings.ToLower(ev), "equip_err_2handed_equipped") && !strings.Contains(strings.ToLower(ev), "cannot be worn again") {
		t.Fatalf("the evidence must name the refused restore: %s", ev)
	}
}

// A character whose leftovers the setup's clear cannot prove removed stops
// the trial before any give: the sweep must not start the next one on those
// bags.
func TestSetupStopsOnLeftoversItCannotClear(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.OnBench = func(name string) bool { return true }
	prov.Baseline = NewRunBaseline()
	const item = uint32(1708)
	addBagCopy(bags, item)
	prov.runBaseline().MarkGiven("Bheal", item)
	bags.refuseRemoval = true
	_, err := prov.ensureBotGear(context.Background(), BotSpec{Class: "priest", Level: 40,
		Items: []TrialItem{{Name: "Sweet Nectar", Count: 20}}}, "Bheal")
	var lc *LeftoversNotCleared
	if !errors.As(err, &lc) || lc.Character != "Bheal" {
		t.Fatalf("a leftover the clear cannot prove must stop the trial and the sweep: %v", err)
	}
}

// The trial's two player-gear steps run in one repeat: the tier kit, then the
// off-hand step. The second step must continue the first one's snapshot and
// moves, never restore (and destroy) the kit between them — the run stamp and
// the repeat tell the trial's own record from leftovers.
func TestSetupKeepsTheKitBetweenTheGearAndNoShieldSteps(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	rep.Index, rep.Run = 1, "run1"
	gw.wearOwnGear()
	trial := kitTrial("warrior", "tank", 40, "player_gear", "player_no_shield")
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("the tier kit must provision: %v", row)
	}
	head := gw.wornGUID(0)
	if head == "" {
		t.Fatal("the kit's head piece must be worn before the off-hand step")
	}
	if row := s.playerNoShield(context.Background(), rep); !rowOK(row) {
		t.Fatalf("the off-hand step must pass: %v", row)
	}
	if got := gw.wornGUID(0); canonGUID(got) != canonGUID(head) {
		t.Fatalf("the kit must stay worn through the off-hand step, slot0=%q (was %q)", got, head)
	}
	if got := gw.wornEntry(16); got != 0 {
		t.Fatalf("the off-hand must be empty, slot16=%d", got)
	}
}

// RunTrial marks the gear check pending before its repeats and clears the
// marker once the teardown's verdict is on disk: only a killed attempt leaves
// it behind for a later score to refuse.
func TestRunTrialClearsTheGearCheckMarker(t *testing.T) {
	fake := newFakeServe(t)
	fake.status = map[string]any{"state": "in_world", "guid": "0x0000000000000001",
		"health": 1189, "max_health": 1189, "power": 72, "max_power": 1000,
		"mono_ms": 1000, "x": -11926, "y": -1283, "z": 85}
	out := t.TempDir()
	runner := &Runner{Out: out, Server: "s1", Label: "dry",
		Client: NewClient(fake.rpc()), Ledger: NewLedger(filepath.Join(out, "ledger.jsonl")),
		Setup: &DrySetup{}, Situation: &DrySituation{FightSecs: 1}}
	const id = "gear-marker-trial"
	trial := map[string]any{"id": id, "min_valid_s": 0,
		"rules": []any{map[string]any{"id": "R", "desc": "d", "source": "s",
			"expect_today": "?", "pass_if": ">= 0",
			"check": map[string]any{"metric": "count", "where": map[string]any{"kind": "cast"}}}}}
	if err := writeTrialFile(out, trial); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.RunTrial(context.Background(), trialFilePath(out, id), 1); err != nil {
		t.Fatalf("RunTrial: %v", err)
	}
	if _, err := os.Stat(joinPath(TrialDirOf(out, id), score.GearCheckPendingFile)); !os.IsNotExist(err) {
		t.Fatalf("a finished attempt must clear the gear-check marker: %v", err)
	}
}

// A gear read that omits the instance of an occupied row proves nothing about
// the give's copy: it may be the worn row. The removal is attempted anyway,
// so the module destroys the instance it holds instead of the record retiring
// a live grant on an absence the read cannot name.
func TestRemoveUnitsNeverTrustsAGuidlessAbsence(t *testing.T) {
	gw := newPlayerGearWorld(t)
	gw.mu.Lock()
	gw.noGearGUID = true
	gw.mu.Unlock()
	io := &playerGearIO{Client: NewClient(gw.f.rpc()), TB: tbcmd.NewClient(gw.sf.runner), Player: "Atank", Ledger: NewLedger("")}
	const entry = int32(7922)
	given := gw.wear(0, entry) // the give's copy is still on the body
	n, err := io.removeUnits(context.Background(), int64(entry), 1, given)
	if err != nil || n != 1 {
		t.Fatalf("the given instance must be destroyed by its own id: n=%d err=%v", n, err)
	}
	if got := gw.wornEntry(0); got != 0 {
		t.Fatalf("the worn copy must be gone, slot0=%d", got)
	}
}
