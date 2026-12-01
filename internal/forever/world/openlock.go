package world

// Lock opening (gap G1-1): a locked chest, node or door is opened the way the client does, by casting a
// lock-opening spell at the object (TARGET_FLAG_GAMEOBJECT) instead of relying on CMSG_GAME_OBJ_USE. On ForeverCore
// the spell's OPEN_LOCK effect checks the lock and calls GameObject::Use, which sends the loot window or moves the
// door (SpellEffects.cpp EffectOpenLock; CanOpenLock at Spell.cpp:9061-9133). The core also casts a spell the
// character does not know when it is the object's own lock spell (Player.cpp ExecutePendingSpellCastRequest), but
// the object create data carries no lock id, so this client cannot verify an unlearned spell against the object's
// lock: it only names spells the character knows, and an explicit spell_id outside them is refused. A refused cast
// falls back to the use packet, so an object this core still opens with a use is not lost.
//
// Which spells open a lock comes from the Forever spell data itself: the names file lists every spell, and the
// generic lock-opening spells are the rogue's "Pick Lock" (the Lockpicking spell, Player.cpp:3404) and the ones
// named "Opening" (and "Opening - No Text"); the automatic path only tries spells the character's book holds. A
// refusal that another opening spell may not share - SPELL_FAILED_BAD_TARGETS (the lock names another type) or
// SPELL_FAILED_LOW_CASTLEVEL (the lock skill is short) - moves on to the next one.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/loot"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

const (
	// lockPickSpellName is the Forever name of the rogue's Lockpicking spell (ForeverCore Player.cpp:3404: Pick
	// Lock 1804 is the spell of Lockpicking 633); lockOpeningSpellName and lockOpeningSpellNameNoText are the
	// generic Opening spells (names.tsv, tools/foreverspellgen). The numbered "Opening <something>" spells open one
	// object and are not general lock pickers.
	lockPickSpellName          = "Pick Lock"
	lockOpeningSpellName       = "Opening"
	lockOpeningSpellNameNoText = "Opening - No Text"

	// openCastWait bounds one lock-opening cast and the object's answer after it: the spell's cast time (an Opening
	// cast is a few seconds) plus the window the core sends in the same tick.
	openCastWait = 12 * time.Second

	// openCastCleanupWait bounds the cleanup of an open cast the caller gave up on: the cancel reaches the core and
	// a window the cast still opens is read and released before the call returns.
	openCastCleanupWait = 2 * time.Second

	// The SpellCastResult values another Opening spell may not share (Spell::CanOpenLock): bad targets when the lock
	// names a type this spell does not open, low cast level when the character's lock skill is short.
	spellFailedBadTargets   int32 = 13
	spellFailedLowCastLevel int32 = 73
)

// errOpenCast is an open whose lock-opening casts were all refused: a result (ok false), not a stop.
var errOpenCast = errors.New("world: the lock-opening cast did not open the object")

// errOpenCastNoAnswer is an open cast the object answered nothing to (the server dropped the cast, or let it go off
// without a window or a state change): a result too, because the caller can try another way.
var errOpenCastNoAnswer = errors.New("world: the lock-opening cast drew no answer from the object")

// openCastError is one refused lock-opening cast: the spell and the server's SpellCastResult.
type openCastError struct {
	spell  int32
	code   int32
	result string
}

func (e *openCastError) Error() string { return fmt.Sprintf("spell %d: %s", e.spell, e.result) }

// retryable reports a refusal another Opening spell may not share.
func (e *openCastError) retryable() bool {
	return e.code == spellFailedBadTargets || e.code == spellFailedLowCastLevel
}

// openGameObject opens a game object. The caller's named spell, or (for a locked object) the character's known
// Opening spells, are cast at it first; a refused cast of a locked object falls back to CMSG_GAME_OBJ_USE, so an
// object this core opens with a use is never lost to a lock this client cannot pick. found reports the object's
// answer (a window, a refusal or a state change). A cast path waits for that answer here; the use path leaves it to
// lootTarget.
func (s *session) openGameObject(ctx context.Context, target *objects.Object, spell int32, found func() bool) error {
	if spell > 0 {
		return s.castOpeningSpells(ctx, target, []int32{spell}, found)
	}
	if target.Info.GOFlags&goFlagLocked != 0 {
		if spells := s.knownLockOpeningSpells(); len(spells) > 0 {
			err := s.castOpeningSpells(ctx, target, spells, found)
			switch {
			case err == nil:
				return nil
			case errors.Is(err, errOpenCast):
				s.opts.logf("world: the lock-opening cast did not open %s: %v; using it", s.world.Name(target), err)
			default:
				return err
			}
		}
	}
	// A caller whose deadline ended gets no use packet either: the core would act on the object after the timeout.
	if err := ctx.Err(); err != nil {
		return err
	}
	link := s.transport()
	if err := s.sendLinkCtx(ctx, link, wire.CMSGGameObjUse, loot.BuildGameObjUse(target.GUID)); err != nil {
		return fmt.Errorf("world: CMSG_GAME_OBJ_USE: %w", err)
	}
	// The real client follows the use with the report-use packet in the same tick; the core only runs the
	// object's OnReportUse and the use criteria (SpellHandler.cpp:218-229), so its answer is not waited for.
	_ = s.sendLinkCtx(ctx, link, wire.CMSGGameObjReportUse, loot.BuildGameObjReportUse(target.GUID))
	return nil
}

// castOpeningSpells casts the lock-opening spells in order and returns the first success. SPELL_FAILED_BAD_TARGETS and
// SPELL_FAILED_LOW_CASTLEVEL move on to the next spell; any other failure, and the last refusal, is the error.
func (s *session) castOpeningSpells(ctx context.Context, target *objects.Object, spells []int32, found func() bool) error {
	var tried []string
	for i, id := range spells {
		err := s.castOpenAt(ctx, target, id, found)
		if err == nil {
			return nil
		}
		var refusal *openCastError
		if !errors.As(err, &refusal) {
			return err
		}
		tried = append(tried, refusal.Error())
		if !refusal.retryable() || i == len(spells)-1 {
			return fmt.Errorf("%w: %s", errOpenCast, strings.Join(tried, "; "))
		}
	}
	return fmt.Errorf("%w: no spell to try", errOpenCast) // unreachable: spells is never empty
}

// knownLockOpeningSpells returns the known generic Opening spells, ascending, read from the Forever spell data's
// names. The ids are the data's, never a list carried over from another server's playercreateinfo.
func (s *session) knownLockOpeningSpells() []int32 {
	table := s.spellTable()
	if !table.Loaded() {
		return nil
	}
	book := s.spellbook()
	seen := make(map[int32]bool, 4)
	var out []int32
	for _, name := range []string{lockPickSpellName, lockOpeningSpellName, lockOpeningSpellNameNoText} {
		for _, id := range table.IDsByName(name) {
			if id > math.MaxInt32 || seen[int32(id)] || !book.known[int32(id)] {
				continue
			}
			seen[int32(id)] = true
			out = append(out, int32(id))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// lockOpeningSpell reports whether the Forever spell data names id as a lock-opening spell: the same names the
// automatic selection reads. An explicit spell_id that the character knows is only cast when it passes this check,
// so a known spell with another effect (a self-cast, a buff, a nuke) is never sent at an object.
func (s *session) lockOpeningSpell(id int32) bool {
	name := strings.TrimSpace(s.spellTable().Name(uint32(id)))
	return strings.EqualFold(name, lockPickSpellName) ||
		strings.EqualFold(name, lockOpeningSpellName) ||
		strings.EqualFold(name, lockOpeningSpellNameNoText)
}

// sendLinkCtx writes through link on ctx: when the transport is the session itself the socket write rides the
// caller's context; a test transport has no context of its own and answers at once.
func (s *session) sendLinkCtx(ctx context.Context, link objects.Sender, core uint32, payload []byte) error {
	if st, ok := link.(*session); ok && st == s {
		return s.SendCtx(ctx, core, payload)
	}
	return link.Send(core, payload)
}

// castOpenAt casts one lock-opening spell at the object and waits for found() (the object's answer) or the cast's
// refusal. The cast is the fight log's own so a start or failure that arrives after the wait cannot be read as the
// next cast's (castReset on every exit).
func (s *session) castOpenAt(ctx context.Context, target *objects.Object, spell int32, found func() bool) error {
	link := s.transport()
	// A caller whose deadline already ended gets no packet: the core would run the cast even though the call has
	// already reported the timeout.
	if err := ctx.Err(); err != nil {
		return err
	}
	// A spell whose previous open cast gave up is not sent inside its quarantine window: its late answers would
	// otherwise be read as this cast's. This is the rule Cast follows (fight.go).
	if until, ok := s.fight.quarantinedUntil(spell, link.Now()); ok {
		if err := link.WaitUntil(ctx, until); err != nil {
			return err
		}
	}
	s.castSerial++
	castID := combat.CastGUID(s.world.MapID(), spell, s.castSerial)
	before := s.fight.castSeq
	s.fight.beginCast(spell, castID)
	defer s.fight.castReset()
	req := combat.CastRequest{CastID: castID, SpellID: spell, Target: combat.ObjectTarget(target.GUID)}
	// The write rides the operation's context, so a send that would start after the caller gave up is refused
	// instead of reaching the core.
	if err := s.sendLinkCtx(ctx, link, wire.CMSGCastSpell, combat.BuildCastSpell(req)); err != nil {
		return fmt.Errorf("world: CMSG_CAST_SPELL: %w", err)
	}
	deadline := link.Now().Add(openCastWait)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	went := false
	for {
		if found() {
			return nil
		}
		if err := ctx.Err(); err != nil {
			s.abandonOpenCast(ctx, spell, castID)
			return err
		}
		if !went && s.fight.castSeq > before {
			if s.fight.castCode != 0 || s.fight.castResult != "success" {
				return &openCastError{spell: spell, code: s.fight.castCode, result: s.fight.castResult}
			}
			went = true
		}
		if !link.Now().Before(deadline) {
			// This generation is abandoned: quarantine the spell so its late START/GO/FAILURE cannot complete the
			// next open cast of the same spell. Cast does the same on its own timeout (fight.go).
			s.fight.quarantineCast(spell, link.Now())
			s.abandonOpenCast(ctx, spell, castID)
			return fmt.Errorf("%w: spell %d", errOpenCastNoAnswer, spell)
		}
		next := link.Now().Add(100 * time.Millisecond)
		if next.After(deadline) {
			next = deadline
		}
		if err := link.WaitUntil(ctx, next); err != nil {
			s.abandonOpenCast(ctx, spell, castID)
			return err
		}
	}
}

// abandonOpenCast ends a cast the caller gave up on: it asks the core to cancel it, then reads the answers for one
// bounded period. One detached, bounded context covers the cancel write and the drain: the caller's context has
// ended, and the session's may have ended too. A window that arrives in the drain is released by the caller's own
// release, the single owner of that cleanup (the caller always runs it after an open error).
func (s *session) abandonOpenCast(ctx context.Context, spell int32, castID wire.GUID) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openCastCleanupWait)
	defer cancel()
	if err := s.sendOnCtx(cctx, sideInstance, wire.CMSGCancelCast, combat.BuildCancelCast(castID, spell)); err != nil {
		s.opts.logf("world: CMSG_CANCEL_CAST: %v", err)
	}
	link := s.transport()
	_ = link.WaitUntil(cctx, link.Now().Add(openCastCleanupWait))
}
