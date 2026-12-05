package brain

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/world"
)

// Strategies and presets. A preset is a list of strategies; a strategy is a Go literal built by a constructor, so
// adding a class is adding constructors and one preset line, not touching the engine.
var (
	strategyBuilders = map[string]func() *Strategy{
		"base":       baseStrategy,
		"combat_dps": combatDPS,
		"mage_frost": mageFrost,
		"mage_rest":  mageRest,

		"ranged_position":    rangedPosition,
		"avoid_ground":       avoidGround,
		"mage_defense":       mageDefense,
		"mage_interrupt":     mageInterrupt,
		"combat_consumables": combatConsumables,
		"wand":               wandStrategy,
		"rest_eat":           restEat,
	}
	presets = map[string][]string{
		"frost_mage": {"combat_dps", "mage_frost", "mage_rest", "ranged_position", "avoid_ground", "mage_defense", "mage_interrupt",
			"combat_consumables", "wand", "rest_eat"},
	}
)

// aliases are other names of strategies: role_dps is combat_dps under the name of its role (see roles.go).
var aliases = map[string]string{}

// Strategies lists the names brain_start accepts: presets, then strategies.
func Strategies() (presetNames, strategyNames []string) {
	for n := range presets {
		presetNames = append(presetNames, n)
	}
	for n := range strategyBuilders {
		if n != "base" {
			strategyNames = append(strategyNames, n)
		}
	}
	for n := range aliases {
		strategyNames = append(strategyNames, n)
	}
	sort.Strings(presetNames)
	sort.Strings(strategyNames)
	return
}

// Resolve expands presets and builds the strategies, the base strategy first. names returns what is active.
func Resolve(want []string) (out []*Strategy, names []string, err error) {
	return ResolveFor(want, ResolveOpts{})
}

// ResolveOpts are the options of a brain that change which strategies run.
type ResolveOpts struct {
	// Rotation names a rotation file (rotation.go): its strategy "rot:<name>" is added and the strategies it replaces are left out.
	Rotation string
	// Encounters says the brain plays a plan with boss tactics: the encounter strategy and avoid_ground (which leaves the places the
	// tactics mark) are added.
	Encounters bool
}

// ResolveFor is Resolve with options.
func ResolveFor(want []string, o ResolveOpts) (out []*Strategy, names []string, err error) {
	var flat []string
	for _, w := range want {
		w = strings.ToLower(strings.TrimSpace(w))
		if a, ok := aliases[w]; ok {
			w = a
		}
		if p, ok := presets[w]; ok {
			flat = append(flat, p...)
		} else {
			flat = append(flat, w)
		}
	}
	if len(flat) == 0 {
		return nil, nil, fmt.Errorf("strategies: name at least one")
	}
	if o.Rotation != "" {
		rot, err := rotationNamed(o.Rotation)
		if err != nil {
			return nil, nil, err
		}
		if flat, err = rot.apply(flat); err != nil {
			return nil, nil, err
		}
	}
	if o.Encounters {
		flat = append(flat, "avoid_ground", "encounter")
	}
	flat = append([]string{"base"}, flat...)
	seen := map[string]bool{}
	for _, n := range flat {
		if seen[n] {
			continue
		}
		seen[n] = true
		if strings.HasPrefix(n, "rot:") {
			st, err := rotationStrategy(n)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, st)
			names = append(names, n)
			continue
		}
		mk, ok := strategyBuilders[n]
		if !ok {
			pn, sn := Strategies()
			return nil, nil, fmt.Errorf("strategy %q is unknown (presets: %s; strategies: %s)", n, strings.Join(pn, ", "), strings.Join(sn, ", "))
		}
		out = append(out, mk())
		names = append(names, n)
	}
	if err := checkRotationActions(out); err != nil {
		return nil, nil, err
	}
	// The strategies must make a brain: no stub among them, and one role at most (so that dungeon_run's brain option is refused up
	// front, not at the first rest gate).
	if _, err := resolveRole("", out, names); err != nil {
		return nil, nil, err
	}
	return out, names, nil
}

// ---- shared values ----

// Fight is what the brain is fighting: the mob, who made it the mob, and how long the fight has gone on.
type Fight struct {
	Mob    *world.Unit
	Tank   *world.Unit
	Source string        // "focus" (a driver's kill order), "tank" (the tank's target), "self" (a mob that attacks the player), "party" (a mob on another member), "selected", or "loose" (a tanking player's add)
	Since  time.Duration // how long a mob has been there to fight, 0 when none
	// Engaged is how long the tank has stood within its melee reach of the mob (once seen on that mob), 0 while it
	// has not. The 1.12 client has no threat API, so this is the brain's stand-in for the tank's first hit on the
	// pull: a tank in reach swings within one weapon speed, a tank still walking does not.
	Engaged time.Duration
}

// quietGap is how long no mob may be there before the next one starts a new fight (and a new opening delay).
const quietGap = 3 * time.Second

// pullEngageWait bounds how long the tank's contact holds a harmful cast back: a tank the model never places next to
// its mob (a chase, a bad position row) must not idle the whole group's damage for the rest of the fight.
const pullEngageWait = 15 * time.Second

// tankRank orders classes by how likely they are to be the tank: warrior, paladin, druid.
func tankRank(class uint8) int {
	switch class {
	case 1:
		return 0
	case 2:
		return 1
	case 11:
		return 2
	}
	return 3
}

const (
	unitFlagNonAttackable  = 0x00000002
	unitFlagNotAttackable  = 0x00000080
	unitFlagNonAttackable2 = 0x00010000
	unitFlagStunned        = 0x00040000
	unitFlagConfused       = 0x00400000
)

var breakCCMechanics = map[uint8]bool{10: true, 13: true, 14: true, 17: true, 18: true, 20: true, 23: true, 30: true}

func unitUnattackable(u *world.Unit) bool {
	return u.Flags&(unitFlagNonAttackable|unitFlagNotAttackable|unitFlagNonAttackable2) != 0
}

func unitCrowdControlled(c *Ctx, u *world.Unit) bool {
	if u == nil {
		return false
	}
	if u.CrowdControlled() || u.Flags&unitFlagConfused != 0 {
		return true
	}
	for _, a := range u.Auras {
		name := a.Name
		if name == "" && c != nil && c.Data != nil {
			name = c.Data.Name(a.SpellID)
		}
		if strings.EqualFold(name, "Gouge") {
			continue
		}
		if strings.EqualFold(name, "Sleep") || strings.EqualFold(name, "Freezing Trap") {
			return true
		}
		if c != nil {
			if m, ok := c.Meta(a.SpellID); ok && breakCCMechanics[m.Mechanic] {
				return true
			}
		}
	}
	return false
}

func mayBeHostileMob(u *world.Unit) bool {
	return u != nil && u.Type != "player" && u.NPCFlags == 0 && !u.Dead && !(u.MaxHealth > 0 && u.Health == 0) && !unitUnattackable(u)
}

func hostileMob(u *world.Unit) bool {
	return u != nil && u.Type != "player" && u.Hostile && !u.Dead && !(u.MaxHealth > 0 && u.Health == 0) && !unitUnattackable(u)
}

// isPartyMember reports whether guid is the player or an online, living party member.
func isPartyMember(c *Ctx, guid world.GUID) bool {
	if guid == 0 {
		return false
	}
	if guid == c.Self.GUID {
		return true
	}
	for _, m := range c.Party {
		if m.GUID != guid || !m.Online || m.Dead {
			continue
		}
		if u, ok := c.Unit(m.GUID); ok && (u.Dead || (u.MaxHealth > 0 && u.Health == 0)) {
			return false
		}
		return true
	}
	return false
}

func maxTargetRange(c *Ctx) float64 {
	switch c.Class().ID {
	case ClassHunter:
		return 35 + rangeSlack
	case ClassMage, ClassWarlock, ClassPriest, ClassShaman:
		return 30 + rangeSlack
	}
	if c.P.NoMove {
		return meleeReach
	}
	return 0
}

// targetUsable reports whether u is a target the player can cast at or fight now: alive, hostile, not held by a
// "bad targets" refusal, in line of sight, and within the class's range when range-bound.
func targetUsable(c *Ctx, u *world.Unit) bool {
	if !hostileMob(u) {
		return false
	}
	if _, bad := c.mem.badTargetHeld(u.GUID, c.Now); bad {
		return false
	}
	if clear, known := c.LineOfSight(u); known && !clear {
		return false
	}
	if maxR := maxTargetRange(c); maxR > 0 {
		if u.Distance < 0 || float64(u.Distance) > maxR {
			return false
		}
	}
	return true
}

// FocusGame is a game whose driver owns the kill order: Focus is the unit it is fighting now. The brain takes that
// unit before the tank's target, a mob on the player or the selection, and only a cast's own target can differ (an
// interrupt names the caster, a heal the ally). The player run implements it with its skull.
type FocusGame interface {
	Focus() world.GUID
}

// ValFight finds the mob to fight. A FocusGame's focus comes first when it is a living combat mob; when the focus
// is empty, stale or unusable, or without a FocusGame, it picks the tank's current target first, else any mob
// attacking the player or a party member, and last (without a FocusGame) the player's own selected target when it
// is in combat. It prefers a usable target (in range and line of sight, not refused) over one that cannot be hit,
// and keeps the fight's clock for the opening delay.
var ValFight = &Value[Fight]{Name: "fight", Calc: func(c *Ctx) Fight {
	f := Fight{}
	var focusMob *world.Unit
	hasFocusGame := false
	if focus, ok := c.G.(FocusGame); ok {
		hasFocusGame = true
		if id := focus.Focus(); id != 0 {
			if u, ok := c.Unit(id); ok && hostileMob(u) && u.InCombat && !neverTarget(c, u) {
				focusMob = u
			}
		}
	}
	tankRole := c.P.Role == RoleTank
	var roleTankMob *world.Unit
	var roleTankSrc string
	if tankRole { // the player holds the mobs: a loose add, then a mob on the player (roles.go)
		f.Tank = &c.Self
		roleTankMob, roleTankSrc = tankMob(c)
	}
	var tanks []*world.Unit
	for _, m := range c.Party {
		if tankRole || !m.Online || m.Dead {
			continue
		}
		u, ok := c.Unit(m.GUID)
		if !ok || u.Dead {
			continue
		}
		if c.P.Tank != "" && !strings.EqualFold(m.Name, c.P.Tank) {
			continue
		}
		tanks = append(tanks, u)
	}
	sort.SliceStable(tanks, func(i, j int) bool { return tankRank(tanks[i].Class) < tankRank(tanks[j].Class) })
	var tankTarget *world.Unit
	for _, t := range tanks {
		if mob, ok := c.Unit(t.Target); ok && hostileMob(mob) && mob.InCombat {
			f.Tank = t
			if !neverTarget(c, mob) {
				tankTarget = mob
			}
			break
		}
	}
	if f.Tank == nil && len(tanks) > 0 {
		for _, t := range tanks {
			for i := range c.Units {
				u := &c.Units[i]
				if hostileMob(u) && u.InCombat && u.Target == t.GUID {
					f.Tank = t
					break
				}
			}
			if f.Tank != nil {
				break
			}
		}
	}
	var fallbackMob *world.Unit
	var fallbackSrc string
	setPick := func(u *world.Unit, src string) bool {
		if u == nil {
			return false
		}
		if fallbackMob == nil {
			fallbackMob, fallbackSrc = u, src
		}
		if targetUsable(c, u) {
			f.Mob, f.Source = u, src
			return true
		}
		return false
	}
	picked := setPick(focusMob, "focus")
	if !picked && tankRole {
		picked = setPick(roleTankMob, roleTankSrc)
	}
	if !picked {
		picked = setPick(tankTarget, "tank")
	}
	if !picked {
		if u := ValMobOnMe.Get(c); u != nil && !unitCrowdControlled(c, u) {
			picked = setPick(u, "self")
		}
	}
	if !picked {
		for i := range c.Units {
			u := &c.Units[i]
			if !hostileMob(u) || !u.InCombat || neverTarget(c, u) || unitCrowdControlled(c, u) || !isPartyMember(c, u.Target) {
				continue
			}
			if setPick(u, "party") {
				picked = true
				break
			}
		}
	}
	if !picked && !hasFocusGame {
		if mob, ok := c.Unit(c.G.Selected()); ok && hostileMob(mob) && mob.InCombat && !neverTarget(c, mob) {
			picked = setPick(mob, "selected")
		}
	}
	if f.Mob == nil && fallbackMob != nil {
		f.Mob, f.Source = fallbackMob, fallbackSrc
	}
	if f.Source != "focus" {
		applyTactics(c, &f)
	}
	m := c.mem
	m.mu.Lock()
	defer m.mu.Unlock()
	if f.Mob != nil {
		if m.fightStart.IsZero() || c.Now.Sub(m.lastMob) > quietGap {
			m.fightStart = c.Now
		}
		m.lastMob = c.Now
		f.Since = c.Now.Sub(m.fightStart)
		if f.Tank != nil {
			// The engagement is the fight's, not the mob's: a tank that switches to the pack's next mob is in
			// contact the whole time, so the opening delay counts once per fight, from the moment the tank's
			// contact with it began (tankContact).
			if m.touchAt.IsZero() && tankContact(c, f.Tank, f.Mob) {
				m.touchAt = c.Now
			}
			if !m.touchAt.IsZero() {
				f.Engaged = c.Now.Sub(m.touchAt)
			}
		}
	} else if !m.fightStart.IsZero() && c.Now.Sub(m.lastMob) > quietGap {
		m.fightStart = time.Time{}
		m.touchAt = time.Time{}
	}
	return f
}}

// HitGame is a game that remembers which unit has landed damage on which. The play run implements it over the
// session's own combat packets (hits.go); a game without it leaves the tank's contact to the mob's target and
// distance.
type HitGame interface {
	// Hit reports whether attacker has landed melee or spell damage on victim recently.
	Hit(attacker, victim world.GUID) bool
}

// tankReach is how close the tank must stand for its contact to stand in for a hit when neither its own damage nor the
// mob's target says so: the server's melee reach (NOMINAL_MELEE_RANGE, 5 yd plus the two reaches), not the brain's 8
// yd "in reach for an attack order" — a tank still walking at 9 yd is not hitting the mob yet.
const tankReach = 5.0

// tankContact reports whether the tank has engaged the mob: its own landed damage on it (the first hit's proof), the
// mob having taken the tank as its target (threat on the tank), or, only when neither is known, the tank standing in
// the server's melee reach of the mob. A tank still walking to a ranged mob is not in contact: that is the live #353
// shape where the mage's Fire Blast went 2.0 s before the tank's first hit on a mob that was shooting it from range.
func tankContact(c *Ctx, tank, mob *world.Unit) bool {
	if tank == nil || tank.Dead || mob == nil {
		return false
	}
	if g, ok := c.G.(HitGame); ok && g.Hit(tank.GUID, mob.GUID) {
		return true
	}
	if mob.Target == tank.GUID {
		return true
	}
	return inReach(tank, mob, tankReach)
}

// inReach reports whether two units stand within reach of each other (2D, like every other reach test in the brain).
func inReach(a, b *world.Unit, reach float64) bool {
	if a == nil || b == nil || a.Distance < 0 || b.Distance < 0 || a.Dead || b.Dead {
		return false
	}
	dx := float64(a.X - b.X)
	dy := float64(a.Y - b.Y)
	return math.Hypot(dx, dy) <= reach
}

// ValMobOnMe is the nearest living hostile mob in combat whose target is the player.
var ValMobOnMe = &Value[*world.Unit]{Name: "mob_on_me", Calc: func(c *Ctx) *world.Unit {
	for i := range c.Units { // nearest first
		u := &c.Units[i]
		if hostileMob(u) && u.InCombat && u.Target == c.Self.GUID {
			return u
		}
	}
	return nil
}}

// MeleeRange is how close a mob on the player is taken to be in melee with it.
const MeleeRange = 8

// ValMeleeMob is the mob on the player that stands within MeleeRange.
var ValMeleeMob = &Value[*world.Unit]{Name: "melee_mob", Calc: func(c *Ctx) *world.Unit {
	if u := ValMobOnMe.Get(c); u != nil && u.Distance >= 0 && u.Distance <= MeleeRange {
		return u
	}
	return nil
}}

// ConeRange and ConeHalfAngle size the frontal cone of Cone of Cold.
const (
	ConeRange     = 10
	ConeHalfAngle = math.Pi / 4
)

// ValConeMobs counts the living hostile mobs in combat within ConeRange in front of the player.
var ValConeMobs = &Value[int]{Name: "cone_mobs", Calc: func(c *Ctx) int {
	n := 0
	for i := range c.Units {
		u := &c.Units[i]
		if !hostileMob(u) || !u.InCombat || u.Distance < 0 || u.Distance > ConeRange {
			continue
		}
		if math.Abs(angleDiff(c.Self.O, world.Facing(c.Self.X, c.Self.Y, u.X, u.Y))) <= ConeHalfAngle {
			n++
		}
	}
	return n
}}

// NovaRange is Frost Nova's radius: the spell damages and roots every enemy within it, so a mob farther than this
// makes the cast hit nothing.
const NovaRange = 10

// novaSlack is the room a nova's mob must leave inside its radius. The agent's model position leads the server's by
// the movement lag, so a mob at the model's edge can be outside the core's radius when the instant nova resolves (the
// live #353 row: the only engaged mob stood 8.6 yd off in the model while the mage ran at it, and the nova hit
// nothing). A mob this close to the edge is not counted, and a farther one is.
const novaSlack = 3

// novaReach is the farthest a mob may be from the player for Frost Nova to count it.
const novaReach = NovaRange - novaSlack

// ValNovaMobs counts the living hostile mobs in combat inside Frost Nova's radius of the player. The core's radius is
// NovaRange, and the crowd-control veto uses it whole: a nova breaks a sheep 8 yd off as surely as one at 2 yd. The
// count needs room inside the radius (novaReach) so a model position at the edge does not spend the cast on nothing.
var ValNovaMobs = &Value[int]{Name: "nova_mobs", Calc: func(c *Ctx) int {
	n := 0
	for i := range c.Units {
		u := &c.Units[i]
		if u.Distance < 0 || u.Distance > NovaRange {
			continue
		}
		if mayBeHostileMob(u) && unitCrowdControlled(c, u) {
			return 0
		}
		if u.Distance <= novaReach && hostileMob(u) && u.InCombat {
			n++
		}
	}
	return n
}}

// novaUseful reports whether one of the mobs in Frost Nova's radius does not carry its root yet: a nova that would
// only root mobs already rooted spends the cooldown for nothing.
func novaUseful(c *Ctx) bool {
	if ValNovaMobs.Get(c) <= 0 {
		return false
	}
	for i := range c.Units {
		u := &c.Units[i]
		if hostileMob(u) && u.InCombat && u.Distance >= 0 && u.Distance <= novaReach && !HasAura(u, "Frost Nova") {
			return true
		}
	}
	return false
}

// angleDiff is the signed difference a-b between two bearings, in (-pi, pi].
func angleDiff(a, b float32) float64 {
	d := math.Mod(float64(a)-float64(b), 2*math.Pi)
	if d > math.Pi {
		d -= 2 * math.Pi
	} else if d <= -math.Pi {
		d += 2 * math.Pi
	}
	return d
}

// PowerPct is the player's primary power as a percent of its maximum (100 when it has no maximum).
func PowerPct(c *Ctx) int {
	if c.Self.MaxPower == 0 {
		return 100
	}
	return int(uint64(c.Self.Power) * 100 / uint64(c.Self.MaxPower))
}

// HasAura reports whether the unit carries an aura of one of the names.
func HasAura(u *world.Unit, names ...string) bool {
	if u == nil {
		return false
	}
	for _, a := range u.Auras {
		for _, n := range names {
			if strings.EqualFold(a.Name, n) {
				return true
			}
		}
	}
	return false
}

// auraMissing reports a named aura on the player that is missing or, when the server told how long it has left,
// has under a minute left.
func auraMissing(u *world.Unit, names ...string) bool {
	for _, a := range u.Auras {
		for _, n := range names {
			if strings.EqualFold(a.Name, n) {
				return a.RemainingMS != nil && *a.RemainingMS >= 0 && *a.RemainingMS < 60_000
			}
		}
	}
	return true
}

func fightTarget(c *Ctx) world.GUID {
	if m := ValFight.Get(c).Mob; m != nil {
		return m.GUID
	}
	return 0
}

// ---- base ----

// baseStrategy is always on: it keeps the brain from starting a second cast while one is going or being sent.
func baseStrategy() *Strategy {
	return &Strategy{Name: "base", Mult: []Multiplier{{Name: "busy", F: func(c *Ctx, a *Action, rel float32) float32 {
		if rel >= RelInterrupt || a.Free {
			return 1 // an interrupt or an emergency may break a cast; a pet order is no cast
		}
		if c.Spells.Casting() || c.mem.settling(c.Now) {
			return 0
		}
		return 1
	}}}}
}

// ---- combat_dps ----

// combatDPS is the damage dealer's discipline, whatever the class: wait for the tank to hold the mob, do not
// open on a pack the tank has not engaged, and do not pull loose mobs with an area spell. A 1.12 client has no
// threat list; the opening delay and the tank's own contact with the mob stand in for it.
func combatDPS() *Strategy {
	return &Strategy{
		Name: "combat_dps",
		Role: RoleDPS,
		// The fight's clock must run every tick, also while no rule asks for the fight.
		Before: func(c *Ctx) { ValFight.Get(c) },
		Mult: []Multiplier{
			{Name: "opening_delay", F: func(c *Ctx, a *Action, rel float32) float32 {
				if !a.Harmful {
					return 1
				}
				f := ValFight.Get(c)
				if f.Mob == nil || f.Source == "self" || ValMobOnMe.Get(c) != nil {
					return 1 // a mob that attacks the player is fought at once
				}
				if f.Since < c.P.OpeningDelay {
					return 0
				}
				// Threat is not readable in 1.12: the tank's own contact with the mob stands in for it — its landed
				// damage on it, or the mob having turned on it (tankContact) — and the delay counts from there, not
				// from the moment the run named the mob. Only the ordered pull is held: a mob already attacking a
				// party member (source "party") or the leader needs the help now.
				if (f.Source == "focus" || f.Source == "tank") && f.Tank != nil && f.Since < pullEngageWait && f.Engaged < c.P.OpeningDelay {
					if a.Target == nil || a.Target(c) == c.Self.GUID {
						return 1 // a self-centred area cast (Frost Nova, Cone of Cold) opens on no pull's mob
					}
					return 0
				}
				return 1
			}},
			{Name: "aoe_pulls_loose_mob", F: func(c *Ctx, a *Action, rel float32) float32 {
				// An area spell is only safe when every mob it can reach is already on the tank or on the player.
				if a.Threat != ThreatAoE {
					return 1
				}
				tank := ValFight.Get(c).Tank
				for i := range c.Units {
					u := &c.Units[i]
					if !hostileMob(u) || u.Distance < 0 || u.Distance > ConeRange+2 {
						continue
					}
					if u.Target == c.Self.GUID || (tank != nil && u.Target == tank.GUID) {
						continue
					}
					return 0
				}
				return 1
			}},
		},
		Actions: []*Action{faceTargetAction()},
		Rules:   []Rule{swingFacingRule()},
	}
}

// swingFacingRule turns the player to the mob right away when the server refused its swing for facing (observeSwing): the swing and the
// abilities are at the mob's back and would be refused too, and the swing, which the server keeps on, waits for the turn.
func swingFacingRule() Rule {
	return Rule{Trigger: Trigger{Name: "swing_refused_facing", Active: func(c *Ctx) bool { return swingFaceBlocked(c, fightMob(c)) }},
		Do: []Next{{"face_target", RelNormal + 9.5}}}
}

// faceTargetAction turns the player to the fight's mob after the server said it was not in front. Both the damage dealer's and the
// tank's discipline use it as a prerequisite of their attacks.
func faceTargetAction() *Action {
	return &Action{
		Name: "face_target", Target: fightTarget,
		Possible: func(c *Ctx) bool {
			c.mem.mu.Lock()
			defer c.mem.mu.Unlock()
			return c.Now.Before(c.mem.faceUntil)
		},
		Useful: func(c *Ctx) bool {
			m := ValFight.Get(c).Mob
			return m != nil && math.Abs(angleDiff(c.Self.O, world.Facing(c.Self.X, c.Self.Y, m.X, m.Y))) > ConeHalfAngle/2
		},
		Do: func(ctx context.Context, c *Ctx) error {
			m := ValFight.Get(c).Mob
			if m == nil {
				return nil
			}
			c.mem.mu.Lock()
			c.mem.faceUntil = time.Time{}
			c.mem.mu.Unlock()
			c.mem.mel.mu.Lock()
			c.mem.mel.swingFaceUntil = time.Time{}
			c.mem.mel.mu.Unlock()
			return c.G.Face(ctx, m.GUID)
		},
	}
}
