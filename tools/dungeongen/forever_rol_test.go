package main

// The Ruins of Lordaeron plan (ForeverCore map 2999, the first plan for a new WoW Forever instance): the five planned
// bosses, the statue's units hold, and every plan point on the real Forever mesh when FOREVER_MMAPS_DIR holds the
// map's tiles. The tiles are never committed; without them the test checks the plan's own data only.

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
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
// game object starts his event, which the run leader can neither light nor wait on), and The Abandoned a units hold.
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
	var bosses []uint32
	for _, l := range p.Legs {
		if l.Boss == nil {
			t.Errorf("leg %q has no boss", l.Name)
			continue
		}
		bosses = append(bosses, l.Boss.Entry)
	}
	want := []uint32{250483, 250660, 250657, 250631, 256097}
	if !slices.Equal(bosses, want) {
		t.Errorf("bosses = %v, want the route order %v", bosses, want)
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
