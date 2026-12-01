package live

// blocked.go: the characters a failed teardown left dirty. A teardown that
// cannot put a hire's gear back or take the bench's units off does not undo
// the trial that already ran; it blocks the NEXT trial that would use that
// character, with the reason, and no other character. One sweep shares the
// set, one Runner per trial writes into it.

import (
	"strings"
	"sync"
)

// BlockedCharacters is a set of character names with the reason each is
// blocked. The zero value is not usable; NewBlockedCharacters builds one.
type BlockedCharacters struct {
	mu      sync.Mutex
	reasons map[string]string
}

// NewBlockedCharacters returns an empty set.
func NewBlockedCharacters() *BlockedCharacters {
	return &BlockedCharacters{reasons: map[string]string{}}
}

// Block records that name must not be used again by this sweep, with the
// reason the earlier teardown could not prove the character clean. A later
// reason does not replace the first: the first is what a trial must report.
func (b *BlockedCharacters) Block(name, reason string) {
	if b == nil {
		return
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reasons == nil {
		b.reasons = map[string]string{}
	}
	if _, seen := b.reasons[name]; !seen {
		b.reasons[name] = reason
	}
}

// Reason returns why name is blocked and whether it is.
func (b *BlockedCharacters) Reason(name string) (string, bool) {
	if b == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	why, ok := b.reasons[strings.ToLower(strings.TrimSpace(name))]
	return why, ok
}
