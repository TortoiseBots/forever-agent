package objects

// ForeverCore 0.1.40 writes two ActivePlayerData totals that 0.1.39.1 never set: UiHitModifier and
// UiSpellHitModifier, the floats the character sheet shows (StatSystem.cpp: UpdateMeleeHitChances and
// UpdateSpellHitChances). Every equipment change recomputes the ratings, so they arrive in the same block as the
// slot change; before this round the block was left undecoded and the inventory went stale (forever-agent#348).
// These tests build that block from the core's own field table and prove it is walked to its end.

import (
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// activePlayerHitModifierBody builds an equipment change's ActivePlayerData values: the group 102 run's two +hit
// totals, TransmogMetadata (a main-hand swap stamps it, Player::SetVisibleItemSlot) and one InvSlots entry, in
// ActivePlayerData::WriteUpdate's order: the mask, the flush, the group 102 floats, TransmogMetadata's eleven bytes
// and its Locked bit flush, the group 166 presence bit and its flush, then the slots. The bits are the Classic ones
// 0.1.40's table produces: 118 and 119 for the totals, 166/168 for the metadata, 170 and 171+ for the slots.
func activePlayerHitModifierBody(hit, spellHit float32, slot int, guid wire.GUID) []byte {
	blocks := map[int]uint32{}
	set := func(bit int) { blocks[bit/32] |= 1 << uint(bit%32) }
	set(102) // the group the two +hit totals live in
	set(118) // UiHitModifier
	set(119) // UiSpellHitModifier
	set(166) // TransmogMetadata's group
	set(168) // its optional child
	set(170) // the InvSlots group
	set(171 + slot)
	b := wire.NewWriter()
	b.WriteU8(0) // no UpdateFieldFlag
	b.WriteU8(0) // the fragment id list did not change
	b.WriteU8(0x03)
	b.WriteU32(uint32(1) << uint(TypeActivePlayer))
	writeClassicMaskHeader(b, blocks)
	b.FlushBits()                 // the structure wrote no bits before its values
	b.WriteFloat32(hit)           // UiHitModifier
	b.WriteFloat32(spellHit)      // UiSpellHitModifier
	b.WriteU8(1)                  // SituationTrigger
	b.WriteU32(77)                // TransmogOutfitID
	b.WriteU8(2)                  // StampedOptionMainHand
	b.WriteU8(3)                  // StampedOptionOffHand
	b.WriteU32(0x3F800000)        // CostMod 1.0
	b.WriteBit(false)             // Locked
	b.FlushBits()                 // the metadata's own bit
	b.WriteBit(false)             // the group 166 optional presence bit
	b.FlushBits()                 // and its flush
	wire.WritePackedGUID(b, guid) // the slot
	return b.Bytes()
}

// TestActivePlayerUpdate0140HitModifiers proves the equipment change's block is walked: the slots and their values
// come out, and the block reports neither a lost slot update nor a skipped ActivePlayerData update.
func TestActivePlayerUpdate0140HitModifiers(t *testing.T) {
	u, err := ParseUpdateObjectForBuild(updateObjectPayload(apSelf, activePlayerHitModifierBody(3.5, 1.25, 15, apSword)), pinnedRealmBuild)
	if err != nil || len(u.Blocks) != 1 {
		t.Fatalf("ParseUpdateObjectForBuild: %v (%d blocks)", err, len(u.Blocks))
	}
	blk := u.Blocks[0]
	if !blk.ValuesComplete {
		t.Fatalf("the block was not consumed to its end (%d bytes left)", blk.Unparsed)
	}
	if blk.Info.InvSlotsUndecoded() || blk.Info.ActivePlayerSkipped() {
		t.Fatal("the equipment change was reported as losing its slots")
	}
	slots, ok := blk.Info.ChangedInvSlots()
	if !ok || len(slots) != 1 || slots[15] != apSword {
		t.Fatalf("the slots are %+v (%v)", slots, ok)
	}
}

// TestActivePlayerHitModifierBitsAreTheSameOnBothCores proves the two +hit totals need no per-core table: 0.1.39.1's
// ClassicActivePlayerDataBit maps TC 117 and 118 to the same Classic 118 and 119 that 0.1.40's does. The old core
// simply never wrote them; the new one does, which is the whole difference the decoder had to learn.
func TestActivePlayerHitModifierBitsAreTheSameOnBothCores(t *testing.T) {
	for _, f := range []struct {
		name  string
		tcBit uint32
		want  uint32
	}{
		{"UiHitModifier", 117, 118},
		{"UiSpellHitModifier", 118, 119},
	} {
		old := core70425ClassicBit(core01391ClassicBit(f.tcBit))
		now := core70425ClassicBit(core0140ClassicBit(f.tcBit))
		if old != f.want || now != f.want {
			t.Errorf("%s: 0.1.39.1 bit %d, 0.1.40 bit %d, want both %d", f.name, old, now, f.want)
		}
	}
}

// TestActivePlayerUpdateStillStalesANeighbouringUnknownField proves the fail-closed rule stays: bit 117
// (TransmogCostMinScalingLevel, the field right before the first +hit total) is still one this decoder cannot walk,
// so an update that names it next to the slots reports the lost slots.
func TestActivePlayerUpdateStillStalesANeighbouringUnknownField(t *testing.T) {
	blocks := map[int]uint32{}
	set := func(bit int) { blocks[bit/32] |= 1 << uint(bit%32) }
	set(102) // the group TransmogCostMinScalingLevel lives in
	set(117) // TransmogCostMinScalingLevel, not walked
	set(170) // the InvSlots group
	set(171 + 15)
	b := wire.NewWriter()
	b.WriteU8(0)
	b.WriteU8(0)
	b.WriteU8(0x03)
	b.WriteU32(uint32(1) << uint(TypeActivePlayer))
	writeClassicMaskHeader(b, blocks)
	b.FlushBits()
	b.WriteU32(0) // TransmogCostMinScalingLevel
	wire.WritePackedGUID(b, apSword)
	u, err := ParseUpdateObjectForBuild(updateObjectPayload(apSelf, b.Bytes()), pinnedRealmBuild)
	if err != nil || len(u.Blocks) != 1 {
		t.Fatalf("ParseUpdateObjectForBuild: %v", err)
	}
	blk := u.Blocks[0]
	if blk.ValuesComplete {
		t.Fatal("an update with an undecoded field reports complete")
	}
	if !blk.Info.InvSlotsUndecoded() {
		t.Fatal("slots next to an undecoded field were lost silently")
	}
	if slots, ok := blk.Info.ChangedInvSlots(); ok {
		t.Fatalf("an undecoded update carried slots %+v", slots)
	}
}

// TestActivePlayerUpdateHitMaskWithoutValuesLosesItsSlots proves a body whose mask names the two +hit totals and the
// slots but ends before their values reports the slots lost instead of being dropped whole: an update the decoder
// cannot finish must never leave the old slot positions eligible for inventory actions (forever-agent#348).
func TestActivePlayerUpdateHitMaskWithoutValuesLosesItsSlots(t *testing.T) {
	blocks := map[int]uint32{}
	set := func(bit int) { blocks[bit/32] |= 1 << uint(bit%32) }
	set(102) // the group the two +hit totals live in
	set(118) // UiHitModifier
	set(119) // UiSpellHitModifier
	set(170) // the InvSlots group
	set(171 + 15)
	b := wire.NewWriter()
	b.WriteU8(0) // no UpdateFieldFlag
	b.WriteU8(0) // the fragment id list did not change
	b.WriteU8(0x03)
	b.WriteU32(uint32(1) << uint(TypeActivePlayer))
	writeClassicMaskHeader(b, blocks)
	b.FlushBits() // the structure wrote no bits before its values, and the values stop right here
	u, err := ParseUpdateObjectForBuild(updateObjectPayload(apSelf, b.Bytes()), pinnedRealmBuild)
	if err != nil || len(u.Blocks) != 1 {
		t.Fatalf("ParseUpdateObjectForBuild: %v", err)
	}
	blk := u.Blocks[0]
	if blk.ValuesComplete {
		t.Fatal("a body that ended before its values reports complete")
	}
	if !blk.Info.InvSlotsUndecoded() {
		t.Fatal("the slots of a body that ended before its values were lost silently")
	}
	if slots, ok := blk.Info.ChangedInvSlots(); ok {
		t.Fatalf("a body that ended before its values carried slots %+v", slots)
	}
}
