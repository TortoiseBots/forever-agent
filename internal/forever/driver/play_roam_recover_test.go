package driver

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

// The roaming boss (a leg boss with a patrol) and the recovery after a release the server answers by reviving the
// character alive outside. The plans are hand-made, like the fight round's: no real names or positions.

// playRoamPlan is playFightPlan without its pack, with a boss that walks 60 -> 70 -> 80 and back.
func playRoamPlan() *dungeon.Plan {
	p := playFightPlan()
	p.Legs[0].PullGroups = nil
	p.Legs[0].Boss = &dungeon.Boss{
		Entry: 200, Position: dungeon.Point{X: 60}, WaitS: 2,
		Patrol: &dungeon.Patrol{
			Entries: []uint32{200}, PeriodS: 30,
			Path: []dungeon.Point{{X: 60}, {X: 70}, {X: 80}},
		},
	}
	return p
}

// playRoamTwoLegPlan adds a second leg with a stationary boss after the roaming one.
func playRoamTwoLegPlan() *dungeon.Plan {
	p := playRoamPlan()
	p.Legs = append(p.Legs, dungeon.Leg{
		Name: "two",
		To:   dungeon.Point{X: 100},
		Boss: &dungeon.Boss{Entry: 300, Position: dungeon.Point{X: 100}},
	})
	return p
}

// TestPlayRoamingBossSeenInTheWaitIsPulled: a boss with a patrol that the wait's first look shows is pulled at his
// point as before, and the leg's boss is not missed.
func TestPlayRoamingBossSeenInTheWaitIsPulled(t *testing.T) {
	rig := newPlayFightRig(t, playRoamPlan(), func(f *PlayFake) { f.SpawnBosses() })
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want clear\n%s", res.Stop, res.Clear, strings.Join(res.States, " "))
	}
	if evs := playTraceEvents(t, res, "boss_missed"); len(evs) != 0 {
		t.Fatalf("boss_missed events = %v; want none", evs)
	}
	if !res.Summary.Bosses["200"] {
		t.Fatalf("bosses = %v; want 200 dead", res.Summary.Bosses)
	}
}

// TestPlayRoamingBossSeenOnTheSweepIsPulledThere: the wait never shows the boss; the sweep walks the patrol path and
// the boss, standing on its third point, is pulled there.
func TestPlayRoamingBossSeenOnTheSweepIsPulledThere(t *testing.T) {
	added := false
	rig := newPlayFightRig(t, playRoamPlan(), func(f *PlayFake) {
		third := Vec3{80, 0, 0}
		f.OnUnits = func(f *PlayFake) {
			if added || f.SelfMap != f.Route.Map {
				return
			}
			if dist3(f.SelfPos, third) <= 0.5 {
				f.AddUnit(Unit{GUID: fightGUID(7), Entry: 200, Pos: third})
				added = true
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !added {
		t.Fatal("the sweep never reached the patrol's third point")
	}
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want clear: the sweep found the boss\n%s", res.Stop, res.Clear, strings.Join(res.States, " "))
	}
	if evs := playTraceEvents(t, res, "boss_missed"); len(evs) != 0 {
		t.Fatalf("boss_missed events = %v; want none", evs)
	}
}

// TestPlayRoamingBossMissedRunsOn: a boss the wait and the whole sweep never show is boss_missed; the leg counts him
// not killed and the run goes on to the next leg's boss, and the clear stays false.
func TestPlayRoamingBossMissedRunsOn(t *testing.T) {
	rig := newPlayFightRig(t, playRoamTwoLegPlan(), func(f *PlayFake) {
		// Only the second leg's boss stands in the view.
		f.AddUnit(Unit{GUID: fightGUID(9), Entry: 300, Pos: Vec3{100, 0, 0}})
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "bosses-alive" || res.Clear {
		t.Fatalf("stop = %q clear = %v; want bosses-alive and no clear at the end", res.Stop, res.Clear)
	}
	evs := playTraceEvents(t, res, "boss_missed")
	if len(evs) != 1 {
		t.Fatalf("boss_missed events = %v; want one", evs)
	}
	d := evs[0].D
	if d["entry"] != float64(200) || d["swept_points"] != float64(5) {
		t.Fatalf("boss_missed = %v; want entry 200 swept over 5 points", d)
	}
	if waited, _ := d["waited_s"].(float64); waited <= 0 {
		t.Fatalf("boss_missed waited_s = %v; want the wait and the sweep's time", d["waited_s"])
	}
	if res.Summary.Bosses["200"] || !res.Summary.Bosses["300"] {
		t.Fatalf("bosses = %v; want 200 not killed and 300 killed", res.Summary.Bosses)
	}
	if n := strings.Count(strings.Join(res.States, " "), "LEG_WALK"); n < 2 {
		t.Fatalf("states = %q; want the run to walk on to the second leg", strings.Join(res.States, " "))
	}
	if !strings.Contains(strings.Join(res.States, " "), "BOSS") || !strings.Contains(strings.Join(res.States, " "), "DONE") {
		t.Fatalf("states = %q; want the second leg's boss walked and the run finished", strings.Join(res.States, " "))
	}
}

// TestPlayBossWithoutPatrolStillStops: a boss with no patrol and no unit in view keeps today's stop bosses-alive.
func TestPlayBossWithoutPatrolStillStops(t *testing.T) {
	plan := playFightPlan()
	plan.Legs[0].PullGroups = nil
	plan.Legs[0].Boss.WaitS = 1
	rig := newPlayFightRig(t, plan, nil)
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "bosses-alive" {
		t.Fatalf("stop = %q; want bosses-alive", res.Stop)
	}
	if evs := playTraceEvents(t, res, "boss_missed"); len(evs) != 0 {
		t.Fatalf("boss_missed events = %v; want none without a patrol", evs)
	}
}

// aliveReleaseRig is a fight rig whose character dies in the fight and whose release the server answers by reviving it
// ALIVE at the graveyard (an instance's entrance graveyard). path answers the walker.
func aliveReleaseRig(t *testing.T, plan *dungeon.Plan, path func(from, to Vec3) navmesh.Route, mut func(*PlayFake)) *playRig {
	t.Helper()
	ticks := 0
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.ReleaseAlive = true
		if mut != nil {
			mut(f)
		}
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks == 2 {
				f.SelfPhase = PhaseDead
			}
		}
		if path != nil {
			f.PathFunc = path
		}
	})
	rig.cfg.Out = t.TempDir()
	rig.cfg.Limits.RezHold = 40 * time.Second
	return rig
}

// TestPlayAliveReleaseWalksAndEnters: the release revives the character alive outside, and the run neither ghost-walks
// nor waits for the bots at the portal: it records revived_outside, walks to the portal as a living character, takes
// the entrance and carries on.
func TestPlayAliveReleaseWalksAndEnters(t *testing.T) {
	portal := Vec3{100, 0, 0}
	var aliveWalks []Vec3
	rig := aliveReleaseRig(t, playFightPlan(), nil, func(f *PlayFake) {
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if f.SelfMap == 1 && f.SelfPhase == PhaseAlive {
				aliveWalks = append(aliveWalks, to)
			}
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !rig.fake.Released {
		t.Fatalf("the character never released (stop %q)", res.Stop)
	}
	evs := playTraceEvents(t, res, "revived_outside")
	if len(evs) != 1 {
		t.Fatalf("revived_outside events = %v; want one", evs)
	}
	if m, _ := evs[0].D["map"].(float64); m != 1 {
		t.Fatalf("revived_outside map = %v; want the portal's map", evs[0].D["map"])
	}
	if len(aliveWalks) == 0 || dist3(aliveWalks[len(aliveWalks)-1], portal) > 0.5 {
		t.Fatalf("alive walks = %v; want a walk to the portal with the character alive", aliveWalks)
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken again after the revive", rig.fake.Triggers)
	}
	if res.Stop == "recover:path" {
		t.Fatal("the alive character's walk ended recover:path")
	}
	if evs := playTraceEvents(t, res, "revived"); len(evs) != 0 {
		t.Fatalf("revived events = %v; want none: the release already revived it", evs)
	}
	if evs := playTraceEvents(t, res, "ghost_path_failed"); len(evs) != 0 {
		t.Fatalf("ghost_path_failed events = %v; want none", evs)
	}
}

// TestPlayAliveReleaseWalksTheOutsideRoute: the plan's outside_route points are walked in order, before the portal, by
// an alive character walking back in.
func TestPlayAliveReleaseWalksTheOutsideRoute(t *testing.T) {
	plan := playFightPlan()
	plan.OutsideRoute = []dungeon.Point{{X: 90}, {X: 95}}
	var aliveWalks []Vec3
	rig := aliveReleaseRig(t, plan, nil, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if f.Released && f.SelfMap == 1 && f.SelfPhase == PhaseAlive {
				aliveWalks = append(aliveWalks, to)
			}
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop == "recover:path" {
		t.Fatal("the alive character's outside route ended recover:path")
	}
	want := []Vec3{{90, 0, 0}, {95, 0, 0}, {100, 0, 0}}
	if len(aliveWalks) != len(want) {
		t.Fatalf("alive walks = %v; want %v", aliveWalks, want)
	}
	for i := range want {
		if dist3(aliveWalks[i], want[i]) > 0.5 {
			t.Fatalf("alive walks = %v; want %v", aliveWalks, want)
		}
	}
}

// TestPlayAliveReleasePartialReachEnters: an alive character's route that ends within the portal's reach sends the
// entrance trigger instead of stopping recover:path.
func TestPlayAliveReleasePartialReachEnters(t *testing.T) {
	portal := Vec3{100, 0, 0}
	rig := aliveReleaseRig(t, playFightPlan(), func(from, to Vec3) navmesh.Route {
		if to == portal && f1(from, to) > 1 {
			end := Vec3{to[0] + 1, to[1], to[2]}
			return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, end}, Start: from, End: end}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Start: from, End: to}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop == "recover:path" {
		t.Fatal("the alive walk ended recover:path although it stopped within the portal's reach")
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken from the route's end", rig.fake.Triggers)
	}
}

// TestPlayAliveReleasePartialFarStops: an alive character whose route ends away from the portal stops recover:path,
// and the event says the character was alive and how many points the route carried.
func TestPlayAliveReleasePartialFarStops(t *testing.T) {
	portal := Vec3{100, 0, 0}
	rig := aliveReleaseRig(t, playFightPlan(), func(from, to Vec3) navmesh.Route {
		if to == portal && f1(from, to) > 1 {
			end := Vec3{to[0] + 60, to[1], to[2]}
			return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, end}, Start: from, End: end}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Start: from, End: to}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "recover:path" {
		t.Fatalf("stop = %q; want recover:path", res.Stop)
	}
	evs := playTraceEvents(t, res, "ghost_path_failed")
	if len(evs) != 1 {
		t.Fatalf("ghost_path_failed events = %v; want one", evs)
	}
	if alive, _ := evs[0].D["alive"].(bool); !alive {
		t.Fatalf("ghost_path_failed = %v; want alive true", evs[0].D)
	}
	if pts, _ := evs[0].D["route_points"].(float64); pts != 2 {
		t.Fatalf("ghost_path_failed route_points = %v; want 2", evs[0].D["route_points"])
	}
}

// TestPlayGhostPartialReachEnters: the ghost's own partial route is unchanged except that an end within the portal's
// reach is an arrival; the entrance trigger then revives it.
func TestPlayGhostPartialReachEnters(t *testing.T) {
	portal := Vec3{100, 0, 0}
	rig := ghostPathRig(t, func(from, to Vec3) navmesh.Route {
		if to == portal && f1(from, to) > 20 {
			end := Vec3{to[0] + 1, to[1], to[2]}
			return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, end}, Start: from, End: end}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Start: from, End: to}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop == "recover:path" {
		t.Fatal("the ghost's partial route ended recover:path although it stopped within the portal's reach")
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the ghost taken in from the route's end", rig.fake.Triggers)
	}
}

// f1 is the horizontal distance between two points (the tests' route filter reads only that).
func f1(a, b Vec3) float64 {
	dx, dy := float64(a[0]-b[0]), float64(a[1]-b[1])
	return math.Sqrt(dx*dx + dy*dy)
}

// TestPlayTravelWalksTheOutsideRoute: TRAVEL walks the plan's outside_route points in order before the portal, as the
// recovery does.
func TestPlayTravelWalksTheOutsideRoute(t *testing.T) {
	plan := playPlan()
	plan.OutsideRoute = []dungeon.Point{{X: 50}, {X: 80}}
	var walks []Vec3
	route := mustPlayRoute(t, plan)
	rig := newPlayRigOn(t, route, func(f *PlayFake) {
		f.SelfPos = Vec3{40, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if f.SelfMap == 1 && !f.Released {
				walks = append(walks, to)
			}
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	want := []Vec3{{50, 0, 0}, {80, 0, 0}, {100, 0, 0}}
	if len(walks) != len(want) {
		t.Fatalf("walks = %v; want %v", walks, want)
	}
	for i := range want {
		if dist3(walks[i], want[i]) > 0.5 {
			t.Fatalf("walks = %v; want %v", walks, want)
		}
	}
}

// TestPlayAliveReleaseReplansPartialRoute: an alive character's partial route is walked to its end and replanned from
// there, as the ghost walk does, and the run reaches the portal.
func TestPlayAliveReleaseReplansPartialRoute(t *testing.T) {
	portal := Vec3{100, 0, 0}
	aliveRoutes := 0
	rig := aliveReleaseRig(t, playFightPlan(), func(from, to Vec3) navmesh.Route {
		if to == portal && f1(from, to) > 1 {
			aliveRoutes++
			if aliveRoutes == 1 {
				mid := Vec3{from[0] + (to[0]-from[0])/2, from[1] + (to[1]-from[1])/2, from[2]}
				return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, mid}, Start: from, End: mid}
			}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Start: from, End: to}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop == "recover:path" {
		t.Fatal("the alive character's partial route ended recover:path; want it replanned")
	}
	if aliveRoutes != 2 {
		t.Fatalf("the alive route was planned %d times; want the partial one and the replan", aliveRoutes)
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken after the replan", rig.fake.Triggers)
	}
}

// TestPlayAliveReleaseWaitsForLateRevive: the server's revive lands a poll or two after the release; the run waits for
// the answer before choosing alive over ghost, records revived_outside and walks back alive.
func TestPlayAliveReleaseWaitsForLateRevive(t *testing.T) {
	rig := aliveReleaseRig(t, playFightPlan(), nil, func(f *PlayFake) {
		f.ReleaseAlive = true
		f.ReviveAfter = 2 * time.Second
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !rig.fake.Released {
		t.Fatalf("the character never released (stop %q)", res.Stop)
	}
	if evs := playTraceEvents(t, res, "revived_outside"); len(evs) != 1 {
		t.Fatalf("revived_outside events = %v; want one: the late revive is alive outside", evs)
	}
	if evs := playTraceEvents(t, res, "revived"); len(evs) != 0 {
		t.Fatalf("revived events = %v; want none: the release already revived it alive", evs)
	}
	if res.Stop == "recover:path" {
		t.Fatal("the alive character's walk ended recover:path after the late revive")
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken again after the late revive", rig.fake.Triggers)
	}
}

// TestPlayAliveReviveInsideIsNotOutside: an alive character the release leaves on the instance's own map was not
// revived outside, so the run records no revived_outside.
func TestPlayAliveReviveInsideIsNotOutside(t *testing.T) {
	plan := playFightPlan()
	plan.Portal.Map = plan.Map
	rig := aliveReleaseRig(t, plan, nil, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if evs := playTraceEvents(t, res, "revived_outside"); len(evs) != 0 {
		t.Fatalf("revived_outside events = %v; want none on the instance's own map", evs)
	}
}

// TestPlayBossPullResetsTheSweep: the sweep state is spent once a boss is pulled, so a fight that resets waits for him
// at his point again instead of resuming the sweep.
func TestPlayBossPullResetsTheSweep(t *testing.T) {
	rig := newPlayFightRig(t, playRoamPlan(), nil)
	p := newPlayRun(rig.route, rig.ports, rig.cfg)
	p.bossSweepOn, p.bossSweepLeg = true, 0
	if got := p.bossPull(Unit{GUID: fightGUID(7), Entry: 200, Pos: Vec3{80}}); got != StatePull {
		t.Fatalf("bossPull = %q; want %q", got, StatePull)
	}
	if p.bossSweepOn {
		t.Fatal("the sweep is still on after the pull; a reset boss must wait again")
	}
}

// TestPlayAliveReleasePartialOffCenterTrigger: the plan's portal point may stand off the trigger's centre
// (portal.center), because only a walkable point can be walked to. The reach a partial route's end is judged by is then
// measured from the centre: an end inside portal.radius of the point but outside the trigger is no arrival, and one
// inside the reach that remains is.
func TestPlayAliveReleasePartialOffCenterTrigger(t *testing.T) {
	portal := Vec3{100, 0, 0}
	plan := playFightPlan()
	plan.Portal.Reach = 13
	plan.Portal.Center = &dungeon.Point{X: 107} // 7 yd off the point: 6 yd around the point is inside the trigger
	for _, c := range []struct {
		name  string
		off   float32
		enter bool
	}{
		{"inside the trigger", 5, true},
		{"outside the trigger", 10, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := aliveReleaseRig(t, plan, func(from, to Vec3) navmesh.Route {
				if to == portal && f1(from, to) > 1 {
					end := Vec3{to[0] + c.off, to[1], to[2]}
					return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, end}, Start: from, End: end}
				}
				return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Start: from, End: to}
			}, nil)
			res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
			if c.enter {
				if res.Stop == "recover:path" {
					t.Fatal("the walk ended recover:path although its end was inside the trigger")
				}
				if rig.fake.Triggers < 2 {
					t.Fatalf("triggers = %d; want the entrance taken from the trigger", rig.fake.Triggers)
				}
				return
			}
			if res.Stop != "recover:path" {
				t.Fatalf("stop = %q; want recover:path: the end %g yd from the point is outside the trigger", res.Stop, c.off)
			}
		})
	}
}

// TestPlayAliveReleasePartialWithinTriggerReachEnters: a partial route that ends inside the plan's portal.radius is an
// arrival, even when it is further than PlayArriveYd from the portal's centre: the trigger fires from its reach.
func TestPlayAliveReleasePartialWithinTriggerReachEnters(t *testing.T) {
	portal := Vec3{100, 0, 0}
	plan := playFightPlan()
	plan.Portal.Reach = 10
	rig := aliveReleaseRig(t, plan, func(from, to Vec3) navmesh.Route {
		if to == portal && f1(from, to) > 1 {
			end := Vec3{to[0] + 6, to[1], to[2]}
			return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, end}, Start: from, End: end}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Start: from, End: to}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop == "recover:path" {
		t.Fatal("the walk ended recover:path although its end was inside the trigger's reach")
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken from the trigger's reach", rig.fake.Triggers)
	}
	if evs := playTraceEvents(t, res, "ghost_path_failed"); len(evs) != 0 {
		t.Fatalf("ghost_path_failed events = %v; want none", evs)
	}
}
