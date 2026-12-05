package events

// window_test.go: FightWindowFrom opens the scored fight at another mark so a
// trial can score from its mob's summon, seconds before the pull's fight_start
// mark (edge/tank-warrior-zero-rage-opening: the warrior's Bloodrage lands at
// the summon, outside the old window).

import "testing"

func TestFightWindowFromSummon(t *testing.T) {
	marks := []Row{
		{"kind": "setup_ok", "wall": "2026-12-06T09:59:50Z", "t": -10.0},
		{"kind": "summon", "wall": "2026-12-06T09:59:52Z", "t": -8.0},
		{"kind": "fight_start", "wall": "2026-12-06T10:00:00Z", "t": 0.0},
		{"kind": "fight_end", "wall": "2026-12-06T10:03:00Z", "t": 180.0},
	}
	samples := []Row{{"t": 180.0, "in_combat": true}}

	lo, hi, missing, ok := FightWindow(marks, samples)
	if !ok || missing || lo != 0 || hi != 180 {
		t.Fatalf("default window = %v..%v (missing %v, ok %v), want 0..180", lo, hi, missing, ok)
	}

	lo, hi, missing, ok = FightWindowFrom(marks, samples, "summon")
	if !ok || missing {
		t.Fatalf("summon window not found: missing %v ok %v", missing, ok)
	}
	if lo != -8 || hi != 180 {
		t.Fatalf("summon window = %v..%v, want -8..180", lo, hi)
	}
}

// A recording without the asked-for mark keeps the fight_start window: the
// reading never falls back to an empty span.
func TestFightWindowFromMissingMarkKeepsFightStart(t *testing.T) {
	marks := []Row{
		{"kind": "fight_start", "wall": "2026-12-06T10:00:00Z", "t": 0.0},
		{"kind": "fight_end", "wall": "2026-12-06T10:01:00Z", "t": 60.0},
	}
	lo, hi, _, ok := FightWindowFrom(marks, nil, "summon")
	if !ok || lo != 0 || hi != 60 {
		t.Fatalf("window = %v..%v (ok %v), want 0..60", lo, hi, ok)
	}
}
