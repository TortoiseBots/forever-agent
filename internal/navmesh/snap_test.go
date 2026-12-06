//go:build cgo

package navmesh

// The runtime walk's goal snap: a route goal that is not on the navmesh is moved to the nearest walkable
// point within 4 yd round and 6 yd up or down, the point's own floor first, so a stand computed a little
// off the floor is walked to instead of ending the walk. The snap is not a floor finder: the 2026-12-02
// Wailing Caverns stand stood over the cave's hole, no floor lies in the box, and the plan's approach row
// is what saved that walk (TestForeverRealMap43WailingCavernsStand).

import (
	"math"
	"os"
	"path/filepath"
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
	from := Vec3{30, 20, 2.0} // on the goal's own floor: the walk the snap asks for must exist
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

// TestPathToSnappedRefusesAPointInAnAvoidBox: the nearest point of the floor stands inside a plan avoid box (a box
// far smaller than the polygon's AvoidShare, so SetAvoid does not mark the polygon), and no other floor is within
// reach: the goal is not walked to, which is the old answer (none), never the ground the plan says kills.
func TestPathToSnappedRefusesAPointInAnAvoidBox(t *testing.T) {
	p := snapPlanner(t, []navfixture.Poly{navfixture.Square(10, 10, 50, 50, 0)})
	p.SetAvoid(70, []Box{{Min: Vec3{49, 21, -1}, Max: Vec3{51, 23, 1}}})
	r, err := p.PathToSnapped(70, Vec3{20, 20, 0}, Vec3{53.5, 22, 2})
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != RouteNone || r.GoalSnapped != 0 {
		t.Fatalf("PathToSnapped %s to %s (snapped %.2f); want none: the nearest floor point is inside the avoid box", r.Kind, fmtVec(r.End), r.GoalSnapped)
	}
}

// TestPathToSnappedTriesTheNextNearestOutsideAnAvoidBox: the nearest floor point lies in an avoid box and the next
// nearest does not; the walk goes to the second one, on the polygon beside it.
func TestPathToSnappedTriesTheNextNearestOutsideAnAvoidBox(t *testing.T) {
	p := snapPlanner(t, []navfixture.Poly{
		navfixture.Square(10, 10, 30, 30, 0),
		navfixture.Square(30, 10, 50, 30, 0),
	})
	p.SetAvoid(70, []Box{{Min: Vec3{28, 29.5, -1}, Max: Vec3{29.5, 30.5, 1}}})
	r, err := p.PathToSnapped(70, Vec3{20, 20, 0}, Vec3{29, 33.5, 2})
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != RouteComplete {
		t.Fatalf("PathToSnapped %s %s; want complete to the next nearest floor point", r.Kind, r.Reason)
	}
	if d := dist2D(r.End, Vec3{30, 30, 0}); d > 0.1 {
		t.Fatalf("the goal snapped to %s, want (30, 30, 0): the nearest point is inside the avoid box", fmtVec(r.End))
	}
	if want := float32(math.Sqrt(1 + 3.5*3.5 + 2*2)); math.Abs(float64(r.GoalSnapped-want)) > 0.05 {
		t.Fatalf("GoalSnapped = %.2f yd, want %.2f", r.GoalSnapped, want)
	}
}

// TestPathToSnappedRefusesAPointItCannotReach: a floor point within 4 yd whose polygon is not path-connected to the
// walker's (a gap the mesh has no link across) is not taken; the goal keeps the old answer, none.
func TestPathToSnappedRefusesAPointItCannotReach(t *testing.T) {
	p := snapPlanner(t, []navfixture.Poly{
		navfixture.Square(10, 10, 26, 30, 0),
		navfixture.Square(34, 10, 50, 30, 0),
	})
	from := Vec3{20, 20, 0}
	to := Vec3{30.9, 20, 2} // 3.1 yd from the far floor, so the server's own box puts the goal off the mesh
	strict, err := p.PathTo(70, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if strict.Kind != RouteNone {
		t.Fatalf("PathTo %s %s; want none: the goal stands 3.1 yd off the far floor", strict.Kind, strict.Reason)
	}
	r, err := p.PathToSnapped(70, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != RouteNone || r.GoalSnapped != 0 {
		t.Fatalf("PathToSnapped %s to %s (snapped %.2f); want none: the point is across a gap the walker cannot cross", r.Kind, fmtVec(r.End), r.GoalSnapped)
	}
}

// wc43Mmaps is the Wailing Caverns (map 43) Forever mmaps folder, or a skip: the real tiles are never committed.
func wc43Mmaps(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("FOREVER_MMAPS_DIR")
	if dir == "" {
		t.Skip("set FOREVER_MMAPS_DIR to a Forever mmaps folder holding map 43 to run the real-tile test")
	}
	if _, err := os.Stat(filepath.Join(dir, "0043.mmap")); err != nil {
		t.Skipf("%s: %v", dir, err)
	}
	if tiles, _ := filepath.Glob(filepath.Join(dir, "0043_*.mmtile")); len(tiles) == 0 {
		t.Skipf("%s: no map 43 tiles", dir)
	}
	return dir
}

// TestForeverRealMap43WailingCavernsStand replays the 2026-12-02 live stop on the server's own map 43 tiles: the
// stand the pull computed for leg anacondra_b, (64.9, 233.5, -91.0), is not on the navmesh and stands over the first
// cave's hole, so no floor lies in the snap's box either and PathToSnapped keeps the strict answer, none. The plan's
// approach point for that group (44.95, 214.36, -87.82, added for this stop) is on the mesh, and the walk from it to
// the pack is complete: the plan row is what saves that walk, not the snap, and the snap never invents a floor.
func TestForeverRealMap43WailingCavernsStand(t *testing.T) {
	p := NewForeverPlanner(wc43Mmaps(t), nil)
	defer p.Close()
	from := Vec3{44.95, 214.36, -87.82}
	to := Vec3{64.9, 233.5, -91.0}
	strict, err := p.PathTo(43, from, to)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("strict: %s, %d points, reason %q", strict.Kind, len(strict.Points), strict.Reason)
	if strict.Kind != RouteNone {
		t.Fatalf("PathTo %s to the live stop's stand %s; want none: the stand is off the mesh", strict.Kind, fmtVec(to))
	}
	if _, ok, err := p.Nearest(43, to); err != nil || ok {
		t.Fatalf("Nearest to the live stop's stand: found %v, err %v; want no floor within 4 yd round and 6 yd up or down", ok, err)
	}
	r, err := p.PathToSnapped(43, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != RouteNone || r.GoalSnapped != 0 {
		t.Fatalf("PathToSnapped %s to %s (snapped %.2f); want none: no floor lies in the snap's box", r.Kind, fmtVec(r.End), r.GoalSnapped)
	}
	pack := Vec3{47, 230.1, -88.2}
	walk, err := p.PathTo(43, from, pack)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("approach to the pack: %s, %d points, reason %q", walk.Kind, len(walk.Points), walk.Reason)
	if walk.Kind != RouteComplete {
		t.Fatalf("PathTo from the plan's approach %s to the pack %s: %s %s; want complete", fmtVec(from), fmtVec(pack), walk.Kind, walk.Reason)
	}
}
