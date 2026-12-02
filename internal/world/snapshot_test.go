package world

import (
	"encoding/json"
	"testing"
)

func TestGameObjectJSONOmitsUnknownTransportPosition(t *testing.T) {
	boat := GameObject{Entry: 20808, TransportKind: "map_transport", PositionSource: "unknown",
		Distance: -1, Distance2D: -1, State: "active"}
	b, err := json.Marshal(boat)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"x", "y", "z"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("a boat with an unknown position still reports %q: %s", key, b)
		}
	}
	// The rest of the row stays: only the position is unknown.
	for _, key := range []string{"entry", "transport_kind", "position_source", "distance"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("the row lost %q as well: %s", key, b)
		}
	}

	// A known position keeps x/y/z, zeros included: an elevator at (0,0,0) is a real place.
	lift := GameObject{Entry: 9001, TransportKind: "elevator", PositionSource: "stationary"}
	b, err = json.Marshal(lift)
	if err != nil {
		t.Fatal(err)
	}
	fields = nil
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"x", "y", "z"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("a known position lost %q: %s", key, b)
		}
	}
}
