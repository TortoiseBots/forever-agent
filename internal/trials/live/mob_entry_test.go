package live

// mob_entry_test.go: a trial pins the creature it fights (mobs.entry). issue
// #371's dps-rogue-low-energy ranked a melee entry that never attacked; the
// trial now names the entry the two-tank trial summons and a live run proved
// hostile, so the pick cannot drift with the role's ranking.

import (
	"context"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/trials/pyjson"
	"github.com/pjerra/forever-agent/internal/trials/scenario"
)

// pinnedMobs holds the pinned entry second: the unpinned pick is the first
// row (same window, same distance from the middle, stable order).
func pinnedMobs() MobTable {
	return MobTable{"melee": {
		{Entry: 1111, LevelMin: 40, LevelMax: 40},
		{Entry: 2320, LevelMin: 39, LevelMax: 41},
	}}
}

func TestPinnedEntryIsTheOneSummoned(t *testing.T) {
	plain := newTankHarness(t, 1, 1)
	plain.sit.Mobs = pinnedMobs()
	plain.world.entry = 1111
	if guid := plain.tank().summonOne(context.Background(), "melee"); guid == "" {
		t.Fatalf("the unpinned summon failed: %v", plain.world.lines)
	}
	if lines := strings.Join(plain.world.lines, "\n"); !strings.Contains(lines, ".npc add temp 1111") {
		t.Fatalf("unpinned summon lines = %v, want the role's first entry 1111", plain.world.lines)
	}

	h := newTankHarness(t, 1, 1)
	h.sit.Mobs = pinnedMobs()
	h.world.entry = 2320
	tr := h.tank()
	tr.entry = 2320
	if guid := tr.summonOne(context.Background(), "melee"); guid == "" {
		t.Fatalf("the pinned summon failed: %v", h.world.lines)
	}
	if lines := strings.Join(h.world.lines, "\n"); !strings.Contains(lines, ".npc add temp 2320") {
		t.Fatalf("pinned summon lines = %v, want the pinned entry 2320", h.world.lines)
	}
	if lines := strings.Join(h.world.lines, "\n"); strings.Contains(lines, ".npc add temp 1111") {
		t.Fatalf("a pinned trial summoned another entry first: %v", h.world.lines)
	}
}

func TestUnknownPinnedEntrySummonsNothing(t *testing.T) {
	h := newTankHarness(t, 1, 1)
	tr := h.tank()
	tr.entry = 424242
	if guid := tr.summonOne(context.Background(), "melee"); guid != "" {
		t.Fatalf("an entry the mob table does not hold was summoned: %s", guid)
	}
	if !tr.blocked {
		t.Fatal("an unknown pinned entry must block the repeat")
	}
	if lines := strings.Join(h.world.lines, "\n"); strings.Contains(lines, ".npc add temp") {
		t.Fatalf("nothing may be summoned for an unknown pinned entry: %v", h.world.lines)
	}
}

// The two-tank trial picks its creature by rank (level 40, melee, no
// level_delta); that first pick is the entry dps-rogue-low-energy pins, so
// the rogue fight is the creature a live bench run showed attacking the
// party. A data change that reorders the pick fails here before it drifts.
func TestTwoTankTrialFirstPickIsThePinnedEntry(t *testing.T) {
	trial, err := scenario.LoadTrial("edge/tank-warrior-two-bot-tanks.json")
	if err != nil {
		t.Fatal(err)
	}
	player, _ := pyjson.Object(trial["player"])
	sit, _ := pyjson.Object(trial["situation"])
	mobs, _ := pyjson.Object(sit["mobs"])
	level, _ := pyjson.Num(player["level"])
	lo, hi := levelWindow(int(level), mobs)
	entries := pickEntries(LoadMobs(), pyjson.Str(mobs["role"]), lo, hi)
	if len(entries) == 0 {
		t.Fatalf("no %s entry for the two-tank window %d-%d", pyjson.Str(mobs["role"]), lo, hi)
	}
	if entries[0].Entry != 2320 {
		t.Fatalf("two-tank first pick = %d, want 2320 (the entry dps-rogue-low-energy pins)", entries[0].Entry)
	}
}
