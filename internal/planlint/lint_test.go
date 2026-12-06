package planlint

import (
	"errors"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/planexport"
	"github.com/pjerra/forever-agent/internal/worldspawn"
)

// fakeNav answers the lints' queries: a flat ground at the point unless a query is scripted.
type fakeNav struct {
	floors  func(x, y, lo, hi float32) ([]navmesh.Floor, error)
	nearest func(p navmesh.Vec3) (navmesh.Vec3, bool, error)
	ray     func(from, to navmesh.Vec3) (navmesh.Ray, error)
}

func (f fakeNav) Floors(_ uint32, x, y, lo, hi float32) ([]navmesh.Floor, error) {
	if f.floors != nil {
		return f.floors(x, y, lo, hi)
	}
	return nil, nil
}

func (f fakeNav) Nearest(_ uint32, p navmesh.Vec3) (navmesh.Vec3, bool, error) {
	if f.nearest != nil {
		return f.nearest(p)
	}
	return p, true, nil
}

func (f fakeNav) Raycast(_ uint32, from, to navmesh.Vec3) (navmesh.Ray, error) {
	if f.ray != nil {
		return f.ray(from, to)
	}
	return navmesh.Ray{Known: true, Clear: true}, nil
}

func move(x, y, z float32) planexport.StepRow {
	return planexport.StepRow{Kind: planexport.KindMove, X: x, Y: y, Z: z}
}

func pull(x, y, z float32, entries ...uint32) planexport.StepRow {
	return planexport.StepRow{Kind: planexport.KindPull, X: x, Y: y, Z: z, Radius: 3, Entries: entries}
}

func rowsOf(steps ...planexport.StepRow) planexport.Rows {
	for i := range steps {
		steps[i].Leg, steps[i].Seq = 0, i
	}
	return planexport.Rows{Plan: planexport.PlanRow{Plan: "t", Map: 1}, Legs: []planexport.LegRow{{Plan: "t"}}, Steps: steps}
}

func lintOne(t *testing.T, rows planexport.Rows, nav Nav, world *worldspawn.World) []Finding {
	t.Helper()
	fs, err := Lint(rows, nav, Options{Map: 1, Level: 60, World: world})
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func wantOnly(t *testing.T, fs []Finding, lint string) {
	t.Helper()
	c := Counts(fs)
	if c[lint] != 1 || len(fs) != 1 {
		t.Fatalf("findings %v, want one %s", fs, lint)
	}
}

// A point on a NavWater floor. A plain walk that stops there is a wade (the module wades the shallows in an instance),
// so it is a warning; a stand or a gather there is the error the run leader refuses.
func TestLintWaterOwnFloorWalkIsAWade(t *testing.T) {
	nav := fakeNav{floors: func(x, y, lo, hi float32) ([]navmesh.Floor, error) {
		return []navmesh.Floor{{Z: 0, Flags: navmesh.NavWater}}, nil
	}}
	fs := lintOne(t, rowsOf(move(0, 0, 0)), nav, nil)
	wantOnly(t, fs, LintWater)
	if fs[0].Severity == SeverityError {
		t.Fatalf("severity %v, want a warning for a walk row on the water's own floor", fs[0].Severity)
	}
}

// A floorless point that floats on a water surface (the live blackfathom_deeps refusal): the walk to it is a swim, so a
// move or a hold that stops there is an error.
func TestLintWaterGapWalkIsAnError(t *testing.T) {
	nav := fakeNav{floors: func(x, y, lo, hi float32) ([]navmesh.Floor, error) {
		if x == 0 && y == 0 {
			return nil, nil // the point is in a hole of the mesh
		}
		if x*x+y*y <= navmesh.LiquidGapNearYd*navmesh.LiquidGapNearYd+0.01 {
			return []navmesh.Floor{{Z: 0, Flags: navmesh.NavWater}}, nil
		}
		return nil, nil
	}}
	fs := lintOne(t, rowsOf(move(0, 0, 0)), nav, nil)
	wantOnly(t, fs, LintWater)
	if fs[0].Severity != SeverityError {
		t.Fatalf("severity %v, want an error for a walk to a point that floats on a water surface", fs[0].Severity)
	}
}

// A point on plain ground but under the water surface of a nearby NavWater floor (the lake bed the mmap generator flags dry).
func TestLintWaterUnderNearbySurface(t *testing.T) {
	nav := fakeNav{floors: func(x, y, lo, hi float32) ([]navmesh.Floor, error) {
		if x == 0 && y == 0 {
			return []navmesh.Floor{{Z: 0, Flags: navmesh.NavGround}}, nil
		}
		if x == navmesh.LiquidNearYd && lo <= 5 && hi >= 5 {
			return []navmesh.Floor{{Z: 5, Flags: navmesh.NavGround | navmesh.NavWater}}, nil
		}
		return nil, nil
	}, nearest: func(p navmesh.Vec3) (navmesh.Vec3, bool, error) {
		return p, true, nil
	}}
	fs := lintOne(t, rowsOf(move(0, 0, 0)), nav, nil)
	wantOnly(t, fs, LintWater)
	if !strings.Contains(fs[0].Detail, "NavWater floor stands") {
		t.Fatalf("detail %q does not name the nearby surface", fs[0].Detail)
	}
}

// A point 2 yd above the nearest floor.
func TestLintOffFloor(t *testing.T) {
	nav := fakeNav{nearest: func(p navmesh.Vec3) (navmesh.Vec3, bool, error) {
		return navmesh.Vec3{p[0], p[1], p[2] - 2}, true, nil
	}}
	wantOnly(t, lintOne(t, rowsOf(move(0, 0, 0)), nav, nil), LintOffFloor)
}

// A point 1.5 yd from a mesh edge.
func TestLintEdge(t *testing.T) {
	nav := fakeNav{ray: func(navmesh.Vec3, navmesh.Vec3) (navmesh.Ray, error) {
		return navmesh.Ray{Known: true, Hit: 1.5}, nil
	}}
	wantOnly(t, lintOne(t, rowsOf(move(0, 0, 0)), nav, nil), LintEdge)
}

// A point with another floor 5 yd above it (and within 4.5 yd across).
func TestLintLedge(t *testing.T) {
	nav := fakeNav{floors: func(x, y, lo, hi float32) ([]navmesh.Floor, error) {
		if x == 0 && y == 0 {
			return []navmesh.Floor{{Z: 0, Flags: navmesh.NavGround}}, nil
		}
		return []navmesh.Floor{{Z: 5, Flags: navmesh.NavGround}}, nil
	}}
	wantOnly(t, lintOne(t, rowsOf(move(0, 0, 0)), nav, nil), LintLedge)
}

// A hop of 1 yd between two rows.
func TestLintShortHop(t *testing.T) {
	wantOnly(t, lintOne(t, rowsOf(move(10, 0, 0), move(11, 0, 0)), fakeNav{}, nil), LintShortHop)
}

func worldOf(spawns ...worldspawn.Spawn) *worldspawn.World {
	return &worldspawn.World{Map: 1, Spawns: spawns}
}

// The move before a pull stands 10 yd from a hostile unit no row pulls: inside its 20 yd aggro plus 8.
func TestLintAggro(t *testing.T) {
	w := worldOf(worldspawn.Spawn{GUID: 1, Entry: 11, Name: "guard", LevelMax: 60, DetectionYd: 20, Faction: 14,
		Pos: dungeon.Point{X: 10, Y: 0, Z: 0}})
	wantOnly(t, lintOne(t, rowsOf(move(0, 0, 0), pull(50, 0, 0, 999)), fakeNav{}, w), LintAggro)
}

// TestLintFromARowDoesNotCountThePacksBeforeIt: a run placed at a row inside the plan did not pull the packs the rows
// before it pull, so a stand after the start that lies inside one of those packs' aggro is still a finding. The pull at
// row 0 takes the guard at (10, 0); the run starts at row 1 (the stand), 10 yd from it.
func TestLintFromARowDoesNotCountThePacksBeforeIt(t *testing.T) {
	w := worldOf(worldspawn.Spawn{GUID: 1, Entry: 11, Name: "guard", LevelMax: 60, DetectionYd: 20, Faction: 14,
		Pos: dungeon.Point{X: 10, Y: 0, Z: 0}})
	rows := rowsOf(pull(10, 0, 0, 11), move(0, 0, 0), pull(50, 0, 0, 999))
	if fs := lintOne(t, rows, fakeNav{}, w); len(fs) != 0 {
		t.Fatalf("the whole plan reports %v; the guard stands where its own pull takes it", fs)
	}
	fs, err := Lint(rows, fakeNav{}, Options{Map: 1, Level: 60, World: w,
		Start: &Start{Row: 1, Point: dungeon.Point{X: 0, Y: 0, Z: 0}}})
	if err != nil {
		t.Fatal(err)
	}
	wantOnly(t, fs, LintAggro)
}

// TestLintStandLeavesOutOnlyItsOwnPack: a stand leaves out the pack its pull row takes, not every spawn of the row's
// entries. A pack of the same entry that stands outside the row's reach is another pack, and its aggro at the stand is a
// finding (a partial run placed at the stand body-pulls it).
func TestLintStandLeavesOutOnlyItsOwnPack(t *testing.T) {
	w := worldOf(
		worldspawn.Spawn{GUID: 1, Entry: 11, Name: "target", LevelMax: 60, DetectionYd: 20, Faction: 14,
			Pos: dungeon.Point{X: 50, Y: 0, Z: 0}},
		worldspawn.Spawn{GUID: 2, Entry: 11, Name: "other", LevelMax: 60, DetectionYd: 20, Faction: 14,
			Pos: dungeon.Point{X: 10, Y: 0, Z: 0}},
	)
	// The move at (0, 0) is the stand for the pull at (50, 0) listing entry 11; the other pack of that entry stands 10
	// yd from the stand and 40 yd from the pull's point, so the pull's reach does not take it.
	wantOnly(t, lintOne(t, rowsOf(move(0, 0, 0), pull(50, 0, 0, 11)), fakeNav{}, w), LintAggro)
}

// TestLintStartSkipsTheRowsBeforeIt: a run placed inside the plan starts at its start row, so a navmesh read only a
// skipped row needs cannot abort the check of the part the run walks. The skipped row stands where the mesh answers an
// error; the start row's stand is inside the guard's aggro and is reported.
func TestLintStartSkipsTheRowsBeforeIt(t *testing.T) {
	w := worldOf(worldspawn.Spawn{GUID: 1, Entry: 11, Name: "guard", LevelMax: 60, DetectionYd: 20, Faction: 14,
		Pos: dungeon.Point{X: 10, Y: 0, Z: 0}})
	rows := rowsOf(move(10, 0, 0), move(0, 0, 0), pull(50, 0, 0, 999))
	nav := fakeNav{floors: func(x, y, lo, hi float32) ([]navmesh.Floor, error) {
		if x == 10 {
			return nil, errors.New("corrupt tile")
		}
		return nil, nil
	}}
	fs, err := Lint(rows, nav, Options{Map: 1, Level: 60, World: w, Start: &Start{Row: 1, Point: dungeon.Point{X: 0, Y: 0, Z: 0}}})
	if err != nil {
		t.Fatalf("the check read a row before its start: %v", err)
	}
	wantOnly(t, fs, LintAggro)
}

// TestLintStartCountsOnlyThePullsTheRunMakes: a run placed inside the plan starts at its start row, so a spawn the skipped
// pull row would have owned is not counted as already pulled. The retained pull owns it and its two bodies exceed the
// row's own ceiling; with the whole plan's rows the pull owns nothing and the joiner lint stays silent.
func TestLintStartCountsOnlyThePullsTheRunMakes(t *testing.T) {
	w := worldOf(
		worldspawn.Spawn{GUID: 1, Entry: 11, Name: "a", LevelMax: 60, DetectionYd: 20, Faction: 14, Pos: dungeon.Point{X: 0, Y: 25, Z: 0}},
		worldspawn.Spawn{GUID: 2, Entry: 11, Name: "b", LevelMax: 60, DetectionYd: 20, Faction: 14, Pos: dungeon.Point{X: 0, Y: 26, Z: 0}},
	)
	row := func(x, y float32, item uint32) planexport.StepRow {
		return planexport.StepRow{Kind: planexport.KindPull, X: x, Y: y, Z: 0, Radius: 30, Entries: []uint32{11}, Item: item}
	}
	rows := rowsOf(row(1, 0, 0), move(0, 1, 0), row(1, 50, 1))
	fs, err := Lint(rows, fakeNav{}, Options{Map: 1, Level: 60, World: w, Start: &Start{Row: 1, Point: dungeon.Point{X: 0, Y: 1, Z: 0}}})
	if err != nil {
		t.Fatal(err)
	}
	wantOnly(t, fs, LintJoiners)
	if fs[0].Severity != SeverityError {
		t.Fatalf("finding %v, want an error: the bodies are over the row's 1", fs[0])
	}
}

// serverNav is fakeNav with the server's own query for the reach and arrival lints.
type serverNav struct {
	fakeNav
	server func(from, to navmesh.Vec3) (navmesh.ServerPath, error)
}

func (n serverNav) ServerPath(_ uint32, from, to navmesh.Vec3) (navmesh.ServerPath, error) {
	return n.server(from, to)
}

func (n serverNav) Plan(_ uint32, from, to navmesh.Vec3) (navmesh.Path, error) {
	return navmesh.Path{}, nil
}

// TestLintStartChecksTheFirstHop: the first row a run placed inside the plan checks is walked from the party's start
// point, so the server's NOPATH answer for that hop is reported. The rows before the start are not read.
func TestLintStartChecksTheFirstHop(t *testing.T) {
	nav := serverNav{server: func(from, to navmesh.Vec3) (navmesh.ServerPath, error) {
		if from[0] == 10 {
			return navmesh.ServerPath{Type: navmesh.PathNoPath}, nil
		}
		return navmesh.ServerPath{Type: navmesh.PathNormal, ActualEnd: to}, nil
	}}
	rows := rowsOf(move(100, 0, 0), move(0, 1, 0), pull(50, 0, 0, 999))
	fs, err := Lint(rows, nav, Options{Map: 1, Level: 60, Start: &Start{Row: 1, Point: dungeon.Point{X: 10}}})
	if err != nil {
		t.Fatal(err)
	}
	wantOnly(t, fs, LintReach)
	if fs[0].Step != 2 {
		t.Fatalf("finding %v, want the start row", fs[0])
	}
}

// TestLintStartKeepsThePatrolsAlive: a patrol a skipped pull row lists is still alive for a run placed inside the plan,
// so a stand near its lane is a finding. The whole plan exempts it (the earlier pull takes it).
func TestLintStartKeepsThePatrolsAlive(t *testing.T) {
	w := &worldspawn.World{Map: 1,
		Spawns: []worldspawn.Spawn{{GUID: 1, Entry: 7, Name: "patroller", LevelMax: 60, DetectionYd: 20, Faction: 14,
			Pos: dungeon.Point{X: 0, Y: 0, Z: 0}}},
		Patrols: []worldspawn.Patrol{{Entries: []uint32{7}, SpawnGUIDs: []uint64{1},
			Path: []dungeon.Point{{X: 0, Y: 0, Z: 0}, {X: 100, Y: 0, Z: 0}}}}}
	rows := rowsOf(pull(0, 1, 0, 7), move(0, 20, 0), pull(50, 0, 0, 999))
	if fs := lintOne(t, rows, fakeNav{}, w); len(fs) != 0 {
		t.Fatalf("whole-plan findings %v, want none: the first pull takes the patrol", fs)
	}
	fs, err := Lint(rows, fakeNav{}, Options{Map: 1, Level: 60, World: w,
		Start: &Start{Row: 1, Point: dungeon.Point{X: 0, Y: 20}}})
	if err != nil {
		t.Fatal(err)
	}
	wantOnly(t, fs, LintPatrol)
}

// A point 2 yd from a patrol lane whose patroller no row pulls.
func TestLintPatrol(t *testing.T) {
	w := &worldspawn.World{Map: 1,
		Spawns: []worldspawn.Spawn{{GUID: 7, Entry: 77, Name: "walker", LevelMax: 60, DetectionYd: 20, Faction: 14}},
		Patrols: []worldspawn.Patrol{{ID: "7", SpawnGUIDs: []uint64{7}, Entries: []uint32{77}, Name: "walker",
			Path: []dungeon.Point{{X: 0, Y: 0, Z: 0}, {X: 0, Y: 20, Z: 0}, {X: 20, Y: 20, Z: 0}, {X: 20, Y: 0, Z: 0}}}}}
	wantOnly(t, lintOne(t, rowsOf(move(2, 5, 0)), fakeNav{}, w), LintPatrol)
}

// A point on open ground away from every unit passes.
func TestLintPasses(t *testing.T) {
	w := worldOf(worldspawn.Spawn{GUID: 1, Entry: 11, Name: "far", LevelMax: 60, DetectionYd: 20, Faction: 14,
		Pos: dungeon.Point{X: 300, Y: 0, Z: 0}})
	if fs := lintOne(t, rowsOf(move(0, 0, 0), move(40, 0, 0)), fakeNav{}, w); len(fs) != 0 {
		t.Fatalf("findings %v", fs)
	}
}

// foreverNav is a fakeNav on a Forever mesh: water is 0x04 and 0x08 is magma or slime (navmesh.Format.Terrain).
type foreverNav struct{ fakeNav }

func (foreverNav) WaterFlag() uint16 { return navmesh.Forever.Terrain().Water }

func bothEnds(fs []Finding) bool {
	for _, f := range fs {
		if strings.Contains(f.Detail, "both ends on NavWater") {
			return true
		}
	}
	return false
}

// TestLintBothEndsWaterReadsTheMeshsWaterBit: a walk between two Forever water cells (0x04) is the core's straight swim line,
// and one between two lava cells (0x08, the 1.12 water bit) is not.
func TestLintBothEndsWaterReadsTheMeshsWaterBit(t *testing.T) {
	floorsOf := func(flags uint16) fakeNav {
		return fakeNav{floors: func(x, y, lo, hi float32) ([]navmesh.Floor, error) {
			return []navmesh.Floor{{Z: 0, Flags: flags}}, nil
		}}
	}
	rows := func() planexport.Rows { return rowsOf(move(10, 0, 0), move(40, 0, 0)) }
	if fs := lintOne(t, rows(), foreverNav{floorsOf(0x04)}, nil); !bothEnds(fs) {
		t.Errorf("two Forever water floors: no both-ends finding in %v", fs)
	}
	if fs := lintOne(t, rows(), foreverNav{floorsOf(0x08)}, nil); bothEnds(fs) {
		t.Errorf("two Forever lava floors read as water: %v", fs)
	}
	// the 1.12 bits are unchanged for a reader with no table
	if fs := lintOne(t, rows(), floorsOf(navmesh.NavWater), nil); !bothEnds(fs) {
		t.Errorf("two 1.12 water floors: no both-ends finding in %v", fs)
	}
}

// TestLintWetHoldDestination: a hold the party walks to (not on its own spot) gets the point lints, so a hold on a
// floorless point that floats on a water surface is an error like such a move. A hold on the row before it is worked where
// the party stands and is not judged.
func TestLintWetHoldDestination(t *testing.T) {
	const hx, hy = 40, 0
	gapNav := fakeNav{floors: func(x, y, lo, hi float32) ([]navmesh.Floor, error) {
		if x == hx && y == hy {
			return nil, nil // the hold's own point is in a hole of the mesh
		}
		dx, dy := x-hx, y-hy
		if dx*dx+dy*dy <= navmesh.LiquidGapNearYd*navmesh.LiquidGapNearYd+0.01 {
			return []navmesh.Floor{{Z: 0, Flags: navmesh.NavWater}}, nil
		}
		return []navmesh.Floor{{Z: 0, Flags: navmesh.NavGround}}, nil
	}}
	hold := planexport.StepRow{Kind: planexport.KindHold, X: hx, Y: hy, Z: 0}
	fs := lintOne(t, rowsOf(move(0, 0, 0), hold), gapNav, nil)
	found := false
	for _, f := range fs {
		if f.Step == 2 && f.Lint == LintWater && f.Severity == SeverityError {
			found = true
		}
	}
	if !found {
		t.Fatalf("findings %v, want a water error on the hold at step 2", fs)
	}
	// A hold on the water's own floor is a wade, and one on the move's own spot: no hop, no water finding.
	wadeNav := fakeNav{floors: func(x, y, lo, hi float32) ([]navmesh.Floor, error) {
		return []navmesh.Floor{{Z: 0, Flags: navmesh.NavWater}}, nil
	}}
	fs = lintOne(t, rowsOf(move(0, 0, 0), hold), wadeNav, nil)
	for _, f := range fs {
		if f.Step == 2 && f.Lint == LintWater && f.Severity == SeverityError {
			t.Fatalf("findings %v, want the hold on the water's own floor to stay a warning", fs)
		}
	}
	fs = lintOne(t, rowsOf(move(0, 0, 0), planexport.StepRow{Kind: planexport.KindHold, X: 0, Y: 0, Z: 0}), fakeNav{}, nil)
	if c := Counts(fs); c[LintWater] != 0 {
		t.Fatalf("findings %v, want no water finding on a same-spot hold", fs)
	}
}

// A swim row: plan-export's map probe found the point in deep water, so the export set FlagSwim. The point is
// information (the run swims it at the surface with AiPlayerbot.DungeonRunSwim = 1), never a water error, and the swim
// finding names the setting the rows need.
func TestLintSwimPointIsInformation(t *testing.T) {
	nav := fakeNav{floors: func(x, y, lo, hi float32) ([]navmesh.Floor, error) {
		if x == 0 && y == 0 {
			return nil, nil // the point floats in a hole of the mesh over the pool
		}
		if x*x+y*y <= navmesh.LiquidGapNearYd*navmesh.LiquidGapNearYd+0.01 {
			return []navmesh.Floor{{Z: 0, Flags: navmesh.NavWater}}, nil
		}
		return nil, nil
	}}
	s := move(0, 0, 0)
	s.Flags = planexport.FlagSwim
	fs := lintOne(t, rowsOf(s), nav, nil)
	c := Counts(fs)
	if c[LintSwim] != 1 || c[LintWater] != 1 || len(fs) != 2 {
		t.Fatalf("findings %v, want one swim and one water finding", fs)
	}
	for _, f := range fs {
		if f.Severity == SeverityError {
			t.Fatalf("finding %+v fails the check, want information", f)
		}
		if f.Lint == LintSwim && !strings.Contains(f.Detail, "DungeonRunSwim") {
			t.Fatalf("swim detail %q does not name the server setting", f.Detail)
		}
	}
}

// A swim stand: the flagged move row a pull is fought from is not the water error an unflagged stand is.
func TestLintSwimStandIsNotAnError(t *testing.T) {
	nav := fakeNav{floors: func(x, y, lo, hi float32) ([]navmesh.Floor, error) {
		return []navmesh.Floor{{Z: 0, Flags: navmesh.NavWater}}, nil
	}}
	stand := move(0, 0, 0)
	stand.Flags = planexport.FlagSwim
	fs := lintOne(t, rowsOf(stand, pull(1, 0, 0, 100)), nav, nil)
	for _, f := range fs {
		if f.Lint == LintWater && f.Severity == SeverityError {
			t.Fatalf("the swim stand is a water error: %+v", f)
		}
	}
	if Counts(fs)[LintSwim] == 0 {
		t.Fatalf("findings %v, want the swim information", fs)
	}
}
