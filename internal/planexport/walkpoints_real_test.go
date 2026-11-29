package planexport

// The real ForeverCore tiles are never committed: set FOREVER_MMAPS_DIR to a folder holding 0043.mmap and the Wailing
// Caverns 0043_XX_YY.mmtile files and these tests run; without them they skip. They check the walk points of the
// Forever-exported plan on the tiles plan-scout --forever reads.

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

func wailingCavernsPlanner(t *testing.T) *navmesh.Planner {
	t.Helper()
	dir := os.Getenv("FOREVER_MMAPS_DIR")
	if dir == "" {
		t.Skip("set FOREVER_MMAPS_DIR to a Forever mmaps folder holding map 43 to run the real-data test")
	}
	if _, err := os.Stat(filepath.Join(dir, "0043.mmap")); err != nil {
		t.Skipf("%s: %v", dir, err)
	}
	pl := navmesh.NewForeverPlanner(dir, nil)
	t.Cleanup(pl.Close)
	return pl
}

func snapPoint(pl *navmesh.Planner, mapID uint32, p dungeon.Point) (dungeon.Point, bool, error) {
	v, ok, err := pl.Snap(mapID, navmesh.Vec3{p.X, p.Y, p.Z})
	return dungeon.Point{X: v[0], Y: v[1], Z: v[2]}, ok, err
}

// TestForeverWailingCavernsWalkPointsOnTheMesh: every walk point the plan's Forever run stands the party on is placed by the
// server's own polygon lookup, including the stand the run computes for each pull group and boss the plan gives no approach
// point for. The first live run (2026-11-29) stopped on such a stand, which this test now fails on.
func TestForeverWailingCavernsWalkPointsOnTheMesh(t *testing.T) {
	pl := wailingCavernsPlanner(t)
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	issues, err := CheckWalkPoints(p, snapNav{pl})
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range issues {
		t.Errorf("walk point %s is not on the navmesh: %s", is.Label(p.Name), is.Reason)
	}
	if len(issues) == 0 {
		t.Logf("%d walk points of %s are on the map %d navmesh", len(ForeverWalkPoints(p)), p.Name, p.Map)
	}
}

// TestForeverWailingCavernsRecordedLiveStand replays the first live proof's failed walk (2026-11-29): the party stood at
// -40.5 202.4 -95.5 and the run computed the stand -54.5 158.2 -92.8 for the pull group whose 3636 row stands at
// -60.8 138.2, where the server's lookup found no polygon in either of its boxes ("goal is not on the navmesh"). The plan
// must give that group a stand of its own, on the mesh: a run computes the default stand from wherever it stands, so no
// fixed plan point proves the one it computes.
func TestForeverWailingCavernsRecordedLiveStand(t *testing.T) {
	pl := wailingCavernsPlanner(t)
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	liveFrom := dungeon.Point{X: -40.5, Y: 202.4, Z: -95.5}
	recorded := dungeon.Point{X: -54.5, Y: 158.2, Z: -92.8}
	g := liveStandGroup(t, p)
	if len(g.Approach) == 0 {
		stand, ok := dungeon.DefaultLookPoint(liveFrom, dungeon.PackCentre(g))
		if !ok {
			t.Fatalf("the group of the 3636 row at -60.8 138.2 has no approach point and the run at %.1f %.1f %.1f computes no stand", liveFrom.X, liveFrom.Y, liveFrom.Z)
		}
		if d := math.Hypot(float64(stand.X-recorded.X), float64(stand.Y-recorded.Y)); d > 0.2 {
			t.Fatalf("the run's stand from the recorded position is %.1f %.1f, want the recorded %.1f %.1f", stand.X, stand.Y, recorded.X, recorded.Y)
		}
	}
	stand := liveStand(t, p, liveFrom, g)
	at, ok, err := snapPoint(pl, p.Map, stand)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("the stand %.1f %.1f %.1f for the 3636 row at -60.8 138.2 is off the navmesh: give its pull group an approach point on the floor", stand.X, stand.Y, stand.Z)
	}
	if d := math.Hypot(float64(at.X-stand.X), float64(at.Y-stand.Y)); d > dungeon.WalkFloorDH || math.Abs(float64(at.Z-stand.Z)) > dungeon.WalkFloorDZ {
		t.Fatalf("the stand %.1f %.1f %.1f is not on a walkable polygon: the nearest floor %.1f %.1f %.1f is %.1f yd sideways", stand.X, stand.Y, stand.Z, at.X, at.Y, at.Z, d)
	}
	if d := math.Sqrt(math.Pow(float64(stand.X-g.Positions[0].X), 2) + math.Pow(float64(stand.Y-g.Positions[0].Y), 2) + math.Pow(float64(stand.Z-g.Positions[0].Z), 2)); d > 22 {
		t.Errorf("the stand is %.1f yd from its pack (the look view is 22): too far to pull it", d)
	}
}

// liveStandGroup finds the anacondra_a pull group of the 3636 row at -60.8 138.2 (the live run's pack). The exact
// coordinates come from the recorded trace, not from the plan's own arithmetic.
func liveStandGroup(t *testing.T, p *dungeon.Plan) dungeon.PullGroup {
	t.Helper()
	for _, l := range p.Legs {
		if l.Name != "anacondra_a" {
			continue
		}
		for _, g := range l.PullGroups {
			for _, pos := range g.Positions {
				if math.Hypot(float64(pos.X+60.8), float64(pos.Y-138.2)) <= 0.5 {
					return g
				}
			}
		}
	}
	t.Fatal("no anacondra_a pull group with a position at -60.8 138.2")
	return dungeon.PullGroup{}
}

// liveStand is the point the run stands on for the group from a given position: the plan's last approach point, else the
// stand the run computes (Group.LookPoint, and Group.Stand keeps the party where it is when there is no standoff).
func liveStand(t *testing.T, p *dungeon.Plan, from dungeon.Point, g dungeon.PullGroup) dungeon.Point {
	t.Helper()
	if len(g.Approach) > 0 {
		return g.Approach[len(g.Approach)-1]
	}
	stand, ok := dungeon.DefaultLookPoint(from, dungeon.PackCentre(g))
	if !ok {
		return from
	}
	return stand
}

// snapNav is navmesh.Planner in the planexport.WalkSnapper form.
type snapNav struct{ p *navmesh.Planner }

func (s snapNav) Snap(mapID uint32, pt dungeon.Point) (dungeon.Point, bool, error) {
	return snapPoint(s.p, mapID, pt)
}
