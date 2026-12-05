package world

// Boarding, riding and leaving a transport through the daemon methods (#350 phase 3). The transports are hand-built
// create blocks (type 11 with stop frames, type 11 without them, type 15 on a taxi path), like the phase-1 rows'
// tests; the session is the bare one the handler tests use, over a recording transport.

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/db2"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/forever/worldconn"
)

// boardLiftMove writes a create's movement block for an elevator (type 11): the Stationary position and the path
// progress. PauseTimes are written at the end of the block, where the server's writer append them
// (BaseEntity.cpp:694-696).
func boardLiftMove(stationary [4]float32, progress float32, pause []uint32) []byte {
	b := wire.NewWriter()
	flags := []bool{true, false, false, false, false, false, false, true, false, false,
		false, false, false, true, false, false, false, false, false, false, false}
	for _, set := range flags {
		b.WriteBit(set)
	}
	b.FlushBits()
	b.WriteU32(uint32(len(pause)))
	for _, v := range stationary {
		b.WriteFloat32(v)
	}
	b.WriteU32(0)     // WorldEffectID
	b.WriteBit(false) // the writer's bit 8 (not read)
	b.WriteBit(false) // IsTransport (a boat's field)
	b.WriteBit(true)  // HasPathProgress
	b.FlushBits()
	b.WriteFloat32(progress)
	for _, p := range pause {
		b.WriteU32(p)
	}
	return b.Bytes()
}

// boardShipMove writes a boat's (type 15) create movement block: the ServerTime and the stopped bit.
func boardShipMove(stationary [4]float32, serverTime, timeOffset uint32, stopped bool) []byte {
	b := wire.NewWriter()
	flags := []bool{true, false, false, false, false, false, false, true, false, true,
		false, false, false, true, false, false, false, false, false, false, false}
	for _, set := range flags {
		b.WriteBit(set)
	}
	b.FlushBits()
	b.WriteU32(0) // pause times
	for _, v := range stationary {
		b.WriteFloat32(v)
	}
	b.WriteU32(serverTime)
	b.WriteU32(0) // WorldEffectID
	b.WriteBit(false)
	b.WriteBit(true) // IsTransport
	b.WriteBit(false)
	b.FlushBits()
	b.WriteU32(timeOffset)
	b.WriteU32(0) // NextStopTimestamp
	b.WriteBit(false)
	b.WriteBit(stopped)
	b.WriteBit(false)
	b.FlushBits()
	return b.Bytes()
}

// boardLiftTable is the animation of a lift: from floor 0 to 10 yd up in one second.
func boardLiftTable(entry int32) *objects.TransportTable {
	return objects.NewTransportTable([]db2.TransportAnimationRow{
		{ID: 1, TransportID: uint32(entry), TimeIndex: 0, Pos: [3]float32{0, 0, 0}},
		{ID: 2, TransportID: uint32(entry), TimeIndex: 1000, Pos: [3]float32{0, 0, 10}},
	}, nil)
}

// boardSession is the handler-test session with a captured log and a recording transport on a fake clock.
func boardSession(t *testing.T, w *objects.World, now time.Time) (*session, *transferRecorder, *[]string) {
	t.Helper()
	var lines []string
	rec := &transferRecorder{now: now}
	s := &session{
		opts: Options{Logf: func(format string, args ...any) {
			lines = append(lines, strings.TrimSpace(fmt.Sprintf(format, args...)))
		}},
		ctx:          context.Background(),
		world:        w,
		report:       &Report{Counts: map[string]int{}},
		nowFn:        func() time.Time { return rec.now },
		fightSender:  rec,
		boardConfirm: 50 * time.Millisecond,
	}
	var guid wire.GUID
	guid.Low = 0x4321
	guid.High = 0x0A44330000000000
	s.self = guid
	s.selfSeen = true
	s.mover = &objects.Mover{
		GUID:       guid,
		Sender:     rec,
		ClientTime: func(now time.Time) uint32 { return uint32(now.Sub(time.Unix(1700000000, 0)).Milliseconds()) },
		X:          1000, Y: 2000, Z: 50,
		RunSpeed: 7,
		Flags:    objects.FlagTouchingGround,
	}
	return s, rec, &lines
}

// TestServeBoardStoppedLift walks onto a lift resting on its stop frame and sends the boarding packet with the
// offset in the block.
func TestServeBoardStoppedLift(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x51, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTransportTable(boardLiftTable(9001))
	trApply(t, w, now, trCreateBlock(lift, objects.TypeGameObject,
		boardLiftMove([4]float32{1000, 2000, 50, 0}, 0, []uint32{0}),
		trGOValues(9001, 11, 25, 0, [4]float32{0, 0, 0, 1})))

	s, _, _ := boardSession(t, w, now)
	rec := &boardClock{transferRecorder: &transferRecorder{now: now}}
	s.fightSender = rec
	s.mover.Sender = rec
	s.nowFn = func() time.Time { return rec.now }
	s.mover.X = 998 // five yards west of the deck point: board walks the character on
	x, y, z := float32(1003), float32(2000), float32(50)
	board, err := s.serveBoard(context.Background(), serveBoardParams{GUID: GUID(lift), X: &x, Y: &y, Z: &z, O: 0.75})
	if err != nil {
		t.Fatalf("board: %v", err)
	}
	if board.Transport.GUID != GUID(lift) || !board.Stopped || board.Kind != "elevator" {
		t.Fatalf("board answer %+v", board)
	}
	// The lift faces 0: the requested deck facing is the block's offset and the packet's world facing too.
	if !nearf(board.Transport.O, 0.75) || !nearf(board.O, 0.75) {
		t.Fatalf("deck facing in the answer: offset %.2f, world %.2f", board.Transport.O, board.O)
	}
	// The lift faces 0 and stands at (1000, 2000, 50): the deck point three yards east is offset (3, 0, 0).
	if !nearf(board.Transport.X, 3) || !nearf(board.Transport.Y, 0) || !nearf(board.Transport.Z, 0) {
		t.Fatalf("offset %+v, want 3 0 0", board.Transport)
	}
	if !nearf(board.X, 1003) || !nearf(board.Y, 2000) || !nearf(board.Z, 50) {
		t.Fatalf("world position %.2f %.2f %.2f", board.X, board.Y, board.Z)
	}
	// The last packet is the boarding heartbeat: the block names the lift and the world position is its deck.
	rec.mu.Lock()
	last := rec.sent[len(rec.sent)-1]
	rec.mu.Unlock()
	if last.core != wire.CMSGMoveHeartbeat {
		t.Fatalf("the boarding packet is %s", wire.ClientName(last.core))
	}
	mi := moveOfPacket(t, last.payload)
	if mi.Transport == nil || mi.Transport.GUID != lift || !nearf(mi.Transport.X, 3) || !nearf(mi.Transport.O, 0.75) || !nearf(mi.O, 0.75) {
		t.Fatalf("the boarding packet's transport block: %+v, facing %.2f", mi.Transport, mi.O)
	}
	if !nearf(mi.X, 1003) || !nearf(mi.Y, 2000) || !nearf(mi.Z, 50) {
		t.Fatalf("the boarding packet's position %.2f %.2f %.2f", mi.X, mi.Y, mi.Z)
	}
	// The status now reports the client's ride (the server never echoes a boarding).
	st := s.serveStatus(&serveState{})
	if st.Transport == nil || st.Transport.GUID != GUID(lift) {
		t.Fatalf("status transport: %+v", st.Transport)
	}
}

// TestServeBoardRefusesALiftThatMovesDuringTheWalk: a lift that departs and stops at another floor while the
// character walks toward its deck is refused. The offset against the lift's new position would be inside the
// server's 75-yard bound while the character stands at the old floor, which is not the deck.
func TestServeBoardRefusesALiftThatMovesDuringTheWalk(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x5A, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTransportTable(boardLiftTable(9001))
	trApply(t, w, now, trCreateBlock(lift, objects.TypeGameObject,
		boardLiftMove([4]float32{1000, 2000, 50, 0}, 0, []uint32{0}),
		trGOValues(9001, 11, 25, 0, [4]float32{0, 0, 0, 1})))
	s, _, _ := boardSession(t, w, now)
	rec := &boardClock{transferRecorder: &transferRecorder{now: now}}
	moved := false
	rec.onWait = func(at time.Time) {
		if moved {
			return
		}
		moved = true
		// The lift's next create: it is resting at the floor ten yards up.
		trApply(t, w, at, trCreateBlock(lift, objects.TypeGameObject,
			boardLiftMove([4]float32{1000, 2000, 60, 0}, 0, []uint32{0}),
			trGOValues(9001, 11, 25, 0, [4]float32{0, 0, 0, 1})))
	}
	s.fightSender = rec
	s.mover.Sender = rec
	s.nowFn = func() time.Time { return rec.now }
	s.mover.X = 998
	x, y, z := float32(1003), float32(2000), float32(50)
	if _, err := s.serveBoard(context.Background(), serveBoardParams{GUID: GUID(lift), X: &x, Y: &y, Z: &z}); err == nil || !strings.Contains(err.Error(), "moved away from the deck point") {
		t.Fatalf("boarding a lift that changed floors: %v", err)
	}
	if _, aboard := s.mover.OnTransport(); aboard {
		t.Fatal("the mover boarded the lift at the wrong floor")
	}
}

// TestServeBoardRefusesAFarDeckPointBeforeWalking: a deck point over the server's 75-yard offset bound is refused
// before the character moves, so a refused boarding sends no movement packet at all.
func TestServeBoardRefusesAFarDeckPointBeforeWalking(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x5B, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTransportTable(boardLiftTable(9001))
	trApply(t, w, now, trCreateBlock(lift, objects.TypeGameObject,
		boardLiftMove([4]float32{1000, 2000, 50, 0}, 0, []uint32{0}),
		trGOValues(9001, 11, 25, 0, [4]float32{0, 0, 0, 1})))
	s, rec, _ := boardSession(t, w, now)
	x, y, z := float32(1080), float32(2000), float32(50)
	if _, err := s.serveBoard(context.Background(), serveBoardParams{GUID: GUID(lift), X: &x, Y: &y, Z: &z}); err == nil || !strings.Contains(err.Error(), "over the server's 75-yard limit") {
		t.Fatalf("a deck point 80 yd out: %v", err)
	}
	rec.mu.Lock()
	sent := len(rec.sent)
	rec.mu.Unlock()
	if sent != 0 {
		t.Fatalf("%d movement packet(s) went out for a refused deck point", sent)
	}
}

// TestServeBoardRefusesMovingAndUnknown: a lift off its stop frame and a boat whose position the model cannot place
// are refused before any packet.
func TestServeBoardRefusesMovingAndUnknown(t *testing.T) {
	now := time.Unix(1700000000, 0)
	moving := wire.GUID{Low: 0x52, High: 0xF110000000000000}
	boat := wire.GUID{Low: 0x53, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTransportTable(boardLiftTable(9001))
	trApply(t, w, now,
		trCreateBlock(moving, objects.TypeGameObject,
			boardLiftMove([4]float32{1000, 2000, 50, 0}, 0, nil),
			trGOValues(9001, 11, 24, 0, [4]float32{0, 0, 0, 1})),
		trCreateBlock(boat, objects.TypeGameObject,
			boardShipMove([4]float32{0, 0, 0, 0}, 5000, 1000, true),
			trGOValues(20808, 15, 24, 240000, [4]float32{0, 0, 0, 1})))

	s, rec, _ := boardSession(t, w, now)
	if _, err := s.serveBoard(context.Background(), serveBoardParams{GUID: GUID(moving)}); err == nil || !strings.Contains(err.Error(), "moving") {
		t.Fatalf("a moving lift: %v", err)
	}
	if _, err := s.serveBoard(context.Background(), serveBoardParams{GUID: GUID(boat)}); err == nil || !strings.Contains(err.Error(), "position is unknown") {
		t.Fatalf("an unplaced boat: %v", err)
	}
	rec.mu.Lock()
	sent := len(rec.sent)
	rec.mu.Unlock()
	if sent != 0 {
		t.Fatalf("%d packet(s) went out for refused boards", sent)
	}
}

// TestServeBoardStoppedShipAndLeave: a docked ship is boarded at the deck point, and leave sends a packet without the
// block at the deck's world position.
func TestServeBoardStoppedShipAndLeave(t *testing.T) {
	now := time.Unix(1700000000, 0)
	ship := wire.GUID{Low: 0x54, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTaxiPaths(objects.NewTaxiPathTable([]db2.TaxiPathRow{{ID: 7}}, []db2.TaxiPathNodeRow{
		{ID: 1, PathID: 7, NodeIndex: 0, MapID: 0, Loc: [3]float32{0, 0, 0}},
		{ID: 2, PathID: 7, NodeIndex: 1, MapID: 0, Loc: [3]float32{100, 0, 0}},
		{ID: 3, PathID: 7, NodeIndex: 2, MapID: 0, Loc: [3]float32{200, 0, 0}},
		{ID: 4, PathID: 7, NodeIndex: 3, MapID: 0, Loc: [3]float32{300, 0, 0}},
		{ID: 5, PathID: 7, NodeIndex: 4, MapID: 0, Loc: [3]float32{400, 0, 0}},
	}))
	trApply(t, w, now, trCreateBlock(ship, objects.TypeGameObject,
		boardShipMove([4]float32{0, 0, 0, 0}, 5000, 1000, true),
		trGOValues(20808, 15, 24, 30000, [4]float32{0, 0, 0, 1})))
	// The template's query answer usually arrives after the create: it gives the already-built state its path.
	w.SetGameObjectName(objects.GameObjectName{Entry: 20808, Found: true, Type: 15, Data: [objects.MaxGameObjectData]int32{7, 10, 10}})
	sx, sy, sz, _, ok := w.TransportPose(ship, now)
	if !ok {
		t.Fatal("the ship is not placed")
	}
	s, _, _ := boardSession(t, w, now)
	rec := &boardClock{transferRecorder: &transferRecorder{now: now}}
	s.fightSender = rec
	s.mover.Sender = rec
	s.nowFn = func() time.Time { return rec.now }
	s.mover.X, s.mover.Y, s.mover.Z = sx, sy, sz // stand on the dock, at the ship's own position
	board, err := s.serveBoard(context.Background(), serveBoardParams{GUID: GUID(ship)})
	if err != nil {
		t.Fatalf("board: %v", err)
	}
	if board.Kind != "map_transport" || board.Transport.GUID != GUID(ship) {
		t.Fatalf("board answer %+v", board)
	}
	// Step off onto the pier, five yards away.
	tx, ty, tz := sx+5, sy, sz
	leave, err := s.serveLeave(context.Background(), serveLeaveParams{X: &tx, Y: &ty, Z: &tz})
	if err != nil {
		t.Fatalf("leave: %v", err)
	}
	if leave.Transport.GUID != GUID(ship) || !leave.Walked {
		t.Fatalf("leave answer %+v", leave)
	}
	if !nearf(leave.X, tx) || !nearf(leave.Y, ty) || !nearf(leave.Z, tz) {
		t.Fatalf("the character stands at %.2f %.2f %.2f, want %.2f %.2f %.2f", leave.X, leave.Y, leave.Z, tx, ty, tz)
	}
	rec.mu.Lock()
	last := rec.sent[len(rec.sent)-1]
	rec.mu.Unlock()
	mi := moveOfPacket(t, last.payload)
	if mi.Transport != nil {
		t.Fatalf("a packet after the boarding carries a transport block: %+v", mi.Transport)
	}
	if _, aboard := s.mover.OnTransport(); aboard {
		t.Fatal("the mover is still aboard after leave")
	}
	// And a second leave is refused: there is nothing to step off.
	if _, err := s.serveLeave(context.Background(), serveLeaveParams{}); err == nil || !strings.Contains(err.Error(), "not on a transport") {
		t.Fatalf("a second leave: %v", err)
	}
}

// TestServeLeaveRefusesMoving: a ship that left its dock cannot be stepped off.
func TestServeLeaveRefusesMoving(t *testing.T) {
	now := time.Unix(1700000000, 0)
	ship := wire.GUID{Low: 0x55, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTaxiPaths(objects.NewTaxiPathTable([]db2.TaxiPathRow{{ID: 7}}, []db2.TaxiPathNodeRow{
		{ID: 1, PathID: 7, NodeIndex: 0, MapID: 0, Loc: [3]float32{0, 0, 0}},
		{ID: 2, PathID: 7, NodeIndex: 1, MapID: 0, Loc: [3]float32{100, 0, 0}},
		{ID: 3, PathID: 7, NodeIndex: 2, MapID: 0, Loc: [3]float32{200, 0, 0}},
		{ID: 4, PathID: 7, NodeIndex: 3, MapID: 0, Loc: [3]float32{300, 0, 0}},
		{ID: 5, PathID: 7, NodeIndex: 4, MapID: 0, Loc: [3]float32{400, 0, 0}},
	}))
	trApply(t, w, now, trCreateBlock(ship, objects.TypeGameObject,
		boardShipMove([4]float32{0, 0, 0, 0}, 5000, 1000, false),
		trGOValues(20808, 15, 24, 30000, [4]float32{0, 0, 0, 1})))
	w.SetGameObjectName(objects.GameObjectName{Entry: 20808, Found: true, Type: 15, Data: [objects.MaxGameObjectData]int32{7, 10, 10}})
	s, _, _ := boardSession(t, w, now)
	s.mover.Board(s.rideFor(objects.TransportInfo{GUID: ship, Seat: -1}))
	if _, err := s.serveLeave(context.Background(), serveLeaveParams{}); err == nil || !strings.Contains(err.Error(), "moving") {
		t.Fatalf("leave a moving ship: %v", err)
	}
}

// TestTeleportOntoTransportSeatsTheRideAndFollows: SMSG_MOVE_TELEPORT with a transport GUID carries the deck offset,
// so the mover adopts the ride, acks the teleport, and its later packets follow the moving lift with a valid offset.
func TestTeleportOntoTransportSeatsTheRideAndFollows(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x56, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTransportTable(boardLiftTable(9001))
	trApply(t, w, now, trCreateBlock(lift, objects.TypeGameObject,
		boardLiftMove([4]float32{1000, 2000, 50, 0}, 0, nil),
		trGOValues(9001, 11, 24, 0, [4]float32{0, 0, 0, 1})))
	s, rec, _ := boardSession(t, w, now)
	s.mover.X, s.mover.Y, s.mover.Z = 900, 1900, 40

	mustFeed(t, s, sideInstance, wire.SMSGMoveTeleport, boardTeleportPayload(s.self, 9, [4]float32{1, 0, 2, 0}, &lift))

	if ride, aboard := s.mover.OnTransport(); !aboard || ride.GUID != lift {
		t.Fatalf("the ride after the teleport: %+v %v", ride, aboard)
	}
	if rec.count(wire.CMSGMoveTeleportAck) != 1 {
		t.Fatalf("the teleport ack: %v", rec.cores())
	}
	// Offset (1,0,2) on the lift's floor 0: the world position is the lift plus (1,0,2).
	if x, _, z, _ := s.mover.Position(); !nearf(x, 1001) || !nearf(z, 52) {
		t.Fatalf("the deck position is %.2f %.2f", x, z)
	}
	// The lift rises; every packet keeps the offset and follows the lift's placed position.
	for i := range 3 {
		rec.now = now.Add(time.Duration(300*(i+1)) * time.Millisecond)
		if err := s.mover.SendHeartbeat(); err != nil {
			t.Fatalf("heartbeat %d: %v", i, err)
		}
		rec.mu.Lock()
		p := rec.sent[len(rec.sent)-1]
		rec.mu.Unlock()
		mi := moveOfPacket(t, p.payload)
		if mi.Transport == nil || !nearf(mi.Transport.X, 1) || !nearf(mi.Transport.Z, 2) {
			t.Fatalf("heartbeat %d lost the offset: %+v", i, mi.Transport)
		}
		if math.Abs(float64(mi.Transport.X)) > 75 || math.Abs(float64(mi.Transport.Y)) > 75 || math.Abs(float64(mi.Transport.Z)) > 75 {
			t.Fatalf("heartbeat %d offset over 75: %+v", i, mi.Transport)
		}
		// The lift rises 10 yd a second; the offset adds 2.
		wantZ := 50 + 10*float32(i+1)*0.3 + 2
		if !nearf(mi.Z, wantZ) {
			t.Fatalf("heartbeat %d z %.2f, want %.2f", i, mi.Z, wantZ)
		}
	}
}

// TestSilentBoardingRefusalIsReported: the server states the character on the ground (a movement relay) inside the
// confirmation window; the client reports the silent refusal, ends the ride and fails the call.
func TestSilentBoardingRefusalIsReported(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x57, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTransportTable(boardLiftTable(9001))
	trApply(t, w, now, trCreateBlock(lift, objects.TypeGameObject,
		boardLiftMove([4]float32{1000, 2000, 50, 0}, 0, []uint32{0}),
		trGOValues(9001, 11, 25, 0, [4]float32{0, 0, 0, 1})))
	s, _, lines := boardSession(t, w, now)
	// The server's relay of the character's own movement, without a transport block: what a refused boarding leaves.
	mi := objects.MovementInfo{GUID: s.self, Time: 5, X: 1000, Y: 2000, Z: 50, GravityModifier: 1}
	buf := wire.NewWriter()
	objects.WriteMovementInfo(buf, mi)
	queueSelfUpdate(s, wire.SMSGMoveUpdate, buf.Bytes())
	if _, err := s.serveBoard(context.Background(), serveBoardParams{GUID: GUID(lift)}); err == nil || !strings.Contains(err.Error(), "boarding packet was refused") {
		t.Fatalf("board: %v, want the refusal", err)
	}
	if _, aboard := s.mover.OnTransport(); aboard {
		t.Fatal("the ride survived the server's ground statement")
	}
	found := false
	for _, line := range *lines {
		if strings.Contains(line, "boarding packet was refused") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no refusal line: %q", *lines)
	}
}

// boardClock is the recording transport with a clock that moves on WaitUntil, so a walk can run; onWait runs after
// each wait, which is where a test changes the world while the wait answers packets.
type boardClock struct {
	*transferRecorder
	onWait func(at time.Time)
}

func (b *boardClock) WaitUntil(ctx context.Context, until time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if until.After(b.now) {
		b.now = until
	}
	if b.onWait != nil {
		b.onWait(b.now)
	}
	return nil
}

// boardTeleportPayload writes SMSG_MOVE_TELEPORT's payload (MoveTeleport::Write, MovementPackets.cpp:811-833).
func boardTeleportPayload(mover wire.GUID, sequence uint32, pos [4]float32, transport *wire.GUID) []byte {
	b := wire.NewWriter()
	wire.WritePackedGUID(b, mover)
	b.WriteU32(sequence)
	for _, f := range pos {
		b.WriteFloat32(f)
	}
	b.WriteBit(transport != nil)
	b.WriteBit(false) // has vehicle
	b.WriteBit(false) // preload world
	b.FlushBits()
	if transport != nil {
		wire.WritePackedGUID(b, *transport)
	}
	return b.Bytes()
}

// TestStatusDropsAStaleModelRideAfterLeave: the model keeps the transport block a server statement gave the
// character even after the client steps off (the server never echoes the step off), so status must read the mover's
// ride, not the model's leftover.
func TestStatusDropsAStaleModelRideAfterLeave(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x58, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTransportTable(boardLiftTable(9001))
	trApply(t, w, now, trCreateBlock(lift, objects.TypeGameObject,
		boardLiftMove([4]float32{1000, 2000, 50, 0}, 0, []uint32{0}),
		trGOValues(9001, 11, 25, 0, [4]float32{0, 0, 0, 1})))
	s, _, _ := boardSession(t, w, now)
	selfUpdate, err := objects.ParseUpdateObject(fakeUnitCreateBlock(fakePackedGUID(wire.GUID(s.self)), 0, 1000, 2000, 50, 7, 0, 100, 100, 1, 0))
	if err != nil {
		t.Fatalf("the self create: %v", err)
	}
	w.Apply(selfUpdate, now)
	if _, err := s.serveBoard(context.Background(), serveBoardParams{GUID: GUID(lift)}); err != nil {
		t.Fatalf("board: %v", err)
	}
	// The server confirms the ride with the character's own movement relay, which also writes the model's self row.
	buf := wire.NewWriter()
	objects.WriteMovementInfo(buf, objects.MovementInfo{
		GUID: s.self, Time: 1, X: 1000, Y: 2000, Z: 50,
		Transport: &objects.TransportInfo{GUID: lift, Seat: -1},
	})
	mustFeed(t, s, sideInstance, wire.SMSGMoveUpdate, buf.Bytes())
	if _, ok := w.TransportOf(s.self); !ok {
		t.Fatal("the model did not learn the ride from the relay")
	}
	if st := s.serveStatus(&serveState{}); st.Transport == nil || st.Transport.GUID != GUID(lift) {
		t.Fatalf("status while aboard: %+v", st.Transport)
	}
	if _, err := s.serveLeave(context.Background(), serveLeaveParams{}); err != nil {
		t.Fatalf("leave: %v", err)
	}
	if st := s.serveStatus(&serveState{}); st.Transport != nil {
		t.Fatalf("status after leaving still reports the model's stale ride: %+v", st.Transport)
	}
}

// TestTeleportOntoUnplacedTransportKeepsTheLastPosition: a transport teleport whose destination the model cannot
// place sets the ride and acks, but the character keeps its last world position instead of reporting the deck
// offset as one, and walking is refused until the transport can be placed.
func TestTeleportOntoUnplacedTransportKeepsTheLastPosition(t *testing.T) {
	now := time.Unix(1700000000, 0)
	boat := wire.GUID{Low: 0x59, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	trApply(t, w, now, trCreateBlock(boat, objects.TypeGameObject,
		boardShipMove([4]float32{0, 0, 0, 0}, 5000, 1000, true),
		trGOValues(20808, 15, 24, 240000, [4]float32{0, 0, 0, 1})))
	s, rec, _ := boardSession(t, w, now)
	s.mover.X, s.mover.Y, s.mover.Z = 900, 1900, 40
	mustFeed(t, s, sideInstance, wire.SMSGMoveTeleport, boardTeleportPayload(s.self, 4, [4]float32{1, 0, 2, 0}, &boat))
	if _, aboard := s.mover.OnTransport(); !aboard {
		t.Fatal("the transport teleport did not seat the ride")
	}
	if x, y, z, _ := s.mover.Position(); !nearf(x, 900) || !nearf(y, 1900) || !nearf(z, 40) {
		t.Fatalf("the position became %.2f %.2f %.2f, want the last world position", x, y, z)
	}
	if rec.count(wire.CMSGMoveTeleportAck) != 1 {
		t.Fatalf("the teleport ack: %v", rec.cores())
	}
	if err := s.mover.MoveTo(context.Background(), 910, 1900, 40); err == nil || !strings.Contains(err.Error(), "position is unknown") {
		t.Fatalf("a walk on the unplaced transport: %v", err)
	}
	// A normal leave needs a placed, stopped transport: the character would be trapped without force, so force sends
	// the step-off packet at the last world position the server stated.
	if _, err := s.serveLeave(context.Background(), serveLeaveParams{}); err == nil || !strings.Contains(err.Error(), "use force") {
		t.Fatalf("a leave on the unplaced transport: %v", err)
	}
	leave, err := s.serveLeave(context.Background(), serveLeaveParams{Force: true})
	if err != nil {
		t.Fatalf("a forced leave: %v", err)
	}
	if _, aboard := s.mover.OnTransport(); aboard {
		t.Fatal("the forced leave kept the ride")
	}
	if !nearf(leave.X, 900) || !nearf(leave.Y, 1900) || !nearf(leave.Z, 40) {
		t.Fatalf("the forced leave is at %.2f %.2f %.2f, want the last world position", leave.X, leave.Y, leave.Z)
	}
	rec.mu.Lock()
	last := rec.sent[len(rec.sent)-1]
	rec.mu.Unlock()
	mi := moveOfPacket(t, last.payload)
	if last.core != wire.CMSGMoveHeartbeat || mi.Transport != nil {
		t.Fatalf("the forced leave packet: %s transport %+v", wire.ClientName(last.core), mi.Transport)
	}
	if !nearf(mi.X, 900) || !nearf(mi.Y, 1900) || !nearf(mi.Z, 40) {
		t.Fatalf("the forced leave packet is at %.2f %.2f %.2f", mi.X, mi.Y, mi.Z)
	}
}

// moveOfPacket decodes one sent movement packet.
func moveOfPacket(t *testing.T, payload []byte) objects.MovementInfo {
	t.Helper()
	mi, err := objects.ParseMovementPacket(payload)
	if err != nil {
		t.Fatalf("movement packet: %v", err)
	}
	return mi
}

// nearf is near with the world tests' tolerance.
func nearf(a, b float32) bool { return math.Abs(float64(a-b)) < 0.02 }

// selfCreateWithTransport builds one SMSG_UPDATE_OBJECT carrying the character's own create block (ThisIsYou,
// MovementUpdate) and the given transport block: the server's statement that names the character and the ride.
func selfCreateWithTransport(t *testing.T, guid wire.GUID, tr objects.TransportInfo) []byte {
	t.Helper()
	values := make([]byte, 0, 16)
	values = append(values, 0x01)          // field flags: owner
	values = append(values, 3, 0xFF)       // fragment ids: CGObject, end
	values = append(values, 0x01)          // CGObject is indirect
	values = appendU32(values, 0)          // EntryID
	values = appendU32(values, 0)          // DynamicFlags
	values = appendU32(values, 0x3F800000) // Scale

	block := make([]byte, 0, 160)
	block = append(block, 1) // UPDATETYPE_CREATE_OBJECT
	packed := wire.NewWriter()
	wire.WritePackedGUID(packed, guid)
	block = append(block, packed.Bytes()...)
	block = append(block, 0) // TYPEID_OBJECT
	bits := fakeBits{}
	bits.bit(true)  // HasEntityPosition
	bits.bit(false) // NoBirthAnim
	bits.bit(false) // EnablePortals
	bits.bit(false) // PlayHoverAnim
	bits.bit(true)  // ThisIsYou
	bits.bit(true)  // MovementUpdate
	for range 15 {
		bits.bit(false)
	}
	block = append(block, bits.flush()...)
	block = appendU32(block, 0) // pause times

	mv := wire.NewWriter()
	objects.WriteMovementInfo(mv, objects.MovementInfo{
		GUID: guid, Flags: 0x80000000, Time: 1,
		X: 1000, Y: 2000, Z: 50, GravityModifier: 1,
		Transport: &tr,
	})
	block = append(block, mv.Bytes()...)
	for range 9 {
		block = append(block, fakeF32(2.5)...) // MOVE_WALK through MOVE_PITCH_RATE
	}
	block = appendU32(block, 0)          // movement forces count
	block = append(block, fakeF32(1)...) // movement forces mod magnitude
	for range 17 {
		block = append(block, fakeF32(0)...)
	}
	b := fakeBits{}
	b.bit(false) // HasSpline
	block = append(block, b.flush()...)
	block = appendU32(block, uint32(len(values)))
	block = append(block, values...)

	out := make([]byte, 0, len(block)+16)
	out = appendU16(out, 0) // map id
	out = appendU32(out, 1) // block count
	head := fakeBits{}
	head.bit(true)  // the constant unk bit
	head.bit(false) // no destroy or out-of-range lists
	out = append(out, head.flush()...)
	out = appendU32(out, uint32(len(block)))
	out = append(out, block...)
	return out
}

// queueSelfUpdate puts one server packet where board's confirmation wait reads it.
func queueSelfUpdate(s *session, core uint32, payload []byte) {
	if s.events == nil {
		s.events = make(chan event, 1)
	}
	s.events <- event{side: sideInstance, p: worldconn.Packet{Core: core, Name: wire.ServerName(core), Payload: payload}}
}

// TestServeBoardConfirmedByAnOwnCreate: the boarding packet is confirmed when the next update naming the character
// states the transport (an own create; the core never echoes the mover's own movement).
func TestServeBoardConfirmedByAnOwnCreate(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x5A, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTransportTable(boardLiftTable(9001))
	trApply(t, w, now, trCreateBlock(lift, objects.TypeGameObject,
		boardLiftMove([4]float32{1000, 2000, 50, 0}, 0, []uint32{0}),
		trGOValues(9001, 11, 25, 0, [4]float32{0, 0, 0, 1})))
	s, _, _ := boardSession(t, w, now)
	queueSelfUpdate(s, wire.SMSGUpdateObject, selfCreateWithTransport(t, s.self, objects.TransportInfo{
		GUID: lift, X: 0, Y: 0, Z: 0, Seat: -1,
	}))
	board, err := s.serveBoard(context.Background(), serveBoardParams{GUID: GUID(lift)})
	if err != nil {
		t.Fatalf("board: %v", err)
	}
	if !board.Confirmed || board.Note != "" {
		t.Fatalf("board answer confirmed=%v note=%q, want a confirmed boarding", board.Confirmed, board.Note)
	}
	if _, aboard := s.mover.OnTransport(); !aboard {
		t.Fatal("the ride is gone after the confirmation")
	}
}

// TestServeBoardReportsUnconfirmed: no update names the character after the boarding packet (the core sends none for
// the mover's own movement), so the answer reports the boarding as unconfirmed instead of claiming success.
func TestServeBoardReportsUnconfirmed(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lift := wire.GUID{Low: 0x5B, High: 0xF110000000000000}
	w := objects.NewWorld(0)
	w.SetTransportTable(boardLiftTable(9001))
	trApply(t, w, now, trCreateBlock(lift, objects.TypeGameObject,
		boardLiftMove([4]float32{1000, 2000, 50, 0}, 0, []uint32{0}),
		trGOValues(9001, 11, 25, 0, [4]float32{0, 0, 0, 1})))
	s, _, lines := boardSession(t, w, now)
	board, err := s.serveBoard(context.Background(), serveBoardParams{GUID: GUID(lift)})
	if err != nil {
		t.Fatalf("board: %v", err)
	}
	if board.Confirmed || board.Note != "boarding unconfirmed" {
		t.Fatalf("board answer confirmed=%v note=%q, want boarding unconfirmed", board.Confirmed, board.Note)
	}
	if _, aboard := s.mover.OnTransport(); !aboard {
		t.Fatal("an unconfirmed boarding dropped the local ride")
	}
	found := false
	for _, line := range *lines {
		if strings.Contains(line, "boarding on transport") && strings.Contains(line, "unconfirmed") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no unconfirmed line: %q", *lines)
	}
}
