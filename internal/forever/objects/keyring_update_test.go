package objects

// The 0.1.40 layout: the player's inventory slot block grows from 108 to 144 entries (the key ring is 112..143) in
// ForeverCore's own UpdateFields.h. The two cores number the fields after the slot block differently internally, but
// both remap them onto the Classic client's bits, which is what this decoder reads. These tests take the two cores'
// ClassicActivePlayerDataBit tables (0.1.39.1: InvSlots 108 and the post-run fields at TC 272+ remapped +42; 0.1.40:
// 144 and TC 308+ remapped +6) and prove the wire layout they produce is the same, then decode a key-ring slot and a
// field after the slot block built from each table.

import (
	"bytes"
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// core01391ClassicBit is UpdateFields.cpp's ClassicActivePlayerDataBit70291 of ForeverCore 0.1.39.1 (InvSlots has
// 108 entries; TC bits 272 and up, the fields after it, are remapped by +42).
func core01391ClassicBit(bit uint32) uint32 {
	if bit == 401 { // NumStableSlots
		return 159
	}
	switch {
	case bit <= 107:
		return bit
	case bit <= 109:
		return bit + 1
	case bit <= 115:
		return bit + 2
	case bit == 116: // PetSpellPower, no Classic field
		return ^uint32(0)
	case bit <= 118:
		return bit + 1
	case bit <= 131:
		return bit + 2
	case bit == 132: // NumBankSlots
		return 135
	case bit == 133: // NumCharacterBankTabs
		return 136
	case bit == 134: // NumAccountBankTabs (a group bit)
		return 134
	case bit == 135:
		return 137
	case bit <= 148:
		return bit + 2
	case bit <= 154:
		return bit + 3
	case bit == 155: // PetStable
		return 158
	case bit <= 161:
		return bit + 4
	case bit <= 271: // TransmogMetadata, the InvSlots group and its 108 entries
		return bit + 5
	}
	return bit + 42 // RestInfo and every array after InvSlots
}

// core0140ClassicBit is the same table of ForeverCore 0.1.40: InvSlots has 144 entries and the fields after it start
// at TC 308, remapped by +6.
func core0140ClassicBit(bit uint32) uint32 {
	if bit == 437 { // NumStableSlots
		return 159
	}
	switch {
	case bit <= 107:
		return bit
	case bit <= 109:
		return bit + 1
	case bit <= 115:
		return bit + 2
	case bit == 116:
		return ^uint32(0)
	case bit <= 118:
		return bit + 1
	case bit <= 131:
		return bit + 2
	case bit == 132:
		return 135
	case bit == 133:
		return 136
	case bit == 134:
		return 134
	case bit == 135:
		return 137
	case bit <= 148:
		return bit + 2
	case bit <= 154:
		return bit + 3
	case bit == 155:
		return 158
	case bit <= 161:
		return bit + 4
	case bit <= 307: // TransmogMetadata, the InvSlots group and its 144 entries
		return bit + 5
	}
	return bit + 6
}

// core70425ClassicBit is ClassicActivePlayerDataBit's second half (the client 70425 remap of a 70291 bit), which
// applies to every realm build this client pins (70707).
func core70425ClassicBit(bit uint32) uint32 {
	if bit == ^uint32(0) || bit <= 120 || bit == 134 || bit == 166 {
		return bit
	}
	switch bit {
	case 133:
		return 135
	case 165:
		return 167
	case 167:
		return 168
	}
	if bit >= 168 {
		return bit + 2
	}
	return bit + 1
}

// TestCoreSlotTablesProduceOneWireLayout proves the two ForeverCore field tables land on the same Classic bits, so a
// wire decoder needs no core-version choice: the slot entries 0..107 are the same TC bits in both, the 0.1.40 core
// adds entries 108..143 in the client's own bits 279..314 (which the 0.1.39.1 core never writes), and every logical
// field after the block (its TC bit 36 higher in 0.1.40) maps to the same Classic bit.
func TestCoreSlotTablesProduceOneWireLayout(t *testing.T) {
	for slot := uint32(0); slot < 144; slot++ {
		if slot < 108 {
			old := core70425ClassicBit(core01391ClassicBit(164 + slot))
			now := core70425ClassicBit(core0140ClassicBit(164 + slot))
			if old != now {
				t.Fatalf("slot %d: 0.1.39.1 classic bit %d, 0.1.40 %d", slot, old, now)
			}
			if want := 171 + slot; old != want {
				t.Fatalf("slot %d: classic bit %d, want %d", slot, old, want)
			}
			continue
		}
		// The 0.1.40 core is the only one that sends slots 108..143; they take the client's own entry bits.
		if got, want := core70425ClassicBit(core0140ClassicBit(164+slot)), 171+slot; got != want {
			t.Fatalf("the 0.1.40 key ring slot %d: classic bit %d, want %d", slot, got, want)
		}
	}
	// The fields after the slot block: the old core's TC bit and the 0.1.40 core's TC bit (36 higher) are the same
	// Classic field. RestInfo[0] is the first of them.
	for _, f := range []struct {
		name     string
		oldTC    uint32
		newTC    uint32
		classBit uint32
	}{
		{"RestInfo[0]", 272, 308, 316},
		{"RestInfo[1]", 273, 309, 317},
		{"ModDamageDonePos", 275, 311, 319},
		{"ModDamageDoneNeg", 283, 319, 327},
		{"BuybackPrice[0]", 311, 347, 355},
		{"BuybackPrice[11]", 322, 358, 366},
		{"BuybackTimestamp[0]", 324, 360, 368},
		{"CombatRatings[0]", 336, 372, 380},
		{"NumStableSlots", 401, 437, 160},
	} {
		old := core70425ClassicBit(core01391ClassicBit(f.oldTC))
		now := core70425ClassicBit(core0140ClassicBit(f.newTC))
		if old != now || old != f.classBit {
			t.Errorf("%s: 0.1.39.1 bit %d, 0.1.40 bit %d, want both %d", f.name, old, now, f.classBit)
		}
	}
	// The fields the 0.1.39.1 core sends after its 108-entry block never land in the key ring's Classic bits
	// 279..314: widening the decoder's slot run therefore cannot misread a field of a 0.1.39.1 realm.
	for bit := uint32(272); bit <= 307; bit++ {
		if got := core70425ClassicBit(core01391ClassicBit(bit)); got < 316 {
			t.Fatalf("0.1.39.1 TC bit %d maps to classic %d, inside the key ring range", bit, got)
		}
	}
}

// afterSlotsBody writes a sale whose values contain a slot and the buyback group's entry 0, all given as Classic
// bits. The server's order: Coinage, the InvSlots entry, then BuybackPrice[0] and BuybackTimestamp[0]
// (ActivePlayerData::WriteUpdate).
func afterSlotsBody(group, slot, buybackGroup int, guid wire.GUID, coinage uint64) []byte {
	blocks := map[int]uint32{}
	set := func(bit int) { blocks[bit/32] |= 1 << uint(bit%32) }
	set(32) // the money group
	set(58) // Coinage
	set(group)
	set(slot)
	set(buybackGroup)
	set(buybackGroup + 1)
	set(buybackGroup + 13)
	b := wire.NewWriter()
	b.WriteU8(0)
	b.WriteU8(0)
	b.WriteU8(0x03)
	b.WriteU32(uint32(1) << uint(TypeActivePlayer))
	writeClassicMaskHeader(b, blocks)
	b.FlushBits()
	b.WriteU64(coinage)
	wire.WritePackedGUID(b, guid)
	b.WriteU32(40)   // BuybackPrice[0]
	b.WriteU64(9000) // BuybackTimestamp[0]
	return b.Bytes()
}

// TestActivePlayerUpdateAfterSlotFieldBothCoreLayouts builds the same sale from each core's field tables (the
// InvSlots group and entry 15, the buyback group and its entry) and proves the two servers write the same bytes and
// that one decoder reads the slot and every value through to the block's end on both.
func TestActivePlayerUpdateAfterSlotFieldBothCoreLayouts(t *testing.T) {
	bodies := map[string][]byte{
		"0.1.39.1": afterSlotsBody(
			int(core70425ClassicBit(core01391ClassicBit(163))),
			int(core70425ClassicBit(core01391ClassicBit(164+15))),
			int(core70425ClassicBit(core01391ClassicBit(311))),
			apSword, 1234),
		"0.1.40": afterSlotsBody(
			int(core70425ClassicBit(core0140ClassicBit(163))),
			int(core70425ClassicBit(core0140ClassicBit(164+15))),
			int(core70425ClassicBit(core0140ClassicBit(347))),
			apSword, 1234),
	}
	if !bytes.Equal(bodies["0.1.39.1"], bodies["0.1.40"]) {
		t.Fatal("the two cores' tables write different bytes for the same sale")
	}
	for name, body := range bodies {
		u, err := ParseUpdateObjectForBuild(updateObjectPayload(apSelf, body), pinnedRealmBuild)
		if err != nil || len(u.Blocks) != 1 {
			t.Fatalf("%s: %v", name, err)
		}
		blk := u.Blocks[0]
		if !blk.ValuesComplete || blk.Info.InvSlotsUndecoded() || blk.Info.ActivePlayerSkipped() {
			t.Fatalf("%s: reported undecoded (%d bytes left)", name, blk.Unparsed)
		}
		slots, ok := blk.Info.ChangedInvSlots()
		if !ok || len(slots) != 1 || slots[15] != apSword {
			t.Fatalf("%s: slots %+v (%v)", name, slots, ok)
		}
		if blk.Info.Player == nil || blk.Info.Player.Coinage != 1234 {
			t.Fatalf("%s: coinage %+v", name, blk.Info.Player)
		}
	}
}

// TestActivePlayerUpdateKeyRingSlots proves the 0.1.40 key ring is decoded as inventory slots: entries 112..143 are
// the key ring (Player.h KEYRING_SLOT_START..END), and a change of one of them is a slot delta, not an undecoded
// field. Each update also carries BuybackPrice[0] and BuybackTimestamp[0] after the slots, so the block can only be
// consumed to its declared end if the key-ring slot is read as one packed GUID.
func TestActivePlayerUpdateKeyRingSlots(t *testing.T) {
	for _, slot := range []int{112, 143} {
		body := afterSlotsBody(
			int(core70425ClassicBit(core0140ClassicBit(163))),
			int(core70425ClassicBit(core0140ClassicBit(164+uint32(slot)))),
			int(core70425ClassicBit(core0140ClassicBit(347))),
			apSword, 7)
		u, err := ParseUpdateObjectForBuild(updateObjectPayload(apSelf, body), pinnedRealmBuild)
		if err != nil || len(u.Blocks) != 1 {
			t.Fatalf("slot %d: %v", slot, err)
		}
		blk := u.Blocks[0]
		if !blk.ValuesComplete || blk.Info.InvSlotsUndecoded() || blk.Info.ActivePlayerSkipped() {
			t.Fatalf("slot %d: reported undecoded (%d bytes left)", slot, blk.Unparsed)
		}
		slots, ok := blk.Info.ChangedInvSlots()
		if !ok || len(slots) != 1 || slots[slot] != apSword {
			t.Fatalf("slot %d: slots %+v (%v)", slot, slots, ok)
		}
		if blk.Info.Player == nil || blk.Info.Player.Coinage != 7 {
			t.Fatalf("slot %d: coinage %+v", slot, blk.Info.Player)
		}
	}
}
