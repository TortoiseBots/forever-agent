package world

// The cinematic a camera game object's use answers with. The core's camera branch sends SMSG_TRIGGER_CINEMATIC and
// returns without touching the object (GameObject.cpp:3023-3042), so the packet is the whole answer and the object
// update game object rows usually read never comes. The client cannot play a cinematic, so the row records it and
// the use reports it; the packet names no object, which is why the use counts it only for a camera object.

import (
	"fmt"

	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/forever/worldconn"
)

// cinematicPacket is SMSG_TRIGGER_CINEMATIC: the cinematic id, then the conversation GUID
// (MiscPackets.cpp:187-193). This core never sets the conversation, so the GUID is usually empty.
type cinematicPacket struct {
	ID           uint32
	Conversation wire.GUID
}

// parseCinematic reads SMSG_TRIGGER_CINEMATIC.
func parseCinematic(payload []byte) (cinematicPacket, error) {
	b := wire.NewReader(payload)
	var c cinematicPacket
	c.ID = b.ReadU32()
	c.Conversation = wire.ReadPackedGUID(b)
	if err := b.Err(); err != nil {
		return cinematicPacket{}, fmt.Errorf("cinematic: %w", err)
	}
	if b.Remaining() != 0 {
		return cinematicPacket{}, fmt.Errorf("cinematic: %d byte(s) left after the packet", b.Remaining())
	}
	return c, nil
}

// handleCinematic appends the cinematic event. A layout this client cannot read is counted and logged like a combat
// packet's: it does not end the session, and the use that asked for it still answers from what else arrived.
func (s *session) handleCinematic(p worldconn.Packet) error {
	c, err := parseCinematic(p.Payload)
	if err != nil {
		s.noteParseError(p, err)
		return nil
	}
	data := map[string]any{"cinematic_id": c.ID}
	if !c.Conversation.IsZero() {
		data["conversation"] = eventGUID(c.Conversation)
	}
	s.event(Event{Kind: events.KindCinematic, Data: data})
	return nil
}
