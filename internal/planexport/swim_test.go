package planexport

import (
	"errors"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
)

// swimDoc is one leg whose via, to, a pack point and the boss point are on an x line: a probe can mark a chosen point.
const swimDoc = `{"version":1,"name":"swimcave","status":"live-checked (test)","map":48,
 "entrance":{"x":0,"y":0,"z":0},"legs":[{"name":"one",
 "via":[{"x":5,"y":0,"z":0}],"to":{"x":10,"y":0,"z":0},
 "pull_groups":[{"entries":[100],"positions":[{"x":20,"y":0,"z":0}]},
                {"entries":[101],"positions":[{"x":30,"y":0,"z":0}],"approach":[{"x":28,"y":0,"z":0}]}],
 "boss":{"entry":200,"position":{"x":40,"y":0,"z":0}}}]}`

// TestBuildMarksSwimPoints: every move, pull and boss row whose point the map probe finds in deep water carries
// FlagSwim, and no dry row does. The probe is the export's map answer (plan-export --forever passes navmesh.LiquidAt).
func TestBuildMarksSwimPoints(t *testing.T) {
	p := parsePlan(t, swimDoc)
	wet := map[dungeon.Point]bool{
		{X: 5, Y: 0, Z: 0}:  true, // via
		{X: 10, Y: 0, Z: 0}: true, // to
		{X: 30, Y: 0, Z: 0}: true, // pull group 2's pack point
		{X: 40, Y: 0, Z: 0}: true, // boss
	}
	res, err := Build(p, Options{Source: "test", Swim: func(_ uint32, at dungeon.Point) (bool, error) {
		return wet[at], nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[dungeon.Point]uint32{}
	for _, s := range res.Rows.Steps {
		if s.Kind == KindMove || s.Kind == KindMoveDirect || s.Kind == KindPull || s.Kind == KindBoss {
			got[dungeon.Point{X: s.X, Y: s.Y, Z: s.Z}] = s.Flags
		}
	}
	for at := range wet {
		if got[at]&FlagSwim == 0 {
			t.Errorf("the point %+v has flags %d, want the swim flag %d", at, got[at], FlagSwim)
		}
	}
	for _, at := range []dungeon.Point{{X: 0, Y: 0, Z: 0}, {X: 20, Y: 0, Z: 0}, {X: 28, Y: 0, Z: 0}} {
		if got[at]&FlagSwim != 0 {
			t.Errorf("the dry point %+v has the swim flag", at)
		}
	}
}

// TestBuildWithoutSwimProbeMarksNothing: an export without a navmesh (no --mmaps) cannot probe the water, so no row
// carries the swim flag and a plan whose route enters deep water stays blocked (the module refuses the move).
func TestBuildWithoutSwimProbeMarksNothing(t *testing.T) {
	p := parsePlan(t, swimDoc)
	res, err := Build(p, Options{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Rows.Steps {
		if s.Flags&FlagSwim != 0 {
			t.Fatalf("step %d (%s) carries the swim flag without a map probe", s.Seq, s.Kind)
		}
	}
}

// TestBuildSwimProbeErrorFailsTheExport: a tile set the probe cannot read fails the export instead of writing rows a run
// would refuse at the water.
func TestBuildSwimProbeErrorFailsTheExport(t *testing.T) {
	p := parsePlan(t, swimDoc)
	_, err := Build(p, Options{Source: "test", Swim: func(uint32, dungeon.Point) (bool, error) {
		return false, errors.New("map 48: no tiles")
	}})
	if err == nil || !strings.Contains(err.Error(), "no tiles") {
		t.Fatalf("Build: %v, want the probe's error", err)
	}
}

// TestValidateRefusesTheSwimFlagOnAHold: the module reads the swim flag on a move, pull or boss row only, so the
// exporter refuses it on any other kind instead of writing a row the loader would skip.
func TestValidateRefusesTheSwimFlagOnAHold(t *testing.T) {
	rows := Rows{
		Plan: PlanRow{Plan: "p", Map: 48},
		Legs: []LegRow{{Plan: "p", Leg: 0, Name: "one"}},
		Steps: []StepRow{{
			Plan: "p", Leg: 0, Seq: 0, Kind: KindHold, Flags: FlagSwim, Entries: []uint32{100},
		}},
	}
	err := Validate(rows)
	if err == nil || !strings.Contains(err.Error(), "swim flag") {
		t.Fatalf("Validate: %v, want the swim flag refused on a hold", err)
	}
}

// TestForeverBlackfathomDeepsMigration pins the committed module migration: the deep-water plan exports its five legs
// and 126 swim rows (103 move, 22 pull, 1 boss), and no direct kind carries the flag (the loader would drop the row). The
// 86 extra move rows are the water crossings' kept cut points and the wet pull and boss approach rows (85 of them
// swim rows).
func TestForeverBlackfathomDeepsMigration(t *testing.T) {
	data, err := os.ReadFile("testdata/forever/blackfathom_deeps.sql")
	if err != nil {
		t.Fatal(err)
	}
	reports, err := ParseForever(string(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("%d plans in the migration, want 1", len(reports))
	}
	r := reports[0]
	swims, kinds := 0, map[string]int{}
	for _, s := range r.Rows.Steps {
		if s.Flags&FlagSwim != 0 {
			swims++
			kinds[s.Kind]++
			if s.Kind != KindMove && s.Kind != KindPull && s.Kind != KindBoss {
				t.Errorf("step %d.%d (%s) carries the swim flag", s.Leg, s.Seq, s.Kind)
			}
		}
	}
	if len(r.Rows.Legs) != 5 || len(r.Rows.Steps) != 385 || swims != 126 || kinds[KindMove] != 103 || kinds[KindPull] != 22 || kinds[KindBoss] != 1 {
		t.Fatalf("%d legs, %d steps, %d swim rows (%v); want 5, 385, 126 (103 move, 22 pull, 1 boss)",
			len(r.Rows.Legs), len(r.Rows.Steps), swims, kinds)
	}
	if len(r.Units) != 149 || len(r.Bosses) != 5 {
		t.Fatalf("%d unit rows and %d boss rows, want 149 and 5", len(r.Units), len(r.Bosses))
	}
}

// TestForeverBlackfathomDeepsSwimHops: every consecutive hop into or out of a swim row in the committed migration stays
// inside the run leader's 60-yd reach, measured in 3-D. The first live run stopped on the pool crossing this pins: the
// export then left one 126-yd hop between the dry sides of leg 2.
func TestForeverBlackfathomDeepsSwimHops(t *testing.T) {
	data, err := os.ReadFile("testdata/forever/blackfathom_deeps.sql")
	if err != nil {
		t.Fatal(err)
	}
	reports, err := ParseForever(string(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("%d plans in the migration, want 1", len(reports))
	}
	steps := reports[0].Rows.Steps
	checked := 0
	for i := 1; i < len(steps); i++ {
		a, b := steps[i-1], steps[i]
		if a.Leg != b.Leg || b.Seq != a.Seq+1 {
			continue
		}
		if a.Flags&FlagSwim == 0 && b.Flags&FlagSwim == 0 {
			continue
		}
		checked++
		dx, dy, dz := float64(a.X-b.X), float64(a.Y-b.Y), float64(a.Z-b.Z)
		if d := math.Sqrt(dx*dx + dy*dy + dz*dz); d > 60.0+0.01 {
			t.Errorf("step %d.%d to %d.%d is %.1f yd: over the run leader's 60-yd reach", a.Leg, a.Seq, b.Leg, b.Seq, d)
		}
	}
	if checked == 0 {
		t.Fatal("no hop touches a swim row: the migration lost its swim rows")
	}
}

// TestValidateRefusesTheSwimFlagOnADirectHop: no direct kind carries the swim flag (the loader drops a move_direct row
// that does, and refuses every flag on move_hop_exact), so the exporter refuses it there too.
func TestValidateRefusesTheSwimFlagOnADirectHop(t *testing.T) {
	for _, kind := range []string{KindMoveDirect, KindMoveHopExact} {
		rows := Rows{
			Plan: PlanRow{Plan: "p", Map: 48},
			Legs: []LegRow{{Plan: "p", Leg: 0, Name: "one"}},
			Steps: []StepRow{
				{Plan: "p", Leg: 0, Seq: 0, Kind: kind, Flags: FlagSwim, X: 1, Y: 2, Z: 3},
			},
		}
		err := Validate(rows)
		if err == nil || !strings.Contains(err.Error(), "swim flag") {
			t.Errorf("Validate on a %s: %v, want the swim flag refused", kind, err)
		}
	}
}

// swimDirectDoc is swimDoc with a direct via: the plain via at x=5, the direct hop at x=15, then the leg's to at x=20.
const swimDirectDoc = `{"version":1,"name":"swimdirect","status":"live-checked (test)","map":48,
 "entrance":{"x":0,"y":0,"z":0},"legs":[{"name":"one",
 "via":[{"x":5,"y":0,"z":0},{"x":15,"y":0,"z":0,"direct":true}],"to":{"x":20,"y":0,"z":0},
 "pull_groups":[{"entries":[100],"positions":[{"x":30,"y":0,"z":0}]}],
 "boss":{"entry":200,"position":{"x":40,"y":0,"z":0}}}]}`

// TestBuildWetDirectBecomesPlainMove: a direct hop whose point is in deep water is written as a plain move at the same
// point, carrying the swim flag; the loader would drop a flagged move_direct. The exporter warns about the change.
func TestBuildWetDirectBecomesPlainMove(t *testing.T) {
	p := parsePlan(t, swimDirectDoc)
	wet := map[dungeon.Point]bool{{X: 15, Y: 0, Z: 0}: true}
	res, err := Build(p, Options{Source: "test", Swim: func(_ uint32, at dungeon.Point) (bool, error) {
		return wet[at], nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	var got *StepRow
	for i := range res.Rows.Steps {
		s := &res.Rows.Steps[i]
		if s.X == 15 && s.Y == 0 && s.Z == 0 {
			if got != nil {
				t.Fatalf("two rows at the direct point")
			}
			got = s
		}
		if s.Kind != KindMove && s.Kind != KindPull && s.Kind != KindBoss && s.Flags&FlagSwim != 0 {
			t.Errorf("step %d (%s) carries the swim flag", s.Seq, s.Kind)
		}
	}
	if got == nil {
		t.Fatal("no row at the direct point")
	}
	if got.Kind != KindMove || got.Flags&FlagSwim == 0 {
		t.Fatalf("the wet direct point is %s with flags %d, want a move with the swim flag", got.Kind, got.Flags)
	}
	warned := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "direct hop") && strings.Contains(w, "plain move") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("no warning about the rewritten direct hop: %q", res.Warnings)
	}
}

// TestBuildWetExactHopFailsTheExport: a move_hop_exact cannot become a plain move (the exact move before it only launches
// that kind) and carries no flag, so the export refuses the wet hop with its point instead of writing a row a run stops at.
func TestBuildWetExactHopFailsTheExport(t *testing.T) {
	p := parsePlan(t, `{"version":1,"name":"swimexact","status":"live-checked (test)","map":48,
 "entrance":{"x":0,"y":0,"z":0},"legs":[{"name":"one",
 "via":[{"x":5,"y":0,"z":0,"exact":true},{"x":15,"y":0,"z":0,"direct":true}],"to":{"x":20,"y":0,"z":0},
 "pull_groups":[{"entries":[100],"positions":[{"x":30,"y":0,"z":0}]}]}]}`)
	_, err := Build(p, Options{Source: "test", Swim: func(_ uint32, at dungeon.Point) (bool, error) {
		return at == (dungeon.Point{X: 15, Y: 0, Z: 0}), nil
	}})
	if err == nil || !strings.Contains(err.Error(), "deep water") || !strings.Contains(err.Error(), "move_hop_exact") {
		t.Fatalf("Build: %v, want the wet exact hop refused", err)
	}
}

// TestBuildCutsAWetBossHopWithoutApproachHops: a boss whose point is in deep water farther than the run leader's reach gets
// approach rows from the Forever export even without ApproachHops: the run leader's own approach hops walk, so an
// un-cut hop across water stops it at the water's edge (Blackfathom Deeps leg 2: a 144-yd hop to a boss in the pool). A dry
// boss keeps its one hop, which the run leader walks itself.
func TestBuildCutsAWetBossHopWithoutApproachHops(t *testing.T) {
	const doc = `{"version":1,"name":"wetboss","status":"live-checked (test)","map":48,
 "entrance":{"x":0,"y":0,"z":0},"legs":[{"name":"one","to":{"x":10,"y":0,"z":0},
 "boss":{"entry":200,"position":{"x":120,"y":0,"z":0}}}]}`
	cut := func(_ uint32, from, to dungeon.Point) ([]dungeon.Point, []CutNote, error) {
		if to.X != 120 || from.X != 10 {
			t.Fatalf("cut from %+v to %+v, want the leg's move to the boss", from, to)
		}
		return []dungeon.Point{{X: 40, Y: 0, Z: 0}}, nil, nil
	}
	swim := func(_ uint32, at dungeon.Point) (bool, error) { return at.X == 120, nil }
	res, err := Build(parsePlan(t, doc), Options{Source: "test", Cut: cut, Swim: swim})
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(res.Rows, 0); strings.Join(got, " ") != "move move move boss" {
		t.Fatalf("leg 0 rows %v, want move, move, move, boss (the cut approach to the wet boss)", got)
	}
	var approach []StepRow
	for _, s := range res.Rows.Steps {
		if s.Kind == KindMove && s.Comment == "approach path" {
			approach = append(approach, s)
		}
	}
	if len(approach) != 2 || approach[0].X != 40 || approach[len(approach)-1].X != 90 {
		t.Fatalf("approach rows %+v, want 40 and 90 (the last within the run leader's reach of the boss)", approach)
	}
	last := approach[len(approach)-1]
	if d := dist3(dungeon.Point{X: last.X, Y: last.Y, Z: last.Z}, dungeon.Point{X: 120, Y: 0, Z: 0}); d > dungeon.RunLeaderReachYd {
		t.Fatalf("the last approach row is %.1f yd from the boss (at most %d)", d, dungeon.RunLeaderReachYd)
	}
	// The dry boss keeps its own hop: the run leader walks it.
	dry, err := Build(parsePlan(t, doc), Options{Source: "test", Cut: cut, Swim: func(uint32, dungeon.Point) (bool, error) { return false, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(kinds(dry.Rows, 0), " "); got != "move boss" {
		t.Fatalf("dry boss rows %s, want move, boss", got)
	}
}
