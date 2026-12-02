package objects

// The mover's transport state: the transport block every movement packet carries while the character stands on a
// lift, the tram or a ship, and the world position derived from the transport's placed pose. The server reads the
// block as the boarding (MovementHandler.cpp:511-554): a packet with it adds the mover as a passenger, a later packet
// without it removes it, and the world position it carries must be the transport's position plus the offset rotated
// by the transport's orientation (Position.cpp:34-40). Riding still needs no packets; the position is recomputed from
// the placed transport whenever a packet or a read needs it, so the character does not drift.

import (
	"errors"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// Ride is the transport a mover stands on: its GUID, the mover's offset in the transport's frame
// (MovementInfo::TransportInfo) and the placed pose the offset is added to. Pose is what the world model knows: it
// returns false while the transport cannot be placed (an unplaced boat, another map, no animation data), and the
// mover then keeps its last world position instead of inventing one.
type Ride struct {
	GUID       wire.GUID
	X, Y, Z, O float32
	Seat       int8
	Pose       func(at time.Time) (x, y, z, o float32, ok bool)
}

// ErrOnTransport refuses ordinary movement while the character stands on a transport: a walk would carry packets
// whose world position the transport block overrides every time, so the leg could never progress. Leave the
// transport first (the daemon's leave method does that).
var ErrOnTransport = errors.New("objects: the character is on a transport")

// ErrNotOnTransport refuses a leave while the mover stands on the ground.
var ErrNotOnTransport = errors.New("objects: the character is not on a transport")

// errTransportUnknown refuses a movement whose deck position the world cannot place (an unplaced boat, a path leg on
// another map): the packet's world position would otherwise be the last one the server sent, not the deck.
var errTransportUnknown = errors.New("objects: the transport's position is unknown")

// Board places the mover on a transport. The caller sends the boarding packet afterwards (SendHeartbeat); the mover
// sets its world position from the transport's placed pose at once, so later packets and reads describe the deck.
func (m *Mover) Board(r Ride) {
	m.ride = &r
	if m.Sender != nil {
		m.Follow(m.Sender.Now())
	}
}

// Leave clears the transport state without sending anything. SendLeave is the packet the server reads as stepping
// off; Board with no packet would leave the server believing the character is still aboard.
func (m *Mover) Leave() { m.ride = nil }

// OnTransport returns the transport the mover stands on. The returned Ride is a copy: changing it does not change
// the mover (a deck walk would update it through Board again).
func (m *Mover) OnTransport() (Ride, bool) {
	if m.ride == nil {
		return Ride{}, false
	}
	return *m.ride, true
}

// Follow recomputes the mover's world position and facing from the transport's placed pose at at. It reports
// whether the mover stands on a transport whose pose the world knows.
func (m *Mover) Follow(at time.Time) bool {
	r := m.ride
	if r == nil || r.Pose == nil {
		return false
	}
	x, y, z, o, ok := r.Pose(at)
	if !ok {
		return false
	}
	m.X, m.Y, m.Z = rotateOffset(x, y, z, o, [3]float32{r.X, r.Y, r.Z})
	// The server relocates a passenger with the transport's orientation plus the offset's own (Position.cpp:34-40),
	// so the character turns with the ship.
	m.O = normalizeOrientation(o + r.O)
	return true
}

// SendHeartbeat sends one movement packet at the mover's current position. While the mover is aboard the packet is
// the boarding packet: it carries the transport block and the world position the transport's placed pose gives the
// offset at the packet's time.
func (m *Mover) SendHeartbeat() error {
	return m.send(wire.CMSGMoveHeartbeat, m.base())
}

// SendLeave sends one movement packet without the transport block and clears the ride: the server reads the empty
// block as stepping off (Transport::RemovePassenger). The packet carries the transport's placed position plus the
// offset at now, so the character steps off where it actually stood. A failed send keeps the ride, because the server
// never saw the step off.
func (m *Mover) SendLeave() error {
	if m.ride == nil {
		return ErrNotOnTransport
	}
	if m.Sender != nil {
		m.Follow(m.Sender.Now())
	}
	ride := *m.ride
	m.ride = nil
	if err := m.send(wire.CMSGMoveHeartbeat, m.base()); err != nil {
		m.ride = &ride
		return err
	}
	return nil
}

// rideError is the guard every walking movement checks: a walk or a stop while the character stands on a transport,
// or while its pose is unknown, would send a position no leg can advance from. A facing turn is not refused: it
// carries the new orientation in the transport block (Mover.Face).
func (m *Mover) rideError() error {
	if m.ride == nil {
		return nil
	}
	if m.Sender == nil || !m.Follow(m.Sender.Now()) {
		return errTransportUnknown
	}
	return ErrOnTransport
}
