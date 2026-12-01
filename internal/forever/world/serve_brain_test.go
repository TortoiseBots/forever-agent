package world

// The brain adapter over a serving session (#313 piece 1 phase 4): brain.Game's reads converted from the
// model, a minimal mage rotation driving a cast through the cast port, and the attack/target calls on the
// session's own packets. The game runs inline on the fight harness's session.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/brain"
	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/foreverspells"
	"github.com/pjerra/forever-agent/internal/spells"
	"github.com/pjerra/forever-agent/internal/spellstate"
)

// portSpellSource is brain.SpellSource over the port's Forever data, the check a Forever rotation file gets.
type portSpellSource struct{ tab *foreverspells.Table }

func (p portSpellSource) Name(id uint32) string          { return p.tab.Name(id) }
func (p portSpellSource) IDsByName(name string) []uint32 { return p.tab.IDsByName(name) }
func (p portSpellSource) Lookup(id uint32) (brain.SpellRow, bool) {
	s, ok := p.tab.Lookup(id)
	return brain.SpellRow{Rank: int(s.Rank), Level: int(s.Level), Class: s.Class}, ok
}

// portSpellData is brain.SpellData over the port's Forever data, the source the brain injects.
type portSpellData struct{ tab *foreverspells.Table }

func (p portSpellData) Lookup(id uint32) (spells.Meta, bool) {
	s, ok := p.tab.Lookup(id)
	if !ok {
		return spells.Meta{}, false
	}
	return s.Meta(), true
}
func (p portSpellData) Name(id uint32) string          { return p.tab.Name(id) }
func (p portSpellData) IDsByName(name string) []uint32 { return p.tab.IDsByName(name) }

// directBrainGame is newBrainGame over a session the test owns: the calls run inline, as the daemon's queue
// would run them on the loop.
func directBrainGame(s *session) *brainGame {
	call := func(_ context.Context, fn func(*session) (any, error)) (any, error) { return fn(s) }
	return &brainGame{
		call:  call,
		read:  call,
		state: func() *spellstate.State { return s.ownSpellState() },
		emit:  func(e Event) { s.event(e) },
		none:  spellstate.New(nil),
	}
}

// portSelfRotation is a minimal mage rotation whose one entry casts the self buff of the port's data: no
// fight, no target lookup, just the spell the Forever table holds.
const portSelfRotation = `{"version": 1, "name": "fa313_self_buff", "class": "mage", "spec": "frost",
 "replaces": ["mage_frost"],
 "priorities": [{"id": "self_buff", "spell": "Self Spell", "level": 1, "target": "self", "when": {"state": "any"}}]}`

func registerPortRotation(t *testing.T, tab *foreverspells.Table) *brain.Rotation {
	t.Helper()
	if r, err := brain.RotationNamed("fa313_self_buff"); err == nil {
		return r
	}
	r, err := brain.ParseRotationWith([]byte(portSelfRotation), portSpellSource{tab})
	if err != nil {
		t.Fatalf("the port's rotation: %v", err)
	}
	if err := brain.RegisterRotation(r); err != nil {
		t.Fatalf("register the port's rotation: %v", err)
	}
	return r
}

// TestBrainAdapterDrivesASelfRotation: the brain on the injected Forever data picks the rotation's entry and
// casts it through the cast port at the player, and the fake server sees one self cast.
func TestBrainAdapterDrivesASelfRotation(t *testing.T) {
	f, s := portSession(t, 200)
	f.castSpell = 200
	tab := s.spellTable()
	rot := registerPortRotation(t, tab)
	g := directBrainGame(s)
	cfg := brain.DefaultConfig()
	cfg.Data = portSpellData{tab}
	cfg.Now = f.Now
	b, err := brain.New(g, cfg, brain.Params{Strategies: []string{"frost_mage"}, Rotation: rot.Name})
	if err != nil {
		t.Fatalf("brain.New: %v", err)
	}
	d := b.Tick(context.Background())
	if d == nil {
		t.Fatalf("the tick did nothing (strategies %v)", b.Strategies())
	}
	if d.Action != "self_buff" || d.Spell != 200 {
		t.Fatalf("the tick chose %+v", d)
	}
	if d.Result != brain.ResultOK {
		t.Fatalf("the cast failed: %+v", d)
	}
	if !f.castSeen || f.castSpellID != 200 {
		t.Fatalf("the server saw %v / spell %d", f.castSeen, f.castSpellID)
	}
	if f.lastCastTarget.Flags != 0 || !f.lastCastTarget.Unit.IsZero() {
		t.Fatalf("a self cast sent a target block: %#x/%v", f.lastCastTarget.Flags, f.lastCastTarget.Unit)
	}
	var kinds []string
	for _, e := range s.EventLog().Read(0, 100).Rows {
		kinds = append(kinds, e.Kind)
	}
	if !containsString(kinds, events.KindBrainDecision) {
		t.Fatalf("the brain's decision is not in the event log: %v", kinds)
	}
}

// TestBrainAdapterReadsTheModel: the game's reads convert the model into the brain's rows.
func TestBrainAdapterReadsTheModel(t *testing.T) {
	f, s := portSession(t, 200)
	g := directBrainGame(s)
	self, ok := g.Self()
	if !ok || self.GUID != g.guids.brain(f.self) {
		t.Fatalf("Self: %+v %v", self, ok)
	}
	if self.Type != "player" || self.MaxHealth == 0 {
		t.Fatalf("the self row: %+v", self)
	}
	if !g.Spells().Loaded() {
		t.Fatal("the spell state is not loaded")
	}
	found := false
	for _, u := range g.Units() {
		if u.GUID != g.guids.brain(f.target) {
			continue
		}
		found = true
		if u.Type != "creature" || u.Entry != 1 {
			t.Fatalf("the mob row: %+v", u)
		}
		if u.Distance < 5 || u.Distance > 7 {
			t.Fatalf("the mob's distance: %.2f", u.Distance)
		}
	}
	if !found {
		t.Fatalf("the mob is not in Units: %+v", g.Units())
	}
}

// TestBrainAdapterTargetsAndAttacks: Target selects, and Selected and Attack read and send through the
// session's own packets.
func TestBrainAdapterTargetsAndAttacks(t *testing.T) {
	f, s := portSession(t, 200)
	g := directBrainGame(s)
	mob := g.guids.brain(f.target)
	ctx := context.Background()
	if err := g.Target(ctx, mob); err != nil {
		t.Fatalf("Target: %v", err)
	}
	if got := g.Selected(); got != mob {
		t.Fatalf("Selected after Target: %v, want %v", got, mob)
	}
	if err := g.Attack(ctx); err != nil {
		t.Fatalf("Attack: %v", err)
	}
	if !f.attackActive {
		t.Fatal("Attack sent no CMSG_ATTACK_SWING the fake accepted")
	}
	if err := g.StopAttack(ctx); err != nil {
		t.Fatalf("StopAttack: %v", err)
	}
	if f.attackActive {
		t.Fatal("StopAttack sent nothing")
	}
}

// TestBrainAdapterUnknownTarget: a GUID the model never held is refused, never sent.
func TestBrainAdapterUnknownTarget(t *testing.T) {
	_, s := portSession(t, 200)
	g := directBrainGame(s)
	ctx := context.Background()
	if err := g.Target(ctx, 0x777); err == nil || !strings.Contains(err.Error(), "not in view") {
		t.Fatalf("Target at an unknown unit: %v", err)
	}
	if err := g.Face(ctx, 0x777); err == nil || !strings.Contains(err.Error(), "not in view") {
		t.Fatalf("Face at an unknown unit: %v", err)
	}
}

// TestServeBrainMethodsOnTheDaemon: brain_start, brain_status and brain_stop answer over the socket; a
// second start is a game refusal, bad parameters are invalid-parameter refusals, and stop lets it start again.
func TestServeBrainMethodsOnTheDaemon(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemon(t, f, steps)
	waitServeState(t, a, "online", steps)
	defer func() {
		a.stop(t)
		f.wait(t)
	}()
	decode := func(raw []byte) brain.Status {
		t.Helper()
		var st brain.Status
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("the brain's status: %v (%s)", err, raw)
		}
		return st
	}
	if st := decode(a.mustCall(t, "brain_status", nil)); st.Running {
		t.Fatalf("a fresh daemon runs a brain: %+v", st)
	}
	st := decode(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}, "run_id": "fa313serve"}))
	if !st.Running || st.RunID != "fa313serve" {
		t.Fatalf("after brain_start: %+v", st)
	}
	if st := decode(a.mustCall(t, "brain_status", nil)); !st.Running {
		t.Fatalf("brain_status after the start: %+v", st)
	}
	a.mustFail(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}, "run_id": "again"}, -32003, "the brain is running")
	a.mustFail(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}, "run_id": "not a run id"}, -32602, "run_id")
	if st := decode(a.mustCall(t, "brain_stop", nil)); st.Running {
		t.Fatalf("after brain_stop: %+v", st)
	}
	if st := decode(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}})); !st.Running {
		t.Fatalf("a second brain_start after the stop: %+v", st)
	}
}

// TestServeBrainStopWhileReconnecting: the controller outlives a reconnect, so a stop during the outage must
// reach it (the method answers on the RPC goroutine, not the session loop) and the brain must stay stopped
// once the replacement session is online.
func TestServeBrainStopWhileReconnecting(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.realmLoop = true
	f.serveReconnects = 3
	fastReconnect(t, f, 200*time.Millisecond)
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemon(t, f, steps)
	waitServeState(t, a, "online", steps)
	defer func() {
		a.stop(t)
		f.close()
		f.wait(t)
	}()
	decode := func(raw []byte) brain.Status {
		t.Helper()
		var st brain.Status
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatalf("the brain's status: %v (%s)", err, raw)
		}
		return st
	}
	if st := decode(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}})); !st.Running {
		t.Fatalf("brain_start: %+v", st)
	}
	f.failLogins(1) // keep the reconnecting window open long enough to stop it there
	dropServingSocket(t, f)
	if cur := waitServeState(t, a, "reconnecting", steps); cur.State != "reconnecting" {
		t.Fatalf("the link did not report reconnecting: %+v", cur)
	}
	if st := decode(a.mustCall(t, "brain_stop", nil)); st.Running {
		t.Fatalf("brain_stop while reconnecting: %+v", st)
	}
	waitServeState(t, a, "online", steps)
	if st := decode(a.mustCall(t, "brain_status", nil)); st.Running {
		t.Fatalf("the brain resumed on the replacement session: %+v", st)
	}
}

// TestBrainAdapterReadsPowerBySlot: the power array is in the class's slot order, not by power type (a warrior's
// rage is slot 0, its combo points slot 1); the adapter must report the display power's slot.
func TestBrainAdapterReadsPowerBySlot(t *testing.T) {
	f, s := portSession(t)
	self := s.self
	o, ok := f.world.Object(self)
	if !ok {
		t.Fatal("the character left the model")
	}
	row := *o
	row.Info.Type = objects.TypePlayer
	row.Info.Class = 1        // warrior
	row.Info.DisplayPower = 1 // POWER_RAGE
	row.Info.Power = [10]int32{}
	row.Info.MaxPower = [10]int32{}
	row.Info.Power[0] = 500
	row.Info.MaxPower[0] = 1000
	row.Info.Power[1] = 123 // a decoy: a read by power type would take this slot
	got := directBrainGame(s).unit(s, &row, self, f.Now())
	if got.Power != 500 || got.MaxPower != 1000 {
		t.Fatalf("a warrior's rage: %d/%d, want 500/1000", got.Power, got.MaxPower)
	}
}
