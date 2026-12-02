package main

import (
	"errors"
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
	err      error // the planner itself cannot answer
}

func (f fakeWalker) PathTo(mapID uint32, from, to navmesh.Vec3) (navmesh.Route, error) {
	if f.err != nil {
		return navmesh.Route{}, f.err
	}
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
	legWalk(p, testChain(), fakeWalker{}, 189, rep, nil)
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
	legWalk(p, testChain(), walker, 189, rep, nil)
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
	legWalk(p, testChain(), fakeWalker{walkable: func(navmesh.Vec3, navmesh.Vec3) bool { return false }}, 189, rep, nil)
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
	legWalk(p, testChain(), walker, 189, rep, nil)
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
	legWalk(p, testChain(), walker, 189, rep, nil)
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
	if want := []uint32{999, 102}; !reflect.DeepEqual(p.CCPriority, want) {
		t.Errorf("cc_priority %v, want %v (105 is in kill_first, so cc_priority leaves it out)", p.CCPriority, want)
	}
	if want := []uint32{104, 103, 105}; !reflect.DeepEqual(p.KillFirst, want) {
		t.Errorf("kill_first %v, want %v (highest first, the existing entry kept)", p.KillFirst, want)
	}
	// 105 is the source's CC entry and a kill priority: kill_first takes it, cc_priority does not (no cc_always).
	if len(p.CCAlways) != 0 {
		t.Errorf("cc_always %v, want none", p.CCAlways)
	}
	if containsEntry(p.CCPriority, 105) {
		t.Errorf("cc_priority %v, want no 105", p.CCPriority)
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

func TestTacticsMergeCensusSaysDoesNotFleeWins(t *testing.T) {
	dir := t.TempDir()
	cpp := filepath.Join(dir, "tactics.cpp")
	src := `constexpr MobTactic kMobs_t[] = {
    { 101, "Census Fleer", 30, 30, 1, 7, 1, 2, Mob::Flees, 15, Cc::None, 1, 0x0u, 0x0u, nullptr, 0, nullptr, 0, "" },
    { 102, "Census Monk", 30, 30, 1, 7, 1, 2, Mob::Flees, 15, Cc::None, 1, 0x0u, 0x0u, nullptr, 0, nullptr, 0, "" },
    { 103, "Census Fleer Two", 30, 30, 1, 7, 1, 2, Mob::Flees, 15, Cc::None, 1, 0x0u, 0x0u, nullptr, 0, nullptr, 0, "" },
    { 104, "Source Fleer", 30, 30, 1, 7, 1, 2, Mob::Flees, 15, Cc::None, 1, 0x0u, 0x0u, nullptr, 0, nullptr, 0, "" },
};`
	if err := os.WriteFile(cpp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},
		"notes":["Census: 101 does not flee. 102 103 do not flee."],"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":1,"y":0,"z":0}]}]}]}`)
	tf, err := parseTacticsFile(cpp)
	if err != nil {
		t.Fatal(err)
	}
	out := mergeTactics(p, tf, nil)
	if want := []uint32{104}; !reflect.DeepEqual(p.Fleers, want) {
		t.Fatalf("fleers %v, want %v: the census says 101, 102 and 103 do not flee", p.Fleers, want)
	}
	kept := map[uint32]string{}
	for _, s := range out.Skipped {
		if s.List == "fleers" {
			kept[s.Entry] = s.Reason
		}
	}
	for _, e := range []uint32{101, 102, 103} {
		if !strings.Contains(kept[e], "census says it does not flee") {
			t.Errorf("entry %d: skipped %q, want the census conflict named", e, kept[e])
		}
	}
}

func TestCensusNonFleersReadsTheEntriesBeforeThePhrase(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},
		"notes":["Fleers: 4294 4298 4299 4300 4301 4302 (EventAI 47); 4295 4303 4540 do not flee."],"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":1,"y":0,"z":0}]}]}]}`)
	got := censusNonFleers(p)
	for _, e := range []uint32{4295, 4303, 4540} {
		if !got[e] {
			t.Errorf("entry %d not read as a non-fleer: %v", e, got)
		}
	}
	for _, e := range []uint32{4294, 4298, 4299, 4300, 4301, 4302, 47} {
		if got[e] {
			t.Errorf("entry %d read as a non-fleer: %v", e, got)
		}
	}
}

func TestCheckedInScarletPlansKeepTheCensusNonFleerOut(t *testing.T) {
	dir := t.TempDir()
	cpp := filepath.Join(dir, "tactics.cpp")
	src := `constexpr MobTactic kMobs_t[] = {
    { 4540, "Scarlet Monk", 35, 36, 1, 7, 1, 26, Mob::Flees | Mob::Scripted, 15, Cc::Polymorph, 1, 0x0u, 0x0u, nullptr, 0, nullptr, 0, "" },
};`
	if err := os.WriteFile(cpp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	tf, err := parseTacticsFile(cpp)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"scarlet_cathedral", "scarlet_library", "scarlet_armory"} {
		t.Run(name, func(t *testing.T) {
			p, err := dungeon.Load("../../dungeons/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			out := mergeTactics(p, tf, nil)
			if containsEntry(p.Fleers, 4540) {
				t.Errorf("4540 was re-added to fleers: %v", p.Fleers)
			}
			found := false
			for _, s := range out.Skipped {
				if s.Entry == 4540 && s.List == "fleers" {
					found = true
					if !strings.Contains(s.Reason, "census") {
						t.Errorf("skip reason %q, want the census conflict named", s.Reason)
					}
				}
			}
			if !found {
				t.Errorf("4540 was not skipped: %+v", out.Skipped)
			}
		})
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
	first := setProvenance(p, []string{"route points", "tactics lists"}, []string{"a.sql", "b.cpp"}, "abc123", false)
	if !first.Added || len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "abc123") {
		t.Fatalf("first note %v", p.Notes)
	}
	second := setProvenance(p, []string{"route points", "tactics lists"}, []string{"a.sql", "b.cpp"}, "abc123", false)
	if len(p.Notes) != 1 || second.Added || second.Changed {
		t.Fatalf("second run changed the note: %v %+v", p.Notes, second)
	}
	setProvenance(p, []string{"route points", "tactics lists"}, []string{"a.sql"}, "def456", false)
	if len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "def456") {
		t.Fatalf("replacement %v", p.Notes)
	}
	setLegWalkNote(&p.Legs[0], "walk: ours")
	setLegWalkNote(&p.Legs[0], "walk: ours")
	if len(p.Legs[0].Notes) != 1 {
		t.Fatalf("leg notes %v", p.Legs[0].Notes)
	}
}

func TestProvenanceSaysWhenNoRoutePointWasUsed(t *testing.T) {
	c := &config{tacticsPath: "DungeonTacticsData_sm.cpp", mmapsDir: "tiles", sourceCommit: "abc123"}
	note, ok := provenanceText(c, []legReport{{Source: "ours"}}, false, "")
	if !ok {
		t.Fatal("a run with --tactics derived nothing")
	}
	if strings.Contains(note, "Route points") {
		t.Fatalf("note %q claims route points a run did not take", note)
	}
	if !strings.Contains(note, "no route point was used (every leg keeps our own walk)") {
		t.Fatalf("note %q, want it to say the route was judged and not used", note)
	}
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	rep := setProvenanceNote(p, note)
	if len(p.Notes) != 1 || p.Notes[0] != rep.Note {
		t.Fatalf("notes %v", p.Notes)
	}
}

func TestRoutePointsTakenOnlyFromACrumbLeg(t *testing.T) {
	for _, tc := range []struct {
		name string
		legs []legReport
		want bool
	}{
		{"none", []legReport{{Source: "ours"}, {Source: "ours (Karrz crumbs do not walk)"}}, false},
		{"one", []legReport{{Source: "ours"}, {Source: "Karrz routes_a.sql seq 2-4", Replaced: true}}, true},
		{"carried", []legReport{{Source: "Karrz routes_a.sql seq 2-4"}}, false},
		{"unchecked", []legReport{{Source: "unchecked"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := routePointsTaken(tc.legs); got != tc.want {
				t.Fatalf("routePointsTaken(%+v) = %v, want %v", tc.legs, got, tc.want)
			}
		})
	}
}

func TestProvenanceKeepsRouteCreditForRetainedCrumbs(t *testing.T) {
	old := "Route points and tactics lists derived from Karrz's ForeverCore forever-bots (old_routes.sql, old_tactics.cpp, commit abc123), GPL-2.0, used with permission."
	c := &config{routeFiles: []string{"new_routes.sql"}, tacticsPath: "new_tactics.cpp", mmapsDir: "tiles", sourceCommit: "def456"}
	note, ok := provenanceText(c, []legReport{{Source: "Karrz old_routes.sql seq 0-1"}}, true, old)
	if !ok {
		t.Fatal("a run with --tactics derived nothing")
	}
	for _, want := range []string{
		"Tactics lists derived from Karrz's ForeverCore forever-bots (new_tactics.cpp, commit def456)",
		"Route points derived from Karrz's ForeverCore forever-bots (old_routes.sql, old_tactics.cpp, commit abc123), GPL-2.0, used with permission (retained from an earlier import).",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("note %q, want %q", note, want)
		}
	}
	if strings.Contains(note, "no route point was used") {
		t.Errorf("note %q says a retained point was not used", note)
	}
	if strings.Contains(note, "new_routes.sql") {
		t.Errorf("note %q credits the new route for points it did not write", note)
	}
	// With no crumb in the plan and none written now, the note says the route was judged and not used.
	note, _ = provenanceText(c, []legReport{{Source: "ours"}}, false, "")
	if !strings.Contains(note, "no route point was used") {
		t.Errorf("note %q, want the judged-unused route named", note)
	}
}

func TestProvenanceKeepsRetainedCreditWhenAnotherLegIsReplaced(t *testing.T) {
	old := "Route points derived from Karrz's ForeverCore forever-bots (old_routes.sql, commit abc123), GPL-2.0, used with permission."
	c := &config{routeFiles: []string{"new_routes.sql"}, tacticsPath: "new_tactics.cpp", mmapsDir: "tiles", sourceCommit: "def456"}
	legs := []legReport{
		{Source: "Karrz old_routes.sql seq 0-1"},
		{Source: "Karrz new_routes.sql seq 2-3", Replaced: true},
	}
	note, ok := provenanceText(c, legs, true, old)
	if !ok {
		t.Fatal("a run with --tactics and a replaced leg derived nothing")
	}
	for _, want := range []string{
		"Route points derived from Karrz's ForeverCore forever-bots (old_routes.sql, commit abc123), GPL-2.0, used with permission (retained from an earlier import).",
		"Route points and tactics lists derived from Karrz's ForeverCore forever-bots (new_routes.sql, new_tactics.cpp, commit def456)",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("note %q, want %q", note, want)
		}
	}
	if strings.Contains(note, "no route point was used") {
		t.Errorf("note %q says a point was not used", note)
	}
}

func TestCrumbNoteSpanDoesNotExpandSparseSeqs(t *testing.T) {
	got := crumbNoteSpan("walk: Karrz routes.sql seq 5-999999999")
	if got != "seq 5-999999999" {
		t.Fatalf("span %q, want the endpoints only", got)
	}
	if text := crumbText(nil, got); text != "earlier import (seq 5-999999999)" {
		t.Fatalf("crumb text %q", text)
	}
	for _, note := range []string{"walk: ours", "walk: Karrz routes.sql", "walk: Karrz routes.sql seq a-b", "walk: Karrz routes.sql seq 1-"} {
		if got := crumbNoteSpan(note); got != "" {
			t.Errorf("note %q: span %q, want none", note, got)
		}
	}
}

// TestRerunKeepsTheCrumbNote is the rerun the provenance rule protects: the leg already carries imported via points
// and its walk note names them; a rerun whose route selection no longer matches the candidate must keep both the via
// and the note, so the credit never depends on the latest walk verdict.
func TestRerunKeepsTheCrumbNote(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"via":[{"x":30,"y":0,"z":0}],
		 "notes":["walk: Karrz routes_a.sql seq 0-1"],
		 "pull_groups":[{"entries":[1],"positions":[{"x":1,"y":0,"z":0}]}]}]}`)
	old := "Route points derived from Karrz's ForeverCore forever-bots (routes_a.sql, commit old), GPL-2.0, used with permission."
	for rerun := 1; rerun <= 2; rerun++ {
		prior := planRouteWalkNote(p)
		if !prior {
			t.Fatalf("rerun %d: the plan's crumb note was not read", rerun)
		}
		rep := &report{}
		legWalk(p, testChain(), fakeWalker{}, 189, rep, nil)
		if len(p.Legs[0].Via) != 1 || p.Legs[0].Via[0].X != 30 {
			t.Fatalf("rerun %d: the imported via was dropped: %+v", rerun, p.Legs[0].Via)
		}
		if got := legWalkNote(&p.Legs[0]); got != "walk: Karrz routes_a.sql seq 0-1" {
			t.Fatalf("rerun %d: note %q, want the crumb source kept", rerun, got)
		}
		if lr := rep.Legs[0]; len(lr.CrumbSeqs) != 0 || lr.CrumbNote != "seq 0-1" {
			t.Fatalf("rerun %d: leg report %+v, want the retained span and no rebuilt ids", rerun, lr)
		}
		note, ok := provenanceText(&config{routeFiles: []string{"other.sql"}, mmapsDir: "tiles", sourceCommit: "new"}, rep.Legs, prior, old)
		if !ok || strings.Contains(note, "no route point was used") || !strings.Contains(note, "routes_a.sql, commit old") {
			t.Fatalf("rerun %d: note %q, want the earlier route credit kept", rerun, note)
		}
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
	if !reflect.DeepEqual(out.CCPriority, []uint32{102}) || !reflect.DeepEqual(out.KillFirst, []uint32{103, 105, 104}) {
		t.Fatalf("lists cc %v kill %v", out.CCPriority, out.KillFirst)
	}
	if len(out.CCAlways) != 0 {
		t.Fatalf("cc_always %v, want none (105 is in kill_first only)", out.CCAlways)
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
	legWalk(p, testChain(), walker, 189, rep, nil)
	first := clonePlan(p)
	rep2 := &report{}
	legWalk(p, testChain(), walker, 189, rep2, nil)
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

// --- fix round 1 ---

func TestSpawnAuditKeepsAMappedEntryThatHasItsForeverSpawn(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[
			{"entries":[11372,11350],"positions":[{"x":20,"y":0,"z":0},{"x":22,"y":0,"z":0}],
			 "alt_entries":{"forever":{"11372":11371}}}]}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{
		{Entry: 11371, Pos: dungeon.Point{X: 20}}, {Entry: 11350, Pos: dungeon.Point{X: 22}}}}
	audit := auditSpawns(p, w, nil)
	g := p.Legs[0].PullGroups[0]
	if want := []uint32{11372, 11350}; !reflect.DeepEqual(g.Entries, want) {
		t.Fatalf("entries %v, want %v: 11372 has its forever spawn 11371", g.Entries, want)
	}
	if len(audit.report.Dropped) != 0 {
		t.Fatalf("drops %+v, want none", audit.report.Dropped)
	}
	if len(audit.report.Reanchor) != 0 {
		t.Fatalf("re-anchor rows %+v, want none", audit.report.Reanchor)
	}
}

func TestSpawnAuditMapsTheReanchorDistanceToo(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[
			{"entries":[11372],"positions":[{"x":20,"y":0,"z":0}],"alt_entries":{"forever":{"11372":11371}}}]}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 11371, Pos: dungeon.Point{X: 90}}}}
	audit := auditSpawns(p, w, nil)
	if len(p.Legs[0].PullGroups) != 1 || len(p.Legs[0].PullGroups[0].Entries) != 1 {
		t.Fatalf("the mapped entry was dropped: %+v", p.Legs[0].PullGroups)
	}
	if len(audit.report.Reanchor) != 1 || audit.report.Reanchor[0].Entry != 11372 || audit.report.Reanchor[0].Yd < 69 {
		t.Fatalf("re-anchor rows %+v, want the plan entry 11372 at 70 yd from its forever spawn", audit.report.Reanchor)
	}
}

func TestSpawnAuditFirstAddUsesTheWiderReaderBand(t *testing.T) {
	js := `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"boss":{"entry":1,"position":{"x":100,"y":0,"z":0},"first":[2]}}]}`
	// A first add's row stands at the boss's point and carries no point of its own: the reader searches wider there,
	// so 16 yd (past the plan match's 15) is not a hand row while 40 yd is.
	for _, tc := range []struct {
		name   string
		addX   float32
		wanted bool
	}{
		{"inside the band", 116, false},
		{"past the band", 140, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := parseTestPlan(t, js)
			w := &worldspawn.World{Spawns: []worldspawn.Spawn{
				{Entry: 1, Pos: dungeon.Point{X: 100}}, {Entry: 2, Pos: dungeon.Point{X: tc.addX}}}}
			audit := auditSpawns(p, w, nil)
			found := false
			for _, r := range audit.report.Reanchor {
				if r.Entry == 2 && r.Part == "boss first add" {
					found = true
				}
			}
			if found != tc.wanted {
				t.Fatalf("re-anchor rows %+v, want the first add listed: %v", audit.report.Reanchor, tc.wanted)
			}
		})
	}
}

func TestSpawnAuditDropsAnEntryWhoseMappedEntryHasNoSpawn(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[
			{"entries":[11372,11350],"positions":[{"x":20,"y":0,"z":0},{"x":22,"y":0,"z":0}],
			 "alt_entries":{"forever":{"11372":11371}}}]}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 11350, Pos: dungeon.Point{X: 22}}}}
	audit := auditSpawns(p, w, nil)
	g := p.Legs[0].PullGroups[0]
	if want := []uint32{11350}; !reflect.DeepEqual(g.Entries, want) {
		t.Fatalf("entries %v, want %v (11371 has no spawn either)", g.Entries, want)
	}
	if len(audit.report.Dropped) != 1 || audit.report.Dropped[0].Entry != 11372 {
		t.Fatalf("drops %+v, want the plan entry 11372", audit.report.Dropped)
	}
}

func TestTacticsMergeNeverWritesCCAlways(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"boss":{"entry":100,"position":{"x":100,"y":0,"z":0}}}]}`)
	tf, err := parseTacticsFile("testdata/tactics_synthetic.cpp")
	if err != nil {
		t.Fatal(err)
	}
	out := mergeTactics(p, tf, nil)
	if len(p.CCAlways) != 0 {
		t.Fatalf("cc_always %v, want none: the tool writes cc_priority, kill_first and fleers only", p.CCAlways)
	}
	// 105 is flagged crowd-control AND priority 5: with no cc_always allowed, kill_first wins and cc_priority does
	// not take it.
	if !containsEntry(p.KillFirst, 105) {
		t.Fatalf("kill_first %v, want 105", p.KillFirst)
	}
	if containsEntry(p.CCPriority, 105) {
		t.Fatalf("cc_priority %v, want no 105 (it is in kill_first)", p.CCPriority)
	}
	var skip *tacticsSkip
	for i := range out.Skipped {
		if out.Skipped[i].Entry == 105 && out.Skipped[i].List == "cc_priority" {
			skip = &out.Skipped[i]
		}
	}
	if skip == nil || !strings.Contains(skip.Reason, "also in kill_first") {
		t.Fatalf("skipped %+v, want 105 in cc_priority with a kill_first conflict", out.Skipped)
	}
	// The plan must still load: an overlap without cc_always is refused by the loader.
	b, err := dungeon.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePlan(b); err != nil {
		t.Fatalf("the merged plan does not load: %v", err)
	}
}

func TestTacticsMergeKeepsOurKillFirstAndOurCCPriority(t *testing.T) {
	// 105 is our kill_first and his CC entry; 104 is our cc_priority and his priority-4 entry.
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},
		"cc_priority":[104],"kill_first":[105],"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"boss":{"entry":100,"position":{"x":100,"y":0,"z":0}}}]}`)
	tf, err := parseTacticsFile("testdata/tactics_synthetic.cpp")
	if err != nil {
		t.Fatal(err)
	}
	out := mergeTactics(p, tf, nil)
	if containsEntry(p.CCPriority, 105) {
		t.Errorf("cc_priority %v, our kill_first entry 105 was added", p.CCPriority)
	}
	if containsEntry(p.KillFirst, 104) {
		t.Errorf("kill_first %v, our cc_priority entry 104 was added", p.KillFirst)
	}
	if len(p.CCAlways) != 0 {
		t.Errorf("cc_always %v, want none", p.CCAlways)
	}
	var ccConflict, killConflict bool
	for _, s := range out.Skipped {
		if strings.Contains(s.Reason, "conflict: kept ours") {
			switch {
			case s.Entry == 105 && s.List == "cc_priority":
				ccConflict = true
			case s.Entry == 104 && s.List == "kill_first":
				killConflict = true
			}
		}
	}
	if !ccConflict || !killConflict {
		t.Fatalf("skipped %+v, want both conflicts reported with \"conflict: kept ours\"", out.Skipped)
	}
	b, err := dungeon.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePlan(b); err != nil {
		t.Fatalf("the merged plan does not load: %v", err)
	}
}

func TestRouteParserRefusesAnUnknownStatementKind(t *testing.T) {
	for _, js := range []string{
		"REPLACE INTO playerbot_dungeon_routes (map_id, difficulty, seq, position_x, position_y, position_z) VALUES (189,0,0,1,2,3);",
		"TRUNCATE TABLE playerbot_dungeon_routes;",
		"CREATE TABLE playerbot_dungeon_routes (seq INT);",
	} {
		path := filepath.Join(t.TempDir(), "routes.sql")
		if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := parseRouteFiles([]string{path}, 189)
		if err == nil {
			t.Fatalf("%q was skipped, want a refusal", js)
		}
		kind := strings.ToLower(strings.Fields(js)[0])
		if !strings.Contains(strings.ToLower(err.Error()), kind) {
			t.Fatalf("err %v, want it to name the %s statement", err, kind)
		}
	}
}

func TestLegWalkLabelsAPlannerErrorUnchecked(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	rep := &report{}
	legWalk(p, testChain(), fakeWalker{err: errors.New("navmesh: map 189: no tile")}, 189, rep, nil)
	if rep.Legs[0].Source != "unchecked" {
		t.Fatalf("source %q, want unchecked", rep.Legs[0].Source)
	}
	if !strings.Contains(rep.Legs[0].Reason, "no tile") {
		t.Fatalf("reason %q, want the planner error listed", rep.Legs[0].Reason)
	}
	if got := legWalkNote(&p.Legs[0]); got != "walk: unchecked" {
		t.Fatalf("note %q, want walk: unchecked", got)
	}
	if len(p.Legs[0].Via) != 0 {
		t.Fatalf("via %v, want ours untouched", p.Legs[0].Via)
	}
}

func TestRunWithoutMMapsDoesNotClaimRoutePoints(t *testing.T) {
	dir := t.TempDir()
	plan := filepath.Join(dir, "synthetic.json")
	js := `{"version":1,"name":"synthetic","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"one","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`
	if err := os.WriteFile(plan, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config{planPath: plan, routeFiles: []string{"testdata/routes_a.sql"},
		tacticsPath: "testdata/tactics_synthetic.cpp", sourceCommit: defaultSourceCommit}
	if _, err := run(cfg); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	out := parseTestPlan(t, string(b))
	if len(out.Notes) != 1 {
		t.Fatalf("notes %v, want one", out.Notes)
	}
	if strings.Contains(out.Notes[0], "Route points") {
		t.Fatalf("note %q claims route points without --mmaps", out.Notes[0])
	}
	if !strings.HasPrefix(out.Notes[0], "Tactics lists derived from ") {
		t.Fatalf("note %q, want the tactics lists only", out.Notes[0])
	}
	if strings.Contains(out.Notes[0], "routes_a.sql") {
		t.Fatalf("note %q names a route file this run did not use", out.Notes[0])
	}
}

func TestRunWithNoDerivedInputWritesNoNote(t *testing.T) {
	dir := t.TempDir()
	plan := filepath.Join(dir, "synthetic.json")
	js := `{"version":1,"name":"synthetic","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"one","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`
	if err := os.WriteFile(plan, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config{planPath: plan, routeFiles: []string{"testdata/routes_a.sql"}, sourceCommit: defaultSourceCommit}
	if _, err := run(cfg); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	if out := parseTestPlan(t, string(b)); len(out.Notes) != 0 {
		t.Fatalf("notes %v, want none: the run derived neither route points nor tactics lists", out.Notes)
	}
}

func TestFullRunKeepsStepsHoldsDoorsAndEvents(t *testing.T) {
	dir := t.TempDir()
	plan := filepath.Join(dir, "rows.json")
	js := `{"version":1,"name":"rows","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"hall","to":{"x":100,"y":0,"z":0},
		 "pull_groups":[{"entries":[1,2],"positions":[{"x":20,"y":0,"z":0},{"x":22,"y":0,"z":0}],
			"hold":{"instance_data":1,"spot":{"x":20,"y":0,"z":0},"radius":20,"timeout_s":60,"entries":[3]}}],
		 "steps":[
			{"gossip":{"npc":500,"near":{"x":10,"y":0,"z":0},"option":1,"stand":{"x":11,"y":0,"z":0}}},
			{"wait_for":{"gameobject":{"entry":600,"near":{"x":30,"y":0,"z":0},"state":"active",
				"alt_entries":{"forever":1600}},"timeout_s":30}}],
		 "boss":{"entry":700,"position":{"x":90,"y":0,"z":0},"first":[701],
			"hold":{"spot":{"x":90,"y":0,"z":0},"radius":20,"timeout_s":60}}}]}`
	if err := os.WriteFile(plan, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := dungeon.Load(plan)
	if err != nil {
		t.Fatal(err)
	}
	tsv := filepath.Join(dir, "spawns.tsv")
	spawns := "1\t1\t20\t0\t0\t0\n2\t2\t22\t0\t0\t0\n3\t3\t20\t0\t0\t0\n4\t700\t90\t0\t0\t0\n5\t701\t90\t0\t0\t0\n"
	if err := os.WriteFile(tsv, []byte(spawns), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config{planPath: plan, routeFiles: []string{"testdata/routes_a.sql"},
		tacticsPath: "testdata/tactics_synthetic.cpp", spawnsPath: tsv, sourceCommit: defaultSourceCommit}
	if _, err := run(cfg); err != nil {
		t.Fatal(err)
	}
	after, err := dungeon.Load(plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Legs[0].Steps) != 2 || after.Legs[0].PullGroups[0].Hold == nil || after.Legs[0].Boss.Hold == nil {
		t.Fatalf("the fixture lost its steps or holds: %+v", after.Legs[0])
	}
	before.Notes, after.Notes = nil, nil
	before.CCPriority, after.CCPriority = nil, nil
	before.KillFirst, after.KillFirst = nil, nil
	before.Fleers, after.Fleers = nil, nil
	before.CCAlways, after.CCAlways = nil, nil
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("a row moved:\nbefore %+v\nafter  %+v", before, after)
	}
}

// fakeHops is a planner that answers from functions: the hop check's two rules are tested without tile files.
type fakeHops struct {
	floors func(mapID uint32, x, y, lo, hi float32) ([]navmesh.Floor, error)
	paths  func(from, to navmesh.Vec3) (navmesh.Route, error)
}

func (f fakeHops) Floors(mapID uint32, x, y, lo, hi float32) ([]navmesh.Floor, error) {
	return f.floors(mapID, x, y, lo, hi)
}

func (f fakeHops) PathTo(mapID uint32, from, to navmesh.Vec3) (navmesh.Route, error) {
	return f.paths(from, to)
}

func floorAtZero(mapID uint32, x, y, lo, hi float32) ([]navmesh.Floor, error) {
	return []navmesh.Floor{{Z: 0}}, nil
}

func alwaysWalks(from, to navmesh.Vec3) (navmesh.Route, error) {
	return navmesh.Route{Kind: navmesh.RouteComplete, End: to}, nil
}

func TestCheckHopsDropsACrumbAboveItsFloor(t *testing.T) {
	cs := []crumb{
		{Seq: 0, P: dungeon.Point{X: 0, Z: 0}},
		{Seq: 1, P: dungeon.Point{X: 10, Z: 5}},
		{Seq: 2, P: dungeon.Point{X: 20, Z: 0}},
	}
	c := &chain{crumbs: cs}
	pl := fakeHops{floors: floorAtZero, paths: alwaysWalks}
	if err := c.checkHops(pl, 189); err != nil {
		t.Fatal(err)
	}
	if !c.walkChecked {
		t.Fatal("walkChecked false after a complete check")
	}
	if len(c.dropped) != 1 || c.dropped[0].Seq != 1 || c.dropped[0].Above != 5 {
		t.Fatalf("dropped %+v, want seq 1 five yards above its floor", c.dropped)
	}
	if len(c.crumbs) != 2 || c.crumbs[0].Seq != 0 || c.crumbs[1].Seq != 2 {
		t.Fatalf("crumbs %+v, want seq 0 and 2", c.crumbs)
	}
	if len(c.comps) != 1 || len(c.comps[0]) != 2 {
		t.Fatalf("components %v, want one of two", c.comps)
	}
}

func TestCheckHopsSplitsOnAFailedHop(t *testing.T) {
	cs := []crumb{
		{Seq: 0, P: dungeon.Point{X: 0}},
		{Seq: 1, P: dungeon.Point{X: 10}},
		{Seq: 2, P: dungeon.Point{X: 20}},
	}
	c := &chain{crumbs: cs}
	pl := fakeHops{floors: floorAtZero, paths: func(from, to navmesh.Vec3) (navmesh.Route, error) {
		if from[0] == 10 && to[0] == 20 {
			return navmesh.Route{Kind: navmesh.RoutePartial, End: from}, nil
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, End: to}, nil
	}}
	if err := c.checkHops(pl, 189); err != nil {
		t.Fatal(err)
	}
	if len(c.hops) != 2 {
		t.Fatalf("hops %+v, want two", c.hops)
	}
	if !c.hops[0].OK || c.hops[1].OK {
		t.Fatalf("hops %+v, want the second one failed", c.hops)
	}
	if len(c.comps) != 2 || len(c.comps[0]) != 2 || len(c.comps[1]) != 1 {
		t.Fatalf("components %v, want [0 1] and [2]", c.comps)
	}
}

func TestCheckHopsReturnsThePlannerError(t *testing.T) {
	boom := errors.New("navmesh: map 189: no mmap file")
	cs := []crumb{{Seq: 0, P: dungeon.Point{X: 0}}, {Seq: 1, P: dungeon.Point{X: 10}}}
	for name, pl := range map[string]fakeHops{
		"floors": {floors: func(uint32, float32, float32, float32, float32) ([]navmesh.Floor, error) { return nil, boom }, paths: alwaysWalks},
		"paths":  {floors: floorAtZero, paths: func(navmesh.Vec3, navmesh.Vec3) (navmesh.Route, error) { return navmesh.Route{}, boom }},
	} {
		t.Run(name, func(t *testing.T) {
			c := &chain{crumbs: append([]crumb(nil), cs...)}
			if err := c.checkHops(pl, 189); !errors.Is(err, boom) {
				t.Fatalf("err %v, want %v", err, boom)
			}
			if c.walkChecked {
				t.Fatal("walkChecked true after the planner could not answer")
			}
		})
	}
}

func TestRunRefusesWhenTheHopCheckCannotAnswer(t *testing.T) {
	dir := t.TempDir()
	plan := filepath.Join(dir, "synthetic.json")
	js := `{"version":1,"name":"synthetic","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"one","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`
	if err := os.WriteFile(plan, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config{planPath: plan, routeFiles: []string{"testdata/routes_a.sql"},
		mmapsDir: t.TempDir(), sourceCommit: defaultSourceCommit}
	_, err := run(cfg)
	if err == nil || !strings.Contains(err.Error(), "route hops") {
		t.Fatalf("err %v, want the hop check's error", err)
	}
	b, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != js {
		t.Fatalf("the plan was written although the hop check failed:\n%s", b)
	}
}

func TestProvenanceReplacesTheOtherSubjectsVariant(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	setProvenance(p, []string{"route points", "tactics lists"}, []string{"a.sql"}, "abc123", false)
	rep := setProvenance(p, []string{"tactics lists"}, []string{"b.cpp"}, "def456", false)
	if len(p.Notes) != 1 || !strings.HasPrefix(p.Notes[0], "Tactics lists derived from ") {
		t.Fatalf("notes %v, want one tactics-only note", p.Notes)
	}
	if !rep.Changed {
		t.Fatal("the note change was not reported")
	}
}

func TestLegWalkWalksIntoAnExactLaunchPoint(t *testing.T) {
	// The hop into an exact waypoint is the launch of the direct step: it must be walked. The crumb span walks and
	// the direct block is kept, so only a judgment of that hop can refuse the swap.
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"via":[
			{"x":5,"y":0,"z":0,"exact":true},{"x":8,"y":0,"z":0,"direct":true}],
		 "pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	walker := fakeWalker{walkable: func(from, to navmesh.Vec3) bool {
		if from[0] == 0 && from[1] == 0 && from[2] == 0 && to[0] == 5 {
			return false
		}
		return !(from[0] == 8 && from[1] == 0 && from[2] == 0 && to[0] == 100)
	}}
	rep := &report{}
	legWalk(p, testChain(), walker, 189, rep, nil)
	if rep.Legs[0].Source != "ours (Karrz crumbs do not walk)" {
		t.Fatalf("source %q (reason %q): the swap was certified over an unreachable exact launch point", rep.Legs[0].Source, rep.Legs[0].Reason)
	}
	if len(p.Legs[0].Via) != 2 {
		t.Fatalf("ours must stay: %+v", p.Legs[0].Via)
	}
}

func TestSpawnAuditPrunesAltEntriesOfDroppedRows(t *testing.T) {
	js := `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[
			{"entries":[11372,11350],"positions":[{"x":20,"y":0,"z":0},{"x":22,"y":0,"z":0}],
			 "alt_entries":{"forever":{"11372":11371,"11350":11351}}}]},
		{"name":"b","to":{"x":200,"y":0,"z":0},"pull_groups":[
			{"entries":[11372,11350],"positions":[{"x":150,"y":0,"z":0}],
			 "alt_entries":{"forever":{"11372":11371,"11350":11351}},
			 "hold":{"instance_data":1,"spot":{"x":150,"y":0,"z":0},"radius":20,"timeout_s":60}}]},

		{"name":"c","to":{"x":300,"y":0,"z":0},"boss":{"entry":4242,"position":{"x":300,"y":0,"z":0},
			 "hold":{"spot":{"x":300,"y":0,"z":0},"radius":20,"timeout_s":60}}}]}`
	p := parseTestPlan(t, js)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 11351, Pos: dungeon.Point{X: 22}}}}
	audit := auditSpawns(p, w, nil)
	if got := p.Legs[0].PullGroups[0].Entries; !reflect.DeepEqual(got, []uint32{11350}) {
		t.Fatalf("entries %v, want [11350]", got)
	}
	if m := p.Legs[0].PullGroups[0].AltEntries["forever"]; !reflect.DeepEqual(m, map[uint32]uint32{11350: 11351}) {
		t.Fatalf("alt_entries %+v, want only the surviving 11350", p.Legs[0].PullGroups[0].AltEntries)
	}
	// A hold is an event: a mixed group (one row with a map spawn, one without) keeps every row, and so does its
	// mapping; the plan format needs an entry, so emptying it would be invalid anyway.
	if g := p.Legs[1].PullGroups[0]; !reflect.DeepEqual(g.Entries, []uint32{11372, 11350}) || len(g.AltEntries["forever"]) != 2 {
		t.Fatalf("hold group %+v, want it kept exactly as written", g)
	}
	// A boss with a hold may be spawned by its script: a missing map spawn never removes the fight.
	if p.Legs[2].Boss == nil {
		t.Fatalf("the hold boss was removed")
	}
	notes := strings.Join(audit.report.Notes, "\n")
	if !strings.Contains(notes, "carries a hold") || !strings.Contains(notes, "kept as written") {
		t.Fatalf("notes %q, want the kept hold events listed", notes)
	}
	if len(audit.report.Dropped) != 1 || audit.report.Dropped[0].Entry != 11372 || audit.report.Dropped[0].Count != 1 {
		t.Fatalf("drops %+v, want only leg a's 11372", audit.report.Dropped)
	}
	b, err := dungeon.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePlan(b); err != nil {
		t.Fatalf("the audited plan does not load: %v", err)
	}
}

func TestTacticsMergeWithCCAlwaysIsStableAcrossRuns(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},
		"cc_always":[105],"legs":[{"name":"a","to":{"x":100,"y":0,"z":0},
		"boss":{"entry":100,"position":{"x":100,"y":0,"z":0}}}]}`)
	tf, err := parseTacticsFile("testdata/tactics_synthetic.cpp")
	if err != nil {
		t.Fatal(err)
	}
	mergeTactics(p, tf, nil)
	first := clonePlan(p)
	mergeTactics(p, tf, nil)
	if !reflect.DeepEqual(first, p) {
		t.Fatalf("a second merge changed the plan:\nfirst %+v\nsecond %+v", first, p)
	}
	if containsEntry(p.CCPriority, 105) {
		t.Fatalf("cc_priority %v, want no 105: it is in kill_first", p.CCPriority)
	}
	if !containsEntry(p.KillFirst, 105) {
		t.Fatalf("kill_first %v, want 105", p.KillFirst)
	}
}

func TestRouteParserSkipsATableLockWrapper(t *testing.T) {
	js := "LOCK TABLES `playerbot_dungeon_routes` WRITE;\n" +
		"INSERT INTO playerbot_dungeon_routes (map_id, difficulty, seq, position_x, position_y, position_z) VALUES (189,0,0,1,2,3);\n" +
		"UNLOCK TABLES;\n"
	path := filepath.Join(t.TempDir(), "dump.sql")
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := parseRouteFiles([]string{path}, 189)
	if err != nil {
		t.Fatalf("a dump's table-lock wrapper was refused: %v", err)
	}
	if len(r.rows) != 1 || r.rows[0].Seq != 0 {
		t.Fatalf("rows %+v, want the insert", r.rows)
	}
}

// endWalker returns a complete route that ends at end, whatever the goal: the exact arrival tolerance is judged on the
// route's end.
type endWalker struct{ end navmesh.Vec3 }

func (e endWalker) PathTo(mapID uint32, from, to navmesh.Vec3) (navmesh.Route, error) {
	return navmesh.Route{Kind: navmesh.RouteComplete, End: e.end, Start: from}, nil
}

func TestWalkPointsWalksIntoAnExactCheckSkipPoint(t *testing.T) {
	// An exact point is where the direct step is launched from: its check_skip does not exempt the walk into it.
	w := dungeon.Waypoint{Point: dungeon.Point{X: 10}, Exact: true, CheckSkip: "ramp lip"}
	if walkSkipped(w) {
		t.Fatal("an exact waypoint's hop is skipped")
	}
	w = dungeon.Waypoint{Point: dungeon.Point{X: 10}, CheckSkip: "ramp lip"}
	if !walkSkipped(w) {
		t.Fatal("a plain check_skip hop is walked")
	}
	walker := fakeWalker{walkable: func(navmesh.Vec3, navmesh.Vec3) bool { return false }}
	_, ok, _, err := walkPoints(walker, 189, dungeon.Point{}, hopPointsOf([]dungeon.Waypoint{
		{Point: dungeon.Point{X: 10}, Exact: true, CheckSkip: "ramp lip"},
		{Point: dungeon.Point{X: 12}, Direct: true},
	}, dungeon.Point{X: 100}))
	if err != nil || ok {
		t.Fatalf("ok %v err %v, want the unreachable exact point to fail the walk", ok, err)
	}
}

func TestWalkPointsExactNeedsTheArrivalTolerance(t *testing.T) {
	exact := dungeon.Point{X: 10}
	points := []hopPoint{{p: exact, exact: true}}
	// 1.6 yd short: the driver would not stand on the point and refuses the direct step.
	_, ok, first, err := walkPoints(endWalker{end: navmesh.Vec3{8.4, 0, 0}}, 189, dungeon.Point{}, points)
	if err != nil || ok || !strings.Contains(first, "exact point") {
		t.Fatalf("ok %v first %q err %v, want a refusal 1.6 yd short", ok, first, err)
	}
	// 1.5 yd: the driver's own tolerance.
	_, ok, first, err = walkPoints(endWalker{end: navmesh.Vec3{8.5, 0, 0}}, 189, dungeon.Point{}, points)
	if err != nil || !ok {
		t.Fatalf("ok %v first %q err %v, want 1.5 yd accepted", ok, first, err)
	}
	// A plain point keeps the run's 2 yd radius: a route ending 1.6 yd out is fine.
	_, ok, _, err = walkPoints(endWalker{end: navmesh.Vec3{8.4, 0, 0}}, 189, dungeon.Point{}, []hopPoint{{p: exact}})
	if err != nil || !ok {
		t.Fatalf("ok %v err %v, want a plain point to keep the 2 yd radius", ok, err)
	}
}

func TestWalkPointsAlwaysWalksAnExactPoint(t *testing.T) {
	// The leader stands 1 yd from the exact point: a plain point plans nothing there, the exact one is still walked.
	planned, ok, _, err := walkPoints(endWalker{end: navmesh.Vec3{10, 0, 0}}, 189, dungeon.Point{X: 9},
		[]hopPoint{{p: dungeon.Point{X: 10}, exact: true}})
	if err != nil || !ok || planned != 1 {
		t.Fatalf("planned %d ok %v err %v, want the hop planned", planned, ok, err)
	}
}

func TestWriteFileAtomicKeepsTheOriginalOnFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "plan.json")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(target, []byte("new")); err == nil {
		t.Fatal("replacing a non-empty directory was accepted")
	}
	if st, err := os.Stat(target); err != nil || !st.IsDir() {
		t.Fatalf("the target changed after a failed write: %v %v", st, err)
	}
	if ents, err := os.ReadDir(dir); err != nil || len(ents) != 1 {
		t.Fatalf("a temporary file was left behind: %v %v", ents, err)
	}

	file := filepath.Join(dir, "ok.json")
	if err := os.WriteFile(file, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(file, []byte("new")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil || string(b) != "new" {
		t.Fatalf("content %q err %v, want new", b, err)
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v err %v, want 0600 kept", st.Mode().Perm(), err)
	}
}

func TestRouteParserIgnoresOtherTables(t *testing.T) {
	js := "INSERT INTO playerbot_dungeon_routes_backup (map_id, difficulty, seq, position_x, position_y, position_z) VALUES (189,0,0,9,9,9);\n" +
		"DELETE FROM playerbot_dungeon_routes_backup WHERE map_id = 189;\n" +
		"LOCK TABLES playerbot_dungeon_routes_backup WRITE;\n" +
		"INSERT INTO audit_log (note) VALUES ('playerbot_dungeon_routes');\n" +
		"INSERT INTO `{SHARED}`.`playerbot_dungeon_routes` (map_id, difficulty, seq, position_x, position_y, position_z) VALUES (189,0,0,1,2,3);\n"
	path := filepath.Join(t.TempDir(), "dump.sql")
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := parseRouteFiles([]string{path}, 189)
	if err != nil {
		t.Fatalf("another table's rows were treated as route data: %v", err)
	}
	if len(r.rows) != 1 || r.rows[0].Seq != 0 || r.rows[0].P.X != 1 {
		t.Fatalf("rows %+v, want only the route table's row", r.rows)
	}
}

func TestRouteParserRefusesAKeyUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routes.sql")
	js := "UPDATE playerbot_dungeon_routes SET seq = 7 WHERE map_id = 189 AND seq = 1;"
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseRouteFiles([]string{path}, 189); err == nil || !strings.Contains(err.Error(), "seq") {
		t.Fatalf("err %v, want a refusal of a seq key change", err)
	}
}

func TestSwappedViaKeepsADirectStepsLaunchPoint(t *testing.T) {
	// A direct step may launch from an ordinary waypoint: the swap must keep it, or the straight line starts somewhere
	// else. The crumb 60 is within the direct limits of both points, so validation alone would accept the move.
	ours := []dungeon.Waypoint{{Point: dungeon.Point{X: 50}}, {Point: dungeon.Point{X: 60}, Direct: true}}
	ch := testChain() // crumbs at 30 and 60
	cand := &candidate{idx: []int{0, 1}}
	via, err := swappedVia(ours, ch, cand)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for i := 1; i < len(via); i++ {
		if via[i].Direct && !via[i].GMCross {
			if via[i-1] != ours[0] {
				t.Fatalf("via %+v, want the launch point 50 right before the direct step", via)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("via %+v, want the direct step kept", via)
	}
	if err := validateVia(189, dungeon.Point{}, dungeon.Point{X: 100}, via); err != nil {
		t.Fatalf("the kept block does not load: %v", err)
	}
}

func TestSpawnAuditKeepsTheLastContentOfALeg(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"step","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[2],"positions":[{"x":20,"y":0,"z":0}]}],
		 "steps":[{"wait_for":{"hostiles_gone":{"radius":5}}}]},
		{"name":"mid","to":{"x":200,"y":0,"z":0},"pull_groups":[{"entries":[2],"positions":[{"x":200,"y":0,"z":0}]}]},
		{"name":"boss","to":{"x":300,"y":0,"z":0},"boss":{"entry":2,"position":{"x":300,"y":0,"z":0}}}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 1, Pos: dungeon.Point{X: 0}}}}
	audit := auditSpawns(p, w, nil)
	// Leg 0 keeps its step, so its group may go; leg 1 is nothing but its group and its `to`, so it folds into leg 2
	// (the movement is kept as a via point); leg 2's boss is its only content and must stay.
	if len(p.Legs) != 2 || p.Legs[0].Name != "step" || p.Legs[1].Name != "boss" {
		t.Fatalf("legs %+v, want step and boss", p.Legs)
	}
	if len(p.Legs[0].PullGroups) != 0 {
		t.Fatalf("leg 0 groups %+v, want the group dropped (the step remains)", p.Legs[0].PullGroups)
	}
	if got := p.Legs[1].Via; len(got) != 1 || got[0].Point != (dungeon.Point{X: 200}) {
		t.Fatalf("via %+v, want the folded leg's to at the front", got)
	}
	if p.Legs[1].Boss == nil {
		t.Fatal("the boss that was its leg's only content was removed")
	}
	notes := strings.Join(audit.report.Notes, "\n")
	if !strings.Contains(notes, "only content") {
		t.Fatalf("notes %q, want the kept last content listed", notes)
	}
	b, err := dungeon.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePlan(b); err != nil {
		t.Fatalf("the audited plan does not load: %v", err)
	}
}

func TestRunRefusesAMapOverrideThatIsNotThePlansMap(t *testing.T) {
	dir := t.TempDir()
	plan := filepath.Join(dir, "synthetic.json")
	js := `{"version":1,"name":"synthetic","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"one","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`
	if err := os.WriteFile(plan, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config{planPath: plan, routeFiles: []string{"testdata/routes_a.sql"},
		mapID: 33, mapSet: true, sourceCommit: defaultSourceCommit}
	_, err := run(cfg)
	if err == nil || !strings.Contains(err.Error(), "--map 33") {
		t.Fatalf("err %v, want a refusal of the wrong map", err)
	}
	b, err := os.ReadFile(plan)
	if err != nil || string(b) != js {
		t.Fatalf("the plan changed: %v", err)
	}
}

func TestRouteParserRefusesAKeyUpdateItWouldFilterOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routes.sql")
	js := "UPDATE playerbot_dungeon_routes SET difficulty = 0 WHERE map_id = 189 AND difficulty = 1;"
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseRouteFiles([]string{path}, 189); err == nil || !strings.Contains(err.Error(), "difficulty") {
		t.Fatalf("err %v, want a refusal of the difficulty change (its row is outside the filter)", err)
	}
}

func TestSpawnAuditDoesNotFoldIntoASkippedLeg(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"gone","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[2],"positions":[{"x":20,"y":0,"z":0}]}]},
		{"name":"next","to":{"x":200,"y":0,"z":0},"skip_export":true,
		 "pull_groups":[{"entries":[1],"positions":[{"x":200,"y":0,"z":0}]}]}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 1, Pos: dungeon.Point{X: 200}}}}
	audit := auditSpawns(p, w, nil)
	// The next leg is skipped by export: its `to` cannot carry the removed leg's travel, so the group stays instead.
	if len(p.Legs) != 2 || len(p.Legs[0].PullGroups) != 1 {
		t.Fatalf("legs %+v, want the group kept (the next leg is skipped by export)", p.Legs)
	}
	if !strings.Contains(strings.Join(audit.report.Notes, "\n"), "only content") {
		t.Fatalf("notes %v, want the kept content listed", audit.report.Notes)
	}
	if len(audit.report.Dropped) != 0 {
		t.Fatalf("drops %+v, want none: the group was kept", audit.report.Dropped)
	}
	if b, err := dungeon.Marshal(p); err != nil {
		t.Fatal(err)
	} else if err := validatePlan(b); err != nil {
		t.Fatalf("the audited plan does not load: %v", err)
	}
}

func TestLegWalkSwapWithADirectLaunchPointIsIdempotent(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"via":[
			{"x":5,"y":0,"z":0},{"x":8,"y":0,"z":0,"direct":true}],
		 "pull_groups":[{"entries":[1],"positions":[{"x":99,"y":0,"z":0}]}]}]}`)
	walker := fakeWalker{walkable: func(from, to navmesh.Vec3) bool {
		return !(from[0] == 8 && from[1] == 0 && from[2] == 0 && to[0] == 100)
	}}
	rep := &report{}
	legWalk(p, testChain(), walker, 189, rep, nil)
	if !strings.HasPrefix(rep.Legs[0].Source, "Karrz") {
		t.Fatalf("source %q (reason %q), want the swap", rep.Legs[0].Source, rep.Legs[0].Reason)
	}
	if len(p.Legs[0].Via) < 2 || p.Legs[0].Via[1].Direct != true || p.Legs[0].Via[0].Point != (dungeon.Point{X: 5}) {
		t.Fatalf("via %+v, want the launch point before the direct step", p.Legs[0].Via)
	}
	first := clonePlan(p)
	source := rep.Legs[0].Source
	rep2 := &report{}
	legWalk(p, testChain(), walker, 189, rep2, nil)
	if !reflect.DeepEqual(first, p) || rep2.Legs[0].Source != source {
		t.Fatalf("a second pass changed the plan or its source: %+v / %q", p.Legs[0].Via, rep2.Legs[0].Source)
	}
}

func TestTacticsMergeKeepsTheBossNeverTarget(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"boss":{"entry":100,"position":{"x":100,"y":0,"z":0},
		 "tactics":{"never_target":[901]}}}]}`)
	tf, err := parseTacticsFile("testdata/tactics_synthetic.cpp")
	if err != nil {
		t.Fatal(err)
	}
	out := mergeTactics(p, tf, nil)
	if got := p.Legs[0].Boss.Tactics.KillFirst; !reflect.DeepEqual(got, []uint32{902}) {
		t.Fatalf("boss kill_first %v, want [902]: 901 is the plan's never_target", got)
	}
	found := false
	for _, s := range out.Skipped {
		if s.Entry == 901 && s.List == "tactics.kill_first" && strings.Contains(s.Reason, "never_target") {
			found = true
		}
	}
	if !found {
		t.Fatalf("skipped %+v, want 901 reported as a never_target conflict", out.Skipped)
	}
	if b, err := dungeon.Marshal(p); err != nil {
		t.Fatal(err)
	} else if err := validatePlan(b); err != nil {
		t.Fatalf("the merged plan does not load: %v", err)
	}
}

func TestSpawnAuditFoldsConsecutiveEmptyLegs(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[2],"positions":[{"x":20,"y":0,"z":0}]}]},
		{"name":"b","to":{"x":200,"y":0,"z":0},"pull_groups":[{"entries":[2],"positions":[{"x":200,"y":0,"z":0}]}]},
		{"name":"c","to":{"x":300,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":300,"y":0,"z":0}]}]}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 1, Pos: dungeon.Point{X: 300}}}}
	auditSpawns(p, w, nil)
	if len(p.Legs) != 1 || p.Legs[0].Name != "c" {
		t.Fatalf("legs %+v, want only c", p.Legs)
	}
	want := []dungeon.Waypoint{{Point: dungeon.Point{X: 100}}, {Point: dungeon.Point{X: 200}}}
	if !reflect.DeepEqual(p.Legs[0].Via, want) {
		t.Fatalf("via %+v, want both folded destinations in order", p.Legs[0].Via)
	}
	if b, err := dungeon.Marshal(p); err != nil {
		t.Fatal(err)
	} else if err := validatePlan(b); err != nil {
		t.Fatalf("the folded plan does not load: %v", err)
	}
}

func TestRouteParserRefusesAnUpsertClause(t *testing.T) {
	js := "INSERT INTO playerbot_dungeon_routes (map_id, difficulty, seq, position_x, position_y, position_z) VALUES (189,0,0,1,2,3);\n" +
		"INSERT INTO playerbot_dungeon_routes (map_id, difficulty, seq, position_x, position_y, position_z) VALUES (189,0,0,20,2,3) ON DUPLICATE KEY UPDATE position_x = 30;\n"
	path := filepath.Join(t.TempDir(), "routes.sql")
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseRouteFiles([]string{path}, 189); err == nil || !strings.Contains(strings.ToLower(err.Error()), "duplicate") {
		t.Fatalf("err %v, want a refusal of the upsert clause", err)
	}
}

func TestRouteParserReadsAnInsertWithoutInto(t *testing.T) {
	js := "INSERT playerbot_dungeon_routes (map_id, difficulty, seq, position_x, position_y, position_z) VALUES (189,0,0,1,2,3);"
	path := filepath.Join(t.TempDir(), "routes.sql")
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := parseRouteFiles([]string{path}, 189)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.rows) != 1 || r.rows[0].Seq != 0 || r.rows[0].P.X != 1 {
		t.Fatalf("rows %+v, want the INTO-less insert read", r.rows)
	}
}

func TestSpawnAuditFoldsThenTheWalkKeepsTheFoldedPoints(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"gone","to":{"x":100,"y":0,"z":0},"pull_groups":[{"entries":[2],"positions":[{"x":20,"y":0,"z":0}]}]},
		{"name":"next","to":{"x":200,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":200,"y":0,"z":0}]}]}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 1, Pos: dungeon.Point{X: 200}}}}
	audit := auditSpawns(p, w, nil)
	if len(p.Legs) != 1 || len(p.Legs[0].Via) != 1 || p.Legs[0].Via[0].Point != (dungeon.Point{X: 100}) {
		t.Fatalf("legs %+v, want the folded leg's to kept in the via", p.Legs)
	}
	walker := fakeWalker{walkable: func(from, to navmesh.Vec3) bool {
		return !(from[0] == 100 && to[0] == 200)
	}}
	// Crumbs at 30 and 190: the candidate reaches both ends, so only the folded point can refuse the swap.
	ch := &chain{crumbs: []crumb{
		{Seq: 0, P: dungeon.Point{X: 30}, File: "routes_a.sql"},
		{Seq: 1, P: dungeon.Point{X: 80}, File: "routes_a.sql"},
		{Seq: 2, P: dungeon.Point{X: 140}, File: "routes_a.sql"},
		{Seq: 3, P: dungeon.Point{X: 190}, File: "routes_a.sql"},
	}}
	ch.comps = splitComponents(ch.crumbs)
	rep := &report{}
	legWalk(p, ch, walker, 189, rep, audit.folded)
	if !strings.Contains(rep.Legs[0].Reason, "folded") {
		t.Fatalf("reason %q, want the swap refused for losing the folded point", rep.Legs[0].Reason)
	}
	if len(p.Legs[0].Via) != 1 || p.Legs[0].Via[0].Point != (dungeon.Point{X: 100}) {
		t.Fatalf("via %+v, want the folded point kept", p.Legs[0].Via)
	}
}

func TestSpawnAuditKeepsAStandPullGroupWhoseStandWouldLeaveReach(t *testing.T) {
	p := parseTestPlan(t, `{"version":1,"name":"t","map":189,"entrance":{"x":0,"y":0,"z":0},"legs":[
		{"name":"a","to":{"x":200,"y":0,"z":0},"pull_groups":[
			{"entries":[1,2],"positions":[{"x":40,"y":0,"z":0},{"x":100,"y":0,"z":0}],
			 "approach":[{"x":10,"y":0,"z":0}],"stand_pull":true}]}]}`)
	w := &worldspawn.World{Spawns: []worldspawn.Spawn{{Entry: 2, Pos: dungeon.Point{X: 100}}}}
	audit := auditSpawns(p, w, nil)
	g := p.Legs[0].PullGroups[0]
	if !reflect.DeepEqual(g.Entries, []uint32{1, 2}) {
		t.Fatalf("entries %v, want the group kept: dropping 1 would put the stand 90 yd from the rows", g.Entries)
	}
	if !strings.Contains(strings.Join(audit.report.Notes, "\n"), "stand") {
		t.Fatalf("notes %v, want the kept stand pull listed", audit.report.Notes)
	}
	if len(audit.report.Dropped) != 0 {
		t.Fatalf("drops %+v, want none", audit.report.Dropped)
	}
	if b, err := dungeon.Marshal(p); err != nil {
		t.Fatal(err)
	} else if err := validatePlan(b); err != nil {
		t.Fatalf("the audited plan does not load: %v", err)
	}
}
