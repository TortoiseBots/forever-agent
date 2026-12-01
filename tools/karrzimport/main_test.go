package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/worldspawn"
)

func parseTestPlan(t *testing.T, js string) *dungeon.Plan {
	t.Helper()
	p, err := dungeon.Parse("test.json", []byte(js))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return p
}

func TestRouteParserInsertDeleteUpdate(t *testing.T) {
	r, err := parseRouteFiles([]string{"testdata/routes_a.sql"}, 189)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.rows) != 5 {
		t.Fatalf("%d rows, want 5: %+v", len(r.rows), r.rows)
	}
	for i, c := range r.rows {
		if c.Seq != i || c.P.X != float32(i*20) || c.P.Y != 0 || c.P.Z != 0 {
			t.Errorf("row %d: seq %d at %+v", i, c.Seq, c.P)
		}
	}
	for _, c := range r.rows {
		if c.File != "routes_a.sql" {
			t.Errorf("seq %d: file %q", c.Seq, c.File)
		}
	}
	// The DELETE in B resets A's rows for map 189; the INSERT without a column list then adds two, and the UPDATE
	// patches one z. Map 43 and the other-map row of A never enter.
	r, err = parseRouteFiles([]string{"testdata/routes_a.sql", "testdata/routes_b.sql"}, 189)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.rows) != 2 {
		t.Fatalf("%d rows after the DELETE, want 2: %+v", len(r.rows), r.rows)
	}
	if r.rows[0].Seq != 0 || r.rows[0].P.Z != 1 {
		t.Errorf("seq 0: %+v", r.rows[0])
	}
	if r.rows[1].Seq != 1 || r.rows[1].P.Z != 3 || r.rows[1].P.X != 20 {
		t.Errorf("seq 1 after the UPDATE: %+v", r.rows[1])
	}
}

func TestRouteParserSequenceScopedDelete(t *testing.T) {
	r, err := parseRouteFiles([]string{"testdata/routes_a.sql", "testdata/routes_c.sql"}, 189)
	if err != nil {
		t.Fatal(err)
	}
	var seqs []int
	for _, c := range r.rows {
		seqs = append(seqs, c.Seq)
	}
	if want := []int{0, 2, 4}; !reflect.DeepEqual(seqs, want) {
		t.Fatalf("seqs %v, want %v (only 1 and 3 deleted)", seqs, want)
	}
}

func TestRouteParserRefusesATrailingOrClause(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routes.sql")
	js := "DELETE FROM playerbot_dungeon_routes WHERE map_id = 189 AND seq = 1 OR seq = 3;"
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseRouteFiles([]string{path}, 189); err == nil || !strings.Contains(err.Error(), "unexpected") {
		t.Fatalf("err %v, want a refusal of the trailing OR clause", err)
	}
}

func TestRouteParserRefusesAnUnknownWhereColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routes.sql")
	js := "DELETE FROM playerbot_dungeon_routes WHERE map_id = 189 AND position_x = 1;"
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseRouteFiles([]string{path}, 189); err == nil || !strings.Contains(err.Error(), "position_x") {
		t.Fatalf("err %v, want a refusal of the unknown WHERE column", err)
	}
}

func TestRouteParserOtherMapIgnored(t *testing.T) {
	r, err := parseRouteFiles([]string{"testdata/routes_a.sql"}, 33)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.rows) != 0 {
		t.Fatalf("%d rows for map 33, want 0", len(r.rows))
	}
}

func TestSplitComponents(t *testing.T) {
	crumbs := []crumb{{Seq: 0, P: dungeon.Point{X: 0}}, {Seq: 1, P: dungeon.Point{X: 10}}, {Seq: 2, P: dungeon.Point{X: 200}}, {Seq: 3, P: dungeon.Point{X: 205}}}
	comps := splitComponents(crumbs)
	if len(comps) != 2 || len(comps[0]) != 2 || len(comps[1]) != 2 {
		t.Fatalf("components %v", comps)
	}
	if got := nearestComponent(comps, crumbs, dungeon.Point{X: 200}); got != 1 {
		t.Errorf("nearest component %d, want 1", got)
	}
}

func TestFindCandidateLimits(t *testing.T) {
	start, end := dungeon.Point{X: 0}, dungeon.Point{X: 100}
	crumbAt := func(seq int, x, y float32) crumb { return crumb{Seq: seq, P: dungeon.Point{X: x, Y: y}} }
	chainOf := func(cs ...crumb) *chain {
		return &chain{crumbs: cs, comps: splitComponents(cs)}
	}

	// The whole chain fits both radii.
	ch := chainOf(crumbAt(0, 0, 0), crumbAt(1, 20, 0), crumbAt(2, 50, 0), crumbAt(3, 100, 0))
	cand, why := ch.findCandidate(start, end)
	if cand == nil || len(cand.idx) != 4 || why != "" {
		t.Fatalf("candidate %+v, why %q", cand, why)
	}

	// A crumb 70 yd from the start is outside the 60 yd start radius.
	ch = chainOf(crumbAt(0, 70, 0))
	if cand, why := ch.findCandidate(start, dungeon.Point{X: 70}); cand != nil || !strings.Contains(why, "60 yd of the start") {
		t.Fatalf("candidate %+v, why %q", cand, why)
	}

	// 55 yd sideways: the path (55 + 10 + 55.9) is over 3 x 10 + 80, so it is refused.
	ch = chainOf(crumbAt(0, 0, 55), crumbAt(1, 10, 55))
	if cand, why := ch.findCandidate(start, dungeon.Point{X: 10}); cand != nil || !strings.Contains(why, "3 x") {
		t.Fatalf("candidate %+v, why %q", cand, why)
	}

	// The candidates are looked up in a component that does not start at crumb 0.
	first := make([]crumb, 12)
	for i := range first {
		first[i] = crumbAt(i, float32(i), 900)
	}
	ch = chainOf(append(first, crumbAt(12, 0, 0), crumbAt(13, 50, 0))...)
	if cand, why := ch.findCandidate(start, dungeon.Point{X: 50}); cand == nil || why != "" {
		t.Fatalf("second component: candidate %+v, why %q", cand, why)
	}

	// His chain runs backwards: the span is taken in chain order.
	ch = chainOf(crumbAt(0, 100, 0), crumbAt(1, 50, 0), crumbAt(2, 0, 0))
	cand, why = ch.findCandidate(start, end)
	if cand == nil || why != "" {
		t.Fatalf("candidate %+v, why %q", cand, why)
	}
	if got := cand.seqs(ch); !reflect.DeepEqual(got, []int{2, 1, 0}) {
		t.Errorf("reverse span seqs %v", got)
	}
}

// fakeWalker answers every hop the walkable function allows with a complete route.
type fakeWalker struct {
	walkable func(from, to navmesh.Vec3) bool
}

func (f fakeWalker) PathTo(mapID uint32, from, to navmesh.Vec3) (navmesh.Route, error) {
	if f.walkable == nil || f.walkable(from, to) {
		return navmesh.Route{Kind: navmesh.RouteComplete, End: to, Points: []navmesh.Vec3{from, to}}, nil
	}
	return navmesh.Route{Kind: navmesh.RoutePartial, End: from, EndDistance: 3, Points: []navmesh.Vec3{from}}, nil
}

func testChain() *chain {
	cs := []crumb{
		{Seq: 0, P: dungeon.Point{X: 30}, File: "routes_a.sql"},
		{Seq: 1, P: dungeon.Point{X: 60}, File: "routes_a.sql"},
	}
	return &chain{crumbs: cs, comps: splitComponents(cs)}
}

func TestLegWalkKeepsOursWhenItWalks(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	rep := &report{}
	legWalk(p, testChain(), fakeWalker{}, 189, rep)
	if rep.Legs[0].Source != "ours" || len(p.Legs[0].Via) != 0 {
		t.Fatalf("source %q, via %v", rep.Legs[0].Source, p.Legs[0].Via)
	}
	if len(p.Legs[0].Notes) != 1 || p.Legs[0].Notes[0] != "walk: ours" {
		t.Fatalf("notes %v", p.Legs[0].Notes)
	}
}

func TestLegWalkSwapsOnlyWhenOursFails(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	walker := fakeWalker{walkable: func(from, to navmesh.Vec3) bool {
		return !(from[0] == 0 && from[1] == 0 && from[2] == 0 && to[0] == 100)
	}}
	rep := &report{}
	legWalk(p, testChain(), walker, 189, rep)
	if !strings.HasPrefix(rep.Legs[0].Source, "Karrz routes_a.sql seq 0-1") {
		t.Fatalf("source %q", rep.Legs[0].Source)
	}
	want := []dungeon.Waypoint{{Point: dungeon.Point{X: 30}}, {Point: dungeon.Point{X: 60}}}
	if !reflect.DeepEqual(p.Legs[0].Via, want) {
		t.Fatalf("via %v", p.Legs[0].Via)
	}
	if p.Legs[0].To != (dungeon.Point{X: 100}) {
		t.Fatalf("to moved: %v", p.Legs[0].To)
	}
	if got := p.Legs[0].Notes[len(p.Legs[0].Notes)-1]; got != "walk: Karrz routes_a.sql seq 0-1" {
		t.Fatalf("note %q", got)
	}
}

func TestLegWalkFlagsWhenHisCrumbsDoNotWalk(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	rep := &report{}
	legWalk(p, testChain(), fakeWalker{walkable: func(navmesh.Vec3, navmesh.Vec3) bool { return false }}, 189, rep)
	if rep.Legs[0].Source != "ours (Karrz crumbs do not walk)" || len(p.Legs[0].Via) != 0 {
		t.Fatalf("source %q, via %v", rep.Legs[0].Source, p.Legs[0].Via)
	}
	if got := p.Legs[0].Notes[0]; got != "walk: ours (Karrz crumbs do not walk)" {
		t.Fatalf("note %q", got)
	}
}

func TestLegWalkKeepsSpecialWaypointsWhenItSwaps(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"via":[
			{"x":5,"y":0,"z":0},{"x":5,"y":0,"z":0,"exact":true},{"x":8,"y":0,"z":0,"direct":true},{"x":90,"y":0,"z":0}],
		 "pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	walker := fakeWalker{walkable: func(from, to navmesh.Vec3) bool {
		return !(from[0] == 8 && from[1] == 0 && from[2] == 0 && to[0] == 90)
	}}
	rep := &report{}
	legWalk(p, testChain(), walker, 189, rep)
	if !strings.HasPrefix(rep.Legs[0].Source, "Karrz") {
		t.Fatalf("source %q (reason %q)", rep.Legs[0].Source, rep.Legs[0].Reason)
	}
	via := p.Legs[0].Via
	// The exact+direct block stays adjacent; the crumbs fill in around it.
	if len(via) < 4 || !via[0].Exact || !via[1].Direct {
		t.Fatalf("via %+v", via)
	}
	for _, w := range via[2:] {
		if w.Direct || w.Exact {
			t.Fatalf("a special waypoint after the block: %+v", via)
		}
	}
}

func TestSpawnAuditDropsTurtleOnlyAndMergesEmptyLeg(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"gone","to":{"x":10,"y":0,"z":0},"pull_groups":[
			{"entries":[2],"positions":[{"x":2,"y":0,"z":0}]}],
		 "boss":{"entry":2,"position":{"x":2,"y":0,"z":0}}},
		{"name":"next","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":50,"y":0,"z":0}]}]}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 1, Pos: dungeon.Point{X: 50}}}}
	audit := auditSpawns(p, w, nil)
	if len(p.Legs) != 1 || p.Legs[0].Name != "next" {
		t.Fatalf("legs %+v", p.Legs)
	}
	if got := p.Legs[0].Via; len(got) != 1 || got[0].Point != (dungeon.Point{X: 10}) {
		t.Fatalf("via %v, want the removed leg's to at the front", got)
	}
	if len(p.Legs[0].PullGroups) != 1 || len(p.Legs[0].PullGroups[0].Entries) != 1 || p.Legs[0].PullGroups[0].Entries[0] != 1 {
		t.Fatalf("pull groups %+v", p.Legs[0].PullGroups)
	}
	if len(audit.report.Dropped) != 1 || audit.report.Dropped[0].Entry != 2 || audit.report.Dropped[0].Count != 2 {
		t.Errorf("drops %+v", audit.report.Dropped)
	}
}

func TestSpawnAuditNeverMovesAndListsReanchorRows(t *testing.T) {
	js := `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":0,"y":0,"z":0}],"approach":[{"x":-5,"y":0,"z":0}]}],
		 "boss":{"entry":1,"position":{"x":100,"y":0,"z":0},"first":[2]}}]}`
	p := parseTestPlan(t, js)
	before := clonePlan(p)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 1, Pos: dungeon.Point{X: 50}}, {Entry: 2, Pos: dungeon.Point{X: 100}}}}
	audit := auditSpawns(p, w, nil)
	got := clonePlan(p)
	for i := range before.Legs {
		before.Legs[i].Via, got.Legs[i].Via = nil, nil
	}
	if !reflect.DeepEqual(before, got) {
		t.Fatalf("the audit moved something:\nbefore %+v\nafter  %+v", before, got)
	}
	if len(audit.report.Reanchor) == 0 {
		t.Fatal("no re-anchor row for the 50 yd spawn")
	}
	found := false
	for _, r := range audit.report.Reanchor {
		if r.Entry == 1 && r.Yd > 15 {
			found = true
		}
	}
	if !found {
		t.Fatalf("re-anchor rows %+v", audit.report.Reanchor)
	}
}

func TestSpawnAuditKeepsEachSurvivorsPosition(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[
			{"entries":[1,2],"positions":[{"x":10,"y":0,"z":0},{"x":20,"y":0,"z":0}]}]}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 2, Pos: dungeon.Point{X: 20}}}}
	auditSpawns(p, w, nil)
	g := p.Legs[0].PullGroups[0]
	if len(g.Entries) != 1 || g.Entries[0] != 2 {
		t.Fatalf("entries %v, want [2]", g.Entries)
	}
	if len(g.Positions) != 1 || g.Positions[0] != (dungeon.Point{X: 20}) {
		t.Fatalf("positions %v, want the surviving row's own point 20", g.Positions)
	}
}

func TestSpawnAuditKeepsEverySurvivingUnit(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[
			{"entries":[1,2,2],"positions":[{"x":10,"y":0,"z":0}]}]}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 2, Pos: dungeon.Point{X: 10}}}}
	auditSpawns(p, w, nil)
	g := p.Legs[0].PullGroups[0]
	if want := []uint32{2, 2}; !reflect.DeepEqual(g.Entries, want) {
		t.Fatalf("entries %v, want %v (two surviving units)", g.Entries, want)
	}
	if len(g.Positions) != 1 || g.Positions[0] != (dungeon.Point{X: 10}) {
		t.Fatalf("positions %v", g.Positions)
	}
}

func TestReportPathCannotOverwriteASpawnInput(t *testing.T) {
	dir := t.TempDir()
	tsv := filepath.Join(dir, "spawns.tsv")
	if err := os.WriteFile(tsv, []byte("1\t2\t0\t0\t0\t0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &config{
		planPath: filepath.Join(dir, "plan.json"), outPath: filepath.Join(dir, "plan.json"),
		spawnsPath: tsv, reportPath: tsv,
	}
	if err := checkOutputs(c); err == nil {
		t.Fatal("a report path on the spawn TSV was accepted")
	}
}

func TestLegWalkRejectsAFinalRouteThatDoesNotWalk(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"via":[
			{"x":5,"y":0,"z":0},{"x":5,"y":0,"z":0,"exact":true},{"x":8,"y":0,"z":0,"direct":true},{"x":90,"y":0,"z":0}],
		 "pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	walker := fakeWalker{walkable: func(from, to navmesh.Vec3) bool {
		// Ours fails (8 -> 90), the bare crumb span walks, but the hop out of the direct block to the first crumb
		// (8 -> 30) does not.
		return !(from[0] == 8 && (to[0] == 90 || to[0] == 30)) &&
			!(from[0] == 0 && from[1] == 0 && from[2] == 0 && to[0] == 100)
	}}
	rep := &report{}
	legWalk(p, testChain(), walker, 189, rep)
	if rep.Legs[0].Source != "ours (Karrz crumbs do not walk)" {
		t.Fatalf("source %q (reason %q)", rep.Legs[0].Source, rep.Legs[0].Reason)
	}
	if !strings.Contains(rep.Legs[0].Reason, "the swapped walk fails") {
		t.Fatalf("reason %q", rep.Legs[0].Reason)
	}
	if len(p.Legs[0].Via) != 4 {
		t.Fatalf("ours must stay: %v", p.Legs[0].Via)
	}
}

func TestReportPathCannotOverwriteThePlan(t *testing.T) {
	dir := t.TempDir()
	plan := filepath.Join(dir, "foo.json")
	c := &config{planPath: plan, outPath: plan, reportPath: filepath.Join(dir, "foo.md")}
	if err := checkOutputs(c); err == nil {
		t.Fatal("a report beside foo.json overwrote the plan")
	}
	c.reportPath = filepath.Join(dir, "report.md")
	if err := checkOutputs(c); err != nil {
		t.Fatalf("a separate report path: %v", err)
	}
}

func TestObjectOnlySpawnListIsRefused(t *testing.T) {
	dir := t.TempDir()
	plan := filepath.Join(dir, "t.json")
	js := `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":90,"y":0,"z":0}]}]}]}`
	if err := os.WriteFile(plan, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	tsv := filepath.Join(dir, "spawns.tsv")
	if err := os.WriteFile(tsv, []byte("1\t2\t0\t0\t0\t0\tobject\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := run(&config{planPath: plan, routeFiles: []string{"testdata/routes_a.sql"}, spawnsPath: tsv, sourceCommit: defaultSourceCommit})
	if err == nil || !strings.Contains(err.Error(), "no creature rows") {
		t.Fatalf("err %v, want a refusal of an object-only spawn list", err)
	}
}

func TestTacticsMergeOrderAndSkips(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},
		"cc_priority":[999],"kill_first":[104],"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"boss":{"entry":100,"position":{"x":100,"y":0,"z":0}}}]}`)
	tf, err := parseTacticsFile("testdata/tactics_synthetic.cpp")
	if err != nil {
		t.Fatal(err)
	}
	out := mergeTactics(p, tf, nil)
	if want := []uint32{999, 102, 105}; !reflect.DeepEqual(p.CCPriority, want) {
		t.Errorf("cc_priority %v, want %v", p.CCPriority, want)
	}
	if want := []uint32{104, 103, 105}; !reflect.DeepEqual(p.KillFirst, want) {
		t.Errorf("kill_first %v, want %v (highest first, the existing entry kept)", p.KillFirst, want)
	}
	if want := []uint32{105}; !reflect.DeepEqual(p.CCAlways, want) {
		t.Errorf("cc_always %v, want %v (the kill_first entry that is also a CC priority)", p.CCAlways, want)
	}
	if want := []uint32{101, 103}; !reflect.DeepEqual(p.Fleers, want) {
		t.Errorf("fleers %v, want %v", p.Fleers, want)
	}
	b := p.Legs[0].Boss
	if b.Tactics == nil || !reflect.DeepEqual(b.Tactics.KillFirst, []uint32{901, 902}) {
		t.Errorf("boss tactics %+v", b.Tactics)
	}
	if len(out.Boss) != 1 || out.Boss[0].Boss != 100 {
		t.Errorf("boss additions %+v", out.Boss)
	}
}

func TestTacticsMergeNotFightAddsAndNoSpawnSkip(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":33,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"boss":{"entry":4274,"position":{"x":100,"y":0,"z":0}}}]}`)
	tf, err := parseTacticsFile("testdata/tactics_synthetic.cpp")
	if err != nil {
		t.Fatal(err)
	}
	idx := &spawnIndex{byEntry: map[uint32][]dungeon.Point{101: {{X: 0}}, 103: {{X: 0}}, 104: {{X: 0}}}}
	out := mergeTactics(p, tf, idx)
	if !reflect.DeepEqual(p.Legs[0].Boss.Tactics.KillFirst, []uint32{9999}) {
		t.Errorf("boss kill_first %v, want only 9999 (4275 is not a fight add)", p.Legs[0].Boss.Tactics.KillFirst)
	}
	skipped := map[uint32]bool{}
	for _, s := range out.Skipped {
		skipped[s.Entry] = true
	}
	if !skipped[4275] || !skipped[102] {
		t.Errorf("skipped %+v", out.Skipped)
	}
	if len(p.CCPriority) != 0 {
		t.Errorf("entry 102 has no spawn and must be skipped: %v", p.CCPriority)
	}
}

func TestProvenanceReplacesAndStaysSingle(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	first := setProvenance(p, []string{"a.sql", "b.cpp"}, "abc123")
	if !first.Added || len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "abc123") {
		t.Fatalf("first note %v", p.Notes)
	}
	second := setProvenance(p, []string{"a.sql", "b.cpp"}, "abc123")
	if len(p.Notes) != 1 || second.Added || second.Changed {
		t.Fatalf("second run changed the note: %v %+v", p.Notes, second)
	}
	setProvenance(p, []string{"a.sql"}, "def456")
	if len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "def456") {
		t.Fatalf("replacement %v", p.Notes)
	}
	setLegWalkNote(&p.Legs[0], "walk: ours")
	setLegWalkNote(&p.Legs[0], "walk: ours")
	if len(p.Legs[0].Notes) != 1 {
		t.Fatalf("leg notes %v", p.Legs[0].Notes)
	}
}

func TestRunIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	plan := filepath.Join(dir, "synthetic.json")
	js := `{"version":1,"name":"synthetic","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"one","to":{"x":100,"y":0,"z":0},"boss":{"entry":100,"position":{"x":100,"y":0,"z":0}}}]}`
	if err := os.WriteFile(plan, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	tac := "testdata/tactics_synthetic.cpp"
	cfg := &config{
		planPath: plan, routeFiles: []string{"testdata/routes_a.sql"}, tacticsPath: tac,
		sourceCommit: defaultSourceCommit, reportPath: filepath.Join(dir, "rep.md"),
	}
	if _, err := run(cfg); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(cfg); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("a second run changed the plan:\n--- first\n%s\n--- second\n%s", first, second)
	}
	out := parseTestPlan(t, string(second))
	if len(out.Notes) != 1 || !strings.Contains(out.Notes[0], "GPL-2.0, used with permission.") {
		t.Fatalf("plan notes %v", out.Notes)
	}
	if !reflect.DeepEqual(out.CCPriority, []uint32{102, 105}) || !reflect.DeepEqual(out.KillFirst, []uint32{103, 105, 104}) {
		t.Fatalf("lists cc %v kill %v", out.CCPriority, out.KillFirst)
	}
	if !reflect.DeepEqual(out.CCAlways, []uint32{105}) {
		t.Fatalf("cc_always %v, want [105] (it is in both lists)", out.CCAlways)
	}
	if got := out.Legs[0].Notes; len(got) != 0 {
		t.Fatalf("a run without --mmaps must not write a walk note: %v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "rep.json")); err != nil {
		t.Fatalf("the JSON report beside the markdown: %v", err)
	}
}

// clonePlan deep-copies a plan through the tool's own JSON so a comparison cannot see a shared slice.
func clonePlan(p *dungeon.Plan) *dungeon.Plan {
	b, err := dungeon.Marshal(p)
	if err != nil {
		panic(err)
	}
	q, err := dungeon.Parse("clone.json", b)
	if err != nil {
		panic(err)
	}
	return q
}

func TestLegWalkSwapIsIdempotent(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	walker := fakeWalker{walkable: func(from, to navmesh.Vec3) bool {
		return !(from[0] == 0 && from[1] == 0 && from[2] == 0 && to[0] == 100)
	}}
	rep := &report{}
	legWalk(p, testChain(), walker, 189, rep)
	first := clonePlan(p)
	rep2 := &report{}
	legWalk(p, testChain(), walker, 189, rep2)
	if !reflect.DeepEqual(first, p) {
		t.Fatalf("a second walk pass changed the plan:\n%+v\n%+v", first, p)
	}
	if rep2.Legs[0].Source != rep.Legs[0].Source {
		t.Fatalf("source changed from %q to %q", rep.Legs[0].Source, rep2.Legs[0].Source)
	}
}

func TestTacticsParserRows(t *testing.T) {
	tf, err := parseTacticsFile("testdata/tactics_synthetic.cpp")
	if err != nil {
		t.Fatal(err)
	}
	want := []mobTactic{
		{Entry: 100, Boss: true, Priority: 1, Summons: []uint32{901, 902}},
		{Entry: 101, Flees: true, Priority: 1},
		{Entry: 102, CC: true, Priority: 3},
		{Entry: 103, Flees: true, Priority: 5},
		{Entry: 104, Priority: 4},
		{Entry: 105, CC: true, Priority: 5},
		{Entry: 4274, Boss: true, Priority: 1, Summons: []uint32{4275, 9999}},
	}
	if len(tf.mobs) != len(want) {
		t.Fatalf("%d mobs, want %d: %+v", len(tf.mobs), len(want), tf.mobs)
	}
	for i, w := range want {
		got := tf.mobs[i]
		if got.Entry != w.Entry || got.Boss != w.Boss || got.Flees != w.Flees || got.CC != w.CC || got.Priority != w.Priority || !reflect.DeepEqual(got.Summons, w.Summons) {
			t.Errorf("mob %d: %+v, want entry %d boss %v flees %v cc %v priority %d summons %v",
				i, got, w.Entry, w.Boss, w.Flees, w.CC, w.Priority, w.Summons)
		}
	}
}
