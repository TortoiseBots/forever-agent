package world

// The cast port (#313 piece 1 phase 4): the spell data decides the target block (self, unit, ground), the
// port refuses an unknown or unlearned spell and a cast beside a running cast, channel or global cooldown,
// and the channel packets the session decodes are fed into the spell state.

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/forever/worldconn"
	"github.com/pjerra/forever-agent/internal/foreverspells"
)

// portSpellsTSV is the hand-made Forever data of the port's tests: a hostile spell at a unit (Frostbolt), a
// second one, a self buff, a ground spell and a channel.
const portSpellsTSV = `# forever-spells v2 source=TEST-SCHEMA
id	name	class	skill_line	rank	level	recovery_ms	category_recovery_ms	category	gcd_ms	gcd_category	mechanic	dispel	attr0	school_mask	attr1	attr2	cast_ms	duration_ms	range_min	range_max	range_min_friend	range_max_friend	power	cost	cost_pct	prevention	interrupt_flags	channel_interrupt_flags	effects
116	Frostbolt	mage	6	1	4	0	0	0	1500	133	0	1	0	16	0	0	1500	0	0	30	0	30	0	20	0	0	0	0	2:0:19:6:0
117	Fireball	mage	8	1	4	0	0	0	1500	133	0	0	0	4	0	0	2500	0	0	30	0	30	0	30	0	0	0	0	2:0:25:6:0
200	Self Spell	mage	6	0	1	0	0	0	1500	133	0	0	0	16	0	0	0	0	0	0	0	0	0	0	0	0	0	0	6:69:400:1:0
300	Ground Spell	mage	6	0	1	0	0	0	1500	133	0	0	0	4	0	0	0	0	0	30	0	30	0	0	0	0	0	0	2:0:10:87:0
400	Channel Spell	mage	6	0	1	0	0	0	1500	133	0	0	0	16	0	0	0	5000	0	30	0	30	0	0	0	0	0	0	3:0:10:87:0
500	Resurrect Spell	mage	6	0	1	0	0	0	1500	133	0	0	0	16	0	0	2000	0	0	30	0	30	0	100	0	0	0	0	18:0:0:21:0
550	Counterspell	mage	6	0	1	0	0	0	0	0	0	0	0	16	0	0	0	0	0	30	0	30	0	0	0	0	0	0	68:0:0:6:0
`

const portNamesTSV = `# forever-spell-names v1 source=TEST-SCHEMA
id	name
116	Frostbolt
117	Fireball
200	Self Spell
300	Ground Spell
400	Channel Spell
500	Resurrect Spell
550	Counterspell
`

func portSpellTable(t *testing.T) *foreverspells.Table {
	t.Helper()
	tab, err := foreverspells.Parse(strings.NewReader(portSpellsTSV), strings.NewReader(portNamesTSV))
	if err != nil {
		t.Fatalf("the port's spell data: %v", err)
	}
	return tab
}

// portSession is the fight harness's session on the port's spell data, with the named spells learned.
func portSession(t *testing.T, known ...int32) (*fightWorld, *session) {
	t.Helper()
	f := newFightWorld(t, 6)
	f.opts.spellTable = portSpellTable(t)
	s := f.session()
	s.serveRT = &serveRuntime{} // the serving runtime selection Target/Selected share
	for _, id := range known {
		s.spellbook().add(id)
	}
	s.syncKnown()
	return f, s
}

func TestCastPortRefusesAnUnknownSpell(t *testing.T) {
	_, s := portSession(t, 116)
	_, err := s.CastPort(context.Background(), 999, wire.EmptyGUID)
	if !errors.Is(err, ErrSpellUnknown) {
		t.Fatalf("CastPort of a spell the data lacks: %v", err)
	}
}

func TestCastPortRefusesASpellNotLearned(t *testing.T) {
	_, s := portSession(t) // the data holds Frostbolt, the book does not
	_, err := s.CastPort(context.Background(), 116, wire.EmptyGUID)
	if !errors.Is(err, ErrSpellNotKnown) {
		t.Fatalf("CastPort of an unlearned spell: %v", err)
	}
}

func TestCastPortRefusesWhileACastRuns(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	s.ownSpellState().CastStarted(116, 1500, 0)
	_, err := s.CastPort(context.Background(), 116, wire.EmptyGUID)
	if !errors.Is(err, ErrCastRunning) {
		t.Fatalf("CastPort during a cast: %v", err)
	}
	if f.castSeen {
		t.Fatal("a refused cast sent CMSG_CAST_SPELL")
	}
}

func TestCastPortRefusesWhileTheGCDRuns(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	s.ownSpellState().CastStarted(116, 0, 0) // the GCD starts; the cast is over at once
	s.ownSpellState().CastWent(116)
	if _, left := s.ownSpellState().GCD(); left <= 0 {
		t.Fatal("the GCD is not running after the cast")
	}
	_, err := s.CastPort(context.Background(), 116, wire.EmptyGUID)
	if !errors.Is(err, ErrGCDRunning) {
		t.Fatalf("CastPort during the GCD: %v", err)
	}
	if f.castSeen {
		t.Fatal("a refused cast sent CMSG_CAST_SPELL")
	}
}

// buildChannelStart writes SMSG_SPELL_CHANNEL_START (SpellPackets.cpp:899-916): the caster, the spell, its
// visual, the duration, and no optional interrupt immunities or heal prediction.
func buildChannelStart(caster wire.GUID, spell int32, durationMS uint32) []byte {
	b := wire.NewWriter()
	wire.WritePackedGUID(b, caster)
	b.WriteI32(spell)
	b.WriteI32(0) // Visual.spellXSpellVisualID
	b.WriteI32(0) // Visual.scriptVisualID
	b.WriteU32(durationMS)
	b.WriteBit(false) // InterruptImmunities
	b.WriteBit(false) // HealPrediction
	b.FlushBits()
	return b.Bytes()
}

// buildChannelUpdate writes SMSG_SPELL_CHANNEL_UPDATE (SpellPackets.cpp:918-925).
func buildChannelUpdate(caster wire.GUID, remainingMS int32) []byte {
	b := wire.NewWriter()
	wire.WritePackedGUID(b, caster)
	b.WriteI32(remainingMS)
	wire.WritePackedGUID(b, wire.EmptyGUID)
	return b.Bytes()
}

// TestChannelPacketsReachTheSpellState: the session feeds its own channel packets into the state, so a
// channel reads as "channelling" and a port cast is refused meanwhile; the end lets it cast again.
func TestChannelPacketsReachTheSpellState(t *testing.T) {
	f, s := portSession(t, 116, 400)
	f.castSpell = 116
	f.server(wire.SMSGSpellChannelStart, buildChannelStart(f.self, 400, 3000))
	cs := s.ownSpellState().CastState()
	if cs.Cast.State != "channelling" || cs.Cast.SpellID != 400 {
		t.Fatalf("after the channel start the state is %+v", cs.Cast)
	}
	if _, err := s.CastPort(context.Background(), 116, wire.EmptyGUID); !errors.Is(err, ErrCastRunning) {
		t.Fatalf("CastPort during a channel: %v", err)
	}
	if f.castSeen {
		t.Fatal("a cast during a channel sent CMSG_CAST_SPELL")
	}
	f.server(wire.SMSGSpellChannelUpdate, buildChannelUpdate(f.self, 0))
	if cs := s.ownSpellState().CastState(); cs.Cast.State != "idle" {
		t.Fatalf("after the channel update with 0 left the state is %+v", cs.Cast)
	}
	if _, err := s.CastPort(context.Background(), 116, wire.EmptyGUID); err != nil {
		t.Fatalf("CastPort after the channel ended: %v", err)
	}
	if !f.castSeen {
		t.Fatal("the cast after the channel sent nothing")
	}
	var kinds []string
	for _, e := range s.EventLog().Read(0, 100).Rows {
		kinds = append(kinds, e.Kind)
	}
	if !containsString(kinds, events.KindChannelStart) || !containsString(kinds, events.KindChannelEnd) {
		t.Fatalf("the event log has no channel rows: %v", kinds)
	}
}

func TestCastPortCastsAtAUnit(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	outcome, err := s.CastPort(context.Background(), 116, f.target)
	if err != nil {
		t.Fatalf("CastPort: %v", err)
	}
	if outcome != "success" {
		t.Fatalf("the cast's outcome is %q", outcome)
	}
	if f.lastCastTarget.Flags != combat.TargetFlagUnit || f.lastCastTarget.Unit != f.target {
		t.Fatalf("the cast's target block is %#x/%v", f.lastCastTarget.Flags, f.lastCastTarget.Unit)
	}
}

func TestCastPortCastsAtSelf(t *testing.T) {
	f, s := portSession(t, 200)
	f.castSpell = 200
	outcome, err := s.CastPort(context.Background(), 200, f.self)
	if err != nil {
		t.Fatalf("CastPort: %v", err)
	}
	if outcome != "success" {
		t.Fatalf("the cast's outcome is %q", outcome)
	}
	if f.lastCastTarget.Flags != 0 || !f.lastCastTarget.Unit.IsZero() {
		t.Fatalf("a self cast sent a target block: %#x/%v", f.lastCastTarget.Flags, f.lastCastTarget.Unit)
	}
}

func TestCastPortCastsAtTheGround(t *testing.T) {
	f, s := portSession(t, 300)
	f.castSpell = 300
	outcome, err := s.CastPort(context.Background(), 300, f.target)
	if err != nil {
		t.Fatalf("CastPort: %v", err)
	}
	if outcome != "success" {
		t.Fatalf("the cast's outcome is %q", outcome)
	}
	if f.lastCastTarget.Flags != combat.TargetFlagDest || f.lastCastTarget.Dst == nil {
		t.Fatalf("a ground cast sent %#x/%v", f.lastCastTarget.Flags, f.lastCastTarget.Dst)
	}
	// The point is the target's own: the brain aims a ground spell at the mob it fights.
	o, ok := f.world.Object(f.target)
	if !ok {
		t.Fatal("the target left the model")
	}
	x, y, z := o.Position(f.Now())
	if d := f.lastCastTarget.Dst; math.Abs(float64(d.X-x)) > 0.01 || math.Abs(float64(d.Y-y)) > 0.01 || math.Abs(float64(d.Z-z)) > 0.01 {
		t.Fatalf("the destination is %.2f %.2f %.2f, want the target's %.2f %.2f %.2f", d.X, d.Y, d.Z, x, y, z)
	}
}

// TestCastPortGroundSpellWithoutTargetUsesTheCaster: with no target the point is the character's own, which
// is in every ground spell's reach.
func TestCastPortGroundSpellWithoutTargetUsesTheCaster(t *testing.T) {
	f, s := portSession(t, 300)
	f.castSpell = 300
	if _, err := s.CastPort(context.Background(), 300, wire.EmptyGUID); err != nil {
		t.Fatalf("CastPort: %v", err)
	}
	o, ok := f.world.Object(f.self)
	if !ok {
		t.Fatal("the character left the model")
	}
	x, y, z := o.Position(f.Now())
	if d := f.lastCastTarget.Dst; d == nil || math.Abs(float64(d.X-x)) > 0.01 || math.Abs(float64(d.Y-y)) > 0.01 || math.Abs(float64(d.Z-z)) > 0.01 {
		t.Fatalf("the destination is %+v, want the caster's %.2f %.2f %.2f", d, x, y, z)
	}
}

// TestCastPortRefusesAGroundSpellAtAUnitOutOfView keeps the port from inventing a point for a unit the model
// does not hold.
func TestCastPortRefusesAGroundSpellAtAUnitOutOfView(t *testing.T) {
	_, s := portSession(t, 300)
	missing := wire.GUID{Low: 0x7E57, High: 0x0800000000000000}
	if _, err := s.CastPort(context.Background(), 300, missing); err == nil {
		t.Fatal("a ground cast at a unit out of view was sent")
	}
}

// TestCastPortUsesTheSpellDataForTheTargetBlock pins the classification the spell's own implicit targets give.
func TestCastPortUsesTheSpellDataForTheTargetBlock(t *testing.T) {
	_, s := portSession(t, 116, 200, 300)
	sp, _ := s.spellTable().Lookup(116)
	if got, err := s.castPortTarget(sp, wire.EmptyGUID); err != nil || got.Flags != 0 {
		t.Fatalf("Frostbolt with no target: %+v %v", got, err)
	}
	if got, err := s.castPortTarget(sp, s.self); err != nil || got.Flags != 0 {
		t.Fatalf("Frostbolt at self: %+v %v", got, err)
	}
	ground, _ := s.spellTable().Lookup(300)
	if got, err := s.castPortTarget(ground, wire.EmptyGUID); err != nil || got.Flags != combat.TargetFlagDest || got.Dst == nil {
		t.Fatalf("a ground spell: %+v %v", got, err)
	}
}

// TestCastPortCastsAResurrectionAtTheDead: a resurrection names a dead unit, which the live-target rule of a
// normal cast refuses. The port's rule is the spell's own: the dead unit's GUID reaches the wire.
func TestCastPortCastsAResurrectionAtTheDead(t *testing.T) {
	f, s := portSession(t, 116, 500)
	f.castSpell = 500
	f.killTarget()
	if o, ok := f.world.Object(f.target); !ok || !o.Dead {
		t.Fatalf("the target is not dead in the model: %+v %v", o, ok)
	}
	// First the same dead target from a spell that does not raise: the live-target rule refuses it.
	if _, err := s.CastPort(context.Background(), 116, f.target); !errors.Is(err, ErrTargetGone) {
		t.Fatalf("a normal cast at the dead: %v", err)
	}
	outcome, err := s.CastPort(context.Background(), 500, f.target)
	if err != nil {
		t.Fatalf("CastPort of a resurrection at the dead: %v", err)
	}
	if outcome != "success" || f.lastCastTarget.Unit != f.target {
		t.Fatalf("the resurrection's outcome %q and target %v", outcome, f.lastCastTarget.Unit)
	}
}

// TestCastPortRechecksTheStateAfterTheQuarantineWait: a channel start that arrives while the port waits out a
// previous attempt's quarantine is seen by the guards, so the cast is refused rather than sent.
func TestCastPortRechecksTheStateAfterTheQuarantineWait(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	s.fight.quarantineCast(116, f.Now())
	injected := false
	f.beforeWait = func(time.Time) {
		if injected {
			return
		}
		injected = true
		f.server(wire.SMSGSpellChannelStart, buildChannelStart(f.self, 400, 3000))
	}
	if _, err := s.CastPort(context.Background(), 116, wire.EmptyGUID); !errors.Is(err, ErrCastRunning) {
		t.Fatalf("CastPort after a channel start during the quarantine wait: %v", err)
	}
	if !injected {
		t.Fatal("the port never waited out the quarantine")
	}
	if f.castSeen {
		t.Fatal("the cast was sent despite the channel")
	}
}

// TestCastCanceledAfterSendIsQuarantined: a cast the caller abandons after the packet went out quarantines its
// generation, so its late start and go cannot complete the retry of the same spell.
func TestCastCanceledAfterSendIsQuarantined(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	// The server never starts the canceled attempt (so it leaves no global cooldown) but still owes its go.
	f.castNoStart = true
	f.castGoDelay = 500 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	f.beforeWait = func(time.Time) { cancel() }
	if _, err := s.CastPort(ctx, 116, wire.EmptyGUID); err == nil {
		t.Fatal("the canceled cast reported a result")
	}
	if !f.castSeen {
		t.Fatal("the canceled cast sent nothing, so there is no generation to abandon")
	}
	if _, ok := s.fight.quarantinedUntil(116, f.Now()); !ok {
		t.Fatal("the abandoned cast left no quarantine")
	}
	// The retry waits the quarantine out (the old start and go arrive and are dropped), then sends: with the
	// fake answering nothing, only the retry's own timeout ends it. Without the quarantine the old go would
	// complete the retry as a success.
	f.castNoAnswer = true
	f.beforeWait = nil
	if _, err := s.CastPort(context.Background(), 116, wire.EmptyGUID); err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Fatalf("the retry: %v", err)
	}
}

// buildUnlearned writes SMSG_UNLEARNED_SPELLS: the count and the ids (SpellPackets.cpp).
func buildUnlearned(ids ...int32) []byte {
	b := wire.NewWriter()
	b.WriteU32(uint32(len(ids)))
	for _, id := range ids {
		b.WriteU32(uint32(id))
	}
	b.WriteBit(false) // SuppressMessaging
	b.WriteBit(false) // TraitGrantedByAura
	b.FlushBits()
	return b.Bytes()
}

// TestCastPortAllowsAnOffGCDSpellDuringAnotherGCD: the port holds a spell by its own global cooldown group,
// so an off-GCD interrupt may go while a normal spell's cooldown runs.
func TestCastPortAllowsAnOffGCDSpellDuringAnotherGCD(t *testing.T) {
	f, s := portSession(t, 116, 550)
	f.castSpell = 550
	s.ownSpellState().CastStarted(116, 0, 0) // the normal spell's GCD starts; its cast is over at once
	s.ownSpellState().CastWent(116)
	if _, left := s.ownSpellState().GCD(); left <= 0 {
		t.Fatal("no global cooldown is running")
	}
	if _, err := s.CastPort(context.Background(), 116, f.target); !errors.Is(err, ErrGCDRunning) {
		t.Fatalf("a spell of the running group: %v", err)
	}
	outcome, err := s.CastPort(context.Background(), 550, f.target)
	if err != nil || outcome != "success" {
		t.Fatalf("an off-GCD spell during the global cooldown: %q %v", outcome, err)
	}
}

// TestCastPortRechecksTheSpellbookAfterTheQuarantineWait: a spell unlearned while the port waits out a
// previous attempt's quarantine is refused, and nothing is sent.
func TestCastPortRechecksTheSpellbookAfterTheQuarantineWait(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	s.fight.quarantineCast(116, f.Now())
	injected := false
	f.beforeWait = func(time.Time) {
		if injected {
			return
		}
		injected = true
		s.handleCombat(worldconn.Packet{Core: wire.SMSGUnlearnedSpells, Payload: buildUnlearned(116)})
	}
	if _, err := s.CastPort(context.Background(), 116, wire.EmptyGUID); !errors.Is(err, ErrSpellNotKnown) {
		t.Fatalf("CastPort of a spell unlearned during the quarantine wait: %v", err)
	}
	if !injected {
		t.Fatal("the port never waited out the quarantine")
	}
	if f.castSeen {
		t.Fatal("the cast was sent for a spell the book had lost")
	}
}
