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

// TestForeverWailingCavernsWalkPointsOnTheMesh: every walk point the plan's Forever run stands the party on completes the
// client's own route (PathTo: the poly lookup and FAR_FROM_POLY rule, and the partial verdict the run stops on), including
// the stand the run computes for a pull group the plan gives no approach point for. The first live run (2026-11-29)
// stopped on such a stand, which this test now fails on.
func TestForeverWailingCavernsWalkPointsOnTheMesh(t *testing.T) {
	pl := wailingCavernsPlanner(t)
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	check, err := CheckWalkPoints(p, pl)
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range check.Issues {
		t.Errorf("walk point %s: %s", is.Label(p.Name), is.Reason)
	}
	if len(check.Issues) == 0 {
		t.Logf("%d walk points of %s complete the client's route on map %d: %d hops planned, %d exempt",
			len(ForeverWalkPoints(p)), p.Name, p.Map, check.Planned, len(check.Exempt))
	}
}

// TestForeverWailingCavernsRecordedLiveStand replays the first live proof's failed walk (2026-11-29): the party stood 21 yd
// from the anacondra_a 3636 row, the run computed a stand between them, and the server's lookup found no polygon in either
// of its boxes there ("goal is not on the navmesh"). The plan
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

// TestForeverWailingCavernsStandsOnTheMesh: a pull group without an approach point has no fixed stand, so the run computes
// one from wherever it stands when it turns to the pack (Group.Stand -> dungeon.DefaultLookPoint, 21 yd from the pack's
// centre). Not every direction of that ring has floor: the second live run (2026-12-02) stopped "walk:none" on such a
// stand over the first cave's east hole. The plan names a stand for every group where a point of its leg's own walk gives
// a stand the tiles cannot take, and this test holds the plan to it: for every group left without one, the stand computed
// from every walk point of its leg before it must be found by the server's own lookup (PathGenerator::GetPolyByLocation,
// the call the run's walk makes and the stop the plan check's walk check cannot see).
func TestForeverWailingCavernsStandsOnTheMesh(t *testing.T) {
	pl := wailingCavernsPlanner(t)
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	points := ForeverWalkPoints(p)
	checked := 0
	for li := range p.Legs {
		l := &p.Legs[li]
		if l.Optional != nil || l.SkipExport {
			continue
		}
		for gi := range l.PullGroups {
			g := &l.PullGroups[gi]
			if len(g.Approach) > 0 {
				continue
			}
			centre := dungeon.PackCentre(*g)
			// The first walk point of the group: the run computes the stand where it turns to the pack.
			first := len(points)
			for i, w := range points {
				if w.Leg == li && w.Group == gi+1 {
					first = i
					break
				}
			}
			for _, w := range points[:first] {
				if w.Leg != li {
					continue
				}
				d := math.Sqrt(math.Pow(float64(w.Point.X-centre.X), 2) + math.Pow(float64(w.Point.Y-centre.Y), 2) + math.Pow(float64(w.Point.Z-centre.Z), 2))
				if d <= 21 {
					continue // inside the standoff: the run stands where it is, next to the pack
				}
				stand, ok := dungeon.DefaultLookPoint(w.Point, centre)
				if !ok {
					continue
				}
				checked++
				if _, ok, err := snapPoint(pl, p.Map, stand); err != nil {
					t.Fatal(err)
				} else if !ok {
					t.Errorf("leg %d (%s) pull group %d: the stand %.2f %.2f %.2f computed from %s is not on the navmesh: give the group an approach point",
						li, l.Name, gi+1, stand.X, stand.Y, stand.Z, w.Part)
				}
			}
		}
	}
	t.Logf("%d stands the run computes on map %d are found by the server's lookup", checked, p.Map)
}

// TestForeverWailingCavernsAnacondraBStand replays the second live proof's failed walk (2026-12-02): the run stopped
// "walk:none" at leg anacondra_b with the goal 64.9 233.5 -91.0, the stand it computes 21 yd east of the pack of the two
// Guardians at 47.0 230.1 and 41.8 240.6, where the tiles have no floor in either of the server's lookup boxes. The plan
// must give that group a stand of its own, on the mesh and in the look's view of the pack; the tiles are pinned so the
// test says when they change.
func TestForeverWailingCavernsAnacondraBStand(t *testing.T) {
	pl := wailingCavernsPlanner(t)
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	recorded := dungeon.Point{X: 64.9, Y: 233.5, Z: -91.0}
	if _, ok, err := snapPoint(pl, p.Map, recorded); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatalf("the recorded live goal %.1f %.1f %.1f is on the mesh now: the tiles changed, re-read the live stop", recorded.X, recorded.Y, recorded.Z)
	}
	g, centre := anacondraBPack(t, p)
	if len(g.Approach) == 0 {
		t.Fatalf("the anacondra_b pack at %.1f %.1f has no approach point: the run computes its stand from wherever it stands", centre.X, centre.Y)
	}
	stand := g.Approach[len(g.Approach)-1]
	at, ok, err := snapPoint(pl, p.Map, stand)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("the stand %.2f %.2f %.2f of the anacondra_b pack is off the navmesh", stand.X, stand.Y, stand.Z)
	}
	if dh, dz := math.Hypot(float64(at.X-stand.X), float64(at.Y-stand.Y)), math.Abs(float64(at.Z-stand.Z)); dh > dungeon.WalkFloorDH || dz > dungeon.WalkFloorDZ {
		t.Errorf("the stand %.2f %.2f %.2f is %.1f yd sideways and %.1f up or down from the floor %.2f %.2f %.2f", stand.X, stand.Y, stand.Z, dh, dz, at.X, at.Y, at.Z)
	}
	if d := math.Sqrt(math.Pow(float64(stand.X-centre.X), 2) + math.Pow(float64(stand.Y-centre.Y), 2) + math.Pow(float64(stand.Z-centre.Z), 2)); d > 22 {
		t.Errorf("the stand is %.1f yd from the pack's centre (the look's view is 22): too far to pull it", d)
	}
}

// anacondraBPack finds the anacondra_b pull group of the two Guardians at 47.0 230.1 and 41.8 240.6 (the 2026-12-02 live
// run's pack) and its centre.
func anacondraBPack(t *testing.T, p *dungeon.Plan) (dungeon.PullGroup, dungeon.Point) {
	t.Helper()
	for _, l := range p.Legs {
		if l.Name != "anacondra_b" {
			continue
		}
		for _, g := range l.PullGroups {
			for _, pos := range g.Positions {
				if math.Hypot(float64(pos.X-47), float64(pos.Y-230.1)) <= 0.5 {
					return g, dungeon.PackCentre(g)
				}
			}
		}
	}
	t.Fatal("no anacondra_b pull group with a position at 47.0 230.1")
	return dungeon.PullGroup{}, dungeon.Point{}
}

// TestForeverWailingCavernsSerpentisHopIsTheOnlyJoin pins the reason the Serpentis leg cannot be walked by followers: the
// Forever tiles are two parts and the route across the hop is partial in both directions. A plan row cannot repair that,
// so the leg carries the reason in its notes and the run must start on the ramp side.
func TestForeverWailingCavernsSerpentisHopIsTheOnlyJoin(t *testing.T) {
	pl := wailingCavernsPlanner(t)
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	var foot, lip dungeon.Point
	found := false
	for _, l := range p.Legs {
		if l.Name != "serpentis" {
			continue
		}
		via := l.Via
		if len(via) < 2 || !via[0].Exact || !via[1].Direct {
			t.Fatalf("serpentis via = %+v, want the exact foot then the direct landing", via)
		}
		foot, lip, found = via[0].Point, via[1].Point, true
	}
	if !found {
		t.Fatal("no serpentis leg")
	}
	for _, d := range [][2]dungeon.Point{{foot, lip}, {lip, foot}} {
		route, err := pl.PathTo(p.Map, navmesh.Vec3{d[0].X, d[0].Y, d[0].Z}, navmesh.Vec3{d[1].X, d[1].Y, d[1].Z})
		if err != nil {
			t.Fatal(err)
		}
		if route.Kind == navmesh.RouteComplete {
			t.Errorf("the walk %.1f %.1f %.1f -> %.1f %.1f %.1f completes: a walkable route across the hop appeared, so the leg can lose its jump",
				d[0].X, d[0].Y, d[0].Z, d[1].X, d[1].Y, d[1].Z)
		}
	}
}

// TestForeverWailingCavernsExtraWalkPointsOnTheMesh: the Naralex event's own legs (the return to the Disciple, the three
// escort stretches and Mutanus) walk a complete route from the ramp's foot on the Forever tiles. The plan check exempts
// only the hop pair at the lip and points inside the arrival radius.
func TestForeverWailingCavernsExtraWalkPointsOnTheMesh(t *testing.T) {
	pl := wailingCavernsPlanner(t)
	p, err := dungeon.Load("../../dungeons/wailing_caverns-extra.json")
	if err != nil {
		t.Fatal(err)
	}
	check, err := CheckWalkPoints(p, pl)
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range check.Issues {
		t.Errorf("walk point %s: %s", is.Label(p.Name), is.Reason)
	}
	if len(check.Issues) == 0 {
		t.Logf("%d walk points of %s complete the client's route on map %d: %d hops planned, %d exempt",
			len(ForeverWalkPoints(p)), p.Name, p.Map, check.Planned, len(check.Exempt))
	}
}
