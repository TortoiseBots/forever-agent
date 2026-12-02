package live

import (
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// TestWornSlotByGUIDComparesTheModuleCounter: the server's full GUID text and
// the module's decimal counter name the same instance, so the lookup must
// match across the two spellings.
func TestWornSlotByGUIDComparesTheModuleCounter(t *testing.T) {
	slots := map[int]tbcmd.GearSlot{16: {Slot: 16, Item: 44, GUID: "0x0000000000000000000000000000000a"}}
	if slot, ok := wornSlotByGUID(slots, "10"); !ok || slot != 16 {
		t.Fatalf("the counter 10 must find slot 16, got slot %d ok=%v", slot, ok)
	}
	if _, ok := wornSlotByGUID(slots, "11"); ok {
		t.Fatal("another counter must not match")
	}
}

// TestExpectGUIDParamNamesEveryInstanceForm: a proved row's instance goes out
// in the form the serve reads (0x hex as the full GUID, a bare hex text
// prefixed, the module's decimal counter as the low half), and a text that
// names no instance is left out.
func TestExpectGUIDParamNamesEveryInstanceForm(t *testing.T) {
	full := "0xc011800000000000000000000000000a"
	if got, ok := expectGUIDParam(full); !ok || got != full {
		t.Fatalf("a 0x GUID must go out unchanged, got %v ok=%v", got, ok)
	}
	bare := "c011800000000000000000000000000a"
	if got, ok := expectGUIDParam(bare); !ok || got != full {
		t.Fatalf("a bare hex GUID must be prefixed, got %v ok=%v", got, ok)
	}
	if got, ok := expectGUIDParam("10"); !ok || got != uint64(10) {
		t.Fatalf("the module counter must go out as a number, got %v ok=%v", got, ok)
	}
	if _, ok := expectGUIDParam("no-such-guid"); ok {
		t.Fatal("a text with no instance must be left out")
	}
	if _, ok := expectGUIDParam(" "); ok {
		t.Fatal("an empty text must be left out")
	}
}
