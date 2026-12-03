package world

// The `.combatstop <name>` line's boundary (PR #347 round 11). The core's
// HandleCombatStopCommand runs CombatStop on the player the line names, and any
// player online can be named, so the raw gm method holds the named form to the
// trial's scope like `.revive <name>` and the unit hands: the session's own
// character, or a unit the runner registered through trial_units. The trials
// bench ends a bench character's fight with this line through the GM guard.

import (
	"testing"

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
