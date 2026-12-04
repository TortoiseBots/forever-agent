package driver

// A walk goal the navmesh had to snap is logged once per plan, so a run's trace names the point it really
// walked to instead of the plan's.

import (
	"context"
	"math"
	"testing"

	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/tactics"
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
	// Read the leg's own walk (the travel walk to the portal is strict and logs no snap).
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

// TestPlayLegWalkAsksTheGoalPlanner: the leg's walk is a route goal, so it asks Walker.PathGoal. The strict walker
// calls this leg's end off the mesh and the goal planner walks there; a walk switched back to Walker.Path stops the
// run at walk:none instead of clearing.
func TestPlayLegWalkAsksTheGoalPlanner(t *testing.T) {
	rig := newPlayRig(t, func(f *PlayFake) {
		legEnd := Vec3{40, 0, 0}
		f.PathFunc = func(from, to Vec3) navmesh.Route {
			if dist3(to, legEnd) < 0.01 {
				return navmesh.Route{Kind: navmesh.RouteNone, Reason: "goal (40, 0, 0) is not on the navmesh"}
			}
			return straightRoute(from, to)
		}
		f.PathGoalFunc = func(from, to Vec3) navmesh.Route {
			if dist3(to, legEnd) < 0.01 {
				r := straightRoute(from, to)
				r.GoalSnapped = 1.5
				return r
			}
			return straightRoute(from, to)
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !res.Clear || res.Stop != "clear" {
		t.Fatalf("stop = %q clear = %v; want clear: the leg's walk is a route goal", res.Stop, res.Clear)
	}
	if rig.fake.PathGoalCalls == 0 {
		t.Fatal("the leg's walk never asked Walker.PathGoal")
	}
}

// TestPlayReachableKeepsTheStrictPath: reachable is the pull's own question about a unit, not a route goal: an off-mesh
// unit stays unreachable even when the goal planner would snap it, and the strict route is the one asked.
func TestPlayReachableKeepsTheStrictPath(t *testing.T) {
	p, fake, _ := tacticsMoveOutRig(t, tacticsBossPlan(), func(f *PlayFake) {
		f.PathFunc = func(from, to Vec3) navmesh.Route {
			return navmesh.Route{Kind: navmesh.RouteNone, Reason: "goal is not on the navmesh"}
		}
		f.PathGoalFunc = func(from, to Vec3) navmesh.Route { return straightRoute(from, to) }
	})
	fake.SelfPos = Vec3{60, 0, 0}
	p.refreshSelf()
	if p.reachable(Vec3{63.5, 0, 0}) {
		t.Fatal("reachable said a unit 3.5 yd off the mesh is reachable; the goal planner's snap is not the answer")
	}
	if fake.PathCalls == 0 || fake.PathGoalCalls != 0 {
		t.Fatalf("routes asked: strict %d, goal %d; want the strict route only", fake.PathCalls, fake.PathGoalCalls)
	}
}

// TestPlaySightStandKeepsTheStrictPath: sightStand measures along the path to the skull, a unit: it asks the strict
// route even when the goal planner would answer, so a stand is never computed from a snap toward the unit.
func TestPlaySightStandKeepsTheStrictPath(t *testing.T) {
	p, fake, _ := tacticsMoveOutRig(t, tacticsBossPlan(), func(f *PlayFake) {
		f.SightFunc = func(from, to Vec3) bool { return true }
		f.PathFunc = func(from, to Vec3) navmesh.Route { return straightRoute(from, to) }
		f.PathGoalFunc = func(from, to Vec3) navmesh.Route {
			return navmesh.Route{Kind: navmesh.RouteNone, Reason: "goal is not on the navmesh"}
		}
	})
	p.ports.Sight = fake
	fake.SelfPos = Vec3{60, 0, 0}
	p.refreshSelf()
	if _, ok := p.sightStand(Vec3{70, 0, 0}); !ok {
		t.Fatal("sightStand gave up with a strict route in hand")
	}
	if fake.PathGoalCalls != 0 {
		t.Fatalf("sightStand asked the goal planner %d time(s); want the strict route only", fake.PathGoalCalls)
	}
}

// TestPlayMoveOutAsksTheGoalPlanner: the move-out point is a stand, a route goal: a leaveCast switched back to
// Walker.Path would skip the move as "path" even though the goal planner answers.
func TestPlayMoveOutAsksTheGoalPlanner(t *testing.T) {
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{
		{Cast: &tactics.SpellRef{ID: fireNovaID}, Yards: 8},
	}}
	guid := fightGUID(80)
	p, fake, _ := tacticsMoveOutRig(t, plan, func(f *PlayFake) {
		f.PathFunc = func(from, to Vec3) navmesh.Route {
			return navmesh.Route{Kind: navmesh.RouteNone, Reason: "goal is not on the navmesh"}
		}
		f.PathGoalFunc = func(from, to Vec3) navmesh.Route { return straightRoute(from, to) }
	})
	fake.SelfPos = Vec3{60, 0, 0}
	fake.AddUnit(castUnit(guid))
	p.skull = guid
	if left, tried := p.moveOut(context.Background(), fake.Units()); !left || !tried {
		t.Fatalf("moveOut = left %v tried %v; want the goal planner's route walked", left, tried)
	}
	if fake.PathGoalCalls == 0 {
		t.Fatal("the move-out never asked Walker.PathGoal")
	}
}
