package world

// serve_power_test.go: a units row's power is the class's own bar. The bar's
// type (rage 1, energy 3, mana 0) is not its array slot: the server numbers a
// class's slots by its power types, so a warrior's rage is Power[0] and
// Power[1] holds combo points, a rogue's energy Power[0]. Reading Power by the
// type gave every warrior bot max_power 5 and every rogue max_power 0, and the
// bench's samples then scored energy- and rage-gated rules blind (issue #371).

import (
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// fragmentPowerPlayer is one player's create block with a class and a power
// bar: slot 0 is the class's own bar, slot 1 the combo-points slot the old
// indexing read by mistake.
func fragmentPowerPlayer(guid wire.GUID, class, display uint8, power, maxPower int32) objects.WorldFragment {
	info := objects.Info{Type: objects.TypeActivePlayer, Player: &objects.Player{},
		Class: class, DisplayPower: display}
	info.Power[0], info.MaxPower[0] = power, maxPower
	info.Power[1], info.MaxPower[1] = 5, 5
	info.Complete()
	return objects.WorldFragment{GUID: guid, ObjectType: objects.TypeActivePlayer, Info: info, ValuesComplete: true}
}

func TestServeUnitPowerByClassSlot(t *testing.T) {
	f := newItemWorld(t)
	warrior := wire.GUID{Low: 0x1001, High: 0x02000000000000F0}
	rogue := wire.GUID{Low: 0x1002, High: 0x02000000000000F0}
	f.apply(
		fragmentPowerPlayer(warrior, 1, 1, 138, 1000), // rage: type 1, slot 0
		fragmentPowerPlayer(rogue, 4, 3, 45, 100),     // energy: type 3, slot 0
	)
	cases := []struct {
		name          string
		guid          wire.GUID
		power, maxPow int32
	}{
		{"warrior rage", warrior, 138, 1000},
		{"rogue energy", rogue, 45, 100},
	}
	for _, c := range cases {
		o, ok := f.world.Object(c.guid)
		if !ok {
			t.Fatalf("%s: no object for %s", c.name, c.guid)
		}
		u := f.s.serveUnit(o, f.now)
		if u.Power != c.power || u.MaxPower != c.maxPow {
			t.Fatalf("%s: power %d/%d, want %d/%d", c.name, u.Power, u.MaxPower, c.power, c.maxPow)
		}
	}
}
