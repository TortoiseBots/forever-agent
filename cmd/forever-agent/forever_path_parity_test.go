package main

// forever path-parity's offline half: the `.mmap path` answer parser, the acceptance thresholds, and the plan's
// hop list. The live half's orchestration is pinned separately with a scripted serve client.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/forever/serveclient"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

// mmapPathFixture is one answer as the core prints it (cs_mmaps.cpp HandleMmapPathCommand), target and player
// names synthetic.
func mmapPathFixture(result, points, typ string, start, end, actual string) []string {
	return []string{
		"mmap path:",
		"Testbot's path to Keeper:",
		"Building: SmoothPath",
		"Result: " + result + " - Length: " + points + " - Type: " + typ,
		"StartPosition     (" + start + ")",
		"EndPosition       (" + end + ")",
		"ActualEndPosition (" + actual + ")",
	}
}

func TestParseMmapPathAnswer(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		want  mmapPathAnswer
	}{
		{
			name:  "complete",
			lines: mmapPathFixture("true", "19", "1", "12.000, 34.000, 5.000", "56.000, 78.000, 5.000", "55.900, 77.900, 5.100"),
			want: mmapPathAnswer{Target: "Testbot", Player: "Keeper", Building: "SmoothPath", Result: true, Points: 19, Type: 1,
				Start: navmesh.Vec3{12, 34, 5}, End: navmesh.Vec3{56, 78, 5}, ActualEnd: navmesh.Vec3{55.9, 77.9, 5.1}},
		},
		{
			name:  "no path keeps the shortcut",
			lines: mmapPathFixture("false", "2", "10", "-12.500, -34.250, -5.000", "-56.000, -78.000, -5.000", "-12.500, -34.250, -5.000"),
			want: mmapPathAnswer{Target: "Testbot", Player: "Keeper", Building: "SmoothPath", Result: false, Points: 2, Type: 10,
				Start: navmesh.Vec3{-12.5, -34.25, -5}, End: navmesh.Vec3{-56, -78, -5}, ActualEnd: navmesh.Vec3{-12.5, -34.25, -5}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseMmapPathAnswer(c.lines)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got != c.want {
				t.Fatalf("answer %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestParseMmapPathAnswerRefusals(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		want  string
	}{
		{name: "no navmesh", lines: []string{"mmap path:", "NavMesh not loaded for current map."}, want: "NavMesh not loaded"},
		{name: "no target", lines: []string{"mmap path:", "Invalid target/source selection."}, want: "Invalid target"},
		{name: "not the command", lines: []string{"You are not in a guild."}, want: `no "mmap path:" line`},
		{name: "no result", lines: []string{"mmap path:", "Testbot's path to Keeper:", "Building: SmoothPath",
			"StartPosition     (1.000, 2.000, 3.000)", "EndPosition       (4.000, 5.000, 6.000)",
			"ActualEndPosition (4.000, 5.000, 6.000)"}, want: "no Result line"},
		{name: "no actual end", lines: []string{"mmap path:", "Testbot's path to Keeper:", "Building: SmoothPath",
			"Result: true - Length: 3 - Type: 1", "StartPosition     (1.000, 2.000, 3.000)",
			"EndPosition       (4.000, 5.000, 6.000)"}, want: "missing a position line"},
		{name: "two results", lines: append(mmapPathFixture("true", "3", "1", "1.000, 2.000, 3.000", "4.000, 5.000, 6.000", "4.000, 5.000, 6.000"),
			"Result: true - Length: 3 - Type: 1"), want: "two Result lines"},
		{name: "bad number", lines: []string{"mmap path:", "Testbot's path to Keeper:", "Building: SmoothPath",
			"Result: true - Length: 3 - Type: 1", "StartPosition     (nan, 2.000, 3.000)",
			"EndPosition       (4.000, 5.000, 6.000)", "ActualEndPosition (4.000, 5.000, 6.000)"}, want: "StartPosition"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseMmapPathAnswer(c.lines)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// answerAt builds a server answer for the comparison tests.
func answerAt(typ uint32, points int, end navmesh.Vec3) mmapPathAnswer {
	return mmapPathAnswer{Type: typ, Points: points, ActualEnd: end}
}

func offlineAt(typ uint32, points int, end navmesh.Vec3) navmesh.ServerPath {
	return navmesh.ServerPath{Type: typ, Points: make([]navmesh.Vec3, points), ActualEnd: end}
}

func TestPathParityThresholds(t *testing.T) {
	end := navmesh.Vec3{10, 20, 5}
	for _, c := range []struct {
		name    string
		server  mmapPathAnswer
		offline navmesh.ServerPath
		want    string
	}{
		{name: "equal", server: answerAt(navmesh.PathNormal, 19, end), offline: offlineAt(navmesh.PathNormal, 19, end)},
		{name: "type differs", server: answerAt(navmesh.PathNormal, 19, end), offline: offlineAt(navmesh.PathIncomplete, 19, end), want: "type bits"},
		{name: "points two over", server: answerAt(navmesh.PathNormal, 21, end), offline: offlineAt(navmesh.PathNormal, 19, end)},
		{name: "points two under", server: answerAt(navmesh.PathNormal, 17, end), offline: offlineAt(navmesh.PathNormal, 19, end)},
		{name: "points three over", server: answerAt(navmesh.PathNormal, 22, end), offline: offlineAt(navmesh.PathNormal, 19, end), want: "point count"},
		{name: "points three under", server: answerAt(navmesh.PathNormal, 16, end), offline: offlineAt(navmesh.PathNormal, 19, end), want: "point count"},
		{name: "end exactly one yard", server: answerAt(navmesh.PathNormal, 19, navmesh.Vec3{11, 20, 5}), offline: offlineAt(navmesh.PathNormal, 19, end)},
		{name: "end over one yard", server: answerAt(navmesh.PathNormal, 19, navmesh.Vec3{11.01, 20, 5}), offline: offlineAt(navmesh.PathNormal, 19, end), want: "end XY"},
		{name: "end exactly three yards down", server: answerAt(navmesh.PathNormal, 19, navmesh.Vec3{10, 20, 8}), offline: offlineAt(navmesh.PathNormal, 19, end)},
		{name: "end over three yards down", server: answerAt(navmesh.PathNormal, 19, navmesh.Vec3{10, 20, 8.01}), offline: offlineAt(navmesh.PathNormal, 19, end), want: "end Z"},
		{name: "every reason, in order", server: answerAt(navmesh.PathIncomplete, 25, navmesh.Vec3{15, 20, 9}), offline: offlineAt(navmesh.PathNormal, 19, end),
			want: "type bits, point count, end XY, end Z"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := strings.Join(pathParityReasons(pathParityCompare(c.server, c.offline)), ", ")
			if got != c.want {
				t.Fatalf("reasons %q, want %q", got, c.want)
			}
		})
	}
}

func TestPathParityPlanHops(t *testing.T) {
	// A leg whose first point is a direct waypoint, then its `to`: the direct hop is skipped and the chain moves to
	// the waypoint, so the `to` hop starts there.
	p := &dungeon.Plan{
		Name: "fixture", Map: 389,
		Entrance: dungeon.Point{X: 0, Y: 0, Z: 0},
		Legs: []dungeon.Leg{{
			To:  dungeon.Point{X: 10, Y: 0, Z: 0},
			Via: []dungeon.Waypoint{{Point: dungeon.Point{X: 0, Y: 10, Z: 0}, Direct: true}},
		}},
	}
	hops := pathParityPlanHops(p)
	if len(hops) != 2 {
		t.Fatalf("%d hop(s), want 2: %+v", len(hops), hops)
	}
	if hops[0].Hop != "direct" || !strings.Contains(hops[0].Skip, "direct") || hops[0].From != p.Entrance {
		t.Fatalf("first hop %+v: want the direct waypoint from the entrance", hops[0])
	}
	if hops[1].Skip != "" || hops[1].From != (dungeon.Point{X: 0, Y: 10, Z: 0}) || hops[1].To != (dungeon.Point{X: 10, Y: 0, Z: 0}) {
		t.Fatalf("second hop %+v: want the path from the direct waypoint", hops[1])
	}

	// A hop inside the walker's 2 yd arrival radius is skipped and the chain does not move; a 2.5 yd hop is
	// sampled (the TortoiseBots run leader's 3 yd rule is not the Forever walker's).
	close := &dungeon.Plan{Entrance: dungeon.Point{X: 0, Y: 0, Z: 0},
		Legs: []dungeon.Leg{{To: dungeon.Point{X: 1, Y: 0, Z: 0}}}}
	hops = pathParityPlanHops(close)
	if len(hops) != 1 || hops[0].Skip == "" || !strings.Contains(hops[0].Skip, "arrival radius") {
		t.Fatalf("arrival hop %+v: want one skipped hop", hops)
	}
	near := &dungeon.Plan{Entrance: dungeon.Point{X: 0, Y: 0, Z: 0},
		Legs: []dungeon.Leg{{To: dungeon.Point{X: 2.5, Y: 0, Z: 0}}}}
	hops = pathParityPlanHops(near)
	if len(hops) != 1 || hops[0].Skip != "" {
		t.Fatalf("2.5 yd hop %+v: want it sampled", hops)
	}

	// check_skip and gm_cross are skipped too, and each moves the chain to its point.
	skips := &dungeon.Plan{Entrance: dungeon.Point{X: 0, Y: 0, Z: 0}, Legs: []dungeon.Leg{{
		To:  dungeon.Point{X: 40, Y: 0, Z: 0},
		Via: []dungeon.Waypoint{{Point: dungeon.Point{X: 0, Y: 20, Z: 0}, CheckSkip: "a gap"}, {Point: dungeon.Point{X: 0, Y: 30, Z: 0}, Direct: true, GMCross: true}},
	}}}
	hops = pathParityPlanHops(skips)
	if len(hops) != 3 {
		t.Fatalf("%d hop(s), want 3: %+v", len(hops), hops)
	}
	if hops[0].Hop != "check_skip" || hops[1].Hop != "gm_cross" {
		t.Fatalf("exempt hops %+v: want check_skip then gm_cross", hops[:2])
	}
	if hops[2].From != (dungeon.Point{X: 0, Y: 30, Z: 0}) {
		t.Fatalf("third hop starts at %+v, want the gm_cross point", hops[2].From)
	}
}

func TestPathParityListHops(t *testing.T) {
	hops, err := pathParityListHops([]string{"1,2,3>4,5,6", " -7 , 8 , 9 > 10 , 11 , 12 "})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(hops) != 2 || hops[0].From != (dungeon.Point{X: 1, Y: 2, Z: 3}) || hops[0].To != (dungeon.Point{X: 4, Y: 5, Z: 6}) ||
		hops[1].From != (dungeon.Point{X: -7, Y: 8, Z: 9}) || hops[0].Hop != "list" {
		t.Fatalf("hops %+v", hops)
	}
	if _, err := pathParityListHops([]string{"1,2,3"}); err == nil || !strings.Contains(err.Error(), "want X,Y,Z>X,Y,Z") {
		t.Fatalf("missing separator: %v", err)
	}
	if _, err := pathParityListHops([]string{"1,2>3,4,5"}); err == nil {
		t.Fatal("a two-value side was accepted")
	}
}

// fakePathParityServe is a scripted serve client: the status and the bot respond to the pass's own lines.
type fakePathParityServe struct {
	status  serveclient.Status
	self    serveclient.Unit
	bot     serveclient.Unit
	target  serveclient.GUID
	gmLines []string
	sent    []string
	events  []string
	cards   []serveclient.CommanderCard
	// answer is the `.mmap path` reply; empty answers the core's default fixture.
	answer []string
	// gmErrByPrefix fails a GM line with a prefix.
	gmErrByPrefix map[string]error
	// ignoreZ makes a move set only X and Y (the bot stays on its own floor).
	ignoreZ bool
}

func newFakePathParityServe() *fakePathParityServe {
	f := &fakePathParityServe{
		status: serveclient.Status{State: "online", Map: 389, GUID: "0x0000000000000001", X: 0, Y: 0, Z: 0},
		self:   serveclient.Unit{GUID: "0x0000000000000001", Name: "Keeper", Type: "player"},
		bot:    serveclient.Unit{GUID: "0x0000000000000002", Name: "Testbot", Type: "player", X: 0, Y: 0, Z: 0},
		cards: []serveclient.CommanderCard{{Lead: "Testbot", Bound: 1, Bots: 1,
			Members: []serveclient.CommanderMember{{Bot: "Testbot", Lead: true}}}},
		answer: mmapPathFixture("true", "19", "1", "2.000, 0.000, 0.000", "10.000, 0.000, 0.000", "10.000, 0.000, 0.000"),
	}
	return f
}

func (f *fakePathParityServe) Status(context.Context) (serveclient.Status, error) {
	return f.status, nil
}

func (f *fakePathParityServe) Unit(_ context.Context, guid, name string) (serveclient.Unit, error) {
	switch {
	case guid != "" && guid == string(f.self.GUID):
		u := f.self
		u.Target = f.target
		return u, nil
	case strings.EqualFold(name, f.bot.Name):
		return f.bot, nil
	}
	return serveclient.Unit{}, errors.New("no unit in view")
}

func (f *fakePathParityServe) GM(_ context.Context, text string) (serveclient.Command, error) {
	f.gmLines = append(f.gmLines, text)
	f.events = append(f.events, "gm "+text)
	for prefix, err := range f.gmErrByPrefix {
		if strings.HasPrefix(text, prefix) {
			return serveclient.Command{Sent: text}, err
		}
	}
	switch {
	case text == ".gm on":
		return serveclient.Command{Sent: text, Complete: true, Lines: []string{"GM Mode is ON"}}, nil
	case strings.HasPrefix(text, ".go xyz "):
		fs := strings.Fields(text)
		if len(fs) != 5 {
			return serveclient.Command{}, errors.New("bad .go xyz line")
		}
		var v [3]float32
		for i := range v {
			n, err := strconv32(fs[2+i])
			if err != nil {
				return serveclient.Command{}, err
			}
			v[i] = n
		}
		f.status.X, f.status.Y, f.status.Z = v[0], v[1], v[2]
		return serveclient.Command{Sent: text, Complete: true}, nil
	case text == ".mmap path":
		return serveclient.Command{Sent: text, Complete: true, Lines: f.answer}, nil
	}
	return serveclient.Command{Sent: text, Complete: true}, nil
}

func (f *fakePathParityServe) Commander(_ context.Context, p serveclient.CommanderParams) (serveclient.CommanderResult, error) {
	switch strings.ToLower(p.Op) {
	case "status":
		return serveclient.CommanderResult{Cards: f.cards}, nil
	case "cmd":
		if p.Verb != "move" || len(p.Args) < 3 || len(p.Args) > 4 {
			return serveclient.CommanderResult{}, errors.New("not a move")
		}
		var v [3]float32
		for i := range v {
			n, err := strconv32(p.Args[i])
			if err != nil {
				return serveclient.CommanderResult{}, err
			}
			v[i] = n
		}
		if f.ignoreZ {
			v[2] = f.bot.Z
		}
		f.bot.X, f.bot.Y, f.bot.Z = v[0], v[1], v[2]
		f.sent = append(f.sent, strings.Join(append([]string{".tb cmd " + p.Verb}, p.Args...), " "))
		f.events = append(f.events, "cmd "+strings.Join(p.Args, " "))
		return serveclient.CommanderResult{Self: "Keeper"}, nil
	}
	return serveclient.CommanderResult{}, errors.New("unsupported op")
}

func (f *fakePathParityServe) Target(_ context.Context, guid serveclient.GUID, _ string) (serveclient.Unit, error) {
	f.target = guid
	f.sent = append(f.sent, "target "+string(guid))
	f.events = append(f.events, "target")
	u := f.bot
	u.Target = guid
	return u, nil
}

func (f *fakePathParityServe) Bot(_ context.Context, line string, _ time.Duration) (serveclient.Command, error) {
	f.events = append(f.events, "bot "+line)
	if strings.HasPrefix(line, ".bot summon ") {
		f.bot.X, f.bot.Y, f.bot.Z = f.status.X, f.status.Y, f.status.Z
		return serveclient.Command{Sent: line, Complete: true, Lines: []string{"Testbot: coming to you"}}, nil
	}
	return serveclient.Command{Sent: line, Complete: true}, nil
}

func (f *fakePathParityServe) Close() {}

type fakePathParityPlanner struct {
	calls []struct {
		from, to navmesh.Vec3
		opts     navmesh.ForeverPathOptions
	}
	answer navmesh.ServerPath
	err    error
}

func (p *fakePathParityPlanner) ForeverServerPath(_ uint32, from, to navmesh.Vec3, o navmesh.ForeverPathOptions) (navmesh.ServerPath, error) {
	p.calls = append(p.calls, struct {
		from, to navmesh.Vec3
		opts     navmesh.ForeverPathOptions
	}{from, to, o})
	return p.answer, p.err
}

func (p *fakePathParityPlanner) Close() {}

func strconv32(s string) (float32, error) {
	v, err := strconv.ParseFloat(s, 32)
	return float32(v), err
}

// usePathParityFakes injects the scripted client and planner for one test.
func usePathParityFakes(t *testing.T, c pathParityClient, p pathParityPlanner) {
	t.Helper()
	oldOpen, oldPlanner, oldPoll := pathParityOpen, pathParityOpenPlanner, pathParityPoll
	pathParityOpen = func(string) (pathParityClient, error) { return c, nil }
	pathParityOpenPlanner = func(string, map[uint32]uint32) pathParityPlanner { return p }
	pathParityPoll = time.Millisecond
	t.Cleanup(func() { pathParityOpen, pathParityOpenPlanner, pathParityPoll = oldOpen, oldPlanner, oldPoll })
}

func runPathParityCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut strings.Builder
	code = foreverPathParityCmd(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestForeverPathParityRefusesNonGM(t *testing.T) {
	f := newFakePathParityServe()
	f.gmErrByPrefix = map[string]error{".gm on": errors.New("world: the account is not a GM: the server said \".gm\" as ordinary say chat")}
	usePathParityFakes(t, f, &fakePathParityPlanner{})
	out := filepath.Join(t.TempDir(), "parity.json")

	code, _, errOut := runPathParityCLI(t, "--slot", "slot", "--navmesh", "mmaps", "--out", out,
		"--hop", "0,0,0>10,0,0", "--map", "389")
	if code != exitWorld {
		t.Fatalf("exit %d, want %d (stderr %q)", code, exitWorld, errOut)
	}
	if !strings.Contains(errOut, "not a GM session") {
		t.Fatalf("stderr %q: want the not-a-GM refusal", errOut)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("a refused session wrote a record: %v", err)
	}
	for _, line := range f.gmLines {
		if strings.Contains(line, ".mmap") {
			t.Fatalf("the refused session sent %q", line)
		}
	}
}

func TestForeverPathParityRefusesAnotherMap(t *testing.T) {
	f := newFakePathParityServe()
	f.status.Map = 1
	usePathParityFakes(t, f, &fakePathParityPlanner{})
	out := filepath.Join(t.TempDir(), "parity.json")

	code, _, errOut := runPathParityCLI(t, "--slot", "slot", "--navmesh", "mmaps", "--out", out,
		"--hop", "0,0,0>10,0,0", "--map", "389")
	if code != exitWorld || !strings.Contains(errOut, "enter the instance first") {
		t.Fatalf("exit %d stderr %q: want the wrong-map refusal", code, errOut)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("a refused session wrote a record: %v", err)
	}
}

func TestForeverPathParityPasses(t *testing.T) {
	f := newFakePathParityServe()
	planner := &fakePathParityPlanner{answer: offlineAt(navmesh.PathNormal, 19, navmesh.Vec3{10, 0, 0})}
	usePathParityFakes(t, f, planner)
	out := filepath.Join(t.TempDir(), "parity.json")

	code, stdout, errOut := runPathParityCLI(t, "--slot", "slot", "--navmesh", "mmaps", "--out", out,
		"--hop", "2,0,0>10,0,0", "--map", "389")
	if code != exitOK {
		t.Fatalf("exit %d (stderr %q, stdout %q)", code, errOut, stdout)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	var rec pathParityRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("record JSON: %v", err)
	}
	if len(rec.Hops) != 1 || rec.Hops[0].Verdict != pathParityPass || rec.Summary.Passed != 1 || !rec.Summary.Pass {
		t.Fatalf("record %+v: want one passing hop", rec)
	}
	if rec.Summary.Thresholds.PointsSlack != 2 || rec.Summary.Thresholds.EndXYYd != 1 || rec.Summary.Thresholds.EndZYd != 3 {
		t.Fatalf("thresholds %+v", rec.Summary.Thresholds)
	}
	if len(planner.calls) != 1 || planner.calls[0].from != (navmesh.Vec3{2, 0, 0}) || planner.calls[0].to != (navmesh.Vec3{10, 0, 0}) {
		t.Fatalf("offline calls %+v: want the answer's own endpoints", planner.calls)
	}
	// The selection must precede the query: the server reads the selected unit, not whatever was there before.
	selectAt, pathAt := -1, -1
	for i, e := range f.events {
		switch e {
		case "target":
			selectAt = i
		case "gm .mmap path":
			pathAt = i
		}
	}
	if selectAt < 0 || pathAt < 0 || selectAt > pathAt {
		t.Fatalf("events %v: want the selection before the query", f.events)
	}
	if !strings.Contains(stdout, "path-parity: PASS") {
		t.Fatalf("stdout %q: want PASS", stdout)
	}
}

// newFakeParityRun builds a pass around the scripted client for the live tests.
func newFakeParityRun(t *testing.T, f *fakePathParityServe, planner pathParityPlanner) *pathParityRun {
	t.Helper()
	usePathParityFakes(t, f, planner)
	return &pathParityRun{c: f, planner: planner, mapID: 389, botWanted: "Testbot", arrive: 1.0,
		moveBy: 500 * time.Millisecond, logf: func(string, ...any) {}}
}

func newParityRecord() pathParityRecord {
	return pathParityRecord{V: 1, Map: 389, SlopeCoefficient: 0, SourceBudgets: "bot",
		Summary: pathParitySummary{Thresholds: pathParityThresholds{TypeBits: "equal", PointsSlack: 2, EndXYYd: 1, EndZYd: 3}}}
}

func TestPathParityCrossingPlacement(t *testing.T) {
	f := newFakePathParityServe()
	f.answer = mmapPathFixture("true", "19", "1", "5.000, 0.000, 0.000", "20.000, 0.000, 0.000", "20.000, 0.000, 0.000")
	run := newFakeParityRun(t, f, &fakePathParityPlanner{answer: offlineAt(navmesh.PathNormal, 19, navmesh.Vec3{20, 0, 0})})
	specs := []pathParityHopSpec{
		{From: dungeon.Point{X: 0, Y: 0, Z: 0}, To: dungeon.Point{X: 5, Y: 0, Z: 0}, Hop: "direct", Part: "via 1",
			Skip: "a direct waypoint: the run walks the straight line and plans no path"},
		{From: dungeon.Point{X: 5, Y: 0, Z: 0}, To: dungeon.Point{X: 20, Y: 0, Z: 0}, Hop: "path", Part: "to"},
	}
	rec := newParityRecord()
	if err := run.run(context.Background(), specs, &rec); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(rec.Hops) != 2 || rec.Hops[0].Verdict != pathParitySkipped || rec.Hops[1].Verdict != pathParityPass {
		t.Fatalf("hops %+v: want a skipped direct hop then a pass", rec.Hops)
	}
	direct := false
	for _, e := range f.events {
		if e == "cmd 5 0 0 direct" {
			direct = true
		}
	}
	if !direct {
		t.Fatalf("events %v: the direct crossing was not walked with the direct word", f.events)
	}
}

func TestPathParityGmCrossSummonsTheBot(t *testing.T) {
	f := newFakePathParityServe()
	f.answer = mmapPathFixture("true", "19", "1", "5.000, 5.000, 0.000", "20.000, 0.000, 0.000", "20.000, 0.000, 0.000")
	run := newFakeParityRun(t, f, &fakePathParityPlanner{answer: offlineAt(navmesh.PathNormal, 19, navmesh.Vec3{20, 0, 0})})
	specs := []pathParityHopSpec{
		{From: dungeon.Point{X: 0, Y: 0, Z: 0}, To: dungeon.Point{X: 5, Y: 5, Z: 0}, Hop: "gm_cross", Part: "via 1", Skip: "a gm_cross hop"},
		{From: dungeon.Point{X: 5, Y: 5, Z: 0}, To: dungeon.Point{X: 20, Y: 0, Z: 0}, Hop: "path", Part: "to"},
	}
	rec := newParityRecord()
	if err := run.run(context.Background(), specs, &rec); err != nil {
		t.Fatalf("run: %v", err)
	}
	summoned := false
	for _, e := range f.events {
		if e == "bot .bot summon Testbot" {
			summoned = true
		}
	}
	if !summoned {
		t.Fatalf("events %v: the gm_cross did not summon the bot", f.events)
	}
	if len(rec.Hops) != 2 || rec.Hops[1].Verdict != pathParityPass {
		t.Fatalf("hops %+v: want the hop after the crossing sampled", rec.Hops)
	}
}

func TestPathParityWrongFloorIsNotRun(t *testing.T) {
	f := newFakePathParityServe()
	f.ignoreZ = true
	run := newFakeParityRun(t, f, &fakePathParityPlanner{answer: offlineAt(navmesh.PathNormal, 19, navmesh.Vec3{10, 0, 10})})
	run.moveBy = 40 * time.Millisecond
	specs := []pathParityHopSpec{{From: dungeon.Point{X: 2, Y: 0, Z: 10}, To: dungeon.Point{X: 10, Y: 0, Z: 10}, Hop: "path", Part: "to"}}
	rec := newParityRecord()
	if err := run.run(context.Background(), specs, &rec); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(rec.Hops) != 1 || rec.Hops[0].Verdict != pathParityNotRun || len(rec.Hops[0].Reasons) == 0 ||
		!strings.Contains(rec.Hops[0].Reasons[0], "in Z") {
		t.Fatalf("hop %+v: want the wrong-floor bot not run", rec.Hops)
	}
}

func TestPathParityEndpointDriftIsNotRun(t *testing.T) {
	f := newFakePathParityServe()
	f.answer = mmapPathFixture("true", "19", "1", "2.000, 0.000, 0.000", "10.000, 0.000, 20.000", "10.000, 0.000, 20.000")
	run := newFakeParityRun(t, f, &fakePathParityPlanner{answer: offlineAt(navmesh.PathNormal, 19, navmesh.Vec3{10, 0, 20})})
	specs := []pathParityHopSpec{{From: dungeon.Point{X: 2, Y: 0, Z: 0}, To: dungeon.Point{X: 10, Y: 0, Z: 0}, Hop: "path", Part: "to"}}
	rec := newParityRecord()
	if err := run.run(context.Background(), specs, &rec); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(rec.Hops) != 1 || rec.Hops[0].Verdict != pathParityNotRun || rec.Hops[0].EndDriftZ != 20 {
		t.Fatalf("hop %+v: want the drifted end not run", rec.Hops)
	}
	if !strings.Contains(strings.Join(rec.Hops[0].Reasons, " "), "allowed") {
		t.Fatalf("reasons %v: want the drift named", rec.Hops[0].Reasons)
	}
}

func TestForeverPathParityRefusesSeveralBoundLeads(t *testing.T) {
	f := newFakePathParityServe()
	f.cards = []serveclient.CommanderCard{
		{Lead: "Testbot", Bound: 1, Members: []serveclient.CommanderMember{{Bot: "Testbot", Lead: true}}},
		{Lead: "Otherbot", Bound: 1, Members: []serveclient.CommanderMember{{Bot: "Otherbot", Lead: true}}},
	}
	usePathParityFakes(t, f, &fakePathParityPlanner{})
	out := filepath.Join(t.TempDir(), "parity.json")
	code, _, errOut := runPathParityCLI(t, "--slot", "slot", "--navmesh", "mmaps", "--out", out,
		"--hop", "0,0,0>10,0,0", "--map", "389", "--bot", "Testbot")
	if code != exitWorld || !strings.Contains(errOut, "one bound bot party") {
		t.Fatalf("exit %d stderr %q: want the several-leads refusal", code, errOut)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("a refused session wrote a record: %v", err)
	}
}

func TestForeverPathParitySelectionMismatchIsNotRun(t *testing.T) {
	f := newFakePathParityServe()
	f.answer = mmapPathFixture("true", "19", "1", "2.000, 0.000, 0.000", "10.000, 0.000, 0.000", "10.000, 0.000, 0.000")
	f.answer[1] = "Keeper's path to Keeper:" // the core's fallback: no resolvable selection
	usePathParityFakes(t, f, &fakePathParityPlanner{answer: offlineAt(navmesh.PathNormal, 19, navmesh.Vec3{10, 0, 0})})
	out := filepath.Join(t.TempDir(), "parity.json")

	code, _, _ := runPathParityCLI(t, "--slot", "slot", "--navmesh", "mmaps", "--out", out,
		"--hop", "2,0,0>10,0,0", "--map", "389")
	if code == exitOK {
		t.Fatal("a fallback selection passed")
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	var rec pathParityRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("record JSON: %v", err)
	}
	if len(rec.Hops) != 1 || rec.Hops[0].Verdict != pathParityNotRun || len(rec.Hops[0].Reasons) == 0 ||
		!strings.Contains(rec.Hops[0].Reasons[0], "selection did not stick") {
		t.Fatalf("record %+v: want the hop not run for the selection", rec)
	}
	if rec.Summary.Pass || rec.Summary.NotRun != 1 {
		t.Fatalf("summary %+v: an unsampled hop must not pass", rec.Summary)
	}
}
