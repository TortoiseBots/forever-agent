package objects

// ForeverCore 0.1.40's equipment-change update becomes a stat recompute: Player::_ApplyItemMods runs after the slot
// change, so Player::UpdateAllStats writes the melee expertise, the healing-done modifier, the per-school damage-done
// arrays and one or more CombatRatings entries into the same ActivePlayerData block as the changed InvSlots. The live
// 2026-12-03 smoke named the fields (classic bits 67, 92, 321..326, 328..333 and 405) and every trial of the rerun
// stopped in setup with "inventory is stale". These tests build that block from the 0.1.40 field table and prove it is
// walked to its end; a neighbouring value of another width still keeps the fail-closed rule.

import (
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// activePlayerStatRunBody builds an equipment change's ActivePlayerData values the way 0.1.40 writes them on an equip:
// MainhandExpertise (classic 67), ModHealingDonePos (92), one InvSlots entry, the seven-element ModDamageDonePos and
// ModDamageDoneNeg arrays (320..326 and 327..333, written index by index), and CombatRatings[24] (405) after the
// buyback arrays. The bits are the ones the live smoke named.
func activePlayerStatRunBody(slot int, guid wire.GUID) []byte {
	blocks := map[int]uint32{}
	set := func(bit int) { blocks[bit/32] |= 1 << uint(bit%32) }
	set(70)  // the group MainhandExpertise belongs to
	set(67)  // MainhandExpertise
	set(92)  // ModHealingDonePos
	set(319) // the group the ModDamageDone arrays belong to
	for i := 1; i <= 6; i++ {
		set(320 + i) // ModDamageDonePos[1..6]
		set(327 + i) // ModDamageDoneNeg[1..6]
	}
	set(380) // the CombatRatings group
	set(381 + 24)
	set(170) // the InvSlots group
	set(171 + slot)
	b := wire.NewWriter()
	b.WriteU8(0) // no UpdateFieldFlag
	b.WriteU8(0) // the fragment id list did not change
	b.WriteU8(0x03)
	b.WriteU32(uint32(1) << uint(TypeActivePlayer))
	writeClassicMaskHeader(b, blocks)
	b.FlushBits()                 // the structure wrote no bits before its values
	b.WriteFloat32(11.5)          // MainhandExpertise
	b.WriteU32(42)                // ModHealingDonePos
	wire.WritePackedGUID(b, guid) // the slot
	for i := 1; i <= 6; i++ {
		b.WriteU32(uint32(100 + i)) // ModDamageDonePos[i]
		b.WriteU32(uint32(200 + i)) // ModDamageDoneNeg[i]
	}
	b.WriteU32(7) // CombatRatings[24]
	return b.Bytes()
}

// TestActivePlayerUpdate0140StatRunReadsTheSlots proves the live block is walked: the slot comes out and nothing is
// reported lost, so setup's inventory read can place the kit.
func TestActivePlayerUpdate0140StatRunReadsTheSlots(t *testing.T) {
	u, err := ParseUpdateObjectForBuild(updateObjectPayload(apSelf, activePlayerStatRunBody(15, apSword)), pinnedRealmBuild)
	if err != nil || len(u.Blocks) != 1 {
		t.Fatalf("ParseUpdateObjectForBuild: %v (%d blocks)", err, len(u.Blocks))
	}
	blk := u.Blocks[0]
	if !blk.ValuesComplete {
		t.Fatalf("the block was not consumed to its end (%d bytes left)", blk.Unparsed)
	}
	if blk.Info.InvSlotsUndecoded() || blk.Info.ActivePlayerSkipped() {
		t.Fatal("the stat recompute was reported as losing its slots")
	}
	slots, ok := blk.Info.ChangedInvSlots()
	if !ok || len(slots) != 1 || slots[15] != apSword {
		t.Fatalf("the slots are %+v (%v)", slots, ok)
	}
}

// TestActivePlayerUpdateBitVectorsStillLoseTheirSlots keeps the fail-closed rule for a neighbour of a different width:
// BitVectors (Classic 91) is a nested struct, not one 32-bit value, so a block that names it next to the slots is
// still undecoded and says its slots are lost.
func TestActivePlayerUpdateBitVectorsStillLoseTheirSlots(t *testing.T) {
	blocks := map[int]uint32{}
	set := func(bit int) { blocks[bit/32] |= 1 << uint(bit%32) }
	set(70)  // the group BitVectors lives in
	set(91)  // BitVectors, a nested struct
	set(170) // the InvSlots group
	set(171 + 15)
	b := wire.NewWriter()
	b.WriteU8(0)
	b.WriteU8(0)
	b.WriteU8(0x03)
	b.WriteU32(uint32(1) << uint(TypeActivePlayer))
	writeClassicMaskHeader(b, blocks)
	b.FlushBits()
	b.WriteU32(0) // BitVectors' first word, not enough for the struct
	wire.WritePackedGUID(b, apSword)
	u, err := ParseUpdateObjectForBuild(updateObjectPayload(apSelf, b.Bytes()), pinnedRealmBuild)
	if err != nil || len(u.Blocks) != 1 {
		t.Fatalf("ParseUpdateObjectForBuild: %v", err)
	}
	blk := u.Blocks[0]
	if blk.ValuesComplete {
		t.Fatal("an update with a nested struct reports complete")
	}
	if !blk.Info.InvSlotsUndecoded() {
		t.Fatal("slots next to BitVectors were lost silently")
	}
	if slots, ok := blk.Info.ChangedInvSlots(); ok {
		t.Fatalf("an undecoded update carried slots %+v", slots)
	}
}

// TestActivePlayerUpdateTruncatedTrailingStatsLoseTheirSlots proves the tail is checked too: a body whose mask names
// the trailing CombatRatings value and the slots, with every slot value present but the rating word missing, must
// report the slots lost instead of publishing them.
func TestActivePlayerUpdateTruncatedTrailingStatsLoseTheirSlots(t *testing.T) {
	blocks := map[int]uint32{}
	set := func(bit int) { blocks[bit/32] |= 1 << uint(bit%32) }
	set(70)
	set(67)  // MainhandExpertise, its value is present below
	set(380) // the CombatRatings group
	set(381 + 24)
	set(170) // the InvSlots group
	set(171 + 15)
	b := wire.NewWriter()
	b.WriteU8(0)
	b.WriteU8(0)
	b.WriteU8(0x03)
	b.WriteU32(uint32(1) << uint(TypeActivePlayer))
	writeClassicMaskHeader(b, blocks)
	b.FlushBits()
	b.WriteFloat32(11.5)             // MainhandExpertise
	wire.WritePackedGUID(b, apSword) // the slot
	// CombatRatings[24] is missing: the declared trailing value has no bytes.
	u, err := ParseUpdateObjectForBuild(updateObjectPayload(apSelf, b.Bytes()), pinnedRealmBuild)
	if err != nil || len(u.Blocks) != 1 {
		t.Fatalf("ParseUpdateObjectForBuild: %v (%d blocks)", err, len(u.Blocks))
	}
	blk := u.Blocks[0]
	if blk.ValuesComplete {
		t.Fatal("a body that ends before the trailing stat value reports complete")
	}
	if !blk.Info.InvSlotsUndecoded() {
		t.Fatal("a body that ends before the trailing stat value kept its slots")
	}
	if slots, ok := blk.Info.ChangedInvSlots(); ok {
		t.Fatalf("a truncated update carried slots %+v", slots)
	}
}

// TestActivePlayerUpdateStatRunMaskWithoutValuesLosesItsSlots proves a block whose mask names the stat run and the
// slots but ends before the values reports the slots lost, never a half-read slot table.
func TestActivePlayerUpdateStatRunMaskWithoutValuesLosesItsSlots(t *testing.T) {
	blocks := map[int]uint32{}
	set := func(bit int) { blocks[bit/32] |= 1 << uint(bit%32) }
	set(70)
	set(67)  // MainhandExpertise, its value is missing below
	set(170) // the InvSlots group
	set(171 + 15)
	b := wire.NewWriter()
	b.WriteU8(0)
	b.WriteU8(0)
	b.WriteU8(0x03)
	b.WriteU32(uint32(1) << uint(TypeActivePlayer))
	writeClassicMaskHeader(b, blocks)
	b.FlushBits()
	wire.WritePackedGUID(b, apSword)
	u, err := ParseUpdateObjectForBuild(updateObjectPayload(apSelf, b.Bytes()), pinnedRealmBuild)
	if err != nil || len(u.Blocks) != 1 {
		t.Fatalf("ParseUpdateObjectForBuild: %v", err)
	}
	blk := u.Blocks[0]
	if !blk.Info.InvSlotsUndecoded() {
		t.Fatal("a body that ends before the stat values kept its slots")
	}
	if slots, ok := blk.Info.ChangedInvSlots(); ok {
		t.Fatalf("a truncated update carried slots %+v", slots)
	}
}
