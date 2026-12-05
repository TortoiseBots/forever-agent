package objects

// The mover's transport state (ride.go): every packet while aboard carries the transport block, the world position
// is the transport's placed pose plus the offset, and the offset stays the deck offset while the transport moves.
// The fixtures are a fake pose, not a packet: the placement maths are pinned by transport_test.go.

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// rideMover builds a mover on a fake clock, standing at (1000, 2000, 50).
func rideMover(start time.Time) (*Mover, *fakeSender, *wire.GUID) {
	var guid wire.GUID
	guid.Low = 0x3311
	guid.High = 0x0A44330000000000
	sender := &fakeSender{now: start}
	m := &Mover{
		GUID:       guid,
		Sender:     sender,
		ClientTime: func(now time.Time) uint32 { return uint32(now.Sub(start).Milliseconds()) },
		X:          1000, Y: 2000, Z: 50,
		RunSpeed: 7,
		Flags:    FlagTouchingGround,
	}
	return m, sender, &guid
}

// TestMoverBoardCarriesTheTransportBlock: the boarding packet names the transport, keeps the deck offset in the
// block, and states the world position as the placed transport plus the offset rotated by the transport's facing
// (Position.cpp:34-40).
func TestMoverBoardCarriesTheTransportBlock(t *testing.T) {
	start := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	m, sender, _ := rideMover(start)
	var lift wire.GUID
	lift.Low = 0x51
	lift.High = 0xF110000000000000
	// A lift at (100, 200, 30) facing +Y (pi/2): offset (2, 0, 1) puts the deck point at (100, 202, 31).
	pose := func(at time.Time) (float32, float32, float32, float32, bool) {
		return 100, 200, 30, float32(math.Pi / 2), true
	}
	m.Board(Ride{GUID: lift, X: 2, Y: 0, Z: 1, O: 0.3, Seat: -1, Pose: pose})
	if err := m.SendHeartbeat(); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || sender.sent[0].core != wire.CMSGMoveHeartbeat {
		t.Fatalf("sent %v", sender.sent)
	}
	mi := moveOf(t, sender.sent[0])
	if mi.Transport == nil {
		t.Fatal("the boarding packet has no transport block")
	}
	tr := mi.Transport
	if tr.GUID != lift || tr.Seat != -1 || !near(tr.X, 2) || !near(tr.Y, 0) || !near(tr.Z, 1) || !near(tr.O, 0.3) {
		t.Fatalf("transport block %+v", tr)
	}
	if !near(mi.X, 100) || !near(mi.Y, 202) || !near(mi.Z, 31) {
		t.Fatalf("world position %.2f %.2f %.2f, want 100 202 31", mi.X, mi.Y, mi.Z)
	}
	if !near(mi.O, float32(math.Pi/2)+0.3) {
		t.Fatalf("world facing %.3f, want the transport's plus the offset's", mi.O)
	}
	if mi.Time != tr.Time {
		t.Fatalf("block time %d, packet time %d", tr.Time, mi.Time)
	}
}

// TestMoverRideFollowsTheTransportWithoutDrifting: the world position follows the moving transport on every packet
// while the offset stays the deck offset, so repeated heartbeats never exceed the server's 75-yard bound and the
// character does not stay behind.
func TestMoverRideFollowsTheTransportWithoutDrifting(t *testing.T) {
	start := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	m, sender, _ := rideMover(start)
	var tram wire.GUID
	tram.Low = 0x52
	tram.High = 0xF110000000000000
	x := float32(100)
	pose := func(at time.Time) (float32, float32, float32, float32, bool) {
		return x, 200, 30, 0, true
	}
	m.Board(Ride{GUID: tram, X: 1, Y: 0, Z: 2, O: 0, Seat: -1, Pose: pose})
	for range 4 {
		if err := m.SendHeartbeat(); err != nil {
			t.Fatal(err)
		}
		x += 5 // the tram moves on between packets
		sender.now = sender.now.Add(500 * time.Millisecond)
	}
	if len(sender.sent) != 4 {
		t.Fatalf("sent %d packets", len(sender.sent))
	}
	for i, p := range sender.sent {
		mi := moveOf(t, p)
		if mi.Transport == nil || !near(mi.Transport.X, 1) || !near(mi.Transport.Y, 0) || !near(mi.Transport.Z, 2) {
			t.Fatalf("packet %d lost the deck offset: %+v", i, mi.Transport)
		}
		wantX := float32(100 + 5*i + 1)
		if !near(mi.X, wantX) || !near(mi.Y, 200) || !near(mi.Z, 32) {
			t.Fatalf("packet %d at %.2f %.2f %.2f, want %.2f 200 32", i, mi.X, mi.Y, mi.Z, wantX)
		}
	}
	// The client's belief follows too: a read between packets is where the tram is now, not where it was.
	x = 300
	if px, _, _, _ := m.Position(); !near(px, 301) {
		t.Fatalf("position after the tram moved: %.2f, want 301", px)
	}
}

// TestMoverLeaveSendsNoBlockAndStaysPut: leaving sends one packet without the transport block at the deck's world
// position, and the belief stops following the transport afterwards.
func TestMoverLeaveSendsNoBlockAndStaysPut(t *testing.T) {
	start := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	m, sender, _ := rideMover(start)
	var ship wire.GUID
	ship.Low = 0x53
	ship.High = 0xF110000000000000
	x := float32(100)
	pose := func(at time.Time) (float32, float32, float32, float32, bool) {
		return x, 200, 30, 0, true
	}
	m.Board(Ride{GUID: ship, X: 0, Y: 3, Z: 1, O: 0, Seat: -1, Pose: pose})
	x = 120
	if err := m.SendLeave(); err != nil {
		t.Fatal(err)
	}
	if _, aboard := m.OnTransport(); aboard {
		t.Fatal("the mover is still aboard after SendLeave")
	}
	mi := moveOf(t, sender.sent[len(sender.sent)-1])
	if mi.Transport != nil {
		t.Fatalf("the leave packet carries a transport block: %+v", mi.Transport)
	}
	if !near(mi.X, 120) || !near(mi.Y, 203) || !near(mi.Z, 31) {
		t.Fatalf("the leave packet is at %.2f %.2f %.2f, want the ship's deck position 120 203 31", mi.X, mi.Y, mi.Z)
	}
	// The ship sails on, but the character no longer follows it.
	x = 200
	if px, _, _, _ := m.Position(); !near(px, 120) {
		t.Fatalf("the position followed the ship after leaving: %.2f", px)
	}
}

// TestMoverRefusesOrdinaryMovementWhileAboard: a walk or a stop while the ride is set is refused with
// ErrOnTransport (the packets would carry the transport-derived position and the leg could never progress), while a
// turn is allowed and carries the transport block with the new offset. A ride whose pose is unknown is refused as
// unknown, never walked from a stale point.
func TestMoverRefusesOrdinaryMovementWhileAboard(t *testing.T) {
	start := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	m, sender, _ := rideMover(start)
	var lift wire.GUID
	lift.Low = 0x54
	lift.High = 0xF110000000000000
	m.Board(Ride{GUID: lift, X: 1, Y: 0, Z: 0, Seat: -1, Pose: func(time.Time) (float32, float32, float32, float32, bool) {
		return 100, 200, 30, 0, true
	}})
	for name, err := range map[string]error{
		"walk": m.MoveTo(context.Background(), 110, 200, 30),
		"stop": m.Stop(),
		"path": m.WalkPath(context.Background(), [][3]float32{{110, 200, 30}}),
	} {
		if !errors.Is(err, ErrOnTransport) {
			t.Fatalf("%s: %v, want ErrOnTransport", name, err)
		}
	}
	// A turn on the deck goes out with the transport block: the character's world facing is the requested one and
	// the block holds the offset in the transport's frame (its facing is 0 here, so the two are equal).
	if ride, aboard := m.OnTransport(); !aboard || ride.GUID != lift {
		t.Fatalf("ride before the turn: %+v aboard=%v, want %v", ride, aboard, lift)
	}
	if err := m.Face(1); err != nil {
		t.Fatalf("a turn on the deck: %v", err)
	}
	mi := moveOf(t, sender.sent[len(sender.sent)-1])
	if mi.Transport == nil || mi.Transport.GUID != lift || !near(mi.Transport.O, 1) || !near(mi.O, 1) {
		t.Fatalf("the facing packet: transport %+v, facing %.2f", mi.Transport, mi.O)
	}
	if err := m.SendLeave(); err != nil {
		t.Fatal(err)
	}
	if err := m.Face(1); err != nil {
		t.Fatalf("a turn after leaving: %v", err)
	}

	// An unplaced transport: no world position can be derived, so a walk is refused instead of starting from a stale
	// point, a turn is refused too, and a read keeps the last position.
	before := m.X
	m.Board(Ride{GUID: lift, X: 1, Y: 0, Z: 0, Seat: -1, Pose: func(time.Time) (float32, float32, float32, float32, bool) {
		return 0, 0, 0, 0, false
	}})
	if err := m.MoveTo(context.Background(), 110, 200, 30); err == nil || errors.Is(err, ErrOnTransport) {
		t.Fatalf("a walk on an unplaced transport: %v", err)
	}
	if err := m.Face(1); err == nil || errors.Is(err, ErrOnTransport) {
		t.Fatalf("a turn on an unplaced transport: %v", err)
	}
	if m.X != before {
		t.Fatalf("the position moved to %.2f on an unplaced transport", m.X)
	}
}

// TestMoverChaseEndsWhenARideStarts: a teleport onto a transport during a chase ends the chase with ErrOnTransport
// and no stop packet (the ground line is over and the server carries the passenger).
func TestMoverChaseEndsWhenARideStarts(t *testing.T) {
	start := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	m, sender, _ := rideMover(start)
	var lift wire.GUID
	lift.Low = 0x55
	lift.High = 0xF110000000000000
	waits := 0
	sender.onWait = func(time.Time) {
		if waits++; waits == 2 {
			m.Board(Ride{GUID: lift, X: 1, Y: 0, Z: 0, Seat: -1, Pose: func(time.Time) (float32, float32, float32, float32, bool) {
				return 100, 200, 30, 0, true
			}})
		}
	}
	err := m.ChaseTo(context.Background(), ChaseGoal{
		Dest:    func(time.Time) (float32, float32, float32) { return 1100, 2000, 50 },
		Arrived: func(time.Time) bool { return false },
	})
	if !errors.Is(err, ErrOnTransport) {
		t.Fatalf("the chase: %v, want ErrOnTransport", err)
	}
	for _, p := range sender.sent {
		if p.core == wire.CMSGMoveStop {
			t.Fatalf("a stop packet went out after the ride started: %v", sender.sent)
		}
	}
}
