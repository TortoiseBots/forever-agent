package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/navmesh/navfixture"
	"github.com/pjerra/forever-agent/internal/planexport"
	"github.com/pjerra/forever-agent/internal/planlint"
	"github.com/pjerra/forever-agent/internal/worldspawn"
)

// The facts' Deadmines object table: the spawns plan-check --forever reads.
// Positions are the plan's own near points (the same spawns).
const deadminesForeverSpawns = `guid	entry	x	y	z	movetype	kind
30030533	13965	-191.414	-457.446	54.4391	0	object
30026183	17153	-262.714	-482.361	49.4353	0	object
30026185	16400	-290.294	-536.960	49.4353	0	object
30026184	17154	-242.965	-578.561	51.1366	0	object
30026182	16399	-168.514	-579.861	19.3159	0	object
30026203	17155	-106.409	-617.284	13.8495	0	object
30026205	16398	-107.562	-659.674	7.21211	0	object
30030534	16397	-100.502	-668.771	7.41049	0	object
`

func foreverWorld(t *testing.T, data string, mapID uint32) *worldspawn.World {
	t.Helper()
	path := filepath.Join(t.TempDir(), "spawns.tsv")
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	w, _, err := worldspawn.LoadForeverSpawns(path, mapID)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func buildPlan(t *testing.T, name string) (*dungeon.Plan, planexport.Result) {
	t.Helper()
	p, err := dungeon.Load(filepath.Join("..", "..", "dungeons", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := planexport.Build(p, planexport.Options{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return p, res
}

// Deadmines on the forever spawns: every object row (the two clicked Heavy
// Doors, Sneed's and Gilnid's waits resolved to 16400/16399, the gunpowder,
// the cannon, the Iron Clad Door) names a spawned object.
func TestPlanCheckForeverDeadminesObjects(t *testing.T) {
	p, res := buildPlan(t, "deadmines")
	w := foreverWorld(t, deadminesForeverSpawns, 36)
	if fs := planlint.CheckObjects(res.Rows, res.Origins, p, w, foreverServer, 0); len(fs) != 0 {
		t.Fatalf("findings %v, want none", fs)
	}
}

// Without Sneed's and Gilnid's doors the waits fail on the forever entries
// (16400/16399), not on the base 17153: the checker reads the alt_entries.
func TestPlanCheckForeverDeadminesMissingDoors(t *testing.T) {
	p, res := buildPlan(t, "deadmines")
	var kept []string
	var rows []string
	for _, line := range strings.Split(deadminesForeverSpawns, "\n") {
		if strings.HasPrefix(line, "30026185\t") || strings.HasPrefix(line, "30026182\t") {
			continue
		}
		kept = append(kept, line)
		_ = rows
	}
	w := foreverWorld(t, strings.Join(kept, "\n"), 36)
	fs := planlint.CheckObjects(res.Rows, res.Origins, p, w, foreverServer, 0)
	if len(fs) != 2 {
		t.Fatalf("findings %v, want the two missing doors", fs)
	}
	for _, f := range fs {
		if f.Lint != planlint.LintObjects || f.Severity != planlint.SeverityError {
			t.Fatalf("finding %+v, want an objects error", f)
		}
		if !strings.Contains(f.Detail, "16400") && !strings.Contains(f.Detail, "16399") {
			t.Fatalf("finding %+v names no forever entry", f)
		}
	}
}

// TestLintRowsFromARowSkipsTheEarlierObjects: the object pass honours the run's start too. One Heavy Door's object is gone
// (the first use_object row fails on the whole plan); a run that starts at the last object row never opens it.
func TestLintRowsFromARowSkipsTheEarlierObjects(t *testing.T) {
	p, res := buildPlan(t, "deadmines")
	var kept []string
	for _, line := range strings.Split(deadminesForeverSpawns, "\n") {
		if strings.HasPrefix(line, "30026183\t") {
			continue
		}
		kept = append(kept, line)
	}
	path := filepath.Join(t.TempDir(), "spawns.tsv")
	if err := os.WriteFile(path, []byte(strings.Join(kept, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	mesh := navfixture.WriteForeverDir(t, 36, []navfixture.Poly{navfixture.Square(-800, -800, 0, 0, 0)}, nil)
	pl := navmesh.NewForeverPlanner(mesh, nil)
	t.Cleanup(pl.Close)
	objects := func(start *planlint.Start) int {
		t.Helper()
		fs, _, err := lintRows(res.Rows, res.Origins, pl, "", path, p, true, start)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, f := range fs {
			if f.Lint == planlint.LintObjects {
				n++
			}
		}
		return n
	}
	if n := objects(nil); n == 0 {
		t.Fatalf("no objects findings on the whole plan, want the missing door's rows")
	}
	last := -1
	for i, s := range res.Rows.Steps {
		switch s.Kind {
		case planexport.KindOpen, planexport.KindOpenProof, planexport.KindUseOn, planexport.KindLoot, planexport.KindWaitObject:
			last = i
		}
	}
	if last < 0 {
		t.Fatal("the plan has no object row")
	}
	row := res.Rows.Steps[last]
	if n := objects(&planlint.Start{Row: last, Point: dungeon.Point{X: row.X, Y: row.Y, Z: row.Z}}); n != 0 {
		t.Fatalf("%d objects findings from the last object row, want none: the missing door is before the start", n)
	}
}

// Deadmines against a creature-only spawn file through lintRows, the
// command's own lint path (planLints -> lintResult -> lintRows): every
// object-backed step fails with a SeverityError naming the forever entry,
// so plan-check --forever refuses the plan (lintErrors > 0 is exit 11);
// Wailing Caverns (no object step) gets no objects finding from the same
// file. A full planCheckCmd run is impossible here: CheckPlanWith's server
// walk replays the 1.12 query (ServerPath), which a Forever tile set
// refuses, so the command exits 2 before any lint runs (pre-existing, not
// this round). The mesh is a flat Forever fixture; the stand-in creature
// row sits far from both plans' walks, so only the object list is judged.
func TestPlanCheckForeverEmptyObjectsFailsDeadminesPassesWailingCaverns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spawns.tsv")
	// Deadmines's own creatures would sit here; one distant spawn stands in:
	// creature presence is not what this test judges, only the object list
	// being empty.
	if err := os.WriteFile(path, []byte("guid\tentry\tx\ty\tz\tmovetype\n27368\t3653\t-3000\t-3000\t0\t1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// One flat Forever tile per plan map, named for a point the plan walks
	// (DM Sneed's door, WC the entrance), so the placement lints answer
	// on-mesh and only the object list is judged.
	mesh := func(mapID uint32, x, y float32) *navmesh.Planner {
		t.Helper()
		p := navmesh.NewForeverPlanner(navfixture.WriteForeverDirAt(t, mapID,
			[]navfixture.Poly{navfixture.Square(x-300, y-300, x+300, y+300, 0)}, nil, x, y), nil)
		t.Cleanup(p.Close)
		return p
	}
	check := func(plan string, mapID uint32, atX, atY float32) []planlint.Finding {
		t.Helper()
		p, res := buildPlan(t, plan)
		fs, _, err := lintRows(res.Rows, res.Origins, mesh(mapID, atX, atY), "", path, p, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		var objects []planlint.Finding
		for _, f := range fs {
			if f.Lint == planlint.LintObjects {
				objects = append(objects, f)
			}
		}
		return objects
	}
	dmFS := check("deadmines", 36, -262, -482)
	if len(dmFS) == 0 {
		t.Fatalf("deadmines: no objects findings, want an error per object row")
	}
	found := false
	for _, f := range dmFS {
		if f.Severity != planlint.SeverityError {
			t.Fatalf("deadmines finding %+v, want an objects error", f)
		}
		if strings.Contains(f.Detail, "16400") || strings.Contains(f.Detail, "16399") {
			found = true
		}
	}
	if !found {
		t.Fatalf("deadmines findings name no forever door entry: %v", dmFS)
	}
	if fs := check("wailing_caverns", 43, -3, 229); len(fs) != 0 {
		t.Fatalf("wailing_caverns: findings %v, want none", fs)
	}
}

// --forever reads --spawns as a world export folder or a TSV file: a folder with no export for the map or a missing
// file skips the spawn-based lints with a reason instead of failing.
func TestWorldForLintsForeverNeedsAnExport(t *testing.T) {
	if _, note := worldForLintsForever(t.TempDir(), 36); !strings.Contains(note, "no world export for map 36") {
		t.Fatalf("note %q", note)
	}
	if _, note := worldForLintsForever(filepath.Join(t.TempDir(), "missing.tsv"), 36); !strings.Contains(note, "lints skipped") {
		t.Fatalf("note %q", note)
	}
	if w, note := worldForLintsForever("", 36); w != nil || !strings.Contains(note, "pass --spawns") {
		t.Fatalf("note %q", note)
	}
}

// plan-check --forever walks every point of the run with the client's own route, including the stand the run computes for
// a pull group the plan gives no approach point for. Two floors with a canyon between them (0..40 and
// 60..100 in x) put the stand for the pack at (30, 50), seen from (70, 50), at (51, 50): no box holds a polygon there,
// which is the stand the first live Wailing Caverns run stopped on (2026-11-29, the anacondra_a 3636 pull's computed stand).
func TestPlanCheckForeverWalkPointOffTheMesh(t *testing.T) {
	dir := t.TempDir()
	plan := `{"version": 1, "name": "walkhole", "map": 43,
  "entrance": {"x": 70, "y": 50, "z": 0},
  "legs": [{"name": "one", "to": {"x": 70, "y": 50, "z": 0},
    "pull_groups": [{"entries": [1], "positions": [{"x": 30, "y": 50, "z": 0}], "radius": 10}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "walkhole.json"), []byte(plan), 0o644); err != nil {
		t.Fatal(err)
	}
	mmaps := navfixture.WriteForeverDir(t, 43, []navfixture.Poly{
		navfixture.Square(0, 0, 40, 100, 0),
		navfixture.Square(60, 0, 100, 100, 0),
	}, nil)
	var out, errOut bytes.Buffer
	code := planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "walkhole"}, &out, &errOut)
	if code != exitPlanCheck {
		t.Fatalf("exit %d, want %d\n%s%s", code, exitPlanCheck, out.String(), errOut.String())
	}
	text := out.String()
	if !strings.Contains(text, "1 walk points the run's own walk cannot complete") ||
		!strings.Contains(text, "pull group 1 stand 51.0 50.0 0.0") ||
		!strings.Contains(text, "no walkable polygon") {
		t.Fatalf("output does not name the off-mesh stand:\n%s", text)
	}
}

// TestPlanCheckForeverFromPullGroupStartsTheLints: --from-pull-group starts the run at the group's gather spot, so the
// lints of the leg's own walk and of the groups before it are dropped and the group's own rows are still judged. The leg's
// `to` stands in the canyon between the two floors, so the start has to be the gather spot (the straight line's standoff,
// the router has no route from the leg's start), not the leg start.
func TestPlanCheckForeverFromPullGroupStartsTheLints(t *testing.T) {
	dir := t.TempDir()
	plan := `{"version": 1, "name": "fromgroup", "map": 43,
  "entrance": {"x": 65, "y": 50, "z": 0},
  "legs": [{"name": "one", "to": {"x": 65, "y": 50, "z": 0},
    "pull_groups": [
      {"entries": [9], "positions": [{"x": 30, "y": 50, "z": 0}], "radius": 5, "approach": [{"x": 50, "y": 55, "z": 0}]},
      {"entries": [2], "positions": [{"x": 140, "y": 50, "z": 0}], "radius": 5, "approach": [{"x": 85, "y": 55, "z": 0}]}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "fromgroup.json"), []byte(plan), 0o644); err != nil {
		t.Fatal(err)
	}
	spawns := filepath.Join(dir, "spawns.tsv")
	if err := os.WriteFile(spawns, []byte("guid\tentry\tx\ty\tz\tmovetype\n1\t1\t45\t40\t0\t0\n2\t3\t90\t55\t0\t0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mmaps := navfixture.WriteForeverDir(t, 43, []navfixture.Poly{
		navfixture.Square(0, 0, 60, 100, 0),
		navfixture.Square(70, 0, 200, 100, 0),
	}, nil)
	aggro := func(t *testing.T, out *bytes.Buffer) []planlint.Finding {
		t.Helper()
		var reps []planCheckReport
		if err := json.Unmarshal(out.Bytes(), &reps); err != nil {
			t.Fatalf("the report is not JSON: %v\n%s", err, out.String())
		}
		if len(reps) != 1 {
			t.Fatalf("%d reports, want one", len(reps))
		}
		var fs []planlint.Finding
		for _, f := range reps[0].Lints {
			if f.Lint == planlint.LintAggro {
				fs = append(fs, f)
			}
		}
		return fs
	}
	var out, errOut bytes.Buffer
	code := planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "--spawns", spawns, "--json", "fromgroup"}, &out, &errOut)
	if code != exitPlanCheck {
		t.Fatalf("without --from-pull-group: exit %d, want %d\n%s%s", code, exitPlanCheck, out.String(), errOut.String())
	}
	if fs := aggro(t, &out); len(fs) != 2 {
		t.Fatalf("without --from-pull-group: %d aggro findings %v, want both groups' stands", len(fs), fs)
	}
	out.Reset()
	errOut.Reset()
	code = planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "--spawns", spawns,
		"--from-leg", "0", "--from-pull-group", "1", "--json", "fromgroup"}, &out, &errOut)
	if code != exitPlanCheck {
		t.Fatalf("with --from-pull-group 1: exit %d, want %d\n%s%s", code, exitPlanCheck, out.String(), errOut.String())
	}
	fs := aggro(t, &out)
	if len(fs) != 1 || fs[0].Step != 4 || fs[0].Point != (dungeon.Point{X: 85, Y: 55, Z: 0}) {
		t.Fatalf("with --from-pull-group 1: aggro findings %v, want the group 2 stand at step 4 only", fs)
	}
}

// TestPlanCheckForeverFromPullGroupOnASkippedLegStartsAtTheNextRows: the exporter leaves a skip_export leg out. A check
// started at one of its pull groups must not fall silent: the lints resume at the first exported row after it, and the
// note names the resume. The later leg's stand is inside a hostile's aggro, so the resumed lint reports it.
func TestPlanCheckForeverFromPullGroupOnASkippedLegStartsAtTheNextRows(t *testing.T) {
	dir := t.TempDir()
	plan := `{"version": 1, "name": "skipstart", "map": 43,
  "entrance": {"x": 70, "y": 50, "z": 0},
  "legs": [
    {"name": "skipped", "skip_export": true, "to": {"x": 70, "y": 50, "z": 0},
      "pull_groups": [{"entries": [9], "positions": [{"x": 30, "y": 50, "z": 0}], "radius": 5}]},
    {"name": "later", "to": {"x": 70, "y": 50, "z": 0},
      "pull_groups": [{"entries": [2], "positions": [{"x": 88, "y": 50, "z": 0}], "radius": 5,
        "approach": [{"x": 75, "y": 55, "z": 0}]}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "skipstart.json"), []byte(plan), 0o644); err != nil {
		t.Fatal(err)
	}
	spawns := filepath.Join(dir, "spawns.tsv")
	if err := os.WriteFile(spawns, []byte("guid\tentry\tx\ty\tz\tmovetype\n1\t3\t78\t55\t0\t0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mmaps := navfixture.WriteForeverDir(t, 43, []navfixture.Poly{navfixture.Square(0, 0, 100, 100, 0)}, nil)
	var out, errOut bytes.Buffer
	code := planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "--spawns", spawns,
		"--from-leg", "0", "--from-pull-group", "0", "--json", "skipstart"}, &out, &errOut)
	if code != exitPlanCheck {
		t.Fatalf("exit %d, want %d\n%s%s", code, exitPlanCheck, out.String(), errOut.String())
	}
	var reps []planCheckReport
	if err := json.Unmarshal(out.Bytes(), &reps); err != nil {
		t.Fatalf("the report is not JSON: %v\n%s", err, out.String())
	}
	if len(reps) != 1 {
		t.Fatalf("%d reports, want one", len(reps))
	}
	var aggro []planlint.Finding
	for _, f := range reps[0].Lints {
		if f.Lint == planlint.LintAggro {
			aggro = append(aggro, f)
		}
	}
	if len(aggro) != 1 || aggro[0].Point != (dungeon.Point{X: 75, Y: 55, Z: 0}) {
		t.Fatalf("aggro findings %v, want the later leg's stand", aggro)
	}
	for _, want := range []string{"the lints start at leg 1 (later)", "pull group 1 of leg 0 (skipped) has no exported rows"} {
		if !strings.Contains(reps[0].LintNote, want) {
			t.Fatalf("lint note %q does not say %q", reps[0].LintNote, want)
		}
	}
}

// TestLintsStartNilPlanner: the start of a --from-pull-group check with no planner (no tiles to plan the gather spot on)
// still answers the group's start on the straight line, instead of dereferencing the nil router.
func TestLintsStartNilPlanner(t *testing.T) {
	dir := t.TempDir()
	plan := `{"version": 1, "name": "nilplanner", "map": 43,
  "entrance": {"x": 0, "y": 0, "z": 0},
  "legs": [{"name": "one", "to": {"x": 0, "y": 0, "z": 0},
    "pull_groups": [{"entries": [1], "positions": [{"x": 0, "y": 100, "z": 0}], "radius": 5, "approach": [{"x": 0, "y": 90, "z": 0}]}]}]}`
	path := filepath.Join(dir, "nilplanner.json")
	if err := os.WriteFile(path, []byte(plan), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := dungeon.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	res, err := planexport.Build(p, planexport.Options{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	group := 0
	start, _ := lintsStart(p, res, nil, 0, &group)
	if start == nil || start.Row != 1 {
		t.Fatalf("start %+v, want row 1 (the group's approach)", start)
	}
	// No router: the gather spot is the straight line's 55 yd standoff from the pack, (0, 45).
	if start.Point.X != 0 || math.Abs(float64(start.Point.Y)-45) > 0.1 || start.Point.Z != 0 {
		t.Fatalf("start point %v, want the straight line's standoff 0 45 0", start.Point)
	}
}

// TestPlanCheckForeverParentTile: a parent-tile map is checked on the same parent rule the live run plans with
// (mapchange.go:725, s.opts.Parents). The instance map 389 has only its .mmap; its floor is the parent map 0's tile.
// Without --parent the tile set has nothing for map 389 and the check cannot run; with --parent 389=0 it walks the
// plan.
func TestPlanCheckForeverParentTile(t *testing.T) {
	dir := t.TempDir()
	plan := `{"version": 1, "name": "parentcheck", "map": 389,
  "entrance": {"x": 1000, "y": 2000, "z": 50},
  "legs": [{"name": "one", "to": {"x": 1020, "y": 2010, "z": 50},
    "pull_groups": [{"entries": [1], "positions": [{"x": 1010, "y": 2005, "z": 50}], "radius": 5}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "parentcheck.json"), []byte(plan), 0o644); err != nil {
		t.Fatal(err)
	}
	mmaps := navfixture.WriteForeverDirAt(t, 0, []navfixture.Poly{navfixture.Square(1000, 2000, 1020, 2020, 50)}, nil, 1000, 2000)
	if err := os.WriteFile(filepath.Join(mmaps, "0389.mmap"), navfixture.MmapParamsForever(), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	noparent := planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "parentcheck"}, &out, &errOut)
	if noparent != exitUsage {
		t.Fatalf("without --parent: exit %d, want %d\n%s%s", noparent, exitUsage, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code := planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "--parent", "389=0", "parentcheck"}, &out, &errOut)
	if code == exitUsage {
		t.Fatalf("with --parent 389=0: exit %d (usage)\n%s%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "1 walk hops planned with the run's route") {
		t.Fatalf("with --parent 389=0 the walk is not planned on the parent tile:\n%s", out.String())
	}
}

// TestPlanCheckParentNeedsForever: --parent is the v16 tile set's rule and is refused for the 1.12 planner, rather than
// silently ignored.
func TestPlanCheckParentNeedsForever(t *testing.T) {
	var out, errOut bytes.Buffer
	code := planCheckCmd([]string{"--dir", "../../dungeons", "--mmaps", t.TempDir(), "--parent", "389=0", "zulfarrak"}, &out, &errOut)
	if code != exitUsage || !strings.Contains(errOut.String(), "--parent") || !strings.Contains(errOut.String(), "needs --forever") {
		t.Fatalf("exit %d, err %q; want the --parent/--forever usage error", code, errOut.String())
	}
}

// TestPlanCheckForeverFromLegSkipsTheEarlierWalk: --from-leg starts the run inside the plan, with the legs before it only
// placing the party. The walk check and the lints must not report those legs: without the flag the leg-0 stand is off the
// mesh and the check stops there; with --from-leg 1 only leg 1's hop is planned and the check passes.
func TestPlanCheckForeverFromLegSkipsTheEarlierWalk(t *testing.T) {
	dir := t.TempDir()
	plan := `{"version": 1, "name": "fromleg", "map": 43,
  "entrance": {"x": 70, "y": 50, "z": 0},
  "legs": [
    {"name": "one", "to": {"x": 70, "y": 50, "z": 0},
      "pull_groups": [{"entries": [1], "positions": [{"x": 30, "y": 50, "z": 0}], "radius": 10}]},
    {"name": "two", "to": {"x": 190, "y": 50, "z": 0},
      "pull_groups": [{"entries": [2], "positions": [{"x": 188, "y": 50, "z": 0}], "radius": 5}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "fromleg.json"), []byte(plan), 0o644); err != nil {
		t.Fatal(err)
	}
	// Two floors with the canyon between them: the stand the run computes for the leg-0 pack from the entrance lands
	// in the gap (the walkhole fixture), while leg 1 walks on the entrance's floor. Leg 1's `to` is 120 yd from the
	// party's start and 160 yd from the leg-0 pack: its lint must measure the start, not the pack the run never pulls.
	mmaps := navfixture.WriteForeverDir(t, 43, []navfixture.Poly{
		navfixture.Square(0, 0, 40, 100, 0),
		navfixture.Square(60, 0, 300, 100, 0),
	}, nil)
	var out, errOut bytes.Buffer
	code := planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "fromleg"}, &out, &errOut)
	if code != exitPlanCheck {
		t.Fatalf("without --from-leg: exit %d, want %d\n%s%s", code, exitPlanCheck, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "leg 0 (fromleg) pull group 1 stand") {
		t.Fatalf("without --from-leg the leg-0 walk failure is not reported:\n%s", out.String())
	}
	out.Reset()
	errOut.Reset()
	code = planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "--from-leg", "1", "fromleg"}, &out, &errOut)
	if code != exitOK {
		t.Fatalf("with --from-leg 1: exit %d, want %d\n%s%s", code, exitOK, out.String(), errOut.String())
	}
	text := out.String()
	if !strings.Contains(text, "1 walk hops planned with the run's route") {
		t.Fatalf("with --from-leg 1 the leg-1 hop is not planned:\n%s", text)
	}
	if strings.Contains(text, "leg 0") {
		t.Fatalf("with --from-leg 1 a leg-0 point is still reported:\n%s", text)
	}
}

// TestPlanCheckForeverFromLegSkipsTheEarlierLints: the lints of the legs before --from-leg are dropped too. A spawn stands
// in the aggro of a leg-0 stand, which fails the check; with --from-leg 1 it is not judged.
func TestPlanCheckForeverFromLegSkipsTheEarlierLints(t *testing.T) {
	dir := t.TempDir()
	plan := `{"version": 1, "name": "fromleglint", "map": 43,
  "entrance": {"x": 70, "y": 50, "z": 0},
  "legs": [
    {"name": "one", "to": {"x": 70, "y": 50, "z": 0},
      "pull_groups": [{"entries": [9], "positions": [{"x": 30, "y": 50, "z": 0}], "radius": 5,
        "approach": [{"x": 60, "y": 55, "z": 0}]}]},
    {"name": "two", "to": {"x": 90, "y": 50, "z": 0},
      "pull_groups": [{"entries": [2], "positions": [{"x": 88, "y": 50, "z": 0}], "radius": 5}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "fromleglint.json"), []byte(plan), 0o644); err != nil {
		t.Fatal(err)
	}
	spawns := filepath.Join(dir, "spawns.tsv")
	if err := os.WriteFile(spawns, []byte("guid\tentry\tx\ty\tz\tmovetype\n1\t1\t55\t55\t0\t0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mmaps := navfixture.WriteForeverDir(t, 43, []navfixture.Poly{navfixture.Square(0, 0, 100, 100, 0)}, nil)
	aggroLine := func(text string) bool {
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "step ") && strings.Contains(line, "aggro") {
				return true
			}
		}
		return false
	}
	var out, errOut bytes.Buffer
	code := planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "--spawns", spawns, "fromleglint"}, &out, &errOut)
	if code != exitPlanCheck || !aggroLine(out.String()) {
		t.Fatalf("without --from-leg: exit %d, want the aggro failure\n%s%s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code = planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "--spawns", spawns, "--from-leg", "1", "fromleglint"}, &out, &errOut)
	if code != exitOK {
		t.Fatalf("with --from-leg 1: exit %d, want %d\n%s%s", code, exitOK, out.String(), errOut.String())
	}
	if aggroLine(out.String()) {
		t.Fatalf("with --from-leg 1 the leg-0 aggro finding is still reported:\n%s", out.String())
	}
}

// TestPlanCheckServerStrictNeedsForever: --server-strict is the Forever server query's rule; on a Turtle mesh the 1.12
// server query already fails the check, so the flag is a usage error there.
func TestPlanCheckServerStrictNeedsForever(t *testing.T) {
	var out, errOut bytes.Buffer
	code := planCheckCmd([]string{"--mmaps", "unused", "--server-strict", "someplan"}, &out, &errOut)
	if code != exitUsage {
		t.Fatalf("exit %d, want %d", code, exitUsage)
	}
	if !strings.Contains(errOut.String(), "--server-strict") || !strings.Contains(errOut.String(), "--forever") {
		t.Fatalf("stderr does not name the flag and --forever: %q", errOut.String())
	}
}

// TestPlanCheckForeverServerStrictOnACleanPlan: a plan whose hops ForeverCore's own query takes whole passes with
// --server-strict (the flag only turns its three findings into failures, it adds none).
func TestPlanCheckForeverServerStrictOnACleanPlan(t *testing.T) {
	dir := t.TempDir()
	plan := `{"version": 1, "name": "clean", "map": 43,
  "entrance": {"x": 10, "y": 10, "z": 0},
  "legs": [{"name": "one", "to": {"x": 30, "y": 30, "z": 0},
    "pull_groups": [{"entries": [1], "positions": [{"x": 50, "y": 50, "z": 0}], "radius": 5}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "clean.json"), []byte(plan), 0o644); err != nil {
		t.Fatal(err)
	}
	mmaps := navfixture.WriteForeverDir(t, 43, []navfixture.Poly{navfixture.Square(0, 0, 100, 100, 0)}, nil)
	var out, errOut bytes.Buffer
	code := planCheckCmd([]string{"--dir", dir, "--mmaps", mmaps, "--forever", "--server-strict", "clean"}, &out, &errOut)
	if code != exitOK {
		t.Fatalf("exit %d, want %d\n%s%s", code, exitOK, out.String(), errOut.String())
	}
	if strings.Contains(out.String(), "server partial") || strings.Contains(out.String(), "server nopath") || strings.Contains(out.String(), "server end off") {
		t.Fatalf("a clean plan reported a server finding:\n%s", out.String())
	}
}
