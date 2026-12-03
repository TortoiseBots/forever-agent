package world

// The `.combatstop <name>` line's boundary (PR #347 round 11). The core's
// HandleCombatStopCommand runs CombatStop on the player the line names, and any
// player online can be named, so the raw gm method holds the named form to the
// trial's scope like `.revive <name>` and the unit hands: the session's own
// character, or a unit the runner registered through trial_units. The trials
// bench ends a bench character's fight with this line through the GM guard.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/rpc"
)

// Without the test-bench flag the named combat stop is refused like every unit
// line, and nothing is sent.
func TestServeRawGMCombatStopNeedsTheBench(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemon(t, f, steps)
	waitServeUnits(t, a)
	a.mustFail(t, "gm", map[string]any{"text": ".combatstop Nobody"}, rpc.CodeForbidden, "--allow-gm-units")
	f.mu.Lock()
	lines := append([]string(nil), f.serveGMLines...)
	f.mu.Unlock()
	if len(lines) != 0 {
		t.Fatalf("a refused combat stop sent %v", lines)
	}
	a.stop(t)
	f.wait(t)
}

// With the bench flag, a combat stop that names a player the session does not
// hold (no own character, no registered trial unit) is refused and sends
// nothing, the same as the unit hands refuse a unit outside the trial.
func TestServeRawGMCombatStopHoldsTheTrialScope(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveSelectionEcho = true
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemonTuned(t, f, steps, func(cfg *ServeConfig) { cfg.AllowGMUnits = true })
	waitServeUnits(t, a)
	a.mustFail(t, "gm", map[string]any{"text": ".combatstop Nobody"}, rpc.CodeForbidden, "names a player other than this session's character")
	a.mustFail(t, "gm", map[string]any{"text": ".COMBAT Nobody"}, rpc.CodeForbidden, "names a player other than this session's character")
	f.mu.Lock()
	lines := append([]string(nil), f.serveGMLines...)
	f.mu.Unlock()
	if len(lines) != 0 {
		t.Fatalf("a refused combat stop sent %v", lines)
	}
	a.stop(t)
	f.wait(t)
}

// The ALLOWED case through the socket: with --allow-gm-units the session's own
// character is named by `.combatstop <name>` (no registration needed, the
// bench ends its own fight at setup before any unit is registered) and the
// line goes out through the same serveGMResult command channel as every GM
// hand: the answer's Sent and the server's received GM lines both carry it.
func TestServeRawGMCombatStopOwnCharacterGoesOut(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveSelectionEcho = true
	defer f.close()
	steps := &stepLog{}
	a := startServeDaemonTuned(t, f, steps, func(cfg *ServeConfig) { cfg.AllowGMUnits = true })
	waitServeUnits(t, a)
	var st struct {
		Character string `json:"character"`
	}
	json.Unmarshal(a.mustCall(t, "status", nil), &st)
	if st.Character == "" {
		t.Fatal("status has no character name")
	}
	var out ServeCommand
	json.Unmarshal(a.mustCall(t, "gm", map[string]any{"text": ".combatstop " + st.Character}), &out)
	want := ".combatstop " + st.Character
	if !strings.EqualFold(out.Sent, want) {
		t.Fatalf("the own character's combat stop sent %q, want %q", out.Sent, want)
	}
	f.mu.Lock()
	lines := append([]string(nil), f.serveGMLines...)
	f.mu.Unlock()
	found := false
	for _, ln := range lines {
		if strings.EqualFold(ln, want) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the server never received %q: %q", want, lines)
	}
	a.stop(t)
	f.wait(t)
}

// The unit boundary of the named combat stop, without a socket: a player the
// runner registered through trial_units (the bench's own bot) is allowed, the
// session's own character needs no registration, an unregistered player and a
// creature are refused, and the bench flag is the outer wall.
func TestServeGMCombatStopUnitAllowsTheRegisteredBot(t *testing.T) {
	s := newSession(Options{}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	self := wire.GUID{Low: 0x11, High: 0x0100000000000000}
	bot := wire.GUID{Low: 0x33, High: 0x0100000000000000}
	stranger := wire.GUID{Low: 0x44, High: 0x0100000000000000}
	s.self, s.selfSeen = self, true
	st := &serveState{allowGMUnits: true, gmUnits: map[wire.GUID]struct{}{bot: {}}}
	st.install(s, 1)

	player := func(g wire.GUID) *objects.Object { return &objects.Object{GUID: g, Type: objects.TypePlayer} }
	if err := s.serveGMCombatStopUnit(player(self), "gm"); err != nil {
		t.Fatalf("the session's own character was refused: %v", err)
	}
	if err := s.serveGMCombatStopUnit(player(bot), "gm"); err != nil {
		t.Fatalf("a player registered through trial_units was refused: %v", err)
	}
	var re *rpc.Error
	err := s.serveGMCombatStopUnit(player(stranger), "gm")
	if !errors.As(err, &re) || re.Code != rpc.CodeForbidden || !strings.Contains(re.Message, "did not register") {
		t.Fatalf("an unregistered player answered %v, want the typed refusal", err)
	}
	err = s.serveGMCombatStopUnit(&objects.Object{GUID: wire.GUID{Low: 0x55}, Type: objects.TypeUnit}, "gm")
	if !errors.As(err, &re) || re.Code != rpc.CodeForbidden || !strings.Contains(re.Message, "not a player") {
		t.Fatalf("a creature answered %v, want the typed refusal", err)
	}
	st.allowGMUnits = false
	if err := s.serveGMCombatStopUnit(player(bot), "gm"); err == nil {
		t.Fatal("a daemon without --allow-gm-units allowed a combat stop")
	}
}
