package brain

import (
	"slices"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/world"
)

// The Forever class defaults' ranged AoE rows that land on the ground around the fight's mob: Volley, Blizzard, Rain of
// Fire and Chain Lightning. Each carries the target-area veto (loose_mobs_near_mob_max: 0), so one unengaged hostile
// beside the fight's mob holds the row: the area hits it and would pull it.
const (
	spVolley         = 1510 // rank 1, level 40
	spChainLightning = 421  // rank 1, level 32
)

type looseAoECase struct {
	name   string
	file   string
	row    string
	preset string
	spell  uint32
	pack   int    // engaged mobs in combat within 8 yd of the fight's mob (the fight's mob included)
	aura   string // a self aura the row also needs
}

var looseAoECases = []looseAoECase{
	{"volley", "forever_marksmanship_hunter", "volley", "marksman_hunter", spVolley, 3, ""},
	{"blizzard", "forever_frost_mage", "blizzard_rank1", "frost_mage", spBlizzard, 3, ""},
	{"rain_of_fire", "forever_affliction_warlock", "rain_of_fire", "affliction_warlock", spRainOfFire, 5, ""},
	{"chain_lightning", "forever_enhancement_shaman", "chain_lightning", "enhancement_shaman", spChainLightning, 3, "Clearcasting"},
}

// looseAoERig is a fight at 28 yd: a tank holding its mob, the pack in combat around it, and (loose) one hostile beside
// the pack that has engaged nobody. Only the row's own spell is in the spellbook, so no other rotation entry can answer.
func looseAoERig(t *testing.T, c looseAoECase, loose bool) *rig {
	t.Helper()
	g := newFake(c.spell)
	tankFights(g, 25, 28, 0) // the tank at 25 yd, its mob at 28
	for i := 1; i < c.pack; i++ {
		g.addUnit(mob(world.GUID(110+i), tankG), 28, float32(i%3)*2-2)
	}
	if c.aura != "" {
		g.self.Auras = append(g.self.Auras, world.Aura{Name: c.aura})
	}
	if loose {
		l := mob(world.GUID(120), 0)
		l.InCombat = false
		g.addUnit(l, 34, 0) // 6 yd from the fight's mob: inside the veto's 12 yd
	}
	return newRig(t, g, Params{Strategies: []string{c.preset}, Rotation: c.file})
}

func TestForeverRangedAoERowsVetoALooseMobBesideTheTarget(t *testing.T) {
	for _, c := range looseAoECases {
		t.Run(c.name, func(t *testing.T) {
			r := looseAoERig(t, c, false)
			got := actions(r, 100*time.Millisecond, 2200*time.Millisecond, 2200*time.Millisecond, 2200*time.Millisecond)
			if !slices.Contains(got, c.row) {
				t.Fatalf("the row did not fire with the pack engaged and no loose mob: %v (%s)", got, r.idle())
			}
			if casts := r.g.castList(); !slices.ContainsFunc(casts, func(call castCall) bool { return call.spell == c.spell }) {
				t.Fatalf("the row was not cast: %v", casts)
			}

			r = looseAoERig(t, c, true)
			got = actions(r, 100*time.Millisecond, 2200*time.Millisecond, 2200*time.Millisecond, 2200*time.Millisecond)
			if slices.Contains(got, c.row) {
				t.Fatalf("the row fired with an unengaged mob beside the fight's mob: %v", got)
			}
			if casts := r.g.castList(); slices.ContainsFunc(casts, func(call castCall) bool { return call.spell == c.spell }) {
				t.Fatalf("the row was cast into a loose mob: %v", casts)
			}
		})
	}
}
