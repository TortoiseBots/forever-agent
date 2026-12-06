package live

// issue304_fix10_test.go: round 10 of PR #304, the findings of a cold review
// of the whole bench at the merge with main. Each test is one finding:
//
//   - the item clear runs only on a session the bench still owns;
//   - the teardown restores the player gear by the name the setup used when
//     the live status cannot be read, and still reports a record it cannot
//     restore;
//   - the grant journal is keyed by the bench character, so a pool bot's
//     leftovers are visible to every slot player of the server;
//   - the run baseline is reset at the trial boundary;
//   - a retried player give pins the instance the bags show on the move the
//     lost answer left behind;
//   - a leftover session is proved against the bench's own master;
//   - a kit restore with no recorded slot touches nothing.

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestTeardownClearsOnlyASessionItOwns: ClearGiven sends `.tb gear show`,
// `.tb unequip`, `.tb equip` and `.tb removeitem` on the character's current
// session, so it must run after the same ownership proof the release uses. A
// session the bench cannot prove (here: no record at all) is left untouched,
// even when its journal names items.
func TestTeardownClearsOnlyASessionItOwns(t *testing.T) {
	s, _ := newSetupFake(t)
	var mu sync.Mutex
	var sent []string
	inner := s.runner.bot
	s.runner.bot = func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		return inner(ctx, line, waitMS, maxLines)
	}
	r := teardownRunner(s)
	grantPath := filepath.Join(t.TempDir(), "grants.json")
	// The journal names a worn kit copy: before the gate, the clear read the
	// gear and took it off on whatever session held the character.
	seedEarlierGrant(t, grantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 9420,
		"guid": "00000000000000000000000000000009", "units": 1, "baseline": 0, "grant": 9001,
		"worn": true, "equip_slot": 1})
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, Account: "slot-acct", Server: "test2",
		BotName: "Bheal", TrialID: "t", Guids: Guids{Bot: gHire}, Player: "Acmd",
		SessionPath: filepath.Join(t.TempDir(), "bench-sessions.json"), GrantPath: grantPath}
	rep.noteHire("Bheal", gHire)
	problems := r.trialTeardown(context.Background(), rep, "t")
	for _, line := range sent {
		if !strings.Contains(strings.ToLower(line), "bheal") {
			continue
		}
		for _, prefix := range []string{".tb gear", ".tb unequip", ".tb equip", ".tb removeitem", ".tb logout"} {
			if strings.HasPrefix(line, prefix) {
				t.Fatalf("a session the bench does not own must get no command, saw %q: %v", line, sent)
			}
		}
	}
	found := false
	for _, p := range problems {
		if strings.Contains(p, "items of Bheal not cleared") && strings.Contains(p, "left alone") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the unclearable session's items must be reported as left alone: %v", problems)
	}
}

// TestTeardownRestoresPlayerGearByNameItRecorded: the setup's player name can
// be known while the live status read fails (a transient read right after the
// gear moved). The teardown restores the record by that name instead of
// skipping it silently.
func TestTeardownRestoresPlayerGearByNameItRecorded(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear(0)
	trial := kitTrial("warrior", "dps", 40, "player_gear")
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("the kit must be given and worn first: %v", row)
	}
	if gw.wornEntry(0) != 7922 {
		t.Fatalf("the kit must be worn first, slot0=%d", gw.wornEntry(0))
	}
	rec0, rerr := loadPlayerGear(s.playerGearPathOf(rep))
	if rerr != nil || len(rec0.Moves) == 0 {
		t.Fatalf("the kit move must be recorded, moves=%v err=%v", rec0.Moves, rerr)
	}
	// The live status read fails at teardown, and the setup never read the
	// player's guid: only the name the setup used names the record.
	gw.f.errCodes["status"] = []int{-32000}
	rep.Guids.Player = ""
	rep.Player = gw.sfPlayer()
	r := &Runner{Client: rep.Client, Ledger: rep.Ledger, Server: "test2", TeardownPoll: time.Millisecond}
	r.tbRunner = gw.sf.runner
	problems := r.trialTeardown(context.Background(), rep, "t")
	if len(problems) > 0 {
		t.Fatalf("the gear the bench moved must be restored by its recorded name: %v", problems)
	}
	if got := gw.bagUnits(7922); got != 0 {
		t.Fatalf("the given kit copy must be removed by its recorded instance, bags=%d", got)
	}
	if got := gw.wornEntry(0); got != 0 {
		t.Fatalf("the kit piece must be taken off, slot0=%d", got)
	}
}

// TestGrantJournalIsKeyedByTheBenchCharacter: two slot players of one server
// share its bot_pool, so the pool bot's journal must not be hidden under the
// slot player's name. The journal of the character is written by one player's
// run and read by the next player's.
func TestGrantJournalIsKeyedByTheBenchCharacter(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	first := &Provisioner{Server: "test2", Player: "Aplayer", GrantPerCharacter: true}
	second := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	rec := ItemGrant{Server: "test2", Character: "Dru", Item: 9420,
		GUID: "00000000000000000000000000000009", Units: 1, Baseline: 0, Grant: 9001,
		Worn: true, EquipSlot: 1}
	if err := first.grantsFor("Dru").add([]ItemGrant{rec}); err != nil {
		t.Fatalf("the first player's run must record the pool bot's kit: %v", err)
	}
	got, err := second.grantsFor("Dru").forCharacter("test2", "Dru")
	if err != nil || len(got) != 1 || got[0].GUID != rec.GUID {
		t.Fatalf("the next player's run must see the pool bot's records: %v %+v", err, got)
	}
	// The old key (the slot player) holds none of it: that is why the records
	// were invisible before.
	if recs, rerr := (&grantFile{path: GrantPathFor("test2", "Bplayer")}).forCharacter("test2", "Dru"); rerr != nil || len(recs) != 0 {
		t.Fatalf("the slot player's journal must not hold the pool bot's records: %v %+v", rerr, recs)
	}
	if GrantPathFor("test2", "Dru") == GrantPathFor("test2", "Bplayer") {
		t.Fatal("the journal key must name the bench character, not the slot player")
	}
}

// TestTrialTeardownResetsTheRunBaseline: one trial is one run for the item
// baseline. A runner reused for the next CLI trial must not carry this
// trial's given set or the counts read before its gives, or the next clear
// acts on units that trial never gave.
func TestTrialTeardownResetsTheRunBaseline(t *testing.T) {
	s, _ := newSetupFake(t)
	r := teardownRunner(s)
	baseline := NewRunBaseline()
	baseline.MarkStart("Bheal", "")
	baseline.Prime("Bheal", map[uint32]int{1708: 3})
	baseline.MarkGiven("Bheal", 1708)
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, Server: "test2", TrialID: "t",
		Account: "slot-acct", SessionPath: filepath.Join(t.TempDir(), "bench-sessions.json"),
		RunBaseline: baseline}
	_ = r.trialTeardown(context.Background(), rep, "t")
	if got := baseline.Given("Bheal"); len(got) != 0 {
		t.Fatalf("the next trial must start with no given set, got %v", got)
	}
	if baseline.Started("Bheal") {
		t.Fatal("the next trial must take its own run start")
	}
	if _, ok := baseline.At("Bheal", 1708); ok {
		t.Fatal("the next trial must read its own baseline counts")
	}
}

// TestPlayerGearRetryPinsTheLostGivesInstance: a give whose answer was lost
// left its "given" move without an instance. The retry finds the copy in the
// bags; that instance must go on the same move, or the teardown can only fail
// closed and the item stays.
func TestPlayerGearRetryPinsTheLostGivesInstance(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear(0)
	path := s.playerGearPathOf(rep)
	// The first attempt's give landed (the bags hold a copy) but its answer
	// was lost: the move is on disk without an instance.
	st, err := loadPlayerGear(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Server, st.Player = "test2", gw.sfPlayer()
	st.addMove(playerGearMove{Slot: 0, Entry: 7922, Kind: "given", Units: 1})
	gw.mu.Lock()
	givenGUID := gw.newGUIDLocked()
	gw.bags = append(gw.bags, gearPiece{entry: 7922, guid: givenGUID, count: 1})
	gw.mu.Unlock()
	if err := st.save(path); err != nil {
		t.Fatal(err)
	}
	trial := kitTrial("warrior", "dps", 40, "player_gear")
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("the retry must wear the copy it found: %v", row)
	}
	rec, err := loadPlayerGear(path)
	if err != nil {
		t.Fatal(err)
	}
	pinned := ""
	for _, mv := range rec.Moves {
		if mv.Kind == "given" && mv.Slot == 0 {
			pinned += mv.GUID
		}
	}
	if pinned != itemCounter(givenGUID) {
		t.Fatalf("the lost give's move must name the instance in the bags (%s), record: %+v", itemCounter(givenGUID), rec.Moves)
	}
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("the teardown must remove the pinned copy: %v", problems)
	}
	if got := gw.bagUnits(7922); got != 0 {
		t.Fatalf("the given copy must be gone, bags hold %d", got)
	}
	if got := gw.wornEntry(0); got != 0 {
		t.Fatalf("the kit piece must be off again, slot0=%d", got)
	}
}

// TestLeftoverSessionOfAnotherMasterIsForeign: the login path proves the
// leftover session against the bench's own master too, so another player's
// session is left alone (round 9's benchOwned rule, one gate).
func TestLeftoverSessionOfAnotherMasterIsForeign(t *testing.T) {
	s, _ := newSetupFake(t)
	prov := levelProv(s)
	prov.Server = "test2"
	prov.Account = "slot-acct"
	prov.SessionPath = filepath.Join(t.TempDir(), "bench-sessions.json")
	prov.Timeout = 5 * time.Second
	prov.LogoutWait, prov.LogoutPoll = 10*time.Millisecond, time.Millisecond
	seedBenchSession(t, prov.SessionPath, BenchSession{Server: "test2", Account: "slot-acct",
		Character: "Dru", GUID: "0x0000000000000002", Master: "Somemaster", Process: benchProcess,
		At: time.Now().UTC().Format(time.RFC3339)})
	s.scriptTB(".tb login Dru", "TortoiseBots: Dru not logged in: that bot is already logged in or loading.")
	partyN(s, 6, "Atank", "Dru")
	res := prov.loginPoolBot(context.Background(), "Dru")
	if !strings.Contains(res.foreign, "names Somemaster as the login's master, not Atank") {
		t.Fatalf("another player's leftover session must be foreign to this bench: %q (lines=%v err=%v leftover=%q leftAlone=%q)",
			res.foreign, res.lines, res.err, res.leftover, res.leftAlone)
	}
}

// TestKitRestoreWithoutARecordedSlotTouchesNothing: a displaced piece whose
// record names no slot cannot be put back with a blind equip-by-guid — the
// module would move whatever holds the piece's natural slot. The restore
// leaves it alone and reports it.
func TestKitRestoreWithoutARecordedSlotTouchesNothing(t *testing.T) {
	prov, _, bags := bagProv(t)
	// The hire's own piece (the displaced one) is in the bags, and an
	// unrelated replacement holds the slot it belongs in.
	bags.mu.Lock()
	own := bags.newItemLocked(5555, 255, 20, 1, false)
	bags.inv[5555] = 1
	bags.itemSlot[5555] = 0
	bags.mu.Unlock()
	bags.setWorn(0, 7777)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 9420,
		"guid": "00000000000000000000000000000009", "units": 1, "baseline": 0, "grant": 9001,
		"worn": false, "displaced": own.guid})
	ok, notes := prov.restoreKitWear(context.Background(), "Bheal")
	if ok {
		t.Fatalf("a piece with no recorded slot must not be called restored: %v", notes)
	}
	if got := bags.seen(".tb equip"); len(got) != 0 {
		t.Fatalf("nothing may be equipped without a recorded slot to prove free: %v", got)
	}
	if got := bags.wornAt(0); got != 7777 {
		t.Fatalf("the piece holding the slot must not move, slot0=%d", got)
	}
	joined := strings.Join(notes, "; ")
	if !strings.Contains(joined, "no recorded slot") {
		t.Fatalf("the refusal must say why: %q", joined)
	}
}

// TestEarlierRemovalWithALostAnswerIsNeverClaimedTwice: when the module
// applies a removal and its answer is lost, the units may be gone. Keeping the
// record's full allowance would let the next run remove units the give never
// created (the count is read again and capped at the same allowance), so the
// record is retired and the units above the baseline that stay are never
// claimed again.
func TestEarlierRemovalWithALostAnswerIsNeverClaimedTwice(t *testing.T) {
	prov, s, bags := bagProv(t)
	prov.Run = "run-b"
	bags.set(1708, 20)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "1",
		"units": 10, "baseline": 0, "grant": 7001})
	// The first removal is applied by the module and its answer is lost.
	inner := s.runner.bot
	var removals atomic.Int32
	s.runner.bot = func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		res, err := inner(ctx, line, waitMS, maxLines)
		if strings.HasPrefix(line, ".tb removeitem") && removals.Add(1) == 1 {
			return res, errors.New("timed out after 20s: the call was aborted and the connection is closed")
		}
		return res, err
	}
	unproven, notes, err := prov.clearEarlierRun(context.Background(), "Bheal")
	if err != nil {
		t.Fatalf("the run start must not fail on a lost removal answer: %v", err)
	}
	if len(unproven) != 1 || unproven[0] != 1708 {
		t.Fatalf("the item whose removal answer was lost must be unproven: %v %v", unproven, notes)
	}
	grants, gerr := prov.grants().forCharacter("test2", "Bheal")
	if gerr != nil {
		t.Fatal(gerr)
	}
	pending, perr := prov.grants().pendingFor("test2", "Bheal")
	if perr != nil {
		t.Fatal(perr)
	}
	if len(grants) != 0 || len(pending) != 0 {
		t.Fatalf("a lost removal answer must retire the record, not keep its allowance: %+v %+v", grants, pending)
	}
	// The next run claims nothing: the units that stay are its baseline.
	next := &Provisioner{Client: prov.Client, TB: prov.TB, Server: "test2", Player: "Atank",
		GrantPath: prov.GrantPath, Baseline: NewRunBaseline(), Run: "run-c"}
	unproven2, notes2, err2 := next.clearEarlierRun(context.Background(), "Bheal")
	if err2 != nil || len(unproven2) != 0 {
		t.Fatalf("the next run must have nothing left to claim: %v %v %v", err2, unproven2, notes2)
	}
	if got := len(bags.seen(".tb removeitem")); got != 1 {
		t.Fatalf("the next run must send no second removal, saw %d: %v", got, bags.seen(".tb removeitem"))
	}
	if got := bags.count(1708); got != 10 {
		t.Fatalf("the units no record proves must stay, bags=%d", got)
	}
}

// TestLegacyJournalIsAdoptedByTheCharactersJournal: a release before the
// per-character key wrote a crashed run's hire records into the slot player's
// journal. The first time the character's own journal is opened, those records
// move there, so the leftovers are cleared instead of becoming a baseline.
func TestLegacyJournalIsAdoptedByTheCharactersJournal(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	legacy := legacyGrantPathFor("test2", "Aplayer")
	rec := ItemGrant{Server: "test2", Character: "Dru", Item: 9420,
		GUID: "00000000000000000000000000000009", Units: 1, Baseline: 0, Grant: 9001,
		Worn: true, EquipSlot: 1}
	if err := (&grantFile{path: legacy}).add([]ItemGrant{rec}); err != nil {
		t.Fatal(err)
	}
	prov := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	got, err := prov.grantsFor("Dru").forCharacter("test2", "Dru")
	if err != nil || len(got) != 1 || got[0].GUID != rec.GUID {
		t.Fatalf("the upgrade must adopt the older journal's records for the character: %v %+v", err, got)
	}
	if left, lerr := (&grantFile{path: legacy}).forCharacter("test2", "Dru"); lerr != nil || len(left) != 0 {
		t.Fatalf("the older journal must not keep the moved records: %v %+v", lerr, left)
	}
}

// TestTrialFailureKeepsTheTeardownProblems: a trial that fails after its
// teardown (a scoring or report error) must still return the teardown problem,
// or the caller cannot see that its slot was left dirty.
func TestTrialFailureKeepsTheTeardownProblems(t *testing.T) {
	cause := errors.New("scoring failed")
	err := trialFailure("t", cause, []string{"items of Bheal not cleared: left alone"}, map[string]string{"Bheal": "items not cleared"})
	var td *TeardownUnproven
	if !errors.As(err, &td) {
		t.Fatalf("a failed trial with an unproven teardown must keep the teardown error: %v", err)
	}
	if !errors.Is(err, cause) && td.Cause != cause {
		t.Fatalf("the teardown error must carry the failure as its cause: %v", err)
	}
	if !strings.Contains(td.Error(), "items of Bheal not cleared") || !strings.Contains(td.Error(), "scoring failed") {
		t.Fatalf("the error must name both the teardown problem and the failure: %v", td)
	}
	if got := trialFailure("t", cause, nil, nil); got != cause {
		t.Fatalf("a clean teardown keeps the plain failure: %v", got)
	}
}
