package navmesh

// ForeverServerPath on synthetic Forever tiles: the smooth corridor, the far-from-poly clamp, a
// partial corridor, the no-poly shortcut, a missing goal tile, the budgets, one polygon, the slope
// cost, and the format refusals.

import (
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/navmesh/navfixture"
)

func testForeverPath(t *testing.T, p *Planner, mapID uint32, from, to Vec3, o ForeverPathOptions) ServerPath {
	t.Helper()
	sp, err := p.ForeverServerPath(mapID, from, to, o)
	if err != nil {
		t.Fatalf("ForeverServerPath(%s -> %s): %v", fmtVec(from), fmtVec(to), err)
	}
	return sp
}

// TestForeverServerPathStraightCorridor is test 1: a normal type, 4-yd smooth steps (at most 4.3 yd
// between points), the start first and the goal last.
func TestForeverServerPathStraightCorridor(t *testing.T) {
	dir := navfixture.WriteForeverDir(t, 70, navfixture.LCorridor(0), nil)
	p := NewForeverPlanner(dir, nil)
	defer p.Close()
	from, to := Vec3{12, 12, 0}, Vec3{48, 48, 0}
	sp := testForeverPath(t, p, 70, from, to, ForeverPathOptions{})
	if sp.Type != PathNormal {
		t.Fatalf("type 0x%02x, want normal", sp.Type)
	}
	if len(sp.Points) < 2 {
		t.Fatalf("points %v", sp.Points)
	}
	if d := dist3D(sp.Points[0], from); d > 0.01 {
		t.Fatalf("first point %s is %.2f yd from the start", fmtVec(sp.Points[0]), d)
	}
	if d := dist3D(sp.Points[len(sp.Points)-1], to); d > 0.01 {
		t.Fatalf("last point %s is %.2f yd from the goal", fmtVec(sp.Points[len(sp.Points)-1]), d)
	}
	for i := 1; i < len(sp.Points); i++ {
		if d := dist3D(sp.Points[i-1], sp.Points[i]); d > 4.0+0.3 {
			t.Fatalf("points %d and %d are %.2f yd apart", i-1, i, d)
		}
	}
	if sp.Polys < 2 {
		t.Fatalf("polygons %d", sp.Polys)
	}
	if d := dist3D(sp.ActualEnd, to); d > 0.01 {
		t.Fatalf("actual end %s is %.2f yd from the goal", fmtVec(sp.ActualEnd), d)
	}
}

// TestForeverServerPathFarAboveTheFloor is test 2: a goal 10 yd over its polygon is found by the wide
// box, clamped to the polygon's surface and flagged INCOMPLETE|FARFROMPOLY_END.
func TestForeverServerPathFarAboveTheFloor(t *testing.T) {
	dir := navfixture.WriteForeverDir(t, 71, []navfixture.Poly{navfixture.Square(20, 20, 40, 40, 0)}, nil)
	p := NewForeverPlanner(dir, nil)
	defer p.Close()
	sp := testForeverPath(t, p, 71, Vec3{30, 30, 0}, Vec3{30, 30, 10}, ForeverPathOptions{})
	if sp.Type&PathIncomplete == 0 || sp.Type&PathFarFromPolyEnd == 0 {
		t.Fatalf("type 0x%02x, want incomplete|far_from_poly_end", sp.Type)
	}
	if sp.Type&PathNoPath != 0 {
		t.Fatalf("type 0x%02x has nopath", sp.Type)
	}
	if d := dist3D(sp.ActualEnd, Vec3{30, 30, 0}); d > 0.1 {
		t.Fatalf("actual end %s is %.2f yd from the goal polygon", fmtVec(sp.ActualEnd), d)
	}
	if sp.EndDist < 9.9 || sp.EndDist > 10.1 {
		t.Fatalf("end distance %.2f, want 10", sp.EndDist)
	}
	if sp.StartDist > 0.01 {
		t.Fatalf("start distance %.2f", sp.StartDist)
	}
	if len(sp.Points) != 2 {
		t.Fatalf("%d points, want the 2-point shortcut pattern", len(sp.Points))
	}
}

// TestForeverServerPathTwoIslands is test 3: the corridor ends on the start island and the type is
// INCOMPLETE.
func TestForeverServerPathTwoIslands(t *testing.T) {
	island := func(x0, y0 float32) []navfixture.Poly {
		return []navfixture.Poly{
			navfixture.Square(x0, y0, x0+10, y0+10, 0),
			navfixture.Square(x0+10, y0, x0+20, y0+10, 0),
			navfixture.Square(x0, y0+10, x0+10, y0+20, 0),
			navfixture.Square(x0+10, y0+10, x0+20, y0+20, 0),
		}
	}
	dir := navfixture.WriteForeverDir(t, 72, append(island(0, 0), island(40, 0)...), nil)
	p := NewForeverPlanner(dir, nil)
	defer p.Close()
	sp := testForeverPath(t, p, 72, Vec3{5, 5, 0}, Vec3{55, 10, 0}, ForeverPathOptions{})
	if sp.Type&PathIncomplete == 0 || sp.Type&PathNoPath != 0 {
		t.Fatalf("type 0x%02x, want incomplete", sp.Type)
	}
	if sp.ActualEnd[0] > 20.5 {
		t.Fatalf("actual end %s is not on the start island", fmtVec(sp.ActualEnd))
	}
}

// TestForeverServerPathNoPolygonAtTheStart is test 4: NOPATH with the 2-point shortcut, and no error.
func TestForeverServerPathNoPolygonAtTheStart(t *testing.T) {
	dir := navfixture.WriteForeverDir(t, 73, []navfixture.Poly{navfixture.Square(10, 10, 30, 30, 0)}, nil)
	p := NewForeverPlanner(dir, nil)
	defer p.Close()
	from, to := Vec3{500, 500, 0}, Vec3{20, 20, 0}
	sp, err := p.ForeverServerPath(73, from, to, ForeverPathOptions{})
	if err != nil {
		t.Fatalf("a start off the mesh is an answer, not an error: %v", err)
	}
	if sp.Type != PathNoPath {
		t.Fatalf("type 0x%02x, want nopath", sp.Type)
	}
	if len(sp.Points) != 2 || dist3D(sp.Points[0], from) > 0.01 || dist3D(sp.Points[1], to) > 0.01 {
		t.Fatalf("points %v, want the start and the goal", sp.Points)
	}
	if sp.Polys != 0 {
		t.Fatalf("polygons %d", sp.Polys)
	}
}

// TestForeverServerPathMissingGoalTile is test 5: a goal in a tile the folder lacks is
// NORMAL|NOT_USING_PATH with the 2-point shortcut.
func TestForeverServerPathMissingGoalTile(t *testing.T) {
	dir := navfixture.WriteForeverDir(t, 74, navfixture.LCorridor(0), nil)
	p := NewForeverPlanner(dir, nil)
	defer p.Close()
	from, to := Vec3{12, 12, 0}, Vec3{600, 12, 0}
	sp := testForeverPath(t, p, 74, from, to, ForeverPathOptions{})
	if sp.Type != PathNormal|PathNotUsingPath {
		t.Fatalf("type 0x%02x, want 0x11", sp.Type)
	}
	if len(sp.Points) != 2 || dist3D(sp.Points[1], to) > 0.01 {
		t.Fatalf("points %v, want the start and the goal", sp.Points)
	}
	if sp.Polys != 0 {
		t.Fatalf("polygons %d", sp.Polys)
	}
}

// TestForeverServerPathBudgets is test 6: a 478-yd corridor of 120 polygons is INCOMPLETE for a real
// player (the 74-polygon budget, and the 74-point smooth budget truncates it) with a real end, while a
// bot player's 512 budgets keep it NORMAL.
func TestForeverServerPathBudgets(t *testing.T) {
	var polys []navfixture.Poly
	for i := range 120 {
		x0 := float32(10 + 4*i)
		polys = append(polys, navfixture.Square(x0, 10, x0+4, 14, 0))
	}
	dir := navfixture.WriteForeverDir(t, 75, polys, nil)
	p := NewForeverPlanner(dir, nil)
	defer p.Close()
	from, to := Vec3{12, 12, 0}, Vec3{488, 12, 0}

	real := testForeverPath(t, p, 75, from, to, ForeverPathOptions{RealPlayer: true})
	if real.Type&PathIncomplete == 0 || real.Type&PathNoPath != 0 {
		t.Fatalf("real player type 0x%02x, want incomplete", real.Type)
	}
	if d := dist3D(real.ActualEnd, from); d <= 16 {
		t.Fatalf("real player end %s is %.1f yd from the start, want over 16", fmtVec(real.ActualEnd), d)
	}
	bot := testForeverPath(t, p, 75, from, to, ForeverPathOptions{})
	if bot.Type != PathNormal {
		t.Fatalf("bot type 0x%02x, want normal", bot.Type)
	}
	if d := dist3D(bot.Points[len(bot.Points)-1], to); d > 0.01 {
		t.Fatalf("bot end %s is %.2f yd from the goal", fmtVec(bot.Points[len(bot.Points)-1]), d)
	}
}

// TestForeverServerPathPointBudgetKeepsTheType pins the source's point-budget rule
// (PathGenerator.cpp:1698-1727): when the CORRIDOR was found whole and only the smooth point budget runs
// out with more than 16 yd of progress, FindSmoothPath trims one point and returns DT_SUCCESS, so
// BuildPointPath never reaches its INCOMPLETE branch and the type stays NORMAL with a short ActualEnd.
func TestForeverServerPathPointBudgetKeepsTheType(t *testing.T) {
	dir := navfixture.WriteForeverDir(t, 76, []navfixture.Poly{
		navfixture.Square(10, 10, 170, 14, 0),
		navfixture.Square(170, 10, 330, 14, 0),
		navfixture.Square(330, 10, 490, 14, 0),
	}, nil)
	p := NewForeverPlanner(dir, nil)
	defer p.Close()
	from, to := Vec3{12, 12, 0}, Vec3{488, 12, 0}
	sp := testForeverPath(t, p, 76, from, to, ForeverPathOptions{RealPlayer: true})
	if sp.Type != PathNormal {
		t.Fatalf("type 0x%02x, want normal (the source keeps the poly path's type)", sp.Type)
	}
	if d := dist3D(sp.ActualEnd, from); d <= 16 || d > 400 {
		t.Fatalf("actual end %s is %.1f yd from the start, want a truncated path", fmtVec(sp.ActualEnd), d)
	}
	if len(sp.Points) != 73 {
		t.Fatalf("%d points, want 73 (the 74-point budget minus the trimmed one)", len(sp.Points))
	}
}

// TestForeverServerPathSamePolygon is test 7: a short hop in one polygon is NORMAL with 2 points.
func TestForeverServerPathSamePolygon(t *testing.T) {
	dir := navfixture.WriteForeverDir(t, 77, []navfixture.Poly{navfixture.Square(0, 0, 20, 20, 0)}, nil)
	p := NewForeverPlanner(dir, nil)
	defer p.Close()
	sp := testForeverPath(t, p, 77, Vec3{5, 5, 0}, Vec3{7, 5, 0}, ForeverPathOptions{})
	if sp.Type != PathNormal {
		t.Fatalf("type 0x%02x, want normal", sp.Type)
	}
	if len(sp.Points) != 2 {
		t.Fatalf("%d points, want 2: %v", len(sp.Points), sp.Points)
	}
	if sp.Polys != 1 {
		t.Fatalf("polygons %d", sp.Polys)
	}
}

// TestForeverServerPathSlope is test 8: of a short steep ramp and a longer flat detour, the slope cost
// off takes the ramp and a coefficient of 1.0 takes the flat route.
func TestForeverServerPathSlope(t *testing.T) {
	dir := navfixture.WriteForeverDir(t, 78, slopeFixture(), nil)
	p := NewForeverPlanner(dir, nil)
	defer p.Close()
	from, to := Vec3{12, 12, 0}, Vec3{54, 12, 0}

	flat := testForeverPath(t, p, 78, from, to, ForeverPathOptions{})
	if flat.Type != PathNormal {
		t.Fatalf("slope 0 type 0x%02x", flat.Type)
	}
	if maxZ := maxPointZ(flat.Points); maxZ < 8 {
		t.Fatalf("slope 0 highest point z %.1f, want the ramp", maxZ)
	}

	steep := testForeverPath(t, p, 78, from, to, ForeverPathOptions{SlopeCoefficient: 1.0})
	if steep.Type != PathNormal {
		t.Fatalf("slope 1 type 0x%02x", steep.Type)
	}
	if maxZ := maxPointZ(steep.Points); maxZ > 1 {
		t.Fatalf("slope 1 highest point z %.1f, want the flat route", maxZ)
	}
	minY := steep.Points[0][1]
	for _, q := range steep.Points {
		if q[1] < minY {
			minY = q[1]
		}
	}
	if minY > 6 {
		t.Fatalf("slope 1 lowest y %.1f, want the detour below y 6", minY)
	}
	if d := dist3D(steep.Points[len(steep.Points)-1], to); d > 0.01 {
		t.Fatalf("slope 1 end %s is %.2f yd from the goal", fmtVec(steep.Points[len(steep.Points)-1]), d)
	}
}

// slopeFixture is a start pad at (12,12), a goal pad at (54,12), a steep 8-cell ramp between them
// (rising 4 yd per 4-yd cell to a 16-yd peak, a portal cost of about 56) and a flat detour below y -2
// whose portal midpoints cost about 62: with the slope cost off the ramp wins, with 1.0 the ramp costs
// about 76 and the flat route wins. The connectors share the pads' full 8-yd edges.
func slopeFixture() []navfixture.Poly {
	ps := []navfixture.Poly{
		navfixture.Square(10, 10, 18, 18, 0),
		navfixture.Square(50, 10, 58, 18, 0),
	}
	heights := [9]float32{0, 4, 8, 12, 16, 12, 8, 4, 0}
	for i := range 8 {
		x0 := float32(18 + 4*i)
		ps = append(ps, navfixture.Poly{
			{x0, 10, heights[i]},
			{x0 + 4, 10, heights[i+1]},
			{x0 + 4, 18, heights[i+1]},
			{x0, 18, heights[i]},
		})
	}
	// The flat detour: two 8-yd connectors and a 48-yd corridor below y 2.
	ps = append(ps, navfixture.Poly{{10, 2, 0}, {18, 2, 0}, {18, 10, 0}, {10, 10, 0}})
	for x0 := float32(10); x0 < 58; x0 += 8 {
		ps = append(ps, navfixture.Poly{{x0, -2, 0}, {x0 + 8, -2, 0}, {x0 + 8, 2, 0}, {x0, 2, 0}})
	}
	ps = append(ps, navfixture.Poly{{50, 2, 0}, {58, 2, 0}, {58, 10, 0}, {50, 10, 0}})
	return ps
}

func maxPointZ(pts []Vec3) float32 {
	best := float32(-1e30)
	for _, q := range pts {
		best = max(best, q[2])
	}
	return best
}

// TestForeverServerPathAvoidsMagma pins PathGenerator::CreateFilter's player area costs
// (PathGenerator.cpp:1258-1265): NAV_AREA_MAGMA_SLIME costs 10.0, so a lava corridor is not a shortcut
// worth taking when a ground detour exists. The magma corridor is about 40 yd long; the flat detour round
// it is about 54 yd, so at the old cost of 1.0 the query cut straight across the lava.
func TestForeverServerPathAvoidsMagma(t *testing.T) {
	polys := []navfixture.Poly{
		navfixture.Square(10, 10, 18, 18, 0), // start pad
		navfixture.Square(18, 10, 34, 18, 0), // the lava corridor
		navfixture.Square(34, 10, 50, 18, 0), // the far ground
		navfixture.Square(50, 10, 58, 18, 0), // goal pad
		// The ground detour: two connectors and a corridor below y 2.
		{{10, 2, 0}, {18, 2, 0}, {18, 10, 0}, {10, 10, 0}},
	}
	for x0 := float32(10); x0 < 58; x0 += 8 {
		polys = append(polys, navfixture.Poly{{x0, -2, 0}, {x0 + 8, -2, 0}, {x0 + 8, 2, 0}, {x0, 2, 0}})
	}
	polys = append(polys, navfixture.Poly{{50, 2, 0}, {58, 2, 0}, {58, 10, 0}, {50, 10, 0}})
	flags := make([]uint16, len(polys))
	for i := range flags {
		flags[i] = 0x01 // ground
	}
	flags[1] = 0x08 // NAV_MAGMA_SLIME: area 8, cost 10.0
	dir := navfixture.WriteForeverDir(t, 79, polys, flags)
	p := NewForeverPlanner(dir, nil)
	defer p.Close()
	from, to := Vec3{12, 12, 0}, Vec3{52, 12, 0}
	for _, o := range []ForeverPathOptions{{}, {RealPlayer: true}} {
		sp := testForeverPath(t, p, 79, from, to, o)
		if sp.Type != PathNormal {
			t.Fatalf("%+v: type 0x%02x, want normal", o, sp.Type)
		}
		if d := dist3D(sp.Points[len(sp.Points)-1], to); d > 0.01 {
			t.Fatalf("%+v: end %s is %.2f yd from the goal", o, fmtVec(sp.Points[len(sp.Points)-1]), d)
		}
		if sp.Length < 45 {
			t.Fatalf("%+v: %.1f yd is the lava route, not the detour", o, sp.Length)
		}
		minY := float32(1e30)
		for _, q := range sp.Points[1 : len(sp.Points)-1] {
			minY = min(minY, q[1])
			// The lava corridor is x 18..34 at y 10..18; the ground detour joins the pads at y 2..10.
			if q[0] > 17.5 && q[0] < 34.5 && q[1] > 9.5 {
				t.Fatalf("%+v: point %s runs through the lava corridor", o, fmtVec(q))
			}
		}
		if minY > 2 {
			t.Fatalf("%+v: lowest interior y %.1f, want the detour below y 2", o, minY)
		}
	}
}

// TestForeverServerPathRefusals is part of test 9: each planner refuses the other generation's query,
// the slope range is checked, and the type names are the core's.
func TestForeverServerPathRefusals(t *testing.T) {
	mangosDir := navfixture.WriteDir(t, 70, navfixture.LCorridor(0))
	mangos := NewPlanner(mangosDir)
	defer mangos.Close()
	if _, err := mangos.ForeverServerPath(70, Vec3{12, 12, 0}, Vec3{48, 48, 0}, ForeverPathOptions{}); err == nil ||
		!strings.Contains(err.Error(), "use ServerPath") {
		t.Fatalf("a 1.12 planner: %v", err)
	}

	foreverDir := navfixture.WriteForeverDir(t, 70, navfixture.LCorridor(0), nil)
	forever := NewForeverPlanner(foreverDir, nil)
	defer forever.Close()
	if _, err := forever.ServerPath(70, Vec3{12, 12, 0}, Vec3{48, 48, 0}); err == nil ||
		!strings.Contains(err.Error(), "use PathTo/PathToFilter") {
		t.Fatalf("a Forever planner: %v", err)
	}
	if _, err := forever.ForeverServerPath(70, Vec3{12, 12, 0}, Vec3{48, 48, 0}, ForeverPathOptions{SlopeCoefficient: 11}); err == nil {
		t.Fatal("slope 11 accepted")
	}
	if got := strings.Join(PathTypeNames(PathNormal|PathIncomplete|PathFarFromPolyEnd), "|"); got != "normal|incomplete|far_from_poly_end" {
		t.Fatalf("names %q", got)
	}
	if got := PathTypeNames(0); len(got) != 0 {
		t.Fatalf("names of 0: %v", got)
	}
}
