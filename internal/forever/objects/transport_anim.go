package objects

// Elevator and tram placement (GAMEOBJECT_TYPE_TRANSPORT, 11) from TransportAnimation.db2 / TransportRotation.db2,
// following GameObject.cpp:140-445 (the server's own Transport type for it) and TransportMgr.cpp:546-566 and
// :655-701 (the animation table and its node lookup). The server never sends an elevator's position: the client
// animates it from the create block (Stationary position, GameObject block's PathProgress, ParentRotation, GOState
// and Level) and the client-side animation data. This file is that animation, pure maths: no socket, no session.

import (
	"errors"
	"io/fs"
	"math"
	"path/filepath"
	"sort"
	"time"

	"github.com/pjerra/forever-agent/internal/db2"
)

// Game object types this round places (SharedDefines.h GameObjectTypes).
const (
	goTypeTransport       int8 = 11 // GAMEOBJECT_TYPE_TRANSPORT: elevators, the tram
	goTypeMapObjTransport int8 = 15 // GAMEOBJECT_TYPE_MAP_OBJ_TRANSPORT: boats, zeppelins
)

// transportMoveBoundMS bounds a move whose animation data the client does not have: no transport path of either kind
// runs for ten minutes.
const transportMoveBoundMS = 600000

// GO_DYNFLAG_LO_INVERTED_MOVEMENT (SharedDefines.h:3271): a stop-frame elevator's next move runs backwards along
// its path. GO_DYNFLAG_LO_STOPPED (:3264) is a boat's stop bit.
const (
	goDynFlagInvertedMovement uint32 = 0x0100
	goDynFlagStopped          uint32 = 0x0040
)

// GOState values of an elevator (GameObject.h GOState, as the transport type uses them): 24 is moving, 25+n is
// stopped at stop frame n (GameObject.cpp:260-270).
const (
	goStateTransportActive  int8 = 24
	goStateTransportStopped int8 = 25
)

// TransportKind is which kind of transport a game object is.
type TransportKind uint8

const (
	// TransportElevator is GAMEOBJECT_TYPE_TRANSPORT: a lift, the tram. Its position is animated from the tables.
	TransportElevator TransportKind = iota + 1
	// TransportMap is GAMEOBJECT_TYPE_MAP_OBJ_TRANSPORT: a boat or zeppelin. Its position comes from its
	// TaxiPathNode.db2 path (Path); it is unknown while the client has no path or no time anchor for it.
	TransportMap
)

func (k TransportKind) String() string {
	switch k {
	case TransportElevator:
		return "elevator"
	case TransportMap:
		return "map_transport"
	}
	return ""
}

// AnimNode is one point of an elevator's path: its position in the game object's frame at TimeIndex milliseconds
// into the path (TransportAnimation.db2's PosX/Y/Z and TimeIndex).
type AnimNode struct {
	TimeIndex float64
	Pos       [3]float32
}

// AnimRotation is the elevator's local rotation at TimeIndex milliseconds (TransportRotation.db2).
type AnimRotation struct {
	TimeIndex float64
	Rot       [4]float32
}

// TransportAnimation is one game object entry's animation: its path nodes by TimeIndex (Transports:
// TransportAnimation::Path, a map keyed by time), the rotations, and the period (TransportAnimation::TotalTime,
// TransportMgr.cpp:550-566: the largest time index).
type TransportAnimation struct {
	Entry     uint32
	Period    uint32
	Nodes     []AnimNode
	Rotations []AnimRotation
}

// TransportTable is the animation data of every transport entry, by game object entry.
type TransportTable struct {
	byEntry map[uint32]*TransportAnimation
}

// Get returns the entry's animation, nil when the client has none for it.
func (t *TransportTable) Get(entry int32) *TransportAnimation {
	if t == nil || entry < 0 {
		return nil
	}
	return t.byEntry[uint32(entry)]
}

// Len is how many entries the table holds.
func (t *TransportTable) Len() int {
	if t == nil {
		return 0
	}
	return len(t.byEntry)
}

// LoadTransportTable reads TransportAnimation.db2 and TransportRotation.db2 from dir (the server's dbc/<locale>
// folder). A file with another client layout is refused rather than misread (db2.CheckLayout). A missing or empty
// TransportAnimation.db2 is an error; the caller logs it once and leaves elevators on their stationary position.
// TransportRotation.db2 is optional: the client ships it empty on Forever (a valid WDC5 table with no records), and
// a missing file means the same, so transports keep their spawn (ParentRotation) orientation and still animate their
// position from TransportAnimation.db2.
func LoadTransportTable(dir string) (*TransportTable, error) {
	animFile, err := db2.Open(filepath.Join(dir, "TransportAnimation.db2"))
	if err != nil {
		return nil, err
	}
	animRows, _, err := animFile.TransportAnimations()
	if err != nil {
		return nil, err
	}
	var rotRows []db2.TransportRotationRow
	rotFile, err := db2.Open(filepath.Join(dir, "TransportRotation.db2"))
	switch {
	case err == nil:
		if rotRows, _, err = rotFile.TransportRotations(); err != nil {
			return nil, err
		}
	case errors.Is(err, fs.ErrNotExist):
	default:
		return nil, err
	}
	return NewTransportTable(animRows, rotRows), nil
}

// NewTransportTable builds the table from the two files' rows. A later row for the same (entry, time index)
// replaces the earlier one, as the client's map assignment does (TransportMgr::AddPathNodeToTransport).
func NewTransportTable(anim []db2.TransportAnimationRow, rot []db2.TransportRotationRow) *TransportTable {
	t := &TransportTable{byEntry: make(map[uint32]*TransportAnimation)}
	for _, r := range anim {
		a := t.byEntry[r.TransportID]
		if a == nil {
			a = &TransportAnimation{Entry: r.TransportID}
			t.byEntry[r.TransportID] = a
		}
		timeIndex := float64(r.TimeIndex)
		n := AnimNode{TimeIndex: timeIndex, Pos: r.Pos}
		if i := sort.Search(len(a.Nodes), func(i int) bool { return a.Nodes[i].TimeIndex >= timeIndex }); i < len(a.Nodes) && a.Nodes[i].TimeIndex == timeIndex {
			a.Nodes[i] = n
		} else {
			a.Nodes = append(a.Nodes, AnimNode{})
			copy(a.Nodes[i+1:], a.Nodes[i:])
			a.Nodes[i] = n
		}
		if a.Period < r.TimeIndex {
			a.Period = r.TimeIndex
		}
	}
	for _, r := range rot {
		a := t.byEntry[r.GameObjectsID]
		if a == nil {
			a = &TransportAnimation{Entry: r.GameObjectsID}
			t.byEntry[r.GameObjectsID] = a
		}
		timeIndex := float64(r.TimeIndex)
		rr := AnimRotation{TimeIndex: timeIndex, Rot: r.Rot}
		if i := sort.Search(len(a.Rotations), func(i int) bool { return a.Rotations[i].TimeIndex >= timeIndex }); i < len(a.Rotations) && a.Rotations[i].TimeIndex == timeIndex {
			a.Rotations[i] = rr
		} else {
			a.Rotations = append(a.Rotations, AnimRotation{})
			copy(a.Rotations[i+1:], a.Rotations[i:])
			a.Rotations[i] = rr
		}
		// AddPathRotationToTransport extends the period only for an entry with no path nodes (TransportMgr.cpp:560).
		if len(a.Nodes) == 0 && a.Period < r.TimeIndex {
			a.Period = r.TimeIndex
		}
	}
	for entry, a := range t.byEntry {
		if len(a.Nodes) == 0 && len(a.Rotations) == 0 {
			delete(t.byEntry, entry)
		}
	}
	return t
}

// Animated reports whether the entry's position can be animated: it has path nodes and a positive period.
func (a *TransportAnimation) Animated() bool {
	return a != nil && len(a.Nodes) > 0 && a.Period > 0
}

// prevNext returns the path nodes around time t with the exact lower_bound semantics of TransportAnimation::
// GetPrevAnimNode / GetNextAnimNode (TransportMgr.cpp:655-701): the previous node is the one before the first at or
// after t, or the last node when t is at or before the first; the next node is the first at or after t, or the first
// node when t is past the last.
func (a *TransportAnimation) prevNext(t float64) (prev, next *AnimNode) {
	if len(a.Nodes) == 0 {
		return nil, nil
	}
	i := sort.Search(len(a.Nodes), func(i int) bool { return a.Nodes[i].TimeIndex >= t })
	if i < len(a.Nodes) {
		next = &a.Nodes[i]
	} else {
		next = &a.Nodes[0]
	}
	if i > 0 {
		prev = &a.Nodes[i-1]
	} else {
		prev = &a.Nodes[len(a.Nodes)-1]
	}
	return prev, next
}

// TransportState is a game object's transport state as the create and values blocks gave it: which kind of
// transport it is, its animation, the progress anchor and, for a stop-frame elevator, the move in flight. The world
// replaces the state on every relevant values block instead of mutating it, so a snapshot holding one keeps a
// consistent view.
type TransportState struct {
	Kind  TransportKind
	Entry int32
	// State is the last GOState (24 moving, 25+n stopped at frame n).
	State int8
	// Anim is the entry's animation data, nil when the client has none (no --db2, a missing row): the object then
	// keeps its stationary position.
	Anim *TransportAnimation
	// Path is a boat's or zeppelin's path from TaxiPathNode.db2 and the game object template's taxi path, speed and
	// acceleration; nil without --db2 data or the template's query answer, and the ship's position then stays
	// unknown.
	Path *TransportTemplate
	// Quat is GameObjectData::ParentRotation: the rotation the path points are multiplied by.
	Quat [4]float32
	// LevelMS is GameObjectData::Level (for a boat the period, for an elevator the end of the current move);
	// levelKnown says the block carried it (a game time of 0 is a real deadline after the clock's wrap).
	LevelMS    int32
	levelKnown bool
	// PathProgress is the create's PathProgress fraction, nil when the block did not carry it.
	PathProgress *float32
	// Stationary is the create's stationary position, the path origin the animated point is added to.
	Stationary [3]float32
	// PauseTimes are the create's stop frames in milliseconds (GameObject::GetPauseTimes).
	PauseTimes []uint32
	// TimeOffset, ServerTime (with HasServerTime) and Stopped are the GameObject block's boat fields.
	TimeOffset    uint32
	ServerTime    uint32
	HasServerTime bool
	Stopped       bool
	// pathUnknown is set when a values update changed the stopped bit after the create: the create's TimeOffset
	// anchored the phase and a new one is only sent with a create, so the boat's path time cannot be reconstructed.
	pathUnknown bool
	// AnchorAt is the receive time the progress below is anchored to.
	AnchorAt time.Time
	// Inverted is GO_DYNFLAG_LO_INVERTED_MOVEMENT: a stop-frame move runs backwards along the path.
	Inverted bool

	// freeBase/hasFreeBase: a stop-frame-less elevator's progress at AnchorAt, in milliseconds.
	freeBase    float64
	hasFreeBase bool

	// A stop-frame elevator's move in flight (C++ Transport::OnStateChanged and Update, GameObject.cpp:208-300).
	moving  bool
	fromMS  float64 // progress at AnchorAt
	toMS    float64 // the state's stop target (0 for moving), the progress the move ends on
	durMS   float64 // |fromMS - toMS|
	resting bool
	restMS  float64
}

// Animated reports whether the object can be placed from the table.
func (s *TransportState) Animated() bool {
	return s != nil && s.Kind == TransportElevator && s.Anim.Animated()
}

// PeriodMS is the transport's period: a boat's path period (GameObjectData::Level, Transport::SetPeriod), an
// elevator's animation period; 0 when neither is known.
func (s *TransportState) PeriodMS() uint32 {
	if s == nil {
		return 0
	}
	if s.Kind == TransportMap {
		if s.LevelMS > 0 {
			return uint32(s.LevelMS)
		}
		if s.Path != nil {
			return s.Path.TotalPathTime
		}
		return 0
	}
	if s.Anim == nil {
		return 0
	}
	return s.Anim.Period
}

// stopTarget is the progress a state change moves to: 0 for GO_STATE_TRANSPORT_ACTIVE (GameObject.cpp:257-262
// leaves stopTargetTime at 0), the frame's millisecond value for 25+n.
func (s *TransportState) stopTarget() float64 {
	if s.State < goStateTransportStopped || int(s.State)-int(goStateTransportStopped) >= len(s.PauseTimes) {
		return 0
	}
	return float64(s.PauseTimes[int(s.State)-int(goStateTransportStopped)])
}

// startMove anchors a move from progress to the current state's stop target at received, for duration
// |progress - target| (Transport::OnStateChanged, GameObject.cpp:276-283).
func (s *TransportState) startMove(progress float64, received time.Time) {
	s.startMoveIn(progress, received, math.Abs(progress-s.stopTarget()))
}

// startMoveIn is startMove with the duration the server named: a create received in the middle of a move carries
// the remaining time as GOLevel - ServerTime and must not snap to the destination floor.
func (s *TransportState) startMoveIn(progress float64, received time.Time, duration float64) {
	s.AnchorAt = received
	s.moving = true
	s.resting = false
	s.fromMS = progress
	s.toMS = s.stopTarget()
	s.durMS = duration
}

// remainingMoveMS is the time left of the move a stop-frame create describes: GOLevel is the game time the move
// ends and the ServerTime block the game time it was sent at (GameObject.cpp:275, BaseEntity.cpp:437-438). Both are
// uint32 game milliseconds; a deadline in the past (or more than one period away) is no move.
func (s *TransportState) remainingMoveMS() (float64, bool) {
	if s == nil || !s.HasServerTime || !s.levelKnown {
		return 0, false
	}
	// Level is a uint32 game time that sits in an int32 field (GameObjectData::Level): read the bit pattern, not its
	// sign, so a deadline with the high bit set (or one that wrapped past zero) is still a deadline.
	remaining := int64(uint32(s.LevelMS) - s.ServerTime)
	if remaining <= 0 {
		return 0, false
	}
	// A deadline in the future is at most one path away. Without animation data the period is unknown, so use a
	// bound far beyond any transport path (a past deadline wraps to billions of milliseconds and is rejected).
	bound := int64(transportMoveBoundMS)
	if s.Anim != nil && s.Anim.Period > 0 {
		bound = int64(s.Anim.Period)
	}
	if remaining > bound {
		return 0, false
	}
	return float64(remaining), true
}

// anchorCreate sets the runtime anchor of a freshly created transport from its create block. Stop tracking comes
// from the wire (GOState, PauseTimes, Level against ServerTime) even when the client has no animation data, so a
// parked lift still reports stopped; only the position needs the tables.
func (s *TransportState) anchorCreate(received time.Time) {
	s.AnchorAt = received
	period := 0.0
	if s.Anim.Animated() {
		period = float64(s.Anim.Period)
	}
	base := 0.0
	if s.PathProgress != nil && period > 0 {
		base = float64(*s.PathProgress) * period
	}
	if len(s.PauseTimes) == 0 {
		if s.Anim.Animated() {
			s.freeBase, s.hasFreeBase = base, true
		}
		return
	}
	// A create received in the middle of a move carries the progress it has reached and the deadline in GOLevel:
	// interpolate from that progress for the time left, never snap to the destination (the state is already the
	// destination floor while the lift is still travelling).
	if remaining, ok := s.remainingMoveMS(); ok {
		if period <= 0 {
			base = 0 // no animation data: progress is unknown, but the deadline still says "moving"
		}
		s.startMoveIn(base, received, remaining)
		return
	}
	if s.State >= goStateTransportStopped && int(s.State)-int(goStateTransportStopped) < len(s.PauseTimes) {
		s.resting, s.restMS = true, s.stopTarget()
		return
	}
	if s.HasServerTime && s.levelKnown {
		// The deadline has passed (Level at or before ServerTime): state 24 is the first floor, 25+n its frame. The
		// server may still be holding the last progress it sent, so do not invent a new trip from it.
		s.resting, s.restMS = true, s.stopTarget()
		return
	}
	// No clock anchor to say when the move ends: state 24 with stop frames is the one case with nowhere else to go.
	if period > 0 {
		s.startMove(base, received)
	}
}

// ProgressMS is the elevator's path progress at now, in milliseconds into the period.
func (s *TransportState) ProgressMS(now time.Time) float64 {
	if s == nil || !s.Anim.Animated() {
		return 0
	}
	period := float64(s.Anim.Period)
	if len(s.PauseTimes) == 0 {
		if !s.hasFreeBase {
			return 0
		}
		p := math.Mod(s.freeBase+float64(now.Sub(s.AnchorAt).Milliseconds()), period)
		if p < 0 {
			p += period
		}
		return p
	}
	if s.moving {
		frac := 1.0
		if s.durMS > 0 {
			frac = float64(now.Sub(s.AnchorAt).Milliseconds()) / s.durMS
		}
		frac = min(max(frac, 0), 1)
		var p float64
		if s.Inverted {
			// GameObject.cpp:243-251: backwards from the source towards the target (0 while moving).
			target := s.toMS
			between := s.fromMS - target
			for between < 0 {
				between += period
			}
			p = s.fromMS - between*frac
			for p < 0 {
				p += period
			}
			return p
		}
		// GameObject.cpp:230-242: forwards; a moving elevator's target is the period's end (1.0).
		target := s.toMS
		if s.State == goStateTransportActive {
			target = period
		}
		between := target - s.fromMS
		for between < 0 {
			between += period
		}
		p = s.fromMS + between*frac
		for p > period {
			p -= period
		}
		if p == period {
			p = 0 // uint32(period * 1.0) % period
		}
		return p
	}
	if s.resting {
		return s.restMS
	}
	return 0
}

// PositionAt is the object's world position at now: for a boat or zeppelin on its rebuilt path, the path position
// at its anchored path time; for an elevator, the path node pair around the progress, linearly interpolated,
// multiplied by the parent rotation (a G3D row vector times the matrix, GameObject.cpp:322-334) and moved to the
// stationary position. ok is false when the entry has neither data.
func (s *TransportState) PositionAt(now time.Time) (x, y, z float32, ok bool) {
	if s == nil {
		return 0, 0, 0, false
	}
	if s.Kind == TransportMap {
		x, y, z, _, _, ok = s.PathPositionAt(now)
		return x, y, z, ok
	}
	if !s.Anim.Animated() {
		return 0, 0, 0, false
	}
	progress := s.ProgressMS(now)
	prev, next := s.Anim.prevNext(progress)
	if prev == nil || next == nil {
		return 0, 0, 0, false
	}
	dst := next.Pos
	if prev.Pos != next.Pos && next.TimeIndex != prev.TimeIndex {
		frac := float32((progress - prev.TimeIndex) / (next.TimeIndex - prev.TimeIndex))
		dst = [3]float32{
			prev.Pos[0] + (next.Pos[0]-prev.Pos[0])*frac,
			prev.Pos[1] + (next.Pos[1]-prev.Pos[1])*frac,
			prev.Pos[2] + (next.Pos[2]-prev.Pos[2])*frac,
		}
	}
	dst = rotateByQuaternion(dst, s.Quat)
	return dst[0] + s.Stationary[0], dst[1] + s.Stationary[1], dst[2] + s.Stationary[2], true
}

// PathPositionAt is a boat's or zeppelin's world position, facing and map at now: Transport::Update's
// ComputePosition on the path time PathMS anchors. ok is false while the path or its time anchor is unknown.
func (s *TransportState) PathPositionAt(now time.Time) (x, y, z, o float32, mapID uint32, ok bool) {
	if s == nil || s.Kind != TransportMap || s.Path == nil {
		return 0, 0, 0, 0, 0, false
	}
	ms, ok := s.PathMS(now)
	if !ok || ms < 0 {
		return 0, 0, 0, 0, 0, false
	}
	if ms > math.MaxUint32 {
		return 0, 0, 0, 0, 0, false
	}
	return s.Path.ComputePosition(uint32(ms))
}

// rotateByQuaternion multiplies v by the rotation matrix of q, as G3D's Vector3 * Matrix3 does: the row vector
// times the matrix (Matrix3.h:385-397, Matrix3.cpp:122-142). The quaternion is (x, y, z, w), unitized first; a zero
// quaternion is the identity it defaults to (QuaternionData(), QuaternionData.h:28-31).
func rotateByQuaternion(v [3]float32, q [4]float32) [3]float32 {
	x, y, z, w := float64(q[0]), float64(q[1]), float64(q[2]), float64(q[3])
	if n := math.Sqrt(x*x + y*y + z*z + w*w); n > 0 {
		x, y, z, w = x/n, y/n, z/n, w/n
	} else {
		x, y, z, w = 0, 0, 0, 1
	}
	xx, yy, zz := 2*x*x, 2*y*y, 2*z*z
	xy, xz, xw := 2*x*y, 2*x*z, 2*x*w
	yz, yw, zw := 2*y*z, 2*y*w, 2*z*w
	m00, m01, m02 := 1-yy-zz, xy-zw, xz+yw
	m10, m11, m12 := xy+zw, 1-xx-zz, yz-xw
	m20, m21, m22 := xz-yw, yz+xw, 1-xx-yy
	vx, vy, vz := float64(v[0]), float64(v[1]), float64(v[2])
	return [3]float32{
		float32(vx*m00 + vy*m10 + vz*m20),
		float32(vx*m01 + vy*m11 + vz*m21),
		float32(vx*m02 + vy*m12 + vz*m22),
	}
}

// PathMS is the transport's path time at now: the elevator's progress, or a boat's (ServerTime + TimeOffset + the
// time since the create arrived) modulo the period (Transport.h:83-84, spec of the GameObject block's TimeOffset).
// ok is false when the transport's period is unknown.
func (s *TransportState) PathMS(now time.Time) (ms int64, ok bool) {
	if s == nil {
		return 0, false
	}
	switch s.Kind {
	case TransportElevator:
		if s.Anim.Animated() {
			return int64(s.ProgressMS(now)), true
		}
	case TransportMap:
		period := int64(s.LevelMS)
		if period <= 0 && s.Path != nil {
			period = int64(s.Path.TotalPathTime)
		}
		if period <= 0 || s.pathUnknown {
			return 0, false
		}
		base := int64(s.ServerTime) + int64(s.TimeOffset)
		if !s.Stopped {
			base += now.Sub(s.AnchorAt).Milliseconds()
		}
		p := base % period
		if p < 0 {
			p += period
		}
		return p, true
	}
	return 0, false
}

// StoppedAt says whether the transport is standing still at now: a boat by its stopped flag, an elevator between
// stop frames or after reaching one, never one without stop frames.
func (s *TransportState) StoppedAt(now time.Time) bool {
	if s == nil {
		return false
	}
	if s.Kind == TransportMap {
		return s.Stopped
	}
	if len(s.PauseTimes) == 0 {
		return false
	}
	if s.moving {
		// The move's end is a stop: the C++ leaves newProgress at stopTargetTime once Level passes. State 24 is the
		// first floor (progress 0) for an elevator with stop frames, 25+n a later one; either holds once the deadline
		// has passed.
		if s.durMS <= 0 {
			return true
		}
		return now.Sub(s.AnchorAt).Milliseconds() >= int64(s.durMS)
	}
	return s.resting
}

// PositionSource names where the object's reported position comes from: "animated" from the animation tables (an
// elevator) or the rebuilt path (a boat or zeppelin), "stationary" from the create block's stationary position,
// "unknown" when the server sends no position this round can use (a boat without TaxiPathNode data or without its
// template's query answer: the create's stationary position is 0,0,0 and is never its place, GameObject.cpp:884).
func (s *TransportState) PositionSource(positioned bool) string {
	if s == nil {
		return ""
	}
	switch {
	case s.Animated():
		return "animated"
	case s.Kind == TransportMap:
		if s.Path != nil && !s.pathUnknown && s.PeriodMS() > 0 {
			return "animated"
		}
		return "unknown"
	case positioned:
		return "stationary"
	default:
		return "unknown"
	}
}

// rotateOffset puts a transport-local offset into the world, as Position::RelocateOffset does (Position.cpp:34-40):
// the offset rotated by the transport's orientation and added to its position.
func rotateOffset(x, y, z, o float32, offset [3]float32) (float32, float32, float32) {
	cos, sin := float32(math.Cos(float64(o))), float32(math.Sin(float64(o)))
	return x + offset[0]*cos - offset[1]*sin, y + offset[1]*cos + offset[0]*sin, z + offset[2]
}
