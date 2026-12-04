package driver

// A walk goal the navmesh had to snap is logged once per plan, so a run's trace names the point it really
// walked to instead of the plan's.

import (
	"context"
	"math"
	"testing"

	"github.com/pjerra/forever-agent/internal/navmesh"
)

// TestPlayLogsAGoalSnappedToTheMesh: the walker reports the snapped goal and the run records
// "goal snapped <d> yd", with the asked point, the point it walked to and the leg.
func TestPlayLogsAGoalSnappedToTheMesh(t *testing.T) {
	rig := newPlayRig(t, func(f *PlayFake) {
		f.PathFunc = func(from, to Vec3) navmesh.Route {
			return navmesh.Route{
				Kind: navmesh.RouteComplete, GoalSnapped: 2.2, Corners: 2, Start: from, End: to,
				Points: []Vec3{from, to}, Length: float32(dist3(from, to)),
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want clear", res.Stop, res.Clear)
	}
	evs := playTraceEvents(t, res, "goal_snapped")
	if len(evs) == 0 {
		t.Fatalf("no goal_snapped event; the walked-to point is not in the trace")
	}
	// The travel walk to the portal is snapped too; read the leg's own walk.
	var d map[string]any
	for _, e := range evs {
		if leg, _ := e.D["leg"].(string); leg == "one" {
			d = e.D
			break
		}
	}
	if d == nil {
		t.Fatalf("no goal_snapped event for leg one; %d snaps were logged", len(evs))
	}
	if text, _ := d["text"].(string); text != "goal snapped 2.2 yd" {
		t.Fatalf("text = %q, want \"goal snapped 2.2 yd\"", text)
	}
	if yd, _ := d["yd"].(float64); math.Abs(yd-2.2) > 1e-6 {
		t.Fatalf("yd = %v, want 2.2", d["yd"])
	}
	if to, _ := d["to_x"].(float64); to != 40 {
		t.Fatalf("to_x = %v, want 40 (the leg's end)", d["to_x"])
	}
	if at, _ := d["at_x"].(float64); at != 40 {
		t.Fatalf("at_x = %v, want 40 (the snapped point the walker answered)", d["at_x"])
	}
}
