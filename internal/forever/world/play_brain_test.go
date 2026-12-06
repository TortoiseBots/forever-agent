package world

// The player run's brain (#313 piece 1 phase 5): one fight tick casts the brain's choice through the session's cast
// port and still swings; the plan's interrupt row reaches the brain as an encounter; and a spell the server refuses
// the same way five times in a row is held instead of looped.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/brain"
	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/driver"
	"github.com/pjerra/forever-agent/internal/forever/objects"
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

// TestPlayFightTickWithBrainCastsFrostboltAtTheFightsMob is the live shape of #313 (the run's skull is the fight):
// the model cannot prove the mob hostile (a server whose faction data answers nothing for its template) and no
// round has marked it in combat yet, but the leader is swinging at it, so the frost rotation's Frostbolt goes
// through the cast port at that mob. Before the fix the brain saw no fight at all and cast nothing.
func TestPlayFightTickWithBrainCastsFrostboltAtTheFightsMob(t *testing.T) {
	ctx := context.Background()
	f, s := portSession(t, 116) // Frostbolt, the port data's rank-1 mage bolt
	f.castSpell = 116
	s.nowFn = f.Now // the brain's clock is the run's, so a tick can walk past the opening delay
	if o := s.selfObject(); o != nil {
		o.Info.Class = brain.ClassMage
	}
	// The live shape: the mob's template is not one the server names, and it is not flagged in combat.
	if o, ok := s.world.Object(f.target); ok {
		o.Info.FactionTemplate = 0
		o.InCombat = false
	}
	p := newPlayPlayer(ctx, s)
	if err := p.useBrain("rot:forever_frost_mage", nil, "run-1"); err != nil {
		t.Fatalf("useBrain: %v", err)
	}
	if err := p.Attack(f.target); err != nil {
		t.Fatalf("Attack: %v", err)
	}
	// A fight tick a second: the brain holds a harmful cast for the fight's opening delay (2 s) before it opens,
	// as it does on the run's own ticks.
	for i := 0; i < 4 && !f.castSeen; i++ {
		f.now = f.now.Add(time.Second)
		if err := p.FightTick(ctx, f.target); err != nil {
			t.Fatalf("FightTick %d: %v", i, err)
		}
	}
	if !f.castSeen {
		// The gates the brain reads: the run's focus as the game names it, and that row among the units.
		g := newPlayBrainGame(p)
		focus := g.Focus()
		var row *neutral.Unit
		for _, u := range g.Units() {
			if u.GUID == focus {
				row = &u
				break
			}
		}
		self, _ := g.Self()
		t.Fatalf("the brain cast nothing at the mob it is swinging at (focus %d row %+v self %+v events: %s)",
			focus, row, self, brainEventKinds(s))
	}
	if f.castSpellID != 116 {
		t.Fatalf("the brain cast spell %d, want Frostbolt 116", f.castSpellID)
	}
	if f.lastCastTarget.Unit != f.target {
		t.Fatalf("the cast named %s, want the run's mob %s", f.lastCastTarget.Unit, f.target)
	}
}

// TestPlayFightTickCastsTheClassBoltWithoutABrain: without --brain the run's own plan is the fight-check's plan for
// the character's class, so a mage leader casts its bolt; the warrior-only list left every caster silent (the live
// baseline run's zero casts).
func TestPlayFightTickCastsTheClassBoltWithoutABrain(t *testing.T) {
	ctx := context.Background()
	f, s := portSession(t, 116)
	f.castSpell = 116
	if o := s.selfObject(); o != nil {
		o.Info.Class = brain.ClassMage
	}
	p := newPlayPlayer(ctx, s)
	if err := p.Attack(f.target); err != nil {
		t.Fatalf("Attack: %v", err)
	}
	if err := p.FightTick(ctx, f.target); err != nil {
		t.Fatalf("FightTick: %v", err)
	}
	if !f.castSeen || f.castSpellID != 116 {
		t.Fatalf("the run's own plan cast %v (spell %d), want Frostbolt 116", f.castSeen, f.castSpellID)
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
// a preset; the preset name alone still means the preset, and on Forever a class default preset plays the Forever
// rotation written for it (frost_mage -> forever_frost_mage). A preset that is not a class default is unchanged.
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
	if err != nil || params.Rotation != "forever_frost_mage" || len(params.Strategies) != 1 || params.Strategies[0] != "frost_mage" {
		t.Fatalf("frost_mage: %+v %v", params, err)
	}
	params, err = playBrainParams(s, nil, "rot:forever_frost_mage", "")
	if err != nil || params.Rotation != "forever_frost_mage" || params.Strategies[0] != "frost_mage" {
		t.Fatalf("rot:forever_frost_mage: %+v %v", params, err)
	}
	// fire_mage is a preset but not a class default: the Forever default does not take it over.
	params, err = playBrainParams(s, nil, "fire_mage", "")
	if err != nil || params.Rotation != "" || params.Strategies[0] != "fire_mage" {
		t.Fatalf("fire_mage: %+v %v", params, err)
	}
}

// TestPlayMoveOutWatchEndsOneCastPerBossCast: one boss cast the plan's move_out names ends one leader cast. The next
// leader cast goes while that same boss cast still runs (the hazard was answered; cancelling every attempt would
// cost a packet and a quarantine each), and a new boss cast, with its own cast id, ends a cast of its own.
func TestPlayMoveOutWatchEndsOneCastPerBossCast(t *testing.T) {
	ctx := context.Background()
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castNoAnswer = true        // the first leader cast is not answered while it waits
	f.castStartDelay = time.Hour // and its late start is not part of this test's timeline
	s.nowFn = f.Now              // the spell state's own clock is the fake's
	p := newPlayPlayer(ctx, s)
	p.moveOut = []tactics.MoveOut{{Cast: &tactics.SpellRef{Name: "Frostbolt"}, Yards: 10}}
	s.castWatch = p.moveOutWatch
	// The boss cast runs before the leader's first cast: the watch ends it before the first wait.
	boss := combat.CastGUID(0, 116, 7)
	f.server(wire.SMSGSpellStart, buildSpellStart(f.target, f.target, boss, 116, 1500, combat.UnitTarget(f.self)))

	outcome, err := p.Cast(ctx, 116, f.target)
	if !errors.Is(err, errCastWatch) {
		t.Fatalf("the first cast answered %q, %v; want it ended for the move_out cast", outcome, err)
	}
	if n := f.countCore(wire.CMSGCancelCast); n != 1 {
		t.Fatalf("%d CMSG_CANCEL_CAST, want the first cast cancelled once", n)
	}

	// The same boss cast still runs: the next leader cast goes, and the server answers it.
	f.castNoAnswer = false
	f.castStartDelay = 0
	outcome, err = p.Cast(ctx, 116, f.target)
	if err != nil || outcome != "success" {
		t.Fatalf("the second cast answered %q, %v; want it to go while the ended boss cast still runs", outcome, err)
	}
	if n := f.countCore(wire.CMSGCancelCast); n != 1 {
		t.Fatalf("%d CMSG_CANCEL_CAST after the second cast, want only the first cast's one", n)
	}

	// A new boss cast is a new hazard: it ends a leader cast of its own. The second cast's global cooldown runs
	// out first, as it would while the leader walks out of the hazard.
	f.now = f.now.Add(2 * time.Second)
	f.server(wire.SMSGSpellGo, buildSpellGo(f.target, f.target, boss, 116, 0, combat.UnitTarget(f.self)))
	next := combat.CastGUID(0, 116, 8)
	f.server(wire.SMSGSpellStart, buildSpellStart(f.target, f.target, next, 116, 1500, combat.UnitTarget(f.self)))
	f.castNoAnswer = true
	outcome, err = p.Cast(ctx, 116, f.target)
	if !errors.Is(err, errCastWatch) {
		t.Fatalf("the cast under the new boss cast answered %q, %v; want it ended", outcome, err)
	}
	if n := f.countCore(wire.CMSGCancelCast); n != 2 {
		t.Fatalf("%d CMSG_CANCEL_CAST, want one per boss cast", n)
	}
}

// brainEventKinds lists the session's brain events, for a failure message: the decision and idle rows the brain
// wrote to the session's own log.
func brainEventKinds(s *session) string {
	var out []string
	for _, e := range s.EventLog().Read(0, 500).Rows {
		if !strings.HasPrefix(e.Kind, "brain") {
			continue
		}
		line := e.Kind + "=" + e.Text
		for _, k := range []string{"result", "why", "error", "reason"} {
			if v, ok := e.Data[k]; ok {
				line += " " + k + "=" + fmt.Sprint(v)
			}
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, ", ")
}

// TestPlayBrainSelfRowCarriesMoving: the brain's own row carries the model's moving flag (the spline the unit
// follows), so a `when.moving` rotation row sees the run's walk and not a standing player.
func TestPlayBrainSelfRowCarriesMoving(t *testing.T) {
	f, s := portSession(t)
	s.nowFn = f.Now
	s.world.ApplyMonsterMove(&objects.MonsterMove{MoverGUID: s.self, MoveTime: 1000}, f.Now())
	g := newPlayBrainGame(newPlayPlayer(context.Background(), s))
	if self, ok := g.Self(); !ok || !self.Moving {
		t.Fatalf("a unit inside its spline reads %+v (ok %v), want moving", self, ok)
	}
	f.now = f.now.Add(2 * time.Second)
	if self, ok := g.Self(); !ok || self.Moving {
		t.Fatalf("a spline that has ended still reads %+v (ok %v), want standing", self, ok)
	}
}

// TestPlayCastEndsForAMoveOutCast: the leader's own cast ends the moment a boss cast the plan's move_out names starts,
// though the fight loop is inside the cast's wait: the spell is cancelled on the core and the quarantine keeps its late
// answer off the next cast, so the loop reads the world again and walks out of a cast it would otherwise miss.
func TestPlayCastEndsForAMoveOutCast(t *testing.T) {
	ctx := context.Background()
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castNoAnswer = true // the leader's cast is not answered while it waits
	var once sync.Once
	f.beforeWait = func(time.Time) {
		once.Do(func() {
			f.server(wire.SMSGSpellStart, buildSpellStart(f.target, f.target, combat.CastGUID(0, 116, 7), 116, 1500, combat.UnitTarget(f.self)))
		})
	}
	p := newPlayPlayer(ctx, s)
	p.moveOut = []tactics.MoveOut{{Cast: &tactics.SpellRef{Name: "Frostbolt"}, Yards: 10}}
	s.castWatch = p.moveOutWatch
	start := f.Now()
	outcome, err := p.Cast(ctx, 116, f.target)
	if !errors.Is(err, errCastWatch) {
		t.Fatalf("the cast answered %q, %v; want it ended for the move_out cast", outcome, err)
	}
	if waited := f.Now().Sub(start); waited >= castWaitBase {
		t.Fatalf("the cast waited %v, want it ended when the boss cast started", waited)
	}
	if n := f.countCore(wire.CMSGCancelCast); n == 0 {
		t.Fatal("the cast ended by the move_out rule was not cancelled on the core")
	}
}

// TestPlayFightTickReadsTheMoveOutBeforeTheChase is the other half of the cast watch: the cast it ends must hand
// the hazard to the fight loop before the swing's walk. A caster inside the boss cast's circle but outside melee
// reach otherwise spends the tick walking toward the boss, and a cast that resolves in that window is never
// answered.
func TestPlayFightTickReadsTheMoveOutBeforeTheChase(t *testing.T) {
	ctx := context.Background()
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castNoAnswer = true // the leader's cast is parked until the watch ends it
	s.nowFn = f.Now
	if o := s.selfObject(); o != nil {
		o.Info.Class = brain.ClassMage
		o.Info.Level = 16
	}
	if o, ok := s.world.Object(f.target); ok {
		o.Info.FactionTemplate = 0
		o.InCombat = false
	}
	var once sync.Once
	f.beforeWait = func(time.Time) {
		once.Do(func() {
			f.server(wire.SMSGSpellStart, buildSpellStart(f.target, f.target, combat.CastGUID(0, 116, 7), 116, 1500, combat.UnitTarget(f.self)))
		})
	}
	p := newPlayPlayer(ctx, s)
	p.moveOut = []tactics.MoveOut{{Cast: &tactics.SpellRef{Name: "Frostbolt"}, Yards: 10}}
	s.castWatch = p.moveOutWatch
	if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
		t.Fatalf("useBrain: %v", err)
	}
	if err := p.Attack(f.target); err != nil {
		t.Fatalf("Attack: %v", err)
	}
	// Start the fight's clock and pass its opening delay without a fight tick: only the cast is under test here.
	p.tickBrain(ctx, true)
	f.now = f.now.Add(2 * time.Second)
	p.tickBrain(ctx, true)
	if !f.castSeen {
		t.Fatalf("the brain did not cast (events: %s)", brainEventKinds(s))
	}
	if !p.moveOutPending {
		t.Fatal("the move_out cast did not reach the fight loop")
	}
	moved := f.countCore(wire.CMSGMoveStartForward)
	if err := p.FightTick(ctx, f.target); err != nil {
		t.Fatalf("FightTick: %v", err)
	}
	if n := f.countCore(wire.CMSGMoveStartForward); n != moved {
		t.Fatalf("the tick chased %d time(s) after the move_out cast ended the leader's cast; the loop reads the hazard first", n-moved)
	}
}

// TestPlayPresetBrainAtSixteenCastsAtTheFightsMob: the live arm that failed on 2026-12-02 was a level-16 leader with
// `--brain <class default preset>`, not a rotation file, and the mob's template was one the server's faction data did
// not name. The preset's own class rotation must still cast at the mob the run fights, through the cast port, on the
// ticks after the fight's opening delay.
func TestPlayPresetBrainAtSixteenCastsAtTheFightsMob(t *testing.T) {
	ctx := context.Background()
	f, s := portSession(t, 116)
	f.castSpell = 116
	s.nowFn = f.Now
	if o := s.selfObject(); o != nil {
		o.Info.Class = brain.ClassMage
		o.Info.Level = 16
	}
	if o, ok := s.world.Object(f.target); ok {
		o.Info.FactionTemplate = 0
		o.InCombat = false
	}
	p := newPlayPlayer(ctx, s)
	if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
		t.Fatalf("useBrain: %v", err)
	}
	if err := p.Attack(f.target); err != nil {
		t.Fatalf("Attack: %v", err)
	}
	for i := 0; i < 4 && !f.castSeen; i++ {
		f.now = f.now.Add(time.Second)
		if err := p.FightTick(ctx, f.target); err != nil {
			t.Fatalf("FightTick %d: %v", i, err)
		}
	}
	if !f.castSeen || f.castSpellID != 116 || f.lastCastTarget.Unit != f.target {
		t.Fatalf("the preset's brain cast %v (spell %d at %s), want Frostbolt 116 at the run's mob %s (events: %s)",
			f.castSeen, f.castSpellID, f.lastCastTarget.Unit, f.target, brainEventKinds(s))
	}
}

// TestPlayBrainCastsAtTheRunTargetBeforeTheSwing: the run names its target at the fight's start, before the walk into
// melee, and the brain casts at it from where the leader stands. The live #353 run ticked the brain only after the
// mage had walked in and swung, so its two-second bolt began on a mob the group had nearly killed. The swing has not
// started here (p.attacking false) and the brain still sees the fight.
func TestPlayBrainCastsAtTheRunTargetBeforeTheSwing(t *testing.T) {
	ctx := context.Background()
	f, s := portSession(t, 116)
	f.castSpell = 116
	s.nowFn = f.Now
	if o := s.selfObject(); o != nil {
		o.Info.Class = brain.ClassMage
		o.Info.Level = 16
	}
	if o, ok := s.world.Object(f.target); ok {
		o.Info.FactionTemplate = 0
		o.InCombat = false
	}
	p := newPlayPlayer(ctx, s)
	if err := p.useBrain("frost_mage", nil, "run-1"); err != nil {
		t.Fatalf("useBrain: %v", err)
	}
	p.target = f.target // the driver named the target; the walk and the swing have not started
	for i := 0; i < 4 && !f.castSeen; i++ {
		f.now = f.now.Add(time.Second)
		p.tickBrain(ctx, true)
	}
	if !f.castSeen || f.castSpellID != 116 || f.lastCastTarget.Unit != f.target {
		t.Fatalf("the brain cast %v (spell %d at %s), want Frostbolt 116 at the run's target %s (events: %s)",
			f.castSeen, f.castSpellID, f.lastCastTarget.Unit, f.target, brainEventKinds(s))
	}
	if p.attacking {
		t.Fatal("the swing started; the brain must act before the walk")
	}
}
