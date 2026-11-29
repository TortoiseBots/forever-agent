package live

// baseline.go: the run baseline of a bench character's carried items.
//
// The bench characters named in the slots file (the slot's character, its
// other characters and the `forever` block's player) are bench-owned accounts
// on a test server: whatever they carry is bench property. A give on such a
// character is therefore not proved by "the bags held none of it": the
// teardown puts every item id the run gave back to the count the character
// carried before the run's first give of that id (the run baseline). The
// count is read at that first give because a pool hire is offline at run
// start; that is the earliest point the server can answer, and it is still
// before any give in the run.
//
// A character outside the slots file keeps the exact-count rule: its gives
// need a zero baseline and its clear acts only while the count is exactly
// what the give put there.

import (
	"strings"
	"sync"
)

// RunBaseline is the carried count of each item id on each bench character
// before this run first gave that item, and the item ids it has given since.
// The zero RunBaseline is usable.
type RunBaseline struct {
	mu     sync.Mutex
	counts map[string]map[uint32]*baselineAt
}

// baselineAt is one item id's entry: the count read before the run's first
// give of it, and whether the run has sent a give of it since.
type baselineAt struct {
	Count int
	Given bool
}

// NewRunBaseline returns an empty run baseline. The zero value is usable.
func NewRunBaseline() *RunBaseline { return &RunBaseline{} }

// ItemAt records count as (character, item)'s run baseline unless one is
// already recorded, and returns the recorded baseline.
func (b *RunBaseline) ItemAt(character string, item uint32, count int) int {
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
		at = &baselineAt{Count: count}
		byItem[item] = at
	}
	return at.Count
}

// MarkGiven notes that this run has sent a give of item to character, so the
// teardown resets that item id even when the give's answer named no instance.
func (b *RunBaseline) MarkGiven(character string, item uint32) {
	name := strings.ToLower(strings.TrimSpace(character))
	b.mu.Lock()
	defer b.mu.Unlock()
	if byItem := b.counts[name]; byItem != nil {
		if at := byItem[item]; at != nil {
			at.Given = true
		}
	}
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
