package world

// The serve has no hand on a world creature (PR #347 round 13). The fight_units
// allowlist and its gm_kill branch are gone: gm_kill acts only on a unit the
// runner registered through trial_units (its summons; a player is refused), even
// when the creature is in combat with a bench character.

import (
	"encoding/json"
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/rpc"
)

// fightBench is the bench guid the fixture creature fights. It carries the
// player type in the high half, like every player guid: the packed GUID form
// drops a guid whose high byte is zero.
var fightBench = wire.GUID{Low: 0x4242, High: 0x0800000000000000}

// fight_units is not a method any more, with or without --allow-gm-units.
func TestServeHasNoFightUnitsMethod(t *testing.T) {
	f, a, creature, _ := gmHands(t, nil)
	defer f.close()
	a.mustFail(t, "fight_units", map[string]any{"guids": []GUID{creature.GUID}}, rpc.CodeMethodNotFound, "")
}

// A world creature in combat with a registered bench unit is not killable: it
// is not on the trial allowlist, so gm_kill refuses it and nothing is selected
// or sent. A creature the runner registered through trial_units is killed.
func TestServeGMKillRefusesAWorldCreatureInTheFight(t *testing.T) {
	f, a, creature, _ := gmHands(t, func(f *fakeServer) {
		f.serveCreatureInCombat = true
		f.serveCreatureTarget = fightBench
	})
	defer f.close()
	a.mustCall(t, "trial_units", map[string]any{"guids": []GUID{GUID(fightBench)}})
	before, selBefore := gapLines(f)
	a.mustFail(t, "gm_kill", map[string]any{"guid": creature.GUID}, rpc.CodeForbidden, "not registered")
	after, selAfter := gapLines(f)
	if len(after) != len(before) || len(selAfter) != len(selBefore) {
		t.Fatalf("a refused world kill sent lines %v and selections %v", after[len(before):], selAfter[len(selBefore):])
	}

	a.mustCall(t, "trial_units", map[string]any{"guids": []GUID{GUID(fightBench), creature.GUID}})
	var kill ServeCommand
	json.Unmarshal(a.mustCall(t, "gm_kill", map[string]any{"guid": creature.GUID}), &kill)
	if kill.Sent != ".die" {
		t.Fatalf("gm_kill on a registered summon sent %q", kill.Sent)
	}
}
