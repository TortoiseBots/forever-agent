package live

import (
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

	// realmStart is the realm's start time (unix seconds, from `.server info`
	// uptime) this run read once; every summon row written after it carries it
	// as "realm_start". realmTried is set by the first read attempt, so the
	// read happens once per run whether or not it worked. serveDir is the
	// serve dir the run's summons live on, stamped on every summon row as "dir".
	realmStart int64
	realmTried bool
	serveDir   string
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

// SetServeDir names the serve dir the run works through; every summon row
// written after it carries it as "dir" (`trials cleanup` reads the unit there).
func (l *Ledger) SetServeDir(dir string) {
	l.mu.Lock()
	l.serveDir = dir
	l.mu.Unlock()
}

// beginRealmRead reports whether the caller should read the realm start now:
// true for the first caller only.
func (l *Ledger) beginRealmRead() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.realmTried {
		return false
	}
	l.realmTried = true
	return true
}

// SetRealmStart records the realm's start time (unix seconds); summon rows
// written from now on carry it.
func (l *Ledger) SetRealmStart(unix int64) {
	l.mu.Lock()
	l.realmStart = unix
	l.mu.Unlock()
}

// RealmStart is the realm start this run read, 0 when it could not.
func (l *Ledger) RealmStart() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.realmStart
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
	if k, _ := next["kind"].(string); k == "summon" {
		l.mu.Lock()
		if _, ok := next["realm_start"]; !ok && l.realmStart > 0 {
			next["realm_start"] = l.realmStart
		}
		if d, _ := next["dir"].(string); d == "" && l.serveDir != "" {
			next["dir"] = l.serveDir
		}
		l.mu.Unlock()
	}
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

// RowRealmStart is the realm start (unix seconds) a summon row was stamped
// with, 0 for a row with none (an old ledger, or a run that could not read it).
func RowRealmStart(row map[string]any) int64 { return int64(intOf(row["realm_start"])) }
