package score

// score_events_test.go: issue #371. The bench's `events` pages stopped
// decoding (the serve sends `dropped` as an int, the client read a bool), so
// every trial's event log was empty and every cast/damage rule scored 0 and
// FAILed while the samples showed a fight. The scorer must say the recording
// cannot judge those rules (INCONCLUSIVE), never read the lost pipe as a FAIL.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

// eventScoreRep writes one repeat dir with setup.json, marks, samples and
// events; events may be nil (an empty events.jsonl).
func eventScoreRep(t *testing.T, setup map[string]any, marks, samples, events []map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	rep := filepath.Join(dir, "rep1")
	if err := os.Mkdir(rep, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSONL := func(name string, lines []map[string]any) {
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
	writeJSONL("marks.jsonl", marks)
	writeJSONL("samples.jsonl", samples)
	writeJSONL("events.jsonl", events)
	return rep
}

// eventTrial is one event rule (a bot's damage) and one samples rule (the
// player's stance uptime), both passing on a working recording.
func eventTrial() map[string]any {
	return map[string]any{
		"id": "events-empty", "min_valid_s": float64(0),
		"rules": []any{
			map[string]any{"id": "BOT-DAMAGE", "pass_if": ">= 1",
				"check": map[string]any{"metric": "count",
					"where": map[string]any{"kind": "damage", "src": "$bot", "dst": "$mob"}}},
			map[string]any{"id": "PLAYER-STANCE", "pass_if": ">= 0.9",
				"check": map[string]any{"metric": "uptime", "unit": "$player",
					"aura": []any{int64(71)}, "phase": "in_combat"}},
		},
	}
}

func eventMarks() []map[string]any {
	return []map[string]any{{"kind": "fight_start", "t": 0.0}, {"kind": "fight_end", "t": 60.0}}
}

// eventSamples has the player in combat with the stance up for the whole
// fight: combat the empty event log contradicts.
func eventSamples() []map[string]any {
	rows := []map[string]any{}
	for _, at := range []float64{1, 20, 40, 59} {
		rows = append(rows, map[string]any{"t": at, "unit": "player", "guid": "0x0000000000000001",
			"hp": 1000, "in_combat": true, "auras": []any{int64(71)}})
	}
	return rows
}

func TestEmptyEventLogWithCombatScoresEventsInconclusive(t *testing.T) {
	rep := eventScoreRep(t, nil, eventMarks(), eventSamples(), nil)
	out, err := ScoreRepE(rep, eventTrial(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := ruleVerdicts(t, out)
	dmg := got["BOT-DAMAGE"]
	if v := pyjson.Str(dmg["verdict"]); v != "INCONCLUSIVE" {
		t.Fatalf("event rule on an empty log beside combat: %s (%v), want INCONCLUSIVE", v, dmg)
	}
	if !strings.Contains(pyjson.Str(dmg["reason"]), "empty event log") {
		t.Fatalf("reason = %q, want the empty event log named", pyjson.Str(dmg["reason"]))
	}
	if v := pyjson.Str(got["PLAYER-STANCE"]["verdict"]); v != "PASS" {
		t.Fatalf("a samples rule is still judged: %s (%v)", v, got["PLAYER-STANCE"])
	}
}

// No combat in the samples: the empty log is the truth (nothing happened), so
// the event rule still FAILs on 0. The guard must not excuse a quiet staging.
func TestEmptyEventLogWithoutCombatStillFails(t *testing.T) {
	quiet := []map[string]any{{"t": 20.0, "unit": "player", "guid": "0x0000000000000001",
		"hp": 1000, "in_combat": false}}
	rep := eventScoreRep(t, nil, eventMarks(), quiet, nil)
	out, err := ScoreRepE(rep, eventTrial(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if v := pyjson.Str(ruleVerdicts(t, out)["BOT-DAMAGE"]["verdict"]); v != "FAIL" {
		t.Fatalf("quiet staging, empty log: %s, want FAIL", v)
	}
}

// A health-only move is combat too: the raise never sets in_combat.
func TestEmptyEventLogWithHPChangeScoresInconclusive(t *testing.T) {
	samples := []map[string]any{
		{"t": 1.0, "unit": "player", "guid": "0x0000000000000001", "hp": 1000, "in_combat": false},
		{"t": 20.0, "unit": "player", "guid": "0x0000000000000001", "hp": 640, "in_combat": false},
	}
	rep := eventScoreRep(t, nil, eventMarks(), samples, nil)
	out, err := ScoreRepE(rep, eventTrial(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := ruleVerdicts(t, out)["BOT-DAMAGE"]
	if v := pyjson.Str(got["verdict"]); v != "INCONCLUSIVE" || !strings.Contains(pyjson.Str(got["reason"]), "empty event log") {
		t.Fatalf("hp change beside an empty log: %s (%v), want INCONCLUSIVE", pyjson.Str(got["verdict"]), got)
	}
}

// The collector's own decode-failure text makes every rule that reads events
// unjudgeable: those are INCONCLUSIVE with the bench's reason, and the report
// line carries "events: decode failing". A rule that reads only samples is
// still scored from them (issue #371 review: the flag must not swallow it).
func TestDecodeFailureScoresOnlyEventRulesInconclusive(t *testing.T) {
	setup := map[string]any{"events_decode": "json: cannot unmarshal bool into Go struct field EventsPage.dropped of type int"}
	rep := eventScoreRep(t, setup, eventMarks(), eventSamples(), nil)
	out, err := ScoreRepE(rep, eventTrial(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := ruleVerdicts(t, out)
	row := got["BOT-DAMAGE"]
	if v := pyjson.Str(row["verdict"]); v != "INCONCLUSIVE" {
		t.Fatalf("event rule under a decode failure: %s, want INCONCLUSIVE", v)
	}
	if reason := pyjson.Str(row["reason"]); !strings.Contains(reason, "events: decode failing") ||
		!strings.Contains(reason, "unmarshal bool") {
		t.Fatalf("reason = %q, want the decode failure and its text", reason)
	}
	if v := pyjson.Str(got["PLAYER-STANCE"]["verdict"]); v != "PASS" {
		t.Fatalf("a samples rule is still judged: %s (%v)", v, got["PLAYER-STANCE"])
	}
}

// The summon window opens the fight before the pull's mark, and a first-match
// value counts from that opening: a Bloodrage cast 2 s after the summon is 2,
// not -6 (which the old fight_start window did not even hold).
func TestWindowFromSummonScoresTheOpeningCast(t *testing.T) {
	bot := "0x000000000000000c"
	marks := []map[string]any{
		{"kind": "summon", "t": -8.0},
		{"kind": "fight_start", "t": 0.0},
		{"kind": "fight_end", "t": 180.0},
	}
	events := []map[string]any{{"kind": "cast", "t": -6.0,
		"src_guid": bot, "dst_guid": bot, "spell_id": 2687, "spell": "Bloodrage"}}
	trial := map[string]any{
		"id": "summon-window", "min_valid_s": float64(0),
		"window": map[string]any{"from": "summon"},
		"rules": []any{map[string]any{"id": "OPEN", "pass_if": "<= 10",
			"check": map[string]any{"metric": "first",
				"where": map[string]any{"kind": "cast", "src": "$bot", "spell_id": 2687}}}},
	}
	rep := eventScoreRep(t, nil, marks, eventSamples(), events)
	out, err := ScoreRepE(rep, trial, nil)
	if err != nil {
		t.Fatal(err)
	}
	row := ruleVerdicts(t, out)["OPEN"]
	if v := pyjson.Str(row["verdict"]); v != "PASS" {
		t.Fatalf("opening cast in the summon window: %s (%v), want PASS", v, row)
	}
	if value, _ := pyjson.Float(row["value"]); value != 2 {
		t.Fatalf("value = %v, want 2 s after the summon", row["value"])
	}

	// The same recording scored from fight_start drops the pre-pull cast.
	delete(trial, "window")
	rep = eventScoreRep(t, nil, marks, eventSamples(), events)
	out, err = ScoreRepE(rep, trial, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v := pyjson.Str(ruleVerdicts(t, out)["OPEN"]["verdict"]); v != "FAIL" {
		t.Fatalf("cast before fight_start outside the window: %s, want FAIL", v)
	}
}
