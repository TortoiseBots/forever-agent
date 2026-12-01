package runmap

// The adapter over a serve record (`forever serve --record`): no run summary and no plan, the map from the frames
// themselves, and one run per map when the record crosses an area change.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/mapview"
)

// serveRun is the synthetic record's run id and its two hostile guids.
const serveRun = "serve-20261120T120000Z"

// writeServeRecord writes a trace as `forever serve --record` writes it: a header with the starting map, one frame
// a tick with Self and the hostiles in view, a map_change event at the crossing, and an end. When twoMaps is false
// every frame is on map 36.
func writeServeRecord(t *testing.T, dir string, twoMaps bool) string {
	t.Helper()
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	env := func(k string, t int) string {
		return fmt.Sprintf(`{"v":1,"k":"%s","run":"%s","src":"agent","t":%d`, k, serveRun, t)
	}
	line(`%s,"schema":"bt-trace","scope":"party","start_unix":1700000000,"interval_ms":1000,`+
		`"max_bytes":33554432,"map":36,"instance":0,"caps":[],"source":"forever_serve_map","mode":"serve",`+
		`"start":"2023-11-14T22:13:20Z"}`, env("header", 0))
	mob := func(g string, entry int, name string) string {
		return fmt.Sprintf(`{"v":1,"k":"mobs","run":"%s","src":"agent","t":0,"g":"%s","entry":%d,"name":"%s"}`,
			serveRun, g, entry, name)
	}
	line("%s", mob("0x000000000000000000000000000000c1", 299, "Creature A"))
	line("%s", mob("0x000000000000000000000000000000c2", 300, "Creature B"))
	for sec := range 10 {
		m := 36
		x := 100 + 2*sec
		y := 200
		g := "0x000000000000000000000000000000c1"
		if twoMaps && sec >= 5 {
			m = 37
			x = 300 + 2*sec
			y = 400
			g = "0x000000000000000000000000000000c2"
		}
		line(`%s,"via":"session","self":{"x":%d,"y":%d,"z":10,"map":%d,"al":true},"bots":[],`+
			`"mobs":[{"g":"%s","hp":100,"x":%d,"y":%d,"z":10,"cb":false}]}`,
			env("frame", sec*1000), x, y, m, g, x+10, y)
	}
	if twoMaps {
		line(`%s,"ev":"map_change","from":36,"to":37}`, env("event", 4000))
	}
	line(`%s,"reason":"stopped","seconds":9,"ended":"2023-11-14T22:13:29Z","counters":{}}`, env("end", 9000))
	path := filepath.Join(dir, serveRun+".jsonl")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestLoadServeRecordUsesTheFramesMap: a record with no summary and no plan loads, its map is the frame's map, the
// character's route and the hostiles in view are drawn, and the note says there is no plan.
func TestLoadServeRecordUsesTheFramesMap(t *testing.T) {
	dir := writeServeRecord(t, t.TempDir(), false)
	runs, err := LoadRuns(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("%d run(s), want 1", len(runs))
	}
	run := runs[0].Run
	if run.Map != 36 {
		t.Fatalf("map %d, want the frame's 36", run.Map)
	}
	if len(run.Tracks) != 1 || run.Tracks[0].Name != "self" || !run.Tracks[0].Leader {
		t.Fatalf("tracks %+v, want the character's one leader route", run.Tracks)
	}
	if len(run.Tracks[0].Samples) < 2 {
		t.Fatalf("%d samples, want the route", len(run.Tracks[0].Samples))
	}
	if len(run.Creatures) != 1 || run.Creatures[0].Entry != 299 {
		t.Fatalf("creatures %+v, want the one hostile of entry 299", run.Creatures)
	}
	if runs[0].Overlay != nil {
		t.Fatal("a plan overlay was drawn without a plan")
	}
	if !strings.Contains(notesText(&run), "no plan: route and units only") {
		t.Fatalf("notes %q do not say there is no plan", run.Notes)
	}
}

// TestLoadServeRecordTwoMapsIsTwoRuns: a trace that changes map is one run per map, each with its own route and
// its own creatures; a plan is refused for such a record.
func TestLoadServeRecordTwoMapsIsTwoRuns(t *testing.T) {
	dir := writeServeRecord(t, t.TempDir(), true)
	runs, err := LoadRuns(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("%d run(s), want one per map", len(runs))
	}
	byMap := map[uint32]*mapview.Run{}
	for _, l := range runs {
		byMap[l.Run.Map] = &l.Run
		for _, tr := range l.Run.Tracks {
			for _, s := range tr.Samples {
				if s.Map != l.Run.Map {
					t.Fatalf("run on map %d holds a sample on map %d", l.Run.Map, s.Map)
				}
			}
		}
		if l.Overlay != nil {
			t.Fatalf("map %d drew an overlay without a plan", l.Run.Map)
		}
	}
	if byMap[36] == nil || byMap[37] == nil {
		t.Fatalf("runs for maps %v, want 36 and 37", byMap)
	}
	if len(byMap[36].Creatures) != 1 || byMap[36].Creatures[0].Entry != 299 {
		t.Fatalf("map 36 creatures %+v, want entry 299", byMap[36].Creatures)
	}
	if len(byMap[37].Creatures) != 1 || byMap[37].Creatures[0].Entry != 300 {
		t.Fatalf("map 37 creatures %+v, want entry 300", byMap[37].Creatures)
	}
	if _, err := LoadRuns(dir, Options{PlanPath: "x.json"}); err == nil ||
		!strings.Contains(err.Error(), "refused for a multi-map record") {
		t.Fatalf("a plan on a two-map record: %v", err)
	}
}

// TestLoadServeRecordMapZeroIsAMap: map 0 is a map (and the trace omits a zero map in JSON), so a record there is
// drawn from its frames like any other, not left to the plan-less watch path.
func TestLoadServeRecordMapZeroIsAMap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, serveRun+".jsonl")
	// The first frame states map 0; the second omits the field, as the writer's omitempty does.
	b := fmt.Sprintf(`{"v":1,"k":"header","run":"%[1]s","src":"agent","t":0,"schema":"bt-trace","scope":"party",`+
		`"start_unix":1700000000,"interval_ms":1000,"map":0,"instance":0,"caps":[],`+
		`"source":"forever_serve_map","mode":"serve","start":"2023-11-14T22:13:20Z"}
{"v":1,"k":"frame","run":"%[1]s","src":"agent","t":0,"via":"session","self":{"x":10,"y":20,"z":0,"map":0,"al":true},"bots":[],"mobs":[]}
{"v":1,"k":"frame","run":"%[1]s","src":"agent","t":1000,"via":"session","self":{"x":14,"y":20,"z":0,"al":true},"bots":[],"mobs":[]}
{"v":1,"k":"end","run":"%[1]s","src":"agent","t":1000,"reason":"stopped","seconds":1,"ended":"2023-11-14T22:13:21Z","counters":{}}
`, serveRun)
	if err := os.WriteFile(path, []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
	runs, err := LoadRuns(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Run.Map != 0 {
		t.Fatalf("%d run(s) %+v, want the one on map 0", len(runs), runs)
	}
	if len(runs[0].Run.Tracks) != 1 || len(runs[0].Run.Tracks[0].Samples) < 2 || !runs[0].Run.Tracks[0].Leader {
		t.Fatalf("tracks %+v, want the character's route on map 0", runs[0].Run.Tracks)
	}
}

// TestLoadServeRecordWithoutHostiles: a record whose frames carry no hostiles still draws the route.
func TestLoadServeRecordWithoutHostiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, serveRun+".jsonl")
	b := fmt.Sprintf(`{"v":1,"k":"header","run":"%[1]s","src":"agent","t":0,"schema":"bt-trace","scope":"party",`+
		`"start_unix":1700000000,"interval_ms":1000,"map":36,"instance":0,"caps":[],`+
		`"source":"forever_serve_map","mode":"serve","start":"2023-11-14T22:13:20Z"}
{"v":1,"k":"frame","run":"%[1]s","src":"agent","t":0,"via":"session","self":{"x":10,"y":20,"z":0,"map":36,"al":true},"bots":[],"mobs":[]}
{"v":1,"k":"frame","run":"%[1]s","src":"agent","t":1000,"via":"session","self":{"x":14,"y":20,"z":0,"map":36,"al":true},"bots":[],"mobs":[]}
{"v":1,"k":"end","run":"%[1]s","src":"agent","t":1000,"reason":"stopped","seconds":1,"ended":"2023-11-14T22:13:21Z","counters":{}}
`, serveRun)
	if err := os.WriteFile(path, []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := LoadRun(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if l.Run.Map != 36 || len(l.Run.Tracks) != 1 || len(l.Run.Tracks[0].Samples) < 2 {
		t.Fatalf("run %+v, want the route on map 36", l.Run)
	}
	if len(l.Run.Creatures) != 0 {
		t.Fatalf("creatures %+v from a record with none", l.Run.Creatures)
	}
}
