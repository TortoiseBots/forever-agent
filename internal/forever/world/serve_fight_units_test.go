package world

// fight_units: the narrower allowlist a trial teardown uses for the creatures
// it proved to be fighting a bench character (PR #347 round 14, smoke 6,
// 2026-12-04; round 12 of the PR, smoke 9, 2026-12-05). Only gm_evade and
// gm_kill (which ends a fight by removing its cause) accept such a creature;
// every other unit hand still requires trial_units, and an empty list revokes
// both.

import (
	"encoding/json"
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/rpc"
)

// fightBench is the bench guid the fixture creature fights in the fight-end
// tests. It carries the player type in the high half, like every player guid:
// the packed GUID form drops a guid whose high byte is zero, so a bare low half
// would read back as the empty guid. The daemon only proves a kill against a
// target registered through trial_units, so the tests register it.
var fightBench = wire.GUID{Low: 0x4242, High: 0x0800000000000000}

func TestServeFightUnitsOnlyOpenTheFightEnd(t *testing.T) {
	f, a, creature, _ := gmHands(t, func(f *fakeServer) {
		f.serveCreatureInCombat = true
		f.serveCreatureTarget = fightBench
	})
	defer f.close()

	var reg ServeFightUnits
	json.Unmarshal(a.mustCall(t, "fight_units", map[string]any{"guids": []GUID{creature.GUID}}), &reg)
	if len(reg.GUIDs) != 1 || reg.GUIDs[0] != creature.GUID {
		t.Fatalf("fight_units registered %v", reg.GUIDs)
	}

	// The other unit hands still refuse it: a fight creature is not a trial
	// unit, so widening the fight list cannot give a hand a world creature.
	// gm_evade is one of them now: only the kill hand accepts the list.
	lines, selections := gapLines(f)
	for _, call := range []struct {
		method string
		params map[string]any
	}{
		{"gm_set_hp", map[string]any{"guid": creature.GUID, "hp": 50}},
		{"gm_aura", map[string]any{"guid": creature.GUID, "spell": 845}},
		{"gm_respawn", map[string]any{"guid": creature.GUID}},
		{"gm_evade", map[string]any{"guid": creature.GUID}},
	} {
		a.mustFail(t, call.method, call.params, rpc.CodeForbidden, "not registered")
	}
	if after, sel := gapLines(f); len(after) != len(lines) || len(sel) != len(selections) {
		t.Fatalf("a refused hand sent lines %v and selections %v", after[len(lines):], sel[len(selections):])
	}

	// A new trial's scope ends the previous fight end's reach: replacing
	// trial_units clears the fight list. The creature is still in combat and
	// still targets a unit of the new scope, so only that clearing can make
	// gm_kill refuse it; if the old list survived, the proof would pass and
	// `.die` would go out.
	a.mustCall(t, "trial_units", map[string]any{"guids": []GUID{GUID(fightBench)}})
	a.mustCall(t, "fight_units", map[string]any{"guids": []GUID{creature.GUID}})
	before, selBefore := gapLines(f)
	a.mustCall(t, "trial_units", map[string]any{"guids": []GUID{GUID(fightBench)}})
	a.mustFail(t, "gm_kill", map[string]any{"guid": creature.GUID}, rpc.CodeForbidden, "not registered")
	after, selAfter := gapLines(f)
	if len(after) != len(before) || len(selAfter) != len(selBefore) {
		t.Fatalf("a trial_units reset sent lines %v and selections %v", after[len(before):], selAfter[len(selBefore):])
	}

	// gm_kill is the hand the list opens: the bench ends a fight it cannot
	// otherwise leave by killing the creature that keeps it on, but only while
	// the fight end has it registered and the daemon's own model still shows it
	// fighting a unit of this trial (trial_units).
	a.mustCall(t, "trial_units", map[string]any{"guids": []GUID{GUID(fightBench)}})
	a.mustCall(t, "fight_units", map[string]any{"guids": []GUID{creature.GUID}})
	var kill ServeCommand
	json.Unmarshal(a.mustCall(t, "gm_kill", map[string]any{"guid": creature.GUID}), &kill)
	if kill.Sent != ".die" {
		t.Fatalf("gm_kill on a fight creature sent %q", kill.Sent)
	}
	a.mustCall(t, "fight_units", map[string]any{"guids": []GUID{}})
	before, selBefore = gapLines(f)
	a.mustFail(t, "gm_kill", map[string]any{"guid": creature.GUID}, rpc.CodeForbidden, "not registered")
	after, selAfter = gapLines(f)
	if len(after) != len(before) || len(selAfter) != len(selBefore) {
		t.Fatalf("a revoked gm_kill sent lines %v and selections %v", after[len(before):], selAfter[len(selBefore):])
	}
}

// A fight-list kill is proved again on the daemon's own model after the
// selection is confirmed: a creature that retargets an outsider while the
// selection is confirmed (the update arrives on the wait's own collect) is
// refused and no `.die` goes out, even though it is still registered.
func TestServeFightKillRechecksTheModelAfterTheSelection(t *testing.T) {
	outsider := wire.GUID{Low: 0x7777, High: 0x0800000000000000}
	f, a, creature, _ := gmHands(t, func(f *fakeServer) {
		f.serveCreatureInCombat = true
		f.serveCreatureTarget = fightBench
		f.serveCreatureTargetOnSelect = outsider
	})
	defer f.close()
	a.mustCall(t, "trial_units", map[string]any{"guids": []GUID{GUID(fightBench)}})
	a.mustCall(t, "fight_units", map[string]any{"guids": []GUID{creature.GUID}})
	before, selBefore := gapLines(f)
	a.mustFail(t, "gm_kill", map[string]any{"guid": creature.GUID}, rpc.CodeForbidden, "no longer targets a unit of this trial")
	after, selAfter := gapLines(f)
	if len(after) != len(before) {
		t.Fatalf("a refused fight kill sent lines %v", after[len(before):])
	}
	if len(selAfter) != len(selBefore)+1 || selAfter[len(selAfter)-1] != wire.GUID(creature.GUID) {
		t.Fatalf("the selection must have been sent before the model was rechecked: %v -> %v", selBefore, selAfter)
	}
}

// A fight_units registration is refused without --allow-gm-units, like
// trial_units: the list is a test-bench path and a serving daemon that is not
// one cannot be given it.
func TestServeFightUnitsNeedsTheBench(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	f.serveSelectionEcho = true
	defer f.close()
	a := startServeDaemon(t, f, &stepLog{})
	units := waitServeUnits(t, a)
	a.mustFail(t, "fight_units", map[string]any{"guids": []GUID{units[0].GUID}}, rpc.CodeForbidden, "--allow-gm-units")
}
