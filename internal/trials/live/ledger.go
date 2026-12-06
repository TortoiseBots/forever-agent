package live

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Ledger is ledger.jsonl: every summon guid, logged-in bot, aura and GM
// line, appended as we go so a killed runner still leaves the cleanup
// trail. `trials cleanup` replays it.
//
// Every row carries "run", the id of the process run that wrote it. A Ledger
// gets a new run id each time it is opened, so rows an older run left in the
// same file stay as history: only the current run's summon rows are a kill
// list (Summons, SummonGUIDs, SummonEntry). A guid is only unique within one
// server uptime, so an older run's summon guid may belong to a world creature
// now.
type Ledger struct {
	path   string
	runID  string
	mu     sync.Mutex
	fileMu sync.Mutex
	rows   []map[string]any
}

// NewLedger opens path, loading the rows already there; a missing file
// starts empty. A bad line is skipped, never fatal.
func NewLedger(path string) *Ledger {
	l := &Ledger{path: path, runID: newRunID()}
	if path == "" {
		return l
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return l
	}
	for _, line := range splitLines(string(raw)) {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		l.rows = append(l.rows, row)
	}
	return l
}

// newRunID is a fresh id for one process run: 8 random bytes in hex.
func newRunID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "run-" + nowISO()
	}
	return hex.EncodeToString(b[:])
}

// RunID is the id this ledger stamps on every row it writes.
func (l *Ledger) RunID() string { return l.runID }

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

// Add appends row (stamping "at" when absent) to memory and to the file.
func (l *Ledger) Add(row map[string]any) {
	next := map[string]any{}
	for k, v := range row {
		next[k] = v
	}
	if _, ok := next["at"]; !ok {
		next["at"] = nowISO()
	}
	next["run"] = l.runID
	line, err := json.Marshal(next)
	if err != nil {
		l.mu.Lock()
		l.rows = append(l.rows, next)
		l.mu.Unlock()
		return
	}
	l.mu.Lock()
	l.rows = append(l.rows, next)
	path := l.path
	l.mu.Unlock()
	if path == "" {
		return
	}
	// Serialized like Marks.Add: the file order matches memory order.
	l.fileMu.Lock()
	defer l.fileMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

// Rows returns a copy of the rows in file order.
func (l *Ledger) Rows() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]map[string]any(nil), l.rows...)
}

// OfKind returns the rows of one kind.
func (l *Ledger) OfKind(kind string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, r := range l.rows {
		if k, _ := r["kind"].(string); k == kind {
			out = append(out, r)
		}
	}
	return out
}

// Summons returns the summon rows THIS run wrote: the only rows the bench may
// kill from. Rows of an older run (no run id, or another one) are history.
func (l *Ledger) Summons() []map[string]any {
	var out []map[string]any
	for _, r := range l.OfKind("summon") {
		if l.ownRow(r) {
			out = append(out, r)
		}
	}
	return out
}

// OtherRunSummons returns the summon rows an older run wrote into this
// ledger's file (`trials cleanup` lists them and never kills from them).
func (l *Ledger) OtherRunSummons() []map[string]any {
	var out []map[string]any
	for _, r := range l.OfKind("summon") {
		if !l.ownRow(r) {
			out = append(out, r)
		}
	}
	return out
}

// ownRow reports whether row was written by this run.
func (l *Ledger) ownRow(row map[string]any) bool {
	id, _ := row["run"].(string)
	return id != "" && id == l.runID
}

// SummonEntry is the creature entry a current-run summon row recorded for
// guid; false when this run ledgered no such summon or its entry is unknown.
func (l *Ledger) SummonEntry(guid string) (int, bool) {
	want := normGUIDOf(guid)
	if want == "" {
		return 0, false
	}
	for _, r := range l.Summons() {
		if g, _ := r["guid"].(string); normGUIDOf(g) == want {
			if e := int(intOf(r["entry"])); e > 0 {
				return e, true
			}
		}
	}
	return 0, false
}

// SummonGUIDs returns the summon guids in ledger order.
func (l *Ledger) SummonGUIDs() []string {
	var out []string
	for _, r := range l.Summons() {
		if g, _ := r["guid"].(string); g != "" {
			out = append(out, g)
		}
	}
	return out
}

// Slots returns the lease rows for cleanup.
func (l *Ledger) Slots() []map[string]any { return l.OfKind("lease") }
