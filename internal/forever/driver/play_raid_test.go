package driver

// The player-led raid (SPEC #108 R4b): the player run with a raid group. FORM converts the party before the sixth add
// and applies the layout, the roster loops read the raid's members, every damage dealer and off-tank is ordered onto
// the skull, any living healer may raise, and the run stops at the boss the raid's own module-led watch covers.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/forever/command/botcmd"
	"github.com/pjerra/forever-agent/internal/forever/party"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/trace"
)

// raidNames makes n names with one prefix: letters only, as the server's name rule wants (Raidtanka, Raidtankb, ...).
func raidNames(prefix string, n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("%s%c", prefix, 'a'+i))
	}
	return out
}

// raidGroup is a raid's group: two tanks, three healers and n damage dealers.
func raidGroup(nDPS int) *PlayRaid {
	return &PlayRaid{Tanks: raidNames("Raidtank", 2), Healers: raidNames("Raidheal", 3), DPS: raidNames("Raiddps", nDPS)}
}

// raidPlanSpec is a raid plan of size members: one leg, one pack and one boss, no steps. Hand-made: no real plan's
// names, positions or entries.
func raidPlanSpec(size int) *dungeon.Plan {
	return &dungeon.Plan{
		Version: 1, Name: "test_raid", Kind: dungeon.KindRaid, Map: 410,
		Raid:     &dungeon.RaidSpec{Size: size, Tanks: 2, Healers: 3, DPS: size - 5},
		Entrance: dungeon.Point{X: 10, Y: 0, Z: 0}, EntranceTrigger: 910,
		Portal: &dungeon.Portal{Map: 1, Point: dungeon.Point{X: 100, Y: 0, Z: 0}},
		Legs: []dungeon.Leg{{
			Name: "one",
			To:   dungeon.Point{X: 40, Y: 0, Z: 0},
			PullGroups: []dungeon.PullGroup{{
				Entries:   []uint32{100},
				Positions: []dungeon.Point{{X: 40, Y: 20, Z: 0}},
			}},
			Boss: &dungeon.Boss{Entry: 200, Position: dungeon.Point{X: 60, Y: 0, Z: 0}},
		}},
	}
}

// mustPlayRaidRoute builds the raid route of a plan.
func mustPlayRaidRoute(t *testing.T, plan *dungeon.Plan) *Route {
	t.Helper()
	route, err := NewPlayRaidRoute(plan)
	if err != nil {
		t.Fatalf("the player-led raid refused the test plan: %v", err)
	}
	return route
}

// newRaidRig builds a player-led raid's rig over the group: every bot of the group is offline, the tanks carry health
// and the healers a mana pool, and the plan's boss is already dead unless clearBoss is false (a run that has to stop at
// the boss keeps it standing).
func newRaidRig(t *testing.T, group *PlayRaid, clearBoss bool, mut func(*PlayFake)) *playRig {
	t.Helper()
	route := mustPlayRaidRoute(t, raidPlanSpec(20))
	clock := NewVClock(time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC))
	var names []string
	names = append(names, group.Tanks...)
	names = append(names, group.Healers...)
	names = append(names, group.DPS...)
	fake := NewPlayFake(route, clock, "Ownerchar", names...)
	for _, n := range group.Tanks {
		fake.SetBotHP(n, 1200, 1200)
	}
	for _, n := range group.Healers {
		fake.SetBotPower(n, 0, 1000, 1000) // the raid's healers are its mana users
	}
	if clearBoss {
		fake.ClearBosses()
	}
	if mut != nil {
		mut(fake)
	}
	cfg := PlayConfig{
		Plan: route.Name, RunID: "play-raid", Raid: group,
		Bots: [4]string{group.Tanks[0], group.Healers[0], group.DPS[0], group.DPS[1]},
	}
	return &playRig{
		fake: fake, route: route, cfg: cfg,
		ports: PlayPorts{Owner: fake.Module, Group: fake, Player: fake, World: fake, Walker: fake, Clock: clock},
	}
}

// TestPlayRouteRaidStillRefused guards the five-bot path: a player run through --bots keeps refusing a raid plan.
func TestPlayRouteRaidStillRefused(t *testing.T) {
	if _, err := NewPlayRoute(raidPlanSpec(10)); err == nil {
		t.Fatal("the five-bot player route accepted a raid plan")
	} else if !strings.Contains(err.Error(), "kind") {
		t.Fatalf("refusal %v does not name kind", err)
	}
}

// TestPlayRaidRouteNeedsRaidBlock: the player-led raid route takes a raid plan with its raid block and refuses a plan
// without one.
func TestPlayRaidRouteNeedsRaidBlock(t *testing.T) {
	plan := raidPlanSpec(20)
	route := mustPlayRaidRoute(t, plan)
	if route.Raid == nil || route.Raid.Size != 20 {
		t.Fatalf("the route's raid block = %+v; want the plan's", route.Raid)
	}
	for _, c := range []struct {
		name string
		mut  func(*dungeon.Plan)
	}{
		{"no raid block", func(p *dungeon.Plan) { p.Raid = nil }},
		{"not a raid plan", func(p *dungeon.Plan) { p.Kind = "" }},
	} {
		p := raidPlanSpec(20)
		c.mut(p)
		if _, err := NewPlayRaidRoute(p); err == nil {
			t.Fatalf("%s was accepted", c.name)
		} else if !strings.Contains(err.Error(), "raid block") {
			t.Fatalf("%s: refusal %v does not name the raid block", c.name, err)
		}
	}
}

// TestValidatePlayRaid: the group's bounds are checked before anything is sent.
func TestValidatePlayRaid(t *testing.T) {
	spec := &dungeon.RaidSpec{Size: 20}
	if err := ValidatePlayRaid(raidGroup(14), spec); err != nil {
		t.Fatalf("a nineteen-bot group of a twenty-member raid was refused: %v", err)
	}
	if err := ValidatePlayRaid(raidGroup(15), spec); err == nil {
		t.Fatal("twenty bots for a twenty-member raid were accepted (this character is the twentieth)")
	}
	cases := []struct {
		name  string
		group *PlayRaid
		want  string
	}{
		{"four bots", &PlayRaid{Tanks: []string{"Aaa"}, Healers: []string{"Bbb"}, DPS: []string{"Ccc", "Ddd"}}, "5 to 19"},
		{"no healer", &PlayRaid{Tanks: raidNames("Raidtank", 2), DPS: raidNames("Raiddps", 3)}, "no healer"},
		{"no tank", &PlayRaid{Healers: raidNames("Raidheal", 2), DPS: raidNames("Raiddps", 3)}, "no tank"},
		{"one dps", &PlayRaid{Tanks: raidNames("Raidtank", 2), Healers: raidNames("Raidheal", 2), DPS: raidNames("Raiddps", 1)}, "at least 2"},
		{"size plus one", raidGroup(15), "5 to 19"},
		{"a duplicate", &PlayRaid{Tanks: raidNames("Raidtank", 2), Healers: raidNames("Raidheal", 3), DPS: append(raidNames("Raidtank", 1), raidNames("Raiddps", 10)...)}, "named twice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidatePlayRaid(c.group, spec)
			if err == nil {
				t.Fatalf("%s was accepted", c.name)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("refusal %v does not say %q", err, c.want)
			}
		})
	}
	// Without the plan's block the core's own bound applies: forty members, this character one of them.
	if err := ValidatePlayRaid(raidGroup(34), nil); err != nil {
		t.Fatalf("a full raid of thirty-nine bots was refused without a raid block: %v", err)
	}
	if err := ValidatePlayRaid(raidGroup(35), nil); err == nil {
		t.Fatal("forty bots were accepted without a raid block (the core's raid holds forty with this character)")
	}
}

// TestPlayRaidFormConverts: the group is converted to a raid once its first bot stands online and before the second
// add — the fake refuses a sixth member of a party — and every bot of the raid joins.
func TestPlayRaidFormConverts(t *testing.T) {
	rig := newRaidRig(t, raidGroup(15), true, nil)
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if rig.fake.ConvertCalls != 1 {
		t.Fatalf("convert calls = %d; want 1", rig.fake.ConvertCalls)
	}
	if !rig.fake.RaidGroup {
		t.Fatal("the group was never a raid")
	}
	if len(res.States) < 3 || res.States[1] != StateForm {
		t.Fatalf("states = %v; want FORM", res.States)
	}
	firstAdd := playActionAt(rig.fake.Actions, ".bot add "+rig.cfg.Raid.Tanks[0])
	convert := playActionAt(rig.fake.Actions, "convert-raid")
	secondAdd := playActionAt(rig.fake.Actions, ".bot add "+rig.cfg.Raid.Tanks[1])
	if firstAdd < 0 || convert < 0 || secondAdd < 0 {
		t.Fatalf("adds/convert at %d/%d/%d; want all three", firstAdd, convert, secondAdd)
	}
	if !(firstAdd < convert && convert < secondAdd) {
		t.Fatalf("the convert came at %d between the adds at %d and %d; want it after the first and before the second",
			convert, firstAdd, secondAdd)
	}
	for _, name := range append(append(append([]string{}, rig.cfg.Raid.Tanks...), rig.cfg.Raid.Healers...), rig.cfg.Raid.DPS...) {
		if playCountLines(rig.fake.Actions, ".bot add "+name) != 1 {
			t.Fatalf("%s was not added exactly once", name)
		}
	}
	if rig.fake.MaxRoster != 21 {
		t.Fatalf("the largest roster = %d; want 21 (this character and the twenty bots)", rig.fake.MaxRoster)
	}
}

// TestPlayRaidLayoutMoves: every layout entry is moved after the last add into a subgroup that has room, and is
// recorded in file order. (A full subgroup's line is a swap: TestPlayRaidLayoutSwapsIntoFullSubgroup.)
func TestPlayRaidLayoutMoves(t *testing.T) {
	group := raidGroup(15)
	group.Layout = []RaidSlot{{Name: group.Tanks[1], Subgroup: 5}, {Name: group.DPS[0], Subgroup: 6}}
	rig := newRaidRig(t, group, true, nil)
	Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if len(rig.fake.RaidMoves) != 2 || rig.fake.RaidMoves[0] != group.Layout[0] || rig.fake.RaidMoves[1] != group.Layout[1] {
		t.Fatalf("moves = %+v; want %+v", rig.fake.RaidMoves, group.Layout)
	}
	lastAdd := playActionAt(rig.fake.Actions, ".bot add "+group.DPS[len(group.DPS)-1])
	firstMove := playActionAt(rig.fake.Actions, "raid-move "+group.Layout[0].Name)
	if lastAdd < 0 || firstMove < 0 || firstMove < lastAdd {
		t.Fatalf("the first move came at %d and the last add at %d; want the move after the add", firstMove, lastAdd)
	}
}

// TestPlayRaidGroupUnsupported: a group port with no raid of its own stops the run by name instead of forming half a
// raid.
func TestPlayRaidGroupUnsupported(t *testing.T) {
	rig := newRaidRig(t, raidGroup(15), true, nil)
	ports := rig.ports
	ports.Group = &plainGroup{fake: rig.fake}
	res := Play(context.Background(), rig.route, ports, rig.cfg)
	if res.Stop != "raid-group-unsupported" {
		t.Fatalf("stop = %q; want raid-group-unsupported", res.Stop)
	}
}

// plainGroup is a GroupPort with no raid: the fake's reads and five-bot commands only.
type plainGroup struct{ fake *PlayFake }

func (g *plainGroup) Roster() []PartyMember      { return g.fake.Roster() }
func (g *plainGroup) MemberFacts() []MemberFacts { return g.fake.MemberFacts() }
func (g *plainGroup) RequestStats(ctx context.Context, guids []wire.GUID) error {
	return g.fake.RequestStats(ctx, guids)
}
func (g *plainGroup) Leader() wire.GUID { return g.fake.Leader() }
func (g *plainGroup) LootMethod(method party.LootMethod, threshold int) error {
	return g.fake.LootMethod(method, threshold)
}
func (g *plainGroup) Mark(target wire.GUID, mark party.Mark) error { return g.fake.Mark(target, mark) }
func (g *plainGroup) Disband() error                               { return g.fake.Disband() }

// TestPlayRaidAllDPSOrdered: every damage dealer of the raid — and the off-tank — is ordered onto the skull, not just
// a party's two.
func TestPlayRaidAllDPSOrdered(t *testing.T) {
	group := raidGroup(12)
	rig := newRaidRig(t, group, false, func(f *PlayFake) { f.SpawnPacks() })
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "raid-boss-reached" {
		t.Fatalf("stop = %q; want raid-boss-reached (the pack was fought, the boss stop follows)", res.Stop)
	}
	attackers := append(append([]string{}, group.DPS...), group.Tanks[1])
	for _, name := range attackers {
		if playCountLines(rig.fake.Actions, ".bot attack "+name) == 0 {
			t.Fatalf("%s was never ordered onto the skull", name)
		}
	}
	if playCountLines(rig.fake.Actions, ".bot attack "+group.Tanks[0]) == 0 {
		t.Fatal("the pull tank was never ordered onto the skull")
	}
}

// TestPlayRaidRegroupFar20: a raid's member left behind is read by the party gate — the seventeenth bot of the roster,
// 80 yd out, gets its follow order.
func TestPlayRaidRegroupFar20(t *testing.T) {
	group := raidGroup(15)
	left := group.DPS[11] // the group's seventeenth bot: two tanks, three healers, then the damage dealers
	rig := newRaidRig(t, group, true, func(f *PlayFake) {
		f.BotPos[strings.ToLower(left)] = Vec3{180, 0, 0} // 80 yd from the agent at the portal
		f.Stuck[strings.ToLower(left)] = true
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop == "" {
		t.Fatal("the run never stopped")
	}
	if playCountLines(rig.fake.Actions, ".bot follow "+left) == 0 {
		t.Fatalf("%s was never told to follow: actions %v", left, rig.fake.Actions)
	}
}

// TestPlayRaidHealerRezAny: any living healer may raise, not only the first of the roster.
func TestPlayRaidHealerRezAny(t *testing.T) {
	group := raidGroup(15)
	rig := newRaidRig(t, group, true, nil)
	// The group as FORM leaves it: every bot online and in the party (a run's cleanup would log them out again).
	for _, b := range rig.fake.GoldenOwner.Bots {
		b.Online, b.InParty = true, true
	}
	p := &playRun{cfg: rig.cfg, ports: rig.ports}
	if !p.healerCanRez() {
		t.Fatal("a raid with three living healers says no healer may raise")
	}
	for _, name := range group.Healers {
		b := rig.fake.bot(name)
		b.Dead = true
	}
	// The first two are dead, the third raises: the healers are one role, not one slot.
	b := rig.fake.bot(group.Healers[2])
	b.Dead = false
	if !p.healerCanRez() {
		t.Fatal("the third healer is alive and the run says no healer may raise")
	}
	for _, name := range group.Healers {
		rig.fake.bot(name).Dead = true
	}
	if p.healerCanRez() {
		t.Fatal("every healer is dead and the run says one may raise")
	}
}

// TestPlayRaidStopsAtBoss: a player-led raid stops at the first boss it reaches — the boss fight belongs to the
// module's raid watch — and its record says so.
func TestPlayRaidStopsAtBoss(t *testing.T) {
	rig := newRaidRig(t, raidGroup(15), false, nil)
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "raid-boss-reached" {
		t.Fatalf("stop = %q; want raid-boss-reached", res.Stop)
	}
	if res.Clear {
		t.Fatal("the run counts a boss stop as a clear")
	}
	if !strings.Contains(strings.Join(res.States, " "), StateBoss) {
		t.Fatalf("states = %v; want the BOSS state", res.States)
	}
	tf, err := trace.Read(res.Trace)
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	seen := false
	for _, ev := range tf.Events {
		if ev.Ev == "raid_boss_reached" {
			seen = true
		}
	}
	if !seen {
		t.Fatal("the trace has no raid_boss_reached event")
	}
}

// TestPlayRaidTraceSlots: the record of a raid names no character: every member is its role and number, and the
// convert, the moves and the adds are recorded that way.
func TestPlayRaidTraceSlots(t *testing.T) {
	group := raidGroup(15)
	group.Layout = []RaidSlot{{Name: group.DPS[0], Subgroup: 3}}
	rig := newRaidRig(t, group, true, nil)
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	raw, err := os.ReadFile(res.Trace)
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	for _, name := range append(append(append([]string{}, group.Tanks...), group.Healers...), group.DPS...) {
		if strings.Contains(string(raw), name) {
			t.Fatalf("the trace names %q", name)
		}
	}
	tf, err := trace.Read(res.Trace)
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	slots := map[string]bool{}
	for _, ev := range tf.Events {
		if b, ok := ev.D["bot"].(string); ok {
			slots[b] = true
		}
	}
	for _, want := range []string{"tank1", "tank2", "heal1", "heal3", "dps1", "dps15"} {
		if !slots[want] {
			t.Fatalf("the trace has no %q slot (slots %v)", want, slots)
		}
	}
}

// TestPlayRaidLayoutSwapsIntoFullSubgroup: the core drops a plain move into a subgroup that already holds five, so a
// layout line into a full subgroup trades places with a member it holds — the first in roster order that the layout
// does not place there — and the layout lands.
func TestPlayRaidLayoutSwapsIntoFullSubgroup(t *testing.T) {
	group := raidGroup(15)
	mover := group.Tanks[0] // subgroup 1, which holds five with this character
	group.Layout = []RaidSlot{{Name: mover, Subgroup: 4}}
	rig := newRaidRig(t, group, true, nil)
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop == "raid-move" {
		t.Fatalf("the move into a full subgroup stopped the run raid-move (states %v)", res.States)
	}
	if len(rig.fake.RaidMoves) != 0 {
		t.Fatalf("plain moves = %+v; want none (subgroup 4 was full)", rig.fake.RaidMoves)
	}
	if len(rig.fake.RaidSwaps) != 1 {
		t.Fatalf("swaps = %+v; want one", rig.fake.RaidSwaps)
	}
	sw := rig.fake.RaidSwaps[0]
	// Raiddpsj is the first member of subgroup 4 in roster order and the layout does not place it there.
	if sw.Name != mover || sw.Subgroup != 4 || sw.SwapWith != "Raiddpsj" {
		t.Fatalf("swap = %+v; want %s with Raiddpsj into subgroup 4", sw, mover)
	}
	if got := rig.fake.Subgroups[strings.ToLower(mover)]; got != 4 {
		t.Fatalf("%s is in subgroup %d; want 4", mover, got)
	}
	if got := rig.fake.Subgroups["raiddpsj"]; got != 1 {
		t.Fatalf("the swapped member is in subgroup %d; want %d", got, 1)
	}
	events := playTraceEvents(t, res, "raid_move")
	if len(events) != 1 || events[0].D["swap_with"] != "dps10" {
		t.Fatalf("raid_move events = %+v; want one naming the swap partner dps10", events)
	}
}

// TestPlayRaidLayoutRefusedWhenItCannotFit: a layout no move can satisfy — six members named into one subgroup, or a
// name the party does not hold — stops raid-move before any packet, and the trace says why.
func TestPlayRaidLayoutRefusedWhenItCannotFit(t *testing.T) {
	group := raidGroup(15)
	six := []RaidSlot{
		{Name: group.Tanks[0], Subgroup: 1}, {Name: group.Tanks[1], Subgroup: 1},
		{Name: group.Healers[0], Subgroup: 1}, {Name: group.Healers[1], Subgroup: 1},
		{Name: group.Healers[2], Subgroup: 1}, {Name: group.DPS[0], Subgroup: 1},
	}
	for _, c := range []struct {
		name   string
		layout []RaidSlot
		want   string
	}{
		{"six members", six, "a raid subgroup holds"},
		{"an unknown name", []RaidSlot{{Name: "Nobody", Subgroup: 2}}, "is not in the party"},
	} {
		t.Run(c.name, func(t *testing.T) {
			group := raidGroup(15)
			group.Layout = c.layout
			rig := newRaidRig(t, group, true, nil)
			rig.cfg.Out = t.TempDir()
			res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
			if res.Stop != "raid-move" {
				t.Fatalf("stop = %q; want raid-move", res.Stop)
			}
			if len(rig.fake.RaidMoves) != 0 || len(rig.fake.RaidSwaps) != 0 {
				t.Fatalf("the refusal sent moves %+v / swaps %+v", rig.fake.RaidMoves, rig.fake.RaidSwaps)
			}
			events := playTraceEvents(t, res, "raid_layout_refused")
			if len(events) != 1 {
				t.Fatalf("raid_layout_refused events = %d; want one", len(events))
			}
			if msg, _ := events[0].D["error"].(string); !strings.Contains(msg, c.want) {
				t.Fatalf("refusal = %q; want %q", msg, c.want)
			}
		})
	}
}

// TestPlayRaidSplitNote: a group whose split differs from the plan's raid block is one note — a trace event and a
// line in the summary — never a refusal.
func TestPlayRaidSplitNote(t *testing.T) {
	group := raidGroup(10) // the plan's block plans fifteen damage dealers
	rig := newRaidRig(t, group, true, nil)
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	want := "the raid group's split is 2 tank(s), 3 healer(s) and 10 damage dealer(s); the plan plans 2, 3 and 15"
	switch res.Stop {
	case "raid-convert", "raid-move", "raid-group-unsupported":
		t.Fatalf("stop = %q; the split must not refuse the run", res.Stop)
	}
	found := false
	for _, note := range res.Notes {
		if strings.Contains(note, want) {
			found = true
		}
	}
	if !found {
		t.Fatalf("notes = %v; want the split note %q", res.Notes, want)
	}
	events := playTraceEvents(t, res, "note")
	if len(events) == 0 {
		t.Fatal("the trace has no note event")
	}
	found = false
	for _, ev := range events {
		if text, _ := ev.D["text"].(string); strings.Contains(text, want) {
			found = true
		}
	}
	if !found {
		t.Fatalf("note events = %+v; want the split note", events)
	}
	raw, err := os.ReadFile(res.SummaryFile)
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	var sum RunSummary
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatalf("summary: %v", err)
	}
	found = false
	for _, note := range sum.Notes {
		if strings.Contains(note, want) {
			found = true
		}
	}
	if !found {
		t.Fatalf("summary notes = %v; want the split note", sum.Notes)
	}
}

// TestPlayRaidRegroupsForABotBeyondTheFirstFour: a raid bot down in the fight that is not one of the four slots the
// config's Bots names is still a member down: the run regroups for it and names its slot.
func TestPlayRaidRegroupsForABotBeyondTheFirstFour(t *testing.T) {
	group := raidGroup(12)
	downed := group.DPS[len(group.DPS)-1] // dps12, past the config's four slots
	var once bool
	rig := newRaidRig(t, group, false, func(f *PlayFake) {
		f.SpawnPacks()
		f.OnFightTick = func(f *PlayFake) {
			if once {
				return
			}
			once = true
			for _, b := range f.GoldenOwner.Bots {
				if strings.EqualFold(b.Name, downed) {
					b.Dead = true
					f.Clock.After(30*time.Second, func() { b.Dead = false })
				}
			}
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "raid-boss-reached" {
		t.Fatalf("stop = %q; want the run to regroup and walk on to the boss (states %v)", res.Stop, res.States)
	}
	groups := playTraceEvents(t, res, "regroup")
	if len(groups) == 0 {
		t.Fatal("the run never regrouped for the downed bot")
	}
	named := false
	for _, ev := range groups {
		if strings.Contains(fmt.Sprint(ev.D["down"]), "dps12") {
			named = true
		}
	}
	if !named {
		t.Fatalf("regroup events = %+v; want one naming dps12", groups)
	}
}

// TestPlayRaidJoinedBossEndsTheRunAfterTheFight: a boss that aggroes on the party by itself is fought through the
// joined fight, and the raid stops raid-boss-reached as soon as that fight ends — the boss's own pull is never walked
// to. The stop's event is marked after_fight, which the boss state's own stop is not.
func TestPlayRaidJoinedBossEndsTheRunAfterTheFight(t *testing.T) {
	stand := Vec3{40, 0, 0}
	group := raidGroup(12)
	rig := newRaidRig(t, group, false, func(f *PlayFake) {
		f.SpawnPacks()
		f.SpawnBosses()
		boss, ok := f.UnitOf(200)
		if !ok {
			t.Fatal("the plan's boss has no unit in the view")
		}
		jumped := false
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if jumped || f.SelfMap != f.Route.Map || dist3(to, stand) > 0.01 {
				return
			}
			jumped = true
			back := Vec3{stand[0] - 100, stand[1], stand[2]}
			for _, name := range append(append(append([]string{}, group.Tanks...), group.Healers...), group.DPS...) {
				key := strings.ToLower(name)
				delete(f.Moved, key)
				f.BotPos[key] = back
			}
			f.AggroUnit(boss.GUID)
		}
	})
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "raid-boss-reached" {
		t.Fatalf("stop = %q; want raid-boss-reached (states %v)", res.Stop, res.States)
	}
	if len(playTraceEvents(t, res, "fight_join")) == 0 {
		t.Fatal("the boss was not fought through the joined fight")
	}
	events := playTraceEvents(t, res, "raid_boss_reached")
	afterFight := false
	for _, ev := range events {
		if ev.D["after_fight"] == true {
			afterFight = true
		}
	}
	if !afterFight {
		t.Fatalf("raid_boss_reached events = %+v; want the fight's own (after_fight)", events)
	}
}

// raidRosterNames is every bot of a raid group, in FORM's order.
func raidRosterNames(group *PlayRaid) []string {
	names := append(append([]string{}, group.Tanks...), group.Healers...)
	return append(names, group.DPS...)
}

// raidEntryScript is a raid test's group port over the fake: the fake's own roster, with the bots' places scripted
// from the first read on the instance map. BotPos alone cannot place a bot far only after the entrance trigger (a
// bot far on the portal map stops TRAVEL), and the map change is when the live run's raid strung out.
type raidEntryScript struct {
	*PlayFake
	started bool
	start   func(f *PlayFake)
}

// Roster is the fake's roster, with the script started on the raid's first read inside the instance.
func (g *raidEntryScript) Roster() []PartyMember {
	if !g.started && g.SelfMap == g.Route.Map {
		g.started = true
		g.start(g.PlayFake)
	}
	return g.PlayFake.Roster()
}

// TestPlayRaidEntryGathersBeforeFirstWalk: a raid whose bots are 200 yd behind on the instance map gathers at the
// entrance before the leader walks: no pull_stand and no leg walk until every one of the 19 stands within
// PlayRaidEntryYd, one raid_gather and one raid_gathered, then the run is the run it was.
func TestPlayRaidEntryGathersBeforeFirstWalk(t *testing.T) {
	group := raidGroup(14) // nineteen bots beside the leader
	far := append(append(append([]string{}, group.Tanks...), group.Healers...), group.DPS[:7]...)
	rig := newRaidRig(t, group, true, nil)
	var entry time.Time
	earlyWalks := 0
	rig.fake.OnWalk = func(f *PlayFake, to Vec3) {
		if f.SelfMap == f.Route.Map && !entry.IsZero() && f.Clock.Now().Before(entry.Add(32*time.Second)) {
			earlyWalks++
		}
	}
	script := &raidEntryScript{PlayFake: rig.fake}
	script.start = func(f *PlayFake) {
		entry = f.Clock.Now()
		for _, name := range far {
			key := strings.ToLower(name)
			f.BotPos[key] = Vec3{210, 0, 0} // 200 yd from the entrance
			f.Stuck[key] = true             // the follow order does not move a bot that walks by itself
		}
		// The twelve walk in over 40 s, 25 yd per 5 s; once they stand with the leader they follow it.
		for step := 1; step <= 8; step++ {
			f.Clock.After(time.Duration(step*5)*time.Second, func() {
				x := float32(210 - 25*step)
				for _, name := range far {
					f.BotPos[strings.ToLower(name)] = Vec3{x, 0, 0}
				}
				if step == 8 {
					for _, name := range far {
						key := strings.ToLower(name)
						delete(f.Stuck, key)
						f.Moved[key] = true
					}
				}
			})
		}
	}
	rig.ports.Group = script
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear after the gather (states %v)", res.Stop, res.States)
	}
	gather := playTraceEvents(t, res, "raid_gather")
	if len(gather) != 1 {
		t.Fatalf("raid_gather events = %d; want one", len(gather))
	}
	if bots, _ := gather[0].D["bots"].(float64); int(bots) != len(far) {
		t.Fatalf("raid_gather bots = %v; want %d", gather[0].D["bots"], len(far))
	}
	if yd, _ := gather[0].D["yd"].(float64); int(yd) != 200 {
		t.Fatalf("raid_gather yd = %v; want 200", gather[0].D["yd"])
	}
	gathered := playTraceEvents(t, res, "raid_gathered")
	if len(gathered) != 1 {
		t.Fatalf("raid_gathered events = %d; want one", len(gathered))
	}
	if s, _ := gathered[0].D["s"].(float64); s < 30 || s > 42 {
		t.Fatalf("raid_gathered s = %v; want the walk in of about 40 s", gathered[0].D["s"])
	}
	if gather[0].T > gathered[0].T {
		t.Fatalf("raid_gathered at %d before raid_gather at %d", gathered[0].T, gather[0].T)
	}
	for _, ev := range playTraceEvents(t, res, "pull_stand") {
		if ev.T < gathered[0].T {
			t.Fatalf("pull_stand at %d before the raid gathered at %d", ev.T, gathered[0].T)
		}
	}
	if earlyWalks != 0 {
		t.Fatalf("the leader walked %d time(s) before the raid was together", earlyWalks)
	}
	if len(rig.fake.Walks) == 0 {
		t.Fatal("the run never walked the leg after the gather")
	}
}

// TestPlayRaidEntryGatherStopsStraggler: one bot stays 200 yd away: the ladder follows it at 30 s, tries the summon
// at 90 s and stops the run at 150 s naming it, and the leader never walks a leg.
func TestPlayRaidEntryGatherStopsStraggler(t *testing.T) {
	group := raidGroup(14)
	stray := group.DPS[0]
	rig := newRaidRig(t, group, true, nil)
	script := &raidEntryScript{PlayFake: rig.fake}
	script.start = func(f *PlayFake) {
		key := strings.ToLower(stray)
		f.BotPos[key] = Vec3{210, 0, 0} // 200 yd from the entrance, and it stays there
		f.Stuck[key] = true
	}
	rig.ports.Group = script
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !strings.HasPrefix(res.Stop, "straggler") {
		t.Fatalf("stop = %q; want a straggler stop", res.Stop)
	}
	if !strings.Contains(res.Stop, "@200yd") {
		t.Fatalf("stop = %q; want the straggler's 200 yd", res.Stop)
	}
	if n := playCountLines(rig.fake.Actions, ".bot follow "+stray); n != 1 {
		t.Fatalf("follow orders for %s = %d; want one at the ladder's 30 s", stray, n)
	}
	if n := playCountLines(rig.fake.Actions, ".bot summon "+stray); n != 1 {
		t.Fatalf("summon orders for %s = %d; want one at the ladder's 90 s", stray, n)
	}
	if len(rig.fake.Walks) != 0 {
		t.Fatalf("the leader walked %d time(s) before the raid gathered", len(rig.fake.Walks))
	}
	gather := playTraceEvents(t, res, "raid_gather")
	if len(gather) != 1 {
		t.Fatalf("raid_gather events = %d; want one naming the straggler", len(gather))
	}
	if len(playTraceEvents(t, res, "raid_gathered")) != 0 {
		t.Fatal("raid_gathered was recorded although the raid never came together")
	}
}

// TestPlayRaidEntryGatherResumesAtEnterAfterADeath: a member down during the entrance gather is the regroup's, and
// the recovery comes back to ENTER: the raid gathers before its first walk even when a death interrupted the wait.
func TestPlayRaidEntryGatherResumesAtEnterAfterADeath(t *testing.T) {
	group := raidGroup(12)
	rig := newRaidRig(t, group, true, nil)
	for _, b := range rig.fake.GoldenOwner.Bots {
		b.Online, b.InParty = true, true // the group FORM leaves behind
	}
	for _, name := range []string{group.DPS[0], group.DPS[1]} {
		key := strings.ToLower(name)
		rig.fake.BotPos[key] = Vec3{210, 0, 0} // 200 yd from the entrance, and neither comes back
		rig.fake.Stuck[key] = true
	}
	rig.cfg.Out = t.TempDir()
	p := newPlayRun(rig.route, rig.ports, rig.cfg)
	rig.fake.Clock.After(2*time.Second, func() { rig.fake.bot(group.DPS[1]).Dead = true })
	if next := p.enter(context.Background()); next != "" {
		t.Fatalf("enter = %q; want the regroup's own stop", next)
	}
	if p.stall != StateWipe {
		t.Fatalf("stall = %q; want the regroup of a member down", p.stall)
	}
	if p.resume != StateEnter {
		t.Fatalf("resume = %q; want ENTER: the recovery must come back to the gather, not to the leg walk", p.resume)
	}
}

// TestPlayRaidEntryNoGatherWhenTogether: a raid already within PlayRaidEntryYd at the entrance records neither event:
// the normal case stays silent.
func TestPlayRaidEntryNoGatherWhenTogether(t *testing.T) {
	rig := newRaidRig(t, raidGroup(12), true, nil)
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "clear" {
		t.Fatalf("stop = %q; want clear (states %v)", res.Stop, res.States)
	}
	if n := len(playTraceEvents(t, res, "raid_gather")) + len(playTraceEvents(t, res, "raid_gathered")); n != 0 {
		t.Fatalf("the raid entered together and %d gather event(s) were recorded", n)
	}
	if len(playTraceEvents(t, res, "entered")) != 1 {
		t.Fatal("the run did not record its entrance")
	}
}

// TestPlayPartyEntryUnchanged: the five-bot party keeps its entrance exactly: a bot 200 yd behind on the instance map
// gets no raid gather, and the run walks its first leg and stops on its own straggler ladder as before.
func TestPlayPartyEntryUnchanged(t *testing.T) {
	rig := newPlayRig(t, nil)
	script := &raidEntryScript{PlayFake: rig.fake}
	script.start = func(f *PlayFake) {
		key := strings.ToLower(playBots[3])
		f.BotPos[key] = Vec3{10, 0, 200} // 200 yd from the entrance, off the leg's line
		f.Stuck[key] = true
	}
	rig.ports.Group = script
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if n := len(playTraceEvents(t, res, "raid_gather")) + len(playTraceEvents(t, res, "raid_gathered")); n != 0 {
		t.Fatalf("a five-bot party recorded %d raid gather event(s)", n)
	}
	if !slices.Contains(res.States, StateLegWalk) {
		t.Fatalf("states = %v; want the party's own leg walk", res.States)
	}
	if !strings.HasPrefix(res.Stop, "straggler") {
		t.Fatalf("stop = %q; want the party's own straggler stop", res.Stop)
	}
}

// TestPlayRaidFirstPullGatherAfterSpentEpisode (part B): a gate that spent its episode before the raid's first leg
// leaves p.regroupSince set; the entry gather clears it, so the first pull's gather runs its own hold (regroup_hold
// with why "gather") instead of returning at once.
func TestPlayRaidFirstPullGatherAfterSpentEpisode(t *testing.T) {
	group := raidGroup(12)
	rig := newRaidRig(t, group, true, nil)
	for _, b := range rig.fake.GoldenOwner.Bots {
		b.Online, b.InParty = true, true // the group FORM leaves behind
	}
	// The walk gate spends its attempts before the raid enters: every bot stands 100 yd back and does not follow.
	for _, name := range raidRosterNames(group) {
		key := strings.ToLower(name)
		rig.fake.BotPos[key] = Vec3{0, 0, 0}
		rig.fake.Stuck[key] = true
	}
	rig.cfg.Out = t.TempDir()
	p := newPlayRun(rig.route, rig.ports, rig.cfg)
	if !p.holdGate(context.Background(), "walk") {
		t.Fatal("the walk gate stopped the run instead of spending its attempts")
	}
	if p.regroupSince.IsZero() {
		t.Fatal("the spent walk gate left no episode to clear")
	}
	// The party comes back and the raid enters: the entry gather starts the first leg with a fresh episode.
	for _, name := range raidRosterNames(group) {
		rig.fake.Moved[strings.ToLower(name)] = true
	}
	if next := p.enter(context.Background()); next != StateLegWalk {
		t.Fatalf("enter = %q; want LEG_WALK", next)
	}
	if !p.regroupSince.IsZero() {
		t.Fatal("the entry gather left the spent episode set: the first pull's gather would skip its hold")
	}
	// The pull's stand is the entrance itself, so the gather begins where the leader already stands (no approach walk
	// between the entry gather and the pull's own gather).
	rig.route.Legs[0].Groups[0].Approach = []Vec3{{10, 0, 0}}
	// The party is left behind again right before the first pull's gather, and comes back while it holds.
	for _, name := range raidRosterNames(group) {
		key := strings.ToLower(name)
		delete(rig.fake.Moved, key)
		rig.fake.BotPos[key] = Vec3{-90, 0, 0} // 100 yd from the entrance at (10, 0, 0)
		rig.fake.Stuck[key] = true
	}
	rig.fake.Clock.After(10*time.Second, func() {
		for _, name := range raidRosterNames(group) {
			rig.fake.Moved[strings.ToLower(name)] = true
		}
	})
	g, ok := p.route.GroupByID(0)
	if !ok {
		t.Fatal("the test plan has no pull group 0")
	}
	if !p.pullApproach(context.Background(), g) {
		t.Fatal("the first pull's gather did not finish")
	}
	p.finish()
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	gathered := false
	for _, hold := range events(tf, "regroup_hold") {
		if why, _ := hold.D["why"].(string); why == "gather" {
			gathered = true
		}
	}
	if !gathered {
		t.Fatal("the first pull's gather skipped its hold after the spent episode")
	}
}

// --- the raid wipe's recovery (#108 R5): the player's `.bot revive ... here` ---

// raidWipeRig is a player-led raid inside the instance with every bot down where it stands and the leader alive: the
// state wipe() finds after its own ghost walk and healer wait. It uses the 19-bot group a twenty-member raid allows.
func raidWipeRig(t *testing.T) (*playRig, *PlayRaid) {
	t.Helper()
	group := raidGroup(14) // two tanks, three healers and fourteen damage dealers: nineteen bots
	rig := newRaidRig(t, group, true, nil)
	rig.fake.SelfPos, rig.fake.GoldenOwner.SelfMap = rig.route.Entrance, rig.route.Map
	for _, name := range raidRosterNames(group) {
		b := rig.fake.bot(name)
		b.Online, b.InParty, b.Dead, b.Ghost = true, true, true, false
		b.Map = rig.route.Map
	}
	rig.cfg.Out = t.TempDir()
	return rig, group
}

// raidWipeRun opens the run in the state wipe() is entered from after a wipe: the mark that the whole party was down
// (the leader has since been raised) is set, so the budget is spent as it is in the run.
func raidWipeRun(rig *playRig) *playRun {
	p := newPlayRun(rig.route, rig.ports, rig.cfg)
	p.wipeLatched = true
	return p
}

// playReviveLines are the `.bot revive` lines the fake module got, in order.
func playReviveLines(f *PlayFake) []PlaySend {
	return f.Lines(".bot revive ")
}

// playRevivePaced fails when more than per of the lines fall inside any one-second window: a chat command is a
// packet, and the core throttles them like any other.
func playRevivePaced(t *testing.T, lines []PlaySend, per int) {
	t.Helper()
	for i := range lines {
		n := 0
		for j := range lines {
			if !lines[j].At.Before(lines[i].At) && lines[j].At.Sub(lines[i].At) < time.Second {
				n++
			}
		}
		if n > per {
			t.Fatalf("%d revive lines fell in the second from %v (line %d of %v)", n, lines[i].At, i, len(lines))
		}
	}
}

// TestPlayRaidWipeRevivesEveryBot: the raid slice has no corpse run, so a wipe is recovered with `.bot revive <bot>
// here` for every down bot, paced at four a second, and the recovery ends as `recovered`.
func TestPlayRaidWipeRevivesEveryBot(t *testing.T) {
	rig, group := raidWipeRig(t)
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	lines := playReviveLines(rig.fake)
	if len(lines) != 19 {
		t.Fatalf("revive lines = %d; want 19 (one per down bot of the raid)", len(lines))
	}
	for _, name := range raidRosterNames(group) {
		if n := playCountLines(rig.fake.Actions, ".bot revive "+name+" here"); n != 1 {
			t.Fatalf("%s got %d `.bot revive ... here` lines; want one", name, n)
		}
	}
	if whispers := playWhispers(rig.fake); len(whispers) != 0 {
		t.Fatalf("whispers = %v; want none in the raid slice (the corpse run does nothing there)", whispers)
	}
	playRevivePaced(t, lines, revivePerSecond)
	if pr := p.playRecord(p.now()); pr.LinesByPrefix[".bot revive"] != 19 || pr.GMLines != 0 {
		t.Fatalf("play record = %d `.bot revive` lines, %d gm lines; want 19 and 0", pr.LinesByPrefix[".bot revive"], pr.GMLines)
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if n := len(events(tf, "recovered")); n != 1 {
		t.Fatalf("recovered events = %d; want one", n)
	}
	if n := len(events(tf, "bot_revive")); n != 19 {
		t.Fatalf("bot_revive events = %d; want one per raise", n)
	}
	for _, e := range events(tf, "bot_revive") {
		if here, _ := e.D["here"].(bool); !here {
			t.Fatalf("bot_revive = %v; want every raise sent with here", e.D)
		}
	}
	if n := len(events(tf, "bot_revive_refused")); n != 0 {
		t.Fatalf("bot_revive_refused events = %d; want every raise ok", n)
	}
}

// TestPlayRaidWipeReviveRetriesInCombat: an in-combat refusal is asked again after the retry wait and then succeeds,
// while every other bot is raised once.
func TestPlayRaidWipeReviveRetriesInCombat(t *testing.T) {
	rig, group := raidWipeRig(t)
	blocked := group.Tanks[0] // the first member asked, so the refusal lands before the clock clears it
	rig.fake.bot(blocked).InCombat = true
	rig.fake.Clock.After(time.Second, func() { rig.fake.bot(blocked).InCombat = false })
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if n := playCountLines(rig.fake.Actions, ".bot revive "+blocked+" here"); n != 2 {
		t.Fatalf("%s got %d revive lines; want 2 (the in-combat refusal, then the raise)", blocked, n)
	}
	if n := len(playReviveLines(rig.fake)); n != 20 {
		t.Fatalf("revive lines = %d; want 20 (19 bots and one retry)", n)
	}
	if b := rig.fake.bot(blocked); b.Dead || b.Ghost {
		t.Fatalf("%s is still down after the retry", blocked)
	}
}

// TestPlayRaidWipeReviveOffLeavesTheDeadline: revive off refuses every raise at once; the recovery stays as it is and
// stops on its own deadline.
func TestPlayRaidWipeReviveOffLeavesTheDeadline(t *testing.T) {
	rig, _ := raidWipeRig(t)
	rig.fake.ReviveOff = true
	rig.cfg.Limits.Recover = 10 * time.Second
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != "" {
		t.Fatalf("wipe = %q; want it to end on the deadline", next)
	}
	if p.stopReason != "wipe-unrecovered" {
		t.Fatalf("stop = %q; want wipe-unrecovered", p.stopReason)
	}
	if n := len(playReviveLines(rig.fake)); n != 19 {
		t.Fatalf("revive lines = %d; want 19 (one refusal each, no retries)", n)
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	refused := events(tf, "bot_revive_refused")
	if len(refused) != 19 {
		t.Fatalf("bot_revive_refused events = %d; want one per raise", len(refused))
	}
	for _, e := range refused {
		if code, _ := e.D["code"].(string); code != botcmd.ReviveOff {
			t.Fatalf("bot_revive_refused = %v; want the revive-off code", e.D)
		}
	}
}

// TestPlayRaidWipeReviveHereRefusedRaisesInPlace: a destination refusal of `here` gets one more attempt without it,
// which raises the bot at its corpse; the recovery's own ladder brings it over.
func TestPlayRaidWipeReviveHereRefusedRaisesInPlace(t *testing.T) {
	rig, group := raidWipeRig(t)
	bot := group.DPS[0]
	rig.fake.bot(bot).HereRefused = true
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if n := playCountLines(rig.fake.Actions, ".bot revive "+bot+" here"); n != 1 {
		t.Fatalf("%s got %d `here` lines; want one", bot, n)
	}
	if n := playCountLines(rig.fake.Actions, ".bot revive "+bot); n != 2 {
		t.Fatalf("%s got %d revive lines; want 2 (here refused, then the raise at the corpse)", bot, n)
	}
	if b := rig.fake.bot(bot); b.Dead || b.Ghost {
		t.Fatalf("%s is still down after the in-place raise", bot)
	}
}

// TestPlayRaidWipeReviveWalksToASafeSpotFirst: the leader stands in the pack a wipe left alive, so no raise goes out
// from there: the leader walks back to the last cleared plan point first, and the first `.bot revive` comes after it.
func TestPlayRaidWipeReviveWalksToASafeSpotFirst(t *testing.T) {
	rig, _ := raidWipeRig(t)
	spot := Vec3{-50, 0, 0}
	rig.route.Legs[0].Start = spot
	rig.fake.SelfPos = Vec3{40, 20, 0} // the pull group's own position: in the pack
	rig.fake.AddUnit(Unit{GUID: fightGUID(90), Entry: 100, Pos: Vec3{43, 20, 0}})
	var walkedAt time.Time
	rig.fake.OnWalk = func(f *PlayFake, to Vec3) {
		if dist3(to, spot) <= PlayArriveYd {
			walkedAt = f.Clock.Now()
		}
	}
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	lines := playReviveLines(rig.fake)
	if len(lines) != 19 {
		t.Fatalf("revive lines = %d; want 19 (one per down bot of the raid)", len(lines))
	}
	if walkedAt.IsZero() {
		t.Fatal("the leader never walked to the safe spot")
	}
	if d := dist3(rig.fake.SelfPos, spot); d > PlayArriveYd {
		t.Fatalf("the leader stands %.1f yd from the safe spot; want it there before the raise", d)
	}
	if lines[0].At.Before(walkedAt) {
		t.Fatalf("the first revive came %v before the walk reached the safe spot", walkedAt.Sub(lines[0].At))
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	evs := events(tf, "revive_spot")
	if len(evs) != 1 {
		t.Fatalf("revive_spot events = %d; want one", len(evs))
	}
	if near, _ := evs[0].D["nearest"].(float64); near <= reviveSafeYd {
		t.Fatalf("revive spot nearest hostile = %.1f yd; want it clear of the pack", near)
	}
}

// TestPlayRaidWipeReviveRaisesABotThatDiesAgain: a bot that dies 5 s after its raise is raised again, at most two extra
// times: its third death inside the watch stops the recovery with the loop's named reason.
func TestPlayRaidWipeReviveRaisesABotThatDiesAgain(t *testing.T) {
	rig, group := raidWipeRig(t)
	bot := group.Tanks[0]
	b := rig.fake.bot(bot)
	deaths := 0
	var kill func()
	kill = func() {
		deaths++
		b.Dead, b.Ghost = true, false
		if deaths < 3 {
			rig.fake.Clock.After(5*time.Second, kill)
		}
	}
	rig.fake.Clock.After(5*time.Second, kill)
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != "" {
		t.Fatalf("wipe = %q; want the revive loop to stop the recovery", next)
	}
	want := "revive loop: " + p.slot(bot) + " died 3 times"
	if p.stopReason != want {
		t.Fatalf("stop = %q; want %q", p.stopReason, want)
	}
	if n := len(playReviveLines(rig.fake)); n != 21 {
		t.Fatalf("revive lines = %d; want 21 (the 19 first raises and two extras)", n)
	}
	if n := playCountLines(rig.fake.Actions, ".bot revive "+bot); n != 3 {
		t.Fatalf("%s revive lines = %d; want 3 (the first raise and two extras)", bot, n)
	}
	if n := playCountLines(rig.fake.Actions, ".bot revive "+bot+" here"); n != 1 {
		t.Fatalf("%s `here` lines = %d; want 1 (the extras are asked where the bot fell)", bot, n)
	}
}

// reviveHostile puts one live hostile in the fake's view and returns its guid.
func reviveHostile(f *PlayFake, pos Vec3) wire.GUID {
	g := fightGUID(uint64(90 + len(f.units)))
	f.AddUnit(Unit{GUID: g, Entry: 100, Pos: pos})
	return g
}

// TestPlayRaidWipeReviveWaitsForThePack: no cleared point holds 40 yd of the living pack when the recovery starts, so
// the leader steps back to the farthest cleared point its route reaches (not yet clear of the pack) and waits there;
// when the pack resets 30 s later it raises from that point. A recovery that stops instead of waiting leaves every
// bot down and fails here.
func TestPlayRaidWipeReviveWaitsForThePack(t *testing.T) {
	rig, _ := raidWipeRig(t)
	rig.fake.SelfPos = Vec3{10, 0, 0}
	// Behind the leader, so the walk never passes the pack at (10, 20, 0): 35 yd from it, still inside the raise's
	// 40 yd, which is why the raise waits for the reset.
	spot := Vec3{10, -15, 0}
	rig.route.Legs[0].Start = spot
	hostile := reviveHostile(rig.fake, Vec3{10, 20, 0})
	rig.fake.Clock.After(30*time.Second, func() { rig.fake.MoveUnit(hostile, Vec3{10, -200, 0}) })
	start := rig.fake.Clock.Now()
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	lines := playReviveLines(rig.fake)
	if len(lines) != 19 {
		t.Fatalf("revive lines = %d; want 19 (one per down bot of the raid)", len(lines))
	}
	if d := dist3(rig.fake.SelfPos, spot); d > PlayArriveYd {
		t.Fatalf("the leader stands %.1f yd from the stepped-back point; want it waited there", d)
	}
	if d := lines[0].At.Sub(start); d < 30*time.Second {
		t.Fatalf("the first revive came %v after the wipe; want it after the pack reset at 30 s", d)
	}
}

// TestPlayRaidWipeReviveNoSafeSpot: the pack never resets, so no ground is ever clear of it. The leader waits the
// 120 s out on the farthest point it can reach and the recovery stops named, with no raise inside the pack.
func TestPlayRaidWipeReviveNoSafeSpot(t *testing.T) {
	rig, _ := raidWipeRig(t)
	rig.fake.SelfPos = Vec3{10, 0, 0}
	// Behind the leader: 35 yd from the pack, so the walk there is clear and the ground is still not a raise's.
	spot := Vec3{10, -15, 0}
	rig.route.Legs[0].Start = spot
	reviveHostile(rig.fake, Vec3{10, 20, 0})
	rig.cfg.Limits.Recover = 5 * time.Minute
	start := rig.fake.Clock.Now()
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != "" {
		t.Fatalf("wipe = %q; want the recovery to stop with no safe spot", next)
	}
	if p.stopReason != "revive: no safe spot (35 yd)" {
		t.Fatalf("stop = %q; want revive: no safe spot (35 yd)", p.stopReason)
	}
	if lines := playReviveLines(rig.fake); len(lines) != 0 {
		t.Fatalf("revive lines = %v; want none inside the pack", lines)
	}
	if d := dist3(rig.fake.SelfPos, spot); d > PlayArriveYd {
		t.Fatalf("the leader stands %.1f yd from the stepped-back point; want it waited there", d)
	}
	if d := p.now().Sub(start); d < reviveSpotWait {
		t.Fatalf("the recovery stopped after %v; want the wait's %v", d, reviveSpotWait)
	}
}

// TestPlayRaidWipeReviveSafeYd: the 40 yd rule on both sides. A hostile at 39 yd makes the leader's own ground
// unsafe, so no raise goes out; at 41 yd it is clear, and the raise goes out at once without a walk.
func TestPlayRaidWipeReviveSafeYd(t *testing.T) {
	t.Run("39 yd is not clear", func(t *testing.T) {
		rig, _ := raidWipeRig(t)
		rig.fake.SelfPos = Vec3{10, 0, 0}
		reviveHostile(rig.fake, Vec3{49, 0, 0})
		rig.cfg.Limits.Recover = 5 * time.Minute
		p := raidWipeRun(rig)
		if next := p.wipe(context.Background()); next != "" {
			t.Fatalf("wipe = %q; want the recovery to stop with no safe spot", next)
		}
		if p.stopReason != "revive: no safe spot (39 yd)" {
			t.Fatalf("stop = %q; want revive: no safe spot (39 yd)", p.stopReason)
		}
		if lines := playReviveLines(rig.fake); len(lines) != 0 {
			t.Fatalf("revive lines = %v; want none with a hostile 39 yd away", lines)
		}
	})
	t.Run("41 yd is clear", func(t *testing.T) {
		rig, _ := raidWipeRig(t)
		rig.fake.SelfPos = Vec3{10, 0, 0}
		reviveHostile(rig.fake, Vec3{51, 0, 0})
		p := raidWipeRun(rig)
		if next := p.wipe(context.Background()); next != StateRest {
			t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
		}
		if n := len(playReviveLines(rig.fake)); n != 19 {
			t.Fatalf("revive lines = %d; want 19 (the leader's own ground is clear)", n)
		}
		if n := len(rig.fake.Walks); n != 0 {
			t.Fatalf("walks = %d; want none (the raise stays where the leader stands)", n)
		}
	})
}

// TestPlayRaidWipeReviveRouteClearYd: the 20 yd route rule on both sides. A cleared point 50 yd from the pack is
// reached when the route detours 21 yd from the hostile, and passed over for the next cleared point when the detour
// passes 19 yd from it.
func TestPlayRaidWipeReviveRouteClearYd(t *testing.T) {
	for _, c := range []struct {
		name string
		bend float64
		want Vec3
	}{
		{"19 yd is not clear", -9, Vec3{-60, 0, 0}},
		{"21 yd is clear", -11, Vec3{10, 70, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig, _ := raidWipeRig(t)
			rig.fake.SelfPos = Vec3{10, 0, 0}
			reviveHostile(rig.fake, Vec3{10, 20, 0})
			near, far := Vec3{10, 70, 0}, Vec3{-60, 0, 0}
			bend := c.bend
			rig.fake.PathFunc = func(from, to Vec3) navmesh.Route {
				points := []Vec3{from, to}
				if dist3(to, near) <= PlayArriveYd {
					// West of the pack, then straight up: the vertical leg is |10-bend| yd from the hostile.
					points = []Vec3{from, {float32(bend), 0, 0}, {float32(bend), 70, 0}, to}
				}
				return navmesh.Route{
					Kind: navmesh.RouteComplete, Corners: len(points), Start: from, End: to,
					Points: points, Length: float32(dist3(from, to)),
				}
			}
			p := raidWipeRun(rig)
			p.safePoints = []Vec3{far, near} // newest last: the near point is tried first
			if next := p.wipe(context.Background()); next != StateRest {
				t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
			}
			if d := dist3(rig.fake.SelfPos, c.want); d > PlayArriveYd {
				t.Fatalf("the leader stands %.1f yd from %v; want %v", d, rig.fake.SelfPos, c.want)
			}
			if n := len(playReviveLines(rig.fake)); n != 19 {
				t.Fatalf("revive lines = %d; want 19", n)
			}
		})
	}
}

// TestPlayRaidWipeReviveLeaderDiesOnTheWalk: the leader dies while walking to the safe spot; the recovery stops
// named and never raises from there.
func TestPlayRaidWipeReviveLeaderDiesOnTheWalk(t *testing.T) {
	rig, _ := raidWipeRig(t)
	rig.fake.SelfPos = Vec3{10, 0, 0}
	rig.route.Legs[0].Start = Vec3{-60, 0, 0}
	reviveHostile(rig.fake, Vec3{10, 20, 0})
	rig.fake.OnWalk = func(f *PlayFake, to Vec3) { f.SelfPhase = PhaseDead }
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != "" {
		t.Fatalf("wipe = %q; want the walk's death to stop the recovery", next)
	}
	if p.stopReason != "revive walk: leader died" {
		t.Fatalf("stop = %q; want revive walk: leader died", p.stopReason)
	}
	if lines := playReviveLines(rig.fake); len(lines) != 0 {
		t.Fatalf("revive lines = %v; want none after the leader died on the walk", lines)
	}
}

// TestReviveRouteClearChecksTheWholeRoute: a two-point route straight over a hostile 30 yd from both ends is not one
// the raise walks: its corners are clear, the leg between them is not. A hostile the route only comes near inside the
// leave stretch does not block it. A hostile the leader already stands within 20 yd of is walked away from, never
// through: a leg that crosses it is not clear, one that moves away is.
func TestReviveRouteClearChecksTheWholeRoute(t *testing.T) {
	from := Vec3{0, 0, 0}
	reviewRun := &playRun{} // no roster and no reactions port: every live unit the test names is a hostile
	route := []Vec3{from, {60, 0, 0}}
	if reviewRun.reviveRouteClear(route, from, []Unit{{Entry: 100, Pos: Vec3{30, 0, 0}}}) {
		t.Fatal("a route straight over a hostile 30 yd from both ends is clear; want it rejected")
	}
	if !reviewRun.reviveRouteClear(route, from, []Unit{{Entry: 100, Pos: Vec3{0, 19, 0}}}) {
		t.Fatal("a hostile 19 yd from the leader but behind the leave stretch blocked the route")
	}
	if !reviewRun.reviveRouteClear(route, from, []Unit{{Entry: 100, Pos: Vec3{30, 21, 0}}}) {
		t.Fatal("a hostile 21 yd from the leg blocked the route")
	}
	if reviewRun.reviveRouteClear([]Vec3{from, {40, 0, 0}}, from, []Unit{{Entry: 100, Pos: Vec3{15, 0, 0}}}) {
		t.Fatal("a route from inside a pack's 20 yd straight through it is clear; want it rejected")
	}
	if !reviewRun.reviveRouteClear([]Vec3{from, {-40, 0, 0}}, from, []Unit{{Entry: 100, Pos: Vec3{15, 0, 0}}}) {
		t.Fatal("a route from inside a pack's 20 yd that moves away from it was blocked")
	}
	if reviewRun.reviveRouteClear([]Vec3{from, {0, 50, 0}}, from, []Unit{{Entry: 100, Pos: Vec3{0, 4, 0}}}) {
		t.Fatal("a route that crosses a hostile 4 yd ahead inside the leave stretch is clear; want it rejected")
	}
	if reviewRun.reviveRouteClear([]Vec3{from, {0, 9, 0}, {0, 50, 0}}, from, []Unit{{Entry: 100, Pos: Vec3{0, 4, 0}}}) {
		t.Fatal("a route with a corner inside the leave stretch that crosses a hostile 4 yd ahead is clear; want it rejected")
	}
	if !reviewRun.reviveRouteClear([]Vec3{from, {0, -9, 0}, {0, -50, 0}}, from, []Unit{{Entry: 100, Pos: Vec3{0, 4, 0}}}) {
		t.Fatal("a route with a corner inside the leave stretch that moves away from the hostile was blocked")
	}
}

// TestPlayRaidWipeReviveChecksTheGroundBeforeEveryRaise: the leader's ground was clear when the first raise went out
// and a pack walks onto it before the second: no bot is raised from there, and with no other cleared point the
// recovery stops named instead.
func TestPlayRaidWipeReviveChecksTheGroundBeforeEveryRaise(t *testing.T) {
	rig, _ := raidWipeRig(t)
	raised := 0
	rig.fake.OnRevive = func(f *PlayFake, name string) {
		raised++
		if raised == 1 {
			reviveHostile(f, Vec3{f.SelfPos[0] + 35, f.SelfPos[1], f.SelfPos[2]})
		}
	}
	rig.cfg.Limits.Recover = 5 * time.Minute
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != "" {
		t.Fatalf("wipe = %q; want the recovery to stop on the pack at its ground", next)
	}
	if p.stopReason != "revive: no safe spot (35 yd)" {
		t.Fatalf("stop = %q; want revive: no safe spot (35 yd)", p.stopReason)
	}
	if n := len(playReviveLines(rig.fake)); n != 1 {
		t.Fatalf("revive lines = %d; want 1 (the second bot never raised from the pack)", n)
	}
}

// TestPlayRaidWipeReviveBackOffSkipsAStalledBestPoint: the point nearest clear ground is the best candidate, but the
// walker finds no route to it; the recovery walks the next cleared point instead of staying in the pack.
func TestPlayRaidWipeReviveBackOffSkipsAStalledBestPoint(t *testing.T) {
	rig, _ := raidWipeRig(t)
	rig.fake.SelfPos = Vec3{10, 0, 0}
	best, second := Vec3{10, 59, 0}, Vec3{10, -15, 0} // 39 and 35 yd from the pack: neither holds a raise
	rig.fake.PathFunc = func(from, to Vec3) navmesh.Route {
		if dist3(to, best) <= PlayArriveYd {
			return navmesh.Route{Kind: navmesh.RouteNone, Start: from, End: to}
		}
		points := []Vec3{from, to}
		return navmesh.Route{
			Kind: navmesh.RouteComplete, Corners: len(points), Start: from, End: to,
			Points: points, Length: float32(dist3(from, to)),
		}
	}
	reviveHostile(rig.fake, Vec3{10, 20, 0})
	rig.cfg.Limits.Recover = 5 * time.Minute
	p := raidWipeRun(rig)
	p.safePoints = []Vec3{second, best} // newest last: best is the newer point and the farther from the pack
	if next := p.wipe(context.Background()); next != "" {
		t.Fatalf("wipe = %q; want the recovery to stop with no safe spot", next)
	}
	if p.stopReason != "revive: no safe spot (35 yd)" {
		t.Fatalf("stop = %q; want revive: no safe spot (35 yd)", p.stopReason)
	}
	if d := dist3(rig.fake.SelfPos, Vec3{10, -15, 0}); d > PlayArriveYd {
		t.Fatalf("the leader stands %.1f yd from the next cleared point; want it walked there", d)
	}
}

// TestPlayRaidWipeReviveLeaderDiesWhileWaiting: the leader dies while the safe spot is waited for; the recovery stops
// named and never raises a bot from the ground it no longer stands on.
func TestPlayRaidWipeReviveLeaderDiesWhileWaiting(t *testing.T) {
	rig, _ := raidWipeRig(t)
	rig.fake.SelfPos = Vec3{10, 0, 0}
	rig.route.Legs[0].Start = Vec3{10, 50, 0}
	reviveHostile(rig.fake, Vec3{10, 20, 0})
	rig.fake.Clock.After(10*time.Second, func() { rig.fake.SelfPhase = PhaseDead })
	rig.cfg.Limits.Recover = 5 * time.Minute
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != "" {
		t.Fatalf("wipe = %q; want the leader's death to stop the recovery", next)
	}
	if p.stopReason != "revive walk: leader died" {
		t.Fatalf("stop = %q; want revive walk: leader died", p.stopReason)
	}
	if lines := playReviveLines(rig.fake); len(lines) != 0 {
		t.Fatalf("revive lines = %v; want none after the leader died", lines)
	}
}

// TestPlayRaidWipeReviveAStaleRosterRowIsNotADeath: the roster keeps every bot dead after its raise (the push lags a
// corpse raise outside the leader's view); the module's `not dead` answer marks the row stale, so the watch does not
// count the reads as deaths and the recovery does not stop in its loop.
func TestPlayRaidWipeReviveAStaleRosterRowIsNotADeath(t *testing.T) {
	rig, _ := raidWipeRig(t)
	rig.fake.FreezeRoster() // every raise below sits behind these dead rows until a stats request
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if strings.HasPrefix(p.stopReason, "revive loop:") {
		t.Fatalf("stop = %q; want no loop stop for a stale roster row", p.stopReason)
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if n := len(events(tf, "revive_loop")); n != 0 {
		t.Fatalf("revive_loop events = %d; want none", n)
	}
}

// TestPlayRaidWipeReviveANoReplyIsAskedAgain: the module's answer to the first raise is lost; the driver asks again
// after its retry wait, from its own check and pace, so the bot is still raised once and the raid recovered.
func TestPlayRaidWipeReviveANoReplyIsAskedAgain(t *testing.T) {
	rig, group := raidWipeRig(t)
	bot := group.Tanks[0] // the first member asked
	rig.fake.ReviveNoReply = 1
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if n := playCountLines(rig.fake.Actions, ".bot revive "+bot+" here"); n != 2 {
		t.Fatalf("%s got %d revive lines; want 2 (the lost reply, then the driver's retry)", bot, n)
	}
	if n := len(playReviveLines(rig.fake)); n != 20 {
		t.Fatalf("revive lines = %d; want 20 (19 bots and one retry)", n)
	}
}

// TestPlayRaidWipeReviveANotDeadAnswerKeepsTheWatch: a roster row that stays dead one push behind a raise makes the
// watch re-arm the raise and the module answers `not dead`; the answer clears the death count and asks the member for
// its fresh state, the original 30 s window keeps running, and a real death inside it is armed for another raise
// instead of being missed. The recovery's own stats refresh would normally clear such a row, so the ladder's pieces
// are driven by hand over a roster that lags.
func TestPlayRaidWipeReviveANotDeadAnswerKeepsTheWatch(t *testing.T) {
	rig, group := raidWipeRig(t)
	bot := group.Tanks[0]
	p := raidWipeRun(rig)
	w := newRaiseWait()
	at := p.now()
	b := rig.fake.bot(bot)
	rig.fake.FreezeRoster() // the dead row the raise sits behind, until a stats request
	b.Dead, b.Ghost = false, false
	w.stage[bot], w.raised[bot], w.raisedAt[bot] = 2, true, at
	for range reviveDownPolls {
		if !p.rearmRaised(context.Background(), &w, at.Add(time.Second)) {
			t.Fatalf("rearm stopped the run: %q", p.stopReason)
		}
	}
	if w.deaths[bot] != 1 || w.stage[bot] != 0 {
		t.Fatalf("after two dead reads deaths = %d stage = %d; want the death counted and the raise armed again",
			w.deaths[bot], w.stage[bot])
	}
	// The re-raise is answered `not dead`: the rows were a stale push.
	if !p.raidStaleRow(context.Background(), &w, bot, at.Add(2*time.Second)) {
		t.Fatalf("raidStaleRow refused the stale row")
	}
	if w.deaths[bot] != 0 || w.stage[bot] != 2 || !w.raised[bot] || rig.fake.StatsRequests == 0 {
		t.Fatalf("not dead left deaths = %d stage = %d raised = %v stats = %d; want the count cleared, the raise kept and a stats request",
			w.deaths[bot], w.stage[bot], w.raised[bot], rig.fake.StatsRequests)
	}
	if !p.rearmRaised(context.Background(), &w, at.Add(3*time.Second)) || w.up[bot] || w.downReads[bot] != 0 {
		t.Fatalf("after the fresh row up = %v reads = %d; want the member read alive", w.up[bot], w.downReads[bot])
	}
	// A real death inside the original window is raised again, and the window itself is not extended.
	b.Dead = true
	for range reviveDownPolls {
		if !p.rearmRaised(context.Background(), &w, at.Add(10*time.Second)) {
			t.Fatalf("rearm stopped the run: %q", p.stopReason)
		}
	}
	if w.deaths[bot] != 1 || w.stage[bot] != 0 || !w.raisedAt[bot].Equal(at) {
		t.Fatalf("after the real death deaths = %d stage = %d window start = %v; want one death armed inside the original window",
			w.deaths[bot], w.stage[bot], w.raisedAt[bot])
	}
}

// TestPlayRaidWipeReviveAPackWalksInDuringThePace: the ground is the last read before a line, after the pace's wait: a
// hostile that stands 35 yd from the leader by the time the second line is due sends the recovery to the spot search
// instead of raising from the ground the first line was sent from.
func TestPlayRaidWipeReviveAPackWalksInDuringThePace(t *testing.T) {
	rig, _ := raidWipeRig(t)
	raised := 0
	rig.fake.OnRevive = func(f *PlayFake, name string) {
		raised++
		if raised == 1 {
			// The pace holds the next line a quarter second; the pack arrives inside that wait.
			f.Clock.After(100*time.Millisecond, func() {
				reviveHostile(f, Vec3{f.SelfPos[0] + 35, f.SelfPos[1], f.SelfPos[2]})
			})
		}
	}
	rig.cfg.Limits.Recover = 5 * time.Minute
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != "" {
		t.Fatalf("wipe = %q; want the recovery to stop on the pack at its ground", next)
	}
	if p.stopReason != "revive: no safe spot (35 yd)" {
		t.Fatalf("stop = %q; want revive: no safe spot (35 yd)", p.stopReason)
	}
	if n := len(playReviveLines(rig.fake)); n != 1 {
		t.Fatalf("revive lines = %d; want 1 (the second line never left the pack's ground)", n)
	}
}

// TestPlayRaidWipeReviveAnInPlaceRaiseChecksTheCorpseGround: a destination refusal leaves the raise at the bot's corpse,
// and that ground is read before the line, not the leader's: a pack standing on the corpse holds the raise back until it
// leaves, however clear the leader's own ground is.
func TestPlayRaidWipeReviveAnInPlaceRaiseChecksTheCorpseGround(t *testing.T) {
	rig, group := raidWipeRig(t)
	bot := group.DPS[0]
	rig.fake.bot(bot).HereRefused = true
	corpse := Vec3{rig.fake.SelfPos[0] + 100, rig.fake.SelfPos[1], rig.fake.SelfPos[2]}
	rig.fake.BotPos[strings.ToLower(bot)] = corpse
	pack := reviveHostile(rig.fake, Vec3{corpse[0] + 5, corpse[1], corpse[2]})
	left := time.Time{}
	rig.fake.Clock.After(20*time.Second, func() {
		left = rig.fake.Clock.Now()
		rig.fake.RemoveUnit(pack)
	})
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if left.IsZero() {
		t.Fatalf("the pack never left the corpse")
	}
	i := -1
	for n, a := range rig.fake.Actions {
		if a.Line == ".bot revive "+bot {
			i = n
			break
		}
	}
	if i < 0 || rig.fake.Actions[i].At.Before(left) {
		t.Fatalf("the in-place raise went out at %v with the pack on the corpse until %v", rig.fake.Actions, left)
	}
	if b := rig.fake.bot(bot); b.Dead || b.Ghost {
		t.Fatalf("%s is still down after the pack left", bot)
	}
}

// TestPlayRaidWipeReviveTheLastDeathNeedsAFreshRead: a third counted death ends the run, so one more read after a fresh
// stats request has to agree: a dead row that is only one push behind the last successful raise reads alive after the
// request and costs nothing, while a bot that really fell again stops the recovery.
func TestPlayRaidWipeReviveTheLastDeathNeedsAFreshRead(t *testing.T) {
	rig, group := raidWipeRig(t)
	bot := group.Tanks[0]
	p := raidWipeRun(rig)
	w := newRaiseWait()
	at := p.now()
	b := rig.fake.bot(bot)
	rig.fake.FreezeRoster()
	b.Dead, b.Ghost = false, false // up for real; the frozen row still says dead
	w.stage[bot], w.raised[bot], w.raisedAt[bot], w.deaths[bot] = 2, true, at, reviveExtraRaises
	for range reviveDownPolls {
		if !p.rearmRaised(context.Background(), &w, at.Add(time.Second)) {
			t.Fatalf("rearm stopped the run on a stale row: %q", p.stopReason)
		}
	}
	if p.stopReason != "" || rig.fake.StatsRequests == 0 {
		t.Fatalf("stop = %q stats = %d; want no stop and a fresh stats request first", p.stopReason, rig.fake.StatsRequests)
	}
	if !p.rearmRaised(context.Background(), &w, at.Add(2*time.Second)) || w.confirmed[bot] {
		t.Fatalf("after a fresh alive read confirmed = %v stop = %q; want the confirmation dropped", w.confirmed[bot], p.stopReason)
	}
	// The same bot really falls again: the confirming read agrees and the third death ends the recovery.
	b.Dead = true
	for range reviveDownPolls + 1 {
		p.rearmRaised(context.Background(), &w, at.Add(3*time.Second))
	}
	if want := "revive loop: " + p.slot(bot) + " died 3 times"; p.stopReason != want {
		t.Fatalf("stop = %q; want %q", p.stopReason, want)
	}
}

// TestPlayRaidWipeReviveAPackThatMovesIntoTheWalk: the route is clear when the walk starts and a live hostile walks
// onto its second stretch; the rest of the route is read again, so the leader walks no further through it and the walk
// reports the route blocked instead of reaching the spot.
func TestPlayRaidWipeReviveAPackThatMovesIntoTheWalk(t *testing.T) {
	rig, _ := raidWipeRig(t)
	rig.fake.SelfPos = Vec3{10, 0, 0}
	hostile := reviveHostile(rig.fake, Vec3{10, -60, 0})
	// A navmesh route's corners: points every 10 yd, so the walk has stretches to recheck (a default two-point
	// route is one piece, walked before any recheck can run).
	rig.fake.PathFunc = func(from, to Vec3) navmesh.Route {
		points := []Vec3{from}
		if d := dist3(from, to); d > 10 {
			n := int(d / 10)
			for i := 1; i < n; i++ {
				t := float32(10*i) / float32(d)
				points = append(points, Vec3{
					from[0] + t*(to[0]-from[0]),
					from[1] + t*(to[1]-from[1]),
					from[2] + t*(to[2]-from[2]),
				})
			}
			points = append(points, to)
		} else {
			points = append(points, to)
		}
		return navmesh.Route{
			Kind: navmesh.RouteComplete, Corners: len(points), Start: from, End: to,
			Points: points, Length: float32(dist3(from, to)),
		}
	}
	moved := false
	rig.fake.OnWalk = func(f *PlayFake, to Vec3) {
		if !moved {
			moved = true
			f.MoveUnit(hostile, Vec3{10, 50, 0})
		}
	}
	p := raidWipeRun(rig)
	if reached, clear := p.reviveWalk(context.Background(), Vec3{10, 100, 0}, p.now().Add(time.Minute)); reached || clear {
		t.Fatalf("reviveWalk = reached %v, clear %v; want the moved pack to block the route", reached, clear)
	}
}

// TestPlayRaidWipeReviveLeaderDiesBetweenRaises: the leader dies after the first raise while the pack is far away; the
// next line is not sent by a dead requester and the recovery stops named.
func TestPlayRaidWipeReviveLeaderDiesBetweenRaises(t *testing.T) {
	rig, _ := raidWipeRig(t)
	raised := 0
	rig.fake.OnRevive = func(f *PlayFake, name string) {
		raised++
		if raised == 1 {
			f.SelfPhase = PhaseDead
		}
	}
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != "" {
		t.Fatalf("wipe = %q; want the leader's death to stop the recovery", next)
	}
	if p.stopReason != "revive walk: leader died" {
		t.Fatalf("stop = %q; want revive walk: leader died", p.stopReason)
	}
	if n := len(playReviveLines(rig.fake)); n != 1 {
		t.Fatalf("revive lines = %d; want 1 (no raise by a dead leader)", n)
	}
}

// TestPlayRaidAliveReleaseRestsBeforeTheWalkBackAndRaisesInside: the live Zul'Gurub full wipe (#358 round 7, row 2). The
// release is answered the way that server answers it: SMSG_PRE_RESSURECT, the instance's entrance graveyard on the outer
// map, and the leader stood up alive there at half health. It must not walk the open world to the portal at that
// health (the live leader died on the road), and it must not take that revive for a recovered wipe: it rests to the
// walk's bars first, walks to the portal as a living character, enters the instance, and only then raises the bots
// from the raid's own map; `recovered` follows the raises.
func TestPlayRaidAliveReleaseRestsBeforeTheWalkBackAndRaisesInside(t *testing.T) {
	group := raidGroup(14)
	fell := false
	firstWalkHP := -1
	rested := 0
	rig, walks, maps := raidAliveReleaseRig(t, group, func(f *PlayFake) {
		f.SetSelfHP(500, 1000) // the server's revive leaves the leader at half health
		f.OnRest = func(f *PlayFake) {
			rested++
			f.SetSelfHP(900, 1000)
		}
		prev := f.OnWalk
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if firstWalkHP < 0 && f.Released && f.SelfPhase == PhaseAlive && f.SelfMap != f.Route.Map {
				firstWalkHP = f.selfHP[0]
			}
			prev(f, to)
		}
		f.OnFightTick = func(f *PlayFake) {
			if fell {
				return
			}
			fell = true
			f.SelfPhase = PhaseDead
			for _, b := range f.GoldenOwner.Bots {
				b.Dead = true
			}
			raidPackEvades(f)
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !fell {
		t.Fatalf("the fight never ticked (stop %q, states %v)", res.Stop, res.States)
	}
	if rested == 0 || len(playTraceEvents(t, res, "revive_rest")) != 1 {
		t.Fatalf("rests = %d, revive_rest events = %d; want the leader to rest at the graveyard once (stop %q)",
			rested, len(playTraceEvents(t, res, "revive_rest")), res.Stop)
	}
	if firstWalkHP < 900 {
		t.Fatalf("the first walk outside started at %d/1000 health; want the rest's 90 per cent first", firstWalkHP)
	}
	assertRaidAliveWipe(t, rig, res, group, walks, maps)
	// The wipe is recovered by the raises, never by the revive alone: `recovered` is after the last bot_revive and after
	// the leader stood inside again.
	recovered := playTraceEvents(t, res, "recovered")
	raised := playTraceEvents(t, res, "bot_revive")
	inside := playTraceEvents(t, res, "alive_inside")
	if len(recovered) != 1 || len(inside) == 0 || len(raised) == 0 {
		t.Fatalf("recovered = %d, alive_inside = %d, bot_revive = %d; want one recovery after the raises",
			len(recovered), len(inside), len(raised))
	}
	if last := raised[len(raised)-1]; recovered[0].T < last.T || recovered[0].T < inside[0].T {
		t.Fatalf("recovered at %d ms, last raise at %d ms, alive inside at %d ms; want the recovery after both",
			recovered[0].T, last.T, inside[0].T)
	}
}

// --- the full wipe's ghost run (#358 round 6): the leader's own corpse ---

// TestPlayRaidFullWipeRunsTheGhostToItsCorpse: a wipe leaves the leader dead too. The recovery releases it, the ghost
// walks to the portal and into the instance, then runs to its corpse inside and reclaims it; only then does the revive
// loop raise the bots, one `.bot revive <name> here` for every down member. The trace carries each step, in order:
// corpse_reach, reclaim_sent, alive_inside before the first bot_revive.
func TestPlayRaidFullWipeRunsTheGhostToItsCorpse(t *testing.T) {
	rig, group := raidWipeRig(t)
	f := rig.fake
	// The leader fell with the raid on the leg's point inside the instance: the corpse stays there, the release puts
	// the ghost on the portal map.
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{40, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if !f.Released {
		t.Fatal("the leader never released")
	}
	if f.CorpseQueries == 0 || f.Reclaims != 1 {
		t.Fatalf("corpse queries = %d, reclaims = %d; want the corpse asked for and reclaimed once", f.CorpseQueries, f.Reclaims)
	}
	if n := len(playReviveLines(f)); n != len(raidRosterNames(group)) {
		t.Fatalf("revive lines = %d; want one per down bot of the raid (%d)", n, len(raidRosterNames(group)))
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	want := []string{"corpse_reach", "reclaim_sent", "alive_inside", "bot_revive"}
	at := map[string]int{}
	for i, ev := range tf.Events {
		if _, seen := at[ev.Ev]; !seen {
			at[ev.Ev] = i
		}
	}
	if _, ok := at["corpse_reach"]; !ok {
		var names []string
		for _, ev := range tf.Events {
			names = append(names, ev.Ev)
		}
		t.Fatalf("the trace has no corpse_reach event: %v", names)
	}
	for i := 1; i < len(want); i++ {
		prev, ok := at[want[i-1]]
		if !ok {
			t.Fatalf("the trace has no %s event", want[i-1])
		}
		cur, ok := at[want[i]]
		if !ok {
			t.Fatalf("the trace has no %s event", want[i])
		}
		if cur < prev {
			t.Fatalf("%s came before %s (events %v)", want[i], want[i-1], want)
		}
	}
}

// TestPlayRaidFullWipeWaitsOutTheReclaimDelay: the server announces a four-minute reclaim delay and ignores the first
// reclaim after it; the ghost waits the delay out, asks again and comes back, and the revive loop still raises every
// bot. A refused reclaim is a retry, never the end of the recovery.
func TestPlayRaidFullWipeWaitsOutTheReclaimDelay(t *testing.T) {
	rig, group := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{40, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	f.ReclaimAfter = 4 * time.Minute // inside the recovery's five-minute reclaim budget, past any walk
	f.ReclaimRefused = 1
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if f.Reclaims != 1 {
		t.Fatalf("reclaims = %d; want the corpse reclaimed once", f.Reclaims)
	}
	if n := len(playReviveLines(f)); n != len(raidRosterNames(group)) {
		t.Fatalf("revive lines = %d; want one per down bot of the raid (%d)", n, len(raidRosterNames(group)))
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	waited, refused := false, false
	for _, ev := range events(tf, "reclaim_wait") {
		if ms, _ := ev.D["ms"].(float64); ms >= float64((3 * time.Minute).Milliseconds()) {
			waited = true
		}
	}
	if n := len(events(tf, "reclaim_refused")); n > 0 {
		refused = true
	}
	if !waited {
		t.Fatal("the trace has no reclaim_wait covering the announced four-minute delay")
	}
	if !refused {
		t.Fatal("the trace has no reclaim_refused for the reclaim the server ignored")
	}
	if n := len(events(tf, "alive_inside")); n != 1 {
		t.Fatalf("alive_inside events = %d; want one", n)
	}
}

// TestPlayRaidFormLoginRefusedNamesHow: the module refuses the run's own `.bot add` once the party became a raid (the
// live #358 round 6 refusal). The run stops `raid-login-refused`, its notes and its raid_form_refused event say how a
// raid is formed, and it sends no raise or other line afterwards.
func TestPlayRaidFormLoginRefusedNamesHow(t *testing.T) {
	rig := newRaidRig(t, raidGroup(6), true, func(f *PlayFake) { f.RaidAddRefused = true })
	rig.cfg.Out = t.TempDir()
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if res.Stop != "raid-login-refused" {
		t.Fatalf("stop = %q; want raid-login-refused", res.Stop)
	}
	notes := strings.Join(res.Summary.Notes, "\n")
	if !strings.Contains(notes, ".tb login") || !strings.Contains(notes, "MaxBots") {
		t.Fatalf("the summary notes do not say how a raid is formed: %q", notes)
	}
	if n := playCountLines(rig.fake.Actions, ".bot revive "); n != 0 {
		t.Fatalf("revive lines = %d; want none after a form that stopped", n)
	}
}

// TestPlayRaidFormSkipsBotsAlreadyInTheRaid: a raid formed before the run (a GM's `.tb login`) is not added again: no
// `.bot add` goes out for a bot already online in the group, so the module's raid refusal never fires and FORM reaches
// TRAVEL. The conversion still happens, once.
func TestPlayRaidFormSkipsBotsAlreadyInTheRaid(t *testing.T) {
	group := raidGroup(4)
	rig := newRaidRig(t, group, true, func(f *PlayFake) {
		f.RaidAddRefused = true // any add now would be refused: a pre-formed raid never asks
		for _, name := range raidRosterNames(group) {
			b := f.bot(name)
			b.Online, b.InParty, b.Map = true, true, f.Route.Map
		}
	})
	p := newPlayRun(rig.route, rig.ports, rig.cfg)
	if next := p.form(context.Background()); next != StateTravel {
		t.Fatalf("form = %q; want %s (stop %q)", next, StateTravel, p.stopReason)
	}
	if n := playCountLines(rig.fake.Actions, ".bot add"); n != 0 {
		t.Fatalf(".bot add lines = %d; want none for a raid that was already formed", n)
	}
	if rig.fake.ConvertCalls != 1 {
		t.Fatalf("convert calls = %d; want the one conversion", rig.fake.ConvertCalls)
	}
	for _, name := range raidRosterNames(group) {
		if n := playCountLines(rig.fake.Actions, ".bot revive "+name); n != 0 {
			t.Fatalf("%s was raised during FORM", name)
		}
	}
}

// corpseRoute is a navmesh-shaped route from to: a point every step yards, as the server's mesh answers.
func corpseRoute(from, to Vec3, step float64) navmesh.Route {
	points := []Vec3{from}
	dist := dist3(from, to)
	n := int(dist / step)
	for i := 1; i <= n; i++ {
		t := float64(i) * step / dist
		points = append(points, Vec3{
			float32(float64(from[0]) + (float64(to[0])-float64(from[0]))*t),
			float32(float64(from[1]) + (float64(to[1])-float64(from[1]))*t),
			float32(float64(from[2]) + (float64(to[2])-float64(from[2]))*t),
		})
	}
	points = append(points, to)
	return navmesh.Route{Kind: navmesh.RouteComplete, Corners: len(points), Start: from, End: to,
		Points: points, Length: float32(dist)}
}

// TestPlayRaidFullWipeReclaimsFromClearGround: the corpse lies 30 yd from a live hostile, and the route toward it has
// points within the reclaim radius that are clear of that hostile; the ghost stops at the first clear one instead of
// walking the whole way in, and reclaims from there (a raise inside the pack comes back down at once).
func TestPlayRaidFullWipeReclaimsFromClearGround(t *testing.T) {
	rig, _ := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{60, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	hostile := fightGUID(9)
	f.AddUnit(Unit{GUID: hostile, Entry: 11320, Pos: Vec3{60, 30, 0}, HP: 1000, MaxHP: 1000})
	f.PathFunc = func(from, to Vec3) navmesh.Route { return corpseRoute(from, to, 4) }
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if f.Reclaims != 1 {
		t.Fatalf("reclaims = %d; want the corpse reclaimed once", f.Reclaims)
	}
	if left := dist3(f.SelfPos, Vec3{60, 0, 0}); left > playCorpseReach {
		t.Fatalf("the leader reclaimed %.1f yd from the corpse; want within %.0f yd", left, playCorpseReach)
	}
	if near := dist3(f.SelfPos, Vec3{60, 30, 0}); near < reviveSafeYd {
		t.Fatalf("the leader was raised %.1f yd from the live hostile; want a clear stand (%.0f yd)", near, reviveSafeYd)
	}
}

// TestPlayRaidFullWipeStopsTheWalkWhenTheArrivalRaiseLands: the core's delayed arrival resurrection arrives during the
// corpse walk; the walk stops at once and no reclaim is sent — the leader is alive, so there is nothing to run to.
func TestPlayRaidFullWipeStopsTheWalkWhenTheArrivalRaiseLands(t *testing.T) {
	rig, group := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{60, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	f.PathFunc = func(from, to Vec3) navmesh.Route { return corpseRoute(from, to, 4) }
	f.OnWalk = func(f *PlayFake, to Vec3) {
		if f.SelfMap == f.Route.Map {
			f.SelfPhase = PhaseAlive // the worldport's own raise lands now
		}
	}
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if f.Reclaims != 0 {
		t.Fatalf("reclaims = %d; want none (the leader was alive before the reclaim)", f.Reclaims)
	}
	if n := len(playReviveLines(f)); n != len(raidRosterNames(group)) {
		t.Fatalf("revive lines = %d; want one per down bot (%d)", n, len(raidRosterNames(group)))
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if n := len(events(tf, "alive_inside")); n != 1 {
		t.Fatalf("alive_inside events = %d; want one", n)
	}
	if n := len(events(tf, "reclaim_sent")); n != 0 {
		t.Fatalf("reclaim_sent events = %d; want none", n)
	}
}

// TestPlayRaidFullWipeNeverReclaimsInsideAPack: the ghost arrives already within reclaim reach of its corpse, and the
// pack that wiped the raid stands on that ground. No reclaim goes out from it: the ghost waits, and the reclaim comes
// only once the pack moved away.
func TestPlayRaidFullWipeNeverReclaimsInsideAPack(t *testing.T) {
	rig, group := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{30, 0, 0}, rig.route.Map // 20 yd from the entrance
	f.SelfPhase = PhaseDead
	pack := fightGUID(9)
	f.AddUnit(Unit{GUID: pack, Entry: 11320, Pos: Vec3{30, 0, 0}, HP: 1000, MaxHP: 1000})
	start := f.Clock.Now()
	f.Clock.After(30*time.Second, func() { f.MoveUnit(pack, Vec3{0, 200, 0}) })
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if f.Reclaims != 1 {
		t.Fatalf("reclaims = %d; want the corpse reclaimed once", f.Reclaims)
	}
	if when := f.ReclaimedAt.Sub(start); when < 30*time.Second {
		t.Fatalf("the reclaim went out %v after the release; want only after the pack moved (30 s)", when)
	}
	if n := len(playReviveLines(f)); n != len(raidRosterNames(group)) {
		t.Fatalf("revive lines = %d; want one per down bot (%d)", n, len(raidRosterNames(group)))
	}
}

// TestPlayRaidFullWipeReReadsTheGroundDuringTheDelay: a patrol walks onto the stand while the announced reclaim delay
// runs. The reclaim is not sent while it stands there; the ground is read again, and the reclaim goes out once it left.
func TestPlayRaidFullWipeReReadsTheGroundDuringTheDelay(t *testing.T) {
	rig, _ := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{60, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	f.PathFunc = func(from, to Vec3) navmesh.Route { return corpseRoute(from, to, 4) }
	f.ReclaimAfter = 2 * time.Minute
	patrol := fightGUID(9)
	start := f.Clock.Now()
	f.AddUnit(Unit{GUID: patrol, Entry: 11320, Pos: Vec3{0, 200, 0}, HP: 1000, MaxHP: 1000})
	f.Clock.After(60*time.Second, func() {
		f.MoveUnit(patrol, Vec3{26, 0, 10}) // on the clear stand the walk picked, 10 s after it got there
	})
	f.Clock.After(90*time.Second, func() { f.MoveUnit(patrol, Vec3{0, 200, 0}) })
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if f.Reclaims != 1 {
		t.Fatalf("reclaims = %d; want the corpse reclaimed once", f.Reclaims)
	}
	if when := f.ReclaimedAt.Sub(start); when < 90*time.Second {
		t.Fatalf("the reclaim went out %v after the release; want after the patrol left (90 s)", when)
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if n := len(events(tf, "corpse_pack")); n == 0 {
		t.Fatal("the trace has no corpse_pack event for the patrol on the stand")
	}
	if n := len(events(tf, "reclaim_wait")); n == 0 {
		t.Fatal("the trace has no reclaim_wait event for the announced delay")
	}
}

// TestPlayRaidFullWipeIgnoresAPartyPetAtTheRaise: a hunter's pet and a critter stand next to the leader when the wipe's
// raise goes out. Neither aggroes on the party (the pet is the raid's own, the critter never fights), so the raise's
// ground is clear and every bot is raised; a bare Friendly flag would have stopped the recovery `revive: no safe spot`.
func TestPlayRaidFullWipeIgnoresAPartyPetAtTheRaise(t *testing.T) {
	rig, group := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{40, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	f.AddUnit(Unit{GUID: wire.GUID{High: 0xF130000000000000, Low: 0x90001}, Entry: 1,
		Pos: Vec3{45, 0, 0}, HP: 100, MaxHP: 100, Owner: f.botGUID(group.Tanks[0])})
	f.AddUnit(Unit{GUID: wire.GUID{High: 0xF130000000000000, Low: 0x90002}, Entry: 1,
		Pos: Vec3{43, 0, 0}, HP: 100, MaxHP: 100, Critter: true})
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if n := len(playReviveLines(f)); n != len(raidRosterNames(group)) {
		t.Fatalf("revive lines = %d; want one per down bot (%d)", n, len(raidRosterNames(group)))
	}
}

// TestPlayRaidFullWipeFindsAClearStandBehindTheGhost: the corridor between the ghost and the corpse is the pack's; the
// only clear ground inside the reclaim radius lies behind the ghost. The ghost steps back to it and reclaims there, and
// it never gives up `recover:path` for a corpse the route cannot reach while it already stands in reclaim range.
func TestPlayRaidFullWipeFindsAClearStandBehindTheGhost(t *testing.T) {
	rig, _ := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{60, 0, 0}, rig.route.Map // the corpse 50 yd inside
	f.SelfPhase = PhaseDead
	f.PathFunc = func(from, to Vec3) navmesh.Route { return corpseRoute(from, to, 4) }
	// One hostile blocks the whole corridor toward the corpse; the ground behind the entrance-side stand is clear.
	blocker := fightGUID(9)
	f.AddUnit(Unit{GUID: blocker, Entry: 11320, Pos: Vec3{40, 0, 0}, HP: 1000, MaxHP: 1000})
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if f.Reclaims != 1 {
		t.Fatalf("reclaims = %d; want the corpse reclaimed once", f.Reclaims)
	}
	if left := dist3(f.SelfPos, Vec3{60, 0, 0}); left > playCorpseReach {
		t.Fatalf("the leader reclaimed %.1f yd from the corpse; want within %.0f yd", left, playCorpseReach)
	}
	if near := dist3(f.SelfPos, Vec3{40, 0, 0}); near < reviveSafeYd {
		t.Fatalf("the leader was raised %.1f yd from the live hostile; want a clear stand (%.0f yd)", near, reviveSafeYd)
	}
}

// TestPlayRaidFullWipeFallsBackToTheRouteStand: the pack walks onto the stand after the walk chose it, and the navmesh
// has no route to any point around the corpse (the ring's probes all answer none) while the route to the corpse itself
// is walkable and a point of it is clear. The ghost walks that point and reclaims: the ring is a second search, never
// the only one.
func TestPlayRaidFullWipeFallsBackToTheRouteStand(t *testing.T) {
	rig, _ := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{60, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	corpse := Vec3{60, 0, 0}
	portal := rig.route.Portal.Pos
	f.PathFunc = func(from, to Vec3) navmesh.Route {
		if to == corpse || to == portal {
			return corpseRoute(from, to, 4)
		}
		return navmesh.Route{Kind: navmesh.RouteNone}
	}
	f.ReclaimAfter = 60 * time.Second
	start := f.Clock.Now()
	// The walk stops at the first clear point inside the reach (26 yd); the pack then takes that ground while the
	// announced delay runs, leaving the corpse's own approach clear.
	f.Clock.After(20*time.Second, func() {
		f.AddUnit(Unit{GUID: fightGUID(9), Entry: 11320, Pos: Vec3{26, -30, 0}, HP: 1000, MaxHP: 1000})
	})
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		p.rec.Finish(p.now(), p.stopReason, "")
		var names []string
		if tf, err := trace.Read(p.rec.TracePath()); err == nil {
			for _, ev := range tf.Events {
				if ev.Ev == "corpse_path_failed" || ev.Ev == "corpse_query" || ev.Ev == "corpse_pack" || ev.Ev == "corpse_reach" {
					names = append(names, fmt.Sprint(ev.Ev, ev.D))
				}
			}
		}
		t.Fatalf("wipe = %q; want %s (stop %q): %v", next, StateRest, p.stopReason, names)
	}
	if f.Reclaims != 1 {
		t.Fatalf("reclaims = %d; want the corpse reclaimed once", f.Reclaims)
	}
	if f.ReclaimedAt.Sub(start) < 20*time.Second {
		t.Fatalf("the reclaim went out before the pack arrived: %v", f.ReclaimedAt)
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if n := len(events(tf, "corpse_pack")); n == 0 {
		var names []string
		for _, ev := range tf.Events {
			names = append(names, fmt.Sprint(ev.Ev, ev.D))
		}
		t.Fatalf("the trace has no corpse_pack event for the pack that took the stand: %v", names)
	}
	if n := len(events(tf, "corpse_path_failed")); n != 0 {
		t.Fatalf("corpse_path_failed events = %d; want none (the route to the corpse is walkable)", n)
	}
}

// TestPlayCorpseWalkKeepsALinkLoss: a corpse walk whose segment's own window ends while the link dies stops the run
// `link-lost`, not with a recovery reason: the walk runs under the recovery's own window, and the link's loss outranks
// that window even when both end in the same instant (#358 round 7).
func TestPlayCorpseWalkKeepsALinkLoss(t *testing.T) {
	rig, _ := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{10, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseGhost
	corpse := Vec3{45, 0, 0} // 35 yd on: too far to stand and reclaim, so the ghost walks
	// A route whose first stand is half a yard on, so that segment fits the short window below.
	f.PathFunc = func(from, to Vec3) navmesh.Route {
		at := Vec3{from[0] + 0.5, from[1], from[2]}
		return navmesh.Route{Kind: navmesh.RouteComplete, Points: []Vec3{from, at}}
	}
	p := raidWipeRun(rig)
	until := p.now().Add(250 * time.Millisecond)
	f.WalkBlock = func(ctx context.Context) error {
		f.Clock.Advance(time.Minute) // by the time the link answers, the corpse run's budget is long spent
		<-ctx.Done()
		return ErrLinkLost
	}
	if p.corpseWalk(context.Background(), corpse, until) {
		t.Fatal("corpseWalk = true; want the lost link to end it")
	}
	if p.stopReason != "link-lost" {
		t.Fatalf("stop = %q; want link-lost", p.stopReason)
	}
}

// TestPlayRaidCorpseRunAnswersARezOffer: a raise offered while the corpse run waits a pack out is answered the way a
// dead character answers it. A party member's offer is accepted and ends the run revived, with no reclaim; a stranger's
// is refused, and the run goes on waiting for the ground to clear (#358 round 7).
func TestPlayRaidCorpseRunAnswersARezOffer(t *testing.T) {
	rigFor := func(t *testing.T) (*playRig, *PlayFake, wire.GUID) {
		t.Helper()
		rig, _ := raidWipeRig(t)
		f := rig.fake
		f.SelfPos, f.GoldenOwner.SelfMap = Vec3{30, 0, 0}, rig.route.Map
		f.SelfPhase = PhaseGhost
		f.CorpsePos, f.CorpseMap = Vec3{30, 0, 0}, rig.route.Map
		pack := fightGUID(9)
		f.AddUnit(Unit{GUID: pack, Entry: 11320, Pos: Vec3{30, 0, 0}, HP: 1000, MaxHP: 1000})
		return rig, f, pack
	}
	t.Run("a member's offer", func(t *testing.T) {
		rig, f, _ := rigFor(t)
		healer := rig.cfg.Raid.Healers[0]
		f.Clock.After(10*time.Second, func() { f.Offer = &RezOffer{By: healer} })
		p := raidWipeRun(rig)
		if !p.corpseRun(context.Background(), p.now().Add(time.Minute)) {
			t.Fatalf("corpseRun = false (stop %q); want the member's offer to end it revived", p.stopReason)
		}
		if !f.Rezzed {
			t.Fatal("the member's offer was not accepted")
		}
		if f.Reclaims != 0 {
			t.Fatalf("reclaims = %d; want none: the raise was offered, not reclaimed", f.Reclaims)
		}
		if f.Declined != 0 {
			t.Fatalf("declined = %d; want none: the offer came from a party member", f.Declined)
		}
		if f.SelfPhase != PhaseAlive {
			t.Fatalf("phase = %q; want alive after the accepted offer", f.SelfPhase)
		}
	})
	t.Run("a stranger's offer", func(t *testing.T) {
		rig, f, pack := rigFor(t)
		f.Clock.After(10*time.Second, func() { f.Offer = &RezOffer{By: "Astranger"} })
		f.Clock.After(20*time.Second, func() { f.MoveUnit(pack, Vec3{0, 200, 0}) })
		p := raidWipeRun(rig)
		if !p.corpseRun(context.Background(), p.now().Add(time.Minute)) {
			t.Fatalf("corpseRun = false (stop %q); want the pack waited out and the corpse reclaimed", p.stopReason)
		}
		if f.Rezzed {
			t.Fatal("the stranger's offer was accepted")
		}
		if f.Declined != 1 {
			t.Fatalf("declined = %d; want the stranger's offer refused once", f.Declined)
		}
		if f.Reclaims != 1 {
			t.Fatalf("reclaims = %d; want the corpse reclaimed once the pack left", f.Reclaims)
		}
	})
}

// TestPlayCorpseRunReportsALostLinkAtTheDeadline: the corpse run's budget ends in the same instant the link dies. The
// reclaim answers the deadline's own error, so the refusal alone cannot say which it was; the link's state does, and
// the run stops `link-lost` rather than `recover` (#358 round 7).
func TestPlayCorpseRunReportsALostLinkAtTheDeadline(t *testing.T) {
	rig, _ := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{30, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseGhost
	f.CorpsePos, f.CorpseMap = Vec3{30, 0, 0}, rig.route.Map
	f.ReclaimRefused = 1 << 30 // the server never answers: the run waits its whole budget out
	window := 30 * time.Second
	f.Clock.After(window-time.Second, func() { f.LinkDown = true })
	p := raidWipeRun(rig)
	if p.corpseRun(context.Background(), p.now().Add(window)) {
		t.Fatal("corpseRun = true; want the lost link to end the recovery")
	}
	if p.stopReason != "link-lost" {
		t.Fatalf("stop = %q; want link-lost (a spent deadline must not hide the dead link)", p.stopReason)
	}
	if f.Reclaims != 0 {
		t.Fatalf("reclaims = %d; want none", f.Reclaims)
	}
}

// TestPlayCorpseRunReQueriesAStaleCorpsePoint: the server's corpse point moves while the announced reclaim delay runs,
// so the reclaim is refused as too far. The run asks where the corpse lies again instead of retrying the old point:
// the new answer is walked to and reclaimed (#358 round 7).
func TestPlayCorpseRunReQueriesAStaleCorpsePoint(t *testing.T) {
	rig, _ := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{60, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	f.ReclaimAfter = 2 * time.Second // the announced delay: the point moves while it runs
	if err := f.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{60, 0, 0}, rig.route.Map // back on the corpse's own ground
	moved := Vec3{60, 100, 0}
	f.Clock.After(time.Second, func() { f.CorpsePos = moved })
	p := raidWipeRun(rig)
	if !p.corpseRun(context.Background(), p.now().Add(time.Minute)) {
		t.Fatalf("corpseRun = false (stop %q); want the corpse's new point walked to and reclaimed", p.stopReason)
	}
	if f.CorpseQueries < 2 {
		t.Fatalf("corpse queries = %d; want the corpse asked for again after the stale point was refused", f.CorpseQueries)
	}
	if f.Reclaims != 1 {
		t.Fatalf("reclaims = %d; want the corpse reclaimed once", f.Reclaims)
	}
	if left := dist3(f.SelfPos, moved); left > playCorpseReach {
		t.Fatalf("the reclaim went out %.1f yd from the corpse's new point; want within %.0f yd", left, playCorpseReach)
	}
}

// TestPlayRaidGraveyardReviveWalksBackAlive: this core answers the release of a leader that died in the raid by
// reviving it ALIVE at the instance's entrance graveyard (ForeverCore, #358 round 8). The full wipe is recovered on the
// living path the release recovery already has: the leader walks back to the portal alive (`revived_outside`), takes
// the entrance, and the bots are raised inside as they are for a leader that never died. No ghost, no corpse run and
// no reclaim.
func TestPlayRaidGraveyardReviveWalksBackAlive(t *testing.T) {
	rig, group := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{30, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	f.ReleaseAlive = true
	f.Graveyard = Vec3{0, 0, 0} // the entrance graveyard: 100 yd from the plan's portal, on its map
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if f.Reclaims != 0 {
		t.Fatalf("reclaims = %d; want none: the leader came back alive, not a ghost", f.Reclaims)
	}
	if n := len(playReviveLines(f)); n != len(raidRosterNames(group)) {
		t.Fatalf("revive lines = %d; want one per down bot (%d)", n, len(raidRosterNames(group)))
	}
	if f.SelfMap != rig.route.Map {
		t.Fatalf("the leader is on map %d after the recovery; want the instance's %d", f.SelfMap, rig.route.Map)
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if n := len(events(tf, "revived_outside")); n != 1 {
		t.Fatalf("revived_outside events = %d; want one: the release revived the leader alive outside", n)
	}
	if n := len(events(tf, "ghost_enter")); n != 1 {
		t.Fatalf("ghost_enter events = %d; want one: the leader took the entrance again", n)
	}
	if n := len(events(tf, "bot_revive")); n != len(raidRosterNames(group)) {
		t.Fatalf("bot_revive events = %d; want one per down bot (%d)", n, len(raidRosterNames(group)))
	}
	if n := len(events(tf, "ghost_path_failed")); n != 0 {
		t.Fatalf("ghost_path_failed events = %d; want none", n)
	}
}

// TestPlayRaidGraveyardWalkKeepsMovingWhenAttacked: an open-world pack stands on the walk back with the leader as its
// target. The living walk back never fights and never waits: it keeps moving to the portal, and the wipe recovers with
// the leader inside and the bots raised (#358 round 8).
func TestPlayRaidGraveyardWalkKeepsMovingWhenAttacked(t *testing.T) {
	rig, group := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{30, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	f.ReleaseAlive = true
	f.Graveyard = Vec3{0, -100, 0} // the entrance graveyard, on the portal map
	// A pack with the leader as its target trails it the whole way: the living walk back never stops for an attack.
	// It starts far behind, so the raise's own 40 yd ground rule is not what this test reads.
	f.AddUnit(Unit{GUID: fightGUID(9), Entry: 11320, Pos: Vec3{0, -400, 0}, HP: 1000, MaxHP: 1000,
		Combat: true, Target: f.SelfGUID()})
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q): an attack on the way must not stop the walk", next, StateRest, p.stopReason)
	}
	if f.SelfMap != rig.route.Map {
		t.Fatalf("the leader is on map %d; want the instance's %d", f.SelfMap, rig.route.Map)
	}
	if n := len(playReviveLines(f)); n != len(raidRosterNames(group)) {
		t.Fatalf("revive lines = %d; want one per down bot (%d)", n, len(raidRosterNames(group)))
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if n := len(events(tf, "ghost_path_failed")); n != 0 {
		t.Fatalf("ghost_path_failed events = %d; want none", n)
	}
}

// TestPlayRaidWipeLeavesTheGhostPath: a core that answers the release with a ghost still recovers through the ghost
// path: the ghost walks to the portal, enters, and reclaims its corpse. No outside revive is recorded (#358 round 8).
func TestPlayRaidWipeLeavesTheGhostPath(t *testing.T) {
	rig, _ := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{30, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if f.Reclaims != 1 {
		t.Fatalf("reclaims = %d; want the corpse reclaimed once", f.Reclaims)
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if n := len(events(tf, "ghost_enter")); n != 1 {
		t.Fatalf("ghost_enter events = %d; want one", n)
	}
	if n := len(events(tf, "revived_outside")); n != 0 {
		t.Fatalf("revived_outside events = %d; want none for a ghost", n)
	}
}

// TestPlayRaidWipeRezOutsideWalksBackBeforeTheRaise: a party member's resurrection offer arrives while the ghost runs
// to its corpse, and the server's teleport puts the leader back outside the instance. Only an arrival on the raid's
// own map is "inside": the recovery walks the living leader in again before the first `.bot revive`, so no raise goes
// out from outside (#358 round 8).
func TestPlayRaidWipeRezOutsideWalksBackBeforeTheRaise(t *testing.T) {
	rig, group := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{30, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	f.OnRezPoll = func(f *PlayFake) {
		if f.Released && f.SelfPhase == PhaseGhost && f.SelfMap == f.Route.Map {
			f.Offer = &RezOffer{By: group.Healers[0]}
		}
	}
	f.OnRezAccepted = func(f *PlayFake) {
		// The offer's own teleport: alive again at the entrance graveyard, outside the instance.
		f.SelfPos, f.GoldenOwner.SelfMap = Vec3{0, 0, 0}, 1
	}
	var aliveWalks []uint32
	f.OnWalk = func(f *PlayFake, to Vec3) {
		if f.Released && f.SelfPhase == PhaseAlive {
			aliveWalks = append(aliveWalks, f.SelfMap)
		}
	}
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != StateRest {
		t.Fatalf("wipe = %q; want %s (stop %q)", next, StateRest, p.stopReason)
	}
	if f.Reclaims != 0 {
		t.Fatalf("reclaims = %d; want none: the accepted offer ended the corpse run", f.Reclaims)
	}
	if f.SelfMap != rig.route.Map {
		t.Fatalf("the leader is on map %d; want the instance's %d", f.SelfMap, rig.route.Map)
	}
	if len(aliveWalks) == 0 {
		t.Fatal("no walk with the character alive after the offer; want the walk back in")
	}
	if n := len(playReviveLines(f)); n != len(raidRosterNames(group)) {
		t.Fatalf("revive lines = %d; want one per down bot (%d)", n, len(raidRosterNames(group)))
	}
	p.rec.Finish(p.now(), p.stopReason, "")
	tf, err := trace.Read(p.rec.TracePath())
	if err != nil {
		t.Fatalf("trace: %v", err)
	}
	if n := len(events(tf, "revived_outside")); n != 1 {
		t.Fatalf("revived_outside events = %d; want one: the offer put the leader back outside", n)
	}
	if n := len(events(tf, "ghost_enter")); n != 2 {
		t.Fatalf("ghost_enter events = %d; want two: the ghost in, then the raised leader again", n)
	}
	if n := len(events(tf, "bot_revive")); n != len(raidRosterNames(group)) {
		t.Fatalf("bot_revive events = %d; want one per down bot (%d)", n, len(raidRosterNames(group)))
	}
}

// TestPlayRaidWipeStopsAtTheRecoveryDeadline: the living walk back alone spends the wipe's whole recovery budget. The
// entrance trigger and the map wait are bounded by the same deadline as the walk, so nothing is sent afterwards and
// no bot is raised (#358 round 8).
func TestPlayRaidWipeStopsAtTheRecoveryDeadline(t *testing.T) {
	rig, _ := raidWipeRig(t)
	f := rig.fake
	f.SelfPos, f.GoldenOwner.SelfMap = Vec3{30, 0, 0}, rig.route.Map
	f.SelfPhase = PhaseDead
	f.ReleaseAlive = true
	f.Graveyard = Vec3{5000, 0, 0} // far enough that the walk alone outlasts the recovery
	rig.cfg.Limits.Recover = 2 * time.Second
	p := raidWipeRun(rig)
	if next := p.wipe(context.Background()); next != "" {
		t.Fatalf("wipe = %q; want the run stopped at the recovery deadline", next)
	}
	if p.stopReason != "recover" {
		t.Fatalf("stop = %q; want recover", p.stopReason)
	}
	if f.Triggers != 0 {
		t.Fatalf("triggers = %d; want none: the walk spent the recovery budget", f.Triggers)
	}
	if n := len(playReviveLines(f)); n != 0 {
		t.Fatalf("revive lines = %d; want none after the recovery deadline", n)
	}
}

// --- the raid's wipe AS THE SESSION REACHES IT (#358 round 9): through Play(), in both orders ---

// raidAliveWalk is one walk the leader made with the character alive outside the instance, on the way back in.
type raidAliveWalk struct {
	at time.Time
	to Vec3
}

// raidAliveReleaseRig is a raid rig whose release is answered by reviving the leader ALIVE at the entrance graveyard,
// on the plan's portal map: the rig the round 8 full-wipe tests take p.wipe() for, driven here as the session drives
// it. walks collects the living walks back outside, maps the map each `.bot revive` was sent on.
func raidAliveReleaseRig(t *testing.T, group *PlayRaid, script func(f *PlayFake)) (*playRig, *[]raidAliveWalk, *[]uint32) {
	t.Helper()
	walks, maps := &[]raidAliveWalk{}, &[]uint32{}
	rig := newRaidRig(t, group, true, func(f *PlayFake) {
		f.SpawnPacks()
		f.ReleaseAlive = true
		f.Graveyard = Vec3{0, 0, 0} // the entrance graveyard: 100 yd from the plan's portal, on its map
		f.OnWalk = func(f *PlayFake, to Vec3) {
			if f.Released && f.SelfPhase == PhaseAlive && f.SelfMap != f.Route.Map {
				*walks = append(*walks, raidAliveWalk{at: f.Clock.Now(), to: to})
			}
		}
		f.OnRevive = func(f *PlayFake, name string) {
			*maps = append(*maps, f.SelfMap)
		}
		if script != nil {
			script(f)
		}
	})
	rig.cfg.Out = t.TempDir()
	return rig, walks, maps
}

// raidPackEvades drops every living unit from the view: the pack resets once the raid is down, so the recovery's raise
// never stands next to a live hostile. The plan's dead boss stays: it is the clear's evidence.
func raidPackEvades(f *PlayFake) {
	guids := make([]wire.GUID, 0, len(f.Units()))
	for _, u := range f.Units() {
		if !u.Dead {
			guids = append(guids, u.GUID)
		}
	}
	for _, g := range guids {
		f.RemoveUnit(g)
	}
}

// assertRaidAliveWipe is the recovery both orders must land: the release revived the leader outside, the leader walked
// the portal map back in and took the entrance, and every down bot got exactly one `.bot revive <bot> here`, sent on
// the raid's own map, with the wipe state ending in the rest.
func assertRaidAliveWipe(t *testing.T, rig *playRig, res *Result, group *PlayRaid, walks *[]raidAliveWalk, maps *[]uint32) {
	t.Helper()
	f := rig.fake
	if evs := playTraceEvents(t, res, "revived_outside"); len(evs) != 1 {
		t.Fatalf("revived_outside events = %v; want one (stop %q, states %v)", evs, res.Stop, res.States)
	}
	if len(*walks) == 0 {
		t.Fatalf("no walk with the character alive outside (stop %q); want the walk back in", res.Stop)
	}
	if f.Triggers != 2 {
		t.Fatalf("triggers = %d; want two: the entry and the living walk back in", f.Triggers)
	}
	names := raidRosterNames(group)
	if lines := playReviveLines(f); len(lines) != len(names) {
		t.Fatalf("revive lines = %d; want one per down bot (%d)", len(lines), len(names))
	}
	for _, name := range names {
		if n := playCountLines(f.Actions, ".bot revive "+name+" here"); n != 1 {
			t.Fatalf("%s got %d `.bot revive ... here` lines; want one", name, n)
		}
	}
	if len(*maps) != len(names) {
		t.Fatalf("revives recorded = %d; want one per bot (%d)", len(*maps), len(names))
	}
	for i, m := range *maps {
		if m != rig.route.Map {
			t.Fatalf("revive %d was sent on map %d; want the raid's own %d", i, m, rig.route.Map)
		}
	}
	if n := len(playTraceEvents(t, res, "bot_revive")); n != len(names) {
		t.Fatalf("bot_revive events = %d; want one per bot (%d)", n, len(names))
	}
	if i := slices.Index(res.States, StateWipe); i < 0 || i+1 >= len(res.States) || res.States[i+1] != StateRest {
		t.Fatalf("states = %q; want the wipe state to end in %s", strings.Join(res.States, " "), StateRest)
	}
	if f.SelfMap != rig.route.Map {
		t.Fatalf("the leader is on map %d at the end; want the raid's %d", f.SelfMap, rig.route.Map)
	}
}

// TestPlayRaidFullWipeAliveReleaseThroughPlay: order (a) as the session reaches it. The whole raid falls together on
// the fight's first tick, the fight hands straight to the wipe, the release revives the leader alive outside, and the
// recovery walks back in and raises every bot on the raid's map, then rests (#358 round 9).
func TestPlayRaidFullWipeAliveReleaseThroughPlay(t *testing.T) {
	group := raidGroup(14) // two tanks, three healers and fourteen damage dealers: nineteen bots
	fell := false
	rig, walks, maps := raidAliveReleaseRig(t, group, func(f *PlayFake) {
		f.OnFightTick = func(f *PlayFake) {
			if fell {
				return
			}
			fell = true
			f.SelfPhase = PhaseDead
			for _, b := range f.GoldenOwner.Bots {
				b.Dead = true
			}
			raidPackEvades(f)
		}
	})
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !fell {
		t.Fatalf("the fight never ticked (stop %q, states %v)", res.Stop, res.States)
	}
	if i := slices.Index(res.States, StateWipe); i < 0 || i == 0 || res.States[i-1] != StateFight {
		t.Fatalf("states = %q; want the fight to hand straight to the wipe", strings.Join(res.States, " "))
	}
	assertRaidAliveWipe(t, rig, res, group, walks, maps)
}

// TestPlayRaidLeaderDiesFirstThenReleaseRevivesOutside: order (b), the likely Zul'Gurub one, as the session reaches
// it. The leader dies first in the fight and holds for a healer's offer; the bots die during the hold, and the release
// revives the leader alive outside. The dead wait's own way back walks the leader in, the fight's wipe is counted, and
// every bot is raised once on the raid's map before the rest (#358 round 9).
func TestPlayRaidLeaderDiesFirstThenReleaseRevivesOutside(t *testing.T) {
	group := raidGroup(14)
	var killAt time.Time
	fell := false
	rig, walks, maps := raidAliveReleaseRig(t, group, func(f *PlayFake) {
		f.OnFightTick = func(f *PlayFake) {
			if fell {
				return
			}
			fell = true
			f.SelfPhase = PhaseDead
			// The bots fall two seconds into the hold: well after the leader, well before the hold ends.
			f.Clock.After(2*time.Second, func() {
				killAt = f.Clock.Now()
				for _, b := range f.GoldenOwner.Bots {
					b.Dead = true
				}
				raidPackEvades(f)
			})
		}
	})
	rig.cfg.Limits.RezHold = 20 * time.Second
	res := Play(context.Background(), rig.route, rig.ports, rig.cfg)
	if !fell {
		t.Fatalf("the fight never ticked (stop %q, states %v)", res.Stop, res.States)
	}
	wait, wipe := slices.Index(res.States, StateDeadWait), slices.Index(res.States, StateWipe)
	if wait < 0 || wipe < 0 || wait > wipe {
		t.Fatalf("states = %q; want the dead wait before the wipe", strings.Join(res.States, " "))
	}
	if evs := playTraceEvents(t, res, "rez"); len(evs) != 0 {
		t.Fatalf("rez events = %v; want none: the hold ran out and the release revived the leader", evs)
	}
	if evs := playTraceEvents(t, res, "release"); len(evs) != 1 {
		t.Fatalf("release events = %v; want one: the dead wait's own release", evs)
	}
	if killAt.IsZero() || len(*walks) == 0 || !killAt.Before((*walks)[0].at) {
		t.Fatalf("the bots fell at %v and the first walk back was at %v; want the bots down before the release's walk",
			killAt, (*walks))
	}
	if i := playActionAt(rig.fake.Actions, ".bot revive "); i < 0 || rig.fake.Actions[i].At.Before(killAt) {
		t.Fatalf("the bots were raised before they fell (kill at %v, actions %v)", killAt, rig.fake.Actions)
	}
	assertRaidAliveWipe(t, rig, res, group, walks, maps)
}
