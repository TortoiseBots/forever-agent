package planexport

import (
	"errors"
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
