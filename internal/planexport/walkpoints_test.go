package planexport

// The walk points of a Forever plan: the route the run walks and the stand it computes for a pull group the plan gives no
// approach point for (the first live Wailing Caverns run stopped on one, 2026-11-29). The check asks the run's own route
// (navmesh.Planner.PathTo: nd_route, the client's poly lookup and FAR_FROM_POLY rule) on synthetic Forever tiles, so a
// point the client stops on fails here the way the live walk does.

import (
	"math"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/navmesh/navfixture"
)

// walkPlanner is a Forever planner on the given polygons of map 43. The polygons lie in the one 533-yd tile around (0, 0).
func walkPlanner(t *testing.T, polys []navfixture.Poly) *navmesh.Planner {
	t.Helper()
	pl := navmesh.NewForeverPlanner(navfixture.WriteForeverDir(t, 43, polys, nil), nil)
	t.Cleanup(pl.Close)
	return pl
}

// walkFloor is a 200 x 200 yd floor at z=0: every point of walkPlan is on it.
func walkFloor() []navfixture.Poly {
	return []navfixture.Poly{navfixture.Square(0, 0, 200, 200, 0)}
}

// walkGap is the floor with the 40 yd band y 40-120 cut out: the points of walkPlan that fall in it are off the mesh
// (farther than the server's 3 yd search box from either island).
func walkGap() []navfixture.Poly {
	return []navfixture.Poly{
		navfixture.Square(0, 0, 200, 40, 0),
		navfixture.Square(0, 120, 200, 200, 0),
	}
}

// walkPlan is a plan with one leg, a via and a to, one pack with no approach (its stand is the run's look point) and one
// with two approach points, and a boss with no approach: the run walks the boss's own position.
func walkPlan(t *testing.T) *dungeon.Plan {
	t.Helper()
	p := &dungeon.Plan{
		Name:     "walktest",
		Map:      43,
		Entrance: dungeon.Point{X: 20, Y: 20, Z: 0},
		Legs: []dungeon.Leg{{
			Name: "one",
			Via:  []dungeon.Waypoint{{Point: dungeon.Point{X: 20, Y: 30, Z: 0}}},
			To:   dungeon.Point{X: 20, Y: 36, Z: 0},
			PullGroups: []dungeon.PullGroup{
				{
					Entries:   []uint32{1},
					Positions: []dungeon.Point{{X: 20, Y: 100, Z: 0}},
				},
				{
					Entries:   []uint32{2},
					Positions: []dungeon.Point{{X: 100, Y: 160, Z: 0}},
					Approach: []dungeon.Point{
						{X: 100, Y: 150, Z: 0},
						{X: 100, Y: 130, Z: 0},
					},
				},
			},
			Boss: &dungeon.Boss{Entry: 3, Position: dungeon.Point{X: 140, Y: 160, Z: 0}},
		}},
	}
	return p
}

// TestForeverWalkPointsListsTheRunsRoute: the order is the run's (via, to, each pack, the boss's approach points and its
// position), a pack with an approach point is fought from the last one, and a pack without one gets the run's own stand,
// marked computed. The boss's position is a walk point of its own, as playRun.boss walks it after the approach points.
func TestForeverWalkPointsListsTheRunsRoute(t *testing.T) {
	p := walkPlan(t)
	p.Legs[0].Boss.Approach = []dungeon.Point{{X: 140, Y: 140, Z: 0}}
	got := ForeverWalkPoints(p)
	want := []struct {
		part     string
		point    [2]float32
		stand    bool
		computed bool
	}{
		{"via 0", [2]float32{20, 30}, false, false},
		{"to", [2]float32{20, 36}, false, false},
		{"pull group 1 stand", [2]float32{20, 79}, true, true}, // 21 yd from the pack, on the line from y 36
		{"pull group 2 approach 1", [2]float32{100, 150}, false, false},
		{"pull group 2 approach 2", [2]float32{100, 130}, true, false},
		{"boss approach 1", [2]float32{140, 140}, true, false},
		{"boss", [2]float32{140, 160}, false, false},
	}
	if len(got) != len(want) {
		for _, w := range got {
			t.Logf("walk point %s %.1f %.1f computed=%v", w.Part, w.Point.X, w.Point.Y, w.Computed)
		}
		t.Fatalf("%d walk points, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Part != w.part || got[i].Stand != w.stand || got[i].Computed != w.computed {
			t.Errorf("walk point %d: %s stand=%v computed=%v, want %s stand=%v computed=%v",
				i, got[i].Part, got[i].Stand, got[i].Computed, w.part, w.stand, w.computed)
		}
		if math.Abs(float64(got[i].Point.X-w.point[0])) > 0.2 || math.Abs(float64(got[i].Point.Y-w.point[1])) > 0.2 {
			t.Errorf("walk point %d (%s): %.1f %.1f, want %.1f %.1f", i, w.part, got[i].Point.X, got[i].Point.Y, w.point[0], w.point[1])
		}
	}
}

// TestForeverWalkPointsSkipsWhatTheRunDoesNotWalk: a via the plan marks needs_walk, an optional leg and a leg the export
// leaves out are not walk points (the run never sends the walk), so a hole under them is not a walk failure.
func TestForeverWalkPointsSkipsWhatTheRunDoesNotWalk(t *testing.T) {
	p := walkPlan(t)
	p.Legs[0].Via = nil
	p.Legs[0].NeedsWalk = true
	p.Legs[0].Optional = &dungeon.OptionalLeg{Item: 1, Name: "gong"}
	got := ForeverWalkPoints(p)
	if len(got) != 0 {
		t.Fatalf("%d walk points of an optional needs_walk leg, want none", len(got))
	}
}

// TestCheckWalkPointsRejectsWhatTheRunCannotWalk: a computed stand over a hole fails (the live failure), a point the run
// walks to fails when the client's route answers partial (the point more than 7 yd from the mesh), and a point 6 yd above
// the floor still passes: that is the client's own FAR_FROM_POLY rule, not the plan check's 3 yd floor rule.
func TestCheckWalkPointsRejectsWhatTheRunCannotWalk(t *testing.T) {
	// The stand the run computes for pack 1 lands at (20, 79); the 40 yd band y 40-120 is off the mesh.
	p := walkPlan(t)
	pl := walkPlanner(t, walkGap())
	check, err := CheckWalkPoints(p, pl)
	if err != nil {
		t.Fatal(err)
	}
	issues := check.Issues
	if len(issues) != 1 || issues[0].Part != "pull group 1 stand" || !issues[0].Computed {
		t.Fatalf("issues %v, want one 'pull group 1 stand' computed issue", issues)
	}
	// The client's own route to that stand is the one the live walk takes, so it must answer the stop.
	if route, err := pl.PathTo(43, walkVec(issues[0].Point), walkVec(issues[0].Point)); err != nil {
		t.Fatal(err)
	} else if route.Kind != navmesh.RouteNone {
		t.Errorf("the client's own route to the computed stand answers %s, want none", route.Kind)
	}

	// An authored point 8 yd above the floor: the client's route finds it in its 3 x 50 x 3 box, marks it partial (7 yd)
	// and the run stops `walk:partial`.
	p = walkPlan(t)
	p.Legs[0].PullGroups[1].Approach[1].Z = 8
	check, err = CheckWalkPoints(p, walkPlanner(t, walkFloor()))
	if err != nil {
		t.Fatal(err)
	}
	issues = check.Issues
	if len(issues) != 1 || issues[0].Part != "pull group 2 approach 2" || issues[0].Computed {
		t.Fatalf("issues %v, want one authored 'pull group 2 approach 2' issue", issues)
	}
	if issues[0].DZ != 8 {
		t.Errorf("dz %.1f, want 8", issues[0].DZ)
	}

	// 6 yd above the floor is inside FAR_FROM_POLY: the client walks it.
	p = walkPlan(t)
	p.Legs[0].PullGroups[1].Approach[1].Z = 6
	check, err = CheckWalkPoints(p, walkPlanner(t, walkFloor()))
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range check.Issues {
		if is.Part == "pull group 2 approach 2" {
			t.Errorf("a point 6 yd above the floor was flagged: %v", is)
		}
	}

	// The review's false negative: a computed stand in the 3 x 50 x 3 yd box (its x/y on the floor, its z 10 yd above
	// it) was placed by the polygon lookup and skipped because it was computed, while the client's route answers
	// partial there and the run stops. The pack at z 23 puts the look stand about 10 yd above the floor.
	p = walkPlan(t)
	p.Legs[0].PullGroups[0].Positions[0] = dungeon.Point{X: 20, Y: 66, Z: 23}
	check, err = CheckWalkPoints(p, walkPlanner(t, walkFloor()))
	if err != nil {
		t.Fatal(err)
	}
	issues = check.Issues
	if len(issues) != 1 || issues[0].Part != "pull group 1 stand" || !issues[0].Computed {
		t.Fatalf("issues %v, want the computed 'pull group 1 stand' over 7 yd above the floor", issues)
	}
	if issues[0].DZ < 9 || issues[0].DH > 0.5 {
		t.Errorf("the computed stand was flagged at dh %.1f dz %.1f, want about 10 yd up", issues[0].DH, issues[0].DZ)
	}
}

// TestCheckWalkPointsChecksTheBossPosition: the boss's own position is a walk point (playRun.boss walks it after the
// approach points); a boss whose position is off the mesh fails even though its approach point is on it.
func TestCheckWalkPointsChecksTheBossPosition(t *testing.T) {
	p := walkPlan(t)
	p.Legs[0].Boss.Approach = []dungeon.Point{{X: 140, Y: 140, Z: 0}}
	p.Legs[0].Boss.Position.Z = 12
	check, err := CheckWalkPoints(p, walkPlanner(t, walkFloor()))
	if err != nil {
		t.Fatal(err)
	}
	issues := check.Issues
	if len(issues) != 1 || issues[0].Part != "boss" || issues[0].Computed {
		t.Fatalf("issues %v, want one 'boss' issue", issues)
	}
}

// TestCheckWalkPointsAsksEveryWalkPoint: the check walks every point the run does, not only the pack stands.
func TestCheckWalkPointsAsksEveryWalkPoint(t *testing.T) {
	p := walkPlan(t)
	p.Legs[0].PullGroups[0].Approach = []dungeon.Point{{X: 20, Y: 30, Z: 0}} // pack 1's stand would land in the gap
	p.Legs[0].PullGroups[1].Approach = []dungeon.Point{{X: 100, Y: 60, Z: 0}}
	check, err := CheckWalkPoints(p, walkPlanner(t, walkGap()))
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Issues) != 1 || check.Issues[0].Part != "pull group 2 approach 1" {
		t.Fatalf("issues %v, want the approach hole at (100, 60)", check.Issues)
	}
}

// walkCorridor is two 40 x 40 yd islands, 160 yd apart: every point on either is on the mesh, and there is no route
// between them.
func walkCorridor() []navfixture.Poly {
	return []navfixture.Poly{
		navfixture.Square(0, 0, 40, 40, 0),
		navfixture.Square(0, 200, 40, 240, 0),
	}
}

// TestCheckWalkPointsChainsTheHopsLikeTheLiveRun: a corridor that breaks between two points that are each on the mesh
// fails. The walk starts at the plan's entrance (the live run's start) and asks one route per hop, from where the hop
// before ended; the round-3 check asked each point to itself, and both points of the break passed it.
func TestCheckWalkPointsChainsTheHopsLikeTheLiveRun(t *testing.T) {
	p := &dungeon.Plan{
		Name:     "corridor",
		Map:      43,
		Entrance: dungeon.Point{X: 20, Y: 20, Z: 0},
		Legs:     []dungeon.Leg{{Name: "one", To: dungeon.Point{X: 20, Y: 220, Z: 0}}},
	}
	pl := walkPlanner(t, walkCorridor())
	// Both points are on the mesh on their own: the point-to-itself check passed the break.
	for _, q := range []dungeon.Point{p.Entrance, p.Legs[0].To} {
		route, err := pl.PathTo(43, walkVec(q), walkVec(q))
		if err != nil {
			t.Fatal(err)
		}
		if route.Kind != navmesh.RouteComplete {
			t.Fatalf("the point %.0f %.0f %.0f is off the mesh on its own (%s): the fixture does not test the chain", q.X, q.Y, q.Z, route.Kind)
		}
	}
	check, err := CheckWalkPoints(p, pl)
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Issues) != 1 || check.Issues[0].Part != "to" {
		t.Fatalf("issues %v, want the one break between the islands at 'to'", check.Issues)
	}
	if check.Planned != 1 {
		t.Errorf("%d hops planned, want 1", check.Planned)
	}
}

// walkRouteRecorder answers every hop with a complete route that ends 1 yd past its goal, so the test can see which
// point the next hop starts from.
type walkRouteRecorder struct {
	calls [][2]navmesh.Vec3
}

func (r *walkRouteRecorder) PathTo(_ uint32, from, to navmesh.Vec3) (navmesh.Route, error) {
	r.calls = append(r.calls, [2]navmesh.Vec3{from, to})
	end := navmesh.Vec3{to[0] + 1, to[1], to[2]}
	return navmesh.Route{Kind: navmesh.RouteComplete, Start: from, End: end, Points: []navmesh.Vec3{from, end}}, nil
}

// TestCheckWalkPointsPlansFromWhereTheWalkEnded: the first hop starts at the plan's entrance (where the live run
// starts: route.Entrance), and every hop after it starts where the one before ended (route.End, the character's own
// position), not at the plan's point.
func TestCheckWalkPointsPlansFromWhereTheWalkEnded(t *testing.T) {
	p := &dungeon.Plan{
		Name:     "chain",
		Map:      43,
		Entrance: dungeon.Point{X: 0, Y: 0, Z: 0},
		Legs: []dungeon.Leg{{
			Name: "one",
			Via:  []dungeon.Waypoint{{Point: dungeon.Point{X: 10, Y: 0, Z: 0}}},
			To:   dungeon.Point{X: 20, Y: 0, Z: 0},
		}},
	}
	rec := &walkRouteRecorder{}
	check, err := CheckWalkPoints(p, rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Issues) != 0 {
		t.Fatalf("issues %v, want none on the recorder's complete routes", check.Issues)
	}
	want := [][2]navmesh.Vec3{
		{{0, 0, 0}, {10, 0, 0}},
		{{11, 0, 0}, {20, 0, 0}},
	}
	if len(rec.calls) != len(want) {
		t.Fatalf("%d path calls %v, want %d", len(rec.calls), rec.calls, len(want))
	}
	for i := range want {
		if rec.calls[i] != want[i] {
			t.Errorf("path call %d = %v, want %v (the hop starts where the one before ended)", i, rec.calls[i], want[i])
		}
	}
}

// TestCheckWalkPointsMarksTheUnplannedHops: the check lists the hops the run does not path instead of walking them:
// the plan's check_skip, a direct waypoint, a gm_cross, and a point inside the run's arrival radius. Each continues
// the chain from the plan's point, so the hop after it is still checked.
func TestCheckWalkPointsMarksTheUnplannedHops(t *testing.T) {
	mk := func(w dungeon.Waypoint) *dungeon.Plan {
		return &dungeon.Plan{
			Name:     "exempt",
			Map:      43,
			Entrance: dungeon.Point{X: 10, Y: 10, Z: 0},
			Legs: []dungeon.Leg{{
				Name: "one",
				Via:  []dungeon.Waypoint{w},
				To:   dungeon.Point{X: 60, Y: 50, Z: 0},
			}},
		}
	}
	tests := []struct {
		name     string
		via      dungeon.Waypoint
		wantHop  WalkHop
		wantPart string
		planned  int
	}{
		{"a check_skip hop", dungeon.Waypoint{Point: dungeon.Point{X: 50, Y: 50}, Direct: true, CheckSkip: "a gap the mesh cannot judge"}, WalkSkip, "via 0", 1},
		{"a direct hop", dungeon.Waypoint{Point: dungeon.Point{X: 50, Y: 50}, Direct: true}, WalkDirect, "via 0", 1},
		{"a gm_cross", dungeon.Waypoint{Point: dungeon.Point{X: 50, Y: 50}, Direct: true, GMCross: true}, WalkGM, "via 0", 1},
		{"a point inside the arrival radius", dungeon.Waypoint{Point: dungeon.Point{X: 11, Y: 11}}, WalkPath, "via 0", 1},
	}
	for _, tc := range tests {
		check, err := CheckWalkPoints(mk(tc.via), walkPlanner(t, walkFloor()))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(check.Issues) != 0 {
			t.Errorf("%s: issues %v, want none", tc.name, check.Issues)
		}
		if len(check.Exempt) != 1 || check.Exempt[0].Part != tc.wantPart || check.Exempt[0].Hop != tc.wantHop {
			t.Fatalf("%s: exempt %+v, want one %s hop at %s", tc.name, check.Exempt, tc.name, tc.wantPart)
		}
		if check.Planned != tc.planned {
			t.Errorf("%s: %d hops planned, want %d (the hop after the exempt one is still checked)", tc.name, check.Planned, tc.planned)
		}
	}
}

// TestCheckWalkPointsFromAGroupWithNoStandChecksTheRest: a pull group whose stand the run does not emit (the leg's to
// stands inside the look's standoff, so the run stays where it is) has no walk point of its own. A run placed at that
// group must still be checked from the next point on: the boss here stands over the gap, and its hop fails. Before the
// fix the label the check waited for never appeared, so every point after the start was skipped and the check passed.
func TestCheckWalkPointsFromAGroupWithNoStandChecksTheRest(t *testing.T) {
	p := &dungeon.Plan{
		Name:     "nostand",
		Map:      43,
		Entrance: dungeon.Point{X: 0, Y: 0, Z: 0},
		Legs: []dungeon.Leg{{
			Name: "one",
			To:   dungeon.Point{X: 0, Y: 0, Z: 0},
			PullGroups: []dungeon.PullGroup{{
				Entries:   []uint32{1},
				Positions: []dungeon.Point{{X: 0, Y: 5, Z: 0}},
			}},
			Boss: &dungeon.Boss{Entry: 2, Position: dungeon.Point{X: 0, Y: 100, Z: 0}},
		}},
	}
	if got := ForeverWalkPoints(p); len(got) != 3 {
		t.Fatalf("walk points %v, want the to, the group's stand candidate (not walked) and the boss", got)
	}
	group := 0
	check, err := CheckWalkPointsAt(p, walkPlanner(t, walkGap()), 0, &group, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Issues) != 1 || check.Issues[0].Part != "boss" {
		t.Fatalf("issues %v want the boss hop from the gather spot to fail: the check skipped every point after the start", check.Issues)
	}
}

// TestCheckWalkPointsFromAGroupWhoseStandTheFullPlanSkips: the full-plan walk walks nowhere for group 2 because its own
// cursor (group 1's approach) already stands inside the look's standoff of group 2's pack, so the group carries its stand
// candidate unwalked. A run placed at group 2 starts at the leg's to, far from the pack: the run computes a stand there
// and walks to it, so the check must plan that hop too (two hops here: the gather spot to the stand, then the boss).
func TestCheckWalkPointsFromAGroupWhoseStandTheFullPlanSkips(t *testing.T) {
	p := &dungeon.Plan{
		Name:     "skippedstand",
		Map:      43,
		Entrance: dungeon.Point{X: 0, Y: 0, Z: 0},
		Legs: []dungeon.Leg{{
			Name: "one",
			To:   dungeon.Point{X: 0, Y: 0, Z: 0},
			PullGroups: []dungeon.PullGroup{
				{Entries: []uint32{1}, Positions: []dungeon.Point{{X: 0, Y: 100, Z: 0}},
					Approach: []dungeon.Point{{X: 0, Y: 95, Z: 0}}},
				{Entries: []uint32{2}, Positions: []dungeon.Point{{X: 0, Y: 102, Z: 0}}},
			},
			Boss: &dungeon.Boss{Entry: 3, Position: dungeon.Point{X: 0, Y: 200, Z: 0}},
		}},
	}
	candidate := false
	for _, w := range ForeverWalkPoints(p) {
		if w.Part == "pull group 2 stand" {
			candidate = true
		}
	}
	if !candidate {
		t.Fatalf("the full plan keeps no stand candidate for group 2")
	}
	group := 1
	check, err := CheckWalkPointsAt(p, walkPlanner(t, walkFloor()), 0, &group, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Issues) != 0 {
		t.Fatalf("issues %v, want none on a flat floor", check.Issues)
	}
	if check.Planned != 2 {
		t.Fatalf("%d hops planned, want the gather spot to the stand and the stand to the boss", check.Planned)
	}
}

// TestCheckWalkPointsChecksALaterGroupStandTheFullRunSkips: the full run walks nowhere for group 2 (group 1's stand
// stands within the look's standoff of its pack), but a run placed at group 1 ends its first hop 21 yd off the pack's
// line and still needs a stand for group 2. The candidate must stay in the list so that hop is planned; before the fix
// no point existed for group 2 and the partial check planned one hop fewer than the live run walks.
func TestCheckWalkPointsChecksALaterGroupStandTheFullRunSkips(t *testing.T) {
	p := &dungeon.Plan{
		Name:     "laterstand",
		Map:      43,
		Entrance: dungeon.Point{X: 0, Y: 0, Z: 0},
		Legs: []dungeon.Leg{{
			Name: "one",
			To:   dungeon.Point{X: 0, Y: 0, Z: 0},
			PullGroups: []dungeon.PullGroup{
				{Entries: []uint32{1}, Positions: []dungeon.Point{{X: 0, Y: 102, Z: 0}}},
				{Entries: []uint32{2}, Positions: []dungeon.Point{{X: 0, Y: 60, Z: 0}}},
			},
		}},
	}
	group := 0
	check, err := CheckWalkPointsAt(p, &bendRouter{}, 0, &group, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Issues) != 0 {
		t.Fatalf("issues %v, want none on complete routes", check.Issues)
	}
	if check.Planned != 2 {
		t.Fatalf("%d hops planned, want the gather spot to group 1's stand and that stand to group 2's", check.Planned)
	}
}

// bendRouter answers every path with a route that bends 40 yd aside of the straight line: the gather path is longer, so
// its standoff point is not the straight line's.
type bendRouter struct{ calls []navmesh.Vec3 }

func (r *bendRouter) PathTo(_ uint32, from, to navmesh.Vec3) (navmesh.Route, error) {
	r.calls = append(r.calls, from)
	return navmesh.Route{Kind: navmesh.RouteComplete, Start: from, End: to,
		Points: []navmesh.Vec3{from, {from[0] + 40, from[1], from[2]}, to}}, nil
}

// TestCheckWalkPointsGathersOnTheRunsPath: the commander brings the party to the gather spot along its own route, not
// the straight line (dungeon.GatherSpot's path). The first hop must start where that route puts the party: here the bend
// moves the gather spot 20 yd aside of the straight line's.
func TestCheckWalkPointsGathersOnTheRunsPath(t *testing.T) {
	p := &dungeon.Plan{
		Name:     "bend",
		Map:      43,
		Entrance: dungeon.Point{X: 0, Y: 0, Z: 0},
		Legs: []dungeon.Leg{{
			Name: "one",
			To:   dungeon.Point{X: 0, Y: 0, Z: 0},
			PullGroups: []dungeon.PullGroup{{
				Entries:   []uint32{1},
				Positions: []dungeon.Point{{X: 0, Y: 102, Z: 0}},
			}},
		}},
	}
	nav := &bendRouter{}
	group := 0
	check, err := CheckWalkPointsAt(p, nav, 0, &group, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(nav.calls) == 0 {
		t.Fatal("no path was asked for")
	}
	if from := nav.calls[len(nav.calls)-1]; from[0] < 5 {
		t.Fatalf("the first hop starts at %.1f %.1f, the straight line's gather spot; want the route's", from[0], from[1])
	}
	if check.Planned != 1 {
		t.Fatalf("%d hops planned, want the gather spot to the stand on a complete route", check.Planned)
	}
}

// TestWalkGatherPathNilRouter: a nil router (a check that has no tiles to plan the gather spot on) answers no path, so
// GatherSpot falls back to the straight line, instead of dereferencing it.
func TestWalkGatherPathNilRouter(t *testing.T) {
	var nav WalkRouter
	got := WalkGatherPath(nav, 43)(dungeon.Point{X: 1}, dungeon.Point{X: 2})
	if got != nil {
		t.Fatalf("points %v, want none", got)
	}
}

// swimWalk is a walk router that counts the route calls, so a test can see a swim hop was not planned. Every hop is
// complete at its goal.
type swimWalk struct{ calls int }

func (s *swimWalk) PathTo(_ uint32, _, to navmesh.Vec3) (navmesh.Route, error) {
	s.calls++
	return navmesh.Route{Kind: navmesh.RouteComplete, End: to}, nil
}

// TestCheckWalkPointsSkipsSwimPoints: a walk point that an exported row carries with FlagSwim (SwimPoints) is exempt with
// the swim reason and no route is planned for it: with AiPlayerbot.DungeonRunSwim = 1 the run swims the point at the
// surface, so the client's walk is not the route. The chain goes on from the swim point.
func TestCheckWalkPointsSkipsSwimPoints(t *testing.T) {
	p := walkPlan(t)
	swim := map[dungeon.Point]bool{p.Legs[0].To: true}
	walk := &swimWalk{}
	check, err := CheckWalkPointsAt(p, walk, 0, nil, swim)
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Issues) != 0 {
		t.Fatalf("issues %v, want none", check.Issues)
	}
	found := false
	for _, e := range check.Exempt {
		if e.Part == "to" {
			found = true
			if e.Reason != swimReason || e.Hop != WalkSwim {
				t.Fatalf("exempt %q: %q (hop %v), want the swim reason", e.Part, e.Reason, e.Hop)
			}
		}
	}
	if !found {
		t.Fatalf("the to point is not exempt: %v", check.Exempt)
	}
	if walk.calls != check.Planned {
		t.Fatalf("%d route calls, %d hops planned: the swim point was planned", walk.calls, check.Planned)
	}
}

// TestCheckWalkPointsPlansAPointNoRowFlags: a wet point the exported rows do not carry (a hold or a computed stand in
// water) is not a swim point, so its hop is still planned and judged.
func TestCheckWalkPointsPlansAPointNoRowFlags(t *testing.T) {
	p := walkPlan(t)
	walk := &swimWalk{}
	check, err := CheckWalkPointsAt(p, walk, 0, nil, map[dungeon.Point]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Issues) != 0 || walk.calls != check.Planned {
		t.Fatalf("%d calls, %d planned, issues %v", walk.calls, check.Planned, check.Issues)
	}
	for _, e := range check.Exempt {
		if e.Hop == WalkSwim {
			t.Fatalf("the %q hop is exempt as a swim point with no flagged row", e.Part)
		}
	}
}
