package live

// baseline.go: the run baseline of a bench character's carried items.
//
// The bench characters named in the slots file (the slot's character, its
// other characters, the `forever` block's player and every character of its
// `bot_pool`) are bench-owned accounts on a test server: whatever they carry
// is bench property. A give on such a
// character is therefore not proved by "the bags held none of it": the
// teardown puts every item id the run gave back to the count the character
// carried before the run's first give to it (the run baseline). Each id's
// count is read once, before that id's first give of the run, and every id one
// setup will give is read in a single pass at that setup's run start
// (benchStart in items.go), from `.tb itemscan`'s inv= count. A pool hire is
// offline at run start, so its first item-provisioning step is the earliest
// point the server can answer. Reading the whole set at once is what keeps a
// loot or a use between two gives from becoming the baseline: a per-id read at
// each id's first give would take the shifted count.
//
// A character outside the slots file keeps the exact-count rule: its gives
// need a zero baseline and its clear acts only while the count is exactly
// what the give put there.

import (
	"strings"
	"sync"
)

// RunBaseline is the carried count of each item id on each bench character at
// its run start, and the item ids the run has given since. The zero
// RunBaseline is usable.
type RunBaseline struct {
	mu sync.Mutex

	// carried is each character's carried count per item id, read before that
	// id's first give of the run: item id -> count (an absent id was not
	// asked and has no baseline; a carried-none answer is 0).
	carried map[string]map[uint32]int

	// started is each character's run-start clear: done once per run, with the
	// reason it failed ("" is a clean start). A second give asks the same
	// answer instead of repeating the clear.
	started map[string]*startState

	// counts is each character's per- item-id entry: the run baseline and
	// whether the run has sent a give of it since.
	counts map[string]map[uint32]*baselineAt
}

// startState is one character's run-start step: its recorded reason ("" is a
// clean start). Its presence means the step was taken.
type startState struct {
	Reason string
}

// baselineAt is one item id's entry: the count read before the run's first
// give of it, and whether the run has sent a give of it since.
type baselineAt struct {
	Count int
	Given bool
}

// Reset drops every read this run took and every give it marked, so the next
// trial on the same runner starts from its own reads. One trial is one run
// for the item baseline: a stale Given entry or a baseline read before an
// earlier trial's gives would make the next clear act on units that trial
// never gave (items.go's clearBench).
func (b *RunBaseline) Reset() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.carried = nil
	b.started = nil
	b.counts = nil
}

// NewRunBaseline returns an empty run baseline. The zero value is usable.
func NewRunBaseline() *RunBaseline { return &RunBaseline{} }

// Started reports whether the character's run-start clear already ran.
func (b *RunBaseline) Started(character string) bool {
	name := strings.ToLower(strings.TrimSpace(character))
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.started[name] != nil
}

// MarkStart records the outcome of the character's run-start clear: "" means
// its earlier records are settled and its baseline may be read; anything else
// is the reason no give may go to it this run.
func (b *RunBaseline) MarkStart(character, reason string) {
	name := strings.ToLower(strings.TrimSpace(character))
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.started == nil {
		b.started = map[string]*startState{}
	}
	b.started[name] = &startState{Reason: reason}
}

// StartReason is the recorded reason the character's run start failed ("" when
// it passed or has not run yet).
func (b *RunBaseline) StartReason(character string) string {
	name := strings.ToLower(strings.TrimSpace(character))
	b.mu.Lock()
	defer b.mu.Unlock()
	if st := b.started[name]; st != nil {
		return st.Reason
	}
	return ""
}

// Unprimed returns the ids of the set the run baseline has not read yet, each
// once (the item scan refuses a repeated id).
func (b *RunBaseline) Unprimed(character string, ids []uint32) []uint32 {
	name := strings.ToLower(strings.TrimSpace(character))
	b.mu.Lock()
	defer b.mu.Unlock()
	carried := b.carried[name]
	var out []uint32
	seen := map[uint32]bool{}
	for _, item := range ids {
		if seen[item] {
			continue
		}
		seen[item] = true
		if _, ok := carried[item]; !ok {
			out = append(out, item)
		}
	}
	return out
}

// Prime records carried counts read at the character's run start. An id
// already primed keeps the count it was first read with: a later read is
// never the baseline.
func (b *RunBaseline) Prime(character string, carried map[uint32]int) {
	name := strings.ToLower(strings.TrimSpace(character))
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.carried == nil {
		b.carried = map[string]map[uint32]int{}
	}
	have := b.carried[name]
	if have == nil {
		have = map[uint32]int{}
		b.carried[name] = have
	}
	for item, n := range carried {
		if _, ok := have[item]; !ok {
			have[item] = n
		}
	}
}

// At returns the run baseline of item on character and whether the run start
// read that id. A primed id the character carries none of answers 0; an id the
// start never asked answers ok=false, and no give may guess its baseline.
func (b *RunBaseline) At(character string, item uint32) (int, bool) {
	name := strings.ToLower(strings.TrimSpace(character))
	b.mu.Lock()
	defer b.mu.Unlock()
	count, ok := b.carried[name][item]
	if !ok {
		return 0, false
	}
	return count, true
}

// MarkGiven notes that this run has sent a give of item to character, so the
// teardown resets that item id even when the give's answer named no instance.
// The entry takes the run baseline the character was primed with (0 when it
// carried none).
func (b *RunBaseline) MarkGiven(character string, item uint32) {
	name := strings.ToLower(strings.TrimSpace(character))
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.counts == nil {
		b.counts = map[string]map[uint32]*baselineAt{}
	}
	byItem := b.counts[name]
	if byItem == nil {
		byItem = map[uint32]*baselineAt{}
		b.counts[name] = byItem
	}
	at := byItem[item]
	if at == nil {
		at = &baselineAt{Count: b.carried[name][item]}
		byItem[item] = at
	}
	at.Given = true
}

// Given returns the item ids this run gave character, with their baselines.
// It never includes an item id the run did not send a give of.
func (b *RunBaseline) Given(character string) map[uint32]int {
	name := strings.ToLower(strings.TrimSpace(character))
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[uint32]int{}
	for item, at := range b.counts[name] {
		if at.Given {
			out[item] = at.Count
		}
	}
	return out
}
