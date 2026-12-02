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

// targetRef is what an implicit target's effect resolves against, as far as the client's target block is
// concerned. ForeverCore's SpellImplicitTargetInfo::_data holds the reference type of every target id
// (SpellInfo.cpp:279-420), and GetExplicitTargetMask (:145-250) turns it into the flag the client must send:
// a DEST reference wants TARGET_FLAG_DEST_LOCATION with the point, a TARGET reference wants the referenced
// unit (a game object or a corpse keeps its own flag), and a CASTER or SRC reference wants nothing at all:
// the server resolves the caster itself, and a missing source becomes the caster (Spell.cpp:707-713).
type targetRef uint8

const (
	// refNone names no explicit target: the caster, the player's selection, or a server-side pick.
	refNone targetRef = iota
	// refDest names a destination: the point goes in the target block.
	refDest
	// refUnit names a unit: its GUID goes in the target block.
	refUnit
	// refObject names a game object, which the brain has no GUID for.
	refObject
)

// targetRefOf is the core's reference type of one implicit target id. The ids are grouped by their row in
// SpellInfo.cpp:279-420 at the pinned core revision: the DEST-referenced rows, the TARGET-referenced rows that
// resolve a unit, the TARGET-referenced rows that resolve a game object, and everything else (CASTER, SRC,
// LAST and NONE) that needs no explicit target. An id past the core's table (TOTAL_SPELL_TARGETS) has no row.
func targetRefOf(t int16) targetRef {
	switch t {
	case 8, 16, 28, 29, 31, 34, 52, // TARGET_UNIT_DEST_AREA_*, TARGET_DEST_DYNOBJ_*, TARGET_GAMEOBJECT_DEST_AREA
		78, 79, 80, 81, 82, 83, 84, 85, 86, 87, 88, 89, 91, // TARGET_DEST_DEST_*, TARGET_DEST_DYNOBJ_NONE, TARGET_DEST_TRAJ
		133, 134, 135, 138, 148: // TARGET_UNIT_RECT_CASTER_TO_DEST*, TARGET_DEST_DEST_GROUND, TARGET_DEST_DEST_TARGET_TOWARDS_CASTER
		return refDest
	case 6, 21, 25, 35, 45, 53, 57, 61, // TARGET_UNIT_TARGET_*, TARGET_DEST_TARGET_ENEMY, TARGET_UNIT_TARGET_AREA_RAID_CLASS
		63, 64, 65, 66, 67, 68, 69, 70, 71, 74, 75, // TARGET_DEST_TARGET_{ANY,FRONT,BACK,RIGHT,LEFT,*_RIGHT,*_LEFT,RANDOM,RADIUS}
		90, 95, 113, 118, 121, 132: // TARGET_UNIT_TARGET_MINIPET, _PASSENGER, DEST_TARGET, _ALLY_OR_RAID, CORPSE_TARGET_ALLY, DEST_TARGET_ALLY
		return refUnit
	case 23, 26: // TARGET_GAMEOBJECT_TARGET, TARGET_GAMEOBJECT_ITEM_TARGET
		return refObject
	}
	return refNone
}

// targetNeeds is what a spell's effects ask the client's target block to name: the union of their rows' masks.
type targetNeeds struct {
	dest   bool // a destination point
	unit   bool // a referenced unit
	object bool // a referenced game object
	corpse bool // a dead player: a resurrection effect the core gives the allied-corpse flag
}

// spellTargetNeeds unions the reference types of the spell's effects. The table's effects column stores one
// implicit target per effect (the DB2 row's ImplicitTarget[0]) while the core also evaluates ImplicitTarget[1]
// (SpellInfo.cpp:4942-4943). In the bundled table that second field adds no unit or game-object target to any
// spell: the destinations it adds either come with a unit the client sends (the core then derives the destination
// from that unit, Spell.cpp:669-679) or belong to a caster-centred spell, whose point the core places at the caster.
func spellTargetNeeds(sp foreverspells.Spell) targetNeeds {
	var n targetNeeds
	for _, e := range sp.Effects {
		switch targetRefOf(e.Target) {
		case refDest:
			n.dest = true
		case refUnit:
			n.unit = true
		case refObject:
			n.object = true
		}
		// A resurrection effect asks for a dead player even when no implicit target names one: the core adds the
		// allied-corpse flag for effects 18, 172 and 329 (SpellInfo.cpp:1141, :1295, :1452), so the block must
		// carry the dead unit's GUID (Resurrection, Redemption and Ancestral Spirit all carry effect 329 with no
		// implicit target).
		switch e.Effect {
		case 18, 172, 329: // SPELL_EFFECT_RESURRECT, _RESURRECT_WITH_AURA, _RESURRECT_NEW
			n.corpse = true
		}
	}
	return n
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
// The target block is what the spell's own implicit targets say: no block for a spell that names only the caster
// or a point relative to it, the unit's GUID for a spell that names a unit, a ground point for a destination
// spell (the target's position, or the character's own when target is zero), both when its effects mix the two
// references, and the corpse's GUID for a resurrection whose effects carry no implicit target. It returns the
// cast's outcome name ("success" or the server's refusal reason).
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
	if cast == self || block.Flags&(combat.TargetFlagUnit|combat.TargetFlagCorpseAlly) == 0 {
		// A self cast needs no target, and a ground cast is aimed at a point: the range and facing check
		// against the unit the point came from is the caster's own to make, not the packet's.
		cast = wire.EmptyGUID
	}
	// A resurrection names the dead: the model's target rule for it differs from a living cast's.
	dead := sp.Flags().Has(spells.FlagResurrect)
	return s.castAt(ctx, int32(spellID), cast, block, RangeWindow{}, dead)
}

// castPortTarget builds the target block the spell's implicit targets ask for. A destination reference sends the
// point: the target unit's position (the brain aims a ground spell at the mob it fights), or the character's own
// when no target is given, which is always in reach. A unit reference sends the unit's GUID, its own included: a
// unit spell cast at the player must name the player, never leave the server to pick a selection. A resurrection
// effect with no implicit target still sends the dead player's GUID under the allied-corpse flag. A game-object
// reference is refused: the brain holds no game-object GUID to name.
func (s *session) castPortTarget(sp foreverspells.Spell, target wire.GUID) (combat.SpellTarget, error) {
	need := spellTargetNeeds(sp)
	if need.object {
		return combat.SpellTarget{}, fmt.Errorf("cast: spell %d (%s): its effect targets a game object, which the port cannot name", sp.ID, sp.Name)
	}
	self := s.selfOrMover()
	var block combat.SpellTarget
	if need.dest {
		x, y, z := s.MoverX(), s.MoverY(), s.MoverZ()
		if !target.IsZero() && target != self {
			o, ok := s.world.Object(target)
			if !ok {
				return combat.SpellTarget{}, fmt.Errorf("cast: spell %d (%s): unit %s is not in view", sp.ID, sp.Name, target)
			}
			x, y, z = o.Position(s.Now())
		}
		block = combat.DestTarget(x, y, z)
	}
	if need.unit && !target.IsZero() {
		block.Flags |= combat.TargetFlagUnit
		block.Unit = target
	}
	if need.corpse && block.Flags == 0 && !target.IsZero() {
		// A resurrection whose effects name no implicit unit still names the dead player: the core's own mask
		// for it is the allied corpse, and the block must carry that GUID.
		block = combat.CorpseTarget(target)
	}
	return block, nil
}
