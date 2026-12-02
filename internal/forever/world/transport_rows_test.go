package world

// The transports phase-1 rows: gameobjects carries an elevator's kind, period, path time and position source, and
// units carries the transport a unit stands on. The packets are hand-built after the C++ writers, like the objects
// package's own transport fixtures; the rows are checked as JSON, because that is what an RPC caller reads.

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/db2"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

func trPayload(blocks ...[]byte) []byte {
	var data []byte
	for _, b := range blocks {
		data = append(data, b...)
	}
	out := wire.NewWriter()
	out.WriteU16(0)
	out.WriteU32(uint32(len(blocks)))
	out.WriteBit(true)
	out.WriteBit(false)
	out.FlushBits()
	out.WriteU32(uint32(len(data)))
	out.WriteBytes(data)
	return out.Bytes()
}

func trCreateBlock(guid wire.GUID, objectType uint8, move, values []byte) []byte {
	b := wire.NewWriter()
	b.WriteU8(objects.UpdateCreateObject)
	wire.WritePackedGUID(b, guid)
	b.WriteU8(objectType)
	b.WriteBytes(move)
	b.WriteU32(uint32(len(values)))
	b.WriteBytes(values)
	return b.Bytes()
}

// trMove builds a create movement block with the Stationary and GameObject blocks an elevator carries, or the
// ServerTime and boat GameObject blocks a map transport does.
func trMove(stationary [4]float32, serverTime bool, serverTimeMS uint32, boat bool, pathProgress *float32) []byte {
	b := wire.NewWriter()
	flags := []bool{true, false, false, false, false, false, false, true, false, serverTime,
		false, false, false, true, false, false, false, false, false, false, false}
	for _, set := range flags {
		b.WriteBit(set)
	}
	b.FlushBits()
	b.WriteU32(0) // pause times
	for _, v := range stationary {
		b.WriteFloat32(v)
	}
	if serverTime {
		b.WriteU32(serverTimeMS)
	}
	b.WriteU32(0) // WorldEffectID
	b.WriteBit(false)
	b.WriteBit(boat)
	b.WriteBit(pathProgress != nil)
	b.FlushBits()
	if boat {
		b.WriteU32(1000) // TimeOffset
		b.WriteU32(7000) // NextStopTimestamp
		b.WriteBit(true)
		b.WriteBit(false)
		b.WriteBit(false)
		b.FlushBits()
	}
	if pathProgress != nil {
		b.WriteFloat32(*pathProgress)
	}
	return b.Bytes()
}

// trGOValues writes ObjectData::WriteCreate and GameObjectData::WriteCreate for a game object create.
func trGOValues(entry int32, typeID, state int8, level int32, quat [4]float32) []byte {
	v := wire.NewWriter()
	v.WriteU8(0)
	v.WriteU8(3)    // CGObject
	v.WriteU8(0xFF) // end of the fragment list
	v.WriteU8(1)    // CGObject exists
	v.WriteI32(entry)
	v.WriteU32(0) // DynamicFlags
	v.WriteFloat32(1)
	v.WriteI32(0) // DisplayID
	v.WriteU32(0)
	v.WriteU32(0)
	v.WriteU32(0)
	v.WriteU32(0)
	v.WriteU32(0) // StateWorldEffectIDs count
	v.WriteU32(0)
	wire.WritePackedGUID(v, wire.GUID{})
	wire.WritePackedGUID(v, wire.GUID{})
	v.WriteU32(0) // Flags
	v.WriteU32(0) // FlagsB
	for _, q := range quat {
		v.WriteFloat32(q)
	}
	v.WriteI32(0) // FactionTemplate
	v.WriteI32(level)
	v.WriteU8(uint8(state))
	v.WriteU8(uint8(typeID))
	v.WriteU8(0)
	v.WriteU32(0)
	v.WriteU32(0) // EnableDoodadSets count
	v.WriteU32(0) // CustomParam
	v.WriteI32(level)
	v.WriteU32(0)
	v.WriteU32(0)
	v.WriteU32(0)
	v.WriteU32(0)
	v.WriteU32(0) // WorldEffects count
	v.WriteBit(false)
	v.FlushBits()
	return v.Bytes()
}

func trApply(t *testing.T, w *objects.World, now time.Time, blocks ...[]byte) {
	t.Helper()
	u, err := objects.ParseUpdateObject(trPayload(blocks...))
	if err != nil {
		t.Fatalf("parsing the hand-built update: %v", err)
	}
	w.Apply(u, now)
}

func trJSON(t *testing.T, row any) map[string]any {
	t.Helper()
	b, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return m
}

func TestTransportGameObjectRows(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	boat := wire.GUID{Low: 0x52, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	tbl := objects.NewTransportTable([]db2.TransportAnimationRow{
		{ID: 1, TransportID: 9001, TimeIndex: 0, Pos: [3]float32{0, 0, 0}},
		{ID: 2, TransportID: 9001, TimeIndex: 2000, Pos: [3]float32{0, 10, 0}},
	}, nil)
	w.SetTransportTable(tbl)
	progress := float32(0)
	trApply(t, w, now,
		trCreateBlock(lift, objects.TypeGameObject,
			trMove([4]float32{100, 200, 30, 0}, false, 0, false, &progress),
			trGOValues(9001, 11, 24, 0, [4]float32{0, 0, 0, 1})),
		trCreateBlock(boat, objects.TypeGameObject,
			trMove([4]float32{0, 0, 0, 0}, true, 5000, true, nil),
			trGOValues(20808, 15, 24, 240000, [4]float32{0, 0, 0, 1})),
	)
	s := &session{world: w, nowFn: func() time.Time { return now }}
	rows, err := s.serveGameObjects(serveGameObjectsParams{})
	if err != nil {
		t.Fatalf("gameobjects: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	byGUID := map[GUID]map[string]any{}
	for _, r := range rows {
		byGUID[r.GUID] = trJSON(t, r)
	}
	elev := byGUID[GUID(lift)]
	if elev["transport_kind"] != "elevator" || elev["position_source"] != "animated" {
		t.Fatalf("the lift: %v", elev)
	}
	if elev["period_ms"] != float64(2000) || elev["path_ms"] != float64(0) {
		t.Fatalf("the lift's path: %v", elev)
	}
	if _, ok := elev["x"]; !ok {
		t.Fatalf("the lift has a position: %v", elev)
	}
	m := byGUID[GUID(boat)]
	if m["transport_kind"] != "map_transport" || m["position_source"] != "unknown" {
		t.Fatalf("the boat: %v", m)
	}
	if m["distance"] != float64(-1) || m["distance_2d"] != float64(-1) {
		t.Fatalf("the boat's distance: %v", m)
	}
	if _, ok := m["x"]; ok {
		t.Fatalf("the boat reports 0,0,0 as a position: %v", m)
	}
	if m["period_ms"] != float64(240000) || m["path_ms"] != float64(6000) {
		t.Fatalf("the boat's path: %v", m)
	}
	// An unknown position never matches a radius: only the lift (placed) is left inside 300 yd.
	near, err := s.serveGameObjects(serveGameObjectsParams{Within: 300})
	if err != nil || len(near) != 1 || near[0].GUID != GUID(lift) {
		t.Fatalf("within 300: %+v %v", near, err)
	}
	// An unknown position sorts after every known one, so a one-row page is the lift, not the boat.
	first, err := s.serveGameObjects(serveGameObjectsParams{Limit: 1})
	if err != nil || len(first) != 1 || first[0].GUID != GUID(lift) {
		t.Fatalf("limit 1: %+v %v", first, err)
	}
}

func TestTransportGameObjectPositionPresence(t *testing.T) {
	zero := float32(0)
	known := trJSON(t, ServeGameObject{X: &zero, Y: &zero, Z: &zero, O: &zero, PositionSource: "stationary"})
	for _, k := range []string{"x", "y", "z", "o"} {
		if _, ok := known[k]; !ok {
			t.Fatalf("a known position keeps %q, zeros included: %v", k, known)
		}
	}
	unknown := trJSON(t, ServeGameObject{PositionSource: "unknown"})
	for _, k := range []string{"x", "y", "z", "o"} {
		if _, ok := unknown[k]; ok {
			t.Fatalf("an unknown position leaves out %q: %v", k, unknown)
		}
	}
}

func TestTransportUnitRow(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	passenger := wire.GUID{Low: 0x61, High: 0xF130000000000000}
	w := objects.NewWorld(0)
	tbl := objects.NewTransportTable([]db2.TransportAnimationRow{
		{ID: 1, TransportID: 9001, TimeIndex: 0, Pos: [3]float32{0, 0, 0}},
		{ID: 2, TransportID: 9001, TimeIndex: 1000, Pos: [3]float32{0, 10, 0}},
	}, nil)
	w.SetTransportTable(tbl)
	progress := float32(0)
	trApply(t, w, now,
		trCreateBlock(lift, objects.TypeGameObject,
			trMove([4]float32{100, 200, 30, float32(math.Pi / 2)}, false, 0, false, &progress),
			trGOValues(9001, 11, 24, 0, [4]float32{0, 0, 0, 1})),
	)
	// fakeUnitCreateBlock is a whole update payload of its own.
	unitUpdate, err := objects.ParseUpdateObject(fakeUnitCreateBlock(fakePackedGUID(passenger), 0, 0, 0, 0, 7, 100, 100, 200, 1, 0))
	if err != nil {
		t.Fatalf("parsing the unit create: %v", err)
	}
	w.Apply(unitUpdate, now)
	w.ApplyMoveUpdate(objects.MovementInfo{
		GUID: passenger, Time: 1, X: 0, Y: 0, Z: 0,
		Transport: &objects.TransportInfo{GUID: lift, X: 1, O: 0, Seat: -1},
	}, nil, now)
	s := &session{world: w, nowFn: func() time.Time { return now }}
	rows, err := s.serveUnits(serveUnitsParams{})
	if err != nil {
		t.Fatalf("units: %v", err)
	}
	var row map[string]any
	for _, r := range rows {
		if r.GUID == GUID(passenger) {
			row = trJSON(t, r)
		}
	}
	if row == nil {
		t.Fatalf("the passenger is not in the rows: %v", rows)
	}
	tr, ok := row["transport"].(map[string]any)
	if !ok {
		t.Fatalf("no transport: %v", row)
	}
	if tr["guid"] != lift.String() || tr["x"] != float64(1) {
		t.Fatalf("transport %v", tr)
	}
	// The lift's orientation is pi/2, so the passenger's (1, 0, 0) offset puts it at (100, 201, 30).
	if row["x"] != float64(100) || row["y"] != float64(201) || row["z"] != float64(30) {
		t.Fatalf("the passenger's world position: %v", row)
	}
	// A deck walk: the row's transport offset is the interpolated local point, so transport.x/y/z agree with the
	// world position.
	w.ApplyMonsterMove(&objects.MonsterMove{
		MoverGUID: passenger, TransportGUID: lift, Local: true,
		StartX: 1, StartY: 0, DestX: 3, DestY: 0, MoveTime: 1000,
	}, now)
	at := now.Add(500 * time.Millisecond)
	s.nowFn = func() time.Time { return at }
	rows, err = s.serveUnits(serveUnitsParams{})
	if err != nil {
		t.Fatalf("units: %v", err)
	}
	for _, r := range rows {
		if r.GUID != GUID(passenger) {
			continue
		}
		m := trJSON(t, r)
		tr, _ := m["transport"].(map[string]any)
		// The lift is at (100, 205, 30) halfway through its own motion; the walk has reached local (2, 0, 0).
		if m["x"] != float64(100) || m["y"] != float64(207) || m["z"] != float64(30) {
			t.Fatalf("the walking passenger's world position: %v", m)
		}
		if tr["x"] != float64(2) {
			t.Fatalf("the walking passenger's offset: %v", tr)
		}
	}
}

// TestObjectChoiceUsesThePlacedPosition: --at and the ambiguity report must use the same world point as the reach
// filter. Two lifts of one entry stand 5 yd apart at spawn; a second into their paths swaps their placed points, so a
// spawn-based --at picks the wrong lift.
func TestObjectChoiceUsesThePlacedPosition(t *testing.T) {
	now := time.Unix(1700000000, 0)
	near := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	far := wire.GUID{Low: 0x53, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	tbl := objects.NewTransportTable([]db2.TransportAnimationRow{
		{ID: 1, TransportID: 9001, TimeIndex: 0, Pos: [3]float32{0, 0, 0}},
		{ID: 2, TransportID: 9001, TimeIndex: 2000, Pos: [3]float32{0, 10, 0}},
	}, nil)
	w.SetTransportTable(tbl)
	progress := float32(0)
	trApply(t, w, now,
		trCreateBlock(near, objects.TypeGameObject,
			trMove([4]float32{100, 200, 30, 0}, false, 0, false, &progress),
			trGOValues(9001, 11, 24, 0, [4]float32{0, 0, 0, 1})),
		trCreateBlock(far, objects.TypeGameObject,
			trMove([4]float32{100, 195, 30, 0}, false, 0, false, &progress),
			trGOValues(9001, 11, 24, 0, [4]float32{0, 0, 0, 1})))
	now = now.Add(time.Second) // both paths are 5 yd up: near is at y 205, far at y 200
	s := &session{world: w, nowFn: func() time.Time { return now }}
	const standX, standY, standZ = 100, 200, 30
	matches := s.objectsOfEntry(standX, standY, standZ, 100, 9001)
	if len(matches) != 2 {
		t.Fatalf("%d matches, want both lifts", len(matches))
	}
	if matches[0].obj.GUID != far || !near32(matches[0].y, 200) || !near32(matches[1].y, 205) {
		t.Fatalf("the resolved points are not far (200) then near (205): %f %f", matches[0].y, matches[1].y)
	}
	// --at the stand picks the far lift, whose placed point is on it; the near lift's spawn point is the one that
	// stands there, so a spawn-based choice would pick the near lift.
	s.opts.AtSet, s.opts.AtRange = true, 2
	s.opts.AtX, s.opts.AtY, s.opts.AtZ = standX, standY, standZ
	idx, err := s.chooseObject(matches, 9001)
	if err != nil || matches[idx].obj.GUID != far {
		t.Fatalf("--at chose %v (err %v), want the far lift at its placed point", matches[idx].obj.GUID, err)
	}
	cands := objectCandidates(matches)
	if len(cands) != 2 || !near32(cands[0].Y, 200) || !near32(cands[1].Y, 205) || !near32(cands[1].Distance, 5) {
		t.Fatalf("the ambiguity report does not name the placed points: %+v", cands)
	}
}

// near32 compares two floats within a hair.
func near32(a, b float32) bool { return math.Abs(float64(a-b)) < 1e-4 }
