package driver

// The revive walk back on the open-world map: the server revives the leader alive at the graveyard at half health, and
// the walk to the portal passes mobs that attack it. The round's rules (owner 2026-12-06): the leader rests at the
// graveyard before the walk and waits for the released party, a hostile that attacks the party is fought (the walk
// pauses and resumes from its hop), and one walk stops for at most three fights. Each case fails on the tree that
// walked through the mobs.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/forever/party"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

// reviveWalkRig is aliveReleaseRig without its second-tick death: the leader dies once inside (the release under
// test), and an outside fight is not cut short by the same script. onTick, when set, runs at the start of every fight
// tick (the walk back's fight included), after the rig's own death script.
func reviveWalkRig(t *testing.T, plan *dungeon.Plan, path func(from, to Vec3) navmesh.Route, mut func(*PlayFake), onTick func(*PlayFake)) *playRig {
	t.Helper()
	ticks := 0
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: fightGUID(1), Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: fightGUID(2), Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.ReleaseAlive = true
		if mut != nil {
			mut(f)
		}
		f.OnFightTick = func(f *PlayFake) {
			if !f.Released {
				ticks++
				if ticks == 2 {
					f.SelfPhase = PhaseDead
				}
			}
			if onTick != nil {
				onTick(f)
			}
		}
		// The fake answers units of every map; the instance's pack is not in the outside view, so it leaves with the
		// release.
		f.OnUnits = func(f *PlayFake) {
			if !f.Released {
				return
			}
			f.RemoveUnit(fightGUID(1))
			f.RemoveUnit(fightGUID(2))
		}
		if path != nil {
			f.PathFunc = path
		}
	})
	rig.cfg.Out = t.TempDir()
	rig.cfg.Limits.RezHold = 40 * time.Second
	return rig
}

// TestPlayAliveReleaseRestsAtTheGraveyard: the revived leader is below the walk's bars: the run waits for natural
// regeneration to them before the walk to the portal, and it walks back alone — the party still inside is not waited
// for (the rest ends as soon as the bars are met, not at its cap).
func TestPlayAliveReleaseRestsAtTheGraveyard(t *testing.T) {
	plan := playFightPlan()
	firstWalkHP := -1
	rested := 0
	rig := reviveWalkRig(t, plan, nil, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.SetSelfHP(500, 1000)
		f.OnRest = func(f *PlayFake) {
			rested++
			f.SetSelfHP(900, 1000)
		}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if firstWalkHP >= 0 || !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive {
				return
			}
			firstWalkHP = f.selfHP[0]
		}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if rested == 0 {
		t.Fatal("the leader never rested at the graveyard before the outside walk")
	}
	start := playTraceEvents(t, res, "revive_rest")
	if len(start) != 1 {
		t.Fatalf("revive_rest events = %d; want one", len(start))
	}
	end := playTraceEvents(t, res, "revive_rest_end")
	if len(end) != 1 {
		t.Fatalf("revive_rest_end events = %d; want one: the bars were met", len(end))
	}
	if waited := time.Duration(end[0].T-start[0].T) * time.Millisecond; waited > 5*time.Second {
		t.Fatalf("the rest lasted %s with the party still inside; want it to walk back alone, not wait for the party", waited)
	}
	if firstWalkHP < 900 {
		t.Fatalf("the first outside walk started at %d/1000 health; want the rest's 90 per cent first", firstWalkHP)
	}
}

// TestPlayAliveReleaseFightsAnAttackerAndWalksOn: a mob that attacks the party after the bridge is fought where it
// stands; the walk goes on from its hop and the entrance is still taken.
func TestPlayAliveReleaseFightsAnAttackerAndWalksOn(t *testing.T) {
	plan := playFightPlan()
	bridge := Vec3{115, 0, 0}
	mid := Vec3{90, 0, 0}
	plan.OutsideRoute = []dungeon.Point{{X: 115}}
	portal := Vec3{100, 0, 0}
	attacker := fightGUID(41)
	added, resumed := false, false
	rig := reviveWalkRig(t, plan, func(from, to Vec3) navmesh.Route {
		if to == bridge && f1(from, to) > 2 {
			return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, bridge}, Start: from, End: bridge}
		}
		if to == portal {
			return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, mid, portal}, Corners: 3, Start: from, End: portal}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Corners: 2, Start: from, End: to}
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive {
				return
			}
			if added {
				// The hop after the fight is the walk's own resume: it goes on to the portal.
				if u, ok := rigUnit(f, attacker); ok && u.Dead && dist3(to, portal) <= 0.5 {
					resumed = true
				}
				return
			}
			if dist3(to, mid) > 0.5 {
				return
			}
			f.AddUnit(Unit{GUID: attacker, Entry: 900, Pos: mid, Target: f.selfGUID})
			added = true
		}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !added {
		t.Fatal("the walk never reached the hop before the portal, so no attacker was scripted")
	}
	if u, ok := rig.fake.UnitOf(900); !ok || !u.Dead {
		t.Fatalf("the attacker = %+v; want it fought and killed before the walk went on", u)
	}
	if evs := playTraceEvents(t, res, "revive_fight"); len(evs) != 1 {
		t.Fatalf("revive_fight events = %d; want one", len(evs))
	}
	if strings.HasPrefix(res.Stop, "revive walk: fights spent") || res.Stop == "revive walk: leader died" {
		t.Fatalf("stop = %q; want the walk to go on after the fight", res.Stop)
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken after the fight", rig.fake.Triggers)
	}
	if !resumed {
		t.Fatal("the walk did not resume from the hop after the fight")
	}
}

// TestPlayAliveReleaseStopsAfterThreeFights: the fourth hostile on the same walk is not fought: three fights that
// each went badly (the leader ended them below half health) have spent the cap, and the next one stops the run with
// its own reason and both counts instead of grinding through the open world.
func TestPlayAliveReleaseStopsAfterThreeFights(t *testing.T) {
	plan := playFightPlan()
	bridge := Vec3{180, 0, 0}
	plan.OutsideRoute = []dungeon.Point{{X: 180}}
	portal := Vec3{100, 0, 0}
	var added []wire.GUID
	rig := reviveWalkRig(t, plan, func(from, to Vec3) navmesh.Route {
		if to == bridge && f1(from, to) > 2 {
			return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, bridge}, Start: from, End: bridge}
		}
		pts := []Vec3{from}
		for x := float32(int(from[0]) - 10); x > to[0]; x -= 10 {
			pts = append(pts, Vec3{x, from[1], from[2]})
		}
		pts = append(pts, to)
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: pts, Corners: len(pts), Start: from, End: to}
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{200, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive {
				return
			}
			if len(added) == 0 && dist3(f.SelfPos, bridge) > 2 {
				return
			}
			if len(added) > 0 {
				if u, ok := rigUnit(f, added[len(added)-1]); !ok || !u.Dead {
					return // the fight in hand is still on
				}
			}
			g := fightGUID(uint64(50 + len(added)))
			f.AddUnit(Unit{GUID: g, Entry: uint32(910 + len(added)), Pos: f.SelfPos, Target: f.selfGUID})
			added = append(added, g)
		}
	}, func(f *PlayFake) {
		if f.Released {
			f.SetSelfHP(400, 1000) // every fight ends below PlayReviveFightHP: all three count
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if len(added) < 4 {
		t.Fatalf("the walk met %d attackers; want four scripted", len(added))
	}
	if evs := playTraceEvents(t, res, "revive_fight"); len(evs) != 3 {
		t.Fatalf("revive_fight events = %d; want the cap's three", len(evs))
	}
	if evs := playTraceEvents(t, res, "revive_fight_counted"); len(evs) != 3 {
		t.Fatalf("revive_fight_counted events = %d; want three", len(evs))
	}
	if evs := playTraceEvents(t, res, "revive_fight_cap"); len(evs) != 1 {
		t.Fatalf("revive_fight_cap events = %d; want one", len(evs))
	}
	if res.Stop != "revive walk: fights spent: 3 counted of 3" {
		t.Fatalf("stop = %q; want revive walk: fights spent: 3 counted of 3", res.Stop)
	}
	if dist3(rig.fake.SelfPos, portal) < 1 {
		t.Fatal("the run reached the portal although the walk was capped")
	}
}

// TestPlayWalkBackFightIgnoresDownedParty: two bots are down inside the instance while the leader fights a hostile
// on the walk back. The fight is the walk's, not the instance's: it ends as a win when the hostile dies and the walk
// resumes to the entrance, without the party's recovery. The run stops here on the wipe those two bots would cost
// after the map change (they do not answer the corpse run), which is exactly why the walk must reach the entrance.
func TestPlayWalkBackFightIgnoresDownedParty(t *testing.T) {
	plan := playFightPlan()
	bridge := Vec3{115, 0, 0}
	mid := Vec3{90, 0, 0}
	plan.OutsideRoute = []dungeon.Point{{X: 115}}
	portal := Vec3{100, 0, 0}
	attacker := fightGUID(41)
	added, downed := false, false
	rig := reviveWalkRig(t, plan, func(from, to Vec3) navmesh.Route {
		if to == bridge && f1(from, to) > 2 {
			return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, bridge}, Start: from, End: bridge}
		}
		if to == portal {
			return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, mid, portal}, Corners: 3, Start: from, End: portal}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Corners: 2, Start: from, End: to}
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.NoAnswer[strings.ToLower(playBots[1])] = true
		f.NoAnswer[strings.ToLower(playBots[2])] = true
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive || added || dist3(to, mid) > 0.5 {
				return
			}
			f.AddUnit(Unit{GUID: attacker, Entry: 900, Pos: mid, Target: f.selfGUID})
			added = true
		}
	}, func(f *PlayFake) {
		if !f.Released || downed {
			return
		}
		// The instance's fight left two bots down inside; the walk-back fight must ignore them.
		downed = true
		f.GoldenOwner.Bots[1].Dead = true
		f.GoldenOwner.Bots[2].Dead = true
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !added || !downed {
		t.Fatalf("the walk-back fight was scripted: attacker %v, bots down %v", added, downed)
	}
	fights := playTraceEvents(t, res, "revive_fight")
	if len(fights) != 1 {
		t.Fatalf("revive_fight events = %d; want one", len(fights))
	}
	entered := playTraceEvents(t, res, "ghost_enter")
	if len(entered) != 1 {
		t.Fatalf("ghost_enter events = %d; want the walk to resume and take the entrance once (stop %q)", len(entered), res.Stop)
	}
	if entered[0].T < fights[0].T {
		t.Fatalf("the entrance was taken before the walk-back fight ended (fight t=%d, enter t=%d)", fights[0].T, entered[0].T)
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken after the downed party was ignored (stop %q)", rig.fake.Triggers, res.Stop)
	}
}

// TestPlayWalkBackFightKeepsTheInstancePull: the leader died in the instance's fight, its pack's set and group are
// still the pull's when the outside walk's fight runs. That fight must neither mark the instance's pack pulled nor
// leave the run unable to see the fight inside: after it, the group is unpulled and afterDeath resumes the fight.
func TestPlayWalkBackFightKeepsTheInstancePull(t *testing.T) {
	plan := playFightPlan()
	pack1, pack2 := fightGUID(1), fightGUID(2)
	outside := fightGUID(41)
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: pack1, Entry: 11320, Pos: Vec3{38, 8, 0}})
		f.AddUnit(Unit{GUID: pack2, Entry: 11319, Pos: Vec3{42, 12, 0}})
		f.SpawnBosses()
		f.ReleaseAlive = true
	})
	p := newPlayRun(rig.route, rig.ports, rig.cfg)
	p.refreshSelf()
	p.deadFrom = StateFight
	p.pack = 0
	p.pullSet = append(p.pullSet[:0], pack1, pack2)
	p.skull = pack1
	// The leader stands outside: the instance's pack is not in the view the walk's fight reads.
	rig.fake.RemoveUnit(pack1)
	rig.fake.RemoveUnit(pack2)
	u := Unit{GUID: outside, Entry: 900, Pos: Vec3{100, 0, 0}, Target: rig.fake.selfGUID}
	rig.fake.AddUnit(u)
	if !p.outsideFight(context.Background(), u) {
		t.Fatalf("the outside fight did not end as a win (stop %q)", p.stopReason)
	}
	if p.pulled[0] {
		t.Fatal("the instance's pack was marked pulled by the walk-back fight")
	}
	if p.pack != 0 {
		t.Fatalf("pack = %d; want the instance's group 0 kept", p.pack)
	}
	if len(p.pullSet) != 2 || p.pullSet[0] != pack1 || p.pullSet[1] != pack2 {
		t.Fatalf("pullSet = %v; want the instance's [%v %v] kept", p.pullSet, pack1, pack2)
	}
	if p.skull != pack1 {
		t.Fatalf("skull = %v; want the instance's %v kept", p.skull, pack1)
	}
	// Back inside: the pack turns on the party again, and afterDeath must find the fight still on.
	rig.fake.AddUnit(Unit{GUID: pack1, Entry: 11320, Pos: Vec3{38, 8, 0}, Target: rig.fake.selfGUID, HP: 100000, MaxHP: 100000})
	rig.fake.AddUnit(Unit{GUID: pack2, Entry: 11319, Pos: Vec3{42, 12, 0}, Target: rig.fake.selfGUID, HP: 100000, MaxHP: 100000})
	if next := p.afterDeath(); next != StateFight {
		t.Fatalf("afterDeath = %q; want FIGHT: the instance's fight is still on", next)
	}
}

// TestPlayWalkBackFightFollowsTheAdds: the walk-back fight starts from the one unit the leader met; two more units
// join and attack the party. Once the first is down the leader marks and attacks one of them instead of standing idle.
func TestPlayWalkBackFightFollowsTheAdds(t *testing.T) {
	first, addA, addB := fightGUID(41), fightGUID(42), fightGUID(43)
	rig := newPlayFightRig(t, playFightPlan(), func(f *PlayFake) {
		f.SpawnBosses()
		f.ReleaseAlive = true
	})
	p := newPlayRun(rig.route, rig.ports, rig.cfg)
	p.refreshSelf()
	p.deadFrom = StateFight
	self := rig.fake.selfGUID
	// The first unit dies on the first tick; the adds take several.
	u := Unit{GUID: first, Entry: 900, Pos: Vec3{100, 0, 0}, Target: self, HP: playHitPerTick, MaxHP: playHitPerTick}
	rig.fake.AddUnit(u)
	rig.fake.AddUnit(Unit{GUID: addA, Entry: 901, Pos: Vec3{102, 0, 0}, Target: self, HP: 6 * playHitPerTick, MaxHP: 6 * playHitPerTick})
	rig.fake.AddUnit(Unit{GUID: addB, Entry: 901, Pos: Vec3{104, 0, 0}, Target: self, HP: 6 * playHitPerTick, MaxHP: 6 * playHitPerTick})
	if !p.outsideFight(context.Background(), u) {
		t.Fatalf("the outside fight did not end as a win (stop %q)", p.stopReason)
	}
	var onAdd bool
	for _, m := range rig.fake.Marks {
		if m.Mark == party.MarkSkull && (m.Target == addA || m.Target == addB) {
			onAdd = true
		}
	}
	if !onAdd {
		t.Fatalf("marks = %v; want the skull on one of the adds once the first unit was down", rig.fake.Marks)
	}
}

// TestPlayWalkBackRestWaitsForMana: the leader's health is full but its pool is not: the graveyard wait reads the
// mana bar too (80 per cent) and walks only once regeneration brought it there.
func TestPlayWalkBackRestWaitsForMana(t *testing.T) {
	plan := playFightPlan()
	rig := reviveWalkRig(t, plan, nil, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.SetSelfHP(1000, 1000)
		f.SetSelfPower(0, 500, 1000)
		f.OnRest = func(f *PlayFake) {
			f.SetSelfHP(1000, 1000)
			f.Clock.After(20*time.Second, func() { f.SetSelfPower(0, 850, 1000) })
		}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	start := playTraceEvents(t, res, "revive_rest")
	end := playTraceEvents(t, res, "revive_rest_end")
	if len(start) != 1 || len(end) != 1 {
		t.Fatalf("revive_rest events = %d, revive_rest_end = %d; want the wait to end on the mana bar (stop %q)",
			len(start), len(end), res.Stop)
	}
	if waited := time.Duration(end[0].T-start[0].T) * time.Millisecond; waited < 19*time.Second {
		t.Fatalf("the wait lasted %s at full health with half a pool; want it to wait for 80 per cent mana", waited)
	}
	walk := playTraceEvents(t, res, "revive_walk_start")
	if len(walk) != 1 {
		t.Fatalf("revive_walk_start events = %d; want one with the bars the walk starts at", len(walk))
	}
	if mana, _ := walk[0].D["mana"].(float64); mana < 800 {
		t.Fatalf("revive_walk_start mana = %v; want the 850 the wait reached", walk[0].D["mana"])
	}
}

// TestPlayWalkBackRestCapsAtTwoMinutes: a pool that never reaches its bar does not hold the walk: the wait ends at
// the 120 s cap and the walk goes on with what regeneration brought.
func TestPlayWalkBackRestCapsAtTwoMinutes(t *testing.T) {
	plan := playFightPlan()
	rig := reviveWalkRig(t, plan, nil, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.SetSelfHP(1000, 1000)
		f.SetSelfPower(0, 500, 1000)
		f.OnRest = func(f *PlayFake) { f.SetSelfHP(1000, 1000) }
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	start := playTraceEvents(t, res, "revive_rest")
	timeout := playTraceEvents(t, res, "revive_rest_timeout")
	if len(start) != 1 || len(timeout) != 1 {
		t.Fatalf("revive_rest events = %d, revive_rest_timeout = %d; want one cap (stop %q)", len(start), len(timeout), res.Stop)
	}
	waited := time.Duration(timeout[0].T-start[0].T) * time.Millisecond
	if waited < 110*time.Second || waited > 130*time.Second {
		t.Fatalf("the rest's cap came at %s; want 120 s", waited)
	}
}

// TestPlayWalkBackWalkErrorNamesTheLeaderDeath: a walk segment that fails because the leader died outside stops
// `revive walk: leader died`, the walk's own named loss, not the generic recover the mover's error would give. The
// leader dies on both of its walks (the run retries the cycle once), so the named stop comes after the retry.
func TestPlayWalkBackWalkErrorNamesTheLeaderDeath(t *testing.T) {
	plan := playFightPlan()
	killed := 0
	rig := reviveWalkRig(t, plan, nil, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive {
				return
			}
			killed++
			f.SelfPhase = PhaseDead
		}
		f.WalkBlock = func(ctx context.Context) error {
			if f.Released {
				return errors.New("the walker lost the route")
			}
			return nil
		}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if killed == 0 {
		t.Fatal("the outside walk never began")
	}
	if res.Stop != "revive walk: leader died" {
		t.Fatalf("stop = %q; want revive walk: leader died (the leader's death is named before the walk's error)", res.Stop)
	}
}

// TestPlayWalkBackLeaderDeathRetriesTheCycleOnce: the leader dies on its first walk back and the run releases, rests
// and walks again instead of stopping. The second death stops the run with the named reason, and only one retry is
// made. Fails on the tree that stopped at the first death.
func TestPlayWalkBackLeaderDeathRetriesTheCycleOnce(t *testing.T) {
	plan := playFightPlan()
	killed := 0
	rig := reviveWalkRig(t, plan, nil, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive {
				return
			}
			killed++
			f.SelfPhase = PhaseDead
		}
		f.WalkBlock = func(ctx context.Context) error {
			if f.Released {
				return errors.New("the walker lost the route")
			}
			return nil
		}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "revive walk: leader died" {
		t.Fatalf("stop = %q; want revive walk: leader died after the second death", res.Stop)
	}
	if killed != 2 {
		t.Fatalf("the leader walked and died %d times; want 2 (one retry, then the named stop)", killed)
	}
	if n := len(playTraceEvents(t, res, "revive_retry")); n != 1 {
		t.Fatalf("revive_retry events = %d; want one", n)
	}
	if n := len(playTraceEvents(t, res, "revive_rest")); n != 2 {
		t.Fatalf("revive_rest events = %d; want the rest again before the second walk", n)
	}
}

// TestPlayWalkBackFullWipeRetriesTheCycleOnce: the same retry on the full wipe's own way into the recovery (the whole
// roster down in the fight, so the wipe is charged and released directly, with no dead wait): one wipe is spent, the
// leader dies on both walks, and the named stop comes after the second.
func TestPlayWalkBackFullWipeRetriesTheCycleOnce(t *testing.T) {
	plan := playFightPlan()
	killed, ticks := 0, 0
	rig := reviveWalkRig(t, plan, nil, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive {
				return
			}
			killed++
			f.SelfPhase = PhaseDead
		}
		f.WalkBlock = func(ctx context.Context) error {
			if f.Released {
				return errors.New("the walker lost the route")
			}
			return nil
		}
	}, func(f *PlayFake) {
		ticks++
		if ticks == 1 {
			for i := range f.GoldenOwner.Bots {
				f.GoldenOwner.Bots[i].Dead = true
			}
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "revive walk: leader died" {
		t.Fatalf("stop = %q; want revive walk: leader died after the second death", res.Stop)
	}
	if killed != 2 {
		t.Fatalf("the leader walked and died %d times; want 2 (one retry, then the named stop)", killed)
	}
	if n := len(playTraceEvents(t, res, "wipe")); n != 1 {
		t.Fatalf("wipe events = %d; want one: the retry is not a second wipe", n)
	}
	if n := len(playTraceEvents(t, res, "revive_retry")); n != 1 {
		t.Fatalf("revive_retry events = %d; want one", n)
	}
}

// TestPlayWalkBackLeaderDeathThenSuccessCarriesOn: the first walk's death is forgiven when the second cycle gets
// the leader back inside: the run does not stop with the named reason.
func TestPlayWalkBackLeaderDeathThenSuccessCarriesOn(t *testing.T) {
	plan := playFightPlan()
	killed := 0
	rig := reviveWalkRig(t, plan, nil, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if killed > 0 || !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive {
				return
			}
			killed++
			f.SelfPhase = PhaseDead
		}
		f.WalkBlock = func(ctx context.Context) error {
			if killed == 1 && f.SelfPhase == PhaseDead {
				return errors.New("the walker lost the route")
			}
			return nil
		}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if killed != 1 {
		t.Fatal("the leader was never killed on the walk")
	}
	if res.Stop == "revive walk: leader died" {
		t.Fatalf("stop = %q; want the retry's walk to carry on", res.Stop)
	}
	if n := len(playTraceEvents(t, res, "revive_retry")); n != 1 {
		t.Fatalf("revive_retry events = %d; want one", n)
	}
	if n := len(playTraceEvents(t, res, "alive_inside")); n == 0 {
		t.Fatalf("no alive_inside after the retry (stop %q)", res.Stop)
	}
}

// TestPlayWalkBackFightResumesAtTheNearestHop: the walk-back fight moves the leader forward along the route. The walk
// goes on from the hop nearest where it now stands, not from the segment's old start.
func TestPlayWalkBackFightResumesAtTheNearestHop(t *testing.T) {
	plan := playFightPlan()
	bridge := Vec3{115, 0, 0}
	mid := Vec3{90, 0, 0}
	plan.OutsideRoute = []dungeon.Point{{X: 115}}
	portal := Vec3{100, 0, 0}
	attacker := fightGUID(41)
	moved, added := false, false
	rig := reviveWalkRig(t, plan, func(from, to Vec3) navmesh.Route {
		if to == bridge && f1(from, to) > 2 {
			return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, bridge}, Start: from, End: bridge}
		}
		if to == portal {
			return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, mid, portal}, Corners: 3, Start: from, End: portal}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Corners: 2, Start: from, End: to}
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive || added || dist3(to, mid) > 0.5 {
				return
			}
			f.AddUnit(Unit{GUID: attacker, Entry: 900, Pos: mid, Target: f.selfGUID})
			added = true
		}
	}, func(f *PlayFake) {
		if !f.Released || f.SelfPhase != PhaseAlive || moved {
			return
		}
		// The fight pushed the leader forward along the route, past the old segment's start (90).
		moved = true
		f.SelfPos = Vec3{96, 0, 0}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !added || !moved {
		t.Fatalf("the fight was scripted: attacker %v, leader moved %v", added, moved)
	}
	if res.Stop == "revive walk: leader died" {
		t.Fatalf("stop = %q; the leader was alive after the fight", res.Stop)
	}
	var resumed bool
	for _, w := range rig.fake.Walks {
		if len(w) == 0 || dist3(Vec3(w[len(w)-1]), portal) > 0.5 {
			continue
		}
		resumed = true
		if got := dist3(Vec3(w[0]), Vec3{96, 0, 0}); got > 0.5 {
			t.Fatalf("the walk to the portal started %.1f yd from the leader at (96,0,0); want the hop nearest it", got)
		}
	}
	if !resumed {
		t.Fatal("no walk to the portal was recorded")
	}
}

// hopRoute answers the fake walker with a straight route cut into 10 yd points: SplitRoute cuts only at the route's
// own points, so a two-point route is one long segment and the walk's per-segment hooks fire once for the whole walk.
func hopRoute(from, to Vec3) navmesh.Route {
	pts := []Vec3{from}
	d := dist3(from, to)
	if d > 0 {
		for i := 1; float64(i)*10 < d; i++ {
			pts = append(pts, lerpVec(from, to, float64(i)*10/d))
		}
	}
	pts = append(pts, to)
	return navmesh.Route{Kind: navmesh.RouteComplete, Points: pts, Corners: len(pts), Start: from, End: to}
}

// TestPlayAliveReleaseWonFightsDoNotSpendTheCap: four fights that each end above both bars (the leader unhurt, the
// mobs down in a few seconds) do not count against PlayReviveFights: the walk fights them all and still takes the
// entrance. A cap read as a plain fight count would have stopped it at the fourth.
func TestPlayAliveReleaseWonFightsDoNotSpendTheCap(t *testing.T) {
	plan := playFightPlan()
	var added []wire.GUID
	rig := reviveWalkRig(t, plan, func(from, to Vec3) navmesh.Route {
		return hopRoute(from, to)
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{200, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive {
				return
			}
			if len(added) > 0 {
				if u, ok := rigUnit(f, added[len(added)-1]); !ok || !u.Dead {
					return // the fight in hand is still on
				}
			}
			if len(added) >= 4 {
				return
			}
			g := fightGUID(uint64(60 + len(added)))
			f.AddUnit(Unit{GUID: g, Entry: uint32(920 + len(added)), Pos: f.SelfPos, Target: f.selfGUID})
			added = append(added, g)
		}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if len(added) != 4 {
		t.Fatalf("the walk met %d attackers; want four scripted", len(added))
	}
	if evs := playTraceEvents(t, res, "revive_fight"); len(evs) != 4 {
		t.Fatalf("revive_fight events = %d; want four: a won fight above both bars does not spend the cap", len(evs))
	}
	if evs := playTraceEvents(t, res, "revive_fight_counted"); len(evs) != 0 {
		t.Fatalf("revive_fight_counted events = %d; want none: every fight was quick and won at full health", len(evs))
	}
	if evs := playTraceEvents(t, res, "revive_fight_cap"); len(evs) != 0 {
		t.Fatalf("revive_fight_cap events = %d; want none", len(evs))
	}
	if strings.HasPrefix(res.Stop, "revive walk: fights spent") {
		t.Fatalf("stop = %q; want the walk to take the entrance after four won fights", res.Stop)
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken after the won fights (stop %q)", rig.fake.Triggers, res.Stop)
	}
}

// TestPlayAliveReleaseFightCapRearmsAfterSixtyYards: counted fights do not pin the walk when it makes ground, even on
// a route that first walks AWAY from the portal: the plan's outside_route point stands 100 yd beyond the graveyard, so
// the straight distance to the portal grows while the walk earns its progress. The walk takes bad fights along the
// outbound leg and on the way back, and each stretch of PlayReviveFightRearm yards walked forgives the count before
// it, so all four run and the walk still takes the entrance. A straight-line measure would never re-arm here and the
// fourth fight would stop the walk.
func TestPlayAliveReleaseFightCapRearmsAfterSixtyYards(t *testing.T) {
	plan := playFightPlan()
	plan.OutsideRoute = []dungeon.Point{{X: 400}}
	portal := Vec3{100, 0, 0}
	var added []wire.GUID
	add := func(f *PlayFake) {
		g := fightGUID(uint64(70 + len(added)))
		f.AddUnit(Unit{GUID: g, Entry: uint32(930 + len(added)), Pos: f.SelfPos, Target: f.selfGUID})
		added = append(added, g)
	}
	rig := reviveWalkRig(t, plan, func(from, to Vec3) navmesh.Route {
		r := hopRoute(from, to)
		if to == portal && from[0] < 350 {
			// The portal is not one route from the graveyard: the plan's outside_route point is the way (as the
			// shipped open-world plans need), so the walk visits it first.
			r.Kind = navmesh.RoutePartial
		}
		return r
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{300, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive {
				return
			}
			if len(added) > 0 {
				if u, ok := rigUnit(f, added[len(added)-1]); !ok || !u.Dead {
					return // the fight in hand is still on
				}
			}
			x := float64(f.SelfPos[0])
			switch len(added) {
			case 0:
				add(f) // at the graveyard
			case 1:
				if x >= 365 && x < 400 {
					add(f) // 70 yd out along the detour
				}
			case 2:
				if x >= 395 {
					add(f) // at the outside_route point
				}
			case 3:
				if x >= 335 && x <= 345 {
					add(f) // 60 yd back toward the portal
				}
			}
		}
	}, func(f *PlayFake) {
		if f.Released {
			f.SetSelfHP(400, 1000) // every fight ends below PlayReviveFightHP: all four count
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if len(added) != 4 {
		t.Fatalf("the walk met %d attackers; want four scripted (stop %q)", len(added), res.Stop)
	}
	if evs := playTraceEvents(t, res, "revive_fight"); len(evs) != 4 {
		t.Fatalf("revive_fight events = %d; want four: walked route progress re-arms the cap (stop %q)", len(evs), res.Stop)
	}
	if evs := playTraceEvents(t, res, "revive_fight_counted"); len(evs) != 4 {
		t.Fatalf("revive_fight_counted events = %d; want four", len(evs))
	}
	if evs := playTraceEvents(t, res, "revive_fight_cap"); len(evs) != 0 {
		t.Fatalf("revive_fight_cap events = %d; want none: the walk made 60 yd between the counted fights", len(evs))
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken after the re-armed fights (stop %q)", rig.fake.Triggers, res.Stop)
	}
}

// TestPlayWalkBackLongFightSpendsTheCapBar: a fight the leader wins at full health still counts when it outlasts
// PlayReviveFightTime: the hit it costs the walk is the time, not the bars.
func TestPlayWalkBackLongFightSpendsTheCapBar(t *testing.T) {
	plan := playFightPlan()
	var added bool
	rig := reviveWalkRig(t, plan, func(from, to Vec3) navmesh.Route {
		return hopRoute(from, to)
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{200, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive || added {
				return
			}
			// 143 fight ticks: past PlayReviveFightTime at full health.
			f.AddUnit(Unit{GUID: fightGUID(90), Entry: 950, Pos: f.SelfPos, Target: f.selfGUID, HP: 100000, MaxHP: 100000})
			added = true
		}
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !added {
		t.Fatal("the long fight was never scripted")
	}
	if evs := playTraceEvents(t, res, "revive_fight"); len(evs) != 1 {
		t.Fatalf("revive_fight events = %d; want one", len(evs))
	}
	evs := playTraceEvents(t, res, "revive_fight_counted")
	if len(evs) != 1 {
		t.Fatalf("revive_fight_counted events = %d; want one: the fight outlasted PlayReviveFightTime (stop %q)", len(evs), res.Stop)
	}
	if took, _ := evs[0].D["took_ms"].(float64); took <= float64(PlayReviveFightTime.Milliseconds()) {
		t.Fatalf("the counted fight took %v ms; want more than %d", evs[0].D["took_ms"], PlayReviveFightTime.Milliseconds())
	}
	if strings.HasPrefix(res.Stop, "revive walk: fights spent") {
		t.Fatalf("stop = %q; one counted fight is under the cap", res.Stop)
	}
}

// TestPlayWalkBackRestsBetweenFights: a walk-back fight that leaves the leader below PlayReviveFightRestHP (70 per
// cent) and out of combat is followed by the graveyard's own rest before the walk goes on — the same standing wait
// and 120 s cap, not a walk that starts the next stretch short.
func TestPlayWalkBackRestsBetweenFights(t *testing.T) {
	plan := playFightPlan()
	var added bool
	rested := 0
	rig := reviveWalkRig(t, plan, func(from, to Vec3) navmesh.Route {
		return hopRoute(from, to)
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{200, 0, 0}
		f.OnRest = func(f *PlayFake) {
			rested++
			f.SetSelfHP(900, 1000)
		}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive || added {
				return
			}
			f.AddUnit(Unit{GUID: fightGUID(80), Entry: 940, Pos: f.SelfPos, Target: f.selfGUID})
			added = true
		}
	}, func(f *PlayFake) {
		if f.Released {
			f.SetSelfHP(600, 1000) // 60 per cent: below the rest's bar, above the cap's
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	fights := playTraceEvents(t, res, "revive_fight")
	if !added || len(fights) != 1 {
		t.Fatalf("the walk-back fight was scripted: attacker %v, revive_fight events %d", added, len(fights))
	}
	if evs := playTraceEvents(t, res, "revive_fight_counted"); len(evs) != 0 {
		t.Fatalf("revive_fight_counted events = %d; want none: 60 per cent health is above the cap's bar", len(evs))
	}
	marker := playTraceEvents(t, res, "revive_walk_rest")
	if len(marker) != 1 {
		t.Fatalf("revive_walk_rest events = %d; want one after the fight (stop %q)", len(marker), res.Stop)
	}
	if marker[0].T < fights[0].T {
		t.Fatalf("the rest came before the fight (rest t=%d, fight t=%d)", marker[0].T, fights[0].T)
	}
	if rested == 0 {
		t.Fatal("the run wrote the between-fights rest but never took it")
	}
	if evs := playTraceEvents(t, res, "revive_rest_end"); len(evs) < 2 {
		t.Fatalf("revive_rest_end events = %d; want the graveyard's and the fight's rest", len(evs))
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken after the rest (stop %q)", rig.fake.Triggers, res.Stop)
	}
}

// TestPlayWalkBackFightsTheAttackerTheRestSaw: the session's rest reports the unit that hit the leader before the
// unit's target field names a party member. The walk fights that unit all the same (by the rest's guid) and takes
// the entrance, instead of resting through the hits.
func TestPlayWalkBackFightsTheAttackerTheRestSaw(t *testing.T) {
	plan := playFightPlan()
	attacker := Unit{GUID: fightGUID(85), Entry: 945, Pos: Vec3{200, 0, 0}} // target zero: only the rest names it
	rig := reviveWalkRig(t, plan, func(from, to Vec3) navmesh.Route {
		return hopRoute(from, to)
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{200, 0, 0}
		f.AddUnit(attacker)
		f.RestAttacker = attacker.GUID
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	fights := playTraceEvents(t, res, "revive_fight")
	if len(fights) != 1 {
		t.Fatalf("revive_fight events = %d; want the rest's attacker fought (stop %q)", len(fights), res.Stop)
	}
	if u, ok := rig.fake.UnitOf(attacker.Entry); !ok || !u.Dead {
		t.Fatalf("the attacker = %+v; want it fought by the guid the rest reported", u)
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken after the fight (stop %q)", rig.fake.Triggers, res.Stop)
	}
}

// TestPlayWalkBackFightsTheRestsAttackerOnce: a unit the rest reported that the fight cannot finish (it never turns on
// the party, so the fight drops it as idle) is the walk's fight once. The hint is spent when that fight starts, so the
// walk does not select the same idle unit again and again on stale evidence.
func TestPlayWalkBackFightsTheRestsAttackerOnce(t *testing.T) {
	plan := playFightPlan()
	attacker := Unit{GUID: fightGUID(86), Entry: 946, Pos: Vec3{260, 0, 0}} // target zero and out of the swing's reach
	rig := reviveWalkRig(t, plan, func(from, to Vec3) navmesh.Route {
		return hopRoute(from, to)
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{200, 0, 0}
		f.AddUnit(attacker)
		f.NoAggro[attacker.GUID] = 100 // the bots' order never turns it on the party
		f.RestAttacker = attacker.GUID
	}, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if fights := playTraceEvents(t, res, "revive_fight"); len(fights) != 1 {
		t.Fatalf("revive_fight events = %d; want one: the rest's hint selects its unit once (stop %q)", len(fights), res.Stop)
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken after the fight (stop %q)", rig.fake.Triggers, res.Stop)
	}
}

// rigUnit finds a scripted unit by guid.
func rigUnit(f *PlayFake, guid wire.GUID) (Unit, bool) {
	for _, u := range f.units {
		if u.GUID == guid {
			return u, true
		}
	}
	return Unit{}, false
}

// TestPlayGhostReleaseSkipsTheOutsideRouteInOneRoute: a ghost released at a graveyard from which its own walk reaches the
// portal in one route does not walk the plan's step-wise ground (#359's rule, as the alive walk keeps it): the ridge
// route backwards and forwards again would only spend the recovery's deadline.
func TestPlayGhostReleaseSkipsTheOutsideRouteInOneRoute(t *testing.T) {
	plan := playFightPlan()
	plan.OutsideRoute = []dungeon.Point{{X: 50}, {X: 80}}
	var walks []Vec3
	rig := reviveWalkRig(t, plan, nil, func(f *PlayFake) {
		f.ReleaseAlive = false
		f.Graveyard = Vec3{140, 0, 0}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if f.Released && f.SelfMap == 1 && f.SelfPhase == PhaseGhost {
				walks = append(walks, to)
			}
		}
	}, nil)
	Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !rig.fake.Released {
		t.Fatal("the character never released")
	}
	if len(walks) != 1 || dist3(walks[0], Vec3{100, 0, 0}) > 0.5 {
		t.Fatalf("ghost walks = %v; want only the portal (the direct route is complete)", walks)
	}
}

// TestPlayWalkBackDeadlineInsideAnOutsideFightStopsRecover: the recovery's deadline lands inside the fight the walk back
// makes with an attacker on the road. The fight's own sleep reads the cancelled window as the operator's Ctrl-C, but
// the run was not interrupted: the recovery ran out of time, so the stop is `recover`. This is the one test that drives
// the real call sites: the window is a real timer, so it keeps a wide margin (1 s window, 1.5 s fight). The helper's
// rules are pinned deterministically by TestDeadlineIsRecover*.
func TestPlayWalkBackDeadlineInsideAnOutsideFightStopsRecover(t *testing.T) {
	attacker := fightGUID(61)
	portal := Vec3{100, 0, 0}
	mid := Vec3{120, 0, 0}
	added := false
	rig := reviveWalkRig(t, playFightPlan(), func(from, to Vec3) navmesh.Route {
		if to == portal && f1(from, to) > 25 {
			return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, mid, portal}, Corners: 3, Start: from, End: portal}
		}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, to}, Corners: 2, Start: from, End: to}
	}, func(f *PlayFake) {
		f.Graveyard = Vec3{140, 0, 0}
		f.SetSelfHP(1000, 1000)
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if added || !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive || dist3(to, mid) > 0.5 {
				return
			}
			f.AddUnit(Unit{GUID: attacker, Entry: 900, Pos: mid, Target: f.selfGUID, HP: 100 * playHitPerTick, MaxHP: 100 * playHitPerTick})
			added = true
		}
	}, func(f *PlayFake) {
		if added && f.Released {
			time.Sleep(1500 * time.Millisecond) // the window's deadline is a real timer: the fight outlasts it
		}
	})
	rig.cfg.Limits.Recover = time.Second
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !added {
		t.Fatal("the walk never met the attacker")
	}
	if res.Stop != "recover" {
		t.Fatalf("stop = %q; want recover: the deadline ended the fight, not the operator", res.Stop)
	}
}

// The deadlineIsRecover rules, each on a playRun that carries only the stop state the helper reads. A window whose
// deadline is already past is cancelled with context.DeadlineExceeded at once, so these cases need no timing.
func expiredWindow(t *testing.T, parent context.Context) context.Context {
	t.Helper()
	wctx, cancel := context.WithDeadline(parent, time.Now().Add(-time.Second))
	t.Cleanup(cancel)
	return wctx
}

func TestDeadlineIsRecoverRewritesAnInterruptOrRestCutByTheDeadline(t *testing.T) {
	for _, reason := range []string{"interrupt", "rest"} {
		p := &playRun{stopReason: reason}
		p.deadlineIsRecover(context.Background(), expiredWindow(t, context.Background()), false)
		if p.stopReason != "recover" {
			t.Errorf("stop %q cut by the recovery deadline: got %q; want recover", reason, p.stopReason)
		}
	}
}

func TestDeadlineIsRecoverKeepsInterruptWhenTheParentIsCancelled(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	cancelParent()
	p := &playRun{stopReason: "interrupt"}
	p.deadlineIsRecover(parent, expiredWindow(t, parent), false)
	if p.stopReason != "interrupt" {
		t.Fatalf("operator cancel: stop = %q; want interrupt", p.stopReason)
	}
}

func TestDeadlineIsRecoverKeepsInterruptWhenTheWindowIsCancelledNotByDeadline(t *testing.T) {
	wctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &playRun{stopReason: "interrupt"}
	p.deadlineIsRecover(context.Background(), wctx, false)
	if p.stopReason != "interrupt" {
		t.Fatalf("window cancelled without a deadline: stop = %q; want interrupt", p.stopReason)
	}
}

func TestDeadlineIsRecoverLeavesAnyOtherReason(t *testing.T) {
	for _, reason := range []string{"", "recover", "link-lost", "revive walk: leader died"} {
		p := &playRun{stopReason: reason}
		p.deadlineIsRecover(context.Background(), expiredWindow(t, context.Background()), false)
		if p.stopReason != reason {
			t.Errorf("stop %q: got %q; want it unchanged", reason, p.stopReason)
		}
	}
}

func TestDeadlineIsRecoverLeavesAWalkThatReachedItsTarget(t *testing.T) {
	p := &playRun{stopReason: "interrupt"}
	p.deadlineIsRecover(context.Background(), expiredWindow(t, context.Background()), true)
	if p.stopReason != "interrupt" {
		t.Fatalf("walk ok: stop = %q; want interrupt untouched", p.stopReason)
	}
}
