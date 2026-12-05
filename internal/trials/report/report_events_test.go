package report

// report_events_test.go: a repeat whose `events` pages never decoded says so on
// the card's data-quality line, with the decoder's own text (issue #371: the
// bench lost every event page and the card still read "events ok").

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCardShowsDecodeFailing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "RUN.json"), []byte(`{"label":"x","server":"s"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rep := filepath.Join(dir, "t", "rep1")
	if err := os.MkdirAll(rep, 0o755); err != nil {
		t.Fatal(err)
	}
	setup := `{"ok":true,"checks":[],"events_decode":"json: cannot unmarshal bool into Go struct field EventsPage.dropped of type int"}`
	if err := os.WriteFile(filepath.Join(rep, "setup.json"), []byte(setup), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rep, "verdicts.json"), []byte(`{"trial":"t","rep":"rep1","rules":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	runTrials := []map[string]any{{"trial": "t", "verdicts": []any{}}}
	if _, err := WriteCard(dir, runTrials); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "card.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	want := "events: decode failing (json: cannot unmarshal bool into Go struct field EventsPage.dropped of type int)"
	if !strings.Contains(text, want) {
		t.Fatalf("card does not carry %q:\n%s", want, text)
	}
	if strings.Contains(text, "events ok") {
		t.Fatalf("a broken event log read as ok:\n%s", text)
	}
}

// A repeat with no decode failure and no events file keeps the old word.
func TestCardWithoutEventsFileStillSaysMissing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "RUN.json"), []byte(`{"label":"x","server":"s"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rep := filepath.Join(dir, "t", "rep1")
	if err := os.MkdirAll(rep, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rep, "setup.json"), []byte(`{"ok":true,"checks":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteCard(dir, []map[string]any{{"trial": "t", "verdicts": []any{}}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "card.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "events missing") {
		t.Fatalf("card without events.jsonl:\n%s", string(data))
	}
}
