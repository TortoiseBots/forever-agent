package live

// issue347_fix9_test.go: PR #347 round 9, the bench round 6 smoke rerun on
// forever-test5.
//
// The bench's own character died in a trial; the module refuses every item
// move on a corpse (player_dead), so the put-back of the player's shield was
// refused and every later trial stopped on "the previous trial left the
// player's own gear different". The teardown now raises the character with
// the GM's own `.revive` before the put-back, proves it alive, and a character
// that cannot be raised keeps its record for the next setup to replay.

import (
	"context"
	"strings"
	"testing"
)

func gwHasGM(gw *playerGearWorld, line string) bool {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	for _, l := range gw.gmLines {
		if l == line {
			return true
		}
	}
	return false
}

// A player that died in the trial is revived before the put-back, and the
// gear is back afterwards.
func TestTeardownRevivesADeadPlayerBeforeThePutBack(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear(0)
	own := gw.wear(0, 1111)
	if row := s.ensurePlayerGear(context.Background(), rep, kitTrial("warrior", "dps", 40, "player_gear")); !rowOK(row) {
		t.Fatalf("the kit must provision: %v", row)
	}
	gw.mu.Lock()
	gw.dead = true // the trial killed the player
	gw.mu.Unlock()
	if problems := gw.teardown(t, rep); len(problems) > 0 {
		t.Fatalf("a dead player must be revived and its gear put back: %v", problems)
	}
	if !gwHasGM(gw, ".revive") {
		t.Fatalf("the teardown must send .revive, gm lines %v", gw.gmLines)
	}
	if gw.wornEntry(0) != 1111 || canonGUID(gw.wornGUID(0)) != canonGUID(own) {
		t.Fatalf("the original instance must be worn again: slot0=%d guid %s (own %s)", gw.wornEntry(0), gw.wornGUID(0), own)
	}
	if gw.bagUnits(7922) != 0 {
		t.Fatalf("the kit piece must be gone, bags hold %d", gw.bagUnits(7922))
	}
}

// The status read says alive but the module answers player_dead: the move is
// refused once, the character is raised (forced) and the same move succeeds.
func TestUndoMoveRevivesWhenTheModuleSaysPlayerDead(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear(0)
	gw.wear(0, 1111)
	if row := s.ensurePlayerGear(context.Background(), rep, kitTrial("warrior", "dps", 40, "player_gear")); !rowOK(row) {
		t.Fatalf("the kit must provision: %v", row)
	}
	path := s.PlayerGearPath
	st, err := loadPlayerGear(path)
	if err != nil {
		t.Fatal(err)
	}
	gw.mu.Lock()
	gw.dead = true
	gw.mu.Unlock()
	io := s.playerGearIOOf(rep, "Atank")
	// A status that reads alive while the module still refuses.
	gw.f.statusFn = func() map[string]any {
		gw.mu.Lock()
		target := gw.target
		gw.mu.Unlock()
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Atank", "level": 40, "mono_ms": 1000, "target": target}
	}
	ev, ok, diff := recoverPlayerGear(context.Background(), io, path, &st)
	if !ok || diff != "" {
		t.Fatalf("the put-back must succeed after the forced revive: %q ok=%v diff=%q", ev, ok, diff)
	}
	if !gwHasGM(gw, ".revive") {
		t.Fatalf("a player_dead refusal must send .revive, gm lines %v", gw.gmLines)
	}
}

// A player that cannot be raised: nothing moved, the record is kept whole,
// the trial is INVALID with the reason and the character is not blocked.
func TestTeardownKeepsTheRecordWhenThePlayerCannotBeRevived(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	gw.wearOwnGear(0)
	gw.wear(0, 1111)
	if row := s.ensurePlayerGear(context.Background(), rep, kitTrial("warrior", "dps", 40, "player_gear")); !rowOK(row) {
		t.Fatalf("the kit must provision: %v", row)
	}
	before, err := loadPlayerGear(s.PlayerGearPath)
	if err != nil {
		t.Fatal(err)
	}
	gw.mu.Lock()
	gw.dead, gw.reviveFails = true, true
	gw.mu.Unlock()
	r := &Runner{Client: rep.Client, Ledger: rep.Ledger, Server: "test2", TeardownPoll: 1}
	r.tbRunner = gw.sf.runner
	rep.Guids.Player = gTester
	problems, blocked := r.trialTeardownWith(context.Background(), rep, "t")
	joined := strings.Join(problems, "; ")
	if !strings.Contains(joined, "cannot be revived") {
		t.Fatalf("the trial must say the player cannot be revived: %v", problems)
	}
	if _, isBlocked := blocked["Atank"]; isBlocked {
		t.Fatalf("the player must not be blocked: the next setup replays the record: %v", blocked)
	}
	if reason, ok := r.gearScoreReason(); !ok || !strings.Contains(reason, "revived") {
		t.Fatalf("the trial must end INVALID with the reason: %q %v", reason, ok)
	}
	after, err := loadPlayerGear(s.PlayerGearPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Moves) != len(before.Moves) || !after.SnapshotSet {
		t.Fatalf("the record must be kept whole: before %d moves, after %d moves snapshot=%v", len(before.Moves), len(after.Moves), after.SnapshotSet)
	}
	// The next setup revives the character and replays the record.
	gw.mu.Lock()
	gw.reviveFails = false
	gw.mu.Unlock()
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, diff := recoverPlayerGear(context.Background(), io, s.PlayerGearPath, &after)
	if !ok || diff != "" {
		t.Fatalf("the replay must put the gear back: %q ok=%v diff=%q", ev, ok, diff)
	}
}
