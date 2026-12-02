package live

// issue304_fix6_test.go: round 6 of PR #304. Every case here guards the bench's
// own rule (never remove, unequip or move anything it did not give): the
// earlier run's removal is capped at the units its records prove, the count is
// read again right before a removal, an unproved record fails closed, a worn
// copy is taken off only by a GUID a record names, and the readiness
// row/limits of the player side are exact. The ownership cases moved to
// issue304_fix8_test.go when round 8 decided ownership once, before any
// provisioning command.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command"
	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// TestBenchStartCapsTheRemovalAtTheEarlierRecordsUnits: an earlier give's
// record proves 20 units on a zero baseline, while the character carries 25
// (five arrived by loot or mail after the give). The run start may remove only
// the 20 units the record proves and must retire the record; the five units no
// record names stay and become this run's baseline.
func TestBenchStartCapsTheRemovalAtTheEarlierRecordsUnits(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Run = "run-b"
	bags.set(1708, 25)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "1",
		"units": 20, "baseline": 0, "grant": 7004})
	if err := prov.benchStart(context.Background(), "Bheal", []uint32{1708}); err != nil {
		t.Fatalf("the run start must clear the units the record proves: %v", err)
	}
	if got := bags.count(1708); got != 5 {
		t.Fatalf("only the record's 20 units may go; the five no record names must stay, bags=%d want 5", got)
	}
	got := bags.seen(".tb removeitem")
	if len(got) != 1 || got[0] != ".tb removeitem Bheal 1708 20" {
		t.Fatalf("exactly the record's 20 units may be removed, saw %v", got)
	}
	if left := readGrants(t, prov.GrantPath); len(left) != 0 {
		t.Fatalf("the cleared record must be retired: %+v", left)
	}
}

// TestBenchClearReportsACountTheRemovalDidNotExplain: units leave the item
// while the removal is in flight (a use the instance destroy did not make).
// The count read before the removal no longer matches what the removal did, so
// the clear reports it UNVERIFIED rather than claiming the baseline is back.
func TestBenchClearReportsACountTheRemovalDidNotExplain(t *testing.T) {
	prov, s, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	bags.set(1708, 5) // the run baseline
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatal(err)
	}
	inner := s.tbFn
	var mu sync.Mutex
	drank := false
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb removeitem Bheal guid") {
			mu.Lock()
			first := !drank
			drank = true
			mu.Unlock()
			if first {
				// The hire drinks five units while the removal is sent.
				bags.consume(1708, 5)
			}
		}
		return inner(line)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok {
		t.Fatalf("a count the removal did not explain must not read clean: %q", ev)
	}
	if !strings.Contains(ev, "UNVERIFIED") {
		t.Fatalf("the reason must say the removal is unverified: %q", ev)
	}
	if got := len(bags.seen(".tb removeitem")); got != 1 {
		t.Fatalf("exactly one removal may go out, saw %d: %v", got, bags.seen(".tb removeitem"))
	}
}

// TestBenchStartStopsOnALegacyRecordBesideAProvedOne: one record for the item
// names its units and another does not. The unproved record is not retired on
// the proved one's word: nothing is removed or given, both stay.
func TestBenchStartStopsOnALegacyRecordBesideAProvedOne(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Run = "run-b"
	bags.set(1708, 20)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "1",
		"units": 20, "baseline": 0, "grant": 7006})
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "2", "grant": 7007})
	_, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20)
	if err == nil || !strings.Contains(err.Error(), "polluted baseline: Bheal item 1708") {
		t.Fatalf("a record that names no units beside a proved one must stop the give: %v", err)
	}
	if got := bags.count(1708); got != 20 {
		t.Fatalf("nothing may be removed on an unproved record, bags=%d want 20", got)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("no removal may go out for the item: %v", got)
	}
	if got := bags.seen(".tb additem"); len(got) != 0 {
		t.Fatalf("nothing may be given over an unproved record: %v", got)
	}
	if left := readGrants(t, prov.GrantPath); len(left) != 2 {
		t.Fatalf("both records must stay for a human: %+v", left)
	}
}

// TestNegativeBaselineRecordFailsClosed: a record whose baseline is negative
// names no state a character can have. It must be refused before any count is
// read or anything removed, never read as "remove everything".
func TestNegativeBaselineRecordFailsClosed(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Run = "run-b"
	bags.set(1708, 5)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "1",
		"units": 20, "baseline": -5, "grant": 7008})
	_, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20)
	if err == nil {
		t.Fatalf("a negative-baseline record must stop the give")
	}
	if got := bags.count(1708); got != 5 {
		t.Fatalf("nothing may be removed on a negative baseline, bags=%d want 5", got)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("no removal may go out for a negative-baseline record: %v", got)
	}
	if got := bags.seen(".tb additem"); len(got) != 0 {
		t.Fatalf("nothing may be given over a negative-baseline record: %v", got)
	}
	if left := readGrants(t, prov.GrantPath); len(left) != 1 {
		t.Fatalf("the corrupt record must stay: %+v", left)
	}
}

// TestWornCopyNoRecordNamesIsNotTakenOff: an earlier give's answer was lost (a
// pending record names no instance) and the character wears more copies of the
// item than its baseline. The bench cannot prove which worn copy the give put
// on, so it must take none off: the item is left unproven and the records stay.
func TestWornCopyNoRecordNamesIsNotTakenOff(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Run = "run-b"
	bags.set(7720, 2)
	bags.setWorn(10, 7720)
	bags.setWorn(11, 7720)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 7720,
		"units": 4, "baseline": 1, "grant": 7009, "pending": true})
	_, err := prov.giveItem(context.Background(), "Bheal", "Whitemane's Chapeau", 7720, 1)
	if err == nil || !strings.Contains(err.Error(), "polluted baseline: Bheal item 7720") {
		t.Fatalf("a worn copy no record names must leave the item unproven: %v", err)
	}
	if got := bags.seen(".tb unequip"); len(got) != 0 {
		t.Fatalf("no worn copy may be taken off without a record's GUID: %v", got)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("nothing may be removed while the bags cannot cover the units: %v", got)
	}
	if got := bags.wornAt(10); got != 7720 {
		t.Fatalf("the worn copy in slot 10 must stay, slot10=%d", got)
	}
	if got := bags.wornAt(11); got != 7720 {
		t.Fatalf("the worn copy in slot 11 must stay, slot11=%d", got)
	}
	pending, perr := prov.grants().pendingFor("test2", "Bheal")
	if perr != nil {
		t.Fatal(perr)
	}
	if len(pending) != 1 {
		t.Fatalf("the unproved pending record must stay: %+v", pending)
	}
}

// hangingTB is a module that never answers: it waits for the caller's deadline.
type hangingTB struct{}

func (hangingTB) Run(ctx context.Context, _ string, _ command.Options) (*command.Reply, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestEnsureAwakeBoundsItsStateRead: `.tb state` must be sent on the
// provisioner's own bounded context, so a module that never answers cannot hang
// the step.
func TestEnsureAwakeBoundsItsStateRead(t *testing.T) {
	prov := &Provisioner{TB: tbcmd.NewClient(hangingTB{}), Ledger: NewLedger(""),
		Timeout: 100 * time.Millisecond}
	done := make(chan struct{})
	go func() {
		defer close(done)
		prov.ensureAwake(context.Background(), "Bheal")
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ensureAwake's .tb state read has no deadline")
	}
}

// TestPlayerGearWaitIsNotASecondPlayerStateRow: the pre-setup readiness check
// writes the only player_state row. A fight that starts before the gear rows
// fails the gear rows themselves, never by appending player_state again.
func TestPlayerGearWaitIsNotASecondPlayerStateRow(t *testing.T) {
	s, f := newSetupFake(t)
	setup, rep := preflightSetup(t, s)
	f.statusFn = func() map[string]any {
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": 2000, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": false, "in_combat": true}
	}
	trial := map[string]any{"player": map[string]any{"class": "warrior", "level": float64(40), "gear": "tier"}}
	rows := setup.playerGearRows(context.Background(), rep, trial, map[string]bool{"player_gear": true})
	if len(rows) != 1 {
		t.Fatalf("the failed wait must be the gear row, got %v", rows)
	}
	if id := strOf(rows[0]["id"]); id == "player_state" {
		t.Fatalf("the gear wait must not append a second player_state row: %v", rows)
	}
	if id := strOf(rows[0]["id"]); id != "player_gear" || rowOK(rows[0]) {
		t.Fatalf("the fight must fail player_gear: %v", rows)
	}
}

// TestPlayerAtOneHealthIsNotDead: the status' dead flag is death. A live
// character at 1 health is alive; `.revive` is not sent and the readiness row
// passes.
func TestPlayerAtOneHealthIsNotDead(t *testing.T) {
	s, f := newSetupFake(t)
	f.statusFn = func() map[string]any {
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": 1, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": false, "in_combat": false}
	}
	setup, rep := preflightSetup(t, s)
	row := setup.ensurePlayerReady(context.Background(), rep)
	if row == nil || !rowOK(row) {
		t.Fatalf("a live player at 1 health must pass the readiness row: %v", row)
	}
	for _, line := range f.gmLines() {
		if line == ".revive" {
			t.Fatalf("a live player must not be revived: %v", f.gmLines())
		}
	}
}
