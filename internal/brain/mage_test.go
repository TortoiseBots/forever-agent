package brain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/world"
)

// frost is a mage that knows the combat spells, in a party with a warrior tank 25 yards east.
func frost(t *testing.T) *rig {
	t.Helper()
	g := newFake(spFrostbolt, spFireBlast, spFrostNova, spCone, spFrostArmor, spIntellect)
	g.partyWithTank()
	buffUp(g)
	return newRig(t, g, Params{Strategies: []string{"frost_mage"}})
}

// buffUp gives the leader both buffs, so that the upkeep has nothing to do.
func buffUp(g *fakeGame) {
	g.self.Auras = []world.Aura{{Name: "Frost Armor", SpellID: spFrostArmor}, {Name: "Arcane Intellect", SpellID: spIntellect}}
}

func spellSeq(g *fakeGame) []uint32 {
	var out []uint32
	for _, c := range g.castList() {
		out = append(out, c.spell)
	}
	return out
}

func eq(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestFrostMageWaitsForTheTanksMobThenOpensWithFrostbolt(t *testing.T) {
	r := frost(t)
	r.g.addUnit(mob(mobA, tankG), 28, 0)
	// The tank has the mob in combat, but the opening delay (2 s) has not passed.
	if d := r.tick(100 * time.Millisecond); d != nil || r.idle() != "vetoed:opening_delay" {
		t.Fatalf("%+v idle %q", d, r.idle())
	}
	if d := r.tick(time.Second); d != nil || len(r.g.castList()) != 0 {
		t.Fatalf("still waiting: %+v", d)
	}
	d := r.tick(1100 * time.Millisecond)
	if d == nil || d.Action != "frostbolt" || d.Spell != spFrostbolt || d.Trigger != "fight_target" || d.Target != mobA {
		t.Fatalf("%+v", d)
	}
	if c := r.g.lastCast(t); c.spell != spFrostbolt || c.target != mobA {
		t.Fatalf("%+v", c)
	}
	// Nothing again until the GCD ended (and the cast settled); then the filler goes on.
	if d := r.tick(200 * time.Millisecond); d != nil {
		t.Fatalf("a second cast inside the GCD: %+v", d)
	}
	if d := r.tick(1500 * time.Millisecond); d == nil || d.Action != "frostbolt" {
		t.Fatalf("%+v", d)
	}
}

// pullRig is the run's ordered pull: a mage at the origin, the warrior tank ordered onto mobA, and mobA standing
// mobX yards off with mobTarget as its own target, the tank standing tankX yards from the mage.
func pullRig(t *testing.T, tankX, mobX float32, mobTarget world.GUID) *rig {
	t.Helper()
	r := frost(t)
	r.g.addUnit(mob(mobA, mobTarget), mobX, 0)
	r.g.mutate(tankG, func(u *world.Unit) { u.X = tankX })
	return r
}

// TestFrostMageWaitsForTheTanksContact: the run names its kill order before the tank has reached the mob, so the
// opening delay counts from the tank's own contact: its landed damage on the mob, or the mob having taken the tank as
// its target. Distance is only the fallback, at the server's 5 yd reach, so a tank still walking at 9 yd holds the
// mage (the live #353 rows opened 2.0 s before the tank's first hit). The hold cannot outlast the pull's opening
// (pullEngageWait), and a run without a tank never holds at all.
func TestFrostMageWaitsForTheTanksContact(t *testing.T) {
	t.Run("a tank walking at 9 yd with no hit holds the mage", func(t *testing.T) {
		r := pullRig(t, 19, 28, 0) // 9 yd short of the mob, and the mob has not turned on it
		for _, dt := range []time.Duration{100 * time.Millisecond, time.Second, time.Second, time.Second} {
			if d := r.tick(dt); d != nil || len(r.g.castList()) != 0 {
				t.Fatalf("opened before the tank's first hit: %+v casts=%v", d, r.g.castList())
			}
		}
		// The tank steps into the server's reach of the mob.
		r.g.mutate(tankG, func(u *world.Unit) { u.X = 27 })
		if d := r.tick(100 * time.Millisecond); d != nil {
			t.Fatalf("opened at the tank's first step into reach: %+v", d)
		}
		if d := r.tick(2100 * time.Millisecond); d == nil || d.Action != "frostbolt" || d.Target != mobA {
			t.Fatalf("no cast after the tank held the mob for the opening delay: %+v idle %q", d, r.idle())
		}
	})

	t.Run("the tank's landed hit releases it", func(t *testing.T) {
		r := pullRig(t, 19, 28, 0)
		r.g.hit(tankG, mobA) // the swing the run saw the tank land on the mob
		r.tick(100 * time.Millisecond)
		if d := r.tick(2200 * time.Millisecond); d == nil || d.Action != "frostbolt" || d.Target != mobA {
			t.Fatalf("no cast after the tank's hit: %+v idle %q", d, r.idle())
		}
	})

	t.Run("the mob targeting the tank releases it", func(t *testing.T) {
		r := pullRig(t, 19, 28, tankG) // the mob has taken the tank: threat is on it
		r.tick(100 * time.Millisecond)
		if d := r.tick(2200 * time.Millisecond); d == nil || d.Action != "frostbolt" || d.Target != mobA {
			t.Fatalf("no cast with the mob on the tank: %+v idle %q", d, r.idle())
		}
	})

	t.Run("the 15 s bound releases it", func(t *testing.T) {
		r := pullRig(t, 19, 28, 0)
		r.tick(100 * time.Millisecond)
		for i := range 4 { // 12.1 s in: still the pull's opening
			if d := r.tick(3 * time.Second); d != nil {
				t.Fatalf("opened %ds in, inside the bound: %+v", 1+3*i, d)
			}
		}
		if d := r.tick(3 * time.Second); d == nil || d.Action != "frostbolt" || d.Target != mobA {
			t.Fatalf("no cast past the %v bound: %+v idle %q", pullEngageWait, d, r.idle())
		}
	})

	t.Run("a run without a tank never holds", func(t *testing.T) {
		g := newFake(spFrostbolt, spFireBlast, spFrostNova, spCone, spFrostArmor, spIntellect)
		buffUp(g)
		g.selected = mobA
		g.addUnit(mob(mobA, 0), 28, 0)
		r := newRig(t, g, Params{Strategies: []string{"frost_mage"}})
		r.tick(100 * time.Millisecond)
		if d := r.tick(2200 * time.Millisecond); d == nil || d.Action != "frostbolt" || d.Target != mobA {
			t.Fatalf("a party with no tank waited for a contact that can never come: %+v idle %q", d, r.idle())
		}
	})
}

func TestFrostMageDoesNotOpenOnAMobTheTankHasNotEngaged(t *testing.T) {
	r := frost(t)
	idle := mob(mobA, 0)
	idle.InCombat = false // the tank only targets it
	r.g.addUnit(idle, 28, 0)
	r.tick(3 * time.Second)
	if d := r.tick(3 * time.Second); d != nil || len(r.g.castList()) != 0 || r.idle() != "no_trigger" {
		t.Fatalf("%+v %q", d, r.idle())
	}
}

func TestFrostMageStaysIdleOutOfRangeAndCastsOnceInRange(t *testing.T) {
	r := frost(t)
	r.g.addUnit(mob(mobA, tankG), 45, 0)
	// The tank is on the mob it was ordered onto, 18 yd down the room (a mob out of the mage's range is still a
	// mob the tank has reached).
	r.g.mutate(tankG, func(u *world.Unit) { u.X = 43 })
	r.tick(100 * time.Millisecond)
	// The most relevant blocked spell is Fire Blast (its 20 yd); the bolt's 30 yd is what the second half proves.
	if d := r.tick(2200 * time.Millisecond); d != nil || r.idle() != "not_possible:fire_blast:out_of_range" {
		t.Fatalf("%+v idle %q", d, r.idle())
	}
	r.g.mutate(mobA, func(u *world.Unit) { u.X = 29 })
	r.g.mutate(tankG, func(u *world.Unit) { u.X = 27 })
	if d := r.tick(200 * time.Millisecond); d == nil || d.Action != "frostbolt" {
		t.Fatalf("%+v", d)
	}
}

func TestFrostMageNeedsManaForTheSpell(t *testing.T) {
	r := frost(t)
	r.g.addUnit(mob(mobA, tankG), 18, 0)
	r.g.setSelf(func(u *world.Unit) { u.Power = 10 }) // both of the rotation's nukes need more (Fire Blast 40, Frostbolt 65)
	r.tick(100 * time.Millisecond)
	if d := r.tick(2200 * time.Millisecond); d != nil || r.idle() != "not_possible:fire_blast:no_power" {
		t.Fatalf("%+v idle %q", d, r.idle())
	}
}

// TestFrostMageAnswersAMobInNovaRangeWithNovaThenTheBolt: Fire Blast is a nuke at the fight's own mob and goes ahead
// of the bolt while it is ready; Frost Nova waits for a mob inside its 10 yd, whether or not that mob has the mage.
func TestFrostMageAnswersAMobInNovaRangeWithNovaThenTheBolt(t *testing.T) {
	r := frost(t)
	r.g.addUnit(mob(mobA, tankG), 18, 0) // inside Fire Blast's 20 yd
	r.tick(100 * time.Millisecond)
	if d := r.tick(2200 * time.Millisecond); d == nil || d.Action != "fire_blast" || d.Spell != spFireBlast || d.Target != mobA {
		t.Fatalf("Fire Blast first at the fight's mob: %+v", d)
	}
	r.g.addUnit(mob(mobB, tankG), 4, 0) // on the tank, inside Nova's radius
	if d := r.tick(1600 * time.Millisecond); d == nil || d.Action != "frost_nova" || d.Trigger != "mob_in_nova" || d.Target != selfG {
		t.Fatalf("Nova on the mob inside its radius: %+v", d)
	}
	r.g.mutate(mobB, func(u *world.Unit) { u.Auras = []world.Aura{{Name: "Frost Nova"}} }) // it is rooted
	if d := r.tick(1600 * time.Millisecond); d == nil || d.Action != "frostbolt" || d.Target != mobA {
		t.Fatalf("Fire Blast cooling: the bolt at the tank's mob: %+v", d)
	}
	if got := spellSeq(r.g); !eq(got, []uint32{spFireBlast, spFrostNova, spFrostbolt}) {
		t.Fatalf("%v", got)
	}
}

// TestFrostMageCastsFireBlastAtTheFightsMobWhenItIsReady: Fire Blast is in the frost rotation (it is a frost mage's
// instant nuke as much as a fire mage's) and must fire while off cooldown at a mob in range; the live run cast it
// never because only a mob standing on the mage offered it.
func TestFrostMageCastsFireBlastAtTheFightsMobWhenItIsReady(t *testing.T) {
	r := frost(t)
	r.g.addUnit(mob(mobA, tankG), 18, 0)
	r.tick(100 * time.Millisecond)
	if d := r.tick(2200 * time.Millisecond); d == nil || d.Action != "fire_blast" || d.Target != mobA {
		t.Fatalf("Fire Blast at the fight's mob: %+v", d)
	}
	if d := r.tick(1600 * time.Millisecond); d == nil || d.Action != "frostbolt" || d.Target != mobA {
		t.Fatalf("off cooldown the bolt is the filler: %+v", d)
	}
}

// TestFrostMageNovasOnlyWithAMobInsideItsRadius: Frost Nova hits whatever stands within its own 10 yd. A mob 12 yd
// away must not spend the cast, and one inside the radius must (one live nova in the #353 run hit nothing).
func TestFrostMageNovasOnlyWithAMobInsideItsRadius(t *testing.T) {
	g := newFake(spFrostNova)
	buffUp(g)
	g.partyWithTank()
	r := newRig(t, g, Params{Strategies: []string{"frost_mage"}})
	r.g.addUnit(mob(mobA, tankG), 45, 0) // the fight's mob is out of every attack spell's range
	r.tick(100 * time.Millisecond)
	r.g.addUnit(mob(mobB, tankG), 12, 0) // near, but outside Nova's radius
	if d := r.tick(3 * time.Second); d != nil || len(r.g.castList()) != 0 {
		t.Fatalf("a mob 12 yd away must not make a nova: %+v", d)
	}
	r.g.mutate(mobB, func(u *world.Unit) { u.X = 9 })
	if d := r.tick(300 * time.Millisecond); d != nil || len(r.g.castList()) != 0 {
		// At the model's edge of the radius the core's own radius may already be out of reach (the live #353 row);
		// only a mob with room inside it is the nova's.
		t.Fatalf("a mob at the model's edge of 10 yd must not make a nova: %+v casts=%v", d, r.g.castList())
	}
	r.g.mutate(mobB, func(u *world.Unit) { u.X = 6 })
	if d := r.tick(300 * time.Millisecond); d == nil || d.Action != "frost_nova" || d.Target != selfG {
		t.Fatalf("a mob comfortably inside 10 yd is the nova's: %+v", d)
	}
}

// TestFrostNovaVetoesACrowdControlledMobInsideTheCoresRadius: the count keeps room inside the radius (novaReach),
// but the crowd-control veto uses the core's own 10 yd: a nova breaks a sheep 8.5 yd off as surely as one at 2, so a
// sheep there stops the cast at a hostile 5 yd off. Outside 10 yd the sheep is not in the nova's reach and the cast
// goes.
func TestFrostNovaVetoesACrowdControlledMobInsideTheCoresRadius(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sheepAt  float32
		wantCast bool
	}{
		{name: "a sheep 8.5 yd off stops the nova", sheepAt: 8.5, wantCast: false},
		{name: "a sheep outside the 10 yd radius does not", sheepAt: 10.5, wantCast: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFake(spFrostNova)
			buffUp(g)
			g.partyWithTank()
			sheep := mob(mobB, tankG) // on the tank, not the mage: the run's own feet are not part of this
			sheep.Auras = []world.Aura{{Name: "Polymorph", SpellID: spPolymorph, Harmful: true}}
			g.addUnit(sheep, tc.sheepAt, 0)
			g.addUnit(mob(mobA, tankG), 5, 0) // a hostile inside the counted reach
			r := newRig(t, g, Params{Strategies: []string{"frost_mage"}})
			// Frost Nova is not a harmful cast's opening: its own rule (a mob inside the radius) is all it waits for.
			d := r.tick(100 * time.Millisecond)
			gotCast := d != nil && d.Action == "frost_nova" && d.Result == ResultOK
			if gotCast != tc.wantCast {
				t.Fatalf("nova=%v (decision %+v idle %q), want %v", gotCast, d, r.idle(), tc.wantCast)
			}
		})
	}
}

func TestFrostMageDoesNotNovaAMobThatIsAlreadyRooted(t *testing.T) {
	r := frost(t)
	m := mob(mobB, selfG)
	m.Auras = []world.Aura{{Name: "Frost Nova"}}
	r.g.addUnit(m, 4, 0)
	r.g.addUnit(mob(mobA, tankG), 28, 0)
	// The mob on the mage needs no opening delay, but Nova would be wasted on it: the bolt at the tank's mob is the
	// answer. Fire Blast is out of its 20 yd here.
	if d := r.tick(100 * time.Millisecond); d == nil || d.Action != "frostbolt" || d.Target != mobA {
		t.Fatalf("%+v", d)
	}
}

func TestAMobOnTheMageIsFoughtAtOnceAndNeedsNoTank(t *testing.T) {
	g := newFake(spFrostbolt) // the bolt alone: Fire Blast would go first at this range, and this is the no-delay case
	buffUp(g)
	g.addUnit(mob(mobA, selfG), 20, 0)
	r := newRig(t, g, Params{Strategies: []string{"frost_mage"}})
	if d := r.tick(time.Second); d == nil || d.Action != "frostbolt" {
		t.Fatalf("self-defence has no opening delay: %+v", d)
	}
}

func TestWithoutATankTheSelectedTargetIsFoughtAfterTheOpeningDelay(t *testing.T) {
	g := newFake(spFrostbolt)
	buffUp(g)
	g.addUnit(mob(mobA, 0), 20, 0)
	g.selected = mobA
	r := newRig(t, g, Params{Strategies: []string{"frost_mage"}})
	if d := r.tick(time.Second); d != nil || r.idle() != "vetoed:opening_delay" {
		t.Fatalf("%+v %q", d, r.idle())
	}
	if d := r.tick(2100 * time.Millisecond); d == nil || d.Action != "frostbolt" || d.Target != mobA {
		t.Fatalf("%+v", d)
	}
}

func TestATankNamedInTheParamsIsTheOneFollowed(t *testing.T) {
	g := newFake(spFrostbolt)
	buffUp(g)
	g.party = []Member{{Name: "Tankard", GUID: tankG, Online: true}, {Name: "Other", GUID: 3, Online: true}}
	g.addUnit(world.Unit{GUID: tankG, Type: "player", Class: 1, InParty: true, Health: 1, MaxHealth: 1, Target: mobA}, 25, 0)
	g.addUnit(world.Unit{GUID: 3, Type: "player", Class: 2, InParty: true, Health: 1, MaxHealth: 1, Target: mobB}, 25, 5)
	g.addUnit(mob(mobA, tankG), 28, 0)
	g.addUnit(mob(mobB, 3), 28, 5)
	r := newRig(t, g, Params{Strategies: []string{"frost_mage"}, Tank: "other"})
	r.tick(100 * time.Millisecond)
	if d := r.tick(2200 * time.Millisecond); d == nil || d.Target != mobB {
		t.Fatalf("the named tank's mob: %+v", d)
	}
}

func TestTheFightEndsWhenTheMobsAreGoneAndTheNextOneWaitsAgain(t *testing.T) {
	r := frost(t)
	r.g.addUnit(mob(mobA, tankG), 28, 0)
	r.tick(100 * time.Millisecond)
	r.tick(2200 * time.Millisecond)
	// Dead: it leaves the list. Combat is over; the mage does nothing.
	r.g.mutate(mobA, func(u *world.Unit) { u.Dead, u.Health = true, 0 })
	for i := 0; i < 3; i++ {
		if d := r.tick(1600 * time.Millisecond); d != nil {
			t.Fatalf("after the kill: %+v", d)
		}
	}
	if r.idle() != "no_trigger" {
		t.Fatalf("idle %q", r.idle())
	}
	// A new mob: a new fight, so the opening delay starts again.
	r.g.mutate(mobA, func(u *world.Unit) { u.Dead, u.Health = false, 500 })
	if d := r.tick(200 * time.Millisecond); d != nil || r.idle() != "vetoed:opening_delay" {
		t.Fatalf("%+v %q", d, r.idle())
	}
	// But the next mob of the same pack, right after the first one, is not made to wait.
	r2 := frost(t)
	r2.g.addUnit(mob(mobA, tankG), 28, 0)
	r2.tick(100 * time.Millisecond)
	r2.tick(2200 * time.Millisecond)
	r2.g.mutate(mobA, func(u *world.Unit) { u.Dead = true })
	r2.g.addUnit(mob(mobB, tankG), 28, 0)
	r2.g.mutate(tankG, func(u *world.Unit) { u.Target = mobB })
	if d := r2.tick(1600 * time.Millisecond); d == nil || d.Target != mobB {
		t.Fatalf("%+v", d)
	}
}

func TestConeOfColdNeedsTwoInFrontAndNoLooseMob(t *testing.T) {
	r := frost(t)
	rooted := []world.Aura{{Name: "Frost Nova"}} // rooted already: Nova would be wasted, so the cone is next
	a := mob(mobA, tankG)
	a.Auras = rooted
	b := mob(mobB, tankG)
	b.Auras = rooted
	r.g.addUnit(a, 6, 1)
	r.g.addUnit(b, 7, -1)
	// The tank holds the pack: it stands in melee reach of the mob it has taken.
	r.g.mutate(tankG, func(u *world.Unit) { u.X, u.Y, u.Target = 5, 1, mobA })
	r.tick(100 * time.Millisecond)
	d := r.tick(2200 * time.Millisecond)
	if d == nil || d.Action != "cone_of_cold" || d.Spell != spCone {
		t.Fatalf("two mobs in front on the tank: %+v", d)
	}
	// A third mob nobody fights stands in reach: the area spell would pull it.
	r.g.addUnit(world.Unit{GUID: 102, Type: "creature", Hostile: true, Health: 10, MaxHealth: 10}, 9, 0)
	r.g.st.Clear(spCone)
	d = r.tick(1600 * time.Millisecond)
	if d == nil || d.Action != "fire_blast" {
		t.Fatalf("a vetoed AoE falls back to the instant nuke: %+v", d)
	}
}

func TestConeOfColdIgnoresMobsBehind(t *testing.T) {
	r := frost(t)
	a := mob(mobA, tankG)
	a.Auras = []world.Aura{{Name: "Frost Nova"}} // rooted: Nova is not the answer, the cone is
	b := mob(mobB, tankG)
	b.Auras = []world.Aura{{Name: "Frost Nova"}}
	r.g.addUnit(a, -6, 1)
	r.g.addUnit(b, -7, -1)
	r.g.mutate(tankG, func(u *world.Unit) { u.X, u.Y, u.Target = -5, 1, mobA })
	r.tick(100 * time.Millisecond)
	if d := r.tick(2200 * time.Millisecond); d == nil || d.Action == "cone_of_cold" {
		t.Fatalf("%+v", d)
	}
}

// ---- out of combat ----

func restRig(t *testing.T, known ...uint32) *rig {
	t.Helper()
	g := newFake(known...)
	buffUp(g)
	return newRig(t, g, Params{Strategies: []string{"frost_mage"}})
}

func TestMageBuffsOutOfCombatWithTheArmorItKnows(t *testing.T) {
	g := newFake(spFrostArmor, spIntellect) // no Ice Armor yet
	r := newRig(t, g, Params{Strategies: []string{"frost_mage"}})
	d := r.tick(time.Second)
	if d == nil || d.Action != "frost_armor" || d.Via != "alt" || d.Target != selfG || d.Spell != spFrostArmor {
		t.Fatalf("Ice Armor is unknown, Frost Armor stands in: %+v", d)
	}
	g.setSelf(func(u *world.Unit) { u.Auras = []world.Aura{{Name: "Frost Armor"}} })
	if d := r.tick(1600 * time.Millisecond); d == nil || d.Action != "arcane_intellect" || d.Target != selfG {
		t.Fatalf("%+v", d)
	}
	buffUp(g)
	if d := r.tick(1600 * time.Millisecond); d != nil || r.idle() != "no_trigger" {
		t.Fatalf("%+v %q", d, r.idle())
	}
	// A buff the server says has under a minute left is renewed.
	left := int64(30_000)
	g.setSelf(func(u *world.Unit) {
		u.Auras = []world.Aura{{Name: "Frost Armor"}, {Name: "Arcane Intellect", RemainingMS: &left}}
	})
	if d := r.tick(time.Second); d == nil || d.Action != "arcane_intellect" {
		t.Fatalf("%+v", d)
	}
}

func TestMageBuffsNeverRunInCombat(t *testing.T) {
	g := newFake(spFrostArmor, spIntellect)
	g.setSelf(func(u *world.Unit) { u.InCombat = true })
	r := newRig(t, g, Params{Strategies: []string{"frost_mage"}})
	if d := r.tick(time.Second); d != nil {
		t.Fatalf("%+v", d)
	}
}

func TestMageDrinksWhenLowOnManaOutOfCombat(t *testing.T) {
	r := restRig(t, spEvocation)
	r.g.items = []world.Item{{Entry: 4540, Count: 5}, {Entry: itemWater, Count: 2}}
	r.g.setSelf(func(u *world.Unit) { u.Power = 500 }) // 50 %
	d := r.tick(time.Second)
	if d == nil || d.Action != "drink" || len(r.g.used) != 1 || r.g.used[0] != itemWater {
		t.Fatalf("%+v used %v", d, r.g.used)
	}
	// Sitting and drinking: nothing more to do.
	r.g.setSelf(func(u *world.Unit) { u.StandState = "sit"; u.Auras = append(u.Auras, world.Aura{Name: "Drink"}) })
	if d := r.tick(6 * time.Second); d != nil || r.idle() != "not_useful:drink" {
		t.Fatalf("%+v %q", d, r.idle())
	}
	// Full: no trigger.
	r.g.setSelf(func(u *world.Unit) { u.Power = manaFull })
	if d := r.tick(time.Second); d != nil || r.idle() != "no_trigger" {
		t.Fatalf("%+v %q", d, r.idle())
	}
}

func TestMagePrefersTheBestDrinkInTheBags(t *testing.T) {
	r := restRig(t)
	r.g.items = []world.Item{{Entry: 1179, Count: 5}, {Entry: 8078, Count: 20}, {Entry: itemWater, Count: 2}}
	r.g.setSelf(func(u *world.Unit) { u.Power = 300; u.Level = 50 })
	r.tick(time.Second)
	if len(r.g.used) != 1 || r.g.used[0] != 8078 {
		t.Fatalf("%v", r.g.used)
	}
}

func TestMageEvocatesWhenNearlyOutOfManaAndFallsBackToDrinking(t *testing.T) {
	r := restRig(t, spEvocation)
	r.g.items = []world.Item{{Entry: itemWater, Count: 2}}
	r.g.setSelf(func(u *world.Unit) { u.Power = 100 }) // 10 %
	if d := r.tick(time.Second); d == nil || d.Action != "evocation" || d.Target != selfG {
		t.Fatalf("%+v", d)
	}
	r.g.st.ServerCooldown(spEvocation, 480_000) // used: 8 minutes
	if d := r.tick(2 * time.Second); d == nil || d.Action != "drink" || d.Via != "alt" || len(r.g.used) != 1 {
		t.Fatalf("Evocation is cooling down: %+v", d)
	}
}

func TestMageConjuresWaterWhenItHasNoneToDrink(t *testing.T) {
	r := restRig(t, spConjure)
	r.g.setSelf(func(u *world.Unit) { u.Power = 300 })
	d := r.tick(time.Second)
	if d == nil || d.Action != "conjure_water" || d.Via != "pre" || d.Spell != spConjure || len(r.g.used) != 0 {
		t.Fatalf("%+v", d)
	}
}

func TestMageDoesNotSitInCombatOrWhileFightingAMob(t *testing.T) {
	r := restRig(t)
	r.g.items = []world.Item{{Entry: itemWater, Count: 2}}
	r.g.setSelf(func(u *world.Unit) { u.Power = 100; u.InCombat = true })
	if d := r.tick(time.Second); d != nil || len(r.g.used) != 0 {
		t.Fatalf("%+v", d)
	}
	r.g.setSelf(func(u *world.Unit) { u.InCombat = false })
	r.g.addUnit(mob(mobA, selfG), 3, 0) // a mob still attacks the mage
	if d := r.tick(time.Second); d != nil && d.Action == "drink" {
		t.Fatalf("%+v", d)
	}
}

func TestDriverGatedUpkeepWaitsForTheRestGate(t *testing.T) {
	g := newFake()
	buffUp(g)
	g.items = []world.Item{{Entry: itemWater, Count: 2}}
	g.setSelf(func(u *world.Unit) { u.Power = 300 })
	cfg := DefaultConfig()
	cfg.Now = g.clk.Now
	cfg.NewTicker = func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} }
	ctl := NewController(t.Context(), g, cfg)
	if _, err := ctl.Start(Params{Strategies: []string{"frost_mage"}, RestGate: true}); err != nil {
		t.Fatal(err)
	}
	defer ctl.Stop()
	b := ctl.b
	g.clk.advance(time.Second)
	if d := b.Tick(t.Context()); d != nil || len(g.used) != 0 || ctl.Status().RestOK {
		t.Fatalf("no upkeep outside the rest gate: %+v", d)
	}
	ctl.Rest(true)
	g.clk.advance(time.Second)
	if d := b.Tick(t.Context()); d == nil || d.Action != "drink" || !ctl.Status().RestOK {
		t.Fatalf("%+v", d)
	}
}

// ---- back-off ----

func TestARefusedCastBacksOffByTheServersReason(t *testing.T) {
	for _, c := range []struct {
		reason string
		hold   time.Duration
	}{{"out_of_range", 1500 * time.Millisecond}, {"no_power", 2 * time.Second}, {"line_of_sight", 3 * time.Second}, {"not_ready", 500 * time.Millisecond}, {"fizzle", time.Second}} {
		t.Run(c.reason, func(t *testing.T) {
			r := frost(t)
			r.g.addUnit(mob(mobA, tankG), 28, 0)
			r.tick(100 * time.Millisecond)
			r.tick(2200 * time.Millisecond) // the first Frostbolt
			r.g.st.CastRefused(spFrostbolt, reasonOf(t, c.reason))
			r.g.st.Clear(spFrostbolt) // the refusal gave the GCD back; only the hold is under test
			// Looking every 100 ms, the brain sends nothing before the hold ended and tries again soon after it.
			var d *Decision
			elapsed := time.Duration(0)
			for elapsed < 6*time.Second && d == nil {
				d = r.tick(100 * time.Millisecond)
				elapsed += 100 * time.Millisecond
				if c.reason == "line_of_sight" && elapsed == 100*time.Millisecond {
					// Step out of the LoS-blocked spot (> losBlockMoved) after observeFailures records it, so only the 3 s spell hold is tested.
					r.g.setSelf(func(u *world.Unit) { u.X = 4 })
				}
			}
			if d == nil || d.Action != "frostbolt" {
				t.Fatalf("%s: never tried again: %+v idle %q", c.reason, d, r.idle())
			}
			if elapsed < c.hold || elapsed > c.hold+1700*time.Millisecond {
				t.Fatalf("%s: cast again after %v, the hold is %v", c.reason, elapsed, c.hold)
			}
			if n := len(r.g.castList()); n != 2 {
				t.Fatalf("%d casts", n)
			}
		})
	}
}

func TestOneRefusalHoldsOnlyOnce(t *testing.T) {
	r := frost(t)
	r.g.addUnit(mob(mobA, tankG), 28, 0)
	r.tick(100 * time.Millisecond)
	r.tick(2200 * time.Millisecond)
	r.g.st.CastRefused(spFrostbolt, reasonOf(t, "out_of_range"))
	r.tick(100 * time.Millisecond)
	r.tick(2 * time.Second)                             // cast again after the hold
	if d := r.tick(1600 * time.Millisecond); d == nil { // the refusal was not seen a second time
		t.Fatal("held again by an old refusal")
	}
}

func TestNotInFrontMakesTheMageFaceItsTarget(t *testing.T) {
	r := frost(t)
	r.g.addUnit(mob(mobA, tankG), 0, 28)                        // due north; the mage faces east
	r.g.mutate(tankG, func(u *world.Unit) { u.X, u.Y = 0, 26 }) // the tank is on it
	r.tick(100 * time.Millisecond)
	r.tick(2200 * time.Millisecond)
	r.g.st.CastRefused(spFrostbolt, reasonOf(t, "not_infront"))
	r.g.st.Clear(spFrostbolt)
	d := r.tick(300 * time.Millisecond)
	if d == nil || d.Action != "face_target" || d.Via != "pre" || len(r.g.faces) != 1 || r.g.faces[0] != mobA {
		t.Fatalf("%+v faces %v", d, r.g.faces)
	}
	if d := r.tick(1200 * time.Millisecond); d == nil || d.Action != "frostbolt" {
		t.Fatalf("after turning: %+v", d)
	}
}

func TestEveryPresetAndStrategyBuilds(t *testing.T) {
	g := newFake()
	pn, sn := Strategies()
	for _, n := range pn {
		if _, err := New(g, DefaultConfig(), Params{Strategies: []string{n}}); err != nil {
			t.Errorf("preset %s: %v", n, err)
		}
	}
	for _, n := range sn {
		_, err := New(g, DefaultConfig(), Params{Strategies: []string{n}})
		standalone := map[string]bool{"combat_dps": true, "role_dps": true, "role_tank": true, "mage_rest": true, "avoid_ground": true, "ranged_position": true, "combat_consumables": true,
			"mage_interrupt": true, "class_interrupt": true, "melee_position": true, "rest_eat": true,
			"role_healer": true, "paladin_holy": true, "rez": true, "healer_position": true, "rest_drink": true, "hunter_position": true, "priest_holy": true, "priest_defense": true, "priest_buffs": true,
			"pet": true, "pet_imp": true, "warlock_upkeep": true, "encounter": true}
		if !standalone[n] && !standaloneClass[n] && err == nil {
			t.Errorf("%s alone must be refused: it uses an action another strategy defines", n)
		}
		if err != nil && !strings.Contains(err.Error(), "face_target") && !strings.Contains(err.Error(), "step_away") {
			t.Errorf("%s: %v", n, err)
		}
	}
	if _, err := New(g, DefaultConfig(), Params{Strategies: []string{"mage_frost", "combat_dps"}}); err != nil {
		t.Errorf("strategies by name: %v", err)
	}
}

func TestBadParams(t *testing.T) {
	g := newFake()
	for _, c := range []struct {
		p    Params
		want string
	}{
		{Params{}, "name at least one"},
		{Params{Strategies: []string{"frost_mage", "warlock_fire"}}, `strategy "warlock_fire" is unknown (presets: `},
		{Params{Strategies: []string{"frost_mage"}, Role: "tank"}, `role "tank"`},
		{Params{Strategies: []string{"mage_frost"}}, "face_target"},
	} {
		if _, err := New(g, DefaultConfig(), c.p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.p, err, c.want)
		}
	}
	b, err := New(g, DefaultConfig(), Params{Strategies: []string{" Frost_Mage "}})
	if err != nil || b.p.Role != "dps" || b.p.OpeningDelay != 2*time.Second {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestEventsCarryTheSpellAndTarget(t *testing.T) {
	r := frost(t)
	r.g.addUnit(mob(mobA, tankG), 28, 0)
	r.tick(100 * time.Millisecond)
	r.tick(2200 * time.Millisecond)
	ev := r.g.events(events.KindBrainDecision)
	last := ev[len(ev)-1]
	if last.SpellID != spFrostbolt || last.TargetGUID != mobA || last.Data["action"] != "frostbolt" || last.Data["trigger"] != "fight_target" || last.Data["relevance"] != RelNormal {
		t.Fatalf("%+v", last)
	}
}

func TestMageOnlyDrinksWhatItsLevelAllows(t *testing.T) {
	r := restRig(t) // level 30
	// Moonberry Juice and Conjured Mineral Water need level 35: the leader never sends them.
	r.g.items = []world.Item{{Entry: 1645, Count: 5}, {Entry: 8077, Count: 20}}
	r.g.setSelf(func(u *world.Unit) { u.Power = 300 })
	for i := 0; i < 5; i++ {
		if d := r.tick(200 * time.Millisecond); d != nil {
			t.Fatalf("%+v", d)
		}
	}
	if len(r.g.used) != 0 {
		t.Fatalf("used %v", r.g.used)
	}
	// A drink of level 25 in the bags is used, though the better ones are there.
	r.g.items = append(r.g.items, world.Item{Entry: 1708, Count: 3})
	if d := r.tick(200 * time.Millisecond); d == nil || d.Action != "drink" || len(r.g.used) != 1 || r.g.used[0] != 1708 {
		t.Fatalf("%+v used %v", d, r.g.used)
	}
	// Level 35: the vendor drink of 35 then comes after the conjured water of 35.
	r2 := restRig(t)
	r2.g.items = []world.Item{{Entry: 1645, Count: 5}, {Entry: 8077, Count: 20}, {Entry: 8766, Count: 1}}
	r2.g.setSelf(func(u *world.Unit) { u.Power = 300; u.Level = 35 })
	r2.tick(time.Second)
	if len(r2.g.used) != 1 || r2.g.used[0] != 8077 {
		t.Fatalf("%v", r2.g.used)
	}
	// Level 45: Morning Glory Dew (45) leads the vendor drinks.
	r3 := restRig(t)
	r3.g.items = []world.Item{{Entry: 1645, Count: 5}, {Entry: 8766, Count: 1}}
	r3.g.setSelf(func(u *world.Unit) { u.Power = 300; u.Level = 45 })
	r3.tick(time.Second)
	if len(r3.g.used) != 1 || r3.g.used[0] != 8766 {
		t.Fatalf("%v", r3.g.used)
	}
}

func TestADrinkIsNotUsedTwiceBeforeTheAuraShows(t *testing.T) {
	r := restRig(t)
	r.g.items = []world.Item{{Entry: itemWater, Count: 2}}
	r.g.setSelf(func(u *world.Unit) { u.Power = 300 })
	if d := r.tick(time.Second); d == nil || d.Action != "drink" {
		t.Fatalf("%+v", d)
	}
	// No Drink aura ever appears (the server refused in a way the brain cannot see). Inside the settle time nothing is
	// sent; after it, the same item is passed over for drinkUseHold, so the rest gate does not loop on it.
	for el := 200 * time.Millisecond; el < drinkUseHold; el += 200 * time.Millisecond {
		if d := r.tick(200 * time.Millisecond); d != nil {
			t.Fatalf("again after %v: %+v", el, d)
		}
	}
	if len(r.g.used) != 1 {
		t.Fatalf("used %v", r.g.used)
	}
	if d := r.tick(time.Second); d == nil || d.Action != "drink" || len(r.g.used) != 2 {
		t.Fatalf("after the hold: %+v %v", d, r.g.used)
	}
}

func TestAnUnusableDrinkLetsTheNextLowerOneBeTried(t *testing.T) {
	r := restRig(t)
	r.g.items = []world.Item{{Entry: 2136, Count: 5}, {Entry: itemWater, Count: 2}} // 15 and 1
	r.g.setSelf(func(u *world.Unit) { u.Power = 300 })
	r.tick(time.Second)
	r.tick(2 * time.Second) // settled, the aura never came
	if len(r.g.used) != 2 || r.g.used[0] != 2136 || r.g.used[1] != itemWater {
		t.Fatalf("%v", r.g.used)
	}
}

func TestFrostNovaCountsAsAnAreaSpell(t *testing.T) {
	r := frost(t)
	r.g.addUnit(mob(mobA, tankG), 28, 0)
	r.g.addUnit(mob(mobB, selfG), 4, 0)
	r.g.addUnit(world.Unit{GUID: 102, Type: "creature", Hostile: true, Health: 10, MaxHealth: 10}, 0, 8) // nobody fights it
	r.tick(100 * time.Millisecond)
	d := r.tick(2200 * time.Millisecond)
	if d == nil || d.Action == "frost_nova" {
		t.Fatalf("Nova would pull the loose mob: %+v", d)
	}
	for _, c := range r.g.castList() {
		if c.spell == spFrostNova {
			t.Fatalf("Nova was cast: %v", r.g.castList())
		}
	}
	// With the loose mob gone, Nova goes.
	r.g.mutate(102, func(u *world.Unit) { u.Dead = true })
	r.g.st.Clear(spFireBlast)
	if d := r.tick(1600 * time.Millisecond); d == nil || d.Action != "frost_nova" {
		t.Fatalf("%+v", d)
	}
}

// ---- refusals of a cast (#353 round 5, live) ----

// TestAForeverRefusalNameFindsTheBrainsHold: the live player run sends the Forever core's refusal names, which spell
// reasons with spaces ("bad targets", "line of sight"); the brain's hold table is the 1.12 layer's underscore names.
// Both layers must find the same hold.
func TestAForeverRefusalNameFindsTheBrainsHold(t *testing.T) {
	r := frost(t)
	for _, c := range []struct {
		name string
		held time.Duration
	}{
		{"out of range", 1500 * time.Millisecond},
		{"bad targets", 2 * time.Second},
		{"line of sight", 3 * time.Second},
		{"not in front", 400 * time.Millisecond},
	} {
		r.g.clk.advance(time.Minute)
		r.g.st.CastRefusedAs(spFrostbolt, world.CastFailureUnmapped, c.name)
		ctx := r.b.newCtx(r.g.clk.Now())
		r.b.observeFailures(ctx)
		if _, held := r.b.mem.held(spFrostbolt, ctx.Now.Add(c.held-time.Millisecond)); !held {
			t.Errorf("%q: not held for %v", c.name, c.held)
		}
		if _, held := r.b.mem.held(spFrostbolt, ctx.Now.Add(c.held+time.Millisecond)); held {
			t.Errorf("%q: held past %v", c.name, c.held)
		}
	}
}

// TestAMobKilledInsideTheBoltIsNotTheBoltsFault replays the live #353 row: a 2.2 s Frostbolt whose mob the group
// kills ends with the server's "bad targets". The bolt is not at fault and must go at the fight's next live mob;
// only the dead unit stays off.
func TestAMobKilledInsideTheBoltIsNotTheBoltsFault(t *testing.T) {
	g := newFake(spFrostbolt)
	g.partyWithTank()
	buffUp(g)
	g.addUnit(mob(mobA, tankG), 20, 0)
	r := newRig(t, g, Params{Strategies: []string{"frost_mage"}})
	r.tick(100 * time.Millisecond)
	if d := r.tick(2200 * time.Millisecond); d == nil || d.Action != "frostbolt" || d.Target != mobA {
		t.Fatalf("%+v", d)
	}
	g.mutate(mobA, func(u *world.Unit) { u.Dead, u.Health = true, 0 }) // the group's damage lands inside the cast
	r.b.mem.mu.Lock()
	r.b.mem.lastCastTarget = mobA
	r.b.mem.mu.Unlock()
	g.st.CastRefusedAs(spFrostbolt, world.CastFailureUnmapped, "bad targets")
	ctx := r.b.newCtx(g.clk.Now())
	r.b.observeFailures(ctx)
	if _, held := r.b.mem.held(spFrostbolt, ctx.Now.Add(time.Second)); held {
		t.Fatal("the bolt was held after a target died inside its cast")
	}
	if _, held := r.b.mem.badTargetHeld(mobA, ctx.Now.Add(time.Second)); !held {
		t.Fatal("the dead mob was not kept off as a cast target")
	}
	// The next live mob of the pack is the bolt's target at once.
	g.addUnit(mob(mobB, tankG), 20, 0)
	g.mutate(tankG, func(u *world.Unit) { u.Target = mobB })
	r.g.clk.advance(1600 * time.Millisecond) // the refusal's GCD
	if d := r.tick(0); d == nil || d.Action != "frostbolt" || d.Target != mobB {
		t.Fatalf("%+v idle %q", d, r.idle())
	}
}

// TestALivingMobsBadTargetsHoldsTheSpellAndThatMob: when the server calls a still-living unit a bad target (it is
// unattackable, tapped or in another phase), the spell waits its hold and that one unit is passed over.
func TestALivingMobsBadTargetsHoldsTheSpellAndThatMob(t *testing.T) {
	g := newFake(spFrostbolt)
	g.partyWithTank()
	buffUp(g)
	g.addUnit(mob(mobA, tankG), 20, 0)
	r := newRig(t, g, Params{Strategies: []string{"frost_mage"}})
	r.tick(100 * time.Millisecond)
	r.tick(2200 * time.Millisecond)
	r.b.mem.mu.Lock()
	r.b.mem.lastCastTarget = mobA
	r.b.mem.mu.Unlock()
	g.st.CastRefusedAs(spFrostbolt, world.CastFailureUnmapped, "bad targets")
	ctx := r.b.newCtx(g.clk.Now())
	r.b.observeFailures(ctx)
	if _, held := r.b.mem.held(spFrostbolt, ctx.Now.Add(time.Second)); !held {
		t.Fatal("the spell was not held after a bad target")
	}
	if _, held := r.b.mem.badTargetHeld(mobA, ctx.Now.Add(time.Second)); !held {
		t.Fatal("the refused unit was not kept off")
	}
}

// TestABadTargetUnitHoldIsForHarmfulCastsOnly: a unit the server refused as a harmful cast's target stays off harmful
// casts, but a heal or resurrection at the same unit is another cast — an ally a refused resurrection named is not a
// bad target for the heal that saves it.
func TestABadTargetUnitHoldIsForHarmfulCastsOnly(t *testing.T) {
	r := frost(t) // the tank's row stands 25 yd away and alive
	r.g.addUnit(mob(mobA, selfG), 4, 0)
	ctx := r.b.newCtx(r.g.clk.Now())
	r.b.mem.mu.Lock()
	r.b.mem.badTarget, r.b.mem.badTargetUntil = tankG, ctx.Now.Add(time.Minute)
	r.b.mem.mu.Unlock()
	heal := &Action{Name: "heal", Spell: "Frostbolt", Target: func(*Ctx) world.GUID { return tankG }}
	if ok, why := castable(ctx, heal, r.b.mem); !ok {
		t.Fatalf("a friendly cast at the held unit was refused: %s", why)
	}
	r.b.mem.mu.Lock()
	r.b.mem.badTarget, r.b.mem.badTargetUntil = mobA, ctx.Now.Add(time.Minute)
	r.b.mem.mu.Unlock()
	harm := &Action{Name: "bolt", Spell: "Frostbolt", Harmful: true, Target: func(*Ctx) world.GUID { return mobA }}
	if ok, why := castable(ctx, harm, r.b.mem); ok || why != "bad_target" {
		t.Fatalf("a harmful cast at the held mob: ok=%v why=%q", ok, why)
	}
}

// ---- #353 round 6: target pick, pre-cast target checks and Frost Nova guards ----

func TestFrostMageTargetPickTable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T) (*rig, *fakeGame)
		wantID world.GUID
	}{
		{
			name: "target kept after first mob dies and tank switches",
			setup: func(t *testing.T) (*rig, *fakeGame) {
				r := frost(t)
				r.g.addUnit(mob(mobA, tankG), 22, 0)
				r.g.addUnit(mob(mobB, tankG), 24, 0)
				r.tick(100 * time.Millisecond)
				r.tick(2200 * time.Millisecond) // bolt at mobA
				r.g.mutate(mobA, func(u *world.Unit) { u.Dead, u.Health = true, 0 })
				r.g.mutate(tankG, func(u *world.Unit) { u.Target = mobB })
				return r, r.g
			},
			wantID: mobB,
		},
		{
			name: "target kept after first mob dies with stale tank target via party attacker",
			setup: func(t *testing.T) (*rig, *fakeGame) {
				r := frost(t)
				r.g.party = append(r.g.party, Member{Name: "Hilda", GUID: healG, Online: true})
				r.g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 10, 0)
				r.g.addUnit(mob(mobA, tankG), 22, 0)
				r.g.addUnit(mob(mobB, healG), 22, 2)
				r.tick(100 * time.Millisecond)
				r.tick(2200 * time.Millisecond) // bolt at mobA
				// First mob dies, tank still points at dead mobA, mobB is attacking healer.
				r.g.mutate(mobA, func(u *world.Unit) { u.Dead, u.Health = true, 0 })
				return r, r.g
			},
			wantID: mobB,
		},
		{
			name: "mob attacking a healer counts without tank target",
			setup: func(t *testing.T) (*rig, *fakeGame) {
				r := frost(t)
				r.g.mutate(tankG, func(u *world.Unit) { u.Target = 0 })
				r.g.party = append(r.g.party, Member{Name: "Hilda", GUID: healG, Online: true})
				r.g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 10, 0)
				r.g.addUnit(mob(mobB, healG), 22, 0)
				r.tick(100 * time.Millisecond)
				r.tick(1500 * time.Millisecond)
				return r, r.g
			},
			wantID: mobB,
		},
		{
			name: "out-of-range focus falls back to party attacker in range without tank target",
			setup: func(t *testing.T) (*rig, *fakeGame) {
				g := newFake(spFrostbolt, spFireBlast, spFrostNova, spCone)
				buffUp(g)
				g.partyWithTank()
				g.mutate(tankG, func(u *world.Unit) { u.Target = 0 })
				g.party = append(g.party, Member{Name: "Hilda", GUID: healG, Online: true})
				g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 10, 0)
				g.addUnit(mob(mobA, tankG), 45, 0) // focus out of Frostbolt 30 yd range
				g.addUnit(mob(mobB, healG), 22, 0) // in range attacking healer
				cfg := DefaultConfig()
				cfg.Now = g.clk.Now
				b, err := New(focusGame{fakeGame: g, focus: mobA}, cfg, Params{Strategies: []string{"frost_mage"}, NoMove: true})
				if err != nil {
					t.Fatal(err)
				}
				r := &rig{t: t, g: g, b: b}
				r.tick(100 * time.Millisecond)
				r.tick(1500 * time.Millisecond)
				return r, g
			},
			wantID: mobB,
		},
		{
			name: "party pick skips crowd-controlled and confused mobs for un-CCd attacker",
			setup: func(t *testing.T) (*rig, *fakeGame) {
				r := frost(t)
				r.g.mutate(tankG, func(u *world.Unit) { u.Target = 0 })
				r.g.party = append(r.g.party, Member{Name: "Hilda", GUID: healG, Online: true})
				r.g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 10, 0)
				sheep := mob(mobA, healG)
				sheep.Auras = []world.Aura{{Name: "Polymorph", SpellID: spPolymorph, Harmful: true}}
				confused := mob(world.GUID(102), healG)
				confused.Flags = unitFlagConfused
				r.g.addUnit(sheep, 18, 0)
				r.g.addUnit(confused, 20, 0)
				r.g.addUnit(mob(mobB, healG), 22, 0)
				r.tick(100 * time.Millisecond)
				r.tick(1500 * time.Millisecond)
				return r, r.g
			},
			wantID: mobB,
		},
		{
			name: "stunned party attacker is picked",
			setup: func(t *testing.T) (*rig, *fakeGame) {
				r := frost(t)
				r.g.mutate(tankG, func(u *world.Unit) { u.Target = 0 })
				r.g.party = append(r.g.party, Member{Name: "Hilda", GUID: healG, Online: true})
				r.g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 10, 0)
				stunned := mob(mobB, healG)
				stunned.Flags = unitFlagStunned
				r.g.addUnit(stunned, 20, 0)
				r.tick(100 * time.Millisecond)
				r.tick(1500 * time.Millisecond)
				return r, r.g
			},
			wantID: mobB,
		},
		{
			name: "gouged and stunned party attacker is picked",
			setup: func(t *testing.T) (*rig, *fakeGame) {
				r := frost(t)
				r.g.mutate(tankG, func(u *world.Unit) { u.Target = 0 })
				r.g.party = append(r.g.party, Member{Name: "Hilda", GUID: healG, Online: true})
				r.g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 10, 0)
				gouged := mob(mobB, healG)
				gouged.Flags = unitFlagStunned
				gouged.Auras = []world.Aura{{Name: "Gouge", SpellID: 1776, Harmful: true}}
				r.g.addUnit(gouged, 20, 0)
				r.tick(100 * time.Millisecond)
				r.tick(1500 * time.Millisecond)
				return r, r.g
			},
			wantID: mobB,
		},
		{
			name: "usable tank target is preferred over party attacker",
			setup: func(t *testing.T) (*rig, *fakeGame) {
				r := frost(t)
				r.g.party = append(r.g.party, Member{Name: "Hilda", GUID: healG, Online: true})
				r.g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 10, 0)
				r.g.addUnit(mob(mobA, tankG), 22, 0)
				r.g.addUnit(mob(mobB, healG), 18, 0)
				r.tick(100 * time.Millisecond)
				r.tick(1500 * time.Millisecond)
				return r, r.g
			},
			wantID: mobA,
		},
		{
			name: "stale or empty driver focus falls back to mob attacking healer",
			setup: func(t *testing.T) (*rig, *fakeGame) {
				g := newFake(spFrostbolt, spFireBlast, spFrostNova, spCone)
				buffUp(g)
				g.partyWithTank()
				g.mutate(tankG, func(u *world.Unit) { u.Target = 0 })
				g.party = append(g.party, Member{Name: "Hilda", GUID: healG, Online: true})
				g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 10, 0)
				g.addUnit(mob(mobA, tankG), 22, 0)
				g.mutate(mobA, func(u *world.Unit) { u.Dead, u.Health = true, 0 })
				g.addUnit(mob(mobB, healG), 22, 2)
				cfg := DefaultConfig()
				cfg.Now = g.clk.Now
				b, err := New(focusGame{fakeGame: g, focus: mobA}, cfg, Params{Strategies: []string{"frost_mage"}, NoMove: true})
				if err != nil {
					t.Fatal(err)
				}
				r := &rig{t: t, g: g, b: b}
				r.tick(100 * time.Millisecond)
				r.tick(1500 * time.Millisecond)
				return r, g
			},
			wantID: mobB,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := tc.setup(t)
			d := r.tick(1600 * time.Millisecond)
			if d == nil || d.Result != ResultOK || d.Target != tc.wantID {
				t.Fatalf("got decision %+v (idle %q), want cast at %d", d, r.idle(), tc.wantID)
			}
			if c := g.lastCast(t); c.target != tc.wantID {
				t.Fatalf("last cast targeted %d, want %d", c.target, tc.wantID)
			}
		})
	}

	t.Run("tank target out of range falls back to usable party attacker", func(t *testing.T) {
		r := frost(t)
		r.g.party = append(r.g.party, Member{Name: "Hilda", GUID: healG, Online: true})
		r.g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 10, 0)
		r.g.addUnit(mob(mobA, tankG), 45, 0) // out of Frostbolt range, still tank's target
		r.g.addUnit(mob(mobB, healG), 22, 0) // in range attacking healer
		r.tick(100 * time.Millisecond)
		r.g.clk.advance(2100 * time.Millisecond)
		ctx := r.b.newCtx(r.g.clk.Now())
		if f := ValFight.Get(ctx); f.Mob == nil || f.Mob.GUID != mobB || f.Source != "party" {
			t.Fatalf("got fight %+v, want party attacker mobB", f)
		}
		if d := r.tick(100 * time.Millisecond); d == nil || d.Result != ResultOK || d.Target != mobB {
			t.Fatalf("expected cast at usable party attacker mobB, got %+v idle=%q", d, r.idle())
		}
	})

	t.Run("party pick never breaks sheep, shackle, sap, sleep, or confused mobs", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			auras []world.Aura
			flags uint32
		}{
			{name: "polymorph", auras: []world.Aura{{Name: "Polymorph", SpellID: spPolymorph, Harmful: true}}},
			{name: "shackle", auras: []world.Aura{{Name: "Shackle Undead", Harmful: true}}},
			{name: "sap", auras: []world.Aura{{Name: "Sap", Harmful: true}}},
			{name: "sleep", auras: []world.Aura{{Name: "Sleep", Harmful: true}}},
			{name: "confused flag without auras", flags: unitFlagConfused},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := frost(t)
				r.g.mutate(tankG, func(u *world.Unit) { u.Target = 0 })
				r.g.party = append(r.g.party, Member{Name: "Hilda", GUID: healG, Online: true})
				r.g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 10, 0)
				cc := mob(mobA, healG)
				cc.Auras = tc.auras
				cc.Flags = tc.flags
				r.g.addUnit(cc, 22, 0)
				r.tick(100 * time.Millisecond)
				if d := r.tick(2200 * time.Millisecond); d != nil || len(r.g.castList()) != 0 {
					t.Fatalf("broke %s CC: decision=%+v casts=%v", tc.name, d, r.g.castList())
				}
			})
		}
	})
}

func TestPreCastTargetChecksTable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(g *fakeGame, pf *posFake)
		wantWhy string
	}{
		{
			name:    "dead unit flag",
			mutate:  func(g *fakeGame, _ *posFake) { g.mutate(mobA, func(u *world.Unit) { u.Dead = true }) },
			wantWhy: "target_dead",
		},
		{
			name:    "zero health with max health",
			mutate:  func(g *fakeGame, _ *posFake) { g.mutate(mobA, func(u *world.Unit) { u.Health = 0 }) },
			wantWhy: "target_dead",
		},
		{
			name:    "friendly target",
			mutate:  func(g *fakeGame, _ *posFake) { g.mutate(mobA, func(u *world.Unit) { u.Hostile = false }) },
			wantWhy: "target_not_hostile",
		},
		{
			name: "unattackable unit flag",
			mutate: func(g *fakeGame, _ *posFake) {
				g.mutate(mobA, func(u *world.Unit) { u.Flags = unitFlagNonAttackable })
			},
			wantWhy: "target_not_hostile",
		},
		{
			name:    "out of range",
			mutate:  func(g *fakeGame, _ *posFake) { g.mutate(mobA, func(u *world.Unit) { u.X = 45 }) },
			wantWhy: "out_of_range",
		},
		{
			name: "line of sight blocked",
			mutate: func(_ *fakeGame, pf *posFake) {
				pf.blocked = wallRect(10, -10, 12, 10)
			},
			wantWhy: "line_of_sight",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFake(spFrostbolt)
			pf := &posFake{fakeGame: g}
			g.addUnit(mob(mobA, selfG), 22, 0)
			cfg := DefaultConfig()
			cfg.Now = g.clk.Now
			b, err := New(pf, cfg, Params{Strategies: []string{"frost_mage"}, NoMove: true})
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(g, pf)
			ctx := b.newCtx(g.clk.Now())
			bolt := &Action{Name: "frostbolt", Spell: "Frostbolt", Harmful: true, Target: func(*Ctx) world.GUID { return mobA }}
			ok, why := castable(ctx, bolt, b.mem)
			if ok || why != tc.wantWhy {
				t.Fatalf("castable = (%v, %q), want (false, %q)", ok, why, tc.wantWhy)
			}
			// A full tick must send zero casts when the only target fails pre-cast checks.
			if d := b.Tick(context.Background()); d != nil || len(g.castList()) != 0 {
				t.Fatalf("expected no cast, got %+v casts=%v", d, g.castList())
			}
		})
	}

	t.Run("blocked party attacker picks next live hostile in LoS and range", func(t *testing.T) {
		g := newFake(spFrostbolt)
		pf := &posFake{fakeGame: g}
		buffUp(g)
		g.partyWithTank()
		g.mutate(tankG, func(u *world.Unit) { u.Target = 0 })
		g.party = append(g.party, Member{Name: "Hilda", GUID: healG, Online: true})
		g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 0, 10)
		g.addUnit(mob(mobA, healG), 22, 0)
		g.addUnit(mob(mobB, healG), 0, 20)
		pf.blocked = wallRect(10, -5, 12, 5) // blocks mobA at (22, 0), clear to mobB at (0, 20)
		r := rigOn(t, pf, g, Params{Strategies: []string{"frost_mage"}, NoMove: true})
		r.tick(100 * time.Millisecond)
		d := r.tick(2200 * time.Millisecond)
		if d == nil || d.Action != "frostbolt" || d.Target != mobB {
			t.Fatalf("expected fallback cast at mobB, got %+v idle=%q", d, r.idle())
		}
	})

	t.Run("blocked tank target picks usable party attacker", func(t *testing.T) {
		g := newFake(spFrostbolt)
		pf := &posFake{fakeGame: g}
		buffUp(g)
		g.partyWithTank()
		g.party = append(g.party, Member{Name: "Hilda", GUID: healG, Online: true})
		g.addUnit(world.Unit{GUID: healG, Type: "player", Name: "Hilda", Class: ClassPriest, InParty: true, Health: 700, MaxHealth: 700}, 0, 10)
		g.addUnit(mob(mobA, tankG), 22, 0)
		g.addUnit(mob(mobB, healG), 0, 20)
		pf.blocked = wallRect(10, -5, 12, 5) // blocks mobA at (22, 0), clear to mobB at (0, 20)
		r := rigOn(t, pf, g, Params{Strategies: []string{"frost_mage"}, NoMove: true})
		r.tick(100 * time.Millisecond)
		d := r.tick(2200 * time.Millisecond)
		if d == nil || d.Action != "frostbolt" || d.Target != mobB || d.Result != ResultOK {
			t.Fatalf("expected frostbolt on usable party attacker mobB, got decision=%+v idle=%q casts=%v", d, r.idle(), g.castList())
		}
	})
}

// noCooldownFake forwards Cast without calling spellstate.CastWent, verifying the brain's client-side cooldown guard.
type noCooldownFake struct{ *fakeGame }

func (n *noCooldownFake) Cast(_ context.Context, spell uint32, target world.GUID) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.casts = append(n.casts, castCall{spell, target})
	return nil
}

func TestFrostNovaRadiusAndCooldownGuardTable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rotation string
		maxDist  float32
	}{
		{name: "mage_frost", rotation: "", maxDist: 7},
		{name: "rot:frost_mage", rotation: "frost_mage", maxDist: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, sub := range []struct {
				name     string
				dist     float32
				health   uint32
				dead     bool
				wantCast bool
			}{
				{name: "mob outside 10 yd (11 yd)", dist: 11, health: 500, wantCast: false},
				// The model position leads the server's by the movement lag, so a mob at the model's edge of the
				// radius can stand outside the core's when the instant nova resolves (the live #353 row: 8.6 yd by
				// the model, the nova hit nothing). Only a mob comfortably inside counts.
				{name: "mob at the model's edge of the radius (9 yd)", dist: 9, health: 500, wantCast: false},
				{name: "mob just outside the counted reach (7.1 yd)", dist: 7.1, health: 500, wantCast: false},
				{name: "dead mob within 10 yd", dist: 5, health: 0, dead: true, wantCast: false},
				{name: "zero-health mob within 10 yd", dist: 5, health: 0, wantCast: false},
				{name: "live mob within radius", dist: tc.maxDist, health: 500, wantCast: true},
			} {
				t.Run(sub.name, func(t *testing.T) {
					g := newFake(spFrostNova) // only Frost Nova known, so nothing else fires
					buffUp(g)
					m := mob(mobA, selfG)
					m.Health = sub.health
					m.Dead = sub.dead
					g.addUnit(m, sub.dist, 0)
					r := rigOn(t, &noCooldownFake{fakeGame: g}, g, Params{Strategies: []string{"frost_mage"}, Rotation: tc.rotation})
					d := r.tick(100 * time.Millisecond)
					gotCast := d != nil && d.Action == "frost_nova" && d.Result == ResultOK
					if gotCast != sub.wantCast {
						t.Fatalf("cast=%v (decision %+v idle %q), want %v", gotCast, d, r.idle(), sub.wantCast)
					}
				})
			}

			t.Run("short client hold blocks same-ms repeat without masking real cooldown", func(t *testing.T) {
				g := newFake(spFrostNova)
				buffUp(g)
				g.addUnit(mob(mobA, selfG), 5, 0)
				r := rigOn(t, &noCooldownFake{fakeGame: g}, g, Params{Strategies: []string{"frost_mage"}, Rotation: tc.rotation})
				d := r.tick(100 * time.Millisecond)
				if d == nil || d.Action != "frost_nova" || d.Result != ResultOK {
					t.Fatalf("first nova failed: %+v idle=%q", d, r.idle())
				}
				// Repeated ticks inside the ~1.5 s client hold (including 0 ms same-ms ticks) must not re-cast Frost Nova.
				for _, dt := range []time.Duration{0, time.Millisecond, 500 * time.Millisecond, 900 * time.Millisecond} {
					if d2 := r.tick(dt); d2 != nil && d2.Action == "frost_nova" {
						t.Fatalf("repeated Frost Nova inside client hold after +%v: %+v", dt, d2)
					}
				}
				if got := len(g.castList()); got != 1 {
					t.Fatalf("got %d Frost Nova casts inside client hold, want 1", got)
				}
				// Once the short client hold elapses, spellstate's real cooldown decides (here none, so it fires again).
				if d3 := r.tick(200 * time.Millisecond); d3 == nil || d3.Action != "frost_nova" || d3.Result != ResultOK {
					t.Fatalf("after client hold elapsed: %+v idle=%q", d3, r.idle())
				}
			})

			t.Run("stunned mob inside radius allows Frost Nova", func(t *testing.T) {
				for _, sub := range []struct {
					name  string
					auras []world.Aura
				}{
					{name: "stunned flag"},
					{name: "gouge with stunned flag", auras: []world.Aura{{Name: "Gouge", SpellID: 1776, Harmful: true}}},
				} {
					t.Run(sub.name, func(t *testing.T) {
						g := newFake(spFrostNova)
						buffUp(g)
						stunned := mob(mobA, selfG)
						stunned.Flags = unitFlagStunned
						stunned.Auras = sub.auras
						g.addUnit(stunned, tc.maxDist, 0)
						r := rigOn(t, &noCooldownFake{fakeGame: g}, g, Params{Strategies: []string{"frost_mage"}, Rotation: tc.rotation})
						d := r.tick(100 * time.Millisecond)
						if d == nil || d.Action != "frost_nova" || d.Result != ResultOK {
							t.Fatalf("expected Frost Nova near stunned mob (%s), got %+v idle=%q", sub.name, d, r.idle())
						}
					})
				}
			})

			t.Run("crowd-controlled mob inside radius vetoes Frost Nova beside valid target", func(t *testing.T) {
				for _, hostile := range []bool{true, false} {
					g := newFake(spFrostNova)
					buffUp(g)
					g.addUnit(mob(mobA, selfG), tc.maxDist, 0)
					sheep := mob(mobB, 0)
					sheep.Hostile = hostile
					sheep.Auras = []world.Aura{{Name: "Polymorph", SpellID: spPolymorph, Harmful: true}}
					g.addUnit(sheep, tc.maxDist, 0)
					r := rigOn(t, &noCooldownFake{fakeGame: g}, g, Params{Strategies: []string{"frost_mage"}, Rotation: tc.rotation})
					if d := r.tick(100 * time.Millisecond); d != nil && d.Action == "frost_nova" {
						t.Fatalf("hostile=%v: Frost Nova fired near Polymorphed mob: %+v", hostile, d)
					}
					if got := len(g.castList()); got != 0 {
						t.Fatalf("hostile=%v: got %d Frost Nova casts near CC, want 0", hostile, got)
					}
				}
			})

			t.Run("shortened spellstate cooldown and Cold Snap reset allow Frost Nova", func(t *testing.T) {
				const spColdSnap = 12472
				g := newFake(spFrostNova, spColdSnap)
				buffUp(g)
				g.addUnit(mob(mobA, selfG), 5, 0)
				r := rigOn(t, g, g, Params{Strategies: []string{"frost_mage"}, Rotation: tc.rotation})
				d := r.tick(100 * time.Millisecond)
				if d == nil || d.Action != "frost_nova" || d.Result != ResultOK {
					t.Fatalf("first nova failed: %+v idle=%q", d, r.idle())
				}
				// Simulate Improved Frost Nova (21 s real cooldown in spellstate).
				g.st.Clear(spFrostNova)
				g.st.ServerCooldown(spFrostNova, 21_000)
				if d2 := r.tick(20 * time.Second); d2 != nil && d2.Action == "frost_nova" {
					t.Fatalf("Frost Nova fired before 21 s spellstate cooldown: %+v", d2)
				}
				if d3 := r.tick(1500 * time.Millisecond); d3 == nil || d3.Action != "frost_nova" || d3.Result != ResultOK {
					t.Fatalf("Frost Nova blocked past 21 s real cooldown: %+v idle=%q", d3, r.idle())
				}
				// Inside the 1.5 s client hold, casting Cold Snap clears both the client hold and spellstate cooldown.
				ctx := r.b.newCtx(g.clk.Now())
				if err := ctx.cast(context.Background(), spColdSnap, selfG); err != nil {
					t.Fatalf("Cold Snap cast: %v", err)
				}
				g.st.ClearAll()
				if d4 := r.tick(400 * time.Millisecond); d4 == nil || d4.Action != "frost_nova" || d4.Result != ResultOK {
					t.Fatalf("Frost Nova still held after Cold Snap: %+v idle=%q", d4, r.idle())
				}
			})
		})
	}
	t.Run("incompatible Frost Nova rotation rows are rejected", func(t *testing.T) {
		for _, body := range []string{
			`{"version":1,"name":"bad_nova_swing","class":"mage","spec":"frost","replaces":["mage_frost"],"priorities":[{"id":"nova","spell":"Frost Nova","kind":"next_swing","level":10}]}`,
			`{"version":1,"name":"bad_nova_id_heal","class":"mage","spec":"frost","replaces":["mage_frost"],"priorities":[{"id":"nova","spell_id":122,"target":"heal","level":10}]}`,
		} {
			if _, err := ParseRotation([]byte(body)); err == nil {
				t.Fatalf("expected ParseRotation to reject %s", body)
			}
		}
	})
}
