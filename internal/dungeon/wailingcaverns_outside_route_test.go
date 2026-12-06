package dungeon

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/pjerra/forever-agent/internal/navmesh"
)

// The Wailing Caverns graveyard walk on the real ForeverCore v16 tiles: the entrance graveyard on map 1 has no route
// to the portal in one query (the plateau and the pit bowl are separate mesh components), and the plan's
// outside_route carries the seam point that joins them. Every hop the run walks is pinned here: the first route may
// end on its point (a mesh seam, an arrival), every middle hop is held to the same rule, and the hop to the portal
// must be complete because the entrance trigger is taken from the portal's reach.
//
// The tiles are never committed: set FOREVER_MMAPS_DIR to a folder holding 0001.mmap and the map's tiles (the CI
// navmesh job and the build VM do). Without them, or in a build without cgo, the test skips.
func TestWailingCavernsOutsideRouteOnForeverNavmesh(t *testing.T) {
	dir := os.Getenv("FOREVER_MMAPS_DIR")
	if dir == "" {
		t.Skip("set FOREVER_MMAPS_DIR to a Forever mmaps folder holding map 1 to run the real-tile test")
	}
	if _, err := os.Stat(filepath.Join(dir, "0001.mmap")); err != nil {
		t.Skipf("%s: %v", dir, err)
	}
	p := loadPlan(t, wailingPlan)
	if p.Portal == nil || p.Portal.Map != 1 {
		t.Fatalf("the plan's portal is %+v; want the entrance trigger on map 1", p.Portal)
	}
	if len(p.OutsideRoute) == 0 {
		t.Fatal("the plan carries no outside_route: the graveyard cannot walk to the portal without one")
	}
	pl := navmesh.NewForeverPlanner(dir, nil)
	defer pl.Close()

	// The revive the live run saw (job B, 2026-12-05): the server put the leader back at this graveyard.
	grave := navmesh.Vec3{-790.2, -2366.7, 92.0}
	portal := navmesh.Vec3{float32(p.Portal.X), float32(p.Portal.Y), float32(p.Portal.Z)}
	direct, err := pl.PathTo(1, grave, portal)
	if errors.Is(err, navmesh.ErrNoEngine) {
		t.Skip("built without cgo: no navmesh engine")
	}
	if err != nil {
		t.Fatal(err)
	}
	if direct.Kind == navmesh.RouteComplete {
		t.Fatal("the direct graveyard -> portal route is complete: the plan's outside_route is unnecessary")
	}

	// TRAVEL walks the first step-wise point with the route-goal snap (PathToSnapped) and accepts a route that ends
	// on the point; either answer is the arrival the seam gives.
	first := navmesh.Vec3{p.OutsideRoute[0].X, p.OutsideRoute[0].Y, p.OutsideRoute[0].Z}
	if walk, err := pl.PathToSnapped(1, grave, first); err != nil {
		t.Fatalf("PathToSnapped to the first step-wise point: %v", err)
	} else if walk.Kind != navmesh.RouteComplete {
		if len(walk.Points) == 0 || wcDist(walk.Points[len(walk.Points)-1], first) > 2 {
			t.Errorf("TRAVEL's route goal to the first step-wise point is %s and ends short of it: the walk would stop", walk.Kind)
		}
	}

	from := grave
	for i, pt := range append(append([]Point(nil), p.OutsideRoute...), p.Portal.Point) {
		to := navmesh.Vec3{pt.X, pt.Y, pt.Z}
		route, err := pl.PathTo(1, from, to)
		if err != nil {
			t.Fatalf("hop %d %v: %v", i, to, err)
		}
		if len(route.Points) == 0 {
			t.Fatalf("hop %d %v: no points (%s %s)", i, to, route.Kind, route.Reason)
		}
		end := route.Points[len(route.Points)-1]
		left := wcDist(end, to)
		switch {
		case i == len(p.OutsideRoute):
			if route.Kind != navmesh.RouteComplete {
				t.Errorf("the portal hop is %s (%s): the run cannot take the entrance from %.1f yd short",
					route.Kind, route.Reason, left)
			}
		case route.Kind != navmesh.RouteComplete && left > 2:
			// A mesh seam: a route that ends on its point is the arrival the walk itself accepts.
			t.Errorf("hop %d to %v is %s and ends %.1f yd short (want a complete route or one that ends on the point)",
				i, to, route.Kind, left)
		}
		t.Logf("hop %d -> %.1f %.1f %.1f: %s, %d corners, ends %.1f yd short",
			i, to[0], to[1], to[2], route.Kind, route.Corners, left)
		from = end
	}
}

// wcDist is the 3-D distance between two navmesh points.
func wcDist(a, b navmesh.Vec3) float64 {
	dx, dy, dz := float64(a[0]-b[0]), float64(a[1]-b[1]), float64(a[2]-b[2])
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}
