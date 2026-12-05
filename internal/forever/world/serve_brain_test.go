package world

// The brain adapter over a serving session (#313 piece 1 phase 4): brain.Game's reads converted from the
// model, a minimal mage rotation driving a cast through the cast port, and the attack/target calls on the
// session's own packets. The game runs inline on the fight harness's session.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/brain"
	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/forever/cmdctl"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/foreverspells"
	"github.com/pjerra/forever-agent/internal/rpc"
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

// portFightRotation is a minimal mage rotation whose one entry casts the port data's hostile spell at the run's fight
// target: the brain needs a fight to reach it, which is exactly the live shape #313's brain-target fix answers.
const portFightRotation = `{"version": 1, "name": "fa313_frost_bolt", "class": "mage", "spec": "frost",
 "replaces": ["mage_frost"],
 "priorities": [{"id": "frostbolt", "spell": "Frostbolt", "level": 4, "target": "fight"}]}`

func registerPortFightRotation(t *testing.T, tab *foreverspells.Table) *brain.Rotation {
	t.Helper()
	if r, err := brain.RotationNamed("fa313_frost_bolt"); err == nil {
		return r
	}
	r, err := brain.ParseRotationWith([]byte(portFightRotation), portSpellSource{tab})
	if err != nil {
		t.Fatalf("the port's fight rotation: %v", err)
	}
	if err := brain.RegisterRotation(r); err != nil {
		t.Fatalf("register the port's fight rotation: %v", err)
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

// TestBrainAdapterUseItemReportsNoItemData: the adapter's refusal is brain.ErrNoItemData, the brain's signal to pass
// a consumable over (the client names no on-use spell for it) instead of failing every tick.
func TestBrainAdapterUseItemReportsNoItemData(t *testing.T) {
	g := &brainGame{}
	err := g.UseItem(context.Background(), 1707)
	if !errors.Is(err, brain.ErrNoItemData) {
		t.Fatalf("UseItem: %v", err)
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

// TestBrainAdapterCastAtAnUnknownTarget: a non-zero brain target the map never assigned is refused, never cast
// at the player or the selection.
func TestBrainAdapterCastAtAnUnknownTarget(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	g := directBrainGame(s)
	if err := g.Cast(context.Background(), 116, 0x777); err == nil || !strings.Contains(err.Error(), "not one this session has seen") {
		t.Fatalf("Cast at an unmapped unit: %v", err)
	}
	if f.castSeen {
		t.Fatal("the cast at an unmapped unit sent CMSG_CAST_SPELL")
	}
}

// TestServeBrainMethodsOnTheDaemon: brain_start, brain_status and brain_stop answer over the socket; a
// second start is a game refusal, bad parameters are invalid-parameter refusals, and stop lets it start again.
func TestServeBrainMethodsOnTheDaemon(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveCommander = brainRunScene("stopped")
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
	f.serveCommander = brainRunScene("stopped")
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

// brainRunCards is the fake module's `.tb commander status` answer with one bound lead whose card carries a run
// record in the given state (the run line goes inside the card, before commander-end, which counts it).
func brainRunCards(state string) []string {
	lines := commanderCardLines("Tanka", "Tanka", "Heala")
	run := "run lead=Tanka plan=ragefire_chasm state=" + state + " step=1 steps=80 leg=0 legname=tunnel kind=pull " +
		"phase=pull note=fighting pull=0 pulls=51 boss= deaths=0 wipes=0 pauses=0 elapsed=39 ev=3 cmd=Xxxxxx #T"
	out := append(append([]string{}, lines[:len(lines)-1]...), run)
	n := len(out) - 1
	return append(out, "commander-end count="+itoaServe(n)+" records="+itoaServe(n)+" bindings=1 #T")
}

// brainRunScene answers the module reads brain_start's driver check makes: this character's card, with a run in
// the given state, and its party's state.
func brainRunScene(state string) func(line string) []string {
	return func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb commander status"):
			return brainRunCards(state)
		case line == ".tb state party":
			return commanderStateLines("Tanka")
		}
		return nil
	}
}

// TestServeBrainStartRefusesWhileADungeonRunDrives: a module run on this character's card drives the character
// through its own brain, so brain_start refuses and names it; a run the card reports as stopped does not.
func TestServeBrainStartRefusesWhileADungeonRunDrives(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveCommander = brainRunScene("running")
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
	a.mustFail(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}}, -32003, "dungeon_run is driving the character")
	f.mu.Lock()
	f.serveCommander = brainRunScene("stopped")
	f.mu.Unlock()
	if st := decode(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}})); !st.Running {
		t.Fatalf("brain_start after the run stopped: %+v", st)
	}
	a.mustCall(t, "brain_stop", nil)
}

// TestServeBrainStartRefusesWhileAFollowRuns: the follow loop moves the character on its own goroutine, so
// brain_start refuses beside it and names the running action; follow_stop lets the start through.
func TestServeBrainStartRefusesWhileAFollowRuns(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveCommander = brainRunScene("stopped")
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemonWith(t, f, steps, followNavDir(t, 60))
	waitServeState(t, a, "online", steps)
	defer func() {
		a.stop(t)
		f.wait(t)
	}()
	var follow ServeFollow
	json.Unmarshal(a.mustCall(t, "follow_start", map[string]any{"lead": "Atank"}), &follow)
	if !follow.Running {
		t.Fatalf("follow_start: %+v", follow)
	}
	a.mustFail(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}}, -32003, "follow_start is driving the character")
	json.Unmarshal(a.mustCall(t, "follow_stop", nil), &follow)
	var st brain.Status
	json.Unmarshal(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}}), &st)
	if !st.Running {
		t.Fatalf("brain_start after follow_stop: %+v", st)
	}
	a.mustCall(t, "brain_stop", nil)
}

// TestBrainStartDriverReadKeepsTheCallersCancel: a module read that failed while the caller is still waiting must
// not count as "nothing is driving": the runs it could not list may still drive the character, so brain_start
// refuses. A read that failed because the caller went away is the caller's own error.
func TestBrainStartDriverReadKeepsTheCallersCancel(t *testing.T) {
	st := &serveState{cmdr: &commanderCtl{c: statusController{err: context.DeadlineExceeded}}}
	s := &session{serveRT: &serveRuntime{st: st}}
	b := &serveBrain{st: st}
	err := b.driverError(context.Background(), s)
	rerr, ok := err.(*rpc.Error)
	if !ok || rerr.Code != rpc.CodeGame {
		t.Fatalf("a module read that failed: %v, want a game refusal", err)
	}
	if !strings.Contains(rerr.Message, "did not answer") {
		t.Fatalf("the refusal does not name the read: %q", rerr.Message)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.driverError(ctx, s); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled module read: %v", err)
	}
}

// statusController is a commander controller whose Status is the test's; the embedded interface supplies the
// methods the test never calls.
type statusController struct {
	cmdctl.Controller
	status cmdctl.Status
	err    error
}

func (c statusController) Status(context.Context) (cmdctl.Status, error) { return c.status, c.err }

// TestServeCommanderRunStartRefusesWhileTheBrainRuns: the commander's run start reaches the same controller as
// dungeon_run, so it refuses beside a running brain too and sends no start line.
func TestServeCommanderRunStartRefusesWhileTheBrainRuns(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveCommander = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb commander status"):
			return brainRunCards("stopped")
		case line == ".tb state party":
			return commanderStateLines("Tanka")
		case strings.HasPrefix(line, ".tb run start"):
			return []string{"run-begin #T", "run-end count=1 records=1 verb=start #T"}
		}
		return nil
	}
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemon(t, f, steps)
	waitServeState(t, a, "online", steps)
	defer func() {
		a.stop(t)
		f.wait(t)
	}()
	var bs brain.Status
	json.Unmarshal(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}}), &bs)
	if !bs.Running {
		t.Fatalf("brain_start: %+v", bs)
	}
	a.mustFail(t, "commander", map[string]any{
		"op": "run", "verb": "start", "args": []string{"ragefire_chasm"},
	}, -32003, "brain_start is driving the character")
	for _, ln := range f.serveTBLines() {
		if strings.HasPrefix(ln, ".tb run start") {
			t.Fatalf("a run started beside the brain: %q", ln)
		}
	}
	a.mustCall(t, "brain_stop", nil)
}

// TestBrainDriverGuardHoldsThroughAStop: the controller reports not running as soon as the stop begins, but the
// character is still the brain's until the stop's spell cleanup has run: no other driver may start in that gap.
func TestBrainDriverGuardHoldsThroughAStop(t *testing.T) {
	st := &serveState{}
	st.brain = newServeBrain(st)
	if err := st.brainDriverError("follow_start"); err != nil {
		t.Fatalf("a fresh brain owns the character: %v", err)
	}
	st.brain.stopping.Store(true)
	if !st.brainRunning() {
		t.Fatal("a stopping brain released the character before its cleanup")
	}
	if err := st.brainDriverError("follow_start"); err == nil {
		t.Fatal("a driver start passed a stopping brain")
	}
}

// TestModuleRunDrives recognises the raw lines that start a module run, whatever their case or spacing.
func TestModuleRunDrives(t *testing.T) {
	for _, tc := range []struct {
		line string
		want bool
	}{
		{".tb run start Tanka ragefire_chasm", true},
		{".tb run resume Tanka", true},
		{"  .TB  Run  START Tanka", true},
		{"!tb run start Tanka ragefire_chasm", true},
		{"!TB run resume Tanka", true},
		{".bot run start Tanka ragefire_chasm", true},
		{".tb ru start Tanka ragefire_chasm", true},
		{".tb run res Tanka", true},
		{".tb run status all", false},
		{".tb rebind Tanka", false},
		{".tb run stop Tanka", false},
		{".tb order party stay", false},
		{".tb run", false},
		{"run start Tanka ragefire_chasm", false},
		{".tb", false},
	} {
		if got := moduleRunDrives(tc.line); got != tc.want {
			t.Errorf("moduleRunDrives(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}

// TestServeGMRawRunRefusesWhileTheBrainRuns: the raw gm line reaches the module like the typed verbs, so it must
// not start a run beside a running brain, and the line must not be sent.
func TestServeGMRawRunRefusesWhileTheBrainRuns(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveCommander = brainRunScene("stopped")
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemon(t, f, steps)
	waitServeState(t, a, "online", steps)
	defer func() {
		a.stop(t)
		f.wait(t)
	}()
	var bs brain.Status
	json.Unmarshal(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}}), &bs)
	if !bs.Running {
		t.Fatalf("brain_start: %+v", bs)
	}
	a.mustFail(t, "gm", map[string]any{"text": ".tb run start Tanka ragefire_chasm"}, -32003, "brain_start is driving the character")
	a.mustFail(t, "gm", map[string]any{"text": "!tb run resume Tanka"}, -32003, "brain_start is driving the character")
	for _, ln := range f.serveTBLines() {
		if strings.HasPrefix(ln, ".tb run start") {
			t.Fatalf("a raw run started beside the brain: %q", ln)
		}
	}
	a.mustCall(t, "brain_stop", nil)
}

// TestServeBotRawRunRefusesWhileTheBrainRuns: the bot door forwards a raw `.tb` line too, so a run start or
// resume through it refuses beside a running brain and nothing is sent.
func TestServeBotRawRunRefusesWhileTheBrainRuns(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveCommander = brainRunScene("stopped")
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemon(t, f, steps)
	waitServeState(t, a, "online", steps)
	defer func() {
		a.stop(t)
		f.wait(t)
	}()
	var bs brain.Status
	json.Unmarshal(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}}), &bs)
	if !bs.Running {
		t.Fatalf("brain_start: %+v", bs)
	}
	a.mustFail(t, "bot", map[string]any{"line": ".tb run start Tanka ragefire_chasm"}, -32003, "brain_start is driving the character")
	for _, ln := range f.serveTBLines() {
		if strings.HasPrefix(ln, ".tb run start") {
			t.Fatalf("a raw run started beside the brain: %q", ln)
		}
	}
	a.mustCall(t, "brain_stop", nil)
}

// TestServeChatRawRunRefusesWhileTheBrainRuns: chat text reaches the core's command parser, so a `.tb` run
// start through the chat method is refused beside a running brain and the message is not sent.
func TestServeChatRawRunRefusesWhileTheBrainRuns(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveCommander = brainRunScene("stopped")
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemon(t, f, steps)
	waitServeState(t, a, "online", steps)
	defer func() {
		a.stop(t)
		f.wait(t)
	}()
	var bs brain.Status
	json.Unmarshal(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}}), &bs)
	if !bs.Running {
		t.Fatalf("brain_start: %+v", bs)
	}
	a.mustFail(t, "chat", map[string]any{"type": "say", "text": ".tb ru start Tanka ragefire_chasm"}, -32003, "brain_start is driving the character")
	for _, ln := range f.serveTBLines() {
		if strings.HasPrefix(ln, ".tb ru start") {
			t.Fatalf("a raw run started beside the brain: %q", ln)
		}
	}
	a.mustCall(t, "brain_stop", nil)
}

// TestServeBrainStopIdleSendsNoCancel: a brain that never ran owns no spell, so an idle stop (or a retry after
// another driver took over) sends no cancel and cannot interrupt that driver's spell.
func TestServeBrainStopIdleSendsNoCancel(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveCommander = brainRunScene("stopped")
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemon(t, f, steps)
	waitServeState(t, a, "online", steps)
	defer func() {
		a.stop(t)
		f.wait(t)
	}()
	a.mustCall(t, "brain_stop", nil)
	if n := f.cancelCount(); n != 0 {
		t.Fatalf("%d cancel packet(s) from an idle stop", n)
	}
}

// TestServeFollowStartRefusesWhileTheBrainRuns: the other start order — the brain runs first, and follow_start
// refuses instead of moving the character beside it.
func TestServeFollowStartRefusesWhileTheBrainRuns(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveCommander = brainRunScene("stopped")
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemonWith(t, f, steps, followNavDir(t, 60))
	waitServeState(t, a, "online", steps)
	defer func() {
		a.stop(t)
		f.wait(t)
	}()
	var bs brain.Status
	json.Unmarshal(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}}), &bs)
	if !bs.Running {
		t.Fatalf("brain_start: %+v", bs)
	}
	a.mustFail(t, "follow_start", map[string]any{"lead": "Atank"}, -32003, "brain_start is driving the character")
	a.mustCall(t, "brain_stop", nil)
	var follow ServeFollow
	json.Unmarshal(a.mustCall(t, "follow_start", map[string]any{"lead": "Atank"}), &follow)
	if !follow.Running {
		t.Fatalf("follow_start after brain_stop: %+v", follow)
	}
	a.mustCall(t, "follow_stop", nil)
}

// TestServeDungeonRunRefusesWhileTheBrainRuns: a run would drive the character beside the brain, so dungeon_run
// refuses after its preflight and sends no start line; brain_stop lets it through.
func TestServeDungeonRunRefusesWhileTheBrainRuns(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveCommander = dungeonRunScene("running")
	defer f.close()
	a, steps := dungeonRunDaemon(t, f)
	defer func() {
		a.stop(t)
		f.wait(t)
	}()
	var bs brain.Status
	json.Unmarshal(a.mustCall(t, "brain_start", map[string]any{"strategies": []string{"frost_mage"}}), &bs)
	if !bs.Running {
		t.Fatalf("brain_start: %+v", bs)
	}
	a.mustFail(t, "dungeon_run", map[string]any{"plan": "ragefire_chasm", "lead_bot": "Tanka"}, -32003, "brain_start is driving the character")
	for _, ln := range f.serveTBLines() {
		if strings.HasPrefix(ln, ".tb run start") {
			t.Fatalf("a run started while the brain ran: %q\n%s", ln, steps.joined())
		}
	}
	a.mustCall(t, "brain_stop", nil)
	var out ServeDungeonRun
	json.Unmarshal(a.mustCall(t, "dungeon_run", map[string]any{"plan": "ragefire_chasm", "lead_bot": "Tanka"}), &out)
	if len(out.Sent) != 1 || !strings.HasPrefix(out.Sent[0], ".tb run start Tanka ragefire_chasm") {
		t.Fatalf("dungeon_run after brain_stop: %q\n%s", out.Sent, steps.joined())
	}
}

// TestBrainCastOutlivesTheTickBudget: the server answers a cast when its own cast time has run out, which can be
// longer than the brain's three-second action budget. The adapter gives the cast the port's own wait, so a cast
// the tick's deadline runs out on is still a success, not an error held against the spell.
func TestBrainCastOutlivesTheTickBudget(t *testing.T) {
	f, s := portSession(t, 116)
	f.castSpell = 116
	f.castGoDelay = 400 * time.Millisecond
	var once sync.Once
	f.beforeWait = func(time.Time) { once.Do(func() { time.Sleep(120 * time.Millisecond) }) }
	g := directBrainGame(s)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := g.Cast(ctx, 116, g.guids.brain(f.target)); err != nil {
		t.Fatalf("a cast answered after the tick's budget: %v", err)
	}
	if !f.castSeen {
		t.Fatal("the cast sent nothing")
	}
}

// TestBrainCastEndsWhenTheBrainStops: the adapter's cast outlives the tick's budget, but not the brain. The
// brain's stop ends the port's wait at once even when the tick's deadline already ran out first (the deadline
// the cast deliberately ignores), so brain_stop neither stalls on the cast nor leaves it to the server.
func TestBrainCastEndsWhenTheBrainStops(t *testing.T) {
	b := &serveBrain{casts: make(map[uint64]context.CancelFunc)}
	waiting := make(chan struct{})
	game := &brainGame{brain: b}
	game.call = func(ctx context.Context, _ func(*session) (any, error)) (any, error) {
		close(waiting)
		<-ctx.Done() // the port's wait: only the cast's own context ends it
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- game.Cast(ctx, 116, 0) }()
	<-ctx.Done() // the tick's budget runs out while the cast waits
	<-waiting
	b.cancelCasts()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a stopped cast answered %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the cast outlived brain_stop")
	}
	if _, ok := b.casts[0]; ok {
		t.Fatal("the finished cast stayed registered")
	}
}

// TestCastContextEndsOnExplicitCancel: an explicit cancel (brain_stop, the daemon ending) ends the cast's context
// at once, so the port stops waiting instead of running out its own bound.
func TestCastContextEndsOnExplicitCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c, done := castContext(ctx)
	defer done()
	cancel()
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("an explicit cancel did not end the cast's context")
	}
	if !errors.Is(c.Err(), context.Canceled) {
		t.Fatalf("the cast's context ended with %v", c.Err())
	}
}

// TestCastContextIgnoresATickDeadline: the brain's DoTimeout is a tick budget, not the server's cast time, so a
// tick whose deadline ran out does not end the cast's context.
func TestCastContextIgnoresATickDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	c, done := castContext(ctx)
	defer done()
	<-ctx.Done()
	select {
	case <-c.Done():
		t.Fatalf("the tick's deadline ended the cast's context (%v)", c.Err())
	case <-time.After(50 * time.Millisecond):
	}
}
