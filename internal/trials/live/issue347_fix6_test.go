package live

// issue347_fix6_test.go: PR #347 round 6, the HIGH of the 2026-12-02 sweep.
//
// The bench's player_no_shield step took the character's own shield (item
// 2362, instance 10) off slot 16 and the server put it into a backpack slot.
// The teardown then could not put it back: "put item 2362 back in slot 16: no
// confirmed bag position for item 2362 after 2s (0 placed bag row(s) of item
// 2362)" — the client's inventory never placed the piece, so the put-back never
// named a bag row. These tests replay that record: a bag position whose
// inventory row the client learns late, one it never places (the module's own
// instance form wears it), a twin slot from the module's named position, and
// the same record with no position at all (the old failure).

import (
	"context"
	"strings"
	"testing"
)

// gearLandingSource is the source of the last equip-family move the bench sent
// (the ledger's "source" field: the client row, or the module's position).
func gearLandingSource(t *testing.T, l *Ledger) string {
	t.Helper()
	rows := l.OfKind("equip")
	if len(rows) == 0 {
		t.Fatal("no equip was sent")
	}
	src, _ := rows[len(rows)-1]["source"].(string)
	return src
}

// shieldReplay is the round-6 HIGH's teardown input: the record's pre-trial
// snapshot names the character's own shield worn in the record's slot, the move
// says the bench took it off, and the server holds it in the bags at
// container/slot.
func shieldReplay(t *testing.T, gw *playerGearWorld, equipSlot, container, slot int) (*LiveSetup, *Repeat, string, playerGearState) {
	t.Helper()
	s, rep := gearSetup(gw)
	const entry = int32(2362)
	shield := gw.wear(equipSlot, entry)
	gw.unwear(equipSlot)
	gw.bagAt(shield, entry, container, slot)
	st := playerGearState{Server: "test2", Player: "Atank",
		SnapshotSet: true,
		Snapshot: map[string]playerGearPiece{
			slotKey(equipSlot): {Slot: equipSlot, Entry: int64(entry), GUID: shield},
		},
		Moves: []playerGearMove{{Slot: equipSlot, Entry: int64(entry), GUID: shield, Kind: "unequipped"}},
	}
	return s, rep, shield, st
}

// The HIGH replay: the server put the shield into backpack slot 38 (the
// evidence's character_inventory row) and the client's inventory learns the
// row a few reads after the module's answer. The put-back waits, finds the
// row the server reports, and wears instance 10 again in slot 16.
func TestPlayerGearPutsBackAPieceTheClientPlacesLate(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep, shield, st := shieldReplay(t, gw, 16, 255, 38)
	gw.lagBags(3)
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, diff := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if !ok || diff != "" {
		t.Fatalf("the shield must be put back: ev=%q ok=%v diff=%q", ev, ok, diff)
	}
	if gw.wornEntry(16) != 2362 || canonGUID(gw.wornGUID(16)) != canonGUID(shield) {
		t.Fatalf("slot 16 must wear instance %s again, holds %d (%s)", shield, gw.wornEntry(16), gw.wornGUID(16))
	}
	if gw.bagHasGUID(shield) {
		t.Fatalf("the shield must not stay in the bags")
	}
	if len(st.Moves) != 0 {
		t.Fatalf("the undone move must leave the record: %+v", st.Moves)
	}
	if src := gearLandingSource(t, rep.Ledger); src != "client row" {
		t.Fatalf("the equip must name the client's own row once it arrived, source=%q", src)
	}
}

// The HIGH replay when the client never places the piece: this run's landing
// (the module's own unequip answer, bag 0 slot 38) is used, the serve builds
// the swap from that server-named position, and the piece is worn again.
func TestPlayerGearPutsBackAPieceTheClientCannotPlace(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep, shield, st := shieldReplay(t, gw, 16, 255, 38)
	gw.lagBags(1000)
	io := s.playerGearIOOf(rep, "Atank")
	io.recordLanding(shield, 16, &gearLanding{Bag: 255, Slot: 38})
	ev, ok, diff := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if !ok || diff != "" {
		t.Fatalf("the landing must put the shield back: ev=%q ok=%v diff=%q", ev, ok, diff)
	}
	if gw.wornEntry(16) != 2362 || canonGUID(gw.wornGUID(16)) != canonGUID(shield) {
		t.Fatalf("slot 16 must wear instance %s again, holds %d (%s)", shield, gw.wornEntry(16), gw.wornGUID(16))
	}
	if gw.bagHasGUID(shield) {
		t.Fatalf("the shield must not stay in the bags")
	}
	if src := gearLandingSource(t, rep.Ledger); !strings.Contains(src, "module position 255/38") {
		t.Fatalf("the equip must use the module's own landing, source=%q", src)
	}
}

// The old failure, pinned: a record with no landing and an inventory that does
// not place the piece still fails closed with the evidence's own reason, and
// the move stays recorded for a later run. Nothing is destroyed.
func TestPlayerGearPutBackWithoutAnyPositionFailsClosed(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep, shield, st := shieldReplay(t, gw, 16, 255, 38)
	gw.lagBags(1000)
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, _ := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if ok {
		t.Fatalf("a put-back with no position must not report restored: %q", ev)
	}
	if !strings.Contains(ev, "no confirmed bag position for item 2362") {
		t.Fatalf("the evidence's own reason must be reported: %q", ev)
	}
	if len(st.Moves) != 1 {
		t.Fatalf("the unproved move must stay recorded: %+v", st.Moves)
	}
	if gw.wornEntry(16) != 0 {
		t.Fatalf("nothing may be worn in slot 16, holds %d", gw.wornEntry(16))
	}
	if !gw.bagHasGUID(shield) {
		t.Fatalf("the shield must stay in the bags")
	}
}

// The same put-back for the other positions the server may choose: the first
// backpack slot (35 on this core's slot array; the Turtle layout wrote it as
// 23) and a worn bag's contents (container 30, index 2). Both are the client's
// own rows, so no landing is needed.
func TestPlayerGearPutsBackAPieceFromEveryBagPosition(t *testing.T) {
	for _, tc := range []struct {
		name      string
		container int
		slot      int
	}{
		{"first backpack slot", 255, 35},
		{"inside a worn bag", 30, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gw := newPlayerGearWorld(t)
			s, rep, shield, st := shieldReplay(t, gw, 16, tc.container, tc.slot)
			io := s.playerGearIOOf(rep, "Atank")
			ev, ok, diff := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
			if !ok || diff != "" {
				t.Fatalf("the shield must be put back: ev=%q ok=%v diff=%q", ev, ok, diff)
			}
			if gw.wornEntry(16) != 2362 || canonGUID(gw.wornGUID(16)) != canonGUID(shield) {
				t.Fatalf("slot 16 must wear instance %s, holds %d (%s)", shield, gw.wornEntry(16), gw.wornGUID(16))
			}
		})
	}
}

// A landing is only used while the server's position still belongs to the
// instance: a client read that places ANOTHER instance there means the
// position was reused, and the put-back must not swap that piece.
func TestPlayerGearPutBackRefusesAReusedLanding(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep, shield, st := shieldReplay(t, gw, 16, 255, 38)
	other := gw.putBagAt(159, 255, 38)
	io := s.playerGearIOOf(rep, "Atank")
	io.recordLanding(shield, 16, &gearLanding{Bag: 255, Slot: 38})
	// The landing is checked after the client read fails: hide the shield's own
	// row so placedBagRow cannot use it.
	gw.hideBag(shield)
	ev, ok, _ := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &st)
	if ok {
		t.Fatalf("a landing holding another instance must not be used: %q", ev)
	}
	if !gw.bagHasGUID(other) {
		t.Fatal("the piece at the landing must stay in place")
	}
	if gw.wornEntry(16) != 0 {
		t.Fatalf("nothing may be worn in slot 16, holds %d", gw.wornEntry(16))
	}
}

// The landing store is keyed by the one instance form and its slot, and it is
// per run (nothing is written to the journal).
func TestPlayerGearLandingIsRecordedAndFound(t *testing.T) {
	store := newGearLandings()
	store.set("0x700000000000000a", 16, &gearLanding{Bag: 255, Slot: 38})
	got := store.get("10", 16)
	if got == nil || got.Bag != 255 || got.Slot != 38 {
		t.Fatalf("the store must name the landing, got %+v", got)
	}
	if store.get("10", 10) != nil {
		t.Fatal("a landing belongs to its own slot only")
	}
	if store.get("11", 16) != nil {
		t.Fatal("a landing belongs to its own instance only")
	}
}

// The module's own landing is kept for this run: player_no_shield records the
// piece before the unequip, and the answer's bag/slot goes into the run's
// landing store before any later check can fail.
func TestPlayerNoShieldRecordsTheModuleLanding(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	const entry = int32(2362)
	own := gw.wear(16, entry)
	if row := s.playerNoShield(context.Background(), rep); !rowOK(row) {
		t.Fatalf("the off-hand must come off: %v", row)
	}
	got := rep.gearLandings().get(own, 16)
	if got == nil || got.Bag != 255 || got.Slot != 35 {
		t.Fatalf("the run must keep the module's bag 0 slot 35, got %+v", got)
	}
}
