//go:build cgo

package navmesh

// The runtime walk's goal snap: a walk goal that is not on the navmesh is moved to the nearest walkable
// point within 4 yd round and 6 yd up or down, the point's own floor first, so a stand computed a little
// off the floor (the 2026-12-02 Wailing Caverns stop) is walked to instead of ending the walk.

import (
	"math"
	"testing"

	"github.com/pjerra/forever-agent/internal/navmesh/navfixture"
)

func snapPlanner(t *testing.T, polys []navfixture.Poly) *Planner {
	t.Helper()
	p := NewForeverPlanner(navfixture.WriteForeverDir(t, 70, polys, nil), nil)
	t.Cleanup(p.Close)
	return p
}

// TestPathToSnappedTakesAGoalOffTheMeshTwoYardsAboveTheFloor: a goal 3.5 yd outside the floor and 2 yd
// above it is outside the server's own 3 x 5 x 3 lookup, so PathTo answers none; PathToSnapped moves it to
// the floor's edge and walks there.
func TestPathToSnappedTakesAGoalOffTheMeshTwoYardsAboveTheFloor(t *testing.T) {
	p := snapPlanner(t, []navfixture.Poly{navfixture.Square(10, 10, 50, 50, 0)})
	from := Vec3{20, 20, 0}
	to := Vec3{53.5, 20, 2}
	strict, err := p.PathTo(70, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if strict.Kind != RouteNone {
		t.Fatalf("PathTo %s %s; want none: the goal stands 3.5 yd outside the server's 3 x 5 x 3 yd box", strict.Kind, strict.Reason)
	}
	r, err := p.PathToSnapped(70, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != RouteComplete {
		t.Fatalf("PathToSnapped %s %s; want complete to the snapped floor point", r.Kind, r.Reason)
	}
	if d := dist2D(r.End, Vec3{50, 20, 0}); d > 0.1 {
		t.Fatalf("the route ends at %s, want the square's edge near (50, 20, 0)", fmtVec(r.End))
	}
	want := float32(math.Sqrt(3.5*3.5 + 2*2))
	if math.Abs(float64(r.GoalSnapped-want)) > 0.05 {
		t.Fatalf("GoalSnapped = %.2f yd, want %.2f (3.5 yd round, 2 yd up)", r.GoalSnapped, want)
	}
	if r.EndDistance > 0.1 {
		t.Fatalf("EndDistance = %.2f; want 0: the route was planned to the snapped point", r.EndDistance)
	}
}

// TestPathToSnappedStopsWithNoneWhenNoFloorIsInReach: no walkable polygon inside 4 yd round and 6 yd up or
// down keeps PathTo's answer.
func TestPathToSnappedStopsWithNoneWhenNoFloorIsInReach(t *testing.T) {
	p := snapPlanner(t, []navfixture.Poly{navfixture.Square(10, 10, 50, 50, 0)})
	r, err := p.PathToSnapped(70, Vec3{20, 20, 0}, Vec3{80, 20, 2})
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != RouteNone {
		t.Fatalf("PathToSnapped %s %s; want none: no floor within 4 yd round and 6 yd up", r.Kind, r.Reason)
	}
	if r.GoalSnapped != 0 {
		t.Fatalf("GoalSnapped = %.2f; want 0 for a goal that was not moved", r.GoalSnapped)
	}
}

// TestPathToSnappedDoesNotTakeADiagonalCorner: Detour's search box is square, so a floor whose nearest point
// stands 4.95 yd away diagonally is inside the box but outside the 4 yd round reach, and is not taken.
func TestPathToSnappedDoesNotTakeADiagonalCorner(t *testing.T) {
	p := snapPlanner(t, []navfixture.Poly{navfixture.Square(10, 10, 50, 50, 0)})
	r, err := p.PathToSnapped(70, Vec3{20, 20, 0}, Vec3{53.5, 53.5, 2})
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != RouteNone {
		t.Fatalf("PathToSnapped %s to %s; want none: the corner stands 4.95 yd round, outside the 4 yd reach", r.Kind, fmtVec(r.End))
	}
}

// TestPathToSnappedPrefersTheGoalOwnFloor: of two floors inside the box, the one level with the goal (within
// a yard) wins over a nearer one a floor above, so a stand does not snap up through a hole.
func TestPathToSnappedPrefersTheGoalOwnFloor(t *testing.T) {
	p := snapPlanner(t, []navfixture.Poly{
		navfixture.Square(10, 10, 19.8, 30, 3.6), // the floor above: 3.2 yd round, 1.6 yd up
		navfixture.Square(26.6, 10, 36, 30, 2.0), // the goal's own floor: 3.6 yd round, level
	})
	from := Vec3{15, 20, 3.6}
	to := Vec3{23, 20, 2}
	r, err := p.PathToSnapped(70, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if d := dist2D(r.End, Vec3{26.6, 20, 2}); d > 0.1 {
		t.Fatalf("the goal snapped to %s, want the level floor at (26.6, 20, 2): the floor above is nearer in 3-D but not on the goal's floor", fmtVec(r.End))
	}
	if math.Abs(float64(r.GoalSnapped-3.6)) > 0.05 {
		t.Fatalf("GoalSnapped = %.2f yd, want 3.6", r.GoalSnapped)
	}
}
