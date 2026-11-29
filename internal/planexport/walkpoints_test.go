package planexport

// The walk points of a Forever plan: the route the run walks and the stand it computes for a pack or boss the plan gives no
// approach point for (the first live Wailing Caverns run stopped on one, 2026-11-29).

import (
	"math"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
)

// fakeSnapper answers as the server's lookup does for a floor at z=0: a point within the box lands on (x, y, 0); a point in
// holes is off the mesh, and a point outside a hole is placed at (x, y, 0) whatever its Z.
type fakeSnapper struct {
	holes  map[[2]float32]bool
	missed map[[2]float32]bool // holes the check asked about
}

func (f *fakeSnapper) Snap(_ uint32, p dungeon.Point) (dungeon.Point, bool, error) {
	k := [2]float32{p.X, p.Y}
	if f.holes[k] {
		if f.missed == nil {
			f.missed = map[[2]float32]bool{}
		}
		f.missed[k] = true
		return dungeon.Point{}, false, nil
	}
	return dungeon.Point{X: p.X, Y: p.Y, Z: 0}, true, nil
}

// walkPlan is a plan with one leg, a via and a to, one pack with an approach, one without and a boss without one.
func walkPlan(t *testing.T) *dungeon.Plan {
	t.Helper()
	p := &dungeon.Plan{
		Name:     "walktest",
		Map:      43,
		Entrance: dungeon.Point{X: 0, Y: 0, Z: 0},
		Legs: []dungeon.Leg{{
			Name: "one",
			Via:  []dungeon.Waypoint{{Point: dungeon.Point{X: 0, Y: 50, Z: 0}}},
			To:   dungeon.Point{X: 0, Y: 100, Z: 0},
			PullGroups: []dungeon.PullGroup{
				{
					Entries:   []uint32{1},
					Positions: []dungeon.Point{{X: 0, Y: 140, Z: 0}},
				},
				{
					Entries:   []uint32{2},
					Positions: []dungeon.Point{{X: 100, Y: 140, Z: 0}},
					Approach: []dungeon.Point{
						{X: 100, Y: 100, Z: 0},
						{X: 100, Y: 120, Z: 0},
					},
				},
			},
			Boss: &dungeon.Boss{Entry: 3, Position: dungeon.Point{X: 50, Y: 200, Z: 0}},
		}},
	}
	return p
}

// TestForeverWalkPointsListsTheRunsRoute: the order is the run's (via, to, each pack, the boss), a pack with an approach
// point is fought from the last one, and a pack or boss without one gets the run's own stand, marked computed.
func TestForeverWalkPointsListsTheRunsRoute(t *testing.T) {
	got := ForeverWalkPoints(walkPlan(t))
	want := []struct {
		part     string
		point    [2]float32
		stand    bool
		computed bool
	}{
		{"via 0", [2]float32{0, 50}, false, false},
		{"to", [2]float32{0, 100}, false, false},
		{"pull group 1 stand", [2]float32{0, 119}, true, true}, // 21 yd from the pack, on the line from y 100
		{"pull group 2 approach 1", [2]float32{100, 100}, false, false},
		{"pull group 2 approach 2", [2]float32{100, 120}, true, false},
		{"boss stand", [2]float32{61.1, 182.2}, true, true},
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

// TestCheckWalkPointsRejectsWhatTheServerCannotPlace: a hole under a computed stand fails (the live run's stop), an authored
// point must stand on the floor its lookup finds, and a computed stand is judged by the lookup alone (its Z is interpolated
// on the line from the party, so a stand floating above the floor still walks).
func TestCheckWalkPointsRejectsWhatTheServerCannotPlace(t *testing.T) {
	p := walkPlan(t)
	// The computed stand of pack 1 lands at (0, 120): a hole there is the live failure.
	nav := &fakeSnapper{holes: map[[2]float32]bool{{0, 119}: true}}
	issues, err := CheckWalkPoints(p, nav)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Part != "pull group 1 stand" || issues[0].Computed != true {
		t.Fatalf("issues %v, want one 'pull group 1 stand' computed issue", issues)
	}
	if !nav.missed[[2]float32{0, 119}] {
		t.Errorf("the check did not ask the lookup for the computed stand (0, 119)")
	}

	// A plan-given point whose floor is 10 yd below: a walk point takes 3.
	p = walkPlan(t)
	p.Legs[0].PullGroups[1].Approach[1].Z = 10
	issues, err = CheckWalkPoints(p, &fakeSnapper{})
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Part != "pull group 2 approach 2" || issues[0].Computed {
		t.Fatalf("issues %v, want one authored 'pull group 2 approach 2' issue", issues)
	}
	if issues[0].DZ != 10 {
		t.Errorf("dz %.1f, want 10", issues[0].DZ)
	}

	// A computed stand 10 yd above its floor is left alone: the run's own standoff interpolates Z down a slope.
	p = walkPlan(t)
	p.Legs[0].Boss.Position = dungeon.Point{X: 50, Y: 200, Z: 40}
	issues, err = CheckWalkPoints(p, &fakeSnapper{})
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range issues {
		if is.Part == "boss stand" {
			t.Errorf("a computed boss stand 10 yd above the floor was flagged: %v", is)
		}
	}
}

// TestCheckWalkPointsAsksEveryWalkPoint: the check walks every point the run does, not only the pack stands.
func TestCheckWalkPointsAsksEveryWalkPoint(t *testing.T) {
	p := walkPlan(t)
	nav := &fakeSnapper{holes: map[[2]float32]bool{{100, 100}: true}}
	issues, err := CheckWalkPoints(p, nav)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].Part != "pull group 2 approach 1" {
		t.Fatalf("issues %v, want the via/approach hole at (100, 100)", issues)
	}
	if !nav.missed[[2]float32{100, 100}] {
		t.Errorf("looked up %v, want the hole at 100 100", nav.missed)
	}
}
