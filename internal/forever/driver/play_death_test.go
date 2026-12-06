package driver

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/trace"
)

// The death, wipe and loot cases of round P3 (§3.10, §3.7): the wipe's recovery, its budget and its cap, the
// character's own death and the offers it answers, and what it loots after a fight. The plans are hand-made (the
// fight round's): one pack of two entries with Ragefire Chasm's kill order and one boss.

// playWipe scripts the party's death on the fight's first tick: every member is down, which is the spec's wipe.
func playWipe(f *PlayFake) {
	f.SelfPhase = PhaseDead
	for _, b := range f.GoldenOwner.Bots {
		b.Dead = true
	}
}

// playWhispers are the whisper lines the fake module got, in order.
func playWhispers(f *PlayFake) []PlaySend {
	var out []PlaySend
	for _, a := range f.Actions {
		if strings.HasPrefix(a.Line, "whisper ") {
			out = append(out, a)
		}
	}
	return out
}

// TestPlayWipeRecovers is the round's first case: a wipe ends the fight, is counted once, and the run recovers — the
// character releases and walks its ghost back into the instance, every dead bot is raised by the module's own
// `.bot revive <bot> here` (a commanded bot inside a dungeon waits at its body for it), all five stand together
// alive, and the pack that wiped the party is pulled again.
func TestPlayWipeRecovers(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			playWipe(f)
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)

	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want the pack pulled again and the run clear (states %s)",
			res.Stop, res.Clear, strings.Join(res.States, " "))
	}
	if res.Summary.Wipes != 1 {
		t.Fatalf("wipes = %d; want 1 (one wipe, not one per death)", res.Summary.Wipes)
	}
	if res.Summary.Deaths != 5 {
		t.Fatalf("deaths = %d; want 5 (the character and the four bots)", res.Summary.Deaths)
	}
	if !rig.fake.Released {
		t.Fatal("the character never released")
	}
	revives := rig.fake.Lines(".bot revive")
	if len(revives) != 4 {
		t.Fatalf("revive lines = %v; want the four dead bots raised", revives)
	}
	for _, a := range revives {
		if !strings.HasSuffix(a.Line, " here") {
			t.Fatalf("revive line %q; want the bot brought next to the leader", a.Line)
		}
	}
	if whispers := playWhispers(rig.fake); len(whispers) != 0 {
		t.Fatalf("whispers = %v; want none: the revive raises every dead bot", whispers)
	}
	if revives[0].At.Before(rig.fake.TriggeredAt) {
		t.Fatalf("the first revive came %v before the character was back inside the instance; want it alive first",
			rig.fake.TriggeredAt.Sub(revives[0].At))
	}
	if n := playCountLines(rig.fake.Actions, ".bot attack Botone"); n < 2 {
		t.Fatalf("the tank was ordered %d times; want the pack pulled again after the recovery", n)
	}
	if !strings.Contains(strings.Join(res.States, " "), "WIPE") {
		t.Fatalf("states = %q; want the wipe state", strings.Join(res.States, " "))
	}
}

// TestPlayTwoWipesRecoverThirdEnds: the wipe budget of 2 is the milestone's (D-14). Wipes one and two recover —
// the party is raised, the character walks its ghost back, and the pack that wiped it is pulled again — and the third
// wipe ends the run.
func TestPlayTwoWipesRecoverThirdEnds(t *testing.T) {
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) { playWipe(f) }
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)

	if res.Stop != "wipe-budget" {
		t.Fatalf("stop = %q; want wipe-budget after the third wipe", res.Stop)
	}
	if res.Summary.Wipes != 3 {
		t.Fatalf("wipes = %d; want 3", res.Summary.Wipes)
	}
	if n := strings.Count(strings.Join(res.States, " "), "WIPE"); n != 3 {
		t.Fatalf("the wipe state came %d times; want 3 (states %s)", n, strings.Join(res.States, " "))
	}
	// Each of the first two wipes recovered and the pack was pulled again; the third never got that far.
	if n := playCountLines(rig.fake.Actions, ".bot attack Botone"); n < 3 {
		t.Fatalf("the tank was ordered %d times; want the pack pulled again after each recovered wipe", n)
	}
	if !rig.fake.Released {
		t.Fatal("the character never released across the two recovered wipes")
	}
}

// TestPlayRecoveryTimeout: a bot that never runs back keeps the recovery one check short of ten minutes and then ends
// the run (wipe-unrecovered). The wait says what it is still waiting on every half minute: a silent ten minutes is not
// a diagnosis.
func TestPlayRecoveryTimeout(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.NoAnswer["bottwo"] = true            // the healer stays a ghost
		f.ReviveRefuse["bottwo"] = "in-combat" // the module cannot raise it either
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			playWipe(f)
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)

	if res.Stop != "wipe-unrecovered" {
		t.Fatalf("stop = %q; want wipe-unrecovered", res.Stop)
	}
	if res.Summary.Wipes != 1 {
		t.Fatalf("wipes = %d; want 1", res.Summary.Wipes)
	}
	if res.Summary.DurationS < 600 {
		t.Fatalf("the run lasted %.0f s; want at least the recovery's 10 minutes", res.Summary.DurationS)
	}
	tf, err := trace.Read(filepath.Join(rig.cfg.Out, rig.cfg.RunID+".jsonl"))
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	var waits []map[string]any
	var dumps []map[string]any
	for i := range tf.Events {
		switch tf.Events[i].Ev {
		case "recover_wait":
			waits = append(waits, tf.Events[i].D)
		case "recover_dump":
			dumps = append(dumps, tf.Events[i].D)
		}
	}
	if len(waits) < 15 {
		t.Fatalf("the wait logged %d time(s); want it to say every 30 s what it waits on over its ten minutes", len(waits))
	}
	// The one-time dump: a minute in, once, every member's roster row and unit view, so a stall names its cause.
	if len(dumps) != 1 {
		t.Fatalf("the wait dumped the party %d time(s); want once", len(dumps))
	}
	dump := dumps[0]
	if at, _ := dump["seconds"].(float64); at < 60 || at > 120 {
		t.Fatalf("the dump came at %.0f s; want at 60 s of waiting", at)
	}
	members, _ := dump["members"].([]any)
	if len(members) != 5 {
		t.Fatalf("the dump has %d member(s); want the agent and the four bots", len(members))
	}
	for _, m := range members {
		row, ok := m.(map[string]any)
		if !ok {
			t.Fatalf("a dump row is %T", m)
		}
		if _, ok := row["roster"].(map[string]any); !ok || row["bot"] == nil {
			t.Fatalf("the dump row %v lacks a slot or the roster reading", row)
		}
	}
	last := waits[len(waits)-1]
	named := false
	if rows, ok := last["waiting"].([]any); ok {
		for _, r := range rows {
			row, ok := r.(map[string]any)
			if !ok || row["bot"] != "heal" {
				continue
			}
			if why := fmt.Sprint(row["why"]); why == "dead" || why == "a ghost" {
				named = true
			}
		}
	}
	if !named {
		t.Fatalf("the last wait %v does not say which member it waits on and what it thinks its state is", last)
	}
}

// TestPlayWipeRecoversFromAStaleRoster: the bots the fight killed are released and come back alive at the agent's side,
// but the party roster still says what it said while they were down — dead, at the graveyard, on no map the run can
// place — because the server pushed no member state and the run never asked. The recovery must ask for the members'
// own states and go on within the minute; reading the stale roster alone waits out the ten minutes (Run B,
// 2026-11-24: stop wipe-unrecovered with every bot alive and gathered in the frames).
func TestPlayWipeRecoversFromAStaleRoster(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			// The tank and the healer go down, and the roster freezes while they are dead: the release, the corpse run
			// and the raise change the bot table, never the roster.
			f.GoldenOwner.Bots[0].Dead = true
			f.GoldenOwner.Bots[1].Dead = true
			f.FreezeRoster()
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)

	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want clear after asking for the raised bots' own states (states %s)",
			res.Stop, res.Clear, strings.Join(res.States, " "))
	}
	if rig.fake.StatsRequests == 0 {
		t.Fatal("the recovery never asked the server for the party's member states")
	}
	tf, err := trace.Read(filepath.Join(rig.cfg.Out, rig.cfg.RunID+".jsonl"))
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	recovered := -1.0
	for i := range tf.Events {
		if tf.Events[i].Ev == "recovered" {
			recovered, _ = tf.Events[i].D["seconds"].(float64)
		}
	}
	if recovered < 0 {
		t.Fatal("the trace has no recovered event")
	}
	if recovered > 120 {
		t.Fatalf("the recovery took %.0f s; want it inside two minutes of the regroup", recovered)
	}
}

// TestPlayAcceptsPartyRez: a dead character answers a party member's resurrect offer and goes on with the fight it
// was in; it never releases.
func TestPlayAcceptsPartyRez(t *testing.T) {
	ticks := 0
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks != 2 {
				return
			}
			f.SelfPhase = PhaseDead
			f.Offer = &RezOffer{By: "Bottwo"} // the healer bot
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)

	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want the run clear after the rez", res.Stop, res.Clear)
	}
	if !rig.fake.Rezzed {
		t.Fatal("the party member's offer was never accepted")
	}
	if rig.fake.Released {
		t.Fatal("the character released although a party member could raise it")
	}
	if res.Summary.Deaths != 1 {
		t.Fatalf("deaths = %d; want 1", res.Summary.Deaths)
	}
	if n := strings.Count(strings.Join(res.States, " "), "FIGHT"); n < 2 {
		t.Fatalf("the fight state came %d times; want the fight resumed (states %s)", n, strings.Join(res.States, " "))
	}
}

// TestPlayRefusesStrangerRez: an offer from someone outside the party is declined, and the character releases when the
// wait is up.
func TestPlayRefusesStrangerRez(t *testing.T) {
	ticks := 0
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks != 3 {
				return
			}
			f.SelfPhase = PhaseDead
			f.Offer = &RezOffer{By: "Stranger"}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)

	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want the run clear after its ghost walk", res.Stop, res.Clear)
	}
	if rig.fake.Declined == 0 {
		t.Fatal("the stranger's offer was never declined")
	}
	if rig.fake.Rezzed {
		t.Fatal("the stranger's offer was accepted")
	}
	if !rig.fake.Released {
		t.Fatal("the character never released after the stranger's offer")
	}
	if res.Summary.DurationS < 30 {
		t.Fatalf("the run lasted %.0f s; want at least the 30 s rez wait", res.Summary.DurationS)
	}
}

// TestPlayLootsOwnCorpses: after a fight the character loots the corpses it may loot within 30 yd and leaves the rest:
// a corpse it may not loot is tried once and skipped, and one out of reach is never opened.
func TestPlayLootsOwnCorpses(t *testing.T) {
	near, far, theirs := fightGUID(1), fightGUID(2), fightGUID(3)
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: near, Entry: 11320, Pos: Vec3{38, 8, 0}, Dead: true, HP: 0})
		f.AddUnit(Unit{GUID: theirs, Entry: 11320, Pos: Vec3{40, 10, 0}, Dead: true, HP: 0})
		f.AddUnit(Unit{GUID: far, Entry: 11320, Pos: Vec3{200, 8, 0}, Dead: true, HP: 0})
		f.NoLoot[theirs] = true
		f.SpawnBosses()
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	if len(rig.fake.Looted) == 0 || rig.fake.Looted[0] != near {
		t.Fatalf("looted = %v; want the near corpse it may loot", rig.fake.Looted)
	}
	for _, g := range rig.fake.Looted {
		if g == far {
			t.Fatalf("looted = %v; the corpse 200 yd away was opened", rig.fake.Looted)
		}
	}
	if len(rig.fake.LootRefused) != 1 || rig.fake.LootRefused[0] != theirs {
		t.Fatalf("refused = %v; want the corpse it may not loot tried once", rig.fake.LootRefused)
	}
	if !strings.Contains(strings.Join(res.States, " "), "LOOT") {
		t.Fatalf("states = %q; want the loot state", strings.Join(res.States, " "))
	}
}

// TestPlayGreedOnRoll: a corpse with a roll open is not skipped; the character greeds every item (§3.7, D-9). The vote
// is the port's own, as the live adapter fills the loot window (lootTarget and voteRolls): the run's decision is that
// it opens the corpse holding the roll.
func TestPlayGreedOnRoll(t *testing.T) {
	roll := fightGUID(1)
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: roll, Entry: 11320, Pos: Vec3{38, 8, 0}, Dead: true, HP: 0})
		f.Rolls[roll] = []string{"item-a", "item-b"}
		f.SpawnBosses()
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	if len(rig.fake.Looted) == 0 || rig.fake.Looted[0] != roll {
		t.Fatalf("looted = %v; want the corpse with the open roll", rig.fake.Looted)
	}
	if len(rig.fake.Votes) != 2 {
		t.Fatalf("votes = %v; want greed on both items", rig.fake.Votes)
	}
	for _, v := range rig.fake.Votes {
		if v.Vote != "greed" || v.Corpse != roll {
			t.Fatalf("votes = %v; want greed on the corpse's two items", rig.fake.Votes)
		}
	}
}

// TestPlayWipeDuringRezWaitCounts: the character dies first and the bots die while it waits for a rez, then it stands
// up before the recovery reads the roster. It was still a wipe (all five down at once) and spends the budget.
func TestPlayWipeDuringRezWaitCounts(t *testing.T) {
	ticks, polls := 0, 0
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks == 2 {
				f.SelfPhase = PhaseDead
			}
		}
		f.OnRezPoll = func(f *PlayFake) {
			polls++
			if polls == 3 {
				for _, b := range f.GoldenOwner.Bots {
					b.Dead = true
				}
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Summary.Wipes != 1 {
		t.Fatalf("wipes = %d; want 1 (stop %q, states %s)", res.Summary.Wipes, res.Stop, strings.Join(res.States, " "))
	}
}

// ghostPathRig is a fight rig whose agent dies in the fight and, with RezHold short enough to release, walks its ghost
// back: path answers the ghost's route.
func ghostPathRig(t *testing.T, path func(from, to Vec3) navmesh.Route) *playRig {
	t.Helper()
	ticks := 0
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks == 2 {
				f.SelfPhase = PhaseDead
			}
		}
		f.PathFunc = path
	})
	rig.cfg.Out = t.TempDir()
	rig.cfg.Limits.RezHold = 40 * time.Second
	return rig
}

// TestPlayGhostWalkReplansPartialRoute: the navmesh routes to the mesh's edge and answers a partial route from the
// graveyard; the ghost walks to its end and the walk is replanned from there, and the run reaches the portal.
func TestPlayGhostWalkReplansPartialRoute(t *testing.T) {
	portal := Vec3{100, 0, 0}
	ghostRoutes := 0
	rig := ghostPathRig(t, func(from, to Vec3) navmesh.Route {
		if to == portal && dist3(from, to) > 20 {
			ghostRoutes++
			if ghostRoutes == 1 {
				mid := Vec3{from[0] - 15, from[1], from[2]}
				return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, mid}, Start: from, End: mid}
			}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Start: from, End: to}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want the partial route replanned and the run clear\n%s",
			res.Stop, res.Clear, strings.Join(res.States, " "))
	}
	if ghostRoutes != 2 {
		t.Fatalf("the ghost's route was planned %d times; want the partial one and the replan", ghostRoutes)
	}
}

// TestPlayGhostWalkGivesUpWithoutProgress: a partial route that ends no nearer the portal is a route that cannot get
// there: the run stops recover:path and the trace says where and how far.
func TestPlayGhostWalkGivesUpWithoutProgress(t *testing.T) {
	portal := Vec3{100, 0, 0}
	ghostRoutes := 0
	rig := ghostPathRig(t, func(from, to Vec3) navmesh.Route {
		if to == portal && dist3(from, to) > 20 {
			ghostRoutes++
			return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, from}, Start: from, End: from}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Start: from, End: to}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "recover:path" {
		t.Fatalf("stop = %q; want recover:path", res.Stop)
	}
	if ghostRoutes != 1 {
		t.Fatalf("the ghost's route was planned %d times; want one try before giving up", ghostRoutes)
	}
	tf, err := trace.Read(res.Trace)
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	found := false
	for _, ev := range tf.Events {
		if ev.Ev == "ghost_path_failed" {
			found = true
		}
	}
	if !found {
		t.Fatal("the trace has no ghost_path_failed event")
	}
}

// TestPlayOwnDeathWaitsForHealerAfterFight: with the healer alive and the party still in combat, the dead character
// does not release on the plain Rez clock; the healer's offer is taken.
func TestPlayOwnDeathWaitsForHealerAfterFight(t *testing.T) {
	var deadAt time.Time
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			if deadAt.IsZero() {
				deadAt = f.Clock.Now()
				f.SelfPhase = PhaseDead
			}
		}
		f.OnRezPoll = func(f *PlayFake) {
			if f.SelfPhase != PhaseDead || f.Offer != nil {
				return
			}
			if deadAt.IsZero() || f.Clock.Now().Sub(deadAt) < 70*time.Second {
				return
			}
			f.Offer = &RezOffer{By: "Bottwo"}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !rig.fake.Rezzed {
		t.Fatalf("the healer's offer was never taken (stop %q)", res.Stop)
	}
	if rig.fake.Released {
		t.Fatal("the character released although the healer stood alive and offered")
	}
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want clear", res.Stop, res.Clear)
	}
}

// TestPlayOwnDeathReleasesWhenHealerDead: with the healer down there is nobody to wait for, so the plain Rez clock
// releases the character.
func TestPlayOwnDeathReleasesWhenHealerDead(t *testing.T) {
	ticks := 0
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.GoldenOwner.Bots[1].Dead = true
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks == 2 {
				f.SelfPhase = PhaseDead
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !rig.fake.Released {
		t.Fatalf("the character never released with no healer up (stop %q)", res.Stop)
	}
	if rig.fake.Rezzed {
		t.Fatal("a resurrect was taken with the healer down")
	}
}

// TestPlayBotRezByHealerSkipsWhispers: a bot down after the fight, the healer alive and out of combat, is raised by
// the module's healer within BotRez; the run sends no whisper for it.
func TestPlayBotRezByHealerSkipsWhispers(t *testing.T) {
	ticks := 0
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks == 2 && f.GoldenOwner.Bots[3] != nil && !f.GoldenOwner.Bots[3].Dead {
				f.GoldenOwner.Bots[3].Dead = true
				f.Clock.After(30*time.Second, func() { f.GoldenOwner.Bots[3].Dead = false })
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want clear", res.Stop, res.Clear)
	}
	if whispers := playWhispers(rig.fake); len(whispers) != 0 {
		t.Fatalf("whispers = %v; want none while the healer raises the bot itself", whispers)
	}
}

// TestPlayWipeFollowsAndSummonsFarRevivedBots: after a wipe, bots that revive alive but far away (or on another map,
// including one whose summon is on cooldown) are told to follow and summoned so recovery finishes instead of timing out
// wipe-unrecovered (9b).
func TestPlayWipeFollowsAndSummonsFarRevivedBots(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.NoAnswer["botthree"] = true
		f.NoAnswer["botfour"] = true
		f.ReviveRefuse["botthree"] = "in-combat" // the module cannot raise them: they revive by the script below
		f.ReviveRefuse["botfour"] = "in-combat"
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			playWipe(f)
			// Both bots revive alive outside the instance 25 s later; Botthree's summon is on cooldown for 40 s.
			f.Clock.After(25*time.Second, func() {
				b3 := f.GoldenOwner.Bots[2]
				b3.Dead, b3.Ghost, b3.Map = false, false, f.Route.Portal.Map
				b3.SummonCooldownUntil = f.Clock.Now().Add(40 * time.Second)
				f.BotPos["botthree"] = Vec3{200, 0, 0}

				b4 := f.GoldenOwner.Bots[3]
				b4.Dead, b4.Ghost, b4.Map = false, false, f.Route.Portal.Map
				f.BotPos["botfour"] = Vec3{200, 0, 0}
			})
		}
	})
	rig.cfg.Limits.SummonWait = 45 * time.Second
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want clear after following and summoning far revived bots", res.Stop, res.Clear)
	}
	if _, ok := rig.fake.Line(".bot follow Botfour"); !ok {
		t.Fatal("Botfour was never ordered to follow after reviving")
	}
	if _, ok := rig.fake.Line(".bot summon Botfour"); !ok {
		t.Fatal("Botfour was never summoned after reviving on another map")
	}
	if summons := rig.fake.Lines(".bot summon Botthree"); len(summons) != 2 {
		t.Fatalf("Botthree summons = %v; want 2 (cooldown refusal then retry)", summons)
	}
}

// TestPlayRecoverySummonsLiveBotsWhileOthersAreDead: the 2026-12-06 try 2 (PR #359): two bots are dead inside the
// instance and two live bots followed the leader out and wait at the portal on another map. The recovery raises the
// dead two and fetches the live two (follow, then summon) without waiting ten minutes on any of them.
func TestPlayRecoverySummonsLiveBotsWhileOthersAreDead(t *testing.T) {
	wiped := false
	portal := playFightPlan().Portal.Map
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			// The leader and two bots died; the tank and the rogue followed it out and stand at the portal outside.
			f.SelfPhase = PhaseDead
			f.GoldenOwner.Bots[1].Dead = true // the healer
			f.GoldenOwner.Bots[2].Dead = true // dps1
			for _, i := range []int{0, 3} {
				b := f.GoldenOwner.Bots[i]
				// They stand at the portal and do not follow the leader back in (the fake's enter moves every
				// follower): only the recovery's own follow and summon bring them.
				b.Dead, b.Ghost, b.Map, b.Move = false, false, portal, "stay"
				f.BotPos[strings.ToLower(b.Name)] = Vec3{200, 0, 0}
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want the recovery to summon the live bots and finish", res.Stop, res.Clear)
	}
	if revives := rig.fake.Lines(".bot revive"); len(revives) != 2 {
		t.Fatalf("revive lines = %v; want the two dead bots raised", revives)
	}
	for _, name := range []string{"Botone", "Botfour"} {
		if _, ok := rig.fake.Line(".bot summon " + name); !ok {
			t.Fatalf("%s was never summoned while the dead members were still down", name)
		}
	}
	if waits := playTraceEvents(t, res, "recover_wait"); len(waits) != 0 {
		t.Fatalf("recover_wait came %d time(s); want the live bots fetched at once, not waited on", len(waits))
	}
}

// TestPlayRecoveryRetriesARefusedRaise: the module refuses the first raise in combat (the leader re-entered while
// something still had the party), and the whispers cannot raise that bot here (NoAnswer). The recovery tries the
// raise again on the summons' own spacing instead of spending the member on the whisper fallback, and the retry
// succeeds, so no ten-minute wipe-unrecovered follows a refusal that passes.
func TestPlayRecoveryRetriesARefusedRaise(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.ReviveRefuseOnce["bottwo"] = "in-combat"
		f.NoAnswer["bottwo"] = true // only the retried raise can bring this one back
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			playWipe(f)
			// The fight ends a minute after the wipe: the hostiles die, so the party is out of combat for the retry.
			f.Clock.After(time.Minute, func() {
				for i := range f.units {
					if !f.units[i].Friendly {
						f.units[i].Dead, f.units[i].Target, f.units[i].Combat = true, wire.GUID{}, false
					}
				}
			})
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want the retried raise to recover the party (states %s)",
			res.Stop, res.Clear, strings.Join(res.States, " "))
	}
	if revives := rig.fake.Lines(".bot revive Bottwo"); len(revives) != 2 {
		t.Fatalf("revive lines for the healer = %v; want the refused one and its retry", revives)
	}
	if refused := playTraceEvents(t, res, "bot_revive_refused"); len(refused) != 1 {
		t.Fatalf("bot_revive_refused came %d time(s); want the one refusal the retry passed", len(refused))
	}
	if raised := playTraceEvents(t, res, "bot_revive"); len(raised) != 4 {
		t.Fatalf("bot_revive came %d time(s); want all four bots raised", len(raised))
	}
}

// TestPlayRecoveryDropsHereWhenTheModuleRefusesIt: a regroup summoned that bot moments ago, so the module refuses
// `here` on its summon stamp. The raise itself still stands: the retry drops `here`, the bot is raised where it
// stands, and the live-bot follow/summon path brings it to the leader.
func TestPlayRecoveryDropsHereWhenTheModuleRefusesIt(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.ReviveHereRefuse["botthree"] = "on-cooldown"
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			playWipe(f)
			f.BotPos["botthree"] = Vec3{5000, 5000, 0}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want the here-less raise and the follow to recover the party",
			res.Stop, res.Clear)
	}
	revives := rig.fake.Lines(".bot revive Botthree")
	if len(revives) != 2 {
		t.Fatalf("revive lines for the dps = %v; want the refused `here` and the retry without it", revives)
	}
	if !strings.HasSuffix(revives[0].Line, " here") {
		t.Fatalf("the first revive %q; want it to ask for `here` first", revives[0].Line)
	}
	if strings.HasSuffix(revives[1].Line, " here") {
		t.Fatalf("the retried revive %q; want it without `here`", revives[1].Line)
	}
	if dropped := playTraceEvents(t, res, "bot_revive_no_here"); len(dropped) != 1 {
		t.Fatalf("bot_revive_no_here came %d time(s); want the one retry that dropped `here`", len(dropped))
	}
	if _, ok := rig.fake.Line(".bot follow Botthree"); !ok {
		t.Fatal("the bot raised without `here` was never followed to the leader")
	}
}

// TestPlayRecoveryWhispersOnlyARefusedRaise: a wipe's roster can lag (the fake freezes it as a server that pushed
// nothing): the raised bots still read as dead, and only the member whose raise the module refused and will not take
// is whispered. The raise that came through is never claimed by the corpse-run fallback, which would leave a live bot
// a ghost at its body.
func TestPlayRecoveryWhispersOnlyARefusedRaise(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.ReviveRefuse["botfour"] = "unknown-verb" // a module without the verb: the fallback's set
		f.NoAnswer["botfour"] = true               // its whispers do nothing, so the recovery runs out
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			playWipe(f)
			f.FreezeRoster()
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "wipe-unrecovered" {
		t.Fatalf("stop = %q; want wipe-unrecovered for the one bot the module will not raise", res.Stop)
	}
	if raised := playTraceEvents(t, res, "bot_revive"); len(raised) != 3 {
		t.Fatalf("bot_revive came %d time(s); want the three raises the module took", len(raised))
	}
	whispers := playWhispers(rig.fake)
	if len(whispers) != 2 {
		t.Fatalf("whispers = %v; want the refused bot's release and corpse run only", whispers)
	}
	for _, w := range whispers {
		if !strings.Contains(w.Line, "Botfour") {
			t.Fatalf("whisper %q went to a bot whose raise came through", w.Line)
		}
	}
	if gap := whispers[1].At.Sub(whispers[0].At); gap < rig.cfg.Limits.CorpseWord {
		t.Fatalf("the two whispers came %v apart; want the corpse word's gap", gap)
	}
}

// runSpentRaise runs a recovery in which the module refuses the healer's raise with code every time and its whispers
// do nothing: the raise is spent (at once, or after its own tries) and the whisper fallback runs the recovery out.
func runSpentRaise(t *testing.T, code string) (*Result, *playRig) {
	t.Helper()
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.ReviveRefuse["botfour"] = code
		f.NoAnswer["botfour"] = true
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			playWipe(f)
			f.FreezeRoster()
		}
	})
	rig.cfg.Out = t.TempDir()
	return Play(context.Background(), rig.route, rig.ports, rig.cfg), rig
}

// TestPlayReviveErrorSaysWhyTheRunStopped: a raise that fails with an error that is no refusal and no lost link stops
// the run as `revive`, and the trace says which bot, whether it was the `here` form, and the error.
func TestPlayReviveErrorSaysWhyTheRunStopped(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.ReviveError["botfour"] = "line gate says no"
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			playWipe(f)
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "revive" {
		t.Fatalf("stop = %q; want revive", res.Stop)
	}
	evs := playTraceEvents(t, res, "bot_revive_error")
	if len(evs) != 1 {
		t.Fatalf("bot_revive_error came %d time(s); want one", len(evs))
	}
	if !strings.Contains(fmt.Sprint(evs[0]), "line gate says no") {
		t.Fatalf("bot_revive_error %v; want the error text", evs[0])
	}
}

// TestPlayRecoveryTakesAnInRunRefusalAsSpent: `in-run` is the module's permission verdict on a bot a .tb run drives, so
// no retry passes it: the one refused line is the raise, and the whispers are the fallback at once.
func TestPlayRecoveryTakesAnInRunRefusalAsSpent(t *testing.T) {
	res, rig := runSpentRaise(t, "in-run")
	if res.Stop != "wipe-unrecovered" {
		t.Fatalf("stop = %q; want wipe-unrecovered for the bot the module will not raise", res.Stop)
	}
	if revives := rig.fake.Lines(".bot revive Botfour"); len(revives) != 1 {
		t.Fatalf("revive lines for the refused bot = %v; want the one refused line and no retry", revives)
	}
	whispers := playWhispers(rig.fake)
	if len(whispers) != 2 {
		t.Fatalf("whispers = %v; want the refused bot's release and corpse run", whispers)
	}
	for _, w := range whispers {
		if !strings.Contains(w.Line, "Botfour") {
			t.Fatalf("whisper %q went to a bot whose raise came through", w.Line)
		}
	}
}

// TestPlayRecoveryTriesATransientRefusalThreeTimes: `teleporting` and `requester-dead` can pass in a moment, so the raise
// is tried raiseTries times on the summons' spacing, then spent: three revive lines, then the whisper fallback.
func TestPlayRecoveryTriesATransientRefusalThreeTimes(t *testing.T) {
	for _, code := range []string{"teleporting", "requester-dead"} {
		t.Run(code, func(t *testing.T) {
			res, rig := runSpentRaise(t, code)
			if res.Stop != "wipe-unrecovered" {
				t.Fatalf("stop = %q; want wipe-unrecovered for the bot the module keeps refusing", res.Stop)
			}
			revives := rig.fake.Lines(".bot revive Botfour")
			if len(revives) != raiseTries {
				t.Fatalf("revive lines for the refused bot = %v; want exactly %d tries, then spent", revives, raiseTries)
			}
			for i := 1; i < len(revives); i++ {
				if gap := revives[i].At.Sub(revives[i-1].At); gap < summonRetryEvery {
					t.Fatalf("revive tries came %v apart; want the summons' %v spacing", gap, summonRetryEvery)
				}
			}
			if whispers := playWhispers(rig.fake); len(whispers) != 2 {
				t.Fatalf("whispers = %v; want the spent bot's release and corpse run after the tries", whispers)
			}
		})
	}
}

// TestPlayRecoveryNoReplyTriesSpentTakeTheWhisperFallback: a party bot whose raise gets no module reply raiseTries
// times is spent and refused, so the whisper fallback takes it (a release and a corpse run) instead of leaving it to
// wait for wipe-unrecovered.
func TestPlayRecoveryNoReplyTriesSpentTakeTheWhisperFallback(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.ReviveNoReply = 1000 // every raise line goes out and no answer ever comes back
		f.NoAnswer["botfour"] = true
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			playWipe(f)
			f.FreezeRoster()
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "wipe-unrecovered" {
		t.Fatalf("stop = %q; want wipe-unrecovered once the fallback ran out", res.Stop)
	}
	if revives := rig.fake.Lines(".bot revive Botfour"); len(revives) != raiseTries {
		t.Fatalf("revive lines for the silent bot = %v; want exactly %d tries", revives, raiseTries)
	}
	var forBot int
	for _, w := range playWhispers(rig.fake) {
		if strings.Contains(w.Line, "Botfour") {
			forBot++
		}
	}
	if forBot != 2 {
		t.Fatalf("whispers for the silent bot = %d; want its release and corpse run after the spent tries", forBot)
	}
}

// TestPlayRecoveryGivesASameMapLiveBotTheWalk: a live member far away on the leader's own map can walk to it, so the
// recovery gives its follow the regroup path's own window (the summon's 90 s) before it summons it; a member on
// another map cannot walk across and is summoned at once.
func TestPlayRecoveryGivesASameMapLiveBotTheWalk(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			// The healer and dps1 died; the tank and dps2 are alive far away on the leader's own map.
			f.SelfPhase = PhaseDead
			f.GoldenOwner.Bots[1].Dead = true
			f.GoldenOwner.Bots[2].Dead = true
			for _, i := range []int{0, 3} {
				b := f.GoldenOwner.Bots[i]
				b.Dead, b.Ghost, b.Move = false, false, "stay"
				key := strings.ToLower(b.Name)
				f.Stuck[key] = true // the follow alone does not move them yet
				f.BotPos[key] = Vec3{f.SelfPos[0] + 150, f.SelfPos[1], f.SelfPos[2]}
			}
			// By 200 s they have walked back to the leader's side.
			f.Clock.After(200*time.Second, func() {
				for _, i := range []int{0, 3} {
					key := strings.ToLower(f.GoldenOwner.Bots[i].Name)
					delete(f.Stuck, key)
					f.Moved[key] = true
				}
			})
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want the walked-back members found at the leader's side",
			res.Stop, res.Clear)
	}
	window := DefaultPlayLimits().SummonAt
	for _, name := range []string{"Botone", "Botfour"} {
		follow, okFollow := rig.fake.Line(".bot follow " + name)
		if !okFollow {
			t.Fatalf("%s was never followed", name)
		}
		if summon, ok := rig.fake.Line(".bot summon " + name); ok {
			if gap := summon.At.Sub(follow.At); gap < window {
				t.Fatalf("%s was summoned %v after its follow; want the walk's %v first", name, gap, window)
			}
		}
	}
}

// TestPlayRecoverySummonsAnOtherMapLiveBotAtOnce: a live member on another map cannot walk across to the leader, so the
// recovery does not give its follow the 90 s walk: it is summoned as soon as the follow has been sent.
func TestPlayRecoverySummonsAnOtherMapLiveBotAtOnce(t *testing.T) {
	wiped := false
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.OnFightTick = func(f *PlayFake) {
			if wiped {
				return
			}
			wiped = true
			// The healer and dps1 died; the tank and dps2 are alive on another map, out of the leader's reach.
			f.SelfPhase = PhaseDead
			f.GoldenOwner.Bots[1].Dead = true
			f.GoldenOwner.Bots[2].Dead = true
			for _, i := range []int{0, 3} {
				b := f.GoldenOwner.Bots[i]
				b.Dead, b.Ghost, b.Move = false, false, "stay"
				b.Map = f.GoldenOwner.SelfMap + 1
				key := strings.ToLower(b.Name)
				f.Stuck[key] = true
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want the other-map members summoned to the leader's side",
			res.Stop, res.Clear)
	}
	window := DefaultPlayLimits().SummonAt
	for _, name := range []string{"Botone", "Botfour"} {
		follow, okFollow := rig.fake.Line(".bot follow " + name)
		if !okFollow {
			t.Fatalf("%s was never followed", name)
		}
		summon, ok := rig.fake.Line(".bot summon " + name)
		if !ok {
			t.Fatalf("%s was never summoned; want the other-map member summoned at once", name)
		}
		if gap := summon.At.Sub(follow.At); gap >= window {
			t.Fatalf("%s was summoned %v after its follow; want it at once, not after the %v walk", name, gap, window)
		}
	}
}

// TestPlayLootErrorRetriesOnceAndContinues: a transient or persistent non-ErrCannotLoot loot failure retries once and
// goes on to the remaining corpses instead of stopping the run "loot" (9d).
func TestPlayLootErrorRetriesOnceAndContinues(t *testing.T) {
	first, second := fightGUID(1), fightGUID(2)
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: first, Entry: 11320, Pos: Vec3{38, 8, 0}, Dead: true, HP: 0})
		f.AddUnit(Unit{GUID: second, Entry: 11320, Pos: Vec3{40, 10, 0}, Dead: true, HP: 0})
		f.LootFail = map[wire.GUID]int{first: 1, second: 5}
		f.SpawnBosses()
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" || !res.Clear {
		t.Fatalf("stop = %q clear = %v; want clear (loot errors must be non-fatal)", res.Stop, res.Clear)
	}
	lootedFirst := false
	for _, g := range rig.fake.Looted {
		if g == first {
			lootedFirst = true
		}
	}
	if !lootedFirst {
		t.Fatalf("looted = %v; want first corpse looted after one retry", rig.fake.Looted)
	}
}

// TestPlayOwnDeathReleaseSpendsTheRecoveryDeadline: the release's way back is one recovery, and it spends the wipe's
// own total deadline (#108 R9). A release revived alive outside, far from the portal, spends that whole budget on the
// first walk: the run stops `recover` there, with no entrance trigger and nothing sent to the bots, instead of walking
// each outside point for its own five minutes.
func TestPlayOwnDeathReleaseSpendsTheRecoveryDeadline(t *testing.T) {
	ticks, walks := 0, 0
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.ReleaseAlive = true
		f.Graveyard = Vec3{5000, 0, 0} // far enough that the first walk alone outlasts the recovery
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if f.Released {
				walks++
			}
		}
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			switch ticks {
			case 1:
				f.GoldenOwner.Bots[1].Dead = true // the healer falls first: nobody is left to raise the leader
			case 2:
				f.SelfPhase = PhaseDead
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	rig.cfg.Limits.Recover = 2 * time.Second
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !rig.fake.Released {
		t.Fatalf("the character never released (stop %q)", res.Stop)
	}
	if res.Stop != "recover" {
		t.Fatalf("stop = %q; want recover: the release's recovery spent its budget on the walk", res.Stop)
	}
	if evs := playTraceEvents(t, res, "revived_outside"); len(evs) != 1 {
		t.Fatalf("revived_outside events = %v; want one: the release revived the leader alive outside", evs)
	}
	if walks == 0 {
		t.Fatal("the character never walked back; want the walk the deadline cut off")
	}
	if rig.fake.Triggers != 1 {
		t.Fatalf("triggers = %d; want the entry alone: nothing may be sent after the recovery's deadline", rig.fake.Triggers)
	}
	if whispers := playWhispers(rig.fake); len(whispers) != 0 {
		t.Fatalf("whispers = %v; want none after the recovery's deadline", whispers)
	}
}
