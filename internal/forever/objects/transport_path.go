package objects

// Boat and zeppelin paths (GAMEOBJECT_TYPE_MAP_OBJ_TRANSPORT, 15), a port of TransportMgr::GeneratePath and
// TransportTemplate::ComputePosition with their spline (TransportMgr.cpp:40-160 and :494-560 at core commit
// 909a69a07d). The server never sends a ship's position: it advances the ship's path time and walks the spline the
// client rebuilds from TaxiPathNode.db2 and the game object template's taxi path, speed and acceleration. This file
// is that walk, pure maths: no socket, no session.

import (
	"math"
	"path/filepath"

	"github.com/pjerra/forever-agent/internal/db2"
)

// TaxiPathNode flags (DBCEnums.h TAXI_PATH_NODE_FLAG_*): a teleport ends the leg before the node, a stop puts a
// pause there.
const (
	taxiPathNodeFlagTeleport int32 = 0x1
	taxiPathNodeFlagStop     int32 = 0x2
)

// TransportPathNode is one point of a boat's path as GeneratePath reads it: the TaxiPathNodeEntry's continent,
// flags, delay in seconds and position.
type TransportPathNode struct {
	MapID uint16
	Flags int32
	Delay uint32
	Loc   [3]float32
}

// TaxiPathTable is the client's TaxiPathNode data by taxi path id. A path whose nodes are not dense from index 0 is
// left out: the server stores the nodes in a dense list sized by the largest index (DB2Stores.cpp:1626-1642), so a
// gap there is a null node, not a shorter path. The table is read-only after construction.
type TaxiPathTable struct {
	byPath map[uint32][]TransportPathNode
}

// Get returns the path's nodes in node order, nil when the client has no usable path for the id. The returned slice
// must not be modified.
func (t *TaxiPathTable) Get(pathID uint32) []TransportPathNode {
	if t == nil {
		return nil
	}
	return t.byPath[pathID]
}

// Len is how many taxi paths the table holds.
func (t *TaxiPathTable) Len() int {
	if t == nil {
		return 0
	}
	return len(t.byPath)
}

// LoadTaxiPathTable reads TaxiPath.db2 and TaxiPathNode.db2 from dir (the server's dbc/<locale> folder). A file with
// another client layout is refused rather than misread (db2.CheckLayout). A missing file is an error; the caller
// logs it once and leaves boats and zeppelins on an unknown position.
func LoadTaxiPathTable(dir string) (*TaxiPathTable, error) {
	pathFile, err := db2.Open(filepath.Join(dir, "TaxiPath.db2"))
	if err != nil {
		return nil, err
	}
	paths, _, err := pathFile.TaxiPaths()
	if err != nil {
		return nil, err
	}
	nodeFile, err := db2.Open(filepath.Join(dir, "TaxiPathNode.db2"))
	if err != nil {
		return nil, err
	}
	nodes, _, err := nodeFile.TaxiPathNodes()
	if err != nil {
		return nil, err
	}
	return NewTaxiPathTable(paths, nodes), nil
}

// NewTaxiPathTable builds the table from the two files' rows. Only paths TaxiPath.db2 names are kept (the server's
// path list is sized by that file); a later row for the same (path, node index) replaces the earlier one, as the
// server's list assignment does.
func NewTaxiPathTable(paths []db2.TaxiPathRow, nodes []db2.TaxiPathNodeRow) *TaxiPathTable {
	known := make(map[uint32]bool, len(paths))
	for _, p := range paths {
		known[p.ID] = true
	}
	byIndex := make(map[uint32]map[int32]db2.TaxiPathNodeRow, len(known))
	for _, n := range nodes {
		if !known[n.PathID] {
			continue
		}
		m := byIndex[n.PathID]
		if m == nil {
			m = make(map[int32]db2.TaxiPathNodeRow)
			byIndex[n.PathID] = m
		}
		m[n.NodeIndex] = n
	}
	t := &TaxiPathTable{byPath: make(map[uint32][]TransportPathNode, len(byIndex))}
	for pathID, m := range byIndex {
		points := make([]TransportPathNode, len(m))
		dense := true
		for i := range points {
			n, ok := m[int32(i)]
			if !ok {
				dense = false
				break
			}
			points[i] = TransportPathNode{MapID: n.MapID, Flags: n.Flags, Delay: n.Delay, Loc: n.Loc}
		}
		if dense {
			t.byPath[pathID] = points
		}
	}
	return t
}

// TransportPathSegment is one segment of a leg between two stops (TransportPathSegment): the path time its arrival
// is at, its stop's delay in milliseconds and the spline distance covered when it is reached.
type TransportPathSegment struct {
	SegmentEndArrivalTimestamp uint32
	Delay                      uint32
	DistanceFromLegStartAtEnd  float64
}

// TransportPathLeg is one continuous part of a ship's path, without map changes or teleports (TransportPathLeg).
type TransportPathLeg struct {
	MapID          uint32
	spline         *transportSpline
	StartTimestamp uint32
	Duration       uint32
	Segments       []TransportPathSegment
}

// TransportTemplate is a boat's or zeppelin's path (TransportTemplate): its total path time, the speed and
// acceleration its game object template names, and its legs.
type TransportTemplate struct {
	TotalPathTime        uint32
	Speed                float64
	AccelerationRate     float64
	AccelerationTime     float64
	AccelerationDistance float64
	PathLegs             []TransportPathLeg
}

// BuildTransportPath generates the path TransportMgr::GeneratePath builds for a game object template's taxi path,
// speed and acceleration. nodes must be in node order. nil is returned when the data cannot give a path the server
// could walk: no nodes, a zero speed or acceleration, a leg with fewer than four points (the raw spline has no
// segment there), or a zero-length spline.
func BuildTransportPath(nodes []TransportPathNode, speed, accel uint32) *TransportTemplate {
	if len(nodes) == 0 || speed == 0 || accel == 0 {
		return nil
	}
	t := &TransportTemplate{Speed: float64(speed), AccelerationRate: float64(accel)}
	t.AccelerationTime = t.Speed / t.AccelerationRate
	t.AccelerationDistance = 0.5 * t.Speed * t.Speed / t.AccelerationRate

	leg := &TransportPathLeg{MapID: uint32(nodes[0].MapID)}
	var points []TransportPathNode
	var pauses []int
	var totalTime uint32
	prevTeleport := false
	fakeTail := false
	for _, node := range nodes {
		if uint32(node.MapID) != leg.MapID || prevTeleport {
			if prevTeleport && len(points) > 0 {
				// The last point is a fake spline point the raw initializer never reaches; a teleport leg must end
				// on the point it leaves from, so GeneratePath appends a copy of it (TransportMgr.cpp:519-520). The
				// copy is the same node pointer as the point before it, which the core's pause exclusion relies on.
				points = append(points, points[len(points)-1])
				fakeTail = true
			}
			var ok bool
			if totalTime, ok = t.addLeg(leg, points, pauses, fakeTail, totalTime); !ok {
				return nil
			}
			leg = &TransportPathLeg{MapID: uint32(node.MapID)}
			points, pauses = nil, nil
			fakeTail = false
		}
		prevTeleport = node.Flags&taxiPathNodeFlagTeleport != 0
		if len(points) > 0 && node.Flags&taxiPathNodeFlagStop != 0 {
			pauses = append(pauses, len(points))
		}
		points = append(points, node)
	}
	var ok bool
	if totalTime, ok = t.addLeg(leg, points, pauses, fakeTail, totalTime); !ok {
		return nil
	}
	t.TotalPathTime = totalTime
	return t
}

// addLeg is InitializeLeg: it builds the leg's spline and segments, appends the leg and returns the new path time.
// fakeTail says the last point is the teleport copy of the one before it, which the core's pause exclusion compares
// by node identity. ok is false when the leg cannot be walked.
func (t *TransportTemplate) addLeg(leg *TransportPathLeg, points []TransportPathNode, pauses []int, fakeTail bool, totalTime uint32) (uint32, bool) {
	pathPoints := make([]pathVec, len(points))
	for i, p := range points {
		pathPoints[i] = pathVec{p.Loc[0], p.Loc[1], p.Loc[2]}
	}
	spline := newTransportSpline(pathPoints)
	if spline == nil || spline.length() <= 0 {
		return 0, false
	}
	leg.spline = spline
	leg.Segments = make([]TransportPathSegment, len(pauses)+1)

	legTimeAccelDecel := func(dist float64) uint32 {
		accelDist := 0.5 * t.Speed * t.Speed / t.AccelerationRate
		if accelDist >= dist*0.5 {
			return uint32(math.Sqrt(dist/t.AccelerationRate) * 2000.0)
		}
		return uint32((dist-(accelDist+accelDist))/t.Speed*1000.0 + t.Speed/t.AccelerationRate*2000.0)
	}
	legTimeAccel := func(dist float64) uint32 {
		accelDist := 0.5 * t.Speed * t.Speed / t.AccelerationRate
		if accelDist >= dist {
			return uint32(math.Sqrt((dist+dist)/t.AccelerationRate) * 1000.0)
		}
		return uint32(((dist-accelDist)/t.Speed + t.Speed/t.AccelerationRate) * 1000.0)
	}

	var splineLengthToPreviousNode float64
	var delaySum uint32
	pauseItr := 0
	for ; pauseItr < len(pauses); pauseItr++ {
		index := pauses[pauseItr]
		if index == len(points)-1 || (fakeTail && index == len(points)-2) {
			// The pause node is the node pathPoints.back() names: the last point, or the penultimate point whose
			// teleport copy closed the leg. A stop there can never be reached (TransportMgr.cpp:399-401).
			break
		}
		splineLengthToCurrentNode := spline.lengthAt(index)
		length := splineLengthToCurrentNode - splineLengthToPreviousNode
		var movementTime uint32
		if pauseItr > 0 {
			movementTime = legTimeAccelDecel(length)
		} else {
			movementTime = legTimeAccel(length)
		}
		leg.Duration += movementTime
		leg.Segments[pauseItr] = TransportPathSegment{
			SegmentEndArrivalTimestamp: leg.Duration + delaySum,
			Delay:                      points[index].Delay * 1000,
			DistanceFromLegStartAtEnd:  splineLengthToCurrentNode,
		}
		delaySum += points[index].Delay * 1000
		splineLengthToPreviousNode = splineLengthToCurrentNode
	}

	// The segment after the last pause: it accelerates and then runs at full speed, never decelerates.
	length := spline.length() - splineLengthToPreviousNode
	var splineTime uint32
	if pauseItr > 0 {
		splineTime = legTimeAccel(length)
	} else {
		splineTime = uint32(length / t.Speed * 1000.0)
	}
	leg.StartTimestamp = totalTime
	leg.Duration += splineTime + delaySum
	leg.Segments[pauseItr] = TransportPathSegment{
		SegmentEndArrivalTimestamp: leg.Duration,
		DistanceFromLegStartAtEnd:  spline.length(),
	}
	totalTime += leg.Segments[pauseItr].SegmentEndArrivalTimestamp
	for i := range leg.Segments {
		leg.Segments[i].SegmentEndArrivalTimestamp += leg.StartTimestamp
	}
	leg.Segments = leg.Segments[:pauseItr+1]
	t.PathLegs = append(t.PathLegs, *leg)
	return totalTime, true
}

// ComputePosition is TransportTemplate::ComputePosition: the ship's world position, facing and map at a path time.
// ok is false when the time falls past every leg (never for a time below TotalPathTime).
func (t *TransportTemplate) ComputePosition(timeMS uint32) (x, y, z, o float32, mapID uint32, ok bool) {
	if t == nil || t.TotalPathTime == 0 {
		return 0, 0, 0, 0, 0, false
	}
	timeMS %= t.TotalPathTime
	leg := t.legForTime(timeMS)
	if leg == nil {
		return 0, 0, 0, 0, 0, false
	}

	prevSegmentTime := leg.StartTimestamp
	segment := 0
	distanceMoved := 0.0
	onPause := false
	for ; segment < len(leg.Segments)-1; segment++ {
		seg := leg.Segments[segment]
		if timeMS < seg.SegmentEndArrivalTimestamp {
			break
		}
		distanceMoved = seg.DistanceFromLegStartAtEnd
		if timeMS < seg.SegmentEndArrivalTimestamp+seg.Delay {
			onPause = true
			break
		}
		prevSegmentTime = seg.SegmentEndArrivalTimestamp + seg.Delay
	}
	if !onPause {
		seg := leg.Segments[segment]
		distanceMoved += t.calculateDistanceMoved(
			float64(timeMS-prevSegmentTime)*0.001,
			float64(seg.SegmentEndArrivalTimestamp-prevSegmentTime)*0.001,
			segment == 0,
			segment == len(leg.Segments)-1,
		)
	}

	index, u := leg.spline.computeIndex(float32(math.Min(distanceMoved/leg.spline.length(), 1.0)))
	pos := leg.spline.evaluate(index, u)
	dir := leg.spline.derivative(index, u)
	o = float32(math.Atan2(float64(dir.y), float64(dir.x))) + float32(math.Pi)
	return pos.x, pos.y, pos.z, o, leg.MapID, true
}

// legForTime is TransportTemplate::GetLegForTime: the leg whose time range holds timeMS.
func (t *TransportTemplate) legForTime(timeMS uint32) *TransportPathLeg {
	for i := range t.PathLegs {
		leg := &t.PathLegs[i]
		if leg.StartTimestamp+leg.Duration <= timeMS {
			continue
		}
		return leg
	}
	return nil
}

// calculateDistanceMoved is TransportTemplate::CalculateDistanceMoved: the distance covered after
// timePassedInSegment seconds of a segment lasting segmentDuration seconds, starting and/or ending at a stop.
func (t *TransportTemplate) calculateDistanceMoved(timePassedInSegment, segmentDuration float64, isFirstSegment, isLastSegment bool) float64 {
	speed := t.Speed
	accel := t.AccelerationRate
	if isFirstSegment {
		if !isLastSegment {
			accelerationTime := math.Min(t.AccelerationTime, segmentDuration)
			segmentTimeAtFullSpeed := segmentDuration - accelerationTime
			if timePassedInSegment <= segmentTimeAtFullSpeed {
				return timePassedInSegment * speed
			}
			segmentAccelerationTime := timePassedInSegment - segmentTimeAtFullSpeed
			segmentAccelerationDistance := accel * accelerationTime
			segmentDistanceAtFullSpeed := segmentTimeAtFullSpeed * speed
			return (2.0*segmentAccelerationDistance-segmentAccelerationTime*accel)*0.5*segmentAccelerationTime +
				segmentDistanceAtFullSpeed
		}
		return timePassedInSegment * speed
	}
	if isLastSegment {
		if !isFirstSegment {
			if timePassedInSegment <= math.Min(t.AccelerationTime, segmentDuration) {
				return accel * timePassedInSegment * 0.5 * timePassedInSegment
			}
			return (timePassedInSegment-t.AccelerationTime)*speed + t.AccelerationDistance
		}
		return timePassedInSegment * speed
	}
	accelerationTime := math.Min(segmentDuration*0.5, t.AccelerationTime)
	if timePassedInSegment <= segmentDuration-accelerationTime {
		if timePassedInSegment <= accelerationTime {
			return accel * timePassedInSegment * 0.5 * timePassedInSegment
		}
		return (timePassedInSegment-t.AccelerationTime)*speed + t.AccelerationDistance
	}
	segmentTimeSpentAccelerating := timePassedInSegment - (segmentDuration - accelerationTime)
	return (segmentDuration-2*accelerationTime)*speed +
		accel*accelerationTime*0.5*accelerationTime +
		(2.0*accel*accelerationTime-segmentTimeSpentAccelerating*accel)*0.5*segmentTimeSpentAccelerating
}
