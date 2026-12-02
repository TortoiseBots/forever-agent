package objects

// Boat and zeppelin paths: the keyframes GeneratePath builds and the positions ComputePosition returns. The golden
// numbers are reduced cases of the C++ formulas, worked out here rather than read back from the Go port:
//
//   - Segment lengths: the raw spline's 20-sample Catmull-Rom chord sum (SplineBase::SegLengthCatmullRom). On
//     evenly spaced collinear points every sample lies on the line and the step is 1/20 of the segment, so a
//     100 yd segment is exactly 100.
//   - Travel times: InitializeLeg's legTimeAccel(dist)/legTimeAccelDecel(dist) with Speed=10 yd/s and
//     AccelerationRate=10 yd/s^2 (AccelerationDistance=5, AccelerationTime=1). For example
//     legTimeAccelDecel(300) = (300-2*5)/10*1000 + 10/10*2000 = 31000 ms.
//   - Distance travelled: CalculateDistanceMoved's acceleration, full-speed and deceleration branches; e.g. a
//     segment that starts at a stop covers accel*t^2/2, so 1 s after a stop it has moved 5 yd.
//   - Catmull-Rom position: p(0.5) = (-p0 + 9p1 + 9p2 - p3)/16 and the derivative at 0.5 has weights
//     (1/8, -11/8, 11/8, -1/8), from the s_catmullRomCoeffs matrix.

import (
	"math"
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
)

// shipStraightNodes builds a one-dimensional path on mapID: the points at x, y and z zero.
func shipStraightNodes(mapID uint16, xs ...float32) []TransportPathNode {
	nodes := make([]TransportPathNode, len(xs))
	for i, x := range xs {
		nodes[i] = TransportPathNode{MapID: mapID, Loc: [3]float32{x, 0, 0}}
	}
	return nodes
}

func wantPosition(t *testing.T, path *TransportTemplate, ms uint32, wantX float32, wantMap uint32) {
	t.Helper()
	x, y, z, o, mapID, ok := path.ComputePosition(ms)
	if !ok {
		t.Fatalf("ComputePosition(%d): no position", ms)
	}
	if math.Abs(float64(x-wantX)) > 1e-3 || y != 0 || z != 0 {
		t.Fatalf("ComputePosition(%d) = %g,%g,%g; want %g,0,0", ms, x, y, z, wantX)
	}
	if mapID != wantMap {
		t.Fatalf("ComputePosition(%d) map %d; want %d", ms, mapID, wantMap)
	}
	if math.Abs(float64(o-float32(math.Pi))) > 1e-4 {
		t.Fatalf("ComputePosition(%d) facing %g; want pi", ms, o)
	}
}

// TestTransportSplineCatmullRom pins the evaluation and derivative at t=0.5 on a right-angle control polygon whose
// closed forms are exact: p(0.5) = (-p0+9p1+9p2-p3)/16 and the tangent there is (p1+p2-p0-p3)*1/16 + ... , which for
// these points is (0, 12.5, 0).
func TestTransportSplineCatmullRom(t *testing.T) {
	s := newTransportSpline([]pathVec{{0, 0, 0}, {10, 0, 0}, {10, 10, 0}, {0, 10, 0}})
	if s == nil {
		t.Fatal("a four-point path has one spline segment")
	}
	if s.lo != 1 || s.hi != 2 {
		t.Fatalf("index range [%d,%d); want [1,2)", s.lo, s.hi)
	}
	if p := s.evaluate(1, 0); p != (pathVec{10, 0, 0}) {
		t.Fatalf("t=0 is the segment's first point: %+v", p)
	}
	if p := s.evaluate(1, 1); p != (pathVec{10, 10, 0}) {
		t.Fatalf("t=1 is the segment's second point: %+v", p)
	}
	if p := s.evaluate(1, 0.5); p != (pathVec{11.25, 5, 0}) {
		t.Fatalf("p(0.5) = %+v; want (-p0+9p1+9p2-p3)/16 = 11.25,5,0", p)
	}
	if d := s.derivative(1, 0.5); d != (pathVec{0, 12.5, 0}) {
		t.Fatalf("p'(0.5) = %+v; want (p1+p2-p0-p3)/8 = 0,12.5,0", d)
	}
}

// TestTransportPathStraight: six collinear nodes, no stops. The raw spline walks node 1 to node 4 (three 100 yd
// segments), the leg runs at a flat 10 yd/s (no stop to accelerate from or brake to), so 10 yd per second.
func TestTransportPathStraight(t *testing.T) {
	path := BuildTransportPath(shipStraightNodes(0, 0, 100, 200, 300, 400, 500), 10, 10)
	if path == nil {
		t.Fatal("a straight six-point path builds")
	}
	if path.TotalPathTime != 30000 {
		t.Fatalf("total path time %d; want 300/10*1000 = 30000", path.TotalPathTime)
	}
	if len(path.PathLegs) != 1 || path.PathLegs[0].MapID != 0 {
		t.Fatalf("legs %+v", path.PathLegs)
	}
	leg := path.PathLegs[0]
	if len(leg.Segments) != 1 {
		t.Fatalf("%d segments for a path without stops", len(leg.Segments))
	}
	if leg.Segments[0].SegmentEndArrivalTimestamp != 30000 || leg.Segments[0].DistanceFromLegStartAtEnd != 300 {
		t.Fatalf("the only segment: %+v", leg.Segments[0])
	}
	if got := leg.spline.lengthAt(1); got != 0 {
		t.Fatalf("the spline starts at node 1: %g", got)
	}
	if got := leg.spline.length(); got != 300 {
		t.Fatalf("spline length %g; want 300", got)
	}
	// The spline's first point is node 1 (x=100); 1 s at 10 yd/s is x=110, 20 s x=300, 29 s x=390.
	for _, c := range []struct {
		ms uint32
		x  float32
	}{{0, 100}, {1000, 110}, {20000, 300}, {29000, 390}} {
		wantPosition(t, path, c.ms, c.x, 0)
	}
	// The path time wraps at the period.
	wantPosition(t, path, 30000, 100, 0)
}

// TestTransportPathStops: two stop nodes, 2 s each. The first stop is the spline's first point (zero distance, so a
// 2 s wait), the second is 300 yd in and starts from a standstill (accel*t^2/2 for the first second).
func TestTransportPathStops(t *testing.T) {
	nodes := shipStraightNodes(0, 0, 100, 200, 300, 400, 500, 600)
	nodes[1].Flags = taxiPathNodeFlagStop
	nodes[1].Delay = 2
	nodes[4].Flags = taxiPathNodeFlagStop
	nodes[4].Delay = 2
	path := BuildTransportPath(nodes, 10, 10)
	if path == nil {
		t.Fatal("a path with stops builds")
	}
	leg := path.PathLegs[0]
	want := []TransportPathSegment{
		{SegmentEndArrivalTimestamp: 0, Delay: 2000, DistanceFromLegStartAtEnd: 0},
		{SegmentEndArrivalTimestamp: 33000, Delay: 2000, DistanceFromLegStartAtEnd: 300},
		{SegmentEndArrivalTimestamp: 45500, DistanceFromLegStartAtEnd: 400},
	}
	if len(leg.Segments) != len(want) {
		t.Fatalf("%d segments; want %d", len(leg.Segments), len(want))
	}
	for i := range want {
		if leg.Segments[i] != want[i] {
			t.Fatalf("segment %d = %+v; want %+v", i, leg.Segments[i], want[i])
		}
	}
	if path.TotalPathTime != 45500 {
		t.Fatalf("total path time %d; want 45500", path.TotalPathTime)
	}
	for _, c := range []struct {
		ms uint32
		x  float32
	}{
		{0, 100},    // waiting at the first stop
		{1999, 100}, // still waiting
		{2000, 100}, // the wait ends, the ship starts from rest here
		{3000, 105}, // accel*t^2/2 with t=1 s: 5 yd
		{4000, 115}, // (2-1)*10 + 5 = 15 yd
		{33000, 400},
		{34000, 400}, // the 2 s pause
		{35000, 400}, // the pause ends
		{40000, 445}, // 5 s into the last segment: (5-1)*10 + 5 = 45 yd
	} {
		wantPosition(t, path, c.ms, c.x, 0)
	}
	// The path wraps to the first stop.
	wantPosition(t, path, 45500, 100, 0)
}

// TestTransportPathContinuity: consecutive path times inside a leg never jump; the only jumps are across a map
// change, which the leg boundaries carry. The bound is 10 yd/s over the 50 ms step.
func TestTransportPathContinuity(t *testing.T) {
	nodes := shipStraightNodes(0, 0, 100, 200, 300, 400, 500, 600)
	nodes[1].Flags = taxiPathNodeFlagStop
	nodes[1].Delay = 2
	nodes[4].Flags = taxiPathNodeFlagStop
	nodes[4].Delay = 2
	path := BuildTransportPath(nodes, 10, 10)
	if path == nil {
		t.Fatal("a path with stops builds")
	}
	var prevX float32
	first := true
	for ms := uint32(0); ms < path.TotalPathTime; ms += 50 {
		x, _, _, _, _, ok := path.ComputePosition(ms)
		if !ok {
			t.Fatalf("no position at %d", ms)
		}
		if !first && math.Abs(float64(x-prevX)) > 0.51 {
			t.Fatalf("position jumps from %g to %g between %d and %d ms", prevX, x, ms-50, ms)
		}
		prevX, first = x, false
	}
}

// TestTransportPathMapLegs: a path that changes map splits into one leg per map, each starting where the previous
// one's time ended. The raw spline starts at each leg's second point and ends at its second-to-last.
func TestTransportPathMapLegs(t *testing.T) {
	nodes := shipStraightNodes(0, 0, 100, 200, 300, 400)
	nodes = append(nodes, shipStraightNodes(1, 0, 100, 200, 300, 400)...)
	path := BuildTransportPath(nodes, 10, 10)
	if path == nil {
		t.Fatal("a two-map path builds")
	}
	if len(path.PathLegs) != 2 {
		t.Fatalf("%d legs; want 2", len(path.PathLegs))
	}
	if path.PathLegs[0].MapID != 0 || path.PathLegs[0].StartTimestamp != 0 || path.PathLegs[0].Duration != 20000 {
		t.Fatalf("leg 0: %+v", path.PathLegs[0])
	}
	if path.PathLegs[1].MapID != 1 || path.PathLegs[1].StartTimestamp != 20000 || path.PathLegs[1].Duration != 20000 {
		t.Fatalf("leg 1: %+v", path.PathLegs[1])
	}
	if path.TotalPathTime != 40000 {
		t.Fatalf("total path time %d; want 40000", path.TotalPathTime)
	}
	wantPosition(t, path, 0, 100, 0)
	if x, _, _, _, mapID, _ := path.ComputePosition(19999); math.Abs(float64(x-299.99)) > 1e-2 || mapID != 0 {
		t.Fatalf("the end of leg 0: %g map %d", x, mapID)
	}
	wantPosition(t, path, 20000, 100, 1)
	wantPosition(t, path, 30000, 200, 1)
	wantPosition(t, path, 40000, 100, 0)
}

// TestTransportPathTeleportSplit: a teleport node ends its leg at the node itself (GeneratePath appends a copy of it
// so the raw spline can reach it), and the next node starts the new leg.
func TestTransportPathTeleportSplit(t *testing.T) {
	nodes := shipStraightNodes(0, 0, 100, 200, 300)
	nodes[3].Flags = taxiPathNodeFlagTeleport
	nodes = append(nodes, shipStraightNodes(1, 0, 100, 200, 300)...)
	path := BuildTransportPath(nodes, 10, 10)
	if path == nil {
		t.Fatal("a teleport path builds")
	}
	if len(path.PathLegs) != 2 {
		t.Fatalf("%d legs; want 2", len(path.PathLegs))
	}
	// The map-0 leg covers x=100..300 with a 300 duplicate only as the end tangent: 200 yd, 20000 ms. The map-1 leg
	// covers x=100..200: 100 yd, 10000 ms.
	if path.PathLegs[0].Duration != 20000 || path.PathLegs[1].StartTimestamp != 20000 || path.PathLegs[1].Duration != 10000 {
		t.Fatalf("legs: %+v", path.PathLegs)
	}
	if path.TotalPathTime != 30000 {
		t.Fatalf("total path time %d; want 30000", path.TotalPathTime)
	}
	wantPosition(t, path, 10000, 200, 0)
	wantPosition(t, path, 20000, 100, 1)
	wantPosition(t, path, 25000, 150, 1)
}

// TestTransportPathRefusals: data the server could not walk builds no path, so the ship stays unknown instead of
// reporting a broken place.
func TestTransportPathRefusals(t *testing.T) {
	nodes := shipStraightNodes(0, 0, 100, 200, 300)
	short := shipStraightNodes(0, 0, 100, 200)
	shortLeg := append(shipStraightNodes(0, 0, 100, 200), shipStraightNodes(1, 0, 100, 200, 300)...)
	for name, build := range map[string]func() *TransportTemplate{
		"no nodes":     func() *TransportTemplate { return BuildTransportPath(nil, 10, 10) },
		"zero speed":   func() *TransportTemplate { return BuildTransportPath(nodes, 0, 10) },
		"zero accel":   func() *TransportTemplate { return BuildTransportPath(nodes, 10, 0) },
		"three points": func() *TransportTemplate { return BuildTransportPath(short, 10, 10) },
		"short leg":    func() *TransportTemplate { return BuildTransportPath(shortLeg, 10, 10) },
	} {
		if got := build(); got != nil {
			t.Fatalf("%s: built %+v; want no path", name, got)
		}
	}
}

// TestTaxiPathTable: nodes are stored by node index (the DB2 rows arrive in record order), an unknown path id is
// dropped and a gap drops the path.
func TestTaxiPathTable(t *testing.T) {
	paths := []db2.TaxiPathRow{{ID: 7}}
	nodes := []db2.TaxiPathNodeRow{
		{ID: 3, PathID: 7, NodeIndex: 2, MapID: 0, Loc: [3]float32{200, 0, 0}},
		{ID: 1, PathID: 7, NodeIndex: 0, MapID: 0, Loc: [3]float32{0, 0, 0}},
		{ID: 2, PathID: 7, NodeIndex: 1, MapID: 0, Loc: [3]float32{100, 0, 0}},
		{ID: 4, PathID: 8, NodeIndex: 0, MapID: 0, Loc: [3]float32{500, 0, 0}},
	}
	tbl := NewTaxiPathTable(paths, nodes)
	if tbl.Len() != 1 {
		t.Fatalf("%d paths; want 1", tbl.Len())
	}
	got := tbl.Get(7)
	if len(got) != 3 || got[0].Loc[0] != 0 || got[1].Loc[0] != 100 || got[2].Loc[0] != 200 {
		t.Fatalf("path 7: %+v", got)
	}
	if p := tbl.Get(8); p != nil {
		t.Fatalf("path 8 is not in TaxiPath.db2: %+v", p)
	}
	// A missing node index leaves a null in the server's dense list: the path is unusable, not shorter.
	nodes[1].NodeIndex = 3
	if p := NewTaxiPathTable(paths, nodes).Get(7); p != nil {
		t.Fatalf("a path with a gap: %+v", p)
	}
}

// TestTransportPathStopOnTeleportNode: a node flagged both STOP and TELEPORT. GeneratePath's fake spline endpoint is
// the same node pointer as the point before it, and the pause exclusion compares that pointer, so the core skips the
// stop: the leg ends there with no delay. Only the fake-endpoint copy may be dropped, never a normal stop.
func TestTransportPathStopOnTeleportNode(t *testing.T) {
	nodes := shipStraightNodes(0, 0, 100, 200)
	nodes[2].Flags = taxiPathNodeFlagStop | taxiPathNodeFlagTeleport
	nodes[2].Delay = 2
	nodes = append(nodes, shipStraightNodes(1, 0, 100, 200, 300)...)
	path := BuildTransportPath(nodes, 10, 10)
	if path == nil {
		t.Fatal("a stop-and-teleport path builds")
	}
	if len(path.PathLegs) != 2 {
		t.Fatalf("%d legs; want 2", len(path.PathLegs))
	}
	leg := path.PathLegs[0]
	if len(leg.Segments) != 1 || leg.Duration != 10000 || leg.Segments[0].Delay != 0 {
		t.Fatalf("the stop on the teleport node must be skipped: %+v", leg)
	}
	if path.PathLegs[1].StartTimestamp != 10000 || path.TotalPathTime != 20000 {
		t.Fatalf("legs: %+v, total %d", path.PathLegs, path.TotalPathTime)
	}
	// The teleport copy is a flat end tangent: p(0.5) = (-p0+9p1+9p2-p3)/16 with p0=0, p1=100, p2=200 and
	// p3=200, so half the spline's length is at x=156.25, not the midpoint of the segment.
	wantPosition(t, path, 5000, 156.25, 0)
	wantPosition(t, path, 10000, 100, 1)
	wantPosition(t, path, 20000, 100, 0)
}
