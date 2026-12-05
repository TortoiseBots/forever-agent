package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/navmesh/navfixture"
	"github.com/pjerra/forever-agent/internal/planexport"
)

// swimExportPlan is one leg whose `to` point stands in the water polygon the tests write at x 8-12; the pull and the boss
// stand on ground beside it.
const swimExportPlan = `{"version":1,"name":"swimcave","status":"live-checked (test)","map":48,
 "entrance":{"x":0,"y":0,"z":0},"legs":[{"name":"one","to":{"x":10,"y":10,"z":0},
 "pull_groups":[{"entries":[4807],"positions":[{"x":15,"y":10,"z":0}],"radius":7}],
 "boss":{"entry":4887,"position":{"x":20,"y":10,"z":0}}}]}`

// exportSwimPlan writes the plan and exports it --forever against a two-polygon mesh: ground everywhere, and a second
// polygon at x 8-12 whose flags the caller chooses (4 water, 8 lava). It returns the plan's parsed rows.
func exportSwimPlan(t *testing.T, flags []uint16) planexport.Rows {
	t.Helper()
	plans := t.TempDir()
	if err := os.WriteFile(filepath.Join(plans, "swimcave.json"), []byte(swimExportPlan), 0o644); err != nil {
		t.Fatal(err)
	}
	mmaps := navfixture.WriteForeverDir(t, 48, []navfixture.Poly{
		navfixture.Square(0, 0, 30, 30, 0),
		navfixture.Square(8, 0, 12, 20, 0),
	}, flags)
	out := t.TempDir()
	code, stdout, stderr := runExport("--forever", "--dir", plans, "--mmaps", mmaps, "--out", out+"/", "swimcave")
	if code != exitOK {
		t.Fatalf("exit %d: %s\n%s", code, stderr, stdout)
	}
	data, err := os.ReadFile(filepath.Join(out, "plan_swimcave.sql"))
	if err != nil {
		t.Fatal(err)
	}
	reports, err := planexport.ParseForever(string(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("%d plans in the migration, want 1", len(reports))
	}
	return reports[0].Rows
}

// TestPlanExportForeverMarksSwimPoints: a move row the map probe finds in water carries FlagSwim; the dry pull and boss
// rows beside it do not.
func TestPlanExportForeverMarksSwimPoints(t *testing.T) {
	r := exportSwimPlan(t, []uint16{1, 4}) // ground, water
	byPoint := map[[2]float32]uint32{}
	for _, s := range r.Steps {
		byPoint[[2]float32{s.X, s.Y}] = s.Flags
	}
	if byPoint[[2]float32{10, 10}]&planexport.FlagSwim == 0 {
		t.Errorf("the to point in the pool has flags %d, want the swim flag %d", byPoint[[2]float32{10, 10}], planexport.FlagSwim)
	}
	for _, at := range [][2]float32{{0, 0}, {15, 10}, {20, 10}} {
		if byPoint[at]&planexport.FlagSwim != 0 {
			t.Errorf("the dry point %v has the swim flag", at)
		}
	}
}

// TestPlanExportForeverLeavesLavaUnmarked: a point in a damaging liquid (magma/slime, flag 8) is never a swim point:
// the rows carry no swim flag, so the module refuses the move as before.
func TestPlanExportForeverLeavesLavaUnmarked(t *testing.T) {
	r := exportSwimPlan(t, []uint16{1, 8}) // ground, magma/slime
	for _, s := range r.Steps {
		if s.Flags&planexport.FlagSwim != 0 {
			t.Fatalf("step %d (%s) at %.1f %.1f carries the swim flag over lava", s.Seq, s.Kind, s.X, s.Y)
		}
	}
}

// TestPlanExportForeverReportCountsSwimRows: the report counts the flagged rows, so an operator sees what the export
// swims before the module runs.
func TestPlanExportForeverReportCountsSwimRows(t *testing.T) {
	plans := t.TempDir()
	if err := os.WriteFile(filepath.Join(plans, "swimcave.json"), []byte(swimExportPlan), 0o644); err != nil {
		t.Fatal(err)
	}
	mmaps := navfixture.WriteForeverDir(t, 48, []navfixture.Poly{
		navfixture.Square(0, 0, 30, 30, 0),
		navfixture.Square(8, 0, 12, 20, 0),
	}, []uint16{1, 4})
	code, out, errs := runExport("--forever", "--report", "--dir", plans, "--mmaps", mmaps, "swimcave")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if !strings.Contains(out, "status=exported") || !strings.Contains(out, "swims=1") {
		t.Fatalf("report %q, want one swim row", out)
	}
}

// TestPlanExportForeverBlackfathomDeepsSwimRows pins the real export of the deep-water plan on the Forever v16 tiles:
// the row counts and the 126 swim rows (103 move, 22 pull, 1 boss). It runs where the tiles are (set FOREVER_MMAPS_DIR to a
// folder holding 0048.mmap and its tiles) and skips elsewhere; the plan file's forever_status carries the same numbers.
func TestPlanExportForeverBlackfathomDeepsSwimRows(t *testing.T) {
	dir := os.Getenv("FOREVER_MMAPS_DIR")
	if dir == "" {
		t.Skip("set FOREVER_MMAPS_DIR to a Forever mmaps folder holding map 48 to run the real-data test")
	}
	if _, err := os.Stat(filepath.Join(dir, "0048.mmap")); err != nil {
		t.Skipf("%s: %v", dir, err)
	}
	out := t.TempDir()
	code, stdout, stderr := runExport("--forever", "--allow-draft", "--dir", "../../dungeons", "--mmaps", dir, "--out", out+"/", "blackfathom_deeps")
	if code != exitOK {
		t.Fatalf("exit %d: %s\n%s", code, stderr, stdout)
	}
	data, err := os.ReadFile(filepath.Join(out, "plan_blackfathom_deeps.sql"))
	if err != nil {
		t.Fatal(err)
	}
	reports, err := planexport.ParseForever(string(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("%d plans in the migration, want 1", len(reports))
	}
	r := reports[0]
	pulls, moves, bosses, swims := 0, 0, 0, 0
	swimKinds := map[string]int{}
	for _, s := range r.Rows.Steps {
		switch s.Kind {
		case planexport.KindPull:
			pulls++
		case planexport.KindMove, planexport.KindMoveDirect, planexport.KindMoveHopExact:
			moves++
		case planexport.KindBoss:
			bosses++
		}
		if s.Flags&planexport.FlagSwim != 0 {
			swims++
			swimKinds[s.Kind]++
		}
	}
	if len(r.Rows.Legs) != 5 || len(r.Rows.Steps) != 385 || pulls != 99 || moves != 275 || bosses != 5 {
		t.Fatalf("rows: %d legs, %d steps (%d pull, %d move, %d boss), want 5, 385 (99, 275, 5)",
			len(r.Rows.Legs), len(r.Rows.Steps), pulls, moves, bosses)
	}
	if len(r.Units) != 149 || len(r.Bosses) != 5 {
		t.Fatalf("%d unit rows and %d boss rows, want 149 and 5", len(r.Units), len(r.Bosses))
	}
	if swims != 126 || swimKinds[planexport.KindMove] != 103 || swimKinds[planexport.KindPull] != 22 || swimKinds[planexport.KindBoss] != 1 {
		t.Fatalf("%d swim rows (%v), want 126 (103 move, 22 pull, 1 boss)", swims, swimKinds)
	}
}

// swimCrossingPlan is one leg whose walk crosses a 100-yd pool: the entrance and the pull stand on ground either side,
// 120 yd apart, and the water lies between them with no plan point in it.
const swimCrossingPlan = `{"version":1,"name":"swimcross","status":"live-checked (test)","map":48,
 "entrance":{"x":30,"y":20,"z":0},"legs":[{"name":"one","to":{"x":150,"y":20,"z":0},
 "pull_groups":[{"entries":[4807],"positions":[{"x":150,"y":20,"z":0}],"radius":7}]}]}`

// swimCrossingMmaps is ground, a 100-yd pool in two water polygons, and ground on the far side, all at z 0 and all in one
// fixture tile (the writer's tile is at its default (12, 12), so every coordinate stays north-east of the tile line).
func swimCrossingMmaps(t *testing.T) string {
	t.Helper()
	return navfixture.WriteForeverDir(t, 48, []navfixture.Poly{
		navfixture.Square(10, 10, 40, 30, 0),
		navfixture.Square(40, 10, 90, 30, 0),
		navfixture.Square(90, 10, 140, 30, 0),
		navfixture.Square(140, 10, 170, 30, 0),
	}, []uint16{1, 4, 4, 1})
}

// TestCutWithWaterKeepsTheCrossing: the run-leader cutter drops the cut points in the pool (its module cannot swim), while
// the Forever cutter keeps them as the swim chain that crosses it. Without them the hop between the dry sides is 120 yd,
// far over the module's 60-yd reach.
func TestCutWithWaterKeepsTheCrossing(t *testing.T) {
	pl := navmesh.NewForeverPlanner(swimCrossingMmaps(t), nil)
	defer pl.Close()
	from, to := dungeon.Point{X: 30, Y: 20, Z: 0}, dungeon.Point{X: 150, Y: 20, Z: 0}
	dry, _, err := cutWith(pl, false)(48, from, to)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range dry {
		if p.X > 0 && p.X < 100 {
			t.Fatalf("the run-leader cutter kept the water point %+v", p)
		}
	}
	wet, _, err := cutWithWater(pl, false, true)(48, from, to)
	if err != nil {
		t.Fatal(err)
	}
	last, wetPoints := from, 0
	for _, p := range wet {
		d := distance(last, p)
		if d > planexport.MoveGapCutYd+0.01 {
			t.Errorf("hop %.1f %.1f %.1f -> %.1f %.1f %.1f is %.1f yd: over the cutter's %v", last.X, last.Y, last.Z, p.X, p.Y, p.Z, d, planexport.MoveGapCutYd)
		}
		if p.X > 40 && p.X < 140 {
			wetPoints++
			if p.Z != 0 {
				t.Errorf("the water point %+v is off the flat fixture's mesh (z 0)", p)
			}
		}
		last = p
	}
	if wetPoints < 2 {
		t.Fatalf("%d water points kept: want the crossing's cut points (at least 2)", wetPoints)
	}
	if d := distance(last, to); d > planexport.MoveGapCutYd+0.01 {
		t.Errorf("the last kept point is %.1f yd from the destination", d)
	}
}

// TestPlanExportForeverKeepsTheWaterCrossing: the Forever export writes the pool crossing as a chain of swim rows on the
// mesh, with no hop between two rows over the module's 60-yd approach reach; the gap is the one the first live
// Blackfathom Deeps run stopped on at leg 2 seq 21.
func TestPlanExportForeverKeepsTheWaterCrossing(t *testing.T) {
	plans := t.TempDir()
	if err := os.WriteFile(filepath.Join(plans, "swimcross.json"), []byte(swimCrossingPlan), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	code, stdout, stderr := runExport("--forever", "--dir", plans, "--mmaps", swimCrossingMmaps(t), "--out", out+"/", "swimcross")
	if code != exitOK {
		t.Fatalf("exit %d: %s\n%s", code, stderr, stdout)
	}
	data, err := os.ReadFile(filepath.Join(out, "plan_swimcross.sql"))
	if err != nil {
		t.Fatal(err)
	}
	reports, err := planexport.ParseForever(string(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("%d plans in the migration, want 1", len(reports))
	}
	steps := reports[0].Rows.Steps
	swims := 0
	var last *planexport.StepRow
	for i := range steps {
		s := &steps[i]
		if last != nil {
			if d := distance(dungeon.Point{X: last.X, Y: last.Y, Z: last.Z}, dungeon.Point{X: s.X, Y: s.Y, Z: s.Z}); d > 60.0+0.01 {
				t.Errorf("step %d.%d is %.1f yd from step %d.%d: over the module's 60-yd reach", s.Leg, s.Seq, d, last.Leg, last.Seq)
			}
		}
		if s.Flags&planexport.FlagSwim != 0 {
			swims++
			if s.Z != 0 {
				t.Errorf("step %d.%d (%.1f %.1f %.1f) is off the flat fixture's mesh (z 0)", s.Leg, s.Seq, s.X, s.Y, s.Z)
			}
			if s.X <= 40 || s.X >= 140 {
				t.Errorf("step %d.%d (%.1f %.1f %.1f) carries the swim flag on dry ground", s.Leg, s.Seq, s.X, s.Y, s.Z)
			}
		}
		last = s
	}
	if swims < 2 {
		t.Fatalf("%d swim rows: want the crossing's kept cut points (at least 2)", swims)
	}
}

// distance is the 3-D distance between two plan points.
func distance(a, b dungeon.Point) float64 {
	dx, dy, dz := float64(a.X-b.X), float64(a.Y-b.Y), float64(a.Z-b.Z)
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}

// swimFlatCrossingPlan is one leg whose walk crosses the 100-yd pool with the `to` already in the water: a hop of 100 yd,
// which --floor-aware keeps whole (FloorAwareHopYd is 110) and the Forever export must still split for the swim.
const swimFlatCrossingPlan = `{"version":1,"name":"swimflat","status":"live-checked (test)","map":48,
 "entrance":{"x":30,"y":20,"z":0},"legs":[{"name":"one","to":{"x":130,"y":20,"z":0},
 "pull_groups":[{"entries":[4807],"positions":[{"x":130,"y":20,"z":0}],"radius":7}]}]}`

// TestPlanExportForeverSplitsAWetFloorAwareSpan: --floor-aware leaves a 100-yd hop whole; when that span crosses water the
// Forever export splits it at MoveGapCutYd, so the run leader's 60-yd approach reach is never asked for a hop across the pool.
func TestPlanExportForeverSplitsAWetFloorAwareSpan(t *testing.T) {
	plans := t.TempDir()
	if err := os.WriteFile(filepath.Join(plans, "swimflat.json"), []byte(swimFlatCrossingPlan), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	code, stdout, stderr := runExport("--forever", "--floor-aware", "--dir", plans, "--mmaps", swimCrossingMmaps(t), "--out", out+"/", "swimflat")
	if code != exitOK {
		t.Fatalf("exit %d: %s\n%s", code, stderr, stdout)
	}
	data, err := os.ReadFile(filepath.Join(out, "plan_swimflat.sql"))
	if err != nil {
		t.Fatal(err)
	}
	reports, err := planexport.ParseForever(string(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("%d plans in the migration, want 1", len(reports))
	}
	steps := reports[0].Rows.Steps
	if len(steps) == 0 {
		t.Fatal("no steps: want the 100-yd wet span split")
	}
	// The export has no row for the entrance: the run walks from it to the first row, so that hop counts too.
	last := dungeon.Point{X: 30, Y: 20, Z: 0}
	swims := 0
	for i := range steps {
		s := &steps[i]
		if s.Flags&planexport.FlagSwim != 0 {
			swims++
		}
		if d := distance(last, dungeon.Point{X: s.X, Y: s.Y, Z: s.Z}); d > 60.0+0.01 {
			t.Errorf("step %d.%d is %.1f yd from the step before it: over the module's 60-yd reach", s.Leg, s.Seq, d)
		}
		last = dungeon.Point{X: s.X, Y: s.Y, Z: s.Z}
	}
	if swims < 2 {
		t.Fatalf("%d swim rows: want the 100-yd wet span split (at least 2 swim rows)", swims)
	}
}
