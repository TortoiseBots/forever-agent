package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
// the row counts and the 41 swim rows (18 move, 22 pull, 1 boss). It runs where the tiles are (set FOREVER_MMAPS_DIR to a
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
	if len(r.Rows.Legs) != 5 || len(r.Rows.Steps) != 299 || pulls != 99 || moves != 189 || bosses != 5 {
		t.Fatalf("rows: %d legs, %d steps (%d pull, %d move, %d boss), want 5, 299 (99, 189, 5)",
			len(r.Rows.Legs), len(r.Rows.Steps), pulls, moves, bosses)
	}
	if len(r.Units) != 149 || len(r.Bosses) != 5 {
		t.Fatalf("%d unit rows and %d boss rows, want 149 and 5", len(r.Units), len(r.Bosses))
	}
	if swims != 41 || swimKinds[planexport.KindMove] != 18 || swimKinds[planexport.KindPull] != 22 || swimKinds[planexport.KindBoss] != 1 {
		t.Fatalf("%d swim rows (%v), want 41 (18 move, 22 pull, 1 boss)", swims, swimKinds)
	}
}
