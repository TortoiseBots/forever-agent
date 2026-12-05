package world

// The spell state the brain reads (ticket #313 piece 1 phase 3): a *spellstate.State kept current from the
// packets the session already handles, so a brain gets the same view on a Forever server it gets on a 1.12 one.
// The Forever core numbers its spells and its cast failures differently from 1.12, so the state reads the
// session's own spell table (foreverspells) through internal/spellstate's Source, and the few failure codes the
// state acts on are mapped onto its stable values. Nothing here casts or reads the brain: the feeder only keeps
// the view current.

import (
	"time"

	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/foreverspells"
	"github.com/pjerra/forever-agent/internal/spells"
	"github.com/pjerra/forever-agent/internal/spellstate"
	neutral "github.com/pjerra/forever-agent/internal/world"
)

// spellData answers the spell state's questions from the session's Forever spell table.
type spellData struct{ tab *foreverspells.Table }

// Lookup is the spell's data in internal/spells' shape: the cooldowns, the category and the GCD numbers are
// the Forever table's own; the GCD is clamped the way the session's own GCD state clamps it (clampGCDMS), so
// both views of the global cooldown agree. A row without a GCD category starts none.
func (d spellData) Lookup(id uint32) (spells.Meta, bool) {
	sp, ok := d.tab.Lookup(id)
	if !ok {
		return spells.Meta{}, false
	}
	m := spells.Meta{
		ID:           sp.ID,
		Rank:         sp.Rank,
		CooldownMS:   sp.RecoveryMS,
		Category:     uint32(sp.Category),
		CategoryCDMS: sp.CategoryRecoveryMS,
	}
	if sp.GCDCategory != 0 && sp.GCDMS > 0 {
		m.GCDCategory = uint32(sp.GCDCategory)
		m.GCDMS = uint32(clampGCDMS(sp.GCDMS) / time.Millisecond)
	}
	if sp.Passive() {
		m.Flags |= spells.FlagPassive
	}
	if sp.CooldownOnEvent() {
		m.Flags |= spells.FlagCooldownOnFade
	}
	return m, true
}

// Name is the table's name for the spell.
func (d spellData) Name(id uint32) string { return d.tab.Name(id) }

// ownSpellState is the spell state a brain reads, made on first use from this session's spell table and clock.
func (s *session) ownSpellState() *spellstate.State {
	if s.ownSpell == nil {
		s.ownSpell = spellstate.NewWithSource(spellData{s.spellTable()}, s.Now)
	}
	return s.ownSpell
}

// feedKnownSpells replaces the state's spellbook with the book the session keeps (syncKnown), so the state's
// Highest/Ranks answer the same spells the session's book does.
func (s *session) feedKnownSpells(ids []int32) {
	known := make([]uint32, len(ids))
	for i, id := range ids {
		known[i] = uint32(id)
	}
	s.ownSpellState().SetKnown(known)
}

// ownPendingMax bounds the cast ids of visible triggered spells remembered for the failure they may bring.
const ownPendingMax = 16

// feedOwnSpellStart records the player's own SMSG_SPELL_START: the cast in progress and the global cooldown
// it starts. A triggered spell's visible start (CAST_FLAG_PENDING) is not the player's cast: it may run beside
// one, and it starts no client-side cast or GCD, so its id is only remembered for the failure it may bring.
func (s *session) feedOwnSpellStart(v *combat.SpellCast) {
	if v.CastFlags&combat.CastFlagPending != 0 {
		s.pendOwnCast(v.CastID)
		return
	}
	s.ownCastID = v.CastID
	s.ownCastSpell = v.SpellID
	s.ownFailedCastID = wire.EmptyGUID
	s.ownSpellState().CastStarted(uint32(v.SpellID), v.CastTime, spellTargetGUID(v.Target.Unit))
}

// onOwnChannelStart records the player's own SMSG_SPELL_CHANNEL_START (#313 piece 1 phase 4): the spell
// state's channel view, which CastState reports as "channelling" and the cast port refuses beside a running
// cast. The core sends it for every channelled spell of the caster (Spell::SendChannelStart).
func (s *session) onOwnChannelStart(spellID int32, durMS uint32) {
	s.ownSpellState().ChannelStarted(uint32(spellID), durMS)
	s.spellEvent(events.KindChannelStart, spellID, map[string]any{"ms": durMS})
}

// onOwnChannelUpdate records the player's own SMSG_SPELL_CHANNEL_UPDATE: the time the channel has left,
// and its end (0 left) as the channel_end event.
func (s *session) onOwnChannelUpdate(remainingMS int32) {
	ended, spell := s.ownSpellState().ChannelUpdated(uint32(max(remainingMS, 0)))
	if ended {
		s.spellEvent(events.KindChannelEnd, int32(spell), nil)
	}
}

// feedOwnSpellGo records the player's own SMSG_SPELL_GO: the cast is over and its cooldowns start from the
// spell table (a spell held back while its aura is up waits for SMSG_COOLDOWN_EVENT instead). A triggered
// spell's go ends nothing of the player's; its id stays remembered for a failure that lands after the go. A go
// whose cast id is not the running cast's is a late packet of an abandoned attempt (a retried spell) and must
// not end the newer cast; a go with no cast tracked still records the cast.
func (s *session) feedOwnSpellGo(v *combat.SpellCast) {
	if v.CastFlags&combat.CastFlagPending != 0 {
		// A triggered spell that casts directly sends a visible go without a start (TRIGGERED_CAST_DIRECTLY):
		// its id is remembered here so a later failure is still known not to be the player's.
		s.pendOwnCast(v.CastID)
		return
	}
	st := s.ownSpellState()
	if s.ownCastID != wire.EmptyGUID && v.CastID != s.ownCastID &&
		v.SpellID == s.ownCastSpell && st.CastState().Cast.State != "idle" {
		return
	}
	st.CastWent(uint32(v.SpellID))
	if v.SpellID == s.ownCastSpell || st.CastState().Cast.State == "idle" {
		s.ownCastID = wire.EmptyGUID
		s.ownCastSpell = 0
	}
}

// pendOwnCast remembers a visible triggered cast's id, dropping the oldest past the bound.
func (s *session) pendOwnCast(id wire.GUID) {
	if id.IsZero() || s.isOwnPending(id) {
		return
	}
	if len(s.ownPending) == ownPendingMax {
		s.ownPending = s.ownPending[1:]
	}
	s.ownPending = append(s.ownPending, id)
}

// isOwnPending reports whether id is a visible triggered cast's id: its failures are not the player's.
func (s *session) isOwnPending(id wire.GUID) bool {
	for _, got := range s.ownPending {
		if got == id {
			return true
		}
	}
	return false
}

// The Forever SpellCastResult codes the state acts on (SharedDefines.h:1712-1900): SPELL_FAILED_NOT_READY and
// SPELL_FAILED_INTERRUPTED with its combat form.
const (
	spellFailNotReady          int32 = 91
	spellFailInterrupted       int32 = 63
	spellFailInterruptedCombat int32 = 64
)

// stableSpellFailure maps a Forever result code onto the stable reason the spell state acts on: the not-ready
// hold and an interrupt's duplicate pair. Every other code keeps no stable value (CastFailureUnmapped) and is
// named by the Forever table, never guessed from the 1.12 numbering.
func stableSpellFailure(code int32) neutral.CastFailure {
	switch code {
	case spellFailNotReady:
		return neutral.CastFailureNotReady
	case spellFailInterrupted, spellFailInterruptedCombat:
		return neutral.CastFailureInterrupted
	}
	return neutral.CastFailureUnmapped
}

// feedOwnSpellFailure records a failure of the player's own cast. The core reports one failed cast with several
// packets that share its cast id (Spell::cancel and the pre-cast cleanup send SMSG_CAST_FAILED, then
// SendInterrupted sends SMSG_SPELL_FAILURE and SMSG_SPELL_FAILED_OTHER), so the id decides what happened:
//
//   - an id the state already recorded is the rest of that one failure: it counts no second time, and it ends
//     the cast only when it is the running one (a refusal of a new attempt must leave it alone);
//   - SPELL_FAILED_DONT_REPORT is not a refusal (a trade-slot spell stored for the trade, a triggered no-report
//     result): the running attempt ends without a failure record and its companion packets are suppressed;
//   - a failure whose cast id is not the running cast's (SMSG_CAST_FAILED of a new attempt, a late broadcast of
//     an older cast) is recorded as a refusal and never ends the running cast or its GCD;
//   - only a failure of the running cast ends it (its GCD deadline stays; see CastStopped), with the Forever
//     table's own reason name.
func (s *session) feedOwnSpellFailure(core uint32, v combat.SpellFailure) {
	if s.isOwnPending(v.CastID) {
		return
	}
	st := s.ownSpellState()
	reason, name := stableSpellFailure(v.Reason), combat.SpellFailureName(v.Reason)
	if v.Reason == combat.SpellFailSilent {
		if s.runningCast(v.CastID) {
			st.CastStopped(uint32(v.SpellID), reason, name, true)
			s.ownCastID = wire.EmptyGUID
			s.ownCastSpell = 0
		}
		s.ownFailedCastID = v.CastID
		return
	}
	if !v.CastID.IsZero() && v.CastID == s.ownFailedCastID {
		if s.runningCast(v.CastID) && core != wire.SMSGCastFailed {
			st.CastStopped(uint32(v.SpellID), reason, name, true)
		}
		return
	}
	if !s.runningCast(v.CastID) {
		st.CastRefusedOnce(uint32(v.SpellID), reason, name)
		s.ownFailedCastID = v.CastID
		return
	}
	st.CastStopped(uint32(v.SpellID), reason, name, false)
	s.ownFailedCastID = v.CastID
	s.ownCastID = wire.EmptyGUID
	s.ownCastSpell = 0
}

// runningCast reports whether id names the cast the state is running.
func (s *session) runningCast(id wire.GUID) bool {
	return !id.IsZero() && id == s.ownCastID
}

// feedHistoryCooldown seeds the state from SMSG_SEND_SPELL_HISTORY: the remaining own and category cooldowns
// and an on-hold entry (a spell the server keeps disabled until SMSG_COOLDOWN_EVENT). It ignores an entry that
// already ended.
func (s *session) feedHistoryCooldown(spellID int32, end time.Time, category uint32, onHold bool) {
	st := s.ownSpellState()
	if spellID != 0 {
		if onHold {
			st.HoldCooldown(uint32(spellID), spellstate.SourceLogin)
			return
		}
		if rem := end.Sub(s.Now()); rem > 0 {
			st.ServerCooldown(uint32(spellID), uint32(rem/time.Millisecond))
		}
		return
	}
	if category != 0 {
		if rem := end.Sub(s.Now()); rem > 0 {
			st.CategoryCooldown(category, uint32(rem/time.Millisecond))
		}
	}
}

// spellTargetGUID is the 64-bit key the spell state keeps for a Forever target: the same packing the map view
// uses (serveMapGUID), so an adapter that turns a unit into the neutral world.GUID can match a cast's target.
func spellTargetGUID(g wire.GUID) neutral.GUID {
	return neutral.GUID(serveMapGUID(g))
}
