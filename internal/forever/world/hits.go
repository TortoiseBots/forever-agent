package world

// What the session has seen one unit do to another: the play run's brain reads the tank's own damage on the pull's mob
// as the evidence of its first hit (the 1.12 client has no threat list). Every landed melee swing and direct spell
// damage the combat packets report lands here; a miss, dodge, parry, evade or immune does not, and neither does a
// damage-over-time tick (no tank's opener is one).

import (
	"time"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

const (
	// hitMemory is how long one landed hit stays on record: longer than any pull, shorter than a session.
	hitMemory = 5 * time.Minute
	// maxHitPairs bounds the record (a raid's worth of pairs); the oldest pairs go first.
	maxHitPairs = 512
)

// hitPair is one unit's damage on another.
type hitPair struct {
	attacker, victim wire.GUID
}

// noteHit records a landed melee or spell damage event between two units, on the session's own clock (the same one
// Hit reads, so a fake clock and the live one both answer consistently).
func (s *session) noteHit(attacker, victim wire.GUID) {
	if attacker.IsZero() || victim.IsZero() || attacker == victim {
		return
	}
	now := s.Now()
	s.hitsMu.Lock()
	defer s.hitsMu.Unlock()
	if s.hits == nil {
		s.hits = map[hitPair]time.Time{}
	}
	if len(s.hits) >= maxHitPairs {
		for k, at := range s.hits {
			if now.Sub(at) >= hitMemory {
				delete(s.hits, k)
			}
		}
		if len(s.hits) >= maxHitPairs {
			for k := range s.hits {
				delete(s.hits, k)
				break
			}
		}
	}
	s.hits[hitPair{attacker, victim}] = now
}

// Hit reports whether attacker has landed damage on victim inside hitMemory. The brain's opening gate asks it of the
// tank and the pull's mob; a pair the session never saw answers false, which is the old, distance-only rule.
func (s *session) Hit(attacker, victim wire.GUID) bool {
	if attacker.IsZero() || victim.IsZero() {
		return false
	}
	s.hitsMu.Lock()
	defer s.hitsMu.Unlock()
	at, ok := s.hits[hitPair{attacker, victim}]
	return ok && s.Now().Sub(at) < hitMemory
}

// forgetHits drops every record of damage landed on victim: the engagement that damage proved is over.
func (s *session) forgetHits(victim wire.GUID) {
	s.hitsMu.Lock()
	defer s.hitsMu.Unlock()
	for pair := range s.hits {
		if pair.victim == victim {
			delete(s.hits, pair)
		}
	}
}

// forgetCombatExits drops the record of damage landed on the units a merge just took out of combat. A mob that
// evades or resets leaves combat, so a retry of the same mob cannot inherit the previous pull's contact through a
// hit that is still inside hitMemory.
func (s *session) forgetCombatExits() {
	for _, g := range s.world.CombatExits() {
		s.forgetHits(g)
	}
}
