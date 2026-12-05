package world

// The pull's hit evidence (#353, review of round 11): the hit a tank lands on a mob proves contact only for the
// engagement that hit belongs to. A mob that evades or resets leaves combat, and a retry of the same mob must not
// inherit the previous pull's contact; a mob still fighting keeps it.

import (
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

func TestHitsForgetAPullWhoseMobLeavesCombat(t *testing.T) {
	f, s := portSession(t, 116)
	s.noteHit(f.self, f.target)
	if !s.Hit(f.self, f.target) {
		t.Fatal("a landed hit is not on record")
	}
	// The mob is fighting (the server's own combat flag), so the hit stands for this engagement.
	sendBrainUnitField(t, s, f.target, brainBitUnitFlags, func(b *wire.Buffer) { b.WriteU32(0x00080000) })
	if !s.Hit(f.self, f.target) {
		t.Fatal("the hit went with the mob entering combat")
	}
	// The mob evades or resets: the server clears UNIT_FLAG_IN_COMBAT.
	sendBrainUnitField(t, s, f.target, brainBitUnitFlags, func(b *wire.Buffer) { b.WriteU32(0) })
	if s.Hit(f.self, f.target) {
		t.Fatal("a hit from the previous pull still reads as contact after the mob left combat")
	}
}
