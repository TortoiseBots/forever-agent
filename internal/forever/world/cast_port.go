package world

// The cast port (#313 piece 1 phase 4): one spell by id at a target, the spell's own data deciding
// whether the target block names the caster, a unit or a ground point. The brain's Forever adapter
// casts through here; the raw `cast` method stays the caller's own packet.

import (
	"context"
	"errors"
	"fmt"

	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/foreverspells"
	"github.com/pjerra/forever-agent/internal/spells"
	"github.com/pjerra/forever-agent/internal/spellstate"
)

// Why the port refuses a cast before sending anything.
var (
	ErrSpellUnknown  = errors.New("the spell is not in the Forever spell data")
	ErrSpellNotKnown = errors.New("the spell is not learned")
	ErrCastRunning   = errors.New("a cast or channel is running")
	ErrGCDRunning    = errors.New("the global cooldown is running")
)

// destTargets are the implicit targets (ForeverCore's Targets, SharedDefines.h:2965-3075) whose effect
// resolves a destination: the client sends the point in TARGET_FLAG_DEST_LOCATION. The server-owned
// ones (TARGET_DEST_DB, TARGET_DEST_HOME) are left out: their point is not the client's.
var destTargets = []int16{
	8,      // TARGET_UNIT_DEST_AREA_ENTRY
	16,     // TARGET_UNIT_DEST_AREA_ENEMY
	18,     // TARGET_DEST_CASTER
	28, 29, // TARGET_DEST_DYNOBJ_ENEMY, _ALLY
	31,             // TARGET_UNIT_DEST_AREA_ALLY
	32,             // TARGET_DEST_CASTER_SUMMON
	34,             // TARGET_UNIT_DEST_AREA_PARTY
	36,             // TARGET_DEST_CASTER_UNK_36
	39,             // TARGET_DEST_CASTER_FISHING
	41, 42, 43, 44, // TARGET_DEST_CASTER_{FRONT,BACK}_{RIGHT,LEFT}
	46,             // TARGET_DEST_NEARBY_ENTRY
	47, 48, 49, 50, // TARGET_DEST_CASTER_{FRONT,BACK,RIGHT,LEFT}
	52,             // TARGET_GAMEOBJECT_DEST_AREA
	53,             // TARGET_DEST_TARGET_ENEMY
	55,             // TARGET_DEST_CASTER_FRONT_LEAP
	62,             // TARGET_DEST_CASTER_GROUND
	63,             // TARGET_DEST_TARGET_ANY
	64, 65, 66, 67, // TARGET_DEST_TARGET_{FRONT,BACK,RIGHT,LEFT}
	68, 69, 70, 71, // TARGET_DEST_TARGET_{FRONT,BACK}_{RIGHT,LEFT}
	72, 73, // TARGET_DEST_CASTER_RANDOM, _RADIUS
	74, 75, // TARGET_DEST_TARGET_RANDOM, _RADIUS
	76,             // TARGET_DEST_CHANNEL_TARGET
	78, 79, 80, 81, // TARGET_DEST_DEST_{FRONT,BACK,RIGHT,LEFT}
	82, 83, 84, 85, // TARGET_DEST_DEST_{FRONT,BACK}_{RIGHT,LEFT}
	86, 87, // TARGET_DEST_DEST_RANDOM, TARGET_DEST_DEST
	89,       // TARGET_DEST_TRAJ
	91,       // TARGET_DEST_DEST_RADIUS
	106, 107, // TARGET_DEST_NEARBY_DB, TARGET_DEST_NEARBY_ENTRY_2
}

// CastPort casts one spell the character knows at a target, refusing before any packet goes out:
//
//   - a spell the Forever spell data does not hold (ErrSpellUnknown);
//   - a spell that is not in the spellbook (ErrSpellNotKnown);
//   - a cast or channel the spell state says is running (ErrCastRunning): channels are fed into the state
//     from SMSG_SPELL_CHANNEL_START/_UPDATE, so a channel counts even though it is no cast;
//   - the spell's own global cooldown group running (ErrGCDRunning); a spell outside it is not
//     held by another spell's global cooldown.
//
// The target block is what the spell's own implicit targets say: the caster for a self spell, the unit for a
// spell that names a unit, a ground point for a destination spell (the target's position, or the character's
// own when target is zero). It returns the cast's outcome name ("success" or the server's refusal reason).
func (s *session) CastPort(ctx context.Context, spellID uint32, target wire.GUID) (string, error) {
	if s.mover == nil {
		return "", errors.New("world: no mover (the character's create block never arrived)")
	}
	sp, ok := s.spellTable().Lookup(spellID)
	if !ok {
		return "", fmt.Errorf("cast: spell %d: %w", spellID, ErrSpellUnknown)
	}
	// A previous attempt that gave up quarantines its spell; the wait processes that attempt's late answers,
	// so a channel start, a cooldown or a spellbook change they carry is seen by the checks below. Checking
	// first and waiting afterwards would send the cast on a state the quarantine wait has just changed.
	link := s.transport()
	if until, ok := s.fight.quarantinedUntil(int32(spellID), link.Now()); ok {
		if err := link.WaitUntil(ctx, until); err != nil {
			return "", err
		}
	}
	if !s.spellbook().known[int32(spellID)] {
		return "", fmt.Errorf("cast: spell %d (%s): %w", spellID, sp.Name, ErrSpellNotKnown)
	}
	st := s.ownSpellState()
	if cs := st.CastState(); cs.Cast.State != "idle" {
		return "", fmt.Errorf("cast: spell %d: %w (%s of spell %d)", spellID, ErrCastRunning, cs.Cast.State, cs.Cast.SpellID)
	}
	// The spell state's own verdict for this spell: its global cooldown group, its cooldown and its
	// category's. A spell outside the running group (an off-GCD interrupt) is not held by another
	// spell's global cooldown, which is the core's rule too.
	if left, why := st.Remaining(spellID); left > 0 {
		switch why {
		case spellstate.WhyGCD:
			return "", fmt.Errorf("cast: spell %d: %w (%d ms left)", spellID, ErrGCDRunning, left.Milliseconds())
		case spellstate.WhyNotReady:
			return "", fmt.Errorf("cast: spell %d: not ready: the server refused it a moment ago (%d ms left)", spellID, left.Milliseconds())
		default:
			return "", fmt.Errorf("cast: spell %d: not ready: %s (%d ms left)", spellID, why, left.Milliseconds())
		}
	}
	block, err := s.castPortTarget(sp, target)
	if err != nil {
		return "", err
	}
	self := s.selfOrMover()
	cast := target
	if cast == self || block.Flags == combat.TargetFlagDest {
		// A self cast needs no target, and a ground cast is aimed at a point: the range and facing check
		// against the unit the point came from is the caster's own to make, not the packet's.
		cast = wire.EmptyGUID
	}
	// A resurrection names the dead: the model's target rule for it differs from a living cast's.
	dead := sp.Flags().Has(spells.FlagResurrect)
	return s.castAt(ctx, int32(spellID), cast, block, RangeWindow{}, dead)
}

// castPortTarget builds the target block the spell's implicit targets ask for. A destination spell's point
// is the target unit's position (the brain aims a ground spell at the mob it fights), or the character's own
// when no target is given: a player may place a ground spell anywhere it reaches, and the caster's feet are
// always in reach.
func (s *session) castPortTarget(sp foreverspells.Spell, target wire.GUID) (combat.SpellTarget, error) {
	if spellNeedsGround(sp) {
		x, y, z := s.MoverX(), s.MoverY(), s.MoverZ()
		if self := s.selfOrMover(); !target.IsZero() && target != self {
			o, ok := s.world.Object(target)
			if !ok {
				return combat.SpellTarget{}, fmt.Errorf("cast: spell %d (%s): unit %s is not in view", sp.ID, sp.Name, target)
			}
			x, y, z = o.Position(s.Now())
		}
		return combat.DestTarget(x, y, z), nil
	}
	if target.IsZero() || target == s.selfOrMover() {
		return combat.SelfTarget(), nil
	}
	return combat.UnitTarget(target), nil
}

// spellNeedsGround reports whether one of the spell's effects resolves a destination.
func spellNeedsGround(sp foreverspells.Spell) bool {
	for _, e := range sp.Effects {
		for _, t := range destTargets {
			if e.Target == t {
				return true
			}
		}
	}
	return false
}
