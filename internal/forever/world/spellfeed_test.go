package world

// The Forever spell state feeder (ticket #313 piece 1 phase 3): the own cast's start/go/fail, the global
// cooldown and the cooldown events keep a *spellstate.State current, the view a brain reads.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/foreverspells"
	"github.com/pjerra/forever-agent/internal/spellstate"
	neutral "github.com/pjerra/forever-agent/internal/world"
)

func feedTestTarget() wire.GUID {
	return wire.GUID{Low: 9, High: 0x2000000000000000}
}

// buildSpellFailedOther is SMSG_SPELL_FAILED_OTHER (SpellPackets.cpp:544-554): the caster and cast id, the
// spell as a uint32, its visual, the reason as a uint8, and the unit that failed it (none).
func buildSpellFailedOther(caster, castID wire.GUID, spellID, reason int32) []byte {
	b := wire.NewWriter()
	wire.WritePackedGUID(b, caster)
	wire.WritePackedGUID(b, castID)
	b.WriteU32(uint32(spellID))
	b.WriteI32(0) // SpellXSpellVisualID
	b.WriteI32(0) // ScriptVisualID
	b.WriteU8(uint8(reason))
	wire.WritePackedGUID(b, wire.EmptyGUID)
	return b.Bytes()
}

// buildSpellDelayed is SMSG_SPELL_DELAYED: the caster and the delay in milliseconds.
func buildSpellDelayed(caster wire.GUID, delay uint32) []byte {
	b := wire.NewWriter()
	wire.WritePackedGUID(b, caster)
	b.WriteU32(delay)
	return b.Bytes()
}

// buildPendingSpellStart is a triggered spell's visible SMSG_SPELL_START (CAST_FLAG_PENDING).
func buildPendingSpellStart(caster, casterUnit, castID wire.GUID, spellID int32, castTime uint32, target combat.SpellTarget) []byte {
	b := wire.NewWriter()
	writeSpellCast(b, caster, casterUnit, castID, spellID, combat.CastFlagPending, castTime, target)
	return b.Bytes()
}

// buildPendingSpellGo is a triggered spell's visible SMSG_SPELL_GO (CAST_FLAG_PENDING).
func buildPendingSpellGo(caster, casterUnit, castID wire.GUID, spellID int32, target combat.SpellTarget) []byte {
	b := wire.NewWriter()
	writeSpellCast(b, caster, casterUnit, castID, spellID, combat.CastFlagPending, 0, target)
	b.WriteBit(false) // no log data
	b.FlushBits()
	return b.Bytes()
}

// cooldownEntry is one SpellCooldownStruct of SMSG_SPELL_COOLDOWN.
type cooldownEntry struct {
	spell, ms uint32
}

// buildSpellCooldown is SMSG_SPELL_COOLDOWN: the caster, the flags, and the cooldowns.
func buildSpellCooldown(caster wire.GUID, flags uint8, list ...cooldownEntry) []byte {
	b := wire.NewWriter()
	wire.WritePackedGUID(b, caster)
	b.WriteU8(flags)
	b.WriteU32(uint32(len(list)))
	for _, cd := range list {
		b.WriteU32(cd.spell)
		b.WriteU32(cd.ms)
		b.WriteFloat32(1)
	}
	return b.Bytes()
}

// buildClearCooldown is SMSG_CLEAR_COOLDOWN: the spell, then the hold and pet bits.
func buildClearCooldown(spellID uint32) []byte {
	b := wire.NewWriter()
	b.WriteU32(spellID)
	b.WriteBit(false) // hold
	b.WriteBit(false) // pet
	b.FlushBits()
	return b.Bytes()
}

// buildCooldownEvent is SMSG_COOLDOWN_EVENT: the spell, then the pet bit.
func buildCooldownEvent(spellID int32) []byte {
	b := wire.NewWriter()
	b.WriteI32(spellID)
	b.WriteBit(false) // pet
	b.FlushBits()
	return b.Bytes()
}

// A cast, as the server shows it to its caster: SMSG_SPELL_START (the cast and the GCD start), SMSG_SPELL_GO
// (the cast ends and its cooldowns start), and a pre-cast refusal that leaves the running cast alone.
func TestOwnSpellStateStartGoAndGCD(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk) // human mage
	target := feedTestTarget()
	dispatchSpellPacket(t, s, wire.SMSGSendKnownSpells, r5KnownPayload([]int32{116, 2136}, nil))

	st := s.ownSpellState()
	if !st.Known(116) || !st.Known(2136) {
		t.Fatal("the known spells did not reach the spell state")
	}
	if id, ok := st.Highest("Frostbolt"); !ok || id != 116 {
		t.Fatalf("Highest(Frostbolt) = %d %v, want 116", id, ok)
	}

	castID := combat.CastGUID(0, 116, 1)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, castID, 116, 1500, combat.SpellTarget{Unit: target}))

	cs := st.CastState()
	if cs.Cast.State != "casting" || cs.Cast.SpellID != 116 || cs.Cast.CastMS != 1500 || *cs.Cast.EndsInMS != 1500 {
		t.Fatalf("after SPELL_START: %+v", cs.Cast)
	}
	wantTarget := neutral.GUID(uint64(target.Type())<<58 | target.Low&((1<<58)-1))
	if cs.Cast.Target != wantTarget {
		t.Fatalf("cast target = %d, want the packed 64-bit key %d", cs.Cast.Target, wantTarget)
	}
	if total, left := st.GCD(); total != 1500*time.Millisecond || left != 1500*time.Millisecond {
		t.Fatalf("GCD after SPELL_START = %v/%v, want 1.5s/1.5s", total, left)
	}
	if left, why := st.Remaining(2136); left != 1500*time.Millisecond || why != spellstate.WhyGCD {
		t.Fatalf("another spell during the GCD = %v %s, want 1.5s %s", left, why, spellstate.WhyGCD)
	}

	clk.Advance(1500 * time.Millisecond)
	dispatchSpellPacket(t, s, wire.SMSGSpellGo,
		buildSpellGo(self, self, castID, 116, 0, combat.SpellTarget{Unit: target}))

	cs = st.CastState()
	if cs.Cast.State != "idle" || cs.LastCast == nil || cs.LastCast.SpellID != 116 || cs.LastCast.Name != "Frostbolt" {
		t.Fatalf("after SPELL_GO: %+v", cs)
	}
	if _, left := st.GCD(); left != 0 {
		t.Fatalf("GCD still running after it ended: %v", left)
	}

	// A refusal of a new attempt (SMSG_CAST_FAILED) is recorded and holds the spell back as not ready, but the
	// next cast still runs: the refusal belongs to a fresh attempt, not to the cast in progress. The refused
	// spell starts no GCD of its own, so the hold is what Remaining reports.
	clk.Advance(100 * time.Millisecond)
	cast2 := combat.CastGUID(0, 116, 2)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, cast2, 116, 3000, combat.SpellTarget{Unit: target}))
	dispatchSpellPacket(t, s, wire.SMSGSpellDelayed, buildSpellDelayed(self, 500))
	if cs := st.CastState(); *cs.Cast.EndsInMS != 3500 {
		t.Fatalf("after SMSG_SPELL_DELAYED the cast ends in %d ms, want 3500", *cs.Cast.EndsInMS)
	}
	dispatchSpellPacket(t, s, wire.SMSGCastFailed, buildCastFailed(combat.CastGUID(0, 4000, 3), 4000, 91))

	cs = st.CastState()
	if cs.Cast.State != "casting" || cs.LastFailure == nil || cs.LastFailure.SpellID != 4000 ||
		cs.LastFailure.ReasonName != "not ready" {
		t.Fatalf("after a refusal of another attempt: %+v", cs)
	}
	if cs.LastFailure.Reason != neutral.CastFailureNotReady {
		t.Fatalf("not-ready reason = %d, want the stable value %d", cs.LastFailure.Reason, neutral.CastFailureNotReady)
	}
	if left, why := st.Remaining(4000); left != spellstate.NotReadyHold || why != spellstate.WhyNotReady {
		t.Fatalf("refused spell = %v %s, want the not-ready hold", left, why)
	}

	// A refusal of a new attempt of the same spell (its own cast id, "spell in progress") also leaves the
	// running cast and its GCD alone.
	dispatchSpellPacket(t, s, wire.SMSGCastFailed, buildCastFailed(combat.CastGUID(0, 116, 4), 116, 126))
	if cs := st.CastState(); cs.Cast.State != "casting" || cs.Cast.SpellID != 116 {
		t.Fatalf("a resend refusal ended the running cast: %+v", cs.Cast)
	}
	if _, left := st.GCD(); left == 0 {
		t.Fatal("a resend refusal gave the running cast's GCD back")
	}
}

// The cooldowns a cast starts end: the state reports them until their end, then ready, and Expired drains them
// once so the session's tick can report them.
func TestOwnSpellStateCooldownExpiry(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	target := feedTestTarget()
	dispatchSpellPacket(t, s, wire.SMSGSendKnownSpells, r5KnownPayload([]int32{2136, 2948}, nil))

	dispatchSpellPacket(t, s, wire.SMSGSpellGo,
		buildSpellGo(self, self, combat.CastGUID(0, 2136, 1), 2136, 0, combat.SpellTarget{Unit: target}))

	st := s.ownSpellState()
	// The cast spell has an own entry (its category's time, since it has none of its own); the other spell of
	// the category is held by the shared category.
	if left, why := st.Remaining(2136); left != 8*time.Second || why != spellstate.WhyCooldown {
		t.Fatalf("the cast spell after the cast = %v %s, want 8s %s", left, why, spellstate.WhyCooldown)
	}
	if left, why := st.Remaining(2948); left != 8*time.Second || why != spellstate.WhyCategory {
		t.Fatalf("the category spell after the cast = %v %s, want 8s %s", left, why, spellstate.WhyCategory)
	}

	clk.Advance(7999 * time.Millisecond)
	if st.Ready(2136) || st.Ready(2948) {
		t.Fatal("a cooldown read ready one millisecond early")
	}
	clk.Advance(2 * time.Millisecond)
	if !st.Ready(2136) || !st.Ready(2948) {
		t.Fatal("the cooldowns did not end")
	}
	if got := st.Expired(); len(got) != 1 || got[0] != 2136 {
		t.Fatalf("Expired = %v, want [2136] once", got)
	}
	if got := st.Expired(); len(got) != 0 {
		t.Fatalf("Expired reported the same cooldown twice: %v", got)
	}
}

// A failure of the cast that runs clears the pending cast and gives its GCD back; the reason is the Forever
// table's own text, not a guessed 1.12 name.
func TestOwnSpellStateFailedCastClearsPending(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	target := feedTestTarget()
	dispatchSpellPacket(t, s, wire.SMSGSendKnownSpells, r5KnownPayload([]int32{116, 2136}, nil))

	castID := combat.CastGUID(0, 116, 1)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, castID, 116, 3000, combat.SpellTarget{Unit: target}))

	st := s.ownSpellState()
	if st.CastState().Cast.State != "casting" {
		t.Fatal("the cast is not pending")
	}
	if _, left := st.GCD(); left != 1500*time.Millisecond {
		t.Fatalf("GCD before the failure = %v", left)
	}

	// SMSG_SPELL_FAILED_OTHER: the running cast ends; its GCD is kept, since the core's completion failure
	// leaves it running and the packets do not say whether this was a cancel before the cast's end.
	dispatchSpellPacket(t, s, wire.SMSGSpellFailedOther, buildSpellFailedOther(self, castID, 116, 63))

	cs := st.CastState()
	if cs.Cast.State != "idle" {
		t.Fatalf("the failed cast is still pending: %+v", cs.Cast)
	}
	if _, left := st.GCD(); left != 1500*time.Millisecond {
		t.Fatalf("the failed cast's GCD = %v, want it kept at 1500ms", left)
	}
	if cs.Failures != 1 || cs.LastFailure == nil || cs.LastFailure.SpellID != 116 ||
		cs.LastFailure.ReasonName != "interrupted" {
		t.Fatalf("failure record = %+v", cs.LastFailure)
	}

	// A running cast whose real cause is another one keeps that cause: "out of range" is not "interrupted".
	cast2 := combat.CastGUID(0, 116, 2)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, cast2, 116, 3000, combat.SpellTarget{Unit: target}))
	dispatchSpellPacket(t, s, wire.SMSGSpellFailedOther, buildSpellFailedOther(self, cast2, 116, 118))

	cs = st.CastState()
	if cs.Cast.State != "idle" || cs.LastFailure == nil || cs.LastFailure.ReasonName != "out of range" {
		t.Fatalf("out-of-range failure = %+v", cs.LastFailure)
	}
	if cs.LastFailure.Reason != neutral.CastFailureUnmapped {
		t.Fatalf("reason = %d, want the unmapped sentinel %d", cs.LastFailure.Reason, neutral.CastFailureUnmapped)
	}
	if cs.Failures != 2 {
		t.Fatalf("failures = %d, want 2", cs.Failures)
	}

	// An interrupt's pair (SMSG_SPELL_FAILURE then SMSG_SPELL_FAILED_OTHER, same spell and reason) is one
	// failure: the cast ends, but the count grows once.
	cast3 := combat.CastGUID(0, 116, 3)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, cast3, 116, 3000, combat.SpellTarget{Unit: target}))
	dispatchSpellPacket(t, s, wire.SMSGSpellFailure, buildSpellFailure(self, cast3, 116, 63))
	dispatchSpellPacket(t, s, wire.SMSGSpellFailedOther, buildSpellFailedOther(self, cast3, 116, 63))

	cs = st.CastState()
	if cs.Cast.State != "idle" || cs.Failures != 3 {
		t.Fatalf("after an interrupt pair: cast %+v, failures %d (want idle and 3)", cs.Cast, cs.Failures)
	}
}

// One interrupted cast arrives as SMSG_CAST_FAILED plus SMSG_SPELL_FAILURE and SMSG_SPELL_FAILED_OTHER with
// the same cast id; it is one failure, and it ends the cast (its GCD is kept: the packets do not say whether
// the core cancelled it).
func TestOwnSpellStateCancelTripleCountsOnce(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	target := feedTestTarget()
	castID := combat.CastGUID(0, 116, 1)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, castID, 116, 3000, combat.SpellTarget{Unit: target}))

	st := s.ownSpellState()
	dispatchSpellPacket(t, s, wire.SMSGCastFailed, buildCastFailed(castID, 116, 63))
	dispatchSpellPacket(t, s, wire.SMSGSpellFailure, buildSpellFailure(self, castID, 116, 63))
	dispatchSpellPacket(t, s, wire.SMSGSpellFailedOther, buildSpellFailedOther(self, castID, 116, 63))

	cs := st.CastState()
	if cs.Cast.State != "idle" {
		t.Fatalf("the cancelled cast is still pending: %+v", cs.Cast)
	}
	if _, left := st.GCD(); left != 1500*time.Millisecond {
		t.Fatalf("the cancelled cast's GCD = %v, want it kept at 1500ms", left)
	}
	if cs.Failures != 1 || cs.LastFailure == nil || cs.LastFailure.ReasonName != "interrupted" {
		t.Fatalf("after one cancelled cast: failures %d, last %+v", cs.Failures, cs.LastFailure)
	}
}

// SMSG_SEND_SPELL_HISTORY seeds the remaining cooldowns and an on-hold entry, so a spell the server still
// refuses after a reconnect does not read ready.
func TestOwnSpellStateLoginHistory(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, _ := r6TestSession(t, 4, 4, clk)
	// The history can arrive before ThisIsYou: the state is fed even while the world model queues it.
	s.selfSeen = false
	dispatchSpellPacket(t, s, wire.SMSGSendSpellHistory, r6HistoryPayload([]combat.SpellHistoryEntry{
		{
			SpellID:              2136,
			Category:             19,
			CategoryRecoveryTime: 8000,
			CategoryStartOffset:  new(uint32(3000)),
			ModRate:              1,
		},
		{SpellID: 1784, RecoveryTime: 10000, ModRate: 1, OnHold: true},
	}))

	st := s.ownSpellState()
	if left, why := st.Remaining(2136); left != 5*time.Second || why != spellstate.WhyCooldown {
		t.Fatalf("history own cooldown = %v %s, want 5s %s", left, why, spellstate.WhyCooldown)
	}
	if left, why := st.Remaining(2948); left != 5*time.Second || why != spellstate.WhyCategory {
		t.Fatalf("history category cooldown = %v %s, want 5s %s", left, why, spellstate.WhyCategory)
	}
	if left, why := st.Remaining(1784); left <= 24*time.Hour || why != spellstate.WhyCooldown {
		t.Fatalf("history on-hold entry = %v %s, want a cooldown with no end", left, why)
	}

	// The known-spell packet of the login burst must not wipe the cooldowns the history set.
	dispatchSpellPacket(t, s, wire.SMSGSendKnownSpells, r5KnownPayload([]int32{2136, 2948}, nil))
	if left, why := st.Remaining(2136); left != 5*time.Second || why != spellstate.WhyCooldown {
		t.Fatalf("after the known spells: own cooldown = %v %s, want 5s %s", left, why, spellstate.WhyCooldown)
	}
}

// The cooldown packets reach the state too: SMSG_COOLDOWN_EVENT starts the table's cooldown and
// SMSG_CLEAR_COOLDOWN ends it.
func TestOwnSpellStateCooldownEventAndClear(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, _ := r6TestSession(t, 4, 4, clk) // rogue
	st := s.ownSpellState()

	dispatchSpellPacket(t, s, wire.SMSGCooldownEvent, buildCooldownEvent(1784)) // Stealth: 10 s
	if left, why := st.Remaining(1784); left != 10*time.Second || why != spellstate.WhyCooldown {
		t.Fatalf("after COOLDOWN_EVENT = %v %s, want 10s %s", left, why, spellstate.WhyCooldown)
	}

	dispatchSpellPacket(t, s, wire.SMSGClearCooldown, buildClearCooldown(1784))
	if !st.Ready(1784) {
		t.Fatal("SMSG_CLEAR_COOLDOWN did not end the cooldown")
	}
}

// A school lockout packet (LOSS_OF_CONTROL_UI) may extend a cooldown but never shorten it; a normal server
// cooldown is authoritative and replaces it.
func TestOwnSpellStateLockoutKeepsLongerCooldown(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	st := s.ownSpellState()

	// Sinister Strike has no category, so only the spell's own cooldown is in play.
	dispatchSpellPacket(t, s, wire.SMSGSpellCooldown, buildSpellCooldown(self, 0, cooldownEntry{1752, 8000}))
	if left, why := st.Remaining(1752); left != 8*time.Second || why != spellstate.WhyCooldown {
		t.Fatalf("server cooldown = %v %s, want 8s %s", left, why, spellstate.WhyCooldown)
	}
	clk.Advance(time.Second)

	// The lockout is shorter than the 7 s left: the cooldown stays.
	dispatchSpellPacket(t, s, wire.SMSGSpellCooldown,
		buildSpellCooldown(self, combat.CooldownFlagLossOfControlUI, cooldownEntry{1752, 2000}))
	if left, why := st.Remaining(1752); left != 7*time.Second || why != spellstate.WhyCooldown {
		t.Fatalf("short lockout over a long cooldown = %v %s, want 7s %s", left, why, spellstate.WhyCooldown)
	}

	// A lockout longer than the remaining cooldown extends it.
	dispatchSpellPacket(t, s, wire.SMSGSpellCooldown,
		buildSpellCooldown(self, combat.CooldownFlagLossOfControlUI, cooldownEntry{1752, 20000}))
	if left, _ := st.Remaining(1752); left != 20*time.Second {
		t.Fatalf("long lockout = %v, want 20s", left)
	}

	// A normal cooldown packet is the server's own entry and replaces whatever ran.
	dispatchSpellPacket(t, s, wire.SMSGSpellCooldown, buildSpellCooldown(self, 0, cooldownEntry{1752, 2000}))
	if left, why := st.Remaining(1752); left != 2*time.Second || why != spellstate.WhyCooldown {
		t.Fatalf("server cooldown = %v %s, want 2s %s", left, why, spellstate.WhyCooldown)
	}
}

// A triggered spell's visible start, go and failure (CAST_FLAG_PENDING) belong to another cast: they do not
// replace the player's running cast, its GCD, or its failure record, and pushback still reaches that cast.
func TestOwnSpellStateTriggeredCastIgnored(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	target := feedTestTarget()

	normal := combat.CastGUID(0, 116, 1)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, normal, 116, 3000, combat.SpellTarget{Unit: target}))
	st := s.ownSpellState()
	clk.Advance(700 * time.Millisecond)

	// The triggered cast uses the running cast's own spell: if it were taken for it, the cast time and the GCD
	// would be the triggered packet's.
	trig := combat.CastGUID(0, 116, 2)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildPendingSpellStart(self, self, trig, 116, 1000, combat.SpellTarget{Unit: target}))
	if cs := st.CastState(); cs.Cast.State != "casting" || cs.Cast.SpellID != 116 || cs.Cast.CastMS != 3000 {
		t.Fatalf("a triggered start replaced the running cast: %+v", cs.Cast)
	}
	if _, left := st.GCD(); left != 800*time.Millisecond {
		t.Fatalf("a triggered start changed the GCD: %v left, want 800ms", left)
	}

	// Both failure packets of the triggered cast (same id, same spell as the running one) are not the player's.
	dispatchSpellPacket(t, s, wire.SMSGSpellFailure, buildSpellFailure(self, trig, 116, 63))
	dispatchSpellPacket(t, s, wire.SMSGSpellFailedOther, buildSpellFailedOther(self, trig, 116, 63))
	if cs := st.CastState(); cs.Failures != 0 || cs.Cast.State != "casting" || cs.Cast.SpellID != 116 {
		t.Fatalf("a triggered failure reached the state: failures %d, cast %+v", cs.Failures, cs.Cast)
	}

	dispatchSpellPacket(t, s, wire.SMSGSpellGo, buildPendingSpellGo(self, self, trig, 116, combat.SpellTarget{Unit: target}))
	cs := st.CastState()
	if cs.Cast.State != "casting" || cs.Cast.SpellID != 116 || cs.LastCast != nil {
		t.Fatalf("a triggered go reached the state: %+v", cs)
	}

	dispatchSpellPacket(t, s, wire.SMSGSpellDelayed, buildSpellDelayed(self, 500))
	if cs := st.CastState(); *cs.Cast.EndsInMS != 2800 {
		t.Fatalf("pushback after a triggered go: ends in %d ms, want 2800", *cs.Cast.EndsInMS)
	}
}

// A late SMSG_SPELL_GO of an abandoned attempt (a retried spell) does not end the newer cast of the same spell.
func TestOwnSpellStateStaleGoKeepsNewCast(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	target := feedTestTarget()

	first := combat.CastGUID(0, 116, 1)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, first, 116, 3000, combat.SpellTarget{Unit: target}))
	second := combat.CastGUID(0, 116, 2)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, second, 116, 2000, combat.SpellTarget{Unit: target}))
	st := s.ownSpellState()

	// The abandoned attempt's go arrives late: the running cast (the second one) stays and records nothing.
	dispatchSpellPacket(t, s, wire.SMSGSpellGo,
		buildSpellGo(self, self, first, 116, 0, combat.SpellTarget{Unit: target}))
	cs := st.CastState()
	if cs.Cast.State != "casting" || cs.Cast.CastMS != 2000 || cs.LastCast != nil {
		t.Fatalf("a stale go ended the newer cast: %+v", cs)
	}

	// The running cast's own go ends it.
	dispatchSpellPacket(t, s, wire.SMSGSpellGo,
		buildSpellGo(self, self, second, 116, 0, combat.SpellTarget{Unit: target}))
	cs = st.CastState()
	if cs.Cast.State != "idle" || cs.LastCast == nil || cs.LastCast.SpellID != 116 {
		t.Fatalf("the running cast's go did not end it: %+v", cs)
	}
}

// SPELL_FAILED_DONT_REPORT is not a refusal: a trade-slot spell stored for the trade ends its cast attempt
// without a failure record, and the companion packets of the same cast id are suppressed.
func TestOwnSpellStateSilentResultIsNoFailure(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	target := feedTestTarget()
	castID := combat.CastGUID(0, 116, 1)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, castID, 116, 3000, combat.SpellTarget{Unit: target}))

	st := s.ownSpellState()
	dispatchSpellPacket(t, s, wire.SMSGCastFailed, buildCastFailed(castID, 116, combat.SpellFailSilent))
	dispatchSpellPacket(t, s, wire.SMSGSpellFailure, buildSpellFailure(self, castID, 116, combat.SpellFailSilent))
	dispatchSpellPacket(t, s, wire.SMSGSpellFailedOther, buildSpellFailedOther(self, castID, 116, combat.SpellFailSilent))

	cs := st.CastState()
	if cs.Cast.State != "idle" {
		t.Fatalf("the silent result left the cast pending: %+v", cs.Cast)
	}
	if cs.Failures != 0 || cs.LastFailure != nil {
		t.Fatalf("the silent result was recorded as a failure: %d %+v", cs.Failures, cs.LastFailure)
	}
	if _, left := st.GCD(); left != 1500*time.Millisecond {
		t.Fatalf("the silent result's GCD = %v, want it kept at 1500ms", left)
	}
}

// A failure broadcast of an older cast (no SMSG_CAST_FAILED) does not end a newer cast of the same spell; it
// is recorded, but the running cast and its GCD stay.
func TestOwnSpellStateLateFailureKeepsNewCast(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	target := feedTestTarget()

	first := combat.CastGUID(0, 116, 1)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, first, 116, 3000, combat.SpellTarget{Unit: target}))
	second := combat.CastGUID(0, 116, 2)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, second, 116, 2000, combat.SpellTarget{Unit: target}))
	st := s.ownSpellState()

	dispatchSpellPacket(t, s, wire.SMSGSpellFailure, buildSpellFailure(self, first, 116, 63))
	cs := st.CastState()
	if cs.Cast.State != "casting" || cs.Cast.CastMS != 2000 || cs.Failures != 1 {
		t.Fatalf("a late failure ended the newer cast: cast %+v, failures %d", cs.Cast, cs.Failures)
	}
	if _, left := st.GCD(); left != 1500*time.Millisecond {
		t.Fatalf("a late failure took the newer cast's GCD: %v", left)
	}
	dispatchSpellPacket(t, s, wire.SMSGSpellDelayed, buildSpellDelayed(self, 500))
	if cs := st.CastState(); *cs.Cast.EndsInMS != 2500 {
		t.Fatalf("pushback after a late failure: ends in %d ms, want 2500", *cs.Cast.EndsInMS)
	}
}

// The login history walks an unordered map, so one category can arrive with several remaining times; the
// longest must hold in either order.
func TestOwnSpellStateHistoryCategoryKeepsLongest(t *testing.T) {
	t1 := func(v uint32) *uint32 { return &v }
	orders := [][]combat.SpellHistoryEntry{
		{
			{SpellID: 2136, Category: 19, CategoryRecoveryTime: 8000, CategoryStartOffset: t1(1000), ModRate: 1},
			{SpellID: 2948, Category: 19, CategoryRecoveryTime: 8000, CategoryStartOffset: t1(4000), ModRate: 1},
		},
		{
			{SpellID: 2948, Category: 19, CategoryRecoveryTime: 8000, CategoryStartOffset: t1(4000), ModRate: 1},
			{SpellID: 2136, Category: 19, CategoryRecoveryTime: 8000, CategoryStartOffset: t1(1000), ModRate: 1},
		},
	}
	for i, entries := range orders {
		clk := &fakeClock{t: time.Unix(1700000000, 0)}
		s, _ := r6TestSession(t, 4, 4, clk)
		dispatchSpellPacket(t, s, wire.SMSGSendSpellHistory, r6HistoryPayload(entries))

		st := s.ownSpellState()
		if left, why := st.Remaining(2948); left != 7*time.Second || why != spellstate.WhyCategory {
			t.Fatalf("order %d: shorter category entry shortened the shared cooldown: %v %s, want 7s %s", i, left, why, spellstate.WhyCategory)
		}
	}
}

// A triggered spell that casts directly sends a visible go without a start; its later failure broadcasts are
// still not the player's.
func TestOwnSpellStatePendingGoFailureIgnored(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	target := feedTestTarget()

	normal := combat.CastGUID(0, 116, 1)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, normal, 116, 3000, combat.SpellTarget{Unit: target}))
	st := s.ownSpellState()

	trig := combat.CastGUID(0, 116, 2)
	dispatchSpellPacket(t, s, wire.SMSGSpellGo,
		buildPendingSpellGo(self, self, trig, 116, combat.SpellTarget{Unit: target}))
	dispatchSpellPacket(t, s, wire.SMSGSpellFailure, buildSpellFailure(self, trig, 116, 63))
	dispatchSpellPacket(t, s, wire.SMSGSpellFailedOther, buildSpellFailedOther(self, trig, 116, 63))

	cs := st.CastState()
	if cs.Cast.State != "casting" || cs.Cast.SpellID != 116 || cs.Failures != 0 || cs.LastCast != nil {
		t.Fatalf("a pending go or its failure reached the state: %+v", cs)
	}
}

// Two distinct interrupted casts of one spell within the interrupt window are two failures; the cast id, not
// the clock, decides.
func TestOwnSpellStateDistinctInterruptsCountTwice(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, _ := r6TestSession(t, 1, 8, clk)

	dispatchSpellPacket(t, s, wire.SMSGCastFailed, buildCastFailed(combat.CastGUID(0, 116, 1), 116, 63))
	dispatchSpellPacket(t, s, wire.SMSGCastFailed, buildCastFailed(combat.CastGUID(0, 116, 2), 116, 63))

	cs := s.ownSpellState().CastState()
	if cs.Failures != 2 || cs.LastFailure == nil || cs.LastFailure.SpellID != 116 {
		t.Fatalf("two distinct interrupted casts = %d failures, last %+v", cs.Failures, cs.LastFailure)
	}
}

// A weapon swap's SMSG_SPELL_COOLDOWN (INCLUDE_GCD, zero duration) starts the swap spell's own GCD.
func TestOwnSpellStateIncludeGCDStartsSwapGCD(t *testing.T) {
	const (
		swapSpells = `# forever-spells v1 source=TEST-SCHEMA
id	name	class	skill_line	rank	level	recovery_ms	category_recovery_ms	category	gcd_ms	gcd_category	mechanic	dispel	attr0
6119	Combat Swap	warrior	0	0	1	0	0	0	1500	133	0	0	0
`
		swapNames = `# forever-spell-names v1 source=TEST-SCHEMA
id	name
6119	Combat Swap
`
	)
	tab, err := foreverspells.Parse(strings.NewReader(swapSpells), strings.NewReader(swapNames))
	if err != nil {
		t.Fatalf("the test data: %v", err)
	}
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s := newSession(Options{spellTable: tab}, &Report{Counts: map[string]int{}}, context.Background())
	s.nowFn = clk.Now
	self := wire.GUID{Low: 0x01, High: 0x0800000000000000}
	spawnPlayerSelf(t, s, self, 1, 1)

	dispatchSpellPacket(t, s, wire.SMSGSpellCooldown,
		buildSpellCooldown(self, combat.CooldownFlagIncludeGCD, cooldownEntry{6119, 0}))

	st := s.ownSpellState()
	if total, left := st.GCD(); total != 1500*time.Millisecond || left != 1500*time.Millisecond {
		t.Fatalf("weapon swap GCD = %v/%v, want 1.5s/1.5s", total, left)
	}
	if left, why := st.Remaining(6119); left != 1500*time.Millisecond || why != spellstate.WhyGCD {
		t.Fatalf("swap spell during its GCD = %v %s, want 1.5s %s", left, why, spellstate.WhyGCD)
	}
	clk.Advance(1500 * time.Millisecond)
	if !st.Ready(6119) {
		t.Fatal("the swap spell did not read ready after the GCD")
	}
}

// An instant spell's SMSG_SPELL_GO (Frost Nova 122, no SMSG_SPELL_START) must still start its cooldown
// even if an earlier cast of another spell left ownCastID set.
func TestOwnSpellStateInstantGoAfterAbandonedOtherCast(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	target := feedTestTarget()
	dispatchSpellPacket(t, s, wire.SMSGSendKnownSpells, r5KnownPayload([]int32{116, 122}, nil))

	abandoned := combat.CastGUID(0, 116, 1)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, abandoned, 116, 2000, combat.SpellTarget{Unit: target}))
	clk.Advance(3 * time.Second)

	novaCast := combat.CastGUID(0, 122, 2)
	dispatchSpellPacket(t, s, wire.SMSGSpellGo,
		buildSpellGo(self, self, novaCast, 122, 0, combat.SpellTarget{}))

	st := s.ownSpellState()
	if left, why := st.Remaining(122); left <= 0 || why != spellstate.WhyCooldown {
		t.Fatalf("Frost Nova cooldown after SMSG_SPELL_GO = %v %q, want 25s %s", left, why, spellstate.WhyCooldown)
	}
}

// A non-pending SMSG_SPELL_GO of another spell while a cast runs must keep the running cast id so a later
// failure of that cast still stops it.
func TestOwnSpellStateDifferentSpellGoKeepsRunningCast(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1700000000, 0)}
	s, self := r6TestSession(t, 1, 8, clk)
	target := feedTestTarget()
	dispatchSpellPacket(t, s, wire.SMSGSendKnownSpells, r5KnownPayload([]int32{116, 122}, nil))

	castID := combat.CastGUID(0, 116, 1)
	dispatchSpellPacket(t, s, wire.SMSGSpellStart,
		buildSpellStart(self, self, castID, 116, 3000, combat.SpellTarget{Unit: target}))

	// A different spell's non-pending go arrives while Frostbolt 116 is still casting.
	dispatchSpellPacket(t, s, wire.SMSGSpellGo,
		buildSpellGo(self, self, combat.CastGUID(0, 122, 2), 122, 0, combat.SpellTarget{}))

	st := s.ownSpellState()
	if cs := st.CastState(); cs.Cast.State != "casting" || cs.Cast.SpellID != 116 {
		t.Fatalf("different spell go stopped running cast: %+v", cs.Cast)
	}
	if left, why := st.Remaining(122); left <= 0 || why != spellstate.WhyCooldown {
		t.Fatalf("different spell cooldown = %v %q, want >0 %s", left, why, spellstate.WhyCooldown)
	}

	// A failure of the running cast still stops it instead of leaving it casting until cast end.
	dispatchSpellPacket(t, s, wire.SMSGSpellFailedOther, buildSpellFailedOther(self, castID, 116, 63))
	if cs := st.CastState(); cs.Cast.State != "idle" || cs.Failures != 1 {
		t.Fatalf("failure after different spell go: %+v", cs)
	}
}
