package world

// status's protocol-drift counters: the wire numbers the opcode table does not name, and the event cursor.

import (
	"context"
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/worldconn"
)

// TestServeStatusUnknownOpcodesAndLastSeq: status names the server wire numbers the opcode table does not, bounded by
// the report's own cap, and carries the newest event seq so a tail can start at "now" without a first page.
func TestServeStatusUnknownOpcodesAndLastSeq(t *testing.T) {
	s := newSession(Options{}, &Report{Counts: map[string]int{}}, context.Background())
	if st := s.serveStatus(&serveState{}); len(st.UnknownOpcodes) != 0 || st.LastSeq != 0 {
		t.Fatalf("a fresh session: %v / %d", st.UnknownOpcodes, st.LastSeq)
	}
	// A known opcode is not an unknown one; the same unnamed wire number is counted per packet.
	s.report.Counts["SMSG_UPDATE_OBJECT"] = 4
	s.countPacket(worldconn.Packet{Wire: 0x990001})
	s.countPacket(worldconn.Packet{Wire: 0x990001})
	s.EventLog().Append(Event{Kind: "chat", Text: "hi"})
	st := s.serveStatus(&serveState{})
	if len(st.UnknownOpcodes) != 1 || st.UnknownOpcodes["wire 0x990001"] != 2 {
		t.Fatalf("unknown_opcodes = %v, want the one wire number counted twice", st.UnknownOpcodes)
	}
	if st.LastSeq != 1 {
		t.Fatalf("last_seq = %d, want the one event's 1", st.LastSeq)
	}
	// The report's cap holds the map: distinct numbers past it collapse into one key, never a growing map.
	for i := range maxUnknownReportKeys * 2 {
		s.countPacket(worldconn.Packet{Wire: uint32(0x910000 + i)})
	}
	st = s.serveStatus(&serveState{})
	if len(st.UnknownOpcodes) > maxUnknownReportKeys+1 {
		t.Fatalf("unknown_opcodes grew to %d keys", len(st.UnknownOpcodes))
	}
	if st.UnknownOpcodes[otherUnknownKey] == 0 {
		t.Fatalf("the collapse key is missing: %v", st.UnknownOpcodes)
	}
}
