package live

// playergear_test.go: the player's tier kit is worn through the test kit's
// `.tb equip` (the module reads the slot back inside the server), because this
// client does not decode the core's equipment update: after its own move the
// equipment snapshot can only guess and then mark the slot pending for the
// session. `player_gear` therefore proves each piece by the module's own
// answer, remembers its own moves (playergear.go) so a later trial does not
// add a second copy, and `player_no_shield` takes the off-hand piece off by its
// own instance GUID (`.tb unequip ... guid`) and proves it in the bags.

import (
	"context"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/trials/gear"
)

func TestPlayerGearEquipsTheKitThroughTheModule(t *testing.T) {
	gw := newGearFakeWorld(t)
	gw.equipped[16] = 9404 // the character's own shield, displaced by a two-hander
	s, rep := gearTestSetup(gw)
	trial := warriorTierTrial()
	rows := s.playerGearRows(context.Background(), rep, trial, wantedChecks(trial))
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2: %v", len(rows), rows)
	}
	if !rowOK(rows[0]) || strOf(rows[0]["id"]) != "player_gear" {
		t.Fatalf("player_gear failed: %v", rows[0])
	}
	player, _ := trial["player"].(map[string]any)
	kit, _, _ := gear.PickKit(player)
	if got := len(gw.tbEquips()); got != len(kit) {
		t.Fatalf("every kit piece must be equipped through .tb equip: %d of %d (%v)", got, len(kit), gw.tbLines)
	}
	st, err := loadPlayerGear(s.playerGearPathOf(rep))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Worn) != len(kit) {
		t.Fatalf("the bench must record every piece it put on: %+v", st)
	}
	if len(gw.learned) == 0 {
		t.Fatalf("the kit's proficiencies must be learned first: %v", gw.tbLines)
	}
}

// The same kit on a later trial: the snapshot cannot prove the pieces (this
// client lost their slots), but the bench's own record does, so no second copy
// is ever equipped.
func TestPlayerGearDoesNotRepeatItsOwnMove(t *testing.T) {
	gw := newGearFakeWorld(t)
	s, rep := gearTestSetup(gw)
	trial := warriorTierTrial()
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("first trial: %v", row)
	}
	first := len(gw.tbEquips())
	// The client cannot see its own moves: the equipment snapshot is empty and
	// every slot the bench touched reads pending.
	gw.mu.Lock()
	gw.equipped = map[int]int32{}
	gw.eqGUID = map[int]string{}
	gw.pending = []int{0, 1, 2, 4, 5, 6, 7, 8, 14, 15, 16}
	gw.mu.Unlock()
	row := s.ensurePlayerGear(context.Background(), rep, trial)
	if !rowOK(row) {
		t.Fatalf("second trial must pass on the bench's record: %v", row)
	}
	if got := len(gw.tbEquips()); got != first {
		t.Fatalf("the record must stop a second equip, saw %d -> %d (%v)", first, got, gw.tbLines)
	}
	if !strings.Contains(rowEvidence(row), "already recorded") {
		t.Fatalf("the row must say the record stood in for the read: %q", rowEvidence(row))
	}
}

// A piece the login snapshot proves worn needs no move at all.
func TestPlayerGearSkipsAPieceTheSnapshotProvesWorn(t *testing.T) {
	gw := newGearFakeWorld(t)
	trial := warriorTierTrial()
	player, _ := trial["player"].(map[string]any)
	kit, _, _ := gear.PickKit(player)
	if len(kit) == 0 {
		t.Fatal("no warrior kit")
	}
	head := kit[0]
	gw.equipped[kitSlotIndex(head.Slot)] = int32(head.Entry)
	s, rep := gearTestSetup(gw)
	if row := s.ensurePlayerGear(context.Background(), rep, trial); !rowOK(row) {
		t.Fatalf("the kit must provision: %v", row)
	}
	if got := len(gw.tbEquips()); got != len(kit)-1 {
		t.Fatalf("only the pieces the snapshot misses may be equipped: %d of %d (%v)", got, len(kit)-1, gw.tbLines)
	}
}

// A module refusal is the row's failure, with the module's own reason.
func TestPlayerGearFailsOnAModuleRefusal(t *testing.T) {
	gw := newGearFakeWorld(t)
	gw.equipWhy = "EQUIP_ERR_CANT_EQUIP_SKILL"
	s, rep := gearTestSetup(gw)
	row := s.ensurePlayerGear(context.Background(), rep, warriorTierTrial())
	if rowOK(row) || !strings.Contains(rowEvidence(row), "EQUIP_ERR_CANT_EQUIP_SKILL") {
		t.Fatalf("a refused equip must fail the row with the module's reason: %v", row)
	}
	if st, _ := loadPlayerGear(s.playerGearPathOf(rep)); len(st.Worn) != 0 {
		t.Fatalf("a refused move may not be recorded: %+v", st)
	}
}

// The off-hand piece the snapshot shows is taken off by its own instance GUID,
// and the bag row proves where it went. The slot then reads pending (the
// client's own move), which the bench's record covers.
func TestPlayerNoShieldTakesTheOffHandOffByInstance(t *testing.T) {
	gw := newGearFakeWorld(t)
	gw.equipped[16] = 9404
	s, rep := gearTestSetup(gw)
	row := s.playerNoShield(context.Background(), rep)
	if !rowOK(row) {
		t.Fatalf("the off-hand piece must be taken off and proved in the bags: %v", row)
	}
	if got := gw.wornAt(16); got != 0 {
		t.Fatalf("slot 16 must be empty, holds %d", got)
	}
	line := ""
	for _, l := range gw.tbLines {
		if strings.HasPrefix(l, ".tb unequip ") {
			line = l
		}
	}
	if line == "" || !strings.Contains(line, " guid ") {
		t.Fatalf("the piece must be unequipped by its instance, saw %v", gw.tbLines)
	}
	st, _ := loadPlayerGear(s.playerGearPathOf(rep))
	if !st.OffHandEmpty {
		t.Fatalf("the bench must record the empty off-hand: %+v", st)
	}
	// A later trial reads the record instead of the (now pending) slot.
	gw.mu.Lock()
	gw.pending = []int{16}
	gw.mu.Unlock()
	if row := s.playerNoShield(context.Background(), rep); !rowOK(row) {
		t.Fatalf("the record must stand in for the pending slot: %v", row)
	}
}

// A slot the client can only guess at, with no record of the bench emptying
// it, fails closed: an empty-looking view is not the server's word.
func TestPlayerNoShieldFailsClosedWithoutProof(t *testing.T) {
	gw := newGearFakeWorld(t)
	gw.pending = []int{16}
	s, rep := gearTestSetup(gw)
	row := s.playerNoShield(context.Background(), rep)
	if rowOK(row) || !strings.Contains(rowEvidence(row), "UNVERIFIED") {
		t.Fatalf("a pending off-hand move with no record must fail closed: %v", row)
	}
	gw.mu.Lock()
	gw.pending = nil
	gw.equipped[16] = 9404
	gw.eqUnconfirmed[16] = true
	gw.mu.Unlock()
	row = s.playerNoShield(context.Background(), rep)
	if rowOK(row) || !strings.Contains(rowEvidence(row), "unconfirmed") {
		t.Fatalf("an unconfirmed off-hand row cannot name its instance: %v", row)
	}
}

// The unequip's answer alone is not the proof: the instance must show in the
// bags, else the row is unproven and nothing is recorded.
func TestPlayerNoShieldNeedsTheInstanceInTheBags(t *testing.T) {
	gw := newGearFakeWorld(t)
	gw.equipped[16] = 9404
	gw.noOffHandBag = true
	s, rep := gearTestSetup(gw)
	row := s.playerNoShield(context.Background(), rep)
	if rowOK(row) || !strings.Contains(rowEvidence(row), "no bag row names instance") {
		t.Fatalf("a move the bags do not show must fail closed: %v", row)
	}
	if st, _ := loadPlayerGear(s.playerGearPathOf(rep)); st.OffHandEmpty {
		t.Fatalf("nothing may be recorded for an unproven move: %+v", st)
	}
}

// The no-shield kit leaves the shield out: neither its item nor its
// proficiency may be sent, and the two-hander is the piece that clears slot 16.
func TestPlayerGearWithNoShieldAvoidsShieldKit(t *testing.T) {
	gw := newGearFakeWorld(t)
	gw.equipped[16] = 9404
	s, rep := gearTestSetup(gw)
	trial := map[string]any{
		"player": map[string]any{
			"class":       "warrior",
			"level":       float64(40),
			"forced_role": "tank",
			"gear":        "tier",
		},
		"setup_checks": []any{"player_gear", "player_no_shield"},
	}
	rows := s.playerGearRows(context.Background(), rep, trial, wantedChecks(trial))
	if len(rows) != 2 || !rowOK(rows[0]) || !rowOK(rows[1]) {
		t.Fatalf("rows = %v", rows)
	}
	for _, line := range gw.tbEquips() {
		if strings.Contains(line, " 9404") {
			t.Fatalf("a shield must not be equipped for a no-shield trial: %v", gw.tbLines)
		}
	}
	for _, sp := range gw.learned {
		if sp == 9116 {
			t.Fatalf("the shield proficiency must not be learned for a no-shield trial: %v", gw.learned)
		}
	}
	if got := gw.wornAt(16); got != 0 {
		t.Fatalf("slot 16 must be empty after the trial's gear, holds %d", got)
	}
}
