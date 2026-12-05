package live

// party_fought_test.go: issue #371's dps-rogue-low-energy staged a summon that
// sat "in combat" with no target while the whole party stayed out of combat
// for 180 s. The repeat proved no fight, so it must be INVALID, not a scored
// FAIL of the bot's damage rules.

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The check is opt-in (issue #371 review): only a trial that sets
// require_party_fought gets the row; an ordinary tank_damage trial keeps its
// old scoring, where the party may legitimately stand out of one fight.
func TestPartyFoughtRunsOnlyWhenTheTrialAsksForIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		flag any
		set  bool
		want bool
	}{
		{"absent", nil, false, false},
		{"false", false, true, false},
		{"true", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTankHarness(t, 1, 1)
			if tc.set {
				h.rep.Trial["require_party_fought"] = tc.flag
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			h.rep.Collect.Start(ctx)
			out, err := h.sit.Run(ctx, h.rep)
			h.rep.Collect.Stop()
			if err != nil || strOf(out["ended"]) != "duration" {
				t.Fatalf("run %v %v", out, err)
			}
			if got := hasExtraCheck(h.rep.ExtraChecks, "party_fought"); got != tc.want {
				t.Fatalf("party_fought row present = %v, want %v (checks %v)", got, tc.want, h.rep.ExtraChecks)
			}
		})
	}
}

func TestPartyFought(t *testing.T) {
	guids := Guids{Player: "0x0000000000000001", Bot: "0x0000000000000002"}
	summons := []string{"0xf13000000000abcd"}

	// A summon in combat with nobody on the party side (a 2026-12-06 run).
	quiet := []map[string]any{
		{"wall": "2026-12-06T10:00:00Z", "unit": "mob:0xf13000000000abcd", "guid": "0xf13000000000abcd",
			"in_combat": true, "target": ""},
		{"wall": "2026-12-06T10:00:00Z", "unit": "player", "guid": "0x0000000000000001",
			"in_combat": false, "target": ""},
		{"wall": "2026-12-06T10:00:00Z", "unit": "bot", "guid": "0x0000000000000002",
			"in_combat": false, "target": ""},
	}
	fought, why := partyFought(quiet, summons, guids)
	if fought {
		t.Fatalf("mob alone in combat read as a party fight: %s", why)
	}
	if !strings.Contains(why, "never entered combat with a party member") {
		t.Fatalf("evidence = %q, want the missing fight named", why)
	}

	// Both sides in combat in one tick: the fight reached the party.
	together := append(append([]map[string]any{}, quiet...),
		map[string]any{"wall": "2026-12-06T10:00:01Z", "unit": "mob:0xf13000000000abcd", "guid": "0xf13000000000abcd",
			"in_combat": true, "target": ""},
		map[string]any{"wall": "2026-12-06T10:00:01Z", "unit": "player", "guid": "0x0000000000000001",
			"in_combat": true, "target": ""},
	)
	if fought, why := partyFought(together, summons, guids); !fought {
		t.Fatalf("party and mob in combat in one tick read as no fight: %s", why)
	}

	// A target link alone proves it even when the combat flag lags a tick.
	linked := append(append([]map[string]any{}, quiet...),
		map[string]any{"wall": "2026-12-06T10:00:02Z", "unit": "bot", "guid": "0x0000000000000002",
			"in_combat": false, "target": "0xf13000000000abcd"},
	)
	if fought, why := partyFought(linked, summons, guids); !fought {
		t.Fatalf("party member targeting the summon read as no fight: %s", why)
	}
}
