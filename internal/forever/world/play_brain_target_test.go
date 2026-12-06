package world

// The player run's brain target safety (#353, review of round 3): the run's own kill order is the brain's fight,
// but only when that unit can be a fight. A friendly player, a neutral critter, an escort NPC and a hostile the
// party has not engaged are never forced into one, and the brain opens no attack before the tank has pulled.
// The refusal arm pins the cast port's own loop guard through the brain's ticks.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/brain"
	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/party"
	"github.com/pjerra/forever-agent/internal/forever/tables"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/foreverspells"
	neutral "github.com/pjerra/forever-agent/internal/world"
)

// The faction templates the target-safety tests prime: the character's own group is 1, a mob's enemy group names
// it, and the friendly, neutral and escort templates do not. Priming the session's record cache keeps every
// reaction lookup off the wire, so the tests never wait on a DB reply.
const (
	brainSelfFaction     int32 = 1
	brainMobFaction      int32 = 2
	brainFriendlyFaction int32 = 3
	brainNeutralFaction  int32 = 4
	brainEscortFaction   int32 = 5
)

// primeFaction caches one FactionTemplate record in the shape ParseFactionTemplate reads.
func primeFaction(t *testing.T, s *session, id int32, faction uint16, factionGroup, friendGroup, enemyGroup uint8) {
	t.Helper()
	b := wire.NewWriter()
	b.WriteU16(faction)
	b.WriteI32(0)
	b.WriteU8(factionGroup)
	b.WriteU8(friendGroup)
	b.WriteU8(enemyGroup)
	for range tables.MaxFactionRelations {
		b.WriteU16(0) // Enemies
	}
	for range tables.MaxFactionRelations {
		b.WriteU16(0) // Friend
	}
	s.dbCache().Put(tables.TableFactionTemplate, uint32(id), true, b.Bytes())
}

// brainUnitSpec is one unit of the test's world, in the fields the brain's reads use.
type brainUnitSpec struct {
	guid      wire.GUID
	typ       uint8
	x, y, z   float32
	entry     int32
	faction   int32
	npcFlags  uint32
	target    wire.GUID
	inCombat  bool
	class     uint8
	level     int32
	health    int64
	maxHealth int64
}

// addBrainUnit puts one unit in the model through a real create block, then its values as the server would send
// them: the reaction, the combat flag, the target and the class.
func addBrainUnit(t *testing.T, s *session, u brainUnitSpec) {
	t.Helper()
	update, err := objects.ParseUpdateObject(fakeUnitCreateBlock(fakePackedGUID(u.guid), 6, u.x, u.y, u.z, 7,
		u.entry, u.health, u.maxHealth, u.level, u.npcFlags))
	if err != nil {
		t.Fatalf("the unit's create block: %v", err)
	}
	for i := range update.Blocks {
		b := &update.Blocks[i]
		b.ObjectType, b.Info.Type = u.typ, u.typ
		b.Info.FactionTemplate = u.faction
		b.Info.NpcFlags = u.npcFlags
		b.Info.Target = u.target
		b.Info.Class = u.class
		b.Info.Level = u.level
		if u.inCombat {
			b.Info.Flags |= 0x00080000 // UNIT_FLAG_IN_COMBAT
		}
	}
	s.world.Apply(update, s.Now())
}

// targetCast is one cast the brain sent through the run's port: the spell and the unit target it named.
type targetCast struct {
	spell  uint32
	target wire.GUID
}

// UnitData retail bits of the values a test changes (objects/values.go readUnitUpdate: class 31, health 38,
// max health 39, level 40, faction template 47, unit flags 48).
const (
	brainBitClass     = 31
	brainBitHealth    = 38
	brainBitLevel     = 40
	brainBitFaction   = 47
	brainBitUnitFlags = 48
)

// sendBrainUnitField applies one UnitData field the way the server does: a values update through the session's own
// handler. World.Object hands out a copy, so a test that kills a unit, marks it unattackable or changes its faction
// must send the change; writing through the copy never reaches the model the brain reads.
func sendBrainUnitField(t *testing.T, s *session, guid wire.GUID, retailBit int, write func(*wire.Buffer)) {
	t.Helper()
	dispatchSpellPacket(t, s, wire.SMSGUpdateObject, buildUnitValuesUpdate(guid, unitValuesBody(retailBit, write)))
}

// newBrainTargetSession is the player run's session with the faction answers primed and the character a level-16
// mage. The run's own mob keeps the live shape (no faction template, no combat flag) so only the run's kill order
// can name it a fight.
func newBrainTargetSession(t *testing.T) (*fightWorld, *session) {
	t.Helper()
	f, s := portSession(t, 116) // Frostbolt
	f.castSpell = 116
	s.nowFn = f.Now
	sendBrainUnitField(t, s, s.self, brainBitClass, func(b *wire.Buffer) { b.WriteU8(brain.ClassMage) })
	sendBrainUnitField(t, s, s.self, brainBitLevel, func(b *wire.Buffer) { b.WriteI32(16) })
	sendBrainUnitField(t, s, s.self, brainBitFaction, func(b *wire.Buffer) { b.WriteI32(brainSelfFaction) })
	primeFaction(t, s, brainSelfFaction, 100, 1, 0, 0)
	primeFaction(t, s, brainMobFaction, 200, 2, 0, 1) // hostile: its enemy group names the character's group
	primeFaction(t, s, brainFriendlyFaction, 300, 1, 1, 0)
	primeFaction(t, s, brainNeutralFaction, 400, 0, 0, 0)
	primeFaction(t, s, brainEscortFaction, 300, 1, 1, 0)
	sendBrainUnitField(t, s, f.target, brainBitFaction, func(b *wire.Buffer) { b.WriteI32(0) })
	if o, ok := s.world.Object(f.target); ok && o.Info.Flags&0x00080000 != 0 {
		flags := o.Info.Flags &^ 0x00080000 // UNIT_FLAG_IN_COMBAT
		sendBrainUnitField(t, s, f.target, brainBitUnitFlags, func(b *wire.Buffer) { b.WriteU32(flags) })
	}
	return f, s
}

// leadPartyWithTank records a party whose only member is a tank that has not engaged anything yet.
func leadPartyWithTank(s *session, tank wire.GUID) {
	s.party = party.NewState()
	s.party.RosterValid = true
	s.party.InParty = true
	s.party.SelfGUID = s.self
	s.party.Members = map[wire.GUID]*party.Member{
		tank: {GUID: tank, Name: "Tankard", Connected: true, Full: true, Health: 900, MaxHealth: 900, Class: 1},
	}
	s.party.Order = []wire.GUID{tank}
}

// brainRow finds one unit's row in the brain's model.
func brainRow(g *playBrainGame, guid wire.GUID) (neutral.Unit, bool) {
	id := g.guids.brain(guid)
	for _, u := range g.Units() {
		if u.GUID == id {
			return u, true
		}
	}
	return neutral.Unit{}, false
}

// TestPlayBrainUnitsMarkOnlyTheRunsMob: the run's own kill order is the one unit forced into the fight. Every
// other unit keeps the reaction the server's own data gives it: a friendly player, a neutral critter and an
// escort NPC stay out, and a hostile the party has not engaged stays out of combat (hostile, but no fight).
// This is the test that fails if Units marks every unit hostile.
func TestPlayBrainUnitsMarkOnlyTheRunsMob(t *testing.T) {
	f, s := newBrainTargetSession(t)
	friendly := unitGUID(501)
	critter := unitGUID(502)
	escort := unitGUID(503)
	loose := unitGUID(504)
	addBrainUnit(t, s, brainUnitSpec{guid: friendly, typ: objects.TypePlayer, x: 1003, y: 2000, z: 50,
		entry: 6, faction: brainFriendlyFaction, class: brain.ClassWarrior, level: 16, health: 900, maxHealth: 900})
	addBrainUnit(t, s, brainUnitSpec{guid: critter, typ: objects.TypeUnit, x: 1004, y: 2000, z: 50,
		entry: 6, faction: brainNeutralFaction, level: 1, health: 1, maxHealth: 1})
	addBrainUnit(t, s, brainUnitSpec{guid: escort, typ: objects.TypeUnit, x: 1005, y: 2000, z: 50,
		entry: 6, faction: brainEscortFaction, npcFlags: 2, level: 16, health: 500, maxHealth: 500})
	addBrainUnit(t, s, brainUnitSpec{guid: loose, typ: objects.TypeUnit, x: 1006, y: 2000, z: 50,
		entry: 6, faction: brainMobFaction, level: 16, health: 500, maxHealth: 500})

	p := newPlayPlayer(context.Background(), s)
	p.target, p.attacking = f.target, true // the driver's skull, as the fight loop sets it
	g := newPlayBrainGame(p)

	for _, tc := range []struct {
		name    string
		guid    wire.GUID
		hostile bool
		combat  bool
	}{
		{name: "the run's mob", guid: f.target, hostile: true, combat: true},
		{name: "a friendly player", guid: friendly},
		{name: "a neutral critter", guid: critter},
		{name: "an escort NPC", guid: escort},
		{name: "a hostile the party has not engaged", guid: loose, hostile: true},
	} {
		row, ok := brainRow(g, tc.guid)
		if !ok {
			t.Fatalf("%s has no row in the brain's units", tc.name)
		}
		if row.Hostile != tc.hostile || row.InCombat != tc.combat {
			t.Errorf("%s: hostile=%v in_combat=%v, want hostile=%v in_combat=%v (row %+v)",
				tc.name, row.Hostile, row.InCombat, tc.hostile, tc.combat, row)
		}
	}
}

// TestPlayBrainNeverAttacksAFriendlyNeutralOrEscortSkull: should the driver's kill order ever name a unit that
// cannot be a fight, the brain must not attack it. The run's skull is the only evidence Units used to have, so
// these cases are the unsafe marking itself.
func TestPlayBrainNeverAttacksAFriendlyNeutralOrEscortSkull(t *testing.T) {
	for _, tc := range []struct {
		name     string
		typ      uint8
		faction  int32
		npcFlags uint32
		class    uint8
	}{
		{name: "a friendly player", typ: objects.TypePlayer, faction: brainFriendlyFaction, class: brain.ClassWarrior},
		{name: "a neutral critter", typ: objects.TypeUnit, faction: brainNeutralFaction},
		{name: "an escort NPC", typ: objects.TypeUnit, faction: brainEscortFaction, npcFlags: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s := newBrainTargetSession(t)
			guid := unitGUID(511)
			addBrainUnit(t, s, brainUnitSpec{guid: guid, typ: tc.typ, x: 1004, y: 2000, z: 50, entry: 6,
				faction: tc.faction, npcFlags: tc.npcFlags, class: tc.class, level: 16, health: 500, maxHealth: 500})
			p := newPlayPlayer(context.Background(), s)
			if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
				t.Fatalf("useBrain: %v", err)
			}
			var casts []targetCast
			p.castPort = func(_ context.Context, spell uint32, target wire.GUID) (string, error) {
				casts = append(casts, targetCast{spell: spell, target: target})
				return "success", nil
			}
			p.target, p.attacking = guid, true // the driver's skull on a unit that is not a fight
			for range 3 {
				f.now = f.now.Add(time.Second)
				p.tickBrain(context.Background(), true)
			}
			for _, c := range casts {
				if c.spell == 116 {
					t.Fatalf("the brain cast Frostbolt at %s, a %s: events %s", c.target, tc.name, brainEventKinds(s))
				}
			}
		})
	}
}

// TestPlayBrainDoesNotOpenAFightBeforeTheTankEngages: the leader is not the tank. The pack is hostile but has not
// turned on the party yet and the leader has only selected one of its units; the brain's rest tick must not open
// the fight, and a hostile the party has not engaged is not a target.
func TestPlayBrainDoesNotOpenAFightBeforeTheTankEngages(t *testing.T) {
	f, s := newBrainTargetSession(t)
	tank := unitGUID(521)
	mob := unitGUID(522)
	leadPartyWithTank(s, tank)
	addBrainUnit(t, s, brainUnitSpec{guid: tank, typ: objects.TypeUnit, x: 1002, y: 2000, z: 50, entry: 6,
		faction: brainFriendlyFaction, class: 1, level: 16, health: 900, maxHealth: 900})
	addBrainUnit(t, s, brainUnitSpec{guid: mob, typ: objects.TypeUnit, x: 1004, y: 2000, z: 50, entry: 6,
		faction: brainMobFaction, level: 16, health: 500, maxHealth: 500})
	s.serveRT.target = mob // the leader's selection, not a skull

	p := newPlayPlayer(context.Background(), s)
	if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
		t.Fatalf("useBrain: %v", err)
	}
	var casts []targetCast
	p.castPort = func(_ context.Context, spell uint32, target wire.GUID) (string, error) {
		casts = append(casts, targetCast{spell: spell, target: target})
		return "success", nil
	}
	for range 5 {
		f.now = f.now.Add(time.Second)
		p.tickBrain(context.Background(), false)
	}
	for _, c := range casts {
		if c.spell == 116 {
			t.Fatalf("the brain opened the fight before the tank pulled: Frostbolt at %s (events: %s)",
				c.target, brainEventKinds(s))
		}
	}
}

// TestPlayBrainAttacksTheMobTheTankIsFighting: once the fight is on, the hostile the tank holds is a target. Its
// template is unknown and no combat flag has reached the run (the live ForeverCore shape), so only the run's own
// kill order can name it the fight.
func TestPlayBrainAttacksTheMobTheTankIsFighting(t *testing.T) {
	f, s := newBrainTargetSession(t)
	tank := unitGUID(531)
	leadPartyWithTank(s, tank)
	addBrainUnit(t, s, brainUnitSpec{guid: tank, typ: objects.TypeUnit, x: 1002, y: 2000, z: 50, entry: 6,
		faction: brainFriendlyFaction, target: f.target, class: 1, level: 16, health: 900, maxHealth: 900})

	p := newPlayPlayer(context.Background(), s)
	if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
		t.Fatalf("useBrain: %v", err)
	}
	if err := p.Attack(f.target); err != nil {
		t.Fatalf("Attack: %v", err)
	}
	for i := 0; i < 4 && !f.castSeen; i++ {
		f.now = f.now.Add(time.Second)
		if err := p.FightTick(context.Background(), f.target); err != nil {
			t.Fatalf("FightTick %d: %v", i, err)
		}
	}
	if !f.castSeen || f.castSpellID != 116 || f.lastCastTarget.Unit != f.target {
		t.Fatalf("the brain cast %v (spell %d at %s), want Frostbolt 116 at the tank's mob %s (events: %s)",
			f.castSeen, f.castSpellID, f.lastCastTarget.Unit, f.target, brainEventKinds(s))
	}
}

// TestPlayBrainDoesNotLoopARefusedCast: a cast the server refuses (out of range, no line of sight) is not retried
// past the cast port's own loop guard, however many fight ticks run. The first attempt is the tick's, the sixth
// is held.
func TestPlayBrainDoesNotLoopARefusedCast(t *testing.T) {
	f, s := newBrainTargetSession(t)
	p := newPlayPlayer(context.Background(), s)
	if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
		t.Fatalf("useBrain: %v", err)
	}
	if err := p.Attack(f.target); err != nil {
		t.Fatalf("Attack: %v", err)
	}
	calls := map[uint32]int{}
	p.castPort = func(context.Context, uint32, wire.GUID) (string, error) {
		calls[116]++
		return "out_of_range", nil
	}
	for i := 0; i < 20; i++ {
		f.now = f.now.Add(time.Second)
		if err := p.FightTick(context.Background(), f.target); err != nil {
			t.Fatalf("FightTick %d: %v", i, err)
		}
	}
	if calls[116] == 0 {
		t.Fatal("the brain never tried the cast, so the guard was not exercised")
	}
	if calls[116] > playCastRefusalLimit {
		t.Fatalf("%d refused casts of spell 116, want at most the port's %d", calls[116], playCastRefusalLimit)
	}
}

// TestPlayBrainAttacksPartyAttackerAfterSkullDies verifies that when the run's skull dies and FightTick runs
// before nextSkull picks another skull, StopAttack clears the stale target and the brain keeps attacking a
// hostile mob fighting a party member.
func TestPlayBrainAttacksPartyAttackerAfterSkullDies(t *testing.T) {
	testPlayBrainAttacksPartyAttackerAfterSkullDies(t, brainMobFaction, true)
}

// TestPlayBrainAttacksUnknownFactionPartyAttackerAfterSkullDies is the live ForeverCore twin: faction data is
// missing (faction 0 or an unprimed template), so only the in-combat party-targeting mob passes mayBeTheFight.
func TestPlayBrainAttacksUnknownFactionPartyAttackerAfterSkullDies(t *testing.T) {
	t.Run("faction 0", func(t *testing.T) {
		testPlayBrainAttacksPartyAttackerAfterSkullDies(t, 0, true)
	})
	t.Run("unprimed faction template", func(t *testing.T) {
		testPlayBrainAttacksPartyAttackerAfterSkullDies(t, 999999, false)
	})
}

func testPlayBrainAttacksPartyAttackerAfterSkullDies(t *testing.T, mobFaction int32, primeSelf bool) {
	t.Helper()
	f, s := newBrainTargetSession(t)
	if !primeSelf {
		// The self faction goes through a values update: World.Object hands out a copy, so a write to selfObject
		// would leave the model primed and the subtest would not run unprimed at all.
		sendBrainUnitField(t, s, s.self, brainBitFaction, func(b *wire.Buffer) { b.WriteI32(0) })
		if mobFaction != 0 {
			s.dbCache().Put(tables.TableFactionTemplate, uint32(mobFaction), false, nil)
		}
	}
	healer := unitGUID(541)
	mob2 := unitGUID(542)
	friendlyCombat := unitGUID(543)
	idleUnknown := unitGUID(544)
	s.party = party.NewState()
	s.party.RosterValid = true
	s.party.InParty = true
	s.party.SelfGUID = s.self
	s.party.Members = map[wire.GUID]*party.Member{
		healer: {GUID: healer, Name: "Hilda", Connected: true, Full: true, Health: 700, MaxHealth: 700, Class: brain.ClassPriest},
	}
	s.party.Order = []wire.GUID{healer}
	addBrainUnit(t, s, brainUnitSpec{guid: healer, typ: objects.TypeUnit, x: 1003, y: 2000, z: 50, entry: 6,
		faction: brainFriendlyFaction, class: brain.ClassPriest, level: 16, health: 700, maxHealth: 700})
	addBrainUnit(t, s, brainUnitSpec{guid: mob2, typ: objects.TypeUnit, x: 1015, y: 2000, z: 50, entry: 6,
		faction: mobFaction, target: healer, inCombat: true, level: 16, health: 500, maxHealth: 500})
	addBrainUnit(t, s, brainUnitSpec{guid: idleUnknown, typ: objects.TypeUnit, x: 1012, y: 2000, z: 50, entry: 6,
		faction: mobFaction, target: healer, inCombat: false, level: 16, health: 500, maxHealth: 500})
	if primeSelf {
		// Known-friendly unit in combat targeting a party member must never be marked hostile.
		addBrainUnit(t, s, brainUnitSpec{guid: friendlyCombat, typ: objects.TypeUnit, x: 1010, y: 2000, z: 50, entry: 6,
			faction: brainFriendlyFaction, target: healer, inCombat: true, level: 16, health: 500, maxHealth: 500})
	}

	p := newPlayPlayer(context.Background(), s)
	if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
		t.Fatalf("useBrain: %v", err)
	}
	var casts []targetCast
	p.castPort = func(_ context.Context, spell uint32, target wire.GUID) (string, error) {
		casts = append(casts, targetCast{spell: spell, target: target})
		return "success", nil
	}
	if err := p.Attack(f.target); err != nil {
		t.Fatalf("Attack: %v", err)
	}
	// Advance past the 2 s opening delay on the first skull, then kill that skull.
	for range 3 {
		f.now = f.now.Add(time.Second)
		if err := p.FightTick(context.Background(), f.target); err != nil {
			t.Fatalf("FightTick: %v", err)
		}
	}
	// The server's death is a values update with health 0 (applyDeathLocked derives the dead flag from it); a write
	// through Object()'s copy would never reach the model the brain reads.
	sendBrainUnitField(t, s, f.target, brainBitHealth, func(b *wire.Buffer) { b.WriteU64(0) })
	g := newPlayBrainGame(p)
	// An out-of-combat mob never becomes the fight. With the faction data missing it must not even be marked
	// hostile; with the primed hostile template it is hostile by the server's own data and still out of combat.
	wantIdleHostile := primeSelf && mobFaction != 0
	if row, ok := brainRow(g, idleUnknown); !ok || row.Hostile != wantIdleHostile || row.InCombat {
		t.Fatalf("out-of-combat mob: ok=%v hostile=%v (want %v) in_combat=%v row=%+v",
			ok, row.Hostile, wantIdleHostile, row.InCombat, row)
	}
	if primeSelf {
		if row, ok := brainRow(g, friendlyCombat); !ok || row.Hostile {
			t.Fatalf("known-friendly unit marked hostile: ok=%v row=%+v", ok, row)
		}
	}
	casts = nil
	f.now = f.now.Add(2 * time.Second)
	if err := p.FightTick(context.Background(), f.target); err != nil {
		t.Fatalf("FightTick after skull died: %v", err)
	}
	gotMob2 := false
	for _, c := range casts {
		if c.spell == 116 && c.target == mob2 {
			gotMob2 = true
		}
		if c.target == f.target {
			t.Fatalf("cast at dead skull %s: %+v", f.target, casts)
		}
		if c.target == idleUnknown {
			t.Fatalf("cast at the out-of-combat known-hostile mob %s: %+v", idleUnknown, casts)
		}
	}
	if !gotMob2 {
		t.Fatalf("brain did not attack mob2 on healer after skull died: casts=%+v events=%s", casts, brainEventKinds(s))
	}
}

// TestPlayBrainFightTickRechecksTargetAfterCast verifies that when the run's target dies or becomes unattackable
// while the brain's inline cast waits, FightTick stops attacking instead of chasing or swinging at it.
func TestPlayBrainFightTickRechecksTargetAfterCast(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, f *fightWorld, s *session)
	}{
		{
			name: "target dies during cast",
			mutate: func(t *testing.T, f *fightWorld, s *session) {
				sendBrainUnitField(t, s, f.target, brainBitHealth, func(b *wire.Buffer) { b.WriteU64(0) })
			},
		},
		{
			name: "target becomes nonattackable during cast",
			mutate: func(t *testing.T, f *fightWorld, s *session) {
				var flags uint32 = unitFlagNonAttackable
				if o, ok := s.world.Object(f.target); ok {
					flags |= o.Info.Flags
				}
				sendBrainUnitField(t, s, f.target, brainBitUnitFlags, func(b *wire.Buffer) { b.WriteU32(flags) })
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s := newBrainTargetSession(t)
			p := newPlayPlayer(context.Background(), s)
			if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
				t.Fatalf("useBrain: %v", err)
			}
			if err := p.Attack(f.target); err != nil {
				t.Fatalf("Attack: %v", err)
			}
			// The opening delay counts from the tick that first sees the fight, as it does live (one tick per fight
			// tick): start the brain's clock without a fight tick, whose walk would send the swing first.
			p.tickBrain(context.Background(), true)
			// Advance past the opening delay so the next FightTick casts Frostbolt.
			f.now = f.now.Add(3 * time.Second)
			p.castPort = func(_ context.Context, spell uint32, target wire.GUID) (string, error) {
				tc.mutate(t, f, s)
				return "success", nil
			}
			if err := p.FightTick(context.Background(), f.target); err != nil {
				t.Fatalf("FightTick: %v", err)
			}
			if got := f.countCore(wire.CMSGAttackSwing); got != 0 {
				t.Fatalf("sent %d CMSG_ATTACK_SWING after %s, want 0", got, tc.name)
			}
			if !p.target.IsZero() {
				t.Fatalf("FightTick kept stale target %s after %s", p.target, tc.name)
			}
		})
	}
}

// TestPlayBrainFrostNovaSkipsUnknownFactionCCAdd verifies that a nearby Polymorphed add with unknown faction
// reaction (faction 0, no target) still vetoes Frost Nova when the skull itself is within 10 yd.
func TestPlayBrainFrostNovaSkipsUnknownFactionCCAdd(t *testing.T) {
	const novaSpells = `# forever-spells v2 source=TEST-SCHEMA
id	name	class	skill_line	rank	level	recovery_ms	category_recovery_ms	category	gcd_ms	gcd_category	mechanic	dispel	attr0	school_mask	attr1	attr2	cast_ms	duration_ms	range_min	range_max	range_min_friend	range_max_friend	power	cost	cost_pct	prevention	interrupt_flags	channel_interrupt_flags	effects
116	Frostbolt	mage	6	1	4	0	0	0	1500	133	0	1	0	16	0	0	1500	0	0	30	0	30	0	20	0	0	0	0	2:0:19:6:0
118	Polymorph	mage	6	1	8	0	0	0	1500	133	17	1	0	64	0	0	1500	0	0	30	0	30	0	60	0	0	0	0	6:0:0:1:0
122	Frost Nova	mage	6	1	10	25000	0	0	1500	133	0	0	0	16	0	0	0	8000	0	10	0	0	0	55	0	0	0	0	2:0:19:1:0
`
	const novaNames = `# forever-spell-names v1 source=TEST-SCHEMA
id	name
116	Frostbolt
118	Polymorph
122	Frost Nova
`
	tab, err := foreverspells.Parse(strings.NewReader(novaSpells), strings.NewReader(novaNames))
	if err != nil {
		t.Fatalf("spell table: %v", err)
	}
	run := func(t *testing.T, withSheep bool) []targetCast {
		t.Helper()
		f, s := newBrainTargetSession(t)
		s.opts.spellTable = tab
		s.spellData = nil
		s.ownSpell = nil
		s.spellbook().add(122)
		s.syncKnown()
		// The mage pulled the skull: the server's own target value puts the mob on the leader, which is what lets an
		// area cast reach a mob no tank holds (combat_dps' aoe_pulls_loose_mob) with no tank in the party.
		dispatchSpellPacket(t, s, wire.SMSGUpdateObject, buildTargetValues(f.target, s.self))
		if withSheep {
			sheep := unitGUID(551)
			addBrainUnit(t, s, brainUnitSpec{guid: sheep, typ: objects.TypeUnit, x: 1004, y: 2001, z: 50,
				entry: 6, faction: 0, inCombat: true, level: 16, health: 500, maxHealth: 500})
			dispatchSpellPacket(t, s, wire.SMSGAuraUpdate, buildAuraUpdate(sheep, 1, 118))
		}
		p := newPlayPlayer(context.Background(), s)
		if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
			t.Fatalf("useBrain: %v", err)
		}
		var casts []targetCast
		p.castPort = func(_ context.Context, spell uint32, target wire.GUID) (string, error) {
			casts = append(casts, targetCast{spell: spell, target: target})
			return "success", nil
		}
		if err := p.Attack(f.target); err != nil {
			t.Fatalf("Attack: %v", err)
		}
		for range 4 {
			f.now = f.now.Add(time.Second)
			if err := p.FightTick(context.Background(), f.target); err != nil {
				t.Fatalf("FightTick: %v", err)
			}
		}
		return casts
	}
	t.Run("without CC casts Frost Nova", func(t *testing.T) {
		casts := run(t, false)
		for _, c := range casts {
			if c.spell == 122 {
				return
			}
		}
		t.Fatalf("expected Frost Nova without CC nearby, got casts=%+v", casts)
	})
	t.Run("with unknown-faction Polymorphed add skips Frost Nova", func(t *testing.T) {
		casts := run(t, true)
		for _, c := range casts {
			if c.spell == 122 {
				t.Fatalf("Frost Nova fired near unknown-faction Polymorphed add: casts=%+v", casts)
			}
		}
		if len(casts) == 0 || casts[0].spell != 116 {
			t.Fatalf("expected Frostbolt at skull when Nova is vetoed, got casts=%+v", casts)
		}
	})
	t.Run("spell_id rotation Frost Nova also skips unknown-faction Polymorphed add", func(t *testing.T) {
		const idRot = `{"version": 1, "name": "fa353_id_nova", "class": "mage", "spec": "frost",
			"replaces": ["mage_frost"],
			"priorities": [
				{"id": "nova", "spell_id": 122, "level": 10, "target": "self", "band": "high", "threat": "aoe",
				 "when": {"mobs_in_reach_min": 1, "mobs_lacking_aura": "Frost Nova"}},
				{"id": "bolt", "spell_id": 116, "level": 4, "target": "fight"}
			]}`
		if _, err := brain.RotationNamed("fa353_id_nova"); err != nil {
			r, err := brain.ParseRotationWith([]byte(idRot), portSpellSource{tab})
			if err != nil {
				t.Fatalf("ParseRotationWith: %v", err)
			}
			if err := brain.RegisterRotation(r); err != nil {
				t.Fatalf("RegisterRotation: %v", err)
			}
		}
		run := func(t *testing.T, withSheep bool) []targetCast {
			t.Helper()
			f, s := newBrainTargetSession(t)
			s.opts.spellTable = tab
			s.spellData = nil
			s.ownSpell = nil
			s.spellbook().add(122)
			s.syncKnown()
			// The mage pulled the skull (as in the preset runs above): the damage dealer's area rule lets a cast
			// reach a mob on the leader, so only the Polymorph itself can keep the spell_id Nova out.
			dispatchSpellPacket(t, s, wire.SMSGUpdateObject, buildTargetValues(f.target, s.self))
			if withSheep {
				sheep := unitGUID(552)
				addBrainUnit(t, s, brainUnitSpec{guid: sheep, typ: objects.TypeUnit, x: 1004, y: 2001, z: 50,
					entry: 6, faction: 0, inCombat: true, level: 16, health: 500, maxHealth: 500})
				dispatchSpellPacket(t, s, wire.SMSGAuraUpdate, buildAuraUpdate(sheep, 1, 118))
			}

			p := newPlayPlayer(context.Background(), s)
			if err := p.useBrain("rot:fa353_id_nova", nil, "run-1"); err != nil {
				t.Fatalf("useBrain: %v", err)
			}
			var casts []targetCast
			p.castPort = func(_ context.Context, spell uint32, target wire.GUID) (string, error) {
				casts = append(casts, targetCast{spell: spell, target: target})
				return "success", nil
			}
			if err := p.Attack(f.target); err != nil {
				t.Fatalf("Attack: %v", err)
			}
			for range 4 {
				f.now = f.now.Add(time.Second)
				if err := p.FightTick(context.Background(), f.target); err != nil {
					t.Fatalf("FightTick: %v", err)
				}
			}
			return casts
		}
		// The control is what makes the veto the reason: without the Polymorphed add the same rotation must nova.
		control := run(t, false)
		novad := false
		for _, c := range control {
			if c.spell == 122 {
				novad = true
			}
		}
		if !novad {
			t.Fatalf("spell_id Nova did not fire on the control pull: casts=%+v", control)
		}
		casts := run(t, true)
		for _, c := range casts {
			if c.spell == 122 {
				t.Fatalf("spell_id Frost Nova fired near unknown-faction Polymorphed add: casts=%+v", casts)
			}
		}
		if len(casts) == 0 || casts[0].spell != 116 {
			t.Fatalf("expected Frostbolt at skull when spell_id Nova is vetoed, got casts=%+v", casts)
		}
	})
}

// TestPlayCastBadTargetsDoNotAccumulateAcrossTargets verifies that dead/departed targets and consecutive
// bad-target refusals across distinct targets do not trigger the 30 s spell-wide hold, while repeated
// refusals on the same live target still do.
func TestPlayCastBadTargetsDoNotAccumulateAcrossTargets(t *testing.T) {
	ctx := context.Background()
	t.Run("distinct live targets reset streak", func(t *testing.T) {
		f, s := newBrainTargetSession(t)
		p := newPlayPlayer(ctx, s)
		p.castPort = func(context.Context, uint32, wire.GUID) (string, error) {
			return "bad targets", nil
		}
		for i := range playCastRefusalLimit + 1 {
			m := unitGUID(uint64(600 + i))
			addBrainUnit(t, s, brainUnitSpec{guid: m, typ: objects.TypeUnit, x: 1005, y: 2000, z: 50,
				entry: 6, faction: brainMobFaction, inCombat: true, level: 16, health: 500, maxHealth: 500})
			if out, err := p.Cast(ctx, 116, m); err != nil || out != "bad targets" {
				t.Fatalf("cast %d on distinct target %s: out=%q err=%v", i, m, out, err)
			}
		}
		p.castPort = func(context.Context, uint32, wire.GUID) (string, error) {
			return "success", nil
		}
		if out, err := p.Cast(ctx, 116, f.target); err != nil || out != "success" {
			t.Fatalf("fresh target after distinct-target refusals: out=%q err=%v", out, err)
		}
	})

	t.Run("dead targets excluded from streak", func(t *testing.T) {
		f, s := newBrainTargetSession(t)
		p := newPlayPlayer(ctx, s)
		p.castPort = func(context.Context, uint32, wire.GUID) (string, error) {
			return "bad targets", nil
		}
		for i := range playCastRefusalLimit + 1 {
			m := unitGUID(uint64(620 + i))
			addBrainUnit(t, s, brainUnitSpec{guid: m, typ: objects.TypeUnit, x: 1005, y: 2000, z: 50,
				entry: 6, faction: brainMobFaction, inCombat: true, level: 16, health: 0, maxHealth: 500})
			if out, err := p.Cast(ctx, 116, m); err != nil || out != "bad targets" {
				t.Fatalf("cast %d on dead target: out=%q err=%v", i, out, err)
			}
		}
		if _, err := p.Cast(ctx, 116, f.target); err != nil {
			t.Fatalf("live target held after dead-target refusals: %v", err)
		}
	})

	t.Run("same live target still holds on 6th refusal", func(t *testing.T) {
		f, s := newBrainTargetSession(t)
		p := newPlayPlayer(ctx, s)
		calls := 0
		p.castPort = func(context.Context, uint32, wire.GUID) (string, error) {
			calls++
			return "bad targets", nil
		}
		for i := range playCastRefusalLimit {
			if out, err := p.Cast(ctx, 116, f.target); err != nil || out != "bad targets" {
				t.Fatalf("cast %d: out=%q err=%v", i, out, err)
			}
		}
		if _, err := p.Cast(ctx, 116, f.target); err == nil {
			t.Fatal("same live target was not held after 5 refusals")
		}
		if calls != playCastRefusalLimit {
			t.Fatalf("calls=%d, want %d", calls, playCastRefusalLimit)
		}
	})

	t.Run("alternating refused targets reach hold independently without resetting each other", func(t *testing.T) {
		f, s := newBrainTargetSession(t)
		p := newPlayPlayer(ctx, s)
		other := unitGUID(640)
		addBrainUnit(t, s, brainUnitSpec{guid: other, typ: objects.TypeUnit, x: 1005, y: 2000, z: 50,
			entry: 6, faction: brainMobFaction, inCombat: true, level: 16, health: 500, maxHealth: 500})
		p.castPort = func(context.Context, uint32, wire.GUID) (string, error) {
			return "out_of_range", nil
		}
		for i := range playCastRefusalLimit {
			if _, err := p.Cast(ctx, 116, f.target); err != nil {
				t.Fatalf("target A %d: %v", i, err)
			}
			if _, err := p.Cast(ctx, 116, other); err != nil {
				t.Fatalf("target B %d: %v", i, err)
			}
		}
		if _, err := p.Cast(ctx, 116, f.target); err == nil {
			t.Fatal("target A hold defeated by alternating with target B")
		}
		if _, err := p.Cast(ctx, 116, other); err == nil {
			t.Fatal("target B hold defeated by alternating with target A")
		}
	})

	t.Run("expired hold resets streak and intervening non-target refusal clears target streak", func(t *testing.T) {
		f, s := newBrainTargetSession(t)
		p := newPlayPlayer(ctx, s)
		reason := "out_of_range"
		p.castPort = func(context.Context, uint32, wire.GUID) (string, error) {
			return reason, nil
		}
		for range playCastRefusalLimit {
			if _, err := p.Cast(ctx, 116, f.target); err != nil {
				t.Fatalf("initial refusal: %v", err)
			}
		}
		if _, err := p.Cast(ctx, 116, f.target); err == nil {
			t.Fatal("expected hold after 5 refusals")
		}
		// Expire the 30 s hold: one failure must not immediately rearm the 30 s hold.
		f.now = f.now.Add(playCastRefusalHold + time.Second)
		if _, err := p.Cast(ctx, 116, f.target); err != nil {
			t.Fatalf("first retry after expiry: %v", err)
		}
		if _, err := p.Cast(ctx, 116, f.target); err != nil {
			t.Fatalf("single retry after expiry rearmed 30 s hold: %v", err)
		}
		// Intervening non-target refusal breaks the target streak (count was 2, now 0).
		reason = "not ready"
		if _, err := p.Cast(ctx, 116, f.target); err != nil {
			t.Fatalf("not ready refusal: %v", err)
		}
		reason = "out_of_range"
		for i := range playCastRefusalLimit {
			if _, err := p.Cast(ctx, 116, f.target); err != nil {
				t.Fatalf("post-reset refusal %d triggered early hold: %v", i, err)
			}
		}
	})
}

// TestPlayBrainTargetRefusalFallsThroughToNextMobImmediately verifies that target-specific refusals on one
// target do not hold Frostbolt on the next tick for another eligible target.
func TestPlayBrainBadTargetsRefusalFallsThroughToNextMobImmediately(t *testing.T) {
	for _, reason := range []string{"bad targets", "target not in line of sight", "target friendly", "target gone"} {
		t.Run(reason, func(t *testing.T) {
			f, s := newBrainTargetSession(t)
			healer := unitGUID(561)
			mob2 := unitGUID(562)
			s.party = party.NewState()
			s.party.RosterValid = true
			s.party.InParty = true
			s.party.SelfGUID = s.self
			s.party.Members = map[wire.GUID]*party.Member{
				healer: {GUID: healer, Name: "Hilda", Connected: true, Full: true, Health: 700, MaxHealth: 700, Class: brain.ClassPriest},
			}
			s.party.Order = []wire.GUID{healer}
			addBrainUnit(t, s, brainUnitSpec{guid: healer, typ: objects.TypeUnit, x: 1003, y: 2000, z: 50, entry: 6,
				faction: brainFriendlyFaction, class: brain.ClassPriest, level: 16, health: 700, maxHealth: 700})
			addBrainUnit(t, s, brainUnitSpec{guid: mob2, typ: objects.TypeUnit, x: 1015, y: 2000, z: 50, entry: 6,
				faction: 0, target: healer, inCombat: true, level: 16, health: 500, maxHealth: 500})

			p := newPlayPlayer(context.Background(), s)
			if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
				t.Fatalf("useBrain: %v", err)
			}
			var casts []targetCast
			p.castPort = func(_ context.Context, spell uint32, target wire.GUID) (string, error) {
				casts = append(casts, targetCast{spell: spell, target: target})
				if target == f.target {
					return reason, nil
				}
				return "success", nil
			}
			if err := p.Attack(f.target); err != nil {
				t.Fatalf("Attack: %v", err)
			}
			// Advance past opening delay so Frostbolt tries f.target and gets the refusal.
			for range 3 {
				f.now = f.now.Add(time.Second)
				if err := p.FightTick(context.Background(), f.target); err != nil {
					t.Fatalf("FightTick: %v", err)
				}
			}
			// Very next tick (200 ms later, well inside ErrorHold 1 s): Frostbolt must immediately fire at mob2.
			casts = nil
			f.now = f.now.Add(200 * time.Millisecond)
			if err := p.FightTick(context.Background(), f.target); err != nil {
				t.Fatalf("next FightTick: %v", err)
			}
			if len(casts) != 1 || casts[0].spell != 116 || casts[0].target != mob2 {
				t.Fatalf("expected immediate Frostbolt at mob2 after %q on skull, got casts=%+v events=%s", reason, casts, brainEventKinds(s))
			}
		})
	}
}

// TestPlayBrainServerLOSBlockSuppressesRetryAfterSpellHold verifies that even without a Sight provider,
// a server line-of-sight refusal keeps the stationary target blocked past the 3 s spell hold.
func TestPlayBrainServerLOSBlockSuppressesRetryAfterSpellHold(t *testing.T) {
	f, s := newBrainTargetSession(t)
	p := newPlayPlayer(context.Background(), s)
	if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
		t.Fatalf("useBrain: %v", err)
	}
	if err := p.Attack(f.target); err != nil {
		t.Fatalf("Attack: %v", err)
	}
	calls := 0
	p.castPort = func(_ context.Context, spell uint32, _ wire.GUID) (string, error) {
		calls++
		dispatchSpellPacket(t, s, wire.SMSGCastFailed, buildCastFailed(combat.CastGUID(0, int32(spell), uint32(calls)), int32(spell), 71))
		return "line of sight", nil
	}
	// Advance past opening delay and trigger the first cast + failure observation.
	for range 4 {
		f.now = f.now.Add(time.Second)
		if err := p.FightTick(context.Background(), f.target); err != nil {
			t.Fatalf("FightTick: %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("initial calls=%d, want 1", calls)
	}
	// Advance 3.5 s: past the 3 s spell hold, still inside the 5 s server LoS block.
	f.now = f.now.Add(3500 * time.Millisecond)
	if err := p.FightTick(context.Background(), f.target); err != nil {
		t.Fatalf("FightTick after spell hold: %v", err)
	}
	if calls != 1 {
		t.Fatalf("retried cast into server LoS block after spell hold expired: calls=%d", calls)
	}
}
