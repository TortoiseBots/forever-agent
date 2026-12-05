package live

// client_events_test.go: the `events` page is decoded the way the agent
// writes it. The serve's answer carries `dropped` as a COUNT
// (world.ServeEventsPage: `Dropped int`); the bench client decoded it as a
// bool, so every page failed to decode and every trial's events.jsonl stayed
// empty (issue #371). The fake serve now sends the same int, and this test
// pins the page shape against a recorded row.

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

// recordedEventsPage is one page in the serve's own shape: a `cast_start` row
// as the core's combat log wrote it (time and mono clock, named source and
// target), plus the ring's bounds. `dropped` is a count, as the agent sends it.
const recordedEventsPage = `{
  "events": [
    {"seq": 41, "kind": "cast_start",
     "time": "2026-11-08T04:41:27.841138379+01:00", "mono_ms": 1287541,
     "source": {"name": "Garet", "guid": "0x0000000000000659"},
     "target": {"name": "Audred", "guid": "0x0000000000000658"},
     "spell_id": 19852, "amount": 0, "spell_name": "Blessing of Wisdom"}
  ],
  "next": 42, "oldest": 41, "dropped": 0, "more": false
}`

func eventsPageOf(t *testing.T) map[string]any {
	t.Helper()
	doc, err := pyjson.Unmarshal([]byte(recordedEventsPage))
	if err != nil {
		t.Fatalf("the recorded page: %v", err)
	}
	obj, ok := pyjson.Object(doc)
	if !ok {
		t.Fatalf("the recorded page is not an object")
	}
	return obj
}

func TestEventsDecodesTheAgentPage(t *testing.T) {
	fake := newFakeServe(t)
	fake.script["events"] = []any{eventsPageOf(t)}
	client := NewClient(fake.rpc())
	page, err := client.Events(context.Background(), 0, 1000, 0)
	if err != nil {
		t.Fatalf("events page: %v", err)
	}
	if page.Dropped != 0 || page.Next != 42 || page.Oldest != 41 || len(page.Events) != 1 {
		t.Fatalf("page = dropped %d next %d oldest %d rows %d, want 0/42/41/1",
			page.Dropped, page.Next, page.Oldest, len(page.Events))
	}
	if kind := page.Events[0]["kind"]; kind != "cast_start" {
		t.Fatalf("row kind = %v, want cast_start", kind)
	}
}

// TestEventsDroppedCountDecodes: a page whose ring dropped rows decodes the
// count (not a bool), so the pump's events_dropped mark carries the number.
func TestEventsDroppedCountDecodes(t *testing.T) {
	fake := newFakeServe(t)
	page := eventsPageOf(t)
	page["dropped"] = 7
	fake.script["events"] = []any{page}
	got, err := NewClient(fake.rpc()).Events(context.Background(), 0, 1000, 0)
	if err != nil {
		t.Fatalf("events page: %v", err)
	}
	if got.Dropped != 7 {
		t.Fatalf("dropped = %d, want 7", got.Dropped)
	}
}

// TestPumpCountsDecodeFailures: a page the client cannot decode is counted,
// marked ONCE with its text after three in a row, and the collector reports
// the run so the repeat can say so instead of scoring an empty log as a FAIL.
func TestPumpCountsDecodeFailures(t *testing.T) {
	fake := newFakeServe(t)
	// The old shape: `dropped` as a bool. Every answer is queued so the pump
	// sees the same break on each retry.
	bad := map[string]any{"events": []any{}, "next": 0, "oldest": 0, "dropped": false, "more": false}
	for range 5 {
		fake.script["events"] = append(fake.script["events"], bad)
	}
	fake.status = map[string]any{"state": "in_world", "guid": "0x0000000000000001"}
	repDir := t.TempDir()
	marks := NewMarks(filepath.Join(repDir, "marks.jsonl"))
	marks.Start("")
	collect := NewCollector(NewClient(fake.rpc()), repDir, marks, &Guids{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	collect.Start(ctx)
	var text string
	var n int
	deadline := time.Now().Add(5 * time.Second)
	for {
		text, n = collect.EventsDecode()
		if n >= 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	collect.Stop()
	if n < 3 {
		t.Fatalf("decode failures = %d, want at least 3", n)
	}
	if !strings.Contains(text, "dropped") {
		t.Fatalf("decode error text = %q, want the field that failed", text)
	}
	marked := marks.Kinds("events_decode_failed")
	if len(marked) != 1 {
		t.Fatalf("events_decode_failed marks = %d, want exactly one", len(marked))
	}
	if got := numOrZero(marked[0]["count"]); got != 3 {
		t.Fatalf("mark count = %v, want 3", marked[0]["count"])
	}
	if got, _ := marked[0]["error"].(string); !strings.Contains(got, "dropped") {
		t.Fatalf("mark error = %q, want the decode text", got)
	}
}
