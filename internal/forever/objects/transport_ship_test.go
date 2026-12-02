package objects

// Boats and zeppelins placed on their reconstructed path: the world's create block, the template's query answer and
// the TaxiPathNode rows together give the object's position, facing and map, and a passenger's world position.

import (
	"math"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/db2"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// shipPathNodes builds the TaxiPathNode rows of a straight path on mapID at the given x coordinates.
func shipPathNodes(pathID uint32, mapID uint16, xs ...float32) []db2.TaxiPathNodeRow {
	rows := make([]db2.TaxiPathNodeRow, len(xs))
	for i, x := range xs {
		rows[i] = db2.TaxiPathNodeRow{
			ID: uint32(100*pathID) + uint32(i), PathID: pathID, NodeIndex: int32(i), MapID: mapID,
			Loc: [3]float32{x, 0, 0},
		}
	}
	return rows
}

// shipCreate is a boat's create block and game object values.
func shipCreate(ship wire.GUID, entry int32, levelMS int32, serverTimeMS uint32) (move, values []byte) {
	move = buildTransportMove(transportMoveSpec{
		stationary: true, gameObject: true, serverTime: true,
		serverTimeMS: serverTimeMS, isTransport: true,
	})
	values = goCreateValues(goCreateSpec{
		entry: entry, typeID: goTypeMapObjTransport, state: goStateTransportActive, level: levelMS,
	})
	return move, values
}

// TestTransportShipPlacedOnItsPath: the boat's create arrives before its template's query answer (the usual order:
// the create is in the login burst, names are queried later). The ship is unknown until both are in, then its
// position, facing and map come from the path.
func TestTransportShipPlacedOnItsPath(t *testing.T) {
	now := time.Unix(1700000000, 0)
	ship := wire.GUID{Low: 0x62, High: 0xF110000000000000}
	move, values := shipCreate(ship, 20808, 30000, 0)
	w := NewWorld(0)
	w.SetTaxiPaths(NewTaxiPathTable([]db2.TaxiPathRow{{ID: 7}}, shipPathNodes(7, 0, 0, 100, 200, 300, 400, 500)))
	w.Apply(mustUpdate(t, buildUpdate(buildCreateBlock(ship, TypeGameObject, move, values))), now)

	o, ok := w.Object(ship)
	if !ok || o.TransportState == nil {
		t.Fatal("no ship")
	}
	if st := o.TransportState; st.PositionSource(o.Positioned) != "unknown" {
		t.Fatalf("without the template's query answer the ship's source is %q", st.PositionSource(o.Positioned))
	}
	if _, _, _, known := w.PositionKnown(o, now); known {
		t.Fatal("without the answer the ship reports a position")
	}

	w.SetGameObjectName(GameObjectName{
		Entry: 20808, Found: true, Type: uint32(goTypeMapObjTransport),
		Data: [MaxGameObjectData]int32{7, 10, 10}, // taxi path 7, 10 yd/s, 10 yd/s^2
	})
	o, ok = w.Object(ship)
	if !ok || o.TransportState == nil || o.TransportState.Path == nil {
		t.Fatal("the answer did not give the ship its path")
	}
	st := o.TransportState
	if st.PositionSource(o.Positioned) != "animated" {
		t.Fatalf("source %q", st.PositionSource(o.Positioned))
	}
	if st.PeriodMS() != 30000 {
		t.Fatalf("period %d", st.PeriodMS())
	}
	if p, ok := st.PathMS(now); !ok || p != 0 {
		t.Fatalf("path time %d (%v); want 0", p, ok)
	}
	x, y, z, ok := st.PositionAt(now)
	if !ok || !near(x, 100) || !near(y, 0) || !near(z, 0) {
		t.Fatalf("at the create: %.2f %.2f %.2f (%v)", x, y, z, ok)
	}
	if x, _, _, _, mapID, ok := st.PathPositionAt(now); !ok || !near(x, 100) || mapID != 0 {
		t.Fatalf("path position: %.2f map %d (%v)", x, mapID, ok)
	}
	if _, _, _, o1, mapID, ok := st.PathPositionAt(now); !ok || math.Abs(float64(o1-float32(math.Pi))) > 1e-4 || mapID != 0 {
		t.Fatalf("the ship faces its path: %g map %d (%v)", o1, mapID, ok)
	}
	// The path time follows the create's ServerTime and the local clock: 3 s at 10 yd/s is 30 yd.
	x, _, _, ok = st.PositionAt(now.Add(3 * time.Second))
	if !ok || !near(x, 130) {
		t.Fatalf("3 s later: %.2f (%v)", x, ok)
	}
	if x, _, _ := w.PositionOf(o, now.Add(3*time.Second)); !near(x, 130) {
		t.Fatalf("the object's own position: %.2f", x)
	}
}

// TestTransportShipCarriesPassenger: a unit whose create names the ship stands at the ship's path position plus its
// offset rotated by the ship's facing (Position::RelocateOffset).
func TestTransportShipCarriesPassenger(t *testing.T) {
	now := time.Unix(1700000000, 0)
	ship := wire.GUID{Low: 0x63, High: 0xF110000000000000}
	unit := wire.GUID{Low: 0x64, High: 0xF130000000000000}
	move, values := shipCreate(ship, 20808, 30000, 0)
	w := NewWorld(0)
	w.SetTaxiPaths(NewTaxiPathTable([]db2.TaxiPathRow{{ID: 7}}, shipPathNodes(7, 0, 0, 100, 200, 300, 400, 500)))
	w.SetGameObjectName(GameObjectName{
		Entry: 20808, Found: true, Type: uint32(goTypeMapObjTransport),
		Data: [MaxGameObjectData]int32{7, 10, 10},
	})
	passenger := buildCreateBlock(unit, TypeUnit,
		buildTransportMove(transportMoveSpec{movementTransport: true, moveTransport: &TransportInfo{GUID: ship, X: 10, Z: 5}}),
		buildUnitCreate(unitCreateSpec{}))
	w.Apply(mustUpdate(t, buildUpdate(buildCreateBlock(ship, TypeGameObject, move, values), passenger)), now)

	o, ok := w.Object(unit)
	if !ok || o.Transport == nil || o.Transport.GUID != ship {
		t.Fatalf("the passenger's ride: %+v", o)
	}
	// The ship starts at (100,0,0) facing pi, so the (10,0,5) offset points along -X and up 5.
	x, y, z := w.PositionOf(o, now)
	if !near(x, 90) || !near(y, 0) || !near(z, 5) {
		t.Fatalf("aboard at create: %.2f %.2f %.2f", x, y, z)
	}
	// 3 s later the ship is at x=130 and the passenger moves with it.
	if x, _, _ := w.PositionOf(o, now.Add(3*time.Second)); !near(x, 120) {
		t.Fatalf("aboard 3 s later: %.2f", x)
	}
}

// TestTransportShipOnAnotherMapIsNotLocal: a ship whose path leg is on another map is not a local place. Its own
// position is unknown to this map's readers, and a passenger aboard keeps the last world position the server sent
// until the ship is back (the gameobjects row reports the ship's own map and coordinates instead).
func TestTransportShipOnAnotherMapIsNotLocal(t *testing.T) {
	now := time.Unix(1700000000, 0)
	ship := wire.GUID{Low: 0x65, High: 0xF110000000000000}
	unit := wire.GUID{Low: 0x66, High: 0xF130000000000000}
	move, values := shipCreate(ship, 20808, 40000, 25000)
	w := NewWorld(0)
	nodes := shipPathNodes(7, 0, 0, 100, 200, 300, 400)
	for i := range 5 {
		nodes = append(nodes, db2.TaxiPathNodeRow{
			ID: 300 + uint32(i), PathID: 7, NodeIndex: int32(5 + i), MapID: 1,
			Loc: [3]float32{100 * float32(i), 0, 0},
		})
	}
	w.SetTaxiPaths(NewTaxiPathTable([]db2.TaxiPathRow{{ID: 7}}, nodes))
	w.SetGameObjectName(GameObjectName{
		Entry: 20808, Found: true, Type: uint32(goTypeMapObjTransport),
		Data: [MaxGameObjectData]int32{7, 10, 10},
	})
	passenger := buildCreateBlock(unit, TypeUnit,
		buildTransportMove(transportMoveSpec{
			stationary: true, stationaryPos: [4]float32{40, 50, 60, 0},
			movementTransport: true, moveTransport: &TransportInfo{GUID: ship, X: 10, Z: 5},
		}),
		buildUnitCreate(unitCreateSpec{}))
	w.Apply(mustUpdate(t, buildUpdate(buildCreateBlock(ship, TypeGameObject, move, values), passenger)), now)

	o, ok := w.Object(ship)
	if !ok || o.TransportState == nil {
		t.Fatal("no ship")
	}
	// 25000 ms is leg 1 (map 1) at 5000 ms: x=150.
	if _, _, _, _, mapID, ok := o.TransportState.PathPositionAt(now); !ok || mapID != 1 {
		t.Fatalf("the ship's own map: %d (%v)", mapID, ok)
	}
	if _, _, _, known := w.PositionKnown(o, now); known {
		t.Fatal("a ship on another map is a local position")
	}
	u, ok := w.Object(unit)
	if !ok || u.Transport == nil {
		t.Fatal("no passenger")
	}
	// The passenger keeps the world position its create sent; the deck offset stays its own frame.
	x, y, z := w.PositionOf(u, now)
	if !near(x, 40) || !near(y, 50) || !near(z, 60) {
		t.Fatalf("the passenger's world position: %.2f %.2f %.2f; want its last world point", x, y, z)
	}
	if u.Transport.X != 10 || u.Transport.Z != 5 {
		t.Fatalf("the deck offset: %+v", u.Transport)
	}
}
