package events

// A debuff re-applied while it is already on is a refresh on this core: the
// aura update carries the reset duration and no `aura_applied` (the dispel
// trials' 12-01 INVALID: "no fresh aura_applied for 770 after 2 applies").
// The normaliser maps the refresh onto the same aura-on event, so a rule that
// triggers on the landing sees it.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeRefreshRows(t *testing.T, path string, rows ...map[string]any) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, row := range rows {
		if err := enc.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
}

func writeRefreshJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNormaliseMapsAnAuraRefreshToAnAuraOnEvent(t *testing.T) {
	const (
		player = "0x0000000000000001"
		mob    = "0xf130000000000001"
		base   = "2026-12-01T10:00:00.000Z"
	)
	dir := t.TempDir()
	writeRefreshRows(t, filepath.Join(dir, "samples.jsonl"),
		map[string]any{"t": int64(0), "wall": base, "unit": "player", "guid": player,
			"hp": int64(1000), "max_hp": int64(1000), "auras": []any{}, "in_combat": true,
			"mono_ms": int64(1000)},
		map[string]any{"t": int64(1), "wall": "2026-12-01T10:00:01.000Z", "unit": "player", "guid": player,
			"hp": int64(1000), "max_hp": int64(1000), "auras": []any{770}, "in_combat": true,
			"mono_ms": int64(2000)},
	)
	writeRefreshRows(t, filepath.Join(dir, "marks.jsonl"),
		map[string]any{"kind": "fight_start", "wall": base, "t": float64(0)},
	)
	writeRefreshRows(t, filepath.Join(dir, "raw-ta.jsonl"),
		map[string]any{"kind": "aura_refreshed", "seq": int64(1), "mono_ms": int64(1500),
			"time": "2026-12-01T10:00:00.500Z", "source": "mob", "source_guid": mob,
			"target": "player", "target_guid": player, "spell_id": int64(770)},
	)
	writeRefreshJSON(t, filepath.Join(dir, "setup.json"), map[string]any{
		"guids": map[string]any{"player": player, "bot": "", "mobs": []any{mob}},
	})
	rows, err := Normalise(dir, map[string]any{})
	if err != nil {
		t.Fatalf("normalise: %v", err)
	}
	found := false
	for _, row := range rows {
		if row["kind"] != "aura_on" {
			continue
		}
		if int64(numOr0(row["spell_id"])) != 770 {
			continue
		}
		found = true
	}
	if !found {
		t.Fatalf("the refresh was not normalised to an aura_on row: %v", rows)
	}
}

// numOr0 reads a numeric row field for the test's comparison.
func numOr0(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	case int:
		return float64(n)
	}
	return 0
}
