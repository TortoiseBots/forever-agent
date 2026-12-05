package world

// The cast port (#313 piece 1 phase 4): the spell data decides the target block (self, unit, ground), the
// port refuses an unknown or unlearned spell and a cast beside a running cast, channel or global cooldown,
// and the channel packets the session decodes are fed into the spell state.

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/objects"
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
600	Living Bomb	mage	6	0	1	0	0	0	1500	133	0	0	0	4	0	0	0	0	0	30	0	30	0	100	0	0	0	0	2:0:171:53:0
700	Caster Dest	mage	6	0	1	0	0	0	1500	133	0	0	0	4	0	0	0	0	0	30	0	30	0	0	0	0	0	0	2:0:10:47:0
800	Source Spell	mage	6	0	1	0	0	0	1500	133	0	0	0	4	0	0	0	0	0	30	0	30	0	0	0	0	0	0	2:0:10:22:0
900	Disarm Trap	rogue	6	0	1	0	0	0	1500	133	0	0	0	4	0	0	0	0	0	30	0	30	0	0	0	0	0	0	2:0:10:23:0
950	Resurrection	priest	6	0	1	0	0	0	1500	133	0	0	0	16	0	0	0	0	0	30	0	30	0	70	0	0	0	0	329:0:70:0:0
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
600	Living Bomb
700	Caster Dest
800	Source Spell
900	Disarm Trap
950	Resurrection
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

// TestCancelOwnSpellEndsAnActiveChannel: a channel outlives the cast that started it, so the stop cancels it by
// spell id; an idle character sends nothing.
func TestCancelOwnSpellEndsAnActiveChannel(t *testing.T) {
	f, s := portSession(t, 400)
	f.server(wire.SMSGSpellChannelStart, buildChannelStart(f.self, 400, 3000))
	if err := s.cancelOwnSpell(context.Background()); err != nil {
		t.Fatalf("cancelOwnSpell during a channel: %v", err)
	}
	if n := f.countCore(wire.CMSGCancelCast); n != 1 {
		t.Fatalf("%d cancel packet(s) during a channel, want 1", n)
	}
	f.server(wire.SMSGSpellChannelUpdate, buildChannelUpdate(f.self, 0))
	if err := s.cancelOwnSpell(context.Background()); err != nil {
		t.Fatalf("cancelOwnSpell on an idle character: %v", err)
	}
	if n := f.countCore(wire.CMSGCancelCast); n != 1 {
		t.Fatalf("%d cancel packet(s) after the channel ended, want still 1", n)
	}
}

// TestCastPortCancelsAQueuedRequestWhenTheCallerGivesUp: a cast the core queued but has not begun (a request sent
// in the tail of a cooldown) does not answer CMSG_CANCEL_CAST, so the queued-spell cancel is what keeps it from
// firing later.
func TestCastPortCancelsAQueuedRequestWhenTheCallerGivesUp(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castStartDelay = time.Hour // the core holds the request; no start has come
	f.castNoAnswer = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	f.beforeWait = func(time.Time) { once.Do(cancel) }
	_, err := s.CastPort(ctx, 116, f.target)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("an abandoned queued cast answered %v", err)
	}
	if n := f.countCore(wire.CMSGCancelQueuedSpell); n != 1 {
		t.Fatalf("%d queued-spell cancel packet(s), want 1", n)
	}
	// The queue is cleared before the active cancel: a request that becomes active in between is caught by the
	// second packet.
	q, c := -1, -1
	for i, core := range f.sentCores() {
		if core == wire.CMSGCancelQueuedSpell && q < 0 {
			q = i
		}
		if core == wire.CMSGCancelCast && c < 0 {
			c = i
		}
	}
	if q < 0 || c < 0 || q > c {
		t.Fatalf("the cancels went out as %v, want the queued-spell cancel first", f.sentCores())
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

// TestCastPortCancelsTheServerCastWhenTheCallerGivesUp: a cast the caller abandons is cancelled on the core, so
// the spell does not land after a stop and the next driver does not inherit a casting character.
func TestCastPortCancelsTheServerCastWhenTheCallerGivesUp(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castNoAnswer = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	// The caller gives up while the port waits for the server's answer.
	f.beforeWait = func(time.Time) { once.Do(cancel) }
	_, err := s.CastPort(ctx, 116, f.target)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("an abandoned cast answered %v", err)
	}
	if n := f.countCore(wire.CMSGCancelCast); n != 1 {
		t.Fatalf("%d cancel packet(s), want 1", n)
	}
}

// TestCastPortCancelsACastWhoseTargetDiesInFlight: the core judges a long cast's target when the spell resolves, so
// a mob the group kills inside the cast is answered "bad targets" only after the whole cast (the live #353 rows: 24
// of the mage's 49 two-second Frostbolts). Cast ends it as soon as the model holds the death: cancel on the core,
// drain the answer, and answer the target gone at once, so the brain aims the next cast at the next mob.
func TestCastPortCancelsACastWhoseTargetDiesInFlight(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castStartTime = 2000
	f.castGoDelay = time.Hour // the resolve would answer "bad targets" after the full cast
	var once sync.Once
	f.beforeWait = func(time.Time) {
		if f.fight.castStarted {
			once.Do(f.killTarget) // the group's damage lands: the model has the death before the spell resolves
		}
	}
	outcome, err := s.CastPort(context.Background(), 116, f.target)
	if err != nil {
		t.Fatalf("CastPort: %v", err)
	}
	if outcome != "target gone" {
		t.Fatalf("the cast over a target that died answered %q, want target gone", outcome)
	}
	if n := f.countCore(wire.CMSGCancelCast); n != 1 {
		t.Fatalf("%d cancel packet(s), want 1", n)
	}
	if _, held := f.fight.quarantinedUntil(116, f.now); held {
		t.Fatal("the cancelled cast is quarantined, so the next Frostbolt would wait the window out")
	}
}

// TestCastPortCancelsATargetThatDiesInTheCastsLast100ms: the core judges a cast's target at the resolve, so a death
// inside the cast's last 100 ms is only survivable if the run sees it and cancels in time. The live rows that still
// answered "bad targets" on the round's head were exactly this: deaths 31 and 42 ms before a 2.1 s Frostbolt's
// resolve, both after the run's previous 100 ms sample and before the resolve. The wait polls every 10 ms next to
// the resolve, so the death is seen while the cancel can still beat it; before the fix both cases answered
// "bad targets" here.
func TestCastPortCancelsATargetThatDiesInTheCastsLast100ms(t *testing.T) {
	for _, tc := range []struct {
		name       string
		startDelay time.Duration // how late the start packet reaches this client
		goDelay    time.Duration // the answer's delay after the start; with startDelay this is one 2.1 s resolve
		before     time.Duration // how long before the spell's resolve the target dies
	}{
		{"31 ms before the resolve", 0, 2100 * time.Millisecond, 31 * time.Millisecond},
		{"42 ms before the resolve", 0, 2100 * time.Millisecond, 42 * time.Millisecond},
		// The client's own deadline is the start it handled plus the cast time; a start handled 200 ms late puts that
		// deadline 200 ms past the core's resolve. The request anchor is what keeps the fine window on the resolve.
		{"a start packet 200 ms late", 200 * time.Millisecond, 1900 * time.Millisecond, 31 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s := portSession(t, 116)
			f.castSpell = 116
			f.castStartDelay = tc.startDelay
			f.castStartTime = 2100
			f.castGoDelay = tc.goDelay
			f.castReason = 13 // the core's answer over a target that died inside the cast: "bad targets"
			f.dieAt = f.now.Add(2100*time.Millisecond - tc.before)
			outcome, err := s.CastPort(context.Background(), 116, f.target)
			if err != nil {
				t.Fatalf("CastPort: %v", err)
			}
			if outcome != "target gone" {
				t.Fatalf("a target that died %v before its spell's resolve answered %q, want target gone", tc.before, outcome)
			}
			if n := f.countCore(wire.CMSGCancelCast); n != 1 {
				t.Fatalf("%d cancel packet(s), want 1", n)
			}
			for _, p := range f.sent {
				if p.core != wire.SMSGSpellFailure {
					continue
				}
				v, err := combat.ParseSpellFailure(p.payload)
				if err != nil {
					t.Fatalf("the fake's own failure packet: %v", err)
				}
				if v.Reason == 13 {
					t.Fatal(`the core still answered "bad targets": the cancel did not beat the resolve`)
				}
			}
		})
	}
}

// TestCastPortKeepsTheGoThatBeatsItsCancel: the target dies in flight, but the server's go for that cast was already
// on its way and arrives while the port drains its cancel. The cast did land, so the port answers its success and the
// fight log does not record a cancel over it: a decision record that says "target gone" over a landed spell would
// disagree with the log the run reports.
func TestCastPortKeepsTheGoThatBeatsItsCancel(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castStartTime = 2000
	f.castGoDelay = 250 * time.Millisecond // due between the death's tick and the cancel drain's next wake
	f.cancelNoAnswer = true                // the go is what the core sent; the cancel's own answer is still in flight
	var once sync.Once
	f.beforeWait = func(time.Time) {
		if f.fight.castStarted {
			once.Do(f.killTarget)
		}
	}
	outcome, err := s.CastPort(context.Background(), 116, f.target)
	if err != nil {
		t.Fatalf("CastPort: %v", err)
	}
	if outcome != "success" {
		t.Fatalf("the cast whose go beat its cancel answered %q, want success", outcome)
	}
	for _, e := range f.fight.events {
		if strings.Contains(e.Detail, "cancelled") {
			t.Fatalf("the fight log records a cancel over a cast that went off: %+v", e)
		}
	}
}

// TestCastPortCancelsItsOwnCastStateWhenTheCoreDoesNotAnswerTheCancel: the state must not wait for an answer to the
// run's own cancel. A cancel answer that does not name the running cast (or never comes) would leave the character
// reading as casting, and every later cast would be refused as a second cast: the cancel ends the state here.
func TestCastPortCancelsItsOwnCastStateWhenTheCoreDoesNotAnswerTheCancel(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castStartTime = 2000
	f.castGoDelay = time.Hour
	f.cancelNoAnswer = true
	var once sync.Once
	f.beforeWait = func(time.Time) {
		if f.fight.castStarted {
			once.Do(f.killTarget)
		}
	}
	outcome, err := s.CastPort(context.Background(), 116, f.target)
	if err != nil {
		t.Fatalf("CastPort: %v", err)
	}
	if outcome != "target gone" {
		t.Fatalf("the cast's outcome is %q, want target gone", outcome)
	}
	if state := s.ownSpellState().CastState().Cast.State; state != "idle" {
		t.Fatalf("the cast state reads %q after the run cancelled it, want idle", state)
	}
}

// TestCastPortDoesNotRepeatTheCancelOfATargetTheRunAlreadyDropped: the first cast ends when its target dies, and the
// next attempt at that same unit is refused before any packet — no second CMSG_CAST_SPELL and no second cancel.
func TestCastPortDoesNotRepeatTheCancelOfATargetTheRunAlreadyDropped(t *testing.T) {
	f, s := portSession(t, 550)
	f.castSpell = 550
	f.castStartTime = 2000
	f.castGoDelay = time.Hour
	var once sync.Once
	f.beforeWait = func(time.Time) {
		if f.fight.castStarted {
			once.Do(f.killTarget)
		}
	}
	if outcome, err := s.CastPort(context.Background(), 550, f.target); err != nil || outcome != "target gone" {
		t.Fatalf("first cast: outcome %q, error %v", outcome, err)
	}
	casts, cancels := f.countCore(wire.CMSGCastSpell), f.countCore(wire.CMSGCancelCast)
	if _, err := s.CastPort(context.Background(), 550, f.target); !errors.Is(err, ErrTargetGone) {
		t.Fatalf("the second attempt answered %v, want the target gone", err)
	}
	if got := f.countCore(wire.CMSGCastSpell); got != casts {
		t.Fatalf("%d cast request(s) after the first, want none", got-casts)
	}
	if got := f.countCore(wire.CMSGCancelCast); got != cancels {
		t.Fatalf("%d cancel(s) after the first, want none", got-cancels)
	}
}

// TestCastPortPacesTheTurnOfACastTargetThatCircles: a mob that circles the caster is off the front arc on every 100 ms
// pass. The run turns to it while the cast runs, but at most once per faceInFlightEvery — a turn per pass is not what
// a client sends — and the cast still lands.
func TestCastPortPacesTheTurnOfACastTargetThatCircles(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castStartTime = 2000
	f.castGoDelay = 1500 * time.Millisecond
	passes := 0
	f.beforeWait = func(time.Time) {
		if !f.fight.castStarted {
			return
		}
		passes++
		y := float32(1994) // south-east of the caster, then north-east: a different arc each pass
		if passes%2 == 0 {
			y = 2006
		}
		u, err := objects.ParseUpdateObject(patchFloats(t, f.targetCreate, 2000, y))
		if err != nil {
			t.Fatalf("the circling target's create: %v", err)
		}
		f.world.Apply(u, f.now)
	}
	outcome, err := s.CastPort(context.Background(), 116, f.target)
	if err != nil || outcome != "success" {
		t.Fatalf("the cast answered %q, %v; want success", outcome, err)
	}
	turns := f.countCore(wire.CMSGMoveSetFacing)
	if passes < 10 {
		t.Fatalf("the fake delivered %d passes, want at least 10", passes)
	}
	if max := passes/3 + 2; turns > max {
		t.Fatalf("%d turns in %d passes, want at most %d (one per %v)", turns, passes, max, faceInFlightEvery)
	}
	if turns < 2 {
		t.Fatalf("%d turn(s) in %d passes: the run never turned to the circling target", turns, passes)
	}
}

// TestCastPortTurnsBackToACastTargetThatMovesBehind: the core judges the bearing when the spell resolves, so a mob
// that walks around a standing caster answers "unit not in front" after the whole cast (the live #353 row: a
// two-second Frostbolt while three mobs circled the mage 2 to 4 yd away). The cast's wait turns the player back the
// moment the bearing leaves the front arc, without ending the cast.
func TestCastPortTurnsBackToACastTargetThatMovesBehind(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castStartTime = 1500
	f.castGoDelay = 700 * time.Millisecond
	moved := false
	f.beforeWait = func(time.Time) {
		if !f.fight.castStarted || moved {
			return
		}
		moved = true
		// Six yards south of the caster: the bearing turns from east (the mover's own facing) to south-east.
		payload := patchFloats(t, f.targetCreate, 2000, 1994)
		u, err := objects.ParseUpdateObject(payload)
		if err != nil {
			t.Fatalf("the moved target's create: %v", err)
		}
		f.world.Apply(u, f.now)
	}
	outcome, err := s.CastPort(context.Background(), 116, f.target)
	if err != nil {
		t.Fatalf("CastPort: %v", err)
	}
	if outcome != "success" {
		t.Fatalf("the cast's outcome is %q, want success (the target only moved)", outcome)
	}
	if n := f.countCore(wire.CMSGMoveSetFacing); n != 1 {
		t.Fatalf("%d facing packet(s) while the target circled, want 1", n)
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

// TestCastPortUsesTheSpellDataForTheTargetBlock pins the classification the spell's own implicit targets give:
// the core's reference type decides between a unit, a destination point and no target (SpellInfo.cpp:279-420).
func TestCastPortUsesTheSpellDataForTheTargetBlock(t *testing.T) {
	f, s := portSession(t, 116, 200, 300, 600, 700, 800, 900)
	self := s.selfOrMover()
	frostbolt, _ := s.spellTable().Lookup(116) // target 6: TARGET_UNIT_TARGET_ENEMY
	if got, err := s.castPortTarget(frostbolt, wire.EmptyGUID); err != nil || got.Flags != 0 {
		t.Fatalf("a unit spell with no target: %+v %v", got, err)
	}
	if got, err := s.castPortTarget(frostbolt, self); err != nil || got.Flags != combat.TargetFlagUnit || got.Unit != self {
		t.Fatalf("a unit spell at the player: %+v %v", got, err)
	}
	ground, _ := s.spellTable().Lookup(300) // target 87: TARGET_DEST_DEST
	if got, err := s.castPortTarget(ground, wire.EmptyGUID); err != nil || got.Flags != combat.TargetFlagDest || got.Dst == nil {
		t.Fatalf("a destination spell: %+v %v", got, err)
	}
	bomb, _ := s.spellTable().Lookup(600) // target 53: TARGET_DEST_TARGET_ENEMY, a TARGET reference
	if got, err := s.castPortTarget(bomb, f.target); err != nil || got.Flags != combat.TargetFlagUnit || got.Unit != f.target || got.Dst != nil {
		t.Fatalf("a target-53 spell: %+v %v", got, err)
	}
	casterDest, _ := s.spellTable().Lookup(700) // target 47: TARGET_DEST_CASTER_FRONT, a CASTER reference
	if got, err := s.castPortTarget(casterDest, f.target); err != nil || got.Flags != 0 || got.Dst != nil {
		t.Fatalf("a caster destination spell: %+v %v", got, err)
	}
	source, _ := s.spellTable().Lookup(800) // target 22: TARGET_SRC_CASTER, a SRC reference
	if got, err := s.castPortTarget(source, f.target); err != nil || got.Flags != 0 || got.Dst != nil {
		t.Fatalf("a source spell: %+v %v", got, err)
	}
	trap, _ := s.spellTable().Lookup(900) // target 23: TARGET_GAMEOBJECT_TARGET
	if _, err := s.castPortTarget(trap, f.target); err == nil || !strings.Contains(err.Error(), "game object") {
		t.Fatalf("a game-object spell: %v", err)
	}
}

// TestCastPortTargetSpellSendsTheUnit: a target-referenced destination (53, TARGET_DEST_TARGET_ENEMY) puts the unit
// in the block and no point: the server resolves the destination from the unit it was given.
func TestCastPortTargetSpellSendsTheUnit(t *testing.T) {
	f, s := portSession(t, 600)
	f.castSpell = 600
	outcome, err := s.CastPort(context.Background(), 600, f.target)
	if err != nil || outcome != "success" {
		t.Fatalf("CastPort of a target-53 spell: %q %v", outcome, err)
	}
	if f.lastCastTarget.Flags != combat.TargetFlagUnit || f.lastCastTarget.Unit != f.target || f.lastCastTarget.Dst != nil {
		t.Fatalf("a target-53 cast sent %#x/%v/%v", f.lastCastTarget.Flags, f.lastCastTarget.Unit, f.lastCastTarget.Dst)
	}
}

// TestCastPortCasterDestSpellSendsNoPoint: a destination the caster provides (47, TARGET_DEST_CASTER_FRONT) is the
// server's own to place; the client sends no point and no unit, even when the brain names a target.
func TestCastPortCasterDestSpellSendsNoPoint(t *testing.T) {
	f, s := portSession(t, 700)
	f.castSpell = 700
	outcome, err := s.CastPort(context.Background(), 700, f.target)
	if err != nil || outcome != "success" {
		t.Fatalf("CastPort of a caster-destination spell: %q %v", outcome, err)
	}
	if f.lastCastTarget.Flags != 0 || !f.lastCastTarget.Unit.IsZero() || f.lastCastTarget.Dst != nil {
		t.Fatalf("a caster-destination cast sent %#x/%v/%v", f.lastCastTarget.Flags, f.lastCastTarget.Unit, f.lastCastTarget.Dst)
	}
}

// TestCastPortRefusesAGameObjectSpell: the brain holds no game-object GUID, so the port refuses instead of
// sending a unit or a point the server would misread.
func TestCastPortRefusesAGameObjectSpell(t *testing.T) {
	f, s := portSession(t, 900)
	if _, err := s.CastPort(context.Background(), 900, f.target); err == nil {
		t.Fatal("a game-object spell was sent")
	}
	if f.castSeen {
		t.Fatal("a refused game-object spell sent CMSG_CAST_SPELL")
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

// TestCastPortBundledResurrectionNamesTheCorpse: Resurrection and Redemption carry effect 329 with no implicit
// target, so the classification alone names nothing; the core's own mask for that effect is the allied corpse,
// and the block must carry the dead player's GUID.
func TestCastPortBundledResurrectionNamesTheCorpse(t *testing.T) {
	f, s := portSession(t, 950)
	f.castSpell = 950
	f.killTarget()
	outcome, err := s.CastPort(context.Background(), 950, f.target)
	if err != nil || outcome != "success" {
		t.Fatalf("CastPort of a bundled resurrection: %q %v", outcome, err)
	}
	if f.lastCastTarget.Flags != combat.TargetFlagCorpseAlly || f.lastCastTarget.Unit != f.target {
		t.Fatalf("a bundled resurrection sent %#x/%v, want the corpse %v", f.lastCastTarget.Flags, f.lastCastTarget.Unit, f.target)
	}
}
