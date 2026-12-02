package world

// The player run's brain (#313 piece 1 phase 5): one fight tick casts the brain's choice through the session's cast
// port and still swings; the plan's interrupt row reaches the brain as an encounter; and a spell the server refuses
// the same way five times in a row is held instead of looped.

import (
	"context"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/brain"
	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/forever/driver"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/spellstate"
	"github.com/pjerra/forever-agent/internal/tactics"
	neutral "github.com/pjerra/forever-agent/internal/world"
)

// TestPlayFightTickWithBrainCastsAndSwings: the fight tick still starts the swing, and the brain's own action goes
// through the cast port at the same tick (the rotation's self spell; the server sees one CMSG_CAST_SPELL).
func TestPlayFightTickWithBrainCastsAndSwings(t *testing.T) {
	ctx := context.Background()
	f, s := portSession(t, 200)
	f.castSpell = 200
	rot := registerPortRotation(t, s.spellTable())
	if o := s.selfObject(); o != nil {
		o.Info.Class = brain.ClassMage
	}
	p := newPlayPlayer(ctx, s)
	if err := p.useBrain("rot:"+rot.Name, nil, "run-1"); err != nil {
		t.Fatalf("useBrain: %v", err)
	}
	if p.brain == nil {
		t.Fatal("--brain did not build a brain")
	}
	if err := p.Attack(f.target); err != nil {
		t.Fatalf("Attack: %v", err)
	}
	if err := p.FightTick(ctx, f.target); err != nil {
		t.Fatalf("FightTick: %v", err)
	}
	if got := f.countCore(wire.CMSGAttackSwing); got != 1 {
		t.Fatalf("%d CMSG_ATTACK_SWING, want the tick's own swing", got)
	}
	if got := f.countCore(wire.CMSGCastSpell); got != 1 {
		t.Fatalf("%d CMSG_CAST_SPELL, want the brain's choice", got)
	}
	if f.castSpellID != 200 {
		t.Fatalf("the cast was spell %d, want the rotation's 200", f.castSpellID)
	}
}

// TestPlayBrainInterruptsThePlansCast: a boss's cast the plan names in `interrupt` is interrupted by the leader's
// class interrupt spell, because the plan's tactics became the brain's encounter.
func TestPlayBrainInterruptsThePlansCast(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	cfg := brain.DefaultConfig()
	cfg.Now = func() time.Time { return now }

	st := spellstate.New(cfg.Now)
	st.SetInitial(neutral.InitialSpells{Spells: []uint32{2139}}) // Counterspell
	g := &playTestGame{
		self: neutral.Unit{GUID: 1, Type: "player", Class: brain.ClassMage, Health: 1000, MaxHealth: 1000,
			PowerType: 0, Power: 1000, MaxPower: 1000, StandState: "stand"},
		units: []neutral.Unit{{
			GUID: 2, Type: "creature", Entry: 4242, Hostile: true, InCombat: true, Distance: 20,
			Health: 500, MaxHealth: 500, Casting: &neutral.Cast{SpellID: 12345, Name: "Boss Cast", EndsInMS: new(int64(2000))},
		}},
		selected: 2,
		spells:   st,
	}
	route := &driver.Route{Name: "test_dungeon", Legs: []driver.Leg{{
		Name: "boss",
		Boss: &driver.Boss{Entry: 4242, Tactics: &tactics.Tactics{Interrupt: []tactics.SpellRef{{ID: 12345}}}},
	}}}
	b, err := brain.New(g, cfg, brain.Params{Strategies: []string{"frost_mage"}, Encounters: playEncounters(route), NoMove: true})
	if err != nil {
		t.Fatalf("brain.New: %v", err)
	}
	if d := b.Tick(context.Background()); d == nil {
		t.Fatalf("the tick did nothing (strategies %v)", b.Strategies())
	}
	if len(g.casts) == 0 || g.casts[len(g.casts)-1] != (playTestCast{Spell: 2139, Target: 2}) {
		t.Fatalf("the brain cast %+v, want Counterspell at the casting boss", g.casts)
	}
}

// TestPlayCastHoldsARepeatedRefusal: the sixth identical refusal sends nothing, and the error says why.
func TestPlayCastHoldsARepeatedRefusal(t *testing.T) {
	s, _ := newPlaySession(t)
	p := newPlayPlayer(context.Background(), s)
	calls := 0
	p.castPort = func(context.Context, uint32, wire.GUID) (string, error) {
		calls++
		return "out_of_range", nil
	}
	for i := range playCastRefusalLimit {
		out, err := p.Cast(context.Background(), 116, wire.EmptyGUID)
		if err != nil || out != "out_of_range" {
			t.Fatalf("cast %d: %q %v", i, out, err)
		}
	}
	if calls != playCastRefusalLimit {
		t.Fatalf("%d cast port calls, want %d", calls, playCastRefusalLimit)
	}
	if _, err := p.Cast(context.Background(), 116, wire.EmptyGUID); err == nil {
		t.Fatal("the spell was not held after the repeated refusal")
	}
	if calls != playCastRefusalLimit {
		t.Fatalf("a held spell reached the port: %d calls", calls)
	}
}

// playTestGame is the brain's Game with a scripted model: enough for the encounter rules (a mage, a casting boss,
// the spellbook) and a record of what was cast.
type playTestGame struct {
	self     neutral.Unit
	units    []neutral.Unit
	selected neutral.GUID
	spells   *spellstate.State
	casts    []playTestCast
	evs      []events.Event
}

type playTestCast struct {
	Spell  uint32
	Target neutral.GUID
}

func (g *playTestGame) Self() (neutral.Unit, bool) { return g.self, true }
func (g *playTestGame) Units() []neutral.Unit      { return append([]neutral.Unit{}, g.units...) }
func (g *playTestGame) Party() []brain.Member      { return nil }
func (g *playTestGame) Selected() neutral.GUID     { return g.selected }
func (g *playTestGame) Spells() *spellstate.State  { return g.spells }
func (g *playTestGame) Items() []neutral.Item      { return nil }

func (g *playTestGame) Cast(_ context.Context, spell uint32, target neutral.GUID) error {
	g.casts = append(g.casts, playTestCast{Spell: spell, Target: target})
	return nil
}

func (g *playTestGame) Face(context.Context, neutral.GUID) error   { return nil }
func (g *playTestGame) Target(context.Context, neutral.GUID) error { return nil }
func (g *playTestGame) Attack(context.Context) error               { return nil }
func (g *playTestGame) StopAttack(context.Context) error           { return nil }
func (g *playTestGame) UseItem(context.Context, uint32) error      { return brain.ErrNoItemData }
func (g *playTestGame) Emit(e events.Event)                        { g.evs = append(g.evs, e) }

// TestPlayBrainParamsHonorsAnExplicitRotation: rot:frost_mage names the rotation file even though frost_mage is also
// a preset; the preset name alone still means the preset.
func TestPlayBrainParamsHonorsAnExplicitRotation(t *testing.T) {
	s, _ := newPlaySession(t)
	params, err := playBrainParams(s, nil, "rot:frost_mage", "")
	if err != nil {
		t.Fatalf("rot:frost_mage: %v", err)
	}
	if params.Rotation != "frost_mage" || len(params.Strategies) != 1 || params.Strategies[0] != "frost_mage" {
		t.Fatalf("rot:frost_mage: %+v", params)
	}
	params, err = playBrainParams(s, nil, "frost_mage", "")
	if err != nil || params.Rotation != "" || len(params.Strategies) != 1 || params.Strategies[0] != "frost_mage" {
		t.Fatalf("frost_mage: %+v %v", params, err)
	}
}

// TestPlayBrainCastKeepsDamageOnTheSkull: a damage spell the rotation aims at another unit is sent at the run's skull
// instead (an interrupt keeps its caster).
func TestPlayBrainCastKeepsDamageOnTheSkull(t *testing.T) {
	ctx := context.Background()
	f, s := portSession(t, 116) // Frostbolt, a damage spell
	f.castSpell = 116
	other := unitGUID(8)
	addUnitOnMap(t, s, other, 389, 15, 25, 30, 40, 40, 0)
	p := newPlayPlayer(ctx, s)
	p.target, p.attacking = f.target, true
	g := newPlayBrainGame(p)
	if err := g.Cast(ctx, 116, g.guids.brain(other)); err != nil {
		t.Fatalf("Cast: %v", err)
	}
	if f.lastCastTarget.Unit != f.target {
		t.Fatalf("the cast named %s, want the skull %s", f.lastCastTarget.Unit, f.target)
	}
}
