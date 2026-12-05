package driver

// The revive walk back on the open-world map: the server revives the leader alive at the graveyard at half health, and
// the walk to the portal passes mobs that attack it. The round's rules (owner 2026-12-06): the leader rests at the
// graveyard before the walk and waits for the released party, a hostile that attacks the party is fought (the walk
// pauses and resumes from its hop), and one walk stops for at most three fights. Each case fails on the tree that
// walked through the mobs.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

// reviveWalkRig is aliveReleaseRig without its second-tick death: the leader dies once inside (the release under
// test), and an outside fight is not cut short by the same script.
func reviveWalkRig(t *testing.T, plan *dungeon.Plan, path func(from, to Vec3) navmesh.Route, mut func(*PlayFake)) *playRig {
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
			if f.Released {
				return
			}
			ticks++
			if ticks == 2 {
				f.SelfPhase = PhaseDead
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

// TestPlayAliveReleaseRestsAtTheGraveyard: the revived leader is below the walk's bars and its party is still inside:
// the run sits it down first, and the walk to the portal starts only after the rest brought the bars up and the
// released party stands on the graveyard ground.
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
			for _, b := range f.GoldenOwner.Bots {
				b.Map = 1
				f.BotPos[strings.ToLower(b.Name)] = f.Graveyard
			}
		}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if firstWalkHP >= 0 || !f.Released || f.SelfMap != 1 || f.SelfPhase != PhaseAlive {
				return
			}
			firstWalkHP = f.selfHP[0]
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if rested == 0 {
		t.Fatal("the leader never rested at the graveyard before the outside walk")
	}
	if evs := playTraceEvents(t, res, "revive_rest"); len(evs) != 1 {
		t.Fatalf("revive_rest events = %d; want one", len(evs))
	}
	if evs := playTraceEvents(t, res, "revive_rest_end"); len(evs) != 1 {
		t.Fatalf("revive_rest_end events = %d; want one: the bars and the party were met", len(evs))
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
	})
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
	if res.Stop == "revive walk: fights spent" || res.Stop == "revive walk: leader died" {
		t.Fatalf("stop = %q; want the walk to go on after the fight", res.Stop)
	}
	if rig.fake.Triggers < 2 {
		t.Fatalf("triggers = %d; want the entrance taken after the fight", rig.fake.Triggers)
	}
	if !resumed {
		t.Fatal("the walk did not resume from the hop after the fight")
	}
}

// TestPlayAliveReleaseStopsAfterThreeFights: the fourth hostile on the same walk is not fought: the walk has its cap
// and the run stops with its own reason instead of grinding through the open world.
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
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if len(added) < 4 {
		t.Fatalf("the walk met %d attackers; want four scripted", len(added))
	}
	if evs := playTraceEvents(t, res, "revive_fight"); len(evs) != 3 {
		t.Fatalf("revive_fight events = %d; want the cap's three", len(evs))
	}
	if evs := playTraceEvents(t, res, "revive_fight_cap"); len(evs) != 1 {
		t.Fatalf("revive_fight_cap events = %d; want one", len(evs))
	}
	if res.Stop != "revive walk: fights spent" {
		t.Fatalf("stop = %q; want revive walk: fights spent", res.Stop)
	}
	if dist3(rig.fake.SelfPos, portal) < 1 {
		t.Fatal("the run reached the portal although the walk was capped")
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
