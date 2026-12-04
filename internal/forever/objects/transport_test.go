package objects

// Transports, phase 1: the create/values/relay blocks that describe an elevator, the tram and a boat, and the
// placement maths of GameObject.cpp:140-445 and TransportMgr.cpp:546-701. Every packet here is written field by
// field after the C++ writers (BaseEntity::BuildMovementUpdate, GameObjectData::WriteCreate/WriteUpdate,
// MovementPackets.cpp's MovementInfo and TransportInfo writers, MonsterMove::Write); no capture is used.

import (
	"math"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/db2"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// transportMoveSpec is one hand-built create movement block: the 21 create-object flag bits, then the blocks the
// set flags carry in BaseEntity::BuildMovementUpdate's order (BaseEntity.cpp:252-500).
type transportMoveSpec struct {
	stationary        bool
	rotation          bool
	gameObject        bool
	serverTime        bool
	movementTransport bool
	moveTransport     *TransportInfo // the MovementTransport block (and the movement block's HasTransport)

	stationaryPos [4]float32
	serverTimeMS  uint32
	// GameObject block.
	isTransport     bool
	timeOffset      uint32
	nextStop        uint32
	hasNextStop     bool
	stopped         bool
	hasPathProgress bool
	pathProgress    float32
	pause           []uint32
}

func buildTransportMove(s transportMoveSpec) []byte {
	b := wire.NewWriter()
	// HasEntityPosition, NoBirthAnim, EnablePortals, PlayHoverAnim, ThisIsYou, MovementUpdate, MovementTransport,
	// Stationary, CombatVictim, ServerTime, Vehicle, AnimKit, Rotation, GameObject, SmoothPhasing, SceneObject,
	// ActivePlayer, Conversation, Room, Decor, MeshObject.
	flags := []bool{true, false, false, false, false, false, s.movementTransport, s.stationary, false, s.serverTime,
		false, false, s.rotation, s.gameObject, false, false, false, false, false, false, false}
	for _, set := range flags {
		b.WriteBit(set)
	}
	b.FlushBits()
	b.WriteU32(uint32(len(s.pause)))
	if s.movementTransport {
		wire.WritePackedGUID(b, s.moveTransport.GUID)
		b.WriteFloat32(s.moveTransport.X)
		b.WriteFloat32(s.moveTransport.Y)
		b.WriteFloat32(s.moveTransport.Z)
		b.WriteFloat32(s.moveTransport.O)
		b.WriteU8(uint8(s.moveTransport.Seat))
		b.WriteU32(s.moveTransport.Time)
		b.WriteBit(s.moveTransport.PrevTime != 0)
		b.WriteBit(s.moveTransport.VehicleID != 0)
		b.FlushBits()
		if s.moveTransport.PrevTime != 0 {
			b.WriteU32(s.moveTransport.PrevTime)
		}
		if s.moveTransport.VehicleID != 0 {
			b.WriteU32(s.moveTransport.VehicleID)
		}
	}
	if s.stationary {
		for _, v := range s.stationaryPos {
			b.WriteFloat32(v)
		}
	}
	if s.serverTime {
		b.WriteU32(s.serverTimeMS)
	}
	if s.rotation {
		b.WriteU64(1 << 42) // GetPackedLocalRotation
	}
	if s.gameObject {
		b.WriteU32(0) // WorldEffectID
		b.WriteBit(false)
		b.WriteBit(s.isTransport)
		b.WriteBit(s.hasPathProgress)
		b.FlushBits()
		if s.isTransport {
			b.WriteU32(s.timeOffset)
			b.WriteU32(s.nextStop)
			b.WriteBit(s.hasNextStop)
			b.WriteBit(s.stopped)
			b.WriteBit(false)
			b.FlushBits()
		}
		if s.hasPathProgress {
			b.WriteFloat32(s.pathProgress)
		}
	}
	for _, p := range s.pause {
		b.WriteU32(p)
	}
	return b.Bytes()
}

// goCreateValues writes ObjectData::WriteCreate and GameObjectData::WriteCreate (UpdateFields.cpp:7515-7570).
type goCreateSpec struct {
	entry      int32
	displayID  int32
	typeID     int8
	state      int8
	level      int32
	dynFlags   uint32
	parentQuat [4]float32
}

func goCreateValues(s goCreateSpec) []byte {
	v := wire.NewWriter()
	v.WriteU8(0) // no UpdateFieldFlag
	v.WriteU8(fragCGObject)
	v.WriteU8(0xFF)
	v.WriteU8(1) // CGObject exists
	v.WriteI32(s.entry)
	v.WriteU32(s.dynFlags)
	v.WriteFloat32(1)
	v.WriteI32(s.displayID)
	v.WriteU32(0) // SpellVisualID
	v.WriteU32(0) // StateSpellVisualID
	v.WriteU32(0) // SpawnTrackingStateAnimID
	v.WriteU32(0) // SpawnTrackingStateAnimKitID
	v.WriteU32(0) // StateWorldEffectIDs count
	v.WriteU32(0) // StateWorldEffectsQuestObjectiveID
	writeZeroGUID(v)
	writeZeroGUID(v)
	v.WriteU32(0) // Flags
	v.WriteU32(0) // FlagsB
	for _, q := range s.parentQuat {
		v.WriteFloat32(q)
	}
	v.WriteI32(0)       // FactionTemplate
	v.WriteI32(s.level) // Level (the Classic int32 at +0x74)
	v.WriteU8(uint8(s.state))
	v.WriteU8(uint8(s.typeID))
	v.WriteU8(0)        // PercentHealth
	v.WriteU32(0)       // ArtKit
	v.WriteU32(0)       // EnableDoodadSets count
	v.WriteU32(0)       // CustomParam
	v.WriteI32(s.level) // Level, written a second time
	v.WriteU32(0)       // AnimGroupInstance
	v.WriteU32(0)       // UiWidgetItemID
	v.WriteU32(0)       // UiWidgetItemQuality
	v.WriteU32(0)       // UiWidgetItemCount
	v.WriteU32(0)       // WorldEffects count
	v.WriteBit(false)
	v.FlushBits()
	return v.Bytes()
}

// goValuesBody is a values update that changes the given Classic GameObjectData bits (UpdateFields.cpp:7571-7750).
func goValuesBody(bits uint32, write func(*wire.Buffer)) []byte {
	v := wire.NewWriter()
	v.WriteU8(0)
	v.WriteU8(0)
	v.WriteU8(0x03) // CGObject: exists and changed
	v.WriteU32(1 << TypeGameObject)
	v.WriteBits(uint64(bits), 28)
	v.FlushBits()
	write(v)
	v.WriteBit(false) // no assist action
	v.FlushBits()
	return v.Bytes()
}

func TestTransportParseElevatorCreate(t *testing.T) {
	guid := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	parent := [4]float32{0, 0, 0, 1}
	values := goCreateValues(goCreateSpec{entry: 9001, displayID: 100, typeID: goTypeTransport, state: goStateTransportActive, level: 12345, parentQuat: parent})
	move := buildTransportMove(transportMoveSpec{
		stationary: true, rotation: true, gameObject: true,
		stationaryPos:   [4]float32{100, 200, 30, 0.5},
		hasPathProgress: true, pathProgress: 0.25,
		pause: []uint32{4000, 7000},
	})
	u := mustUpdate(t, buildUpdate(buildCreateBlock(guid, TypeGameObject, move, values)))
	b := u.Blocks[0]
	if b.Movement == nil {
		t.Fatal("no movement block")
	}
	mv := b.Movement
	if !mv.Stationary || !mv.Rotation || !mv.GameObject {
		t.Fatalf("flags: %+v", mv)
	}
	if mv.StationaryPosition != [4]float32{100, 200, 30, 0.5} {
		t.Fatalf("stationary %v", mv.StationaryPosition)
	}
	if mv.PathProgress == nil || *mv.PathProgress != 0.25 {
		t.Fatalf("path progress %v", mv.PathProgress)
	}
	if len(mv.PauseTimes) != 2 || mv.PauseTimes[0] != 4000 || mv.PauseTimes[1] != 7000 {
		t.Fatalf("pause times %v", mv.PauseTimes)
	}
	if mv.IsTransport || mv.TimeOffset != 0 || mv.IsStopped {
		t.Fatalf("a lift is no boat: %+v", mv)
	}
	if b.Info.Entry != 9001 || b.Info.GOType != goTypeTransport || b.Info.GOState != goStateTransportActive || b.Info.GOLevel != 12345 {
		t.Fatalf("values: entry %d type %d state %d level %d", b.Info.Entry, b.Info.GOType, b.Info.GOState, b.Info.GOLevel)
	}
	if b.Info.GOParentRotation != parent {
		t.Fatalf("parent rotation %v", b.Info.GOParentRotation)
	}
	// The model keeps the create's ParentRotation and Level: the create's presence set must carry both.
	w := NewWorld(0)
	w.Apply(u, time.Unix(1700000000, 0))
	o, ok := w.Object(guid)
	if !ok || o.Info.GOParentRotation != parent || o.Info.GOLevel != 12345 {
		t.Fatalf("the model's create values: %+v", o.Info)
	}
}

func TestTransportParseMapTransportCreate(t *testing.T) {
	guid := wire.GUID{Low: 0x52, High: 0xF110000000000000}
	values := goCreateValues(goCreateSpec{entry: 20808, displayID: 301, typeID: goTypeMapObjTransport, state: goStateTransportActive, level: 240000})
	move := buildTransportMove(transportMoveSpec{
		stationary: true, gameObject: true, serverTime: true,
		stationaryPos: [4]float32{0, 0, 0, 0}, serverTimeMS: 7777,
		isTransport: true, timeOffset: 1234, nextStop: 5678, hasNextStop: true, stopped: true,
	})
	u := mustUpdate(t, buildUpdate(buildCreateBlock(guid, TypeGameObject, move, values)))
	mv := u.Blocks[0].Movement
	if mv == nil || !mv.ServerTime || mv.ServerTimeValue != 7777 {
		t.Fatalf("server time: %+v", mv)
	}
	if !mv.IsTransport || mv.TimeOffset != 1234 || !mv.HasNextStopTimestamp || mv.NextStopTimestamp != 5678 || !mv.IsStopped {
		t.Fatalf("game object block: %+v", mv)
	}
	if mv.PathProgress != nil {
		t.Fatalf("a boat has no path progress: %v", *mv.PathProgress)
	}
	if u.Blocks[0].Info.GOType != goTypeMapObjTransport || u.Blocks[0].Info.GOLevel != 240000 {
		t.Fatalf("values: type %d level %d", u.Blocks[0].Info.GOType, u.Blocks[0].Info.GOLevel)
	}
}

func TestTransportParseUnitTransportBlock(t *testing.T) {
	guid := wire.GUID{Low: 0x53, High: 0xF130000000000000}
	tguid := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	values := buildUnitCreate(unitCreateSpec{})
	move := buildTransportMove(transportMoveSpec{
		movementTransport: true,
		moveTransport:     &TransportInfo{GUID: tguid, X: 1.5, Y: -2.5, Z: 0.25, O: 0.75, Seat: 3, Time: 4242},
	})
	u := mustUpdate(t, buildUpdate(buildCreateBlock(guid, TypeUnit, move, values)))
	mv := u.Blocks[0].Movement
	if mv == nil || mv.Transport == nil {
		t.Fatalf("no transport: %+v", mv)
	}
	want := TransportInfo{GUID: tguid, X: 1.5, Y: -2.5, Z: 0.25, O: 0.75, Seat: 3, Time: 4242}
	if *mv.Transport != want {
		t.Fatalf("transport %+v", *mv.Transport)
	}
}

func TestTransportParseMoveUpdate(t *testing.T) {
	guid := wire.GUID{Low: 0x54, High: 0xF130000000000000}
	tguid := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	b := wire.NewWriter()
	WriteMovementInfo(b, MovementInfo{
		GUID: guid, Time: 10, X: 5, Y: 6, Z: 7, O: 0.5,
		Transport: &TransportInfo{GUID: tguid, X: 0.5, Y: 0.25, Z: 0, O: 1, Seat: -1, Time: 11, PrevTime: 9},
	})
	mu, err := ParseMoveUpdate(b.Bytes())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if mu.Info.Transport == nil || mu.Info.Transport.GUID != tguid || mu.Info.Transport.PrevTime != 9 {
		t.Fatalf("transport %+v", mu.Info.Transport)
	}

	// The relay applies to the model's object and a later relay without a transport clears it.
	now := time.Unix(1700000000, 0)
	w := NewWorld(0)
	w.Apply(mustUpdate(t, buildUpdate(buildCreateBlock(guid, TypeUnit, buildTransportMove(transportMoveSpec{movementTransport: true, moveTransport: &TransportInfo{GUID: tguid}}), buildUnitCreate(unitCreateSpec{})))), now)
	w.ApplyMoveUpdate(mu.Info, nil, now.Add(time.Second))
	o, ok := w.Object(guid)
	if !ok || o.Transport == nil || o.Transport.GUID != tguid || o.Transport.X != 0.5 {
		t.Fatalf("the relay's transport: %+v", o.Transport)
	}
	w.ApplyMoveUpdate(MovementInfo{GUID: guid, Time: 12, X: 5, Y: 6, Z: 7}, nil, now.Add(2*time.Second))
	o, _ = w.Object(guid)
	if o.Transport != nil {
		t.Fatalf("a relay without a transport must clear it: %+v", o.Transport)
	}
}

func buildMonsterMoveLocal(transport wire.GUID) []byte {
	b := wire.NewWriter()
	wire.WritePackedGUID(b, wire.GUID{Low: 0x55, High: 0xF130000000000000}) // MoverGUID
	b.WriteU32(1)                                                           // ID
	b.WriteU32(0)                                                           // Flags
	b.WriteU8(0)                                                            // Face
	b.WriteI32(0)                                                           // Elapsed
	b.WriteU32(2000)                                                        // MoveTime
	b.WriteU32(0)                                                           // FadeObjectTime
	b.WriteU8(0)                                                            // Mode
	wire.WritePackedGUID(b, transport)
	b.WriteU8(0) // VehicleSeat
	b.WriteBits(0, 16)
	b.WriteBit(false) // VehicleExitVoluntary
	b.WriteBit(false) // TaxiSmoothing
	b.WriteBits(0, 16)
	for range 6 {
		b.WriteBit(false) // filter, spell effect, jump, turn, anim tier, spell visual
	}
	b.FlushBits()
	b.WriteBit(false) // CrzTeleport
	b.WriteBit(false) // StopUseFaceDirection
	b.WriteBits(0, 3) // StopSplineStyle
	b.FlushBits()
	b.WriteFloat32(1) // StartX
	b.WriteFloat32(2) // StartY
	b.WriteFloat32(3) // StartZ
	return b.Bytes()
}

func TestTransportParseMonsterMoveLocal(t *testing.T) {
	tguid := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	m, err := ParseMonsterMove(buildMonsterMoveLocal(tguid))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if m.TransportGUID != tguid || !m.Local {
		t.Fatalf("transport %v local %v", m.TransportGUID, m.Local)
	}

	// Applying it keeps the mover's last world position: the points are transport-local.
	now := time.Unix(1700000000, 0)
	w := NewWorld(0)
	guid := m.MoverGUID
	w.Apply(mustUpdate(t, buildUpdate(buildCreateBlock(guid, TypeUnit, buildTransportMove(transportMoveSpec{movementTransport: true, moveTransport: &TransportInfo{GUID: tguid}}), buildUnitCreate(unitCreateSpec{})))), now)
	w.ApplyMoveUpdate(MovementInfo{GUID: guid, X: 40, Y: 50, Z: 60}, nil, now)
	w.ApplyMonsterMove(m, now.Add(time.Second))
	o, ok := w.Object(guid)
	if !ok {
		t.Fatal("the mover is not in the model")
	}
	if x, y, z := o.Position(now.Add(1500 * time.Millisecond)); x != 40 || y != 50 || z != 60 {
		t.Fatalf("a local spline moved the world position: %.1f %.1f %.1f", x, y, z)
	}
	if o.Spline == nil || !o.Spline.Local {
		t.Fatalf("the local spline is not kept: %+v", o.Spline)
	}
	// The spline names the ride: a local one names the transport, a world-space one clears it.
	if o.Transport == nil || o.Transport.GUID != tguid {
		t.Fatalf("a local spline did not name its ride: %+v", o.Transport)
	}
	other := wire.GUID{Low: 0x99, High: 0xF110000000000000}
	next := *m
	next.TransportGUID, next.Local = other, true
	w.ApplyMonsterMove(&next, now.Add(2*time.Second))
	o, _ = w.Object(guid)
	if o.Transport == nil || o.Transport.GUID != other {
		t.Fatalf("a new ride: %+v", o.Transport)
	}
	world := *m
	world.TransportGUID, world.Local = wire.GUID{}, false
	w.ApplyMonsterMove(&world, now.Add(3*time.Second))
	o, _ = w.Object(guid)
	if o.Transport != nil {
		t.Fatalf("a world-space spline kept the ride: %+v", o.Transport)
	}
}

func TestTransportValuesUpdate(t *testing.T) {
	guid := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	now := time.Unix(1700000000, 0)
	w := NewWorld(0)
	create := buildCreateBlock(guid, TypeGameObject,
		buildTransportMove(transportMoveSpec{stationary: true, gameObject: true, stationaryPos: [4]float32{1, 2, 3, 0}, hasPathProgress: true}),
		goCreateValues(goCreateSpec{entry: 9001, typeID: goTypeTransport, state: goStateTransportActive, parentQuat: [4]float32{0, 0, 0, 1}}))
	w.Apply(mustUpdate(t, buildUpdate(create)), now)

	quat := [4]float32{0, 0, 0.70710677, 0.70710677}
	// Classic bit 16 is Level (written twice), bit 14 ParentRotation, bit 17 State (UpdateFields.cpp:7680-7773).
	body := goValuesBody(1<<16|1<<14|1<<17, func(v *wire.Buffer) {
		for _, q := range quat {
			v.WriteFloat32(q)
		}
		v.WriteI32(777) // Level, the first copy
		v.WriteU8(25)   // State
		v.WriteI32(777) // Level, the second copy
	})
	w.Apply(mustUpdate(t, buildValuesUpdate(guid, body)), now)
	o, ok := w.Object(guid)
	if !ok {
		t.Fatal("no object")
	}
	if o.Info.GOState != 25 || o.Info.GOLevel != 777 || o.Info.GOParentRotation != quat {
		t.Fatalf("values: state %d level %d quat %v", o.Info.GOState, o.Info.GOLevel, o.Info.GOParentRotation)
	}
}

// animationTable builds one entry: nodes at 0, 1000, 2000 and 3000 ms around a square.
func animationTable(t *testing.T) *TransportTable {
	t.Helper()
	tbl := NewTransportTable([]db2.TransportAnimationRow{
		{ID: 4, TransportID: 9001, TimeIndex: 3000, Pos: [3]float32{0, 10, 0}},
		{ID: 1, TransportID: 9001, TimeIndex: 0, Pos: [3]float32{0, 0, 0}},
		{ID: 3, TransportID: 9001, TimeIndex: 2000, Pos: [3]float32{10, 10, 0}},
		{ID: 2, TransportID: 9001, TimeIndex: 1000, Pos: [3]float32{10, 0, 0}},
	}, nil)
	a := tbl.Get(9001)
	if a == nil || a.Period != 3000 || len(a.Nodes) != 4 {
		t.Fatalf("table: %+v", a)
	}
	if a.Nodes[0].TimeIndex != 0 || a.Nodes[3].TimeIndex != 3000 {
		t.Fatalf("nodes not ordered: %+v", a.Nodes)
	}
	return tbl
}

func freeRunState(anim *TransportAnimation, pathProgress float32) *TransportState {
	return &TransportState{
		Kind: TransportElevator, Entry: 9001, State: goStateTransportActive, Anim: anim,
		PathProgress: &pathProgress, Stationary: [3]float32{100, 200, 30},
	}
}

func TestTransportProgressWraps(t *testing.T) {
	now := time.Unix(1700000000, 0)
	st := freeRunState(tblAnimation(t), 0)
	st.anchorCreate(now)
	cases := []struct {
		at   time.Duration
		want [3]float32
	}{
		{0, [3]float32{100, 200, 30}}, // node 0
		{500 * time.Millisecond, [3]float32{105, 200, 30}},
		{1000 * time.Millisecond, [3]float32{110, 200, 30}}, // exactly on node 1
		{1500 * time.Millisecond, [3]float32{110, 205, 30}},
		{3500 * time.Millisecond, [3]float32{105, 200, 30}}, // wrapped: 500 ms into the next period
	}
	for _, c := range cases {
		x, y, z, ok := st.PositionAt(now.Add(c.at))
		if !ok || !near(x, c.want[0]) || !near(y, c.want[1]) || !near(z, c.want[2]) {
			t.Fatalf("%s: %.2f %.2f %.2f", c.at, x, y, z)
		}
	}
}

// tblAnimation is the animationTable helper for the maths tests, without a testing.T.
func tblAnimation(t *testing.T) *TransportAnimation {
	t.Helper()
	return animationTable(t).Get(9001)
}

func TestTransportLowerBoundEdges(t *testing.T) {
	a := animationTable(t).Get(9001)
	// Before the first node: previous is the last, next the first (TransportMgr.cpp:655-701).
	prev, next := a.prevNext(-100)
	if prev.TimeIndex != 3000 || next.TimeIndex != 0 {
		t.Fatalf("before the first: prev %v next %v", prev.TimeIndex, next.TimeIndex)
	}
	// Exactly on a node: the node is next, its predecessor previous.
	prev, next = a.prevNext(1000)
	if prev.TimeIndex != 0 || next.TimeIndex != 1000 {
		t.Fatalf("on node 1: prev %v next %v", prev.TimeIndex, next.TimeIndex)
	}
	// After the last: previous is the last, next wraps to the first.
	prev, next = a.prevNext(3500)
	if prev.TimeIndex != 3000 || next.TimeIndex != 0 {
		t.Fatalf("after the last: prev %v next %v", prev.TimeIndex, next.TimeIndex)
	}
	// The wrap interpolates with the negative denominator the C++ has: t=3500 between last (3000, y=10) and
	// first (0, y=0) gives y = 10 + (0-10)*(3500-3000)/(0-3000) = 11.67.
	prev, next = a.prevNext(3500)
	frac := float32((3500 - prev.TimeIndex) / (next.TimeIndex - prev.TimeIndex))
	if !near(prev.Pos[1]+(next.Pos[1]-prev.Pos[1])*frac, 11.666667) {
		t.Fatalf("the wrap lerp: %.4f", prev.Pos[1]+(next.Pos[1]-prev.Pos[1])*frac)
	}
}

func TestTransportParentRotationConvention(t *testing.T) {
	// One node at (1, 0, 0) at the period's end: the position is the node, rotated by the parent rotation.
	tbl := NewTransportTable([]db2.TransportAnimationRow{
		{ID: 1, TransportID: 9001, TimeIndex: 1000, Pos: [3]float32{1, 0, 0}},
	}, nil)
	a := tbl.Get(9001)
	// Quaternion (x, y, z, w) = 90 degrees about Z: G3D's row vector times the matrix takes (1,0,0) to (0,-1,0).
	q := float32(math.Sin(math.Pi / 4))
	rot := &TransportState{Kind: TransportElevator, Entry: 9001, Anim: a, Quat: [4]float32{0, 0, q, q}}
	x, y, z, ok := rot.PositionAt(time.Unix(1700000000, 0))
	if !ok || !near(x, 0) || !near(y, -1) || !near(z, 0) {
		t.Fatalf("90 degrees: %.3f %.3f %.3f", x, y, z)
	}
	identity := &TransportState{Kind: TransportElevator, Entry: 9001, Anim: a, Quat: [4]float32{0, 0, 0, 1}}
	x, y, z, _ = identity.PositionAt(time.Unix(1700000000, 0))
	if !near(x, 1) || !near(y, 0) || !near(z, 0) {
		t.Fatalf("identity: %.3f %.3f %.3f", x, y, z)
	}
}

func TestTransportElevatorMovesBetweenReads(t *testing.T) {
	now := time.Unix(1700000000, 0)
	tbl := NewTransportTable([]db2.TransportAnimationRow{
		{ID: 1, TransportID: 9001, TimeIndex: 0, Pos: [3]float32{0, 0, 0}},
		{ID: 2, TransportID: 9001, TimeIndex: 2000, Pos: [3]float32{0, 10, 0}},
	}, nil)
	guid := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	w := NewWorld(0)
	w.SetTransportTable(tbl)
	payload := buildUpdate(buildCreateBlock(guid, TypeGameObject,
		buildTransportMove(transportMoveSpec{stationary: true, gameObject: true, stationaryPos: [4]float32{100, 200, 30, 0}, hasPathProgress: true, pathProgress: 0}),
		goCreateValues(goCreateSpec{entry: 9001, typeID: goTypeTransport, state: goStateTransportActive})))
	w.Apply(mustUpdate(t, payload), now)
	o, ok := w.Object(guid)
	if !ok {
		t.Fatal("no elevator")
	}
	x0, y0, z0 := o.Position(now)
	x1, y1, z1 := o.Position(now.Add(time.Second))
	if !near(x0, 100) || !near(y0, 200) || !near(z0, 30) {
		t.Fatalf("at create: %.2f %.2f %.2f", x0, y0, z0)
	}
	if !near(x1, 100) || !near(y1, 205) || !near(z1, 30) {
		t.Fatalf("one second later: %.2f %.2f %.2f", x1, y1, z1)
	}
	if o.TransportState == nil || o.TransportState.PositionSource(o.Positioned) != "animated" {
		t.Fatalf("position source: %+v", o.TransportState)
	}
}

func TestTransportPassengerFollowsElevator(t *testing.T) {
	now := time.Unix(1700000000, 0)
	transport := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	unit := wire.GUID{Low: 0x61, High: 0xF130000000000000}
	tbl := NewTransportTable([]db2.TransportAnimationRow{
		{ID: 1, TransportID: 9001, TimeIndex: 0, Pos: [3]float32{0, 0, 0}},
		{ID: 2, TransportID: 9001, TimeIndex: 1000, Pos: [3]float32{0, 10, 0}},
	}, nil)
	w := NewWorld(0)
	w.SetTransportTable(tbl)
	// The lift's orientation is pi/2, so the passenger's (1, 0, 0) offset points along +Y.
	lift := buildCreateBlock(transport, TypeGameObject,
		buildTransportMove(transportMoveSpec{stationary: true, gameObject: true, stationaryPos: [4]float32{100, 200, 30, float32(math.Pi / 2)}, hasPathProgress: true}),
		goCreateValues(goCreateSpec{entry: 9001, typeID: goTypeTransport, state: goStateTransportActive}))
	passenger := buildCreateBlock(unit, TypeUnit,
		buildTransportMove(transportMoveSpec{movementTransport: true, moveTransport: &TransportInfo{GUID: transport, X: 1}}),
		buildUnitCreate(unitCreateSpec{}))
	w.Apply(mustUpdate(t, buildUpdate(lift, passenger)), now)
	o, ok := w.Object(unit)
	if !ok {
		t.Fatal("no passenger")
	}
	x0, y0, z0 := w.PositionOf(o, now)
	if !near(x0, 100) || !near(y0, 201) || !near(z0, 30) {
		t.Fatalf("aboard at create: %.2f %.2f %.2f", x0, y0, z0)
	}
	x1, y1, z1 := w.PositionOf(o, now.Add(500*time.Millisecond))
	if !near(x1, 100) || !near(y1, 206) || !near(z1, 30) {
		t.Fatalf("aboard 500 ms later: %.2f %.2f %.2f", x1, y1, z1)
	}
	// A transport-local monster move walks the passenger across the deck: its points are local offsets, so the row
	// follows them and keeps the destination once the spline ends.
	local := &MonsterMove{
		MoverGUID: unit, TransportGUID: transport, Local: true,
		StartX: 1, StartY: 0, StartZ: 0, DestX: 5, DestY: 0, DestZ: 0, MoveTime: 1000,
	}
	w.ApplyMonsterMove(local, now)
	o, ok = w.Object(unit)
	if !ok {
		t.Fatal("the passenger left the model")
	}
	x2, y2, z2 := w.PositionOf(o, now.Add(500*time.Millisecond))
	if !near(x2, 100) || !near(y2, 208) || !near(z2, 30) {
		t.Fatalf("walking on deck: %.2f %.2f %.2f", x2, y2, z2)
	}
	x3, y3, z3 := w.PositionOf(o, now.Add(2*time.Second))
	if !near(x3, 100) || !near(y3, 205) || !near(z3, 30) {
		t.Fatalf("the end of the walk: %.2f %.2f %.2f", x3, y3, z3)
	}
}

func TestTransportStopFrameMove(t *testing.T) {
	now := time.Unix(1700000000, 0)
	a := animationTable(t).Get(9001) // 0, 1000, 2000, 3000 ms
	// State 24 with stop frames moves from the create's progress toward the period's end (1.0).
	progress := float32(0.5) // 1500 ms of the entry's 3000 ms period
	active := &TransportState{Kind: TransportElevator, Entry: 9001, State: goStateTransportActive, Anim: a,
		PathProgress: &progress, PauseTimes: []uint32{500, 2500}, Stationary: [3]float32{0, 0, 0}}
	active.anchorCreate(now)
	if p := active.ProgressMS(now); !near(float32(p), 1500) {
		t.Fatalf("the move starts at the create's progress: %.1f", p)
	}
	// Stuck at 1.0 the C++ progress is uint32(period) % period = 0.
	if p := active.ProgressMS(now.Add(1500 * time.Millisecond)); !near(float32(p), 0) {
		t.Fatalf("the end of the move: %.1f", p)
	}
	// State 24 is the first floor (progress 0) for an elevator with stop frames: a lift parked there is stopped,
	// one still travelling is not.
	if active.StoppedAt(now) {
		t.Fatal("a moving lift is stopped")
	}
	if !active.StoppedAt(now.Add(1500 * time.Millisecond)) {
		t.Fatal("a lift at the first floor is not stopped")
	}
	zeroProgress := float32(0)
	firstFloor := &TransportState{Kind: TransportElevator, Entry: 9001, State: goStateTransportActive, Anim: a,
		PathProgress: &zeroProgress, PauseTimes: []uint32{500}, Stationary: [3]float32{0, 0, 0}}
	firstFloor.anchorCreate(now)
	if !firstFloor.StoppedAt(now) {
		t.Fatal("a lift created at the first floor is not stopped")
	}
	// A create received in the middle of a move: the state is already the destination floor, but GOLevel (the move's
	// game-time end) and ServerTime leave 1000 ms, so the progress must not snap to the frame.
	midProgress := float32(0.5) // 1500 ms
	mid := &TransportState{Kind: TransportElevator, Entry: 9001, State: goStateTransportStopped, Anim: a,
		PathProgress: &midProgress, PauseTimes: []uint32{0, 2500},
		LevelMS: 5000, ServerTime: 4000, HasServerTime: true, levelKnown: true, Stationary: [3]float32{0, 0, 0}}
	mid.anchorCreate(now)
	if p := mid.ProgressMS(now); !near(float32(p), 1500) {
		t.Fatalf("a mid-move create starts at its progress, not the floor: %.1f", p)
	}
	if p := mid.ProgressMS(now.Add(500 * time.Millisecond)); !near(float32(p), 2250) {
		t.Fatalf("a mid-move create travels on: %.1f", p)
	}
	if p := mid.ProgressMS(now.Add(time.Second)); !near(float32(p), 0) {
		t.Fatalf("a mid-move create arrives at the floor: %.1f", p)
	}
	// GOLevel is a uint32 game time in an int32 field: a deadline with the high bit set, and one that wrapped past
	// zero, are still deadlines.
	highBit := &TransportState{Kind: TransportElevator, Entry: 9001, State: goStateTransportStopped, Anim: a,
		PathProgress: &midProgress, PauseTimes: []uint32{0},
		LevelMS: -3080 /* 0xFFFFF3E8 */, ServerTime: 0xFFFFF000, HasServerTime: true, levelKnown: true}
	highBit.anchorCreate(now)
	if p := highBit.ProgressMS(now); !near(float32(p), 1500) {
		t.Fatalf("a high-bit deadline snapped to the floor: %.1f", p)
	}
	wrapped := &TransportState{Kind: TransportElevator, Entry: 9001, State: goStateTransportStopped, Anim: a,
		PathProgress: &midProgress, PauseTimes: []uint32{0},
		LevelMS: 0, ServerTime: 0xFFFFFF00, HasServerTime: true, levelKnown: true}
	wrapped.anchorCreate(now)
	if p := wrapped.ProgressMS(now); !near(float32(p), 1500) {
		t.Fatalf("a deadline that wrapped to zero snapped to the floor: %.1f", p)
	}

	// A state change to stop frame 0 starts a move from the current progress to that frame, lasting the gap.
	stopped := &TransportState{Kind: TransportElevator, Entry: 9001, State: goStateTransportStopped, Anim: a,
		PauseTimes: []uint32{500, 2500}}
	stopped.startMove(100, now) // 100 ms to the frame at 500 ms
	if stopped.StoppedAt(now) {
		t.Fatal("a move in flight is not stopped")
	}
	if p := stopped.ProgressMS(now.Add(200 * time.Millisecond)); !near(float32(p), 300) {
		t.Fatalf("the move halfway: %.1f", p)
	}
	if p := stopped.ProgressMS(now.Add(400 * time.Millisecond)); !near(float32(p), 500) {
		t.Fatalf("the move reaches the stop frame: %.1f", p)
	}
	if !stopped.StoppedAt(now.Add(time.Second)) || stopped.StoppedAt(now) {
		t.Fatal("the finished move is a stop")
	}
	// GO_DYNFLAG_LO_INVERTED_MOVEMENT runs the move the other way around the path.
	inverted := &TransportState{Kind: TransportElevator, Entry: 9001, State: goStateTransportStopped, Anim: a,
		PauseTimes: []uint32{500, 2500}, Inverted: true}
	inverted.startMove(100, now) // to the frame at 500 ms the other way: at the halfway mark 100 - 1300 wraps to 1800
	if p := inverted.ProgressMS(now.Add(200 * time.Millisecond)); !near(float32(p), 1800) {
		t.Fatalf("the inverted move: %.1f", p)
	}
}

func TestTransportPassengerOffsetWithoutPlacement(t *testing.T) {
	now := time.Unix(1700000000, 0)
	boat := wire.GUID{Low: 0x52, High: 0xF110000000000000}
	unit := wire.GUID{Low: 0x62, High: 0xF130000000000000}
	w := NewWorld(0) // no animation table: nothing is placeable
	boatCreate := buildCreateBlock(boat, TypeGameObject,
		buildTransportMove(transportMoveSpec{stationary: true, gameObject: true, serverTime: true, serverTimeMS: 5000, isTransport: true, timeOffset: 1000}),
		goCreateValues(goCreateSpec{entry: 20808, typeID: goTypeMapObjTransport, level: 240000}))
	passenger := buildCreateBlock(unit, TypeUnit,
		buildTransportMove(transportMoveSpec{movementTransport: true, moveTransport: &TransportInfo{GUID: boat, X: 1}}),
		buildUnitCreate(unitCreateSpec{}))
	w.Apply(mustUpdate(t, buildUpdate(boatCreate, passenger)), now)
	local := &MonsterMove{
		MoverGUID: unit, TransportGUID: boat, Local: true,
		StartX: 1, StartY: 0, DestX: 3, DestY: 0, MoveTime: 1000,
	}
	w.ApplyMonsterMove(local, now)
	o, ok := w.Object(unit)
	if !ok {
		t.Fatal("no passenger")
	}
	x, y, z, off := w.PositionAndOffset(o, now.Add(500*time.Millisecond))
	// A boat has no placeable position this phase, so the world position stays the last one the server sent; the
	// local offset is still interpolated and reported.
	if x != 0 || y != 0 || z != 0 {
		t.Fatalf("a boat passenger got a world position: %.1f %.1f %.1f", x, y, z)
	}
	if off == nil || off.GUID != boat || !near(off.X, 2) {
		t.Fatalf("the deck walk's offset: %+v", off)
	}
}

func TestTransportCreateSplineLocal(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	unit := wire.GUID{Low: 0x63, High: 0xF130000000000000}
	w := NewWorld(0)
	tbl := NewTransportTable([]db2.TransportAnimationRow{
		{ID: 1, TransportID: 9001, TimeIndex: 0, Pos: [3]float32{0, 0, 0}},
		{ID: 2, TransportID: 9001, TimeIndex: 2000, Pos: [3]float32{0, 10, 0}},
	}, nil)
	w.SetTransportTable(tbl)
	progress := float32(0)
	w.Apply(mustUpdate(t, buildUpdate(buildCreateBlock(lift, TypeGameObject,
		buildTransportMove(transportMoveSpec{stationary: true, gameObject: true, stationaryPos: [4]float32{100, 200, 30, 0}, hasPathProgress: true, pathProgress: progress}),
		goCreateValues(goCreateSpec{entry: 9001, typeID: goTypeTransport, state: goStateTransportActive})))), now)
	// A create's spline block carries no TransportGUID: the movement block's transport marks the spline local, and
	// the spline's points are then offsets in the lift's frame, not world positions.
	w.Apply(&Update{Blocks: []WorldFragment{{GUID: unit, Movement: &MoveBlock{
		MovementUpdate: true, X: 40, Y: 50, Z: 60,
		Transport: &TransportInfo{GUID: lift, X: 1},
		Spline:    &CreateSpline{DestX: 3, DestY: 0, DestZ: 0, Duration: 1000},
	}}}}, now)
	o, ok := w.Object(unit)
	if !ok {
		t.Fatal("no passenger")
	}
	if o.Spline == nil || !o.Spline.Local || o.Spline.TransportGUID != lift {
		t.Fatalf("the create spline is not local: %+v", o.Spline)
	}
	x, y, z, off := w.PositionAndOffset(o, now.Add(500*time.Millisecond))
	if !near(x, 102) || !near(y, 202.5) || !near(z, 30) {
		t.Fatalf("the mid-spline position: %.2f %.2f %.2f", x, y, z)
	}
	if off == nil || !near(off.X, 2) {
		t.Fatalf("the mid-spline offset: %+v", off)
	}
}

func TestTransportTeleportClearsRide(t *testing.T) {
	now := time.Unix(1700000000, 0)
	transport := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	unit := wire.GUID{Low: 0x61, High: 0xF130000000000000}
	w := NewWorld(0)
	payload := buildUpdate(buildCreateBlock(unit, TypeUnit,
		buildTransportMove(transportMoveSpec{movementTransport: true, moveTransport: &TransportInfo{GUID: transport}}),
		buildUnitCreate(unitCreateSpec{})))
	w.Apply(mustUpdate(t, payload), now)
	o, _ := w.Object(unit)
	if o.Transport == nil {
		t.Fatal("the create's transport is missing")
	}
	// A ground teleport leaves the old ride and takes the packet's world position.
	w.ApplyTeleport(MoveTeleport{MoverGUID: unit, X: 10, Y: 20, Z: 30}, now.Add(time.Second))
	o, _ = w.Object(unit)
	if o.Transport != nil {
		t.Fatalf("a ground teleport kept the ride: %+v", o.Transport)
	}
	if o.X != 10 || o.Y != 20 || o.Z != 30 {
		t.Fatalf("a ground teleport's world position: %.1f %.1f %.1f", o.X, o.Y, o.Z)
	}
	// A transport teleport names the destination's transport, and its position is the offset in that transport's
	// frame, not a world point (Unit::SendTeleportPacket writes TeleportLocation::Location, the deck offset). This
	// transport is not placed, so the last world position the server sent stays.
	g := transport
	w.ApplyTeleport(MoveTeleport{MoverGUID: unit, X: 1, Y: 2, Z: 3, O: 0.5, Transport: &g}, now.Add(2*time.Second))
	o, _ = w.Object(unit)
	if o.Transport == nil || o.Transport.GUID != transport {
		t.Fatalf("a transport teleport: %+v", o.Transport)
	}
	if o.Transport.X != 1 || o.Transport.Y != 2 || o.Transport.Z != 3 || o.Transport.O != 0.5 {
		t.Fatalf("the transport teleport's offset: %+v", *o.Transport)
	}
	if o.X != 10 || o.Y != 20 || o.Z != 30 {
		t.Fatalf("an unplaced transport's teleport replaced the world position: %.1f %.1f %.1f", o.X, o.Y, o.Z)
	}
}

func TestTransportTeleportOntoLift(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	unit := wire.GUID{Low: 0x64, High: 0xF130000000000000}
	w := NewWorld(0)
	tbl := NewTransportTable([]db2.TransportAnimationRow{
		{ID: 1, TransportID: 9001, TimeIndex: 0, Pos: [3]float32{0, 0, 0}},
		{ID: 2, TransportID: 9001, TimeIndex: 2000, Pos: [3]float32{0, 10, 0}},
	}, nil)
	w.SetTransportTable(tbl)
	progress := float32(0)
	w.Apply(mustUpdate(t, buildUpdate(
		buildCreateBlock(lift, TypeGameObject,
			buildTransportMove(transportMoveSpec{stationary: true, gameObject: true, stationaryPos: [4]float32{100, 200, 30, 0}, hasPathProgress: true, pathProgress: progress}),
			goCreateValues(goCreateSpec{entry: 9001, typeID: goTypeTransport, state: goStateTransportActive})),
		buildCreateBlock(unit, TypeUnit,
			buildTransportMove(transportMoveSpec{stationary: true, stationaryPos: [4]float32{5, 6, 7, 0}}),
			buildUnitCreate(unitCreateSpec{})))), now)
	// The teleport onto the lift's deck is the offset (1,0,0) in the lift's frame; the placed lift gives the world
	// position: its path node at 1 s is (0,5,0), plus the stationary (100,200,30), plus the rotated offset.
	liftGUID := lift
	w.ApplyTeleport(MoveTeleport{MoverGUID: unit, X: 1, Y: 0, Z: 0, O: 0, Transport: &liftGUID}, now.Add(time.Second))
	o, _ := w.Object(unit)
	if o.Transport == nil || o.Transport.GUID != lift || !near(o.Transport.X, 1) {
		t.Fatalf("the deck offset: %+v", o.Transport)
	}
	// The world position is derived at the teleport and again by PositionAndOffset as the lift moves.
	if !near(o.X, 101) || !near(o.Y, 205) || !near(o.Z, 30) {
		t.Fatalf("the derived world position: %.2f %.2f %.2f", o.X, o.Y, o.Z)
	}
	x, y, z, off := w.PositionAndOffset(o, now.Add(1500*time.Millisecond))
	// At 1.5 s the lift is 3/4 of the way up: (0,7.5,0).
	if !near(x, 101) || !near(y, 207.5) || !near(z, 30) {
		t.Fatalf("the lift's position at 1.5 s: %.2f %.2f %.2f", x, y, z)
	}
	if off == nil || off.GUID != lift || !near(off.X, 1) {
		t.Fatalf("the reported offset: %+v", off)
	}
}

func TestTransportTeleportOntoBoat(t *testing.T) {
	now := time.Unix(1700000000, 0)
	boat := wire.GUID{Low: 0x52, High: 0xF110000000000000}
	unit := wire.GUID{Low: 0x65, High: 0xF130000000000000}
	w := NewWorld(0)
	w.Apply(mustUpdate(t, buildUpdate(
		buildCreateBlock(boat, TypeGameObject,
			buildTransportMove(transportMoveSpec{stationary: true, gameObject: true, serverTime: true, serverTimeMS: 5000, isTransport: true, timeOffset: 1000}),
			goCreateValues(goCreateSpec{entry: 20808, typeID: goTypeMapObjTransport, state: goStateTransportActive, level: 240000})),
		buildCreateBlock(unit, TypeUnit,
			buildTransportMove(transportMoveSpec{stationary: true, stationaryPos: [4]float32{40, 50, 60, 0}}),
			buildUnitCreate(unitCreateSpec{})))), now)
	// The boat has no path here, so its position is unknown and the deck offset cannot become a world point: the unit keeps the
	// last world position the server sent, and the offset is reported beside it.
	w.ApplyTeleport(MoveTeleport{MoverGUID: unit, X: 1, Y: 2, Z: 3, O: 0.5, Transport: &boat}, now.Add(time.Second))
	o, _ := w.Object(unit)
	if o.Transport == nil || o.Transport.GUID != boat || o.Transport.X != 1 || o.Transport.Y != 2 || o.Transport.Z != 3 {
		t.Fatalf("the boat's deck offset: %+v", o.Transport)
	}
	x, y, z, off := w.PositionAndOffset(o, now.Add(time.Second))
	if x != 40 || y != 50 || z != 60 {
		t.Fatalf("a boat teleport replaced the world position: %.1f %.1f %.1f", x, y, z)
	}
	if off == nil || off.GUID != boat || off.X != 1 || off.O != 0.5 {
		t.Fatalf("the reported offset: %+v", off)
	}
	// The boat itself still has no known position.
	b, _ := w.Object(boat)
	if _, _, _, ok := w.PositionKnown(b, now); ok {
		t.Fatal("a boat reported a known position")
	}
}

func TestTransportStoppedWithoutAnimationData(t *testing.T) {
	now := time.Unix(1700000000, 0)
	// No table at all (serve without --db2): the stop state still comes from the wire.
	expired := &TransportState{Kind: TransportElevator, Entry: 9001, State: goStateTransportActive,
		PathProgress: func() *float32 { p := float32(0.5); return &p }(), PauseTimes: []uint32{500},
		LevelMS: 4000, ServerTime: 5000, HasServerTime: true, levelKnown: true}
	expired.anchorCreate(now)
	if !expired.StoppedAt(now) {
		t.Fatal("a lift whose deadline has passed is not stopped")
	}
	if p := expired.ProgressMS(now); p != 0 {
		t.Fatalf("no animation data but a progress: %.1f", p)
	}
	future := &TransportState{Kind: TransportElevator, Entry: 9001, State: goStateTransportActive,
		PauseTimes: []uint32{500}, LevelMS: 5000, ServerTime: 4000, HasServerTime: true, levelKnown: true}
	future.anchorCreate(now)
	if future.StoppedAt(now) || future.StoppedAt(now.Add(500*time.Millisecond)) {
		t.Fatal("a lift with a future deadline is stopped")
	}
	if !future.StoppedAt(now.Add(2 * time.Second)) {
		t.Fatal("a lift past its deadline is not stopped")
	}
	frame := &TransportState{Kind: TransportElevator, Entry: 9001, State: goStateTransportStopped,
		PauseTimes: []uint32{500}, LevelMS: 0, ServerTime: 0, HasServerTime: true}
	frame.anchorCreate(now)
	if !frame.StoppedAt(now) {
		t.Fatal("a lift at a stop frame without animation data is not stopped")
	}
}

func TestTransportMapPositionUnknown(t *testing.T) {
	guid := wire.GUID{Low: 0x52, High: 0xF110000000000000}
	now := time.Unix(1700000000, 0)
	w := NewWorld(0)
	payload := buildUpdate(buildCreateBlock(guid, TypeGameObject,
		buildTransportMove(transportMoveSpec{stationary: true, gameObject: true, serverTime: true, serverTimeMS: 5000, isTransport: true, timeOffset: 1000, hasNextStop: true, nextStop: 7000, stopped: true}),
		goCreateValues(goCreateSpec{entry: 20808, typeID: goTypeMapObjTransport, state: goStateTransportActive, level: 240000, dynFlags: goDynFlagStopped})))
	w.Apply(mustUpdate(t, payload), now)
	o, ok := w.Object(guid)
	if !ok || o.TransportState == nil {
		t.Fatalf("no boat: %+v", o.TransportState)
	}
	st := o.TransportState
	if st.Kind != TransportMap || st.PositionSource(o.Positioned) != "unknown" {
		t.Fatalf("kind %v source %q", st.Kind, st.PositionSource(o.Positioned))
	}
	if st.PeriodMS() != 240000 || st.Animated() {
		t.Fatalf("a boat has no animation this phase: %+v", st)
	}
	// A stopped boat's phase is frozen at the send's path time; it does not advance with the local clock.
	pathMS, ok := st.PathMS(now.Add(2 * time.Second))
	if !ok || pathMS != 6000 { // (5000 + 1000) % 240000
		t.Fatalf("path time %d ok %v", pathMS, ok)
	}
	// A restart after the create (the stop bit cleared) leaves no anchor for the phase: no path time is reported.
	w.Apply(mustUpdate(t, buildValuesUpdate(guid, objectValuesBody(0x5, func(v *wire.Buffer) { v.WriteU32(0) }))), now.Add(3*time.Second))
	o, _ = w.Object(guid)
	st = o.TransportState
	if st.Stopped {
		t.Fatalf("a restart still reports stopped: %+v", st)
	}
	if _, ok := st.PathMS(now.Add(4 * time.Second)); ok {
		t.Fatal("a restarted boat still reports a path time")
	}
}
