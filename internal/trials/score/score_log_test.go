package score

// score_log_test.go: a recording made without the core's GM combat-log watch
// holds only the session's in-range rows. A rule that reads another unit's
// casts or auras cannot be judged from it, and scoring it called a working
// hire idle: the 2026-11-29 sweep's priest-holy-low-mana-innervate-ally scored
// "PRI-LOWMANA-ACTED FAIL" ("the hire never acted") while the `.gm combatlog`
// command was refused by the core, so nothing the hire did was recorded.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/trials/pyjson"
	"github.com/pjerra/forever-agent/internal/trials/rules"
)

func logIncompleteRep(t *testing.T, setup map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	rep := filepath.Join(dir, "rep1")
	if err := os.Mkdir(rep, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name string, lines []map[string]any) {
		t.Helper()
		var b strings.Builder
		for _, ln := range lines {
			raw, err := json.Marshal(ln)
			if err != nil {
				t.Fatal(err)
			}
			b.Write(raw)
			b.WriteByte('\n')
		}
		if err := os.WriteFile(filepath.Join(rep, name), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	doc := map[string]any{"ok": true, "invalid_reason": "",
		"guids": map[string]any{"player": "0x0000000000000001", "bot": "0x000000000000000c"}}
	for k, v := range setup {
		doc[k] = v
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rep, "setup.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	write("marks.jsonl", []map[string]any{
		{"kind": "fight_start", "t": 0.0},
		{"kind": "fight_end", "t": 60.0},
	})
	write("samples.jsonl", []map[string]any{{"t": 30.0}})
	write("events.jsonl", []map[string]any{
		{"kind": "cast", "t": 10.0, "src_guid": "0x000000000000000c", "dst_guid": "0x000000000000000c", "spell_id": 2060},
		{"kind": "cast", "t": 11.0, "src_guid": "0x0000000000000001", "dst_guid": "0x0000000000000001", "spell_id": 78},
	})
	return rep
}

func logTrial() map[string]any {
	return map[string]any{
		"id": "log-incomplete", "min_valid_s": float64(0),
		"rules": []any{
			map[string]any{"id": "HIRE-CAST", "pass_if": ">= 1",
				"check": map[string]any{"metric": "count",
					"where": map[string]any{"kind": "cast", "src": "$bot"}}},
			map[string]any{"id": "PLAYER-CAST", "pass_if": ">= 1",
				"check": map[string]any{"metric": "count",
					"where": map[string]any{"kind": "cast", "src": "$player"}}},
		},
	}
}

func ruleVerdicts(t *testing.T, out map[string]any) map[string]map[string]any {
	t.Helper()
	res := map[string]map[string]any{}
	list, _ := pyjson.List(out["rules"])
	for _, raw := range list {
		row, _ := pyjson.Object(raw)
		res[pyjson.Str(row["id"])] = row
	}
	return res
}

func TestLogIncompleteInvalidatesOnlyTheUnobservedRules(t *testing.T) {
	rep := logIncompleteRep(t, map[string]any{"log_incomplete": "gm_combatlog: unsupported-core: the core has no .gm combatlog"})
	out, err := ScoreRepE(rep, logTrial(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := ruleVerdicts(t, out)
	hire := got["HIRE-CAST"]
	if pyjson.Str(hire["verdict"]) != "INVALID" || !strings.Contains(pyjson.Str(hire["invalid_reason"]), "combat-log watch did not start") {
		t.Fatalf("a hire rule must be INVALID when the log is in range only: %v", hire)
	}
	player := got["PLAYER-CAST"]
	if pyjson.Str(player["verdict"]) != "PASS" {
		t.Fatalf("a rule that reads the session's own player stays scoreable: %v", player)
	}
}

// The same recording with the watch running is scored as before: the hire's
// cast is seen and the rule passes.
func TestLogCompleteScoresTheHireRule(t *testing.T) {
	rep := logIncompleteRep(t, map[string]any{})
	out, err := ScoreRepE(rep, logTrial(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := ruleVerdicts(t, out)
	if pyjson.Str(got["HIRE-CAST"]["verdict"]) != "PASS" {
		t.Fatalf("with a complete log the hire rule is scored: %v", got["HIRE-CAST"])
	}
}

func TestRuleNeedsWatch(t *testing.T) {
	row := func(check map[string]any) rules.Row { return rules.Row{"check": check} }
	cases := []struct {
		name string
		rule rules.Row
		want bool
	}{
		{"hire cast", row(map[string]any{"where": map[string]any{"kind": "cast", "src": "$bot"}}), true},
		{"extra aura", row(map[string]any{"where": map[string]any{"kind": "aura_on", "src": "$extra1"}}), true},
		{"player cast", row(map[string]any{"where": map[string]any{"kind": "cast", "src": "$player"}}), false},
		{"hire hp sample", row(map[string]any{"where": map[string]any{"kind": "aura_on", "unit": "$bot", "hp_lt": 50}}), true},
		{"save metric", row(map[string]any{"where": map[string]any{"kind": "aura_on", "unit": "$bot"}}), true},
		{"no roles", row(map[string]any{"where": map[string]any{"kind": "cast"}}), false},
	}
	for _, c := range cases {
		if got := ruleNeedsWatch(c.rule); got != c.want {
			t.Errorf("%s: ruleNeedsWatch = %v, want %v", c.name, got, c.want)
		}
	}
}
