package objects

// ForeverCore 0.1.40 moved the attack power block of UnitData onto the 70425 client's own bits (UpdateFields.cpp
// ClassicUnitDataBit). The decoder mirrors 0.1.40's table, but 0.1.39.1 realms still send the same fields at the lower
// bits and nothing on the wire names the core, so the one run where the two disagree (retail 97..127) is walked over
// the union of both mappings. These tests pin the new table and prove an update of either layout is consumed to its
// end.

import (
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// TestClassicUnitBit0140 pins the changed 70425 step: the ranged attack power block, the weapon attack powers and
// SetAttackSpeedAura and the fields after them, by the core's own table. The values are the classic bits
// ClassicUnitDataBit produces for the retail (TC) field bits it names.
func TestClassicUnitBit0140(t *testing.T) {
	for _, f := range []struct {
		name string
		bit  int
		want int
	}{
		{"RangedAttackPower", 97, 105},
		{"RangedAttackPowerModSupport", 101, 109},
		{"MainHandWeaponAttackPower", 102, 110},
		{"SetAttackSpeedAura", 105, 113},
		{"Lifesteal", 106, 114},
		{"GuildGUID", 126, 135},
		{"NameplateAttachToGUID", 137, 150},
		{"CurrentAreaID", 134, 144},
	} {
		if got := classicUnitBit(f.bit); got != f.want {
			t.Errorf("%s (retail %d): classic %d, want %d", f.name, f.bit, got, f.want)
		}
	}
}

// unitUpdateBodyAt builds a UnitData values update whose mask names the given Classic bits, then writes the values.
func unitUpdateBodyAt(classicBits []int, write func(*wire.Buffer)) []byte {
	var blocks [8]uint32
	for _, bit := range classicBits {
		blocks[bit/32] |= 1 << uint(bit%32)
	}
	var blockMask byte
	for n, block := range blocks {
		if block != 0 {
			blockMask |= 1 << uint(n)
		}
	}
	v := wire.NewWriter()
	v.WriteU8(0)    // no UpdateFieldFlag
	v.WriteU8(0)    // the fragment id list did not change
	v.WriteU8(0x03) // CGObject: exists (bit 0) and changed (bit 1)
	v.WriteU32(1 << TypeUnit)
	v.WriteBits(uint64(blockMask), 8)
	for n, block := range blocks {
		if blockMask&(1<<uint(n)) != 0 {
			v.WriteBits(uint64(block), 32)
		}
	}
	v.WriteBit(false) // the 70291 full/partial list flag
	v.FlushBits()
	write(v)
	return v.Bytes()
}

// TestUnitUpdateRangedAttackPowerIsWalked proves the block either core writes for a ranged attack power change is
// consumed to its end: 0.1.40 puts RangedAttackPower at the client's bit 105, 0.1.39.1 still sends it at 100, and
// GuildGUID (135) follows at the same bit on both. A decoder that knew only one layout would leave the other's value
// unread and read the guild GUID four bytes early.
func TestUnitUpdateRangedAttackPowerIsWalked(t *testing.T) {
	for _, tc := range []struct {
		name string
		bits []int
	}{
		{"0.1.40", []int{105, 135}},
		{"0.1.39.1", []int{100, 135}},
	} {
		guild := wire.GUID{Low: 0x7777, High: 0x0900000000000000}
		body := unitUpdateBodyAt(tc.bits, func(v *wire.Buffer) {
			v.WriteFloat32(420)
			wire.WritePackedGUID(v, guild)
		})
		u, err := ParseUpdateObjectForBuild(updateObjectPayload(apSelf, body), pinnedRealmBuild)
		if err != nil || len(u.Blocks) != 1 {
			t.Fatalf("%s: ParseUpdateObjectForBuild: %v", tc.name, err)
		}
		blk := u.Blocks[0]
		if !blk.ValuesComplete {
			t.Fatalf("%s: the block was not consumed to its end (%d bytes left)", tc.name, blk.Unparsed)
		}
		if blk.Info.Guild != guild {
			t.Fatalf("%s: the guild GUID is %v, want %v", tc.name, blk.Info.Guild, guild)
		}
	}
}
