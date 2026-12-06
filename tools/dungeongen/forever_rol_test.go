package main

// The Ruins of Lordaeron plan (ForeverCore map 2999, the first plan for a new WoW Forever instance): the five planned
// bosses, the statue's units hold, and every plan point on the real Forever mesh when FOREVER_MMAPS_DIR holds the
// map's tiles. The tiles are never committed; without them the test checks the plan's own data only.

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/worldspawn"
)

func loadRuinsOfLordaeron(t *testing.T) *dungeon.Plan {
	t.Helper()
	p, err := dungeon.Load(filepath.Join("..", "..", "dungeons", "ruins_of_lordaeron.json"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestForeverRuinsOfLordaeronPlan: the five planned bosses in route order, Viktor the Vile out (the Warm Kindling's
// game object starts his event, which the run leader can neither light nor wait on), The Abandoned a units hold after
// the courtyard pulls (where the 2026-12-05 live run showed the statue event starting), and the outer portal that lets
// a player-led run start at the entrance.
func TestForeverRuinsOfLordaeronPlan(t *testing.T) {
	p := loadRuinsOfLordaeron(t)
	if p.Map != 2999 {
		t.Fatalf("map = %d, want 2999", p.Map)
	}
	if p.Entrance != (dungeon.Point{X: 1804.15, Y: 149.174, Z: 70.399}) {
		t.Errorf("entrance = %+v, want world_safe_locs 1104100 (1804.15 149.174 70.399)", p.Entrance)
	}
	if p.EntranceTele != "RuinsOfLordaeron" {
		t.Errorf("entrance_tele = %q, want RuinsOfLordaeron", p.EntranceTele)
	}
	if p.EntranceTrigger != 0 {
		t.Errorf("entrance_trigger = %d: map 2999's entrance is a server-side area trigger, there is no client trigger", p.EntranceTrigger)
	}
	// The official entrance's server-side area trigger (areatrigger SpawnId 5 of 2026_10_11_00): map 0, 1804.4 180.0 70.4.
	if p.Portal == nil {
		t.Fatal("no portal: forever dungeon-play refuses not-near-portal without the entrance's outer point")
	}
	if p.Portal.Map != 0 || math.Abs(float64(p.Portal.X)-1804.4) > 0.01 || math.Abs(float64(p.Portal.Y)-180.0) > 0.01 || math.Abs(float64(p.Portal.Z)-70.4) > 0.01 {
		t.Errorf("portal = %+v, want map 0 at 1804.4 180.0 70.4 (the official entrance area trigger)", *p.Portal)
	}
	if p.OutsideTele != "" {
		t.Errorf("outside_tele = %q: game_tele has no row at the outer entrance", p.OutsideTele)
	}
	var bosses []uint32
	statueLeg, rathmaelLeg := -1, -1
	for i, l := range p.Legs {
		if l.Boss == nil {
			if l.Name != "courtyard" {
				t.Errorf("leg %q has no boss and is not the courtyard leg", l.Name)
			}
			continue
		}
		bosses = append(bosses, l.Boss.Entry)
		switch l.Boss.Entry {
		case 250631:
			statueLeg = i
		case 250657:
			rathmaelLeg = i
		}
	}
	want := []uint32{250483, 250660, 250631, 250657, 256097}
	if !slices.Equal(bosses, want) {
		t.Errorf("bosses = %v, want the route order %v", bosses, want)
	}
	if statueLeg < 0 || rathmaelLeg < 0 || statueLeg > rathmaelLeg {
		t.Errorf("the statue event leg is at %d and Rath'mael's at %d: the event starts during the courtyard pulls and the graveyard follows it", statueLeg, rathmaelLeg)
	}
	if slices.Contains(bosses, 256035) {
		t.Error("Viktor the Vile (256035) is in the plan: his event needs the Warm Kindling (game object 176594) lit")
	}
	for _, l := range p.Legs {
		for _, g := range l.PullGroups {
			if slices.Contains(g.Entries, 256035) {
				t.Errorf("leg %q pull group holds Viktor 256035", l.Name)
			}
		}
	}
	var statue *dungeon.Leg
	for i := range p.Legs {
		if p.Legs[i].Boss != nil && p.Legs[i].Boss.Entry == 250631 {
			statue = &p.Legs[i]
		}
	}
	if statue == nil {
		t.Fatal("no leg for The Abandoned (250631)")
	}
	b := statue.Boss
	if b.NoSpawn == "" {
		t.Error("The Abandoned has no creature spawn: the leg must say no_spawn")
	}
	if b.Hold == nil {
		t.Fatal("The Abandoned's leg has no hold: the statue's four waves are a units hold")
	}
	h := b.Hold
	if h.Data != 0 || h.Object != nil || h.Value != nil {
		t.Errorf("the statue's hold is done by its units: data %d, object %v, value %v", h.Data, h.Object, h.Value)
	}
	for _, e := range []uint32{250618, 250627, 250626, 250630, 250624} {
		if !slices.Contains(h.Entries, e) {
			t.Errorf("the statue hold does not name wave entry %d", e)
		}
	}
	if h.Radius < 60 {
		t.Errorf("the statue hold's radius is %g yd: the waves spawn up to 57 yd from the statue (x 1548-1627, y 342-397)", h.Radius)
	}
	if h.TimeoutS < 400 {
		t.Errorf("the statue hold's timeout is %d s: the waves come 90 s apart and The Abandoned 5.7 s after the fourth, about 6 min", h.TimeoutS)
	}
}

// TestForeverRuinsOfLordaeronOnTheMesh: every plan point stands on the real mesh (the statue's hold spot too, which
// planPointRefs does not carry). It skips without FOREVER_MMAPS_DIR or map 2999's tiles.
func TestForeverRuinsOfLordaeronOnTheMesh(t *testing.T) {
	dir := os.Getenv("FOREVER_MMAPS_DIR")
	if dir == "" {
		t.Skip("set FOREVER_MMAPS_DIR to a Forever mmaps folder holding map 2999 to run the real-tile check")
	}
	if _, err := os.Stat(filepath.Join(dir, "2999.mmap")); err != nil {
		t.Skipf("%s: %v", dir, err)
	}
	p := loadRuinsOfLordaeron(t)
	pl := navmesh.NewForeverPlanner(dir, nil)
	defer pl.Close()
	off := 0
	planPointRefs(p, func(pt *dungeon.Point, pull bool, _ func()) {
		maxZ, maxH := meshOKZ, meshOKH
		if pull {
			maxZ, maxH = pullOKZ, pullOKH
		}
		ok, err := onMesh(pl, p.Map, *pt, maxZ, maxH)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			off++
			t.Errorf("plan point %+v is off the map %d mesh", *pt, p.Map)
		}
	})
	for _, l := range p.Legs {
		if l.Boss != nil && l.Boss.Hold != nil {
			if ok, err := onMesh(pl, p.Map, l.Boss.Hold.Spot, meshOKZ, meshOKH); err != nil {
				t.Fatal(err)
			} else if !ok {
				off++
				t.Errorf("leg %q hold spot %+v is off the map %d mesh", l.Name, l.Boss.Hold.Spot, p.Map)
			}
		}
		for _, g := range l.PullGroups {
			for _, a := range g.Approach {
				if ok, err := onMesh(pl, p.Map, a, meshOKZ, meshOKH); err != nil {
					t.Fatal(err)
				} else if !ok {
					off++
					t.Errorf("leg %q approach point %+v is off the map %d mesh", l.Name, a, p.Map)
				}
			}
		}
	}
	if off > 0 {
		t.Errorf("%d plan points are off the Forever mesh", off)
	}
}

// TestForeverRuinsOfLordaeronPatrols: every Living Monstrosity 250689 waypoint spawn a pull group stands on declares
// that spawn's creature_movement loop, so plan-export writes it role=patrol and the run leader matches it along the path
// instead of waiting on it as a static pack member. The 2026-12-05 run paused at step 44 ("pack not cleared: 250689 ...
// is 33.2 yd out and did not come within 60 s"): spawn 21300243's loop comes no closer than 16.3 yd to the group's
// centre, over the 10 yd a one-position pull exports, so the group now carries radius 20.
func TestForeverRuinsOfLordaeronPatrols(t *testing.T) {
	w, _, err := worldspawn.Load(filepath.Join("testdata", "map2999"), 2999)
	if err != nil {
		t.Fatal(err)
	}
	p := loadRuinsOfLordaeron(t)
	loops := map[uint64]worldspawn.Patrol{}
	for _, pt := range w.Patrols {
		for _, g := range pt.SpawnGUIDs {
			loops[g] = pt
		}
	}
	const mover = 250689
	declared := 0
	for li := range p.Legs {
		for gi := range p.Legs[li].PullGroups {
			g := &p.Legs[li].PullGroups[gi]
			if !slices.Contains(g.Entries, mover) {
				continue
			}
			for _, pos := range g.Positions {
				var spawn *worldspawn.Spawn
				for si := range w.Spawns {
					s := &w.Spawns[si]
					if s.Entry != mover || s.MovementType != 2 {
						continue
					}
					if math.Hypot(float64(s.Pos.X-pos.X), float64(s.Pos.Y-pos.Y)) > 0.01 || math.Abs(float64(s.Pos.Z-pos.Z)) > 0.01 {
						continue
					}
					spawn = s
				}
				if spawn == nil {
					continue
				}
				loop, ok := loops[spawn.GUID]
				if !ok {
					t.Fatalf("spawn %d walks movement_type 2 but the export has no loop for it", spawn.GUID)
				}
				if g.Patrol == nil {
					t.Errorf("leg %q pull group %d stands on waypoint spawn %d and declares no patrol", p.Legs[li].Name, gi, spawn.GUID)
					continue
				}
				declared++
				if len(g.Patrol.Path) != len(loop.Path) {
					t.Errorf("leg %q pull group %d: %d patrol points, spawn %d's loop has %d", p.Legs[li].Name, gi, len(g.Patrol.Path), spawn.GUID, len(loop.Path))
					continue
				}
				for k := range loop.Path {
					q, r := g.Patrol.Path[k], loop.Path[k]
					if math.Abs(float64(q.X-r.X)) > 0.01 || math.Abs(float64(q.Y-r.Y)) > 0.01 || math.Abs(float64(q.Z-r.Z)) > 0.01 {
						t.Errorf("leg %q pull group %d: patrol point %d is %v, spawn %d's loop says %v", p.Legs[li].Name, gi, k, q, spawn.GUID, r)
					}
				}
				if !g.Patrol.PeriodEstimate {
					t.Errorf("leg %q pull group %d: the patrol of %d has no measured round and must keep period_estimate: true", p.Legs[li].Name, gi, spawn.GUID)
				}
				if math.Abs(float64(g.Patrol.PeriodS-loop.PeriodS)) > 0.2 {
					t.Errorf("leg %q pull group %d: period_s %g, spawn %d's loop at %.1f yd/s is %.1f s", p.Legs[li].Name, gi, g.Patrol.PeriodS, spawn.GUID, 2.5*float64(spawn.SpeedWalk), loop.PeriodS)
				}
				if !strings.Contains(g.Patrol.Source, strconv.FormatUint(spawn.GUID, 10)) {
					t.Errorf("leg %q pull group %d: patrol source %q does not name spawn %d", p.Legs[li].Name, gi, g.Patrol.Source, spawn.GUID)
				}
				// The pull row must own the loop where it comes closest to the group's centre, or the run leader's
				// clear check waits for a unit that never enters the row.
				nearest := math.Inf(1)
				for _, q := range loop.Path {
					nearest = math.Min(nearest, math.Hypot(float64(q.X-pos.X), float64(q.Y-pos.Y)))
				}
				radius := float64(g.Radius)
				if radius == 0 {
					radius = 10 // a one-position group exports its farthest position plus PullSlackYd
				}
				if nearest > radius {
					t.Errorf("leg %q pull group %d: the loop of spawn %d comes no closer than %.1f yd to the row's centre, over the row's %g yd radius", p.Legs[li].Name, gi, spawn.GUID, nearest, radius)
				}
			}
		}
	}
	if declared != 3 {
		t.Errorf("%d declared 250689 patrol pulls, want 3 (spawns 21300240, 21300242 and 21300243)", declared)
	}
}

// TestForeverRuinsOfLordaeronStatueOrder: the 2026-12-05 split only reorders rows. The live run's waves started in
// step 122, the last courtyard pull (the 250654 pack at 1566.45 366.51); steps 120-122 are the courtyard leg's last
// three rows (250654 at 1590.97 383.49, 1579.89 377.95 and 1566.45 366.51), and the statue leg follows them. No
// courtyard pull point or run-leader stand lies inside the stalker's 25 yd start reach (the closest both are 42.0 yd:
// pull group 42's point, which is also pull group 43's stand), so the notes say the waves started from those rows'
// fight drift and the split cannot be more than a reorder.
func TestForeverRuinsOfLordaeronStatueOrder(t *testing.T) {
	p := loadRuinsOfLordaeron(t)
	const stalkerX, stalkerY = 1601.36, 341.842
	const reach = 25.0
	courtyard, statue := -1, -1
	for i := range p.Legs {
		switch p.Legs[i].Name {
		case "courtyard":
			courtyard = i
		case "the_abandoned":
			statue = i
		}
	}
	if courtyard < 0 || statue != courtyard+1 {
		t.Fatalf("courtyard leg %d, statue leg %d: the statue leg must follow the courtyard leg", courtyard, statue)
	}
	if b := p.Legs[courtyard].Boss; b != nil {
		t.Errorf("the courtyard leg has boss %d: the split leaves it bossless", b.Entry)
	}
	groups := p.Legs[courtyard].PullGroups
	if len(groups) < 3 {
		t.Fatalf("%d courtyard pull groups, want at least the last three", len(groups))
	}
	want := []dungeon.Point{{X: 1590.97, Y: 383.49}, {X: 1579.89, Y: 377.95}, {X: 1566.45, Y: 366.51}}
	for k, at := range want {
		gi := len(groups) - 3 + k
		g := groups[gi]
		if !slices.Equal(g.Entries, []uint32{250654}) {
			t.Errorf("courtyard pull group %d entries = %v, want the 250654 pack", gi, g.Entries)
		}
		if len(g.Positions) != 1 || math.Abs(float64(g.Positions[0].X-at.X)) > 0.01 || math.Abs(float64(g.Positions[0].Y-at.Y)) > 0.01 {
			t.Errorf("courtyard pull group %d position = %v, want %.2f %.2f (the live step %d row)", gi, g.Positions, at.X, at.Y, 120+k)
		}
	}
	// The run leader's stand (30 yd short of the pull point, toward where the party was before) is what has to stay
	// out of the reach as well, not only the row's own point.
	prev := p.Legs[courtyard].To
	nearest, nearestAt := math.Inf(1), -1
	for gi, g := range groups {
		c := g.Positions[0]
		stand := prev
		if n := len(g.Approach); n > 0 {
			stand = g.Approach[n-1]
		} else if d := math.Hypot(float64(c.X-prev.X), float64(c.Y-prev.Y)); d > 30 {
			f := (d - 30) / d
			stand = dungeon.Point{X: prev.X + float32(f*float64(c.X-prev.X)), Y: prev.Y + float32(f*float64(c.Y-prev.Y)), Z: c.Z}
		}
		for _, q := range []dungeon.Point{c, stand} {
			if d := math.Hypot(float64(q.X)-stalkerX, float64(q.Y)-stalkerY); d < nearest {
				nearest, nearestAt = d, gi
			}
		}
		prev = c
	}
	if nearest <= reach {
		t.Errorf("courtyard pull group %d stands %.1f yd from the stalker: every row must stay out of its %g yd start reach", nearestAt, nearest, reach)
	}
	if math.Abs(nearest-42.0) > 0.2 || nearestAt != 42 {
		t.Errorf("closest courtyard point or stand = %.1f yd at pull group %d, want 42.0 yd at pull group 42 (the note's number)", nearest, nearestAt)
	}
}
