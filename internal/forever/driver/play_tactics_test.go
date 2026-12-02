package driver

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/party"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/foreverspells"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/tactics"
	"github.com/pjerra/forever-agent/internal/trace"
)

// The player run's in-fight rules (SPEC #312 phase 1): the whole-fight kill order, the Moon mark, the boss tactics'
// order, and the leader's move out of a boss cast. Hand-made plans and scripted units: no real plan's entries.

// tacticsPackPlan is one leg of one pack and no boss: the fight ends with the pack, so a test reads its marks only.
func tacticsPackPlan(killFirst, ccPriority, ccAlways, noCC, entries []uint32, positions []dungeon.Point) *dungeon.Plan {
	return &dungeon.Plan{
		Version: 1, Name: "test_tactics_pack", Map: 400,
		Entrance:        dungeon.Point{X: 10},
		EntranceTrigger: 900,
		Portal:          &dungeon.Portal{Map: 1, Point: dungeon.Point{X: 100}},
		KillFirst:       killFirst,
		CCPriority:      ccPriority,
		CCAlways:        ccAlways,
		NoCC:            noCC,
		Legs: []dungeon.Leg{{
			Name: "one",
			To:   dungeon.Point{X: 70},
			PullGroups: []dungeon.PullGroup{{
				Entries: entries, Positions: positions,
			}},
		}},
	}
}

// tacticsBossPlan is one leg with one boss and no packs.
func tacticsBossPlan() *dungeon.Plan {
	return &dungeon.Plan{
		Version: 1, Name: "test_tactics_boss", Map: 400,
		Entrance:        dungeon.Point{X: 10},
		EntranceTrigger: 900,
		Portal:          &dungeon.Portal{Map: 1, Point: dungeon.Point{X: 100}},
		Legs: []dungeon.Leg{{
			Name: "one",
			To:   dungeon.Point{X: 60},
			Boss: &dungeon.Boss{Entry: 200, Position: dungeon.Point{X: 60}},
		}},
	}
}

// moonMarks are the Moon marks the fake saw.
func moonMarks(f *PlayFake) []party.MarkEntry {
	var out []party.MarkEntry
	for _, m := range f.Marks {
		if m.Mark == party.MarkMoon {
			out = append(out, m)
		}
	}
	return out
}

// marksOn are the marks (whatever the icon) set on one target.
func marksOn(f *PlayFake, target wire.GUID) []party.MarkEntry {
	var out []party.MarkEntry
	for _, m := range f.Marks {
		if m.Target == target {
			out = append(out, m)
		}
	}
	return out
}

// TestPlayKillOrderHoldsAfterFirstDeath: the skull goes to the next kill_first unit after the first dies, not to the
// nearest unit of the pack.
func TestPlayKillOrderHoldsAfterFirstDeath(t *testing.T) {
	nearer, first, second := fightGUID(1), fightGUID(2), fightGUID(3)
	plan := tacticsPackPlan([]uint32{11319, 11320}, nil, nil, nil,
		[]uint32{11321, 11319, 11320},
		[]dungeon.Point{{X: 40, Y: 0}, {X: 40, Y: 4}, {X: 40, Y: 8}})
	plan.Legs[0].To = dungeon.Point{X: 20}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: nearer, Entry: 11321, Pos: Vec3{40, 0, 0}, HP: 3000, MaxHP: 3000})
		f.AddUnit(Unit{GUID: first, Entry: 11319, Pos: Vec3{40, 4, 0}, HP: 2000, MaxHP: 2000})
		f.AddUnit(Unit{GUID: second, Entry: 11320, Pos: Vec3{40, 8, 0}, HP: 3000, MaxHP: 3000})
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	skulls := []wire.GUID{}
	for _, m := range rig.fake.Marks {
		if m.Mark == party.MarkSkull {
			skulls = append(skulls, m.Target)
		}
	}
	want := []wire.GUID{first, second}
	if len(skulls) < 2 || !slices.Equal(skulls[:2], want) {
		t.Fatalf("skulls = %v; want %v (the kill order, not the nearest unit)", skulls, want)
	}
}

// TestPlayMoonMarkedWithCCClass: with a mage in the party a cc_always pack member is marked Moon once and never the
// skull or cross; with no mage or rogue no Moon is set and one cc_no_class event is written for the whole run.
func TestPlayMoonMarkedWithCCClass(t *testing.T) {
	skull, cross, always := fightGUID(1), fightGUID(2), fightGUID(3)
	plan := tacticsPackPlan([]uint32{11319}, nil, []uint32{11322}, nil,
		[]uint32{11319, 11320, 11322},
		[]dungeon.Point{{X: 40, Y: 0}, {X: 40, Y: 2}, {X: 55, Y: 0}})
	plan.Legs[0].To = dungeon.Point{X: 20}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.SetBotClass("Botthree", "Mage")
		f.AddUnit(Unit{GUID: skull, Entry: 11319, Pos: Vec3{40, 0, 0}})
		f.AddUnit(Unit{GUID: cross, Entry: 11320, Pos: Vec3{40, 2, 0}})
		f.AddUnit(Unit{GUID: always, Entry: 11322, Pos: Vec3{55, 0, 0}})
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	moon := moonMarks(rig.fake)
	if len(moon) != 1 || moon[0].Target != always {
		t.Fatalf("moon marks = %v; want one on the cc_always unit %v", moon, always)
	}
	for _, m := range marksOn(rig.fake, always) {
		if m.Mark == party.MarkSkull || m.Mark == party.MarkCross {
			t.Fatalf("the Moon unit was marked %v; want neither skull nor cross", m.Mark)
		}
	}
	if n := playEventCount(t, rig, "cc_mark"); n != 1 {
		t.Fatalf("cc_mark events = %d; want 1", n)
	}
	if n := playEventCount(t, rig, "cc_no_class"); n != 0 {
		t.Fatalf("cc_no_class events = %d; want none with a mage", n)
	}
}

// TestPlayMoonNeedsCCClass: no mage or rogue in the party means no Moon at all, and exactly one cc_no_class event over
// two pulls.
func TestPlayMoonNeedsCCClass(t *testing.T) {
	plan := tacticsPackPlan([]uint32{11319}, nil, []uint32{11322}, nil, nil, nil)
	plan.Legs[0].PullGroups = []dungeon.PullGroup{
		{Entries: []uint32{11319, 11320, 11322}, Positions: []dungeon.Point{{X: 40, Y: 0}, {X: 40, Y: 2}, {X: 55, Y: 0}}},
		{Entries: []uint32{11319, 11320, 11322}, Positions: []dungeon.Point{{X: 100, Y: 0}, {X: 100, Y: 2}, {X: 115, Y: 0}}},
	}
	plan.Legs[0].To = dungeon.Point{X: 20}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.SpawnPacks()
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	if moon := moonMarks(rig.fake); len(moon) != 0 {
		t.Fatalf("moon marks = %v; want none without a mage or rogue", moon)
	}
	if n := playEventCount(t, rig, "cc_no_class"); n != 1 {
		t.Fatalf("cc_no_class events = %d; want exactly one for the run", n)
	}
}

// TestPlayMoonOnlyAtBigPack: a cc_priority entry is not crowded-controlled in a four-unit pack, and is in a five-unit
// one (the lowest-index entry).
func TestPlayMoonOnlyAtBigPack(t *testing.T) {
	cases := []struct {
		name  string
		extra uint32
		want  bool
	}{
		{"four", 0, false},
		{"five", 11325, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			entries := []uint32{11319, 11320, 11322, 11323}
			positions := []dungeon.Point{{X: 40, Y: 0}, {X: 40, Y: 1}, {X: 50, Y: 0}, {X: 50, Y: 2}}
			if c.extra != 0 {
				entries = append(entries, c.extra)
				positions = append(positions, dungeon.Point{X: 50, Y: 4})
			}
			plan := tacticsPackPlan([]uint32{11319}, []uint32{11322, 11323}, nil, nil, entries, positions)
			plan.Legs[0].To = dungeon.Point{X: 20}
			rig := newPlayFightRig(t, plan, func(f *PlayFake) {
				f.SetBotClass("Botfour", "Rogue")
				f.SpawnPacks()
			})
			res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
			if res.Stop != "clear" {
				t.Fatalf("stop = %q; want clear", res.Stop)
			}
			moon := moonMarks(rig.fake)
			if !c.want {
				if len(moon) != 0 {
					t.Fatalf("moon marks = %v; want none in a four-unit pack", moon)
				}
				return
			}
			if len(moon) != 1 {
				t.Fatalf("moon marks = %v; want one", moon)
			}
			if u, ok := rig.fake.UnitOf(11322); !ok || moon[0].Target != u.GUID {
				t.Fatalf("moon target = %v; want the lowest-index cc_priority unit", moon[0].Target)
			}
		})
	}
}

// TestPlayMoonExclusions: a no_cc entry, a leg's boss entry, a kill_first entry not also cc_always, and an owned unit
// are never the Moon, even when a cc_priority list names them in a big pack.
func TestPlayMoonExclusions(t *testing.T) {
	skull := Unit{GUID: fightGUID(90), Entry: 1000}
	cross := Unit{GUID: fightGUID(91), Entry: 1001}
	filler := func(n uint64) Unit { return Unit{GUID: fightGUID(n), Entry: 1100 + uint32(n)} }
	cases := []struct {
		name  string
		mut   func(*dungeon.Plan)
		extra func(*Unit)
		list  []uint32
	}{
		{"no_cc", func(p *dungeon.Plan) { p.NoCC = []uint32{1201} }, nil, []uint32{1201}},
		{"boss_entry", func(p *dungeon.Plan) {
			p.Legs[0].Boss = &dungeon.Boss{Entry: 1202, Position: dungeon.Point{X: 60}}
		}, nil, []uint32{1202}},
		{"kill_first", func(p *dungeon.Plan) { p.KillFirst = []uint32{1203} }, nil, []uint32{1203}},
		{"owned", func(p *dungeon.Plan) {}, func(u *Unit) { u.Owner = wire.GUID{Low: 0x200} }, []uint32{1204}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan := tacticsPackPlan(nil, nil, nil, nil,
				[]uint32{1000, 1001, 1201, 1202, 1203, 1204},
				[]dungeon.Point{{X: 40, Y: 0}, {X: 40, Y: 1}, {X: 50, Y: 0}, {X: 50, Y: 1}, {X: 50, Y: 2}, {X: 50, Y: 3}})
			c.mut(plan)
			plan.CCPriority = c.list
			route := mustPlayRoute(t, plan)
			cand := Unit{GUID: fightGUID(92), Entry: c.list[0], Pos: Vec3{50, 0, 0}}
			if c.extra != nil {
				c.extra(&cand)
			}
			members := []Unit{skull, cross, cand, filler(1), filler(2), filler(3)}
			p := &playRun{route: route}
			if u, _, ok := p.pickMoon(members, skull, cross, nil); ok {
				t.Fatalf("picked %+v; want no Moon (the only candidate is excluded)", u)
			}
		})
	}
}

// TestPlayMoonDiesLast: after the skull dies the next skull is another unit, and the Moon unit becomes the skull only
// when it is the last of the pull.
func TestPlayMoonDiesLast(t *testing.T) {
	skull, other, moonUnit := fightGUID(1), fightGUID(2), fightGUID(3)
	plan := tacticsPackPlan([]uint32{11319}, nil, []uint32{11322}, nil,
		[]uint32{11319, 11320, 11322},
		[]dungeon.Point{{X: 40, Y: 0}, {X: 40, Y: 1}, {X: 55, Y: 0}})
	plan.Legs[0].To = dungeon.Point{X: 20}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.SetBotClass("Botthree", "Mage")
		f.AddUnit(Unit{GUID: skull, Entry: 11319, Pos: Vec3{40, 0, 0}, HP: 2000, MaxHP: 2000})
		f.AddUnit(Unit{GUID: other, Entry: 11320, Pos: Vec3{40, 1, 0}, HP: 3000, MaxHP: 3000})
		f.AddUnit(Unit{GUID: moonUnit, Entry: 11322, Pos: Vec3{55, 0, 0}, HP: 100000, MaxHP: 100000})
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	var skulls []wire.GUID
	for _, m := range rig.fake.Marks {
		if m.Mark == party.MarkSkull {
			skulls = append(skulls, m.Target)
		}
	}
	want := []wire.GUID{skull, other, moonUnit}
	if len(skulls) < 3 || !slices.Equal(skulls[:3], want) {
		t.Fatalf("skulls = %v; want %v (the Moon unit last)", skulls, want)
	}
}

// TestPlayBossOrderTactics: the boss order is First, then the tactics kill_first entries, then the boss; a
// never_target entry is never the skull or the cross.
func TestPlayBossOrderTactics(t *testing.T) {
	boss, firstAdd, killAdd, never := fightGUID(80), fightGUID(81), fightGUID(82), fightGUID(83)
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.First = []uint32{210, 230}
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{KillFirst: []uint32{220}, NeverTarget: []uint32{230}}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: boss, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 100000, MaxHP: 100000})
		f.AddUnit(Unit{GUID: firstAdd, Entry: 210, Pos: Vec3{60, 30, 0}, HP: 2000, MaxHP: 2000})
		f.AddUnit(Unit{GUID: killAdd, Entry: 220, Pos: Vec3{60, 32, 0}, HP: 3000, MaxHP: 3000, Target: wire.GUID{Low: 0x200}})
		f.AddUnit(Unit{GUID: never, Entry: 230, Pos: Vec3{60, 28, 0}, HP: 100000, MaxHP: 100000})
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	if marks := marksOn(rig.fake, never); len(marks) != 0 {
		t.Fatalf("the never_target unit was marked %v; want no mark", marks)
	}
	var skulls []wire.GUID
	for _, m := range rig.fake.Marks {
		if m.Mark == party.MarkSkull {
			skulls = append(skulls, m.Target)
		}
	}
	want := []wire.GUID{firstAdd, killAdd, boss}
	if len(skulls) < 3 || !slices.Equal(skulls[:3], want) {
		t.Fatalf("skulls = %v; want %v (First, then tactics kill_first, then the boss)", skulls, want)
	}
}

// fireNovaID is a spell id the embedded Forever table names Fire Nova: a move_out rule matches it by id and by name.
const fireNovaID = 408341

// TestPlayMoveOut: a boss casting a move_out spell inside its yards stops the leader's swing, walks it to the rule's
// yards plus the margin, records move_out and swings again.
func TestPlayMoveOut(t *testing.T) {
	boss := fightGUID(80)
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{
		{Cast: &tactics.SpellRef{ID: fireNovaID}, Yards: 8},
	}}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: boss, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 20000, MaxHP: 20000})
		ticks := 0
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks == 3 {
				f.SetCast(boss, fireNovaID)
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	if rig.fake.Stops == 0 {
		t.Fatal("the leader never stopped its swing")
	}
	if len(rig.fake.agentAttacks) < 2 {
		t.Fatalf("the leader attacked %d times; want the swing to resume after the move", len(rig.fake.agentAttacks))
	}
	far := false
	for _, w := range rig.fake.Walks {
		if len(w) > 0 && dist3(Vec3(w[len(w)-1]), Vec3{60, 0, 0}) >= 8+PlayMoveOutMarginYd-0.5 {
			far = true
		}
	}
	if !far {
		t.Fatalf("no walk left the cast's circle (walks %v)", rig.fake.Walks)
	}
	ev := playEvents(t, rig)["move_out"]
	if ev.Ev == "" {
		t.Fatal("no move_out event")
	}
	if got, _ := ev.D["yd_after"].(float64); got < 8+PlayMoveOutMarginYd-0.5 {
		t.Fatalf("yd_after = %v; want at least %v", got, 8+PlayMoveOutMarginYd)
	}
}

// TestPlayMoveOutByName: the same rule written as a spell name matches the cast through the embedded spell table.
func TestPlayMoveOutByName(t *testing.T) {
	table := foreverspells.Default()
	if !table.Loaded() || !table.HasName("Fire Nova") {
		t.Skip("no spell table in this build")
	}
	boss := fightGUID(80)
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{
		{Cast: &tactics.SpellRef{Name: "Fire Nova"}, Yards: 8},
	}}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: boss, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 20000, MaxHP: 20000})
		ticks := 0
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks == 3 {
				f.SetCast(boss, fireNovaID)
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	if _, ok := playEvents(t, rig)["move_out"]; !ok {
		t.Fatal("no move_out event for a rule written as a spell name")
	}
}

// tacticsMoveOutRig is a run over a boss plan with a move_out rule and a recorder, without walking the whole dungeon:
// the leader's own position, the boss's cast and the walker are scripted here.
func tacticsMoveOutRig(t *testing.T, plan *dungeon.Plan, mut func(*PlayFake)) (*playRun, *PlayFake, string) {
	t.Helper()
	route := mustPlayRoute(t, plan)
	clock := NewVClock(time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC))
	fake := NewPlayFake(route, clock, "Ownerchar", playBots[:]...)
	if mut != nil {
		mut(fake)
	}
	dir := t.TempDir()
	rec, err := NewPlayRecorder(dir, "moveout", route.Name, route.Map, 0, clock.Now(), nil)
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	p := &playRun{
		cfg: PlayConfig{Bots: playBots}, route: route, lim: PlayLimits{}.withDefaults(),
		ports: PlayPorts{Owner: fake.Module, Group: fake, Player: fake, World: fake, Walker: fake, Clock: clock},
		rec:   rec, spellName: foreverspells.Default().Name, start: clock.Now(), bossRun: true,
	}
	return p, fake, dir
}

// castUnit is a hostile casting fireNovaID at the boss's plan point.
func castUnit(guid wire.GUID) Unit {
	return Unit{GUID: guid, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 20000, MaxHP: 20000, Cast: fireNovaID}
}

// TestPlayMoveOutSkipped: an avoid box over the point, or a route the walker cannot complete, is recorded as
// move_out_skipped and does not stop the run.
func TestPlayMoveOutSkipped(t *testing.T) {
	cases := []struct {
		name string
		plan func(*dungeon.Plan)
		mut  func(*PlayFake)
		why  string
	}{
		{"avoid", func(p *dungeon.Plan) {
			p.Avoid = []dungeon.AvoidBox{{Min: dungeon.Point{X: 45, Y: -5, Z: -5}, Max: dungeon.Point{X: 50, Y: 5, Z: 5}}}
		}, nil, "avoid"},
		{"path", nil, func(f *PlayFake) {
			f.PathFunc = func(from, to Vec3) navmesh.Route {
				return navmesh.Route{Kind: navmesh.RoutePartial, Points: []Vec3{from, to}}
			}
		}, "path"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan := tacticsBossPlan()
			plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{
				{Cast: &tactics.SpellRef{ID: fireNovaID}, Yards: 8},
			}}
			if c.plan != nil {
				c.plan(plan)
			}
			guid := fightGUID(80)
			p, fake, dir := tacticsMoveOutRig(t, plan, c.mut)
			fake.SelfPos = Vec3{60, 0, 0}
			fake.AddUnit(castUnit(guid))
			if left, _ := p.moveOut(context.Background(), fake.Units()); left {
				t.Fatal("moveOut walked; want the move skipped")
			}
			if p.stopReason != "" {
				t.Fatalf("stop = %q; want the run to go on", p.stopReason)
			}
			if fake.Stops != 0 || len(fake.Walks) != 0 {
				t.Fatalf("stops = %d walks = %d; want the swing and the walk untouched", fake.Stops, len(fake.Walks))
			}
			p.rec.Finish(p.now(), "test", "")
			tf, err := trace.Read(filepath.Join(dir, "moveout.jsonl"))
			if err != nil {
				t.Fatalf("trace: %v", err)
			}
			found := false
			for _, ev := range tf.Events {
				if ev.Ev == "move_out_skipped" {
					found = true
					if why, _ := ev.D["why"].(string); why != c.why {
						t.Fatalf("why = %q; want %q", why, c.why)
					}
				}
			}
			if !found {
				t.Fatalf("no move_out_skipped event (events %+v)", tf.Events)
			}
		})
	}
}

// TestPlayMoveOutOutsideYards: a leader beyond the rule's yards does nothing.
func TestPlayMoveOutOutsideYards(t *testing.T) {
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{
		{Cast: &tactics.SpellRef{ID: fireNovaID}, Yards: 8},
	}}
	p, fake, _ := tacticsMoveOutRig(t, plan, nil)
	fake.SelfPos = Vec3{20, 0, 0}
	fake.AddUnit(castUnit(fightGUID(80)))
	if left, _ := p.moveOut(context.Background(), fake.Units()); left {
		t.Fatal("moveOut moved the leader from outside the rule's yards")
	}
	if fake.Stops != 0 || len(fake.Walks) != 0 || p.stopReason != "" {
		t.Fatalf("stops = %d walks = %d stop = %q; want nothing done", fake.Stops, len(fake.Walks), p.stopReason)
	}
}

// TestPlayMoveOutCrossedPathSkipped: a complete route whose ends are clear but whose polyline crosses an avoid box
// between its waypoints is not walked, and the swing is never stopped for it.
func TestPlayMoveOutCrossedPathSkipped(t *testing.T) {
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{
		{Cast: &tactics.SpellRef{ID: fireNovaID}, Yards: 8},
	}}
	plan.Avoid = []dungeon.AvoidBox{{Min: dungeon.Point{X: 52, Y: -2, Z: -5}, Max: dungeon.Point{X: 54, Y: 2, Z: 5}}}
	p, fake, dir := tacticsMoveOutRig(t, plan, func(f *PlayFake) {
		f.PathFunc = func(from, to Vec3) navmesh.Route {
			return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, {53, 0, 0}, to}}
		}
	})
	fake.SelfPos = Vec3{60, 0, 0}
	fake.AddUnit(castUnit(fightGUID(80)))
	if left, _ := p.moveOut(context.Background(), fake.Units()); left {
		t.Fatal("moveOut walked a route that crosses an avoid box")
	}
	if p.stopReason != "" {
		t.Fatalf("stop = %q; want the run to go on", p.stopReason)
	}
	if fake.Stops != 0 || len(fake.Walks) != 0 {
		t.Fatalf("stops = %d walks = %d; want the swing and the walk untouched", fake.Stops, len(fake.Walks))
	}
	if why := moveOutSkipWhy(t, p, dir); why != "avoid" {
		t.Fatalf("move_out_skipped why = %q; want avoid", why)
	}
}

// TestPlayMoveOutWalkFailureSkipped: a walk a knockback refuses (ErrAirborne) or one whose deadline ended is a
// move_out_skipped and never a walk stop; the move reports that it tried so the fight reads the world again, and no
// move_out is recorded.
func TestPlayMoveOutWalkFailureSkipped(t *testing.T) {
	cases := []struct {
		name string
		walk func(ctx context.Context) error
	}{
		{"airborne", func(context.Context) error { return objects.ErrAirborne }},
		{"deadline", func(context.Context) error { return context.DeadlineExceeded }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan := tacticsBossPlan()
			plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{
				{Cast: &tactics.SpellRef{ID: fireNovaID}, Yards: 8},
			}}
			guid := fightGUID(80)
			p, fake, dir := tacticsMoveOutRig(t, plan, func(f *PlayFake) { f.WalkBlock = c.walk })
			fake.SelfPos = Vec3{60, 0, 0}
			fake.AddUnit(castUnit(guid))
			p.skull = guid
			if left, tried := p.moveOut(context.Background(), fake.Units()); left || !tried {
				t.Fatalf("moveOut = left %v tried %v; want a walk that began and did not complete", left, tried)
			}
			if p.stopReason != "" {
				t.Fatalf("stop = %q; want the run to go on", p.stopReason)
			}
			if fake.Stops != 1 {
				t.Fatalf("stops = %d; want the swing stopped once", fake.Stops)
			}
			if !fake.Attacked.IsZero() {
				t.Fatalf("attacked = %v; want the moveless swing left for the caller to restore after reading the world", fake.Attacked)
			}
			events := moveOutEvents(t, p, dir)
			why := ""
			for _, ev := range events {
				switch ev.Ev {
				case "move_out":
					t.Fatal("a walk that never arrived recorded move_out")
				case "move_out_skipped":
					why, _ = ev.D["why"].(string)
				}
			}
			if why != "walk" {
				t.Fatalf("move_out_skipped why = %q; want walk", why)
			}
		})
	}
}

// TestPlayMoveOutEndedInsideCircleSkipped: a walk that ends inside the rule's yards is no move: it is skipped as
// not-out, the move reports that it tried, and no move_out is recorded.
func TestPlayMoveOutEndedInsideCircleSkipped(t *testing.T) {
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{
		{Cast: &tactics.SpellRef{ID: fireNovaID}, Yards: 8},
	}}
	guid := fightGUID(80)
	p, fake, dir := tacticsMoveOutRig(t, plan, func(f *PlayFake) {
		f.PathFunc = func(from, to Vec3) navmesh.Route {
			// A complete route that ends where the leader already stands: the mover arrives, in the cast's circle.
			return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, from}}
		}
	})
	fake.SelfPos = Vec3{60, 0, 0}
	fake.AddUnit(castUnit(guid))
	p.skull = guid
	if left, tried := p.moveOut(context.Background(), fake.Units()); left || !tried {
		t.Fatalf("moveOut = left %v tried %v; want a walk that began and ended inside the circle", left, tried)
	}
	if p.stopReason != "" {
		t.Fatalf("stop = %q; want the run to go on", p.stopReason)
	}
	if !fake.Attacked.IsZero() {
		t.Fatalf("attacked = %v; want the moveless swing left for the caller to restore after reading the world", fake.Attacked)
	}
	if why := moveOutSkipWhy(t, p, dir); why != "not-out" {
		t.Fatalf("move_out_skipped why = %q; want not-out", why)
	}
}

// TestPlayMoveOutFailedWalkReadsWorld: a move-out walk that failed after the swing stopped still moved the leader, so
// the fight reads the world again before it swings: a skull that died during the walk is not attacked by the resumed
// swing.
func TestPlayMoveOutFailedWalkReadsWorld(t *testing.T) {
	boss := fightGUID(80)
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{
		{Cast: &tactics.SpellRef{ID: fireNovaID}, Yards: 8},
	}}
	var killed bool
	var attacksAtWalk int
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: boss, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 20000, MaxHP: 20000})
		ticks := 0
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks == 3 {
				f.SetCast(boss, fireNovaID)
			}
		}
		f.OnWalk = func(f *PlayFake, _ Vec3) {
			if killed {
				return
			}
			casting := false
			for _, u := range f.units {
				if u.GUID == boss && !u.Dead && u.Cast == fireNovaID {
					casting = true
				}
			}
			if !casting {
				return
			}
			// The walk out of the cast is interrupted after the skull already died.
			killed = true
			attacksAtWalk = len(f.agentAttacks)
			for i := range f.units {
				if f.units[i].GUID == boss {
					f.units[i].HP, f.units[i].Dead, f.units[i].Target = 0, true, wire.GUID{}
				}
			}
			f.WalkBlock = func(context.Context) error {
				f.WalkBlock = nil
				return errors.New("walk interrupted")
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !killed {
		t.Fatalf("the boss's cast never made the leader walk out (stop %q)", res.Stop)
	}
	for _, g := range rig.fake.agentAttacks[attacksAtWalk:] {
		if g == boss {
			t.Fatalf("the resumed swing attacked the skull that died during the walk (attacks after the walk %v)",
				rig.fake.agentAttacks[attacksAtWalk:])
		}
	}
}

// moveOutEvents finishes a move-out rig's record and reads its trace.
func moveOutEvents(t *testing.T, p *playRun, dir string) []trace.Event {
	t.Helper()
	p.rec.Finish(p.now(), "test", "")
	tf, err := trace.Read(filepath.Join(dir, "moveout.jsonl"))
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	return tf.Events
}

// moveOutSkipWhy is the why of the rig's first move_out_skipped event, "" when there is none.
func moveOutSkipWhy(t *testing.T, p *playRun, dir string) string {
	t.Helper()
	for _, ev := range moveOutEvents(t, p, dir) {
		if ev.Ev == "move_out_skipped" {
			why, _ := ev.D["why"].(string)
			return why
		}
	}
	return ""
}

// TestPlayNeverTargetAddEndsFight: an engaged never_target add that outlives the boss does not hold the fight open to
// its cap: once the boss and every target of the order are down the fight ends (a run that stops clear) instead of
// ending in fight-timeout.
func TestPlayNeverTargetAddEndsFight(t *testing.T) {
	boss, protected := fightGUID(80), fightGUID(83)
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{NeverTarget: []uint32{230}}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: boss, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 2000, MaxHP: 2000})
		// A protected add with health the fight's 10 min cannot take down. It turns on the tank once the boss fight is
		// under way: engaged before it, it would drag the party into a joined fight instead of the boss's own pull.
		f.AddUnit(Unit{GUID: protected, Entry: 230, Pos: Vec3{60, 4, 0}, HP: 2000000, MaxHP: 2000000})
		once := true
		f.OnFightTick = func(f *PlayFake) {
			if !once {
				return
			}
			once = false
			for i := range f.units {
				if f.units[i].GUID == protected {
					f.units[i].Target = wire.GUID{Low: 0x200}
				}
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		seen := map[string]int{}
		if tf, err := trace.Read(res.Trace); err == nil {
			for _, ev := range tf.Events {
				seen[ev.Ev]++
			}
		}
		t.Fatalf("stop = %q; want clear (the protected add does not keep the fight open); events %v", res.Stop, seen)
	}
	if marks := marksOn(rig.fake, protected); len(marks) != 0 {
		t.Fatalf("the never_target unit was marked %v; want no mark", marks)
	}
}

// TestPlayRetryMarksKeepMoon: the marks a pull retry recomputes never promote the fight's Moon to the skull or the
// cross while another unit of the pull can take the mark, a sight pick that names the Moon is dropped, and a Moon
// that left the pull has its icon taken off the server.
func TestPlayRetryMarksKeepMoon(t *testing.T) {
	plan := tacticsPackPlan(nil, nil, []uint32{11322}, nil,
		[]uint32{11319, 11320, 11321, 11322},
		[]dungeon.Point{{X: 30, Y: 0}, {X: 40, Y: 0}, {X: 40, Y: 4}, {X: 30, Y: 4}})
	route := mustPlayRoute(t, plan)
	clock := NewVClock(time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC))
	fake := NewPlayFake(route, clock, "Ownerchar", playBots[:]...)
	rec, err := NewPlayRecorder(t.TempDir(), "moon-retry", route.Name, route.Map, 0, clock.Now(), nil)
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	moon := Unit{GUID: fightGUID(1), Entry: 11322, Pos: Vec3{20, 0, 0}}
	other := Unit{GUID: fightGUID(2), Entry: 11320, Pos: Vec3{40, 0, 0}}
	third := Unit{GUID: fightGUID(3), Entry: 11321, Pos: Vec3{40, 4, 0}}
	members := []Unit{moon, other, third}
	p := &playRun{route: route, moon: moon.GUID, ports: PlayPorts{Group: fake, Clock: clock}, rec: rec}
	skull, cross := p.skullAndCross(members)
	if skull.GUID == moon.GUID || cross.GUID == moon.GUID {
		t.Fatalf("marks = %v/%v; want neither on the Moon %v", skull.GUID, cross.GUID, moon.GUID)
	}
	// The sight pick is the Moon: a retry re-reading the pick must not take it.
	p.skullPick = moon.GUID
	skull, _ = p.skullAndCross(members)
	if skull.GUID == moon.GUID {
		t.Fatalf("skull = %v; want the sight pick on the Moon dropped", skull.GUID)
	}
	if !p.skullPick.IsZero() {
		t.Fatalf("skullPick = %v; want the pick on the Moon dropped", p.skullPick)
	}
	// A Moon that left the pull is no Moon any more, and its icon comes off.
	p.moon = fightGUID(99)
	p.skullAndCross(members)
	if !p.moon.IsZero() {
		t.Fatalf("moon = %v; want a Moon that left the pull cleared", p.moon)
	}
	cleared := false
	for _, m := range moonMarks(fake) {
		if m.Target.IsZero() {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("Moon marks = %v; want the icon taken off (an empty target)", moonMarks(fake))
	}
}

// TestPlayTacticsNote: a boss with move_out ground effects is noted once, and the notes no longer promise crowd
// control either way.
func TestPlayTacticsNote(t *testing.T) {
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{{Ground: &tactics.SpellRef{ID: 10132}}}}
	route := mustPlayRoute(t, plan)
	if !slices.Contains(route.Notes, playTacticsNote) {
		t.Fatalf("notes = %q; want the tactics note", route.Notes)
	}
	if !slices.Contains(route.Notes, playMoveOutGroundNote) {
		t.Fatalf("notes = %q; want the move_out ground note", route.Notes)
	}
	for _, n := range route.Notes {
		if strings.Contains(n, "crowd control") {
			t.Fatalf("notes = %q; want no crowd-control note", route.Notes)
		}
	}
}

// TestPlaySummonedKillFirstPreemptsBoss: a tactics kill_first add that joins the fight after the boss is already the
// skull takes the skull over while the boss still lives, so the plan's order (first, then those adds, then the boss)
// holds for a summon too, and the boss becomes the skull again once the add is down.
func TestPlaySummonedKillFirstPreemptsBoss(t *testing.T) {
	boss, add := fightGUID(80), fightGUID(82)
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{KillFirst: []uint32{220}}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: boss, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 40000, MaxHP: 40000})
		ticks := 0
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks != 3 {
				return
			}
			// The boss summons its kill_first add once the fight is under way: it is not in the pull's set.
			f.AddUnit(Unit{GUID: add, Entry: 220, Pos: Vec3{60, 4, 0}, HP: 2000, MaxHP: 2000, Target: wire.GUID{Low: 0x200}})
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	var skulls []wire.GUID
	for _, m := range rig.fake.Marks {
		if m.Mark == party.MarkSkull {
			skulls = append(skulls, m.Target)
		}
	}
	want := []wire.GUID{boss, add, boss}
	if len(skulls) < len(want) || !slices.Equal(skulls[:len(want)], want) {
		t.Fatalf("skulls = %v; want %v (the summoned add before the living boss)", skulls, want)
	}
}

// TestPlayBossSummonClearingTargetStaysInFight: a tactics kill_first summon that fought the party is part of the
// fight: when it drops its target while the boss dies, the fight does not end and leave it standing while the view is
// quiet; it re-engages and is killed before the run loots.
func TestPlayBossSummonClearingTargetStaysInFight(t *testing.T) {
	boss, add := fightGUID(80), fightGUID(82)
	tank := wire.GUID{Low: 0x200}
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{KillFirst: []uint32{220}}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: boss, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 3500, MaxHP: 3500})
		ticks := 0
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			switch ticks {
			case 1:
				// The boss summons its kill_first add on the tank: it joins the fight after the pull.
				for i := range f.units {
					if f.units[i].GUID == boss {
						f.units[i].Target = tank
					}
				}
				f.AddUnit(Unit{GUID: add, Entry: 220, Pos: Vec3{60, 4, 0}, HP: 2000, MaxHP: 2000, Target: tank})
			case 2:
				// It clears its target: the view holds no unit on the party but the boss, which dies next.
				for i := range f.units {
					if f.units[i].GUID == add {
						f.units[i].Target = wire.GUID{}
					}
				}
			case 14:
				// It turns on the party again after the quiet window would have ended the fight without it.
				for i := range f.units {
					if f.units[i].GUID == add {
						f.units[i].Target = tank
					}
				}
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	for _, u := range rig.fake.units {
		if u.GUID == add && !u.Dead {
			t.Fatalf("the boss's kill_first summon was left alive after the fight (stop %q)", res.Stop)
		}
	}
}

// skullMarksBefore is every skull the fake was told to mark before at, in order: the fake writes one "mark" action per
// Marks entry, so the two lists pair up.
func skullMarksBefore(f *PlayFake, at time.Time) []wire.GUID {
	var out []wire.GUID
	j := 0
	for _, a := range f.Actions {
		if a.Line != "mark" {
			continue
		}
		if j < len(f.Marks) && a.At.Before(at) && f.Marks[j].Mark == party.MarkSkull {
			out = append(out, f.Marks[j].Target)
		}
		j++
	}
	return out
}

// TestPlayBossSkullHoldsTieUntilDeath: three live units of one `first` entry whose nearest changes every pass are a
// tie in the boss order: the skull stays on the unit it was pulled with until that unit dies, so the marks and the
// tank's and the damage dealers' orders are not rewritten for a nearer unit of the same entry.
func TestPlayBossSkullHoldsTieUntilDeath(t *testing.T) {
	boss := fightGUID(80)
	pythons := []wire.GUID{fightGUID(81), fightGUID(82), fightGUID(83)}
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.First = []uint32{210}
	var diedAt time.Time
	served := map[string]bool{}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: boss, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 100000, MaxHP: 100000})
		for i, g := range pythons {
			f.AddUnit(Unit{GUID: g, Entry: 210, Pos: Vec3{60, float32(4 + 4*i), 0}, HP: 2000, MaxHP: 2000})
		}
		f.OnFightTick = func(f *PlayFake) {
			// The nearest of the three changes every pass: the view serves them in another order.
			var live []int
			for i, u := range f.units {
				if u.Entry == 210 && !u.Dead {
					live = append(live, i)
				}
			}
			if len(live) > 1 {
				vals := make([]Unit, len(live))
				for k, i := range live {
					vals[k] = f.units[i]
				}
				for k, i := range live {
					f.units[i] = vals[(k+1)%len(live)]
				}
			}
		}
		f.OnUnits = func(f *PlayFake) {
			var order []string
			for _, u := range f.units {
				if u.Entry != 210 {
					continue
				}
				order = append(order, u.GUID.String())
				if u.GUID == pythons[0] && u.Dead && diedAt.IsZero() {
					diedAt = f.Clock.Now()
				}
			}
			served[strings.Join(order, ",")] = true
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	if diedAt.IsZero() {
		t.Fatal("the skull's unit never died")
	}
	if len(served) < 2 {
		t.Fatalf("the view served %d orders of the three units; want the nearest to change", len(served))
	}
	marks := skullMarksBefore(rig.fake, diedAt)
	if len(marks) == 0 {
		t.Fatal("the skull was never marked before its unit died")
	}
	for _, g := range marks {
		if g != pythons[0] {
			t.Fatalf("skull marks before the skull died = %v; want only %v (one entry never outranks another)", marks, pythons[0])
		}
	}
}

// TestPlayBossSkullTakesHigherRank: a kill_first add that joins the fight ranks strictly above the kill_first unit in
// hand, so the skull is taken over once and comes back to that unit when the add dies; the unit already in hand ranks
// by its entry, never by being nearer.
func TestPlayBossSkullTakesHigherRank(t *testing.T) {
	boss, later, higher := fightGUID(80), fightGUID(81), fightGUID(82)
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{KillFirst: []uint32{220, 230}}
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: boss, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 100000, MaxHP: 100000})
		ticks := 0
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			switch ticks {
			case 1:
				// The later kill_first entry joins the fight on the tank: it outranks the boss.
				f.AddUnit(Unit{GUID: later, Entry: 230, Pos: Vec3{60, 4, 0}, HP: 40000, MaxHP: 40000, Target: wire.GUID{Low: 0x200}})
			case 3:
				// The kill_first entry listed before it joins too: it takes the skull from it.
				f.AddUnit(Unit{GUID: higher, Entry: 220, Pos: Vec3{60, 8, 0}, HP: 2000, MaxHP: 2000, Target: wire.GUID{Low: 0x200}})
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	var skulls []wire.GUID
	for _, m := range rig.fake.Marks {
		if m.Mark == party.MarkSkull {
			skulls = append(skulls, m.Target)
		}
	}
	if len(skulls) < 3 || skulls[0] != boss {
		t.Fatalf("skull marks = %v; want the boss first and then the higher-ranked add", skulls)
	}
	taken := 0
	for i, g := range skulls {
		if g != higher {
			continue
		}
		taken++
		// The add takes the skull from the unit it outranks and gives it back when it dies.
		if i == 0 || skulls[i-1] != later || i+1 == len(skulls) || skulls[i+1] != later {
			t.Fatalf("skull marks = %v; want the higher-ranked add between two marks on the unit it outranks", skulls)
		}
	}
	if taken != 1 {
		t.Fatalf("the higher-ranked add took the skull %d times; want once (marks %v)", taken, skulls)
	}
}

// TestPlayMoveOutReadsTheWorldAgain: the boss dies during the leader's move out; the loop reads the world again before
// it orders anything, so no attack is sent at the dead boss and the fight ends clear.
func TestPlayMoveOutReadsTheWorldAgain(t *testing.T) {
	boss := fightGUID(80)
	plan := tacticsBossPlan()
	plan.Legs[0].Boss.Tactics = &tactics.Tactics{MoveOut: []tactics.MoveOut{
		{Cast: &tactics.SpellRef{ID: fireNovaID}, Yards: 8},
	}}
	casting := false
	attacksAtDeath := -1
	rig := newPlayFightRig(t, plan, func(f *PlayFake) {
		f.AddUnit(Unit{GUID: boss, Entry: 200, Pos: Vec3{60, 0, 0}, HP: 20000, MaxHP: 20000})
		ticks := 0
		f.OnFightTick = func(f *PlayFake) {
			ticks++
			if ticks == 3 {
				f.SetCast(boss, fireNovaID)
				casting = true
			}
		}
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if !casting {
				return
			}
			for i := range f.units {
				if f.units[i].GUID == boss {
					f.units[i].Dead = true
					f.units[i].HP = 0
					f.units[i].Target = wire.GUID{}
					f.units[i].Cast = 0
				}
			}
			f.StopAttack()
			attacksAtDeath = len(f.agentAttacks)
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear", res.Stop)
	}
	if attacksAtDeath < 0 {
		t.Fatal("the leader never walked out of the boss's cast")
	}
	if len(rig.fake.agentAttacks) != attacksAtDeath {
		t.Fatalf("the leader attacked %d times after the boss died; want none", len(rig.fake.agentAttacks)-attacksAtDeath)
	}
}
