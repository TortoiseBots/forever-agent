package world

// Boarding, riding and leaving a transport (issue #350 phase 3). The server reads a movement packet with the
// transport block as boarding (MovementHandler.cpp:511-554): it adds the player as a passenger, and any later
// packet without the block removes it. The player's world position in every packet is the transport's position plus
// the offset rotated by the transport's orientation (Position.cpp:34-40), so while aboard the mover derives it from
// the transport's placed pose instead of walking. A packet the server drops without an answer (an offset over 75 yd
// on an axis, a world position over 533 yd from its own) is caught by the next server statement of the character's
// position, which then has no transport block.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// boardOffsetLimit is the server's transport offset bound: a block whose x, y or z is more than this many yards from
// the transport's position is dropped before the boarding (MovementHandler.cpp:521-523).
const boardOffsetLimit = 75

// boardDeckTolerance is how far the character may end the approach from the deck point the walk started at, once the
// transport's own position is taken into account: the walk stops within objects.StopDistance of its target, and a
// transport that moved the deck elsewhere is refused rather than boarded at a deck-relative offset that is merely
// inside the server's 75-yard bound.
const boardDeckTolerance = 1.0

// boardConfirmWindow is how long board waits for an update that names the character after it sent the boarding
// packet. The core never echoes the mover's own movement (SendMessageToSet's mover argument is the player it skips),
// so a boarding from the ground is normally confirmed only by a much later own create or teleport: the next update
// usually names no transport, and the method reports the boarding as unconfirmed instead of success.
const boardConfirmWindow = 3 * time.Second

// serveBoardParams is board: the transport to step onto and, optionally, the world point on its deck to walk to.
// Without x/y/z the method walks to the transport's own placed position (offset zero).
type serveBoardParams struct {
	GUID GUID     `json:"guid"`
	X    *float32 `json:"x,omitempty"`
	Y    *float32 `json:"y,omitempty"`
	Z    *float32 `json:"z,omitempty"`
	// O is the facing kept on the deck, in the transport's frame (0 faces the way the transport does).
	O float32 `json:"o,omitempty"`
}

// ServeBoard is board's answer: the ride that was sent and where the character stands while it is carried.
type ServeBoard struct {
	// Transport is the ride: its guid and the character's offset in its frame.
	Transport ServeTransport `json:"transport"`
	// X, Y, Z and O are the world position the client believes after the boarding packet.
	X float32 `json:"x"`
	Y float32 `json:"y"`
	Z float32 `json:"z"`
	O float32 `json:"o"`
	// Kind is the transport's kind: "elevator" (a lift, the tram) or "map_transport" (a boat or zeppelin).
	Kind string `json:"kind"`
	// Stopped is whether the transport held its position when the character stepped on.
	Stopped bool `json:"stopped"`
	// Confirmed is true when an update naming the character stated this transport after the boarding packet. False
	// with Note "boarding unconfirmed" means no such statement arrived in the window: the ride is held locally
	// (status reports it and leave steps off it), but the server never confirmed it.
	Confirmed bool `json:"confirmed"`
	// Note explains an unconfirmed boarding: "boarding unconfirmed".
	Note string `json:"note,omitempty"`
}

// serveLeaveParams is leave: the point to step off onto. The three coordinates go together and are optional; without
// them the character only sends the packet that ends the ride and stays where it was.
type serveLeaveParams struct {
	X *float32 `json:"x,omitempty"`
	Y *float32 `json:"y,omitempty"`
	Z *float32 `json:"z,omitempty"`
	// Force sends the step-off packet even when the transport's position is unknown or it is moving, at the last
	// world position the server stated. It exists for a ride a teleport seated on a transport the world cannot
	// place: without it the character could never step off.
	Force bool `json:"force,omitempty"`
}

// ServeLeave is leave's answer: the ride that ended and where the character stands after stepping off (and, when a
// point was given, after walking there).
type ServeLeave struct {
	Transport ServeTransport `json:"transport"`
	X         float32        `json:"x"`
	Y         float32        `json:"y"`
	Z         float32        `json:"z"`
	O         float32        `json:"o"`
	Walked    bool           `json:"walked,omitempty"`
}

// rideFor turns one transport block into the mover's ride state: the offset and a pose callback into the world
// model. The callback reads the placed transport at the time a packet or a read asks for, which is what keeps the
// world position from drifting as the transport moves.
func (s *session) rideFor(tr objects.TransportInfo) objects.Ride {
	guid := tr.GUID
	r := objects.Ride{GUID: guid, X: tr.X, Y: tr.Y, Z: tr.Z, O: tr.O, Seat: tr.Seat}
	if s.world != nil {
		r.Pose = func(at time.Time) (x, y, z, o float32, ok bool) {
			return s.world.TransportPose(guid, at)
		}
	}
	return r
}

// adoptRide takes a transport block the server stated about this character (an own create, a movement relay, a
// teleport onto a transport): the server's offset wins over the client's, and the world position follows the placed
// transport from now on.
func (s *session) adoptRide(tr objects.TransportInfo, at time.Time) {
	if s.mover == nil || tr.GUID.IsZero() {
		return
	}
	s.mover.Board(s.rideFor(tr))
	if s.mover.Follow(at) {
		s.report.WalkClientPos = [4]float32{s.mover.X, s.mover.Y, s.mover.Z, s.mover.O}
		return
	}
	s.opts.logf("world: aboard transport %v at offset %.2f %.2f %.2f; its position is unknown", tr.GUID, tr.X, tr.Y, tr.Z)
}

// noteSelfTransport is the client's reaction to a server statement of the character's own position: a block with a
// transport re-seats the ride, and a statement without one while the client believes it is aboard is the server's
// silent refusal of the boarding packet (it drops a bad offset or a world position more than 533 yd from its own
// without any answer). The refusal is reported once and the ride ends: no packet may keep claiming it.
func (s *session) noteSelfTransport(tr *objects.TransportInfo, at time.Time) {
	if s.mover == nil {
		return
	}
	if tr == nil || tr.GUID.IsZero() {
		ride, aboard := s.mover.OnTransport()
		if !aboard {
			s.ridePending = false
			return
		}
		s.mover.Leave()
		if s.ridePending {
			s.opts.logf("world: the server stated the character on the ground, not on transport %v: the boarding packet was refused", ride.GUID)
		}
		s.ridePending = false
		return
	}
	// Any stated transport confirms the server holds a ride for the character; a later create or relay says which.
	s.ridePending = false
	s.adoptRide(*tr, at)
}

// transportWorldPoint is objects.rotateOffset's formula for a caller in another package: the offset rotated by the
// transport's facing and added to its position (Position::RelocateOffset, Position.cpp:34-40).
func transportWorldPoint(px, py, pz, po float32, offset [3]float32) (x, y, z float32) {
	cos, sin := float32(math.Cos(float64(po))), float32(math.Sin(float64(po)))
	return px + offset[0]*cos - offset[1]*sin, py + offset[1]*cos + offset[0]*sin, pz + offset[2]
}

// transportOffsetAt is the inverse of objects.rotateOffset: the offset in a transport's frame that puts a world point
// at x/y/z when the transport is placed at px/py/pz facing po.
func transportOffsetAt(px, py, pz, po, x, y, z float32) (ox, oy, oz float32) {
	dx, dy, dz := x-px, y-py, z-pz
	cos, sin := float32(math.Cos(float64(po))), float32(math.Sin(float64(po)))
	return dx*cos + dy*sin, dy*cos - dx*sin, dz
}

// confirmWindow is how long board waits for the server to name the character again.
func (s *session) confirmWindow() time.Duration {
	if s.boardConfirm > 0 {
		return s.boardConfirm
	}
	return boardConfirmWindow
}

// awaitBoardConfirm waits for an update that names the character and reads what it says about the ride. It reports
// true when the update stated this transport, false when the window ended without an update or the update stated no
// transport, and an error when the server stated the character on the ground (the boarding was refused) or the link
// failed. An own create or a teleport that resolves the ride first confirms it; a values-only update names the
// character without a movement statement, and an update that states no transport does not confirm one (the model's
// row may still hold an older ride, which must not stand for this boarding).
func (s *session) awaitBoardConfirm(ctx context.Context, guid wire.GUID) (bool, error) {
	deadline := time.Now().Add(s.confirmWindow())
	seq := s.selfUpdateSeq
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, nil
		}
		ev, err := s.nextCtx(ctx, "the character's own update after boarding", remaining)
		if err != nil {
			if errors.Is(err, errWaitTimeout) {
				return false, nil
			}
			return false, err
		}
		if ev.err != nil {
			if lost := s.deadErrorExcept(-1); lost != nil {
				return false, lost
			}
			return false, fmt.Errorf("world: the connection closed while waiting for the character's own update after boarding: %w", ev.err)
		}
		if err := s.handle(s.ctx, ev); err != nil {
			return false, err
		}
		if !s.ridePending {
			// An own create or a teleport stated a ride while the wait ran (noteSelfTransport resolved the pending
			// boarding). A statement without the transport dropped the ride: that is the refusal.
			ride, aboard := s.mover.OnTransport()
			if !aboard {
				return false, fmt.Errorf("board: the server stated the character on the ground, not on transport %v: the boarding packet was refused", guid)
			}
			return ride.GUID == guid, nil
		}
		if s.selfUpdateSeq == seq {
			continue
		}
		if _, aboard := s.mover.OnTransport(); !aboard {
			return false, fmt.Errorf("board: the server stated the character on the ground, not on transport %v: the boarding packet was refused", guid)
		}
		if s.selfUpdateStated {
			return s.selfUpdateTransport != nil && s.selfUpdateTransport.GUID == guid, nil
		}
		return false, nil
	}
}

// serveBoard walks onto a stopped transport's deck and sends the boarding packet.
func (s *session) serveBoard(ctx context.Context, p serveBoardParams) (ServeBoard, error) {
	if s.mover == nil {
		return ServeBoard{}, errors.New("board: no mover (the character's create block never arrived)")
	}
	guid := wire.GUID(p.GUID)
	if guid.IsZero() {
		return ServeBoard{}, errors.New("board: guid is required")
	}
	if ride, aboard := s.mover.OnTransport(); aboard {
		return ServeBoard{}, fmt.Errorf("board: the character is already on transport %v (leave it first)", ride.GUID)
	}
	if s.world == nil {
		return ServeBoard{}, fmt.Errorf("board: no transport %s in the world model", p.GUID)
	}
	o, ok := s.world.Object(guid)
	if !ok || o.TransportState == nil {
		return ServeBoard{}, fmt.Errorf("board: no transport %s in the world model", p.GUID)
	}
	kind := o.TransportState.Kind.String()
	now := s.Now()
	px, py, pz, po, ok := s.world.TransportPose(guid, now)
	if !ok {
		return ServeBoard{}, errors.New("board: the transport's position is unknown")
	}
	if stopped, known := s.world.TransportStopped(guid, now); !known || !stopped {
		return ServeBoard{}, errors.New("board: the transport is moving")
	}
	x, y, z := px, py, pz
	switch {
	case p.X != nil && p.Y != nil && p.Z != nil:
		x, y, z = *p.X, *p.Y, *p.Z
	case p.X != nil || p.Y != nil || p.Z != nil:
		return ServeBoard{}, errors.New("board: x, y and z go together")
	}
	// The deck point in the transport's frame when the walk starts: the transport must still hold it at the end, or
	// the offset below would be derived against a deck the character never reached (a lift that stopped one floor
	// up or down is still inside the server's 75-yard bound). The bound is enforced before the walk: a point the
	// server would drop must not move the character first.
	deckX, deckY, deckZ := transportOffsetAt(px, py, pz, po, x, y, z)
	if math.Abs(float64(deckX)) > boardOffsetLimit || math.Abs(float64(deckY)) > boardOffsetLimit || math.Abs(float64(deckZ)) > boardOffsetLimit {
		return ServeBoard{}, fmt.Errorf("board: the deck point is %.1f %.1f %.1f yd from the transport, over the server's %d-yard limit", deckX, deckY, deckZ, boardOffsetLimit)
	}
	if err := s.waitFallLanded(ctx); err != nil {
		return ServeBoard{}, err
	}
	if err := s.mover.MoveTo(ctx, x, y, z); err != nil {
		return ServeBoard{}, err
	}
	// The walk took time: place the transport again and refuse a deck that started moving under the character.
	now = s.Now()
	px, py, pz, po, ok = s.world.TransportPose(guid, now)
	if !ok {
		return ServeBoard{}, errors.New("board: the transport's position became unknown during the walk")
	}
	if stopped, known := s.world.TransportStopped(guid, now); !known || !stopped {
		return ServeBoard{}, errors.New("board: the transport started moving before the character reached the deck")
	}
	ax, ay, az, _ := s.mover.Position()
	// The deck point the walk started at, placed by the transport as it is now: a transport that moved during the
	// approach is refused instead of boarding the character at the drifted point.
	if wx, wy, wz := transportWorldPoint(px, py, pz, po, [3]float32{deckX, deckY, deckZ}); objects.Distance(wx, wy, wz, ax, ay, az) > boardDeckTolerance {
		return ServeBoard{}, errors.New("board: the transport moved away from the deck point during the walk")
	}
	ox, oy, oz := transportOffsetAt(px, py, pz, po, ax, ay, az)
	if math.Abs(float64(ox)) > boardOffsetLimit || math.Abs(float64(oy)) > boardOffsetLimit || math.Abs(float64(oz)) > boardOffsetLimit {
		return ServeBoard{}, fmt.Errorf("board: the deck point is %.1f %.1f %.1f yd from the transport, over the server's %d-yard limit", ox, oy, oz, boardOffsetLimit)
	}
	// The requested facing is kept in the transport's frame. Zero (the default) faces the way the transport does;
	// the packet's world orientation is the transport's facing plus this offset (Position.cpp:34-40).
	offsetO := normalizeAngle(p.O)
	s.mover.Board(s.rideFor(objects.TransportInfo{
		GUID: guid, X: ox, Y: oy, Z: oz, O: offsetO, Seat: -1,
	}))
	// The server reads this packet's block as the boarding itself; the position it carries is the deck point.
	if err := s.mover.SendHeartbeat(); err != nil {
		s.mover.Leave()
		return ServeBoard{}, err
	}
	s.ridePending = true
	confirmed, err := s.awaitBoardConfirm(ctx, guid)
	// The window is the confirmation attempt: a later statement must not keep reporting this boarding, and a later
	// ground teleport only ends the local ride (noteSelfTransport).
	s.ridePending = false
	if err != nil {
		return ServeBoard{}, err
	}
	note := ""
	if !confirmed {
		note = "boarding unconfirmed"
		s.opts.logf("world: boarding on transport %v unconfirmed: no update naming the character stated the transport within %s", guid, s.confirmWindow())
	}
	wx, wy, wz, wo := s.mover.Position()
	return ServeBoard{
		Transport: ServeTransport{GUID: GUID(guid), X: ox, Y: oy, Z: oz, O: offsetO},
		X:         wx, Y: wy, Z: wz, O: wo, Kind: kind, Stopped: true,
		Confirmed: confirmed, Note: note,
	}, nil
}

// serveLeave steps off a stopped transport: one movement packet without the block, then an optional walk to the
// requested point. A moving transport is refused: the step would land in the water or the shaft.
func (s *session) serveLeave(ctx context.Context, p serveLeaveParams) (ServeLeave, error) {
	if s.mover == nil {
		return ServeLeave{}, errors.New("leave: no mover (the character's create block never arrived)")
	}
	ride, aboard := s.mover.OnTransport()
	if !aboard {
		return ServeLeave{}, errors.New("leave: the character is not on a transport")
	}
	if s.world == nil {
		return ServeLeave{}, errors.New("leave: no world model")
	}
	now := s.Now()
	if !p.Force {
		if stopped, known := s.world.TransportStopped(ride.GUID, now); !known || !stopped {
			if !known {
				return ServeLeave{}, errors.New("leave: the transport's position is unknown (use force to step off at the last known world position)")
			}
			return ServeLeave{}, errors.New("leave: the transport is moving (step off at a stop, or use force)")
		}
	}
	target := p.X != nil && p.Y != nil && p.Z != nil
	if !target && (p.X != nil || p.Y != nil || p.Z != nil) {
		return ServeLeave{}, errors.New("leave: x, y and z go together")
	}
	out := ServeLeave{Transport: ServeTransport{GUID: GUID(ride.GUID), X: ride.X, Y: ride.Y, Z: ride.Z, O: ride.O}}
	if err := s.mover.SendLeave(); err != nil {
		return ServeLeave{}, err
	}
	x, y, z, o := s.mover.Position()
	if target {
		if err := s.mover.MoveTo(ctx, *p.X, *p.Y, *p.Z); err != nil {
			return ServeLeave{}, err
		}
		out.Walked = true
		x, y, z, o = s.mover.Position()
	}
	out.X, out.Y, out.Z, out.O = x, y, z, o
	return out, nil
}
