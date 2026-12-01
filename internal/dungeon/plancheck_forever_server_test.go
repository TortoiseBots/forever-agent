package dungeon

import (
	"errors"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/navmesh"
)

// foreverServerNav is a fakeNav whose ForeverCore query answers a fixed ServerPath: the plan check then runs its
// ForeverServerQuerier branch on a plan whose offline walk is complete.
type foreverServerNav struct {
	fakeNav
	sp    navmesh.ServerPath
	err   error
	calls int
}

func (n *foreverServerNav) ForeverServerPath(_ uint32, _, _ navmesh.Vec3) (navmesh.ServerPath, error) {
	n.calls++
	return n.sp, n.err
}

// foreverServerPlan is a one-leg plan from (0,0,0) to (10,0,0): its offline walk is complete, so the Forever query runs.
func foreverServerPlan() *Plan {
	return &Plan{Name: "t", Map: 1, Entrance: Point{X: 0, Y: 0, Z: 0},
		Legs: []Leg{{Name: "a", To: Point{X: 10, Y: 0, Z: 0}}}}
}

func foreverServerCheck(t *testing.T, sp navmesh.ServerPath, strict bool) (*PlanCheck, *foreverServerNav) {
	t.Helper()
	nav := &foreverServerNav{sp: sp}
	res, err := CheckPlanWith(foreverServerPlan(), nav, CheckOptions{ServerStrict: strict})
	if err != nil {
		t.Fatal(err)
	}
	if nav.calls != 1 {
		t.Fatalf("ForeverServerPath called %d times, want 1", nav.calls)
	}
	return res, nav
}

// TestPlanCheckForeverServerFindingKinds pins the three findings ForeverCore's own answer makes, each a warning that
// names the point and the distance and leaves the plan's exit code alone:
//   - server partial: an INCOMPLETE path ends short of the row;
//   - server nopath: the query has no corridor at all;
//   - server end off: a complete path ends over MaxMoveEndOffset (5 yd) from the row.
func TestPlanCheckForeverServerFindingKinds(t *testing.T) {
	cases := []struct {
		name, reason, part string
		sp                 navmesh.ServerPath
		wants              []string
	}{
		{"partial", ReasonServerPartial, "to",
			navmesh.ServerPath{Type: navmesh.PathIncomplete, Points: []navmesh.Vec3{{0, 0, 0}, {6, 0, 0}}, ActualEnd: navmesh.Vec3{6, 0, 0}},
			[]string{"INCOMPLETE", "6.0 0.0 0.0", "4.0 yd short", "`cmd move` ok"}},
		{"nopath", ReasonServerNoPath, "to",
			navmesh.ServerPath{Type: navmesh.PathNoPath, Points: []navmesh.Vec3{{0, 0, 0}, {10, 0, 0}}, ActualEnd: navmesh.Vec3{0, 0, 0}},
			[]string{"NOPATH", "0.0 0.0 0.0", "10.0 yd from the row", "`cmd move` unreachable"}},
		{"end off", ReasonServerEndOff, "to",
			navmesh.ServerPath{Type: navmesh.PathNormal, Points: []navmesh.Vec3{{0, 0, 0}, {20, 0, 0}}, ActualEnd: navmesh.Vec3{20, 0, 0}},
			[]string{"complete path", "20.0 0.0 0.0", "10.0 yd from the row", "`cmd move` off-mesh"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, _ := foreverServerCheck(t, tc.sp, false)
			if !res.OK() {
				t.Fatalf("issues %+v, want none: a Forever finding is a warning by default", res.Issues)
			}
			if len(res.Warnings) != 1 {
				t.Fatalf("warnings %+v, want one", res.Warnings)
			}
			w := res.Warnings[0]
			if w.Reason != tc.reason || w.Part != tc.part || w.Point != (Point{X: 10, Y: 0, Z: 0}) {
				t.Fatalf("warning %+v, want %q on %q at the row's point", w, tc.reason, tc.part)
			}
			for _, want := range tc.wants {
				if !strings.Contains(w.Detail, want) {
					t.Fatalf("detail %q does not name %q", w.Detail, want)
				}
			}
		})
	}
}

// TestPlanCheckForeverServerStrictFailsTheCheck: --server-strict turns the same answer into a failing issue, so the
// check exits 11; without it the plan still passes.
func TestPlanCheckForeverServerStrictFailsTheCheck(t *testing.T) {
	sp := navmesh.ServerPath{Type: navmesh.PathIncomplete, ActualEnd: navmesh.Vec3{6, 0, 0}}
	res, _ := foreverServerCheck(t, sp, true)
	if len(res.Issues) != 1 || res.Issues[0].Reason != ReasonServerPartial {
		t.Fatalf("issues %+v, want one server partial under ServerStrict", res.Issues)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("warnings %+v, want none under ServerStrict", res.Warnings)
	}
	if !strings.Contains(res.Issues[0].Detail, "4.0 yd short") {
		t.Fatalf("issue detail %q does not name the distance", res.Issues[0].Detail)
	}
}

// TestPlanCheckForeverServerCleanAnswerAddsNothing: a complete path to the row makes no finding.
func TestPlanCheckForeverServerCleanAnswerAddsNothing(t *testing.T) {
	res, _ := foreverServerCheck(t, navmesh.ServerPath{Type: navmesh.PathNormal, ActualEnd: navmesh.Vec3{10, 0, 0}}, false)
	if len(res.Issues) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("issues %+v warnings %+v, want none", res.Issues, res.Warnings)
	}
}

// TestPlanCheckForeverServerQueryFailureIsAdvisory: ForeverServerPath loads one tile further than the offline walk may
// need (Plan stops at a 1-tile margin when its path is whole), so a tile only the replay reads can be unreadable. The
// offline answer then still stands, with the "server query failed" warning; ServerStrict fails the hop instead, because
// its server answer is unproven.
func TestPlanCheckForeverServerQueryFailureIsAdvisory(t *testing.T) {
	nav := &foreverServerNav{err: errors.New("navmesh: broken tile")}
	res, err := CheckPlanWith(foreverServerPlan(), nav, CheckOptions{})
	if err != nil {
		t.Fatalf("a replay that cannot answer aborted the check: %v", err)
	}
	if !res.OK() || len(res.Warnings) != 1 || res.Warnings[0].Reason != ReasonServerQueryFailed {
		t.Fatalf("issues %+v warnings %+v, want the one advisory warning", res.Issues, res.Warnings)
	}
	if !strings.Contains(res.Warnings[0].Detail, "broken tile") {
		t.Fatalf("detail %q does not name the failure", res.Warnings[0].Detail)
	}
	strict := &foreverServerNav{err: errors.New("navmesh: broken tile")}
	res, err = CheckPlanWith(foreverServerPlan(), strict, CheckOptions{ServerStrict: true})
	if err != nil {
		t.Fatalf("the strict check returned an error: %v", err)
	}
	if len(res.Issues) != 1 || res.Issues[0].Reason != ReasonServerQueryFailed {
		t.Fatalf("issues %+v, want server query failed under ServerStrict", res.Issues)
	}
}

// TestPlanCheckForeverArrivalRadiusKeepsTheOfflineCursor: a hop inside the 3-yd arrival radius sends no
// order and no query, but the check's cursor still advances to the row (a Forever finding never moves the
// party): the next leg's hop is measured from that row, as it was before the replay existed. A hop 2 yd from
// the entrance, then a leg whose offline path is blocked only from that point, pins the cursor.
func TestPlanCheckForeverArrivalRadiusKeepsTheOfflineCursor(t *testing.T) {
	plan := &Plan{Name: "t", Map: 1, Entrance: Point{X: 0, Y: 0, Z: 0},
		Legs: []Leg{{Name: "a", To: Point{X: 2, Y: 0, Z: 0}}, {Name: "b", To: Point{X: 20, Y: 0, Z: 0}}}}
	nav := &foreverServerNav{fakeNav: fakeNav{block: func(from, to Point) bool {
		return from == (Point{X: 2, Y: 0, Z: 0}) && to == (Point{X: 20, Y: 0, Z: 0})
	}}}
	res, err := CheckPlanWith(plan, nav, CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if nav.calls != 0 {
		t.Fatalf("ForeverServerPath called %d times, want 0 (the hop is inside the arrival radius)", nav.calls)
	}
	if len(res.Issues) != 1 || res.Issues[0].Reason != ReasonUnreachable || res.Issues[0].Leg != 1 {
		t.Fatalf("issues %+v, want the offline unreachable of leg 1's hop from (2,0,0)", res.Issues)
	}
}
