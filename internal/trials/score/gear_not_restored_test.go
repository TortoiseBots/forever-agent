package score

// gear_not_restored_test.go: a teardown that could not put a character's own
// gear back is scoring input. The runner writes gear-not-restored.json beside
// the repeats, and every score of that trial (the runner's own, the sweep's
// card pass, a later offline rescore) reads it and keeps the trial INVALID —
// a fight cannot stand as evidence for a trial that left the hire on the wrong
// gear.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

func writeScoredRep(t *testing.T, dir string) {
	t.Helper()
	rep := filepath.Join(dir, "rep1")
	if err := os.Mkdir(rep, 0o755); err != nil {
		t.Fatal(err)
	}
	// A pre-scored repeat: the trial is read as the runner left it.
	doc := `{"trial":"t","rep":"rep1","rules":[{"id":"R","verdict":"PASS","k":1,"n":1,"value":1}]}`
	if err := os.WriteFile(filepath.Join(rep, "verdicts.json"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gearTrial() map[string]any {
	return map[string]any{
		"id": "t",
		"rules": []any{map[string]any{
			"id": "R", "desc": "a rule", "source": "test", "pass_if": ">= 1", "expect_today": "PASS",
			"check": map[string]any{"metric": "count"},
		}},
	}
}

// The gear failure keeps the trial INVALID through a rescore that has no
// teardown result of its own (the sweep's card pass), and names the slot and
// instance in both the trial and its rule rows.
func TestGearNotRestoredKeepsTheTrialInvalidOnARescore(t *testing.T) {
	dir := t.TempDir()
	writeScoredRep(t, dir)
	reason := "Bnpal: slot 15: instance 00000000000000f0 is not worn (gear shows empty)"
	if err := os.WriteFile(filepath.Join(dir, GearNotRestoredFile),
		[]byte(`{"reason":"`+reason+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := ScoreTrialE(dir, gearTrial())
	if err != nil {
		t.Fatal(err)
	}
	if got := pyjson.Str(doc["verdict"]); got != "INVALID" {
		t.Fatalf("the trial verdict must be INVALID, got %q (%v)", got, doc)
	}
	if got := pyjson.Str(doc["verdict_reason"]); got != reason {
		t.Fatalf("the trial reason must be the gear failure, got %q", got)
	}
	rows, _ := pyjson.List(doc["verdicts"])
	if len(rows) != 1 {
		t.Fatalf("want one rule row, got %v", rows)
	}
	row, _ := pyjson.Object(rows[0])
	if pyjson.Str(row["verdict"]) != "INVALID" || pyjson.Str(row["reason"]) != reason {
		t.Fatalf("the rule row must be INVALID with the gear reason: %v", row)
	}
	// The same result is on disk: a card read or a later process sees it.
	stored, err := pyjson.UnmarshalFile(filepath.Join(dir, "trial.json"))
	if err != nil {
		t.Fatal(err)
	}
	obj, _ := pyjson.Object(stored)
	if pyjson.Str(obj["verdict"]) != "INVALID" {
		t.Fatalf("trial.json does not carry the INVALID verdict: %v", obj)
	}
}

// A trial with no gear note is scored exactly as before: no verdict fields
// are added by this path.
func TestNoGearNoteLeavesTheScoredTrialAlone(t *testing.T) {
	dir := t.TempDir()
	writeScoredRep(t, dir)
	doc, err := ScoreTrialE(dir, gearTrial())
	if err != nil {
		t.Fatal(err)
	}
	if _, found := doc["verdict"]; found {
		t.Fatalf("a clean trial carries a gear verdict: %v", doc)
	}
}

// The gear record fails closed: a file that exists but cannot be read, or
// names no reason, is still a failure the score carries. Only an absent file
// is "no gear failure", so a record damaged by an artifact copy or an offline
// rescore cannot turn INVALID into PASS.
func TestGearNotRestoredFailsClosedOnADamagedRecord(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"not json", "{not json", "unreadable"},
		{"no reason", `{}`, "names no reason"},
		{"blank reason", `{"reason":"  "}`, "names no reason"},
		{"null reason", `{"reason":null}`, "names no reason"},
		{"numeric reason", `{"reason":5}`, "names no reason"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeScoredRep(t, dir)
			if err := os.WriteFile(filepath.Join(dir, GearNotRestoredFile), []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			doc, err := ScoreTrialE(dir, gearTrial())
			if err != nil {
				t.Fatal(err)
			}
			if got := pyjson.Str(doc["verdict"]); got != "INVALID" {
				t.Fatalf("a damaged gear record must keep the trial INVALID, got %q (%v)", got, doc)
			}
			if got := pyjson.Str(doc["verdict_reason"]); !strings.Contains(got, tc.want) {
				t.Fatalf("the reason must say %q, got %q", tc.want, got)
			}
		})
	}
}

// An attempt killed before its teardown writes the pending marker instead of
// the gear verdict: a later score (the sweep's card pass, an offline rescore)
// reads it and keeps the trial INVALID, never PASS on evidence whose gear was
// never proved back.
func TestInterruptedGearCheckKeepsTheTrialInvalid(t *testing.T) {
	dir := t.TempDir()
	writeScoredRep(t, dir)
	if err := os.WriteFile(filepath.Join(dir, GearCheckPendingFile),
		[]byte(`{"started":"2026-12-02T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := ScoreTrialE(dir, gearTrial())
	if err != nil {
		t.Fatal(err)
	}
	if got := pyjson.Str(doc["verdict"]); got != "INVALID" {
		t.Fatalf("an interrupted gear check must keep the trial INVALID, got %q (%v)", got, doc)
	}
	reason := pyjson.Str(doc["verdict_reason"])
	if !strings.Contains(reason, "gear check did not finish") {
		t.Fatalf("the reason must name the unfinished gear check, got %q", reason)
	}
	rows, _ := pyjson.List(doc["verdicts"])
	if len(rows) != 1 {
		t.Fatalf("want one rule row, got %v", rows)
	}
	row, _ := pyjson.Object(rows[0])
	if pyjson.Str(row["verdict"]) != "INVALID" || !strings.Contains(pyjson.Str(row["reason"]), "gear check did not finish") {
		t.Fatalf("the rule row must be INVALID with the pending reason: %v", row)
	}
}
