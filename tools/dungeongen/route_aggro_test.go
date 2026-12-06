package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
)

// mustRoute runs the check on a synthetic plan: a refused export is the test's own failure, never a finding.
func mustRoute(t *testing.T, p *dungeon.Plan, cs []creature) []string {
	t.Helper()
	got, err := RouteIntoLaterPacks(p, cs, map[int]bool{35: true})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// The check finds a segment walked through a pack a later row pulls: the party walks past the later pack's spawn on
// its way to an earlier one, and the spawn is within its aggro of the walked line.
func TestRouteIntoLaterPacksFindsASegmentThroughAPack(t *testing.T) {
	p := &dungeon.Plan{Name: "probe", Map: 1, Entrance: dungeon.Point{},
		Legs: []dungeon.Leg{{
			Name: "a",
			To:   dungeon.Point{X: 20},
			PullGroups: []dungeon.PullGroup{
				{Entries: []uint32{1}, Positions: []dungeon.Point{{X: 10, Y: 8}}, Radius: 5},
				{Entries: []uint32{2}, Positions: []dungeon.Point{{X: 40}}, Radius: 5,
					Approach: []dungeon.Point{{X: 40}}},
			},
		}}}
	cs := []creature{
		{GUID: 1, Entry: 1, Name: "Early", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 10, Y: 8}},
		{GUID: 2, Entry: 2, Name: "Later", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 25, Y: -2}},
	}
	got, err := RouteIntoLaterPacks(p, cs, map[int]bool{35: true})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range got {
		if strings.Contains(s, "Later") && strings.Contains(s, "guid 2") {
			found = true
		}
	}
	if !found {
		t.Fatalf("a segment through a later pack is no finding: %v", got)
	}
	// The early pack sits on the walked line too, but its row already pulled it: it is no finding. (A move
	// row ends the middle segment; its -1 owner must not report packs pulled before it.)
	for _, s := range got {
		if strings.Contains(s, "Early") {
			t.Fatalf("an already-pulled pack near a later segment is no finding: %v", got)
		}
	}
	// The route stops at the later pack's spawn and the later pull's radius owns it from there: every finding is
	// owned, none is "no row".
	p.Legs[0].To = dungeon.Point{X: 25, Y: -2}
	p.Legs[0].PullGroups[1].Positions[0] = dungeon.Point{X: 25, Y: -2}
	got, err = RouteIntoLaterPacks(p, cs, map[int]bool{35: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatalf("the walk to the later pack is still a finding (owned by the later row): got none")
	}
	for _, s := range got {
		if strings.Contains(s, "no row") {
			t.Fatalf("every finding is owned now: %v", got)
		}
	}
}

// A plain pull's own approach is not a later pack: the segment ending at the move row before it walks out to pull
// that pack, so its spawn is no finding even though the later row owns it. Move rows own nothing (owner -1);
// comparing against the move row's owner reports it.
func TestRouteIntoLaterPacksIgnoresPlainPullApproach(t *testing.T) {
	p := &dungeon.Plan{Name: "probe", Map: 1, Entrance: dungeon.Point{},
		Legs: []dungeon.Leg{{
			Name: "a",
			PullGroups: []dungeon.PullGroup{
				{Entries: []uint32{1}, Positions: []dungeon.Point{{X: 10}}, Radius: 5},
				{Entries: []uint32{2}, Positions: []dungeon.Point{{X: 30}}, Radius: 5,
					Approach: []dungeon.Point{{X: 20}}},
			},
		}}}
	cs := []creature{
		{GUID: 1, Entry: 1, Name: "Early", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 10}},
		{GUID: 2, Entry: 2, Name: "Later", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 30}},
	}
	got, err := RouteIntoLaterPacks(p, cs, map[int]bool{35: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range got {
		if strings.Contains(s, "Early") {
			t.Fatalf("an already-pulled pack near a later segment is no finding: %v", got)
		}
	}
	for _, s := range got {
		if strings.Contains(s, "Later") && strings.Contains(s, "guid 2") &&
			strings.Contains(s, "rows 1->2") {
			t.Fatalf("the plain pull's own approach is not a later pack: %v", got)
		}
	}
	found := false
	for _, s := range got {
		if strings.Contains(s, "Later") && strings.Contains(s, "guid 2") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the later pack past the approach is still a finding: %v", got)
	}
}

// A stand pull's stand inside a pack's aggro IS reported: the party walks to the stand and waits there, so the stand
// is where the pull happens, not an approach walked through. The segment ending at the stand's move row reports the
// pack the stand row pulls even though it is the next row.
func TestRouteIntoLaterPacksReportsStandPullStandInsideAggro(t *testing.T) {
	p := &dungeon.Plan{Name: "probe", Map: 1, Entrance: dungeon.Point{},
		Legs: []dungeon.Leg{{
			Name: "a",
			To:   dungeon.Point{X: -100},
			PullGroups: []dungeon.PullGroup{
				{Entries: []uint32{1}, Positions: []dungeon.Point{{X: 50}}, Radius: 5,
					Approach: []dungeon.Point{{X: 0}}, StandPull: true},
				{Entries: []uint32{2}, Positions: []dungeon.Point{{X: 0, Y: 80}}, Radius: 55,
					Approach: []dungeon.Point{{X: 0, Y: 60}}},
			},
		}}}
	// Stand sits at (0,0); the pack it pulls sits 12 yd off the stand's outgoing segment (a real stand-in-aggro
	// defect: the party waits at the stand inside the pack's reach).
	cs := []creature{
		{GUID: 1, Entry: 1, Name: "Early", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 50}},
		{GUID: 2, Entry: 2, Name: "Later", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: -12, Y: 30}, DetectionRange: 15},
	}
	found := false
	for _, s := range mustRoute(t, p, cs) {
		if strings.Contains(s, "Later") && strings.Contains(s, "guid 2") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the stand-pull stand inside the later pack's aggro is still reported: %v", mustRoute(t, p, cs))
	}
}

// A stand pull is fought from its stand: the segments around its row start and end at the stand (the move row right
// before it), not at the row's own point (the pack centroid). Later sits 12 yd off the true lines through the stand
// but 28 yd off every centroid line, and StrayQ sits 12 yd off the invented stand -> centroid hop but 50 yd off every
// walked line: the check reports Later by the stand, and nothing by the centroid. The stand -> stand hop itself is
// zero-length (the party-point fix collapses it) and skipped, so the report comes from the walked line into the stand.
func TestRouteIntoLaterPacksStandPullWalksFromTheStand(t *testing.T) {
	p := &dungeon.Plan{Name: "probe", Map: 1, Entrance: dungeon.Point{},
		Legs: []dungeon.Leg{{
			Name: "a",
			To:   dungeon.Point{X: -100},
			PullGroups: []dungeon.PullGroup{
				{Entries: []uint32{1}, Positions: []dungeon.Point{{X: 50}}, Radius: 5,
					Approach: []dungeon.Point{{X: 0}}, StandPull: true},
				{Entries: []uint32{2}, Positions: []dungeon.Point{{X: 0, Y: 80}}, Radius: 55,
					Approach: []dungeon.Point{{X: 0, Y: 60}}},
			},
		}}}
	cs := []creature{
		{GUID: 1, Entry: 1, Name: "Early", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 50}},
		{GUID: 2, Entry: 2, Name: "Later", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: -12, Y: 30}, DetectionRange: 15},
		{GUID: 3, Entry: 99, Name: "StrayQ", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 50, Y: 12}, DetectionRange: 15},
	}
	got, err := RouteIntoLaterPacks(p, cs, map[int]bool{35: true})
	if err != nil {
		t.Fatal(err)
	}
	want := "probe leg 0 rows 0->1 (end leg 0): passes 30.0 yd from Later (guid 2, entry 2) owned by leg 0 row 4"
	found := false
	for _, s := range got {
		if s == want {
			found = true
		}
		if strings.Contains(s, "StrayQ") {
			t.Fatalf("the invented stand -> centroid hop is not walked: %v", got)
		}
		if strings.Contains(s, "Early") {
			t.Fatalf("an already-pulled pack near a later segment is no finding: %v", got)
		}
	}
	if !found {
		t.Fatalf("the stand's outgoing segment passes the later pack: want %q, got %v", want, got)
	}
}

// The aggro reach is the repo's rule: AggroRadius at the plan's party level (level_band[0]), plus the party's spread
// and the spawn's wander. A NO_AGGRO spawn next to the route is never reported (the mutation drops the skip); a raid
// spawn 22 yd off the route with the 10 yd spread still is (the reach needs the spread, not just detection range).
func TestRouteIntoLaterPacksUsesTheRepoAggroRule(t *testing.T) {
	mkplan := func(kind string) *dungeon.Plan {
		return &dungeon.Plan{Name: "probe", Map: 1, Kind: kind, LevelBand: []int{60, 60}, Entrance: dungeon.Point{},
			Legs: []dungeon.Leg{{
				Name: "a",
				To:   dungeon.Point{X: 20},
				PullGroups: []dungeon.PullGroup{
					{Entries: []uint32{1}, Positions: []dungeon.Point{{X: 10}}, Radius: 5},
					{Entries: []uint32{2}, Positions: []dungeon.Point{{X: 10}}, Radius: 5},
				},
			}}}
	}
	p := mkplan("")
	cs := []creature{
		{GUID: 1, Entry: 1, Name: "Early", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 10}},
		// NO_AGGRO (flags_extra 0x2): 2 yd off the route, inside any detection range, spread or wander: still no
		// finding even though the reach (spread plus wander on top of a 0 AggroRadius) would otherwise cover it.
		{GUID: 2, Entry: 2, Name: "Quiet", LevelMax: 60, Faction: 14, Pos: dungeon.Point{X: 10, Y: 2}, DetectionRange: 20, FlagsExtra: 0x2},
		// A raid spawn 22 yd off the route: detection range alone (20) misses it, but the raid's 10 yd spread reaches 30.
		{GUID: 3, Entry: 2, Name: "Raid", LevelMax: 60, Faction: 14, Pos: dungeon.Point{X: 10, Y: 22}, DetectionRange: 20},
	}
	got, err := RouteIntoLaterPacks(p, cs, map[int]bool{35: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range got {
		if strings.Contains(s, "Quiet") {
			t.Fatalf("a NO_AGGRO spawn next to the route is no finding: %v", got)
		}
	}
	raid := mkplan("raid")
	raidGot := mustRoute(t, raid, cs[1:])
	found := false
	for _, s := range raidGot {
		if strings.Contains(s, "Raid") && strings.Contains(s, "guid 3") {
			found = true
		}
	}
	if !found {
		t.Fatalf("a raid spawn 22 yd off the route with the 10 yd spread is a finding: %v", raidGot)
	}
}

// legSkip is keyed by the plan leg, not the export leg: with an optional leg before a skipped one the legs after close
// up, so looking the skip up by the export leg (the mutation) reads the wrong plan leg. The optional leg here leaves
// no rows; the plan's leg 1 is the export's leg 0, and its skip entry must still be skipped there.
func TestRouteIntoLaterPacksMapsSkipToPlanLeg(t *testing.T) {
	p := &dungeon.Plan{Name: "probe", Map: 1, Entrance: dungeon.Point{},
		Legs: []dungeon.Leg{{
			Name:     "opt",
			To:       dungeon.Point{X: 5},
			Optional: &dungeon.OptionalLeg{Item: 9240, Name: "Mallet"},
			Steps: []dungeon.Step{{
				UseObject: &dungeon.UseObject{Entry: 1, Near: &dungeon.Point{X: 5}, Stand: &dungeon.Point{X: 4}, RequiresItem: &dungeon.ItemRef{Entry: 9240, Name: "Mallet"}},
			}},
		}, {
			Name: "a",
			To:   dungeon.Point{X: 20},
			Skip: []uint32{2},
			PullGroups: []dungeon.PullGroup{
				{Entries: []uint32{1}, Positions: []dungeon.Point{{X: 10}}, Radius: 5},
				{Entries: []uint32{2}, Positions: []dungeon.Point{{X: 10}}, Radius: 5},
			},
		}}}
	// The skipped entry sits 10 yd off the route: no finding even though a later row pulls it.
	cs := []creature{
		{GUID: 1, Entry: 1, Name: "Early", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 10}},
		{GUID: 2, Entry: 2, Name: "Skipped", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 10, Y: 10}, DetectionRange: 15},
	}
	for _, s := range mustRoute(t, p, cs) {
		if strings.Contains(s, "Skipped") {
			t.Fatalf("a skip-listed entry is no finding even after an optional leg shifts the export legs: %v", mustRoute(t, p, cs))
		}
	}
}

// The detection default is 20: a spawn the export carries no range for engages at 20 yd, not 0. Turning the default
// off (the mutation) makes the walk past the later pack clean, so the test goes red. The reach adds the party's
// spread on top (3 yd for a dungeon), so a detection-5 spawn 10 yd off the route stays out, while detection 20 still
// reports it.
func TestRouteIntoLaterPacksDefaultsDetectionTo20(t *testing.T) {
	p := &dungeon.Plan{Name: "probe", Map: 1, LevelBand: []int{60, 60}, Entrance: dungeon.Point{},
		Legs: []dungeon.Leg{{
			Name: "a",
			To:   dungeon.Point{X: 20},
			PullGroups: []dungeon.PullGroup{
				{Entries: []uint32{1}, Positions: []dungeon.Point{{X: 10}}, Radius: 5},
				{Entries: []uint32{2}, Positions: []dungeon.Point{{X: 10}}, Radius: 5},
			},
		}}}
	cs := []creature{
		{GUID: 1, Entry: 1, Name: "Early", LevelMax: 60, Faction: 14, Pos: dungeon.Point{X: 10}},
		{GUID: 2, Entry: 2, Name: "Later", LevelMax: 60, Faction: 14, Pos: dungeon.Point{X: 10, Y: 10}},
	}
	if got := mustRoute(t, p, cs); len(got) == 0 {
		t.Fatalf("a later pack 10 yd off the route is a finding at the 20 yd default: got none")
	}
	cs[1].DetectionRange = 5
	if got := mustRoute(t, p, cs); len(got) != 0 {
		t.Fatalf("a later pack 10 yd off the route with detection 5 is no finding (reach 8): %v", got)
	}
}

// routeAggroKnownFailing lists the hand-written plans whose route passes within aggro of a pack a later row pulls
// (or of no row). The check walks the live-export rows (plandrift options: DropCompanionsLoot, CarrierChests,
// GMCrossDirect) and uses the repo's aggro rule (worldspawn.AggroRadius at level_band[0], plus the party's spread and
// the spawn's wander). A plan that passes now fails the test until it is taken off; any other change in a count, up
// or down, fails too, so a drop needs the pin updated with a one-line reason. Draft plans are not checked: skeletons
// have no mapped route. Straight segments are the approximation (the navmesh path is out of scope, L1) and patrols
// stand where the export put them (L2).
//
// Counts are measured on origin/dev (the ZG count must drop when W25-1 lands: the Arlokk terrace reordering walks
// each approach on its pack's level; the comment then says so).
var routeAggroKnownFailing = map[string]int{
	"ragefire_chasm":       161,                                                                       // proof-2 (was 164): the step-14 Trogg pair and Shaman five-pack are one pull, so one fewer split pull walks segments past later packs. #262 split the cave's unlinked trogg pair (44 yd apart, one pull was a pack spread) into two pulls: the second pull's own stand walk costs 8 segments with the east member first (161); pulling the west one first walks back past the first stand, 12 more (165).
	"wailing_caverns":      172,                                                                       // #301 Forever re-placements (was 128): the Kresh boss row at his spawn and the cobrahn_b Druid row at the core leader's spawn add seven segments that pass later packs (135); the fix round's two splits at the core spawns add nine more (144); the three approach points on the mesh add five more (149); round 3's three route-check approach points add six more rows' segments (155); round 5's 18 pythas_a via points add 16 (leg 6 rows 0->17: 2->3 through 10->11 and 14->15 through 16->17, the last via to the leg's `to` at 17->18), each a straight chord past a spawn no row pulls on that road (Adders 33947/33952, Druids 33964/26225, Crocolisk 27365, Ectoplasms 26228/26229; the last via stands 13.7 yd from the 26229 patrol, so both of its chords report it), the cobrahn_b single-Viper approach row adds three (its walk to the pack passed the next plain pull's Viper 33948 and Druid 33938 and the no-row Adder 33952), and the old Cobrahn->pythas_a `to` chord's four go with the walk now starting on the Cobrahn point. The chords are the check's straight-segment approximation (L1) of a walk plan-check completes on the navmesh (249 points, 0 issues): the same class as the pins above, not a walk through a later pull (170), for the live proof to watch. 2026-12-03 named stands (172): the 12 stands the run used to compute walk two more chords past a spawn no row pulls.
	"deadmines":            623,                                                                       // second-server trim (was 748, then 644), then 603: the dropped lab legs walk no segments past later packs, and rhahk_zor lost its lab-return via (a direct mine walk: 41 fewer). 2026-12-05 Karrz import batch 3: 603 -> 623, the five approach points on the foundry and mine walks and the folded hall walk pass 20 more later packs; no ceiling or radius changed.
	"uldaman":              246,                                                                       // ci-lint fix round (was 247): the new approach rows add walked segments past later packs.
	"zulfarrak":            54,                                                                        // zulfarrak re-pinned for the waypoint lint fixes (was 56): the moved points pass two fewer later packs, rows renumbered.
	"karazhan_crypt":       439,                                                                       // waypoint pass (was 447): the moved Hivaxxis and lower-crypt stands walk past fewer later packs.
	"molten_core":          253,                                                                       // boss rows own their boss (was 315). raids-mc-bwl-ony (was 270): the moved stands walk past fewer later packs.
	"blackwing_lair":       312,                                                                       // boss rows own their boss (was 344). raids-mc-bwl-ony (was 321): the moved stands walk past fewer later packs.
	"zul_gurub":            637,                                                                       // 637 on walk 41: the Jeklik boss approach moved to the walk-39 floor point (-12269.3 -1389.4), so the leg-0 last segment passes two more unowned flying bat loops (91555 at 20.2 yd, 91554 at 23.5; +2). Combined 2026-11-05 (was 779 on walk 38's side, 647 on the Arlokk side): the Arlokk loop order pulls the top, then the z 60 ledge, then the ring, where the mesh reaches each one, so the ledge/ring passes walk 38's pin counted are not walked; the Jin'do hall stands and the Jeklik patrol split put each stand's own pack inside the route model's reach (a stand inside the tank's 28.5 yd shot is inside the route reach 32-37), and the unowned flying bats (91548-91555, 13-30 yd above the plateau) stay: no row reaches them. Under the Arlokk loop order alone the 717 -> 647 fall was the loop order's; leg 4 alone is 237 (317 under the earlier one-ascent order, 144 before that re-route), the difference being the corrupted-wander cap the checker had put on ZG's champion 49794 (entry 11356 in wander).
	"ruins_of_lordaeron":   359,                                                                       // the dense graveyard and courtyard rows: the draft's walks pass the next row's packs; the live run settles the pull order. 359 (was 370, 2026-12-05): the statue event's leg now follows the courtyard pulls and the graveyard with Rath'mael follows it, so the walk back from the graveyard to the statue is gone and the routes pass fewer later packs.
	"ruins_of_ahnqiraj":    163,                                                                       // re-pinned for the AQ20 walk-30 fixes (was 169): Kurinnaxx pack 5, Ayamiss altar/SW packs and the Buru reorder pull after their bosses or later, so fewer walked segments pass a later pack.
	"temple_of_ahnqiraj":   512,                                                                       // re-pinned for the AQ waypoint pass (was 520): the merged stands and the stands moved off walls and water walk fewer later packs.
	"naxxramas":            623,                                                                       // waypoint pass (was 647): the moved leg stands and vias walk past fewer later packs.
	"stormwrought_ruins":   581,                                                                       // hand-maintained from the generated draft (waypoint pass 2026-11-03): the route into each pack walks past the dense custom packs.
	"lower_karazhan_halls": 991,                                                                       // waypoint pass (was 1000): the moved stands walk past fewer later packs.
	"upper_karazhan_halls": 379,                                                                       // waypoint pass (was 383): the moved stands walk past fewer later packs.
	"emerald_sanctum":      17,                                                                        // waypoint pass (was 15): the moved north_hall stands' segments pass two more later packs.
	"timbermaw_hold":       195,                                                                       // waypoint pass (was 214): the reworked loktanag_lower vias walk past fewer later packs.
	"hateforge_quarry":     754,                                                                       // newly hand-maintained (was a generated draft): the current route passes.
	"maraudon_orange":      121, "maraudon_purple": 272, "blackrock_depths": 722, "scholomance": 2472, // newly hand-maintained (were generated): the current route's passes; the water fixes at the two Maraudon starts add two and nine segments.
	"razorfen_kraul": 373, "dire_maul_north": 46, "windhorn_canyon": 436, "upper_blackrock_spire": 459, // Karrz import batch 2 (2026-12-05): razorfen_kraul 342 -> 373, the six re-anchored rows and the entrance ledge's direct hop walk the route past more later packs; the dropped rotthorn groups remove none of them.
	"blackfathom_deeps": 358, "gnomeregan": 182, "lower_blackrock_spire": 818, "stormwind_vault": 421, // blackfathom_deeps 311 -> 358 in the 2026-12-01 Forever plan round: the Sarevess leg and the unreachable Ghamoo-ra pool packs are gone, and the remaining route is the reachable one. gnomeregan 359 -> 182 (route order fix 2026-11-12): the short route enters each wing once and drops 89 packs, so fewer walked segments pass a later pack. The round-2 re-add measured 191 and is gone (issue #1542 round 3, 2026-11-13): the lower-deck 6212/6232 pack's only walk is the 265 yd lower-deck loop, which crosses leg 3's own pull groups 13-14 and the dropped packs at -724 698 and -706 693, so the pin is back to 182.
	"frostmane_hollow": 149, "dire_maul_east": 97, "dire_maul_west": 189, "razorfen_downs": 365, "sunken_temple": 337, // razorfen_downs 379 -> 365: the 2026-12-05 import drops the Death's Head room's walk rows and trims the patrol rows. // dire_maul_west 199 -> 189: the revanchion to and the immol'thar stand move out of aggro, dropping their passes.
	"scarlet_armory": 78, "scarlet_cathedral": 222, "scarlet_graveyard": 142, "scarlet_library": 162, "shadowfang_keep": 390, // 2026-12-05 Ragetooth round: 383 -> 390, the patrol's own stand pull right after the step-75 pack adds the walk up to the stand on the loop and back down to the next pack (7 more walked segments pass a later pack's aggro); no pull row moved except that one. Karrz import batch 1 (2026-12-02): armory 99 -> 78 and library 154 -> 162, cathedral 215 -> 222. The armory's seven northern groups (14 rows with no spawn of their entry) went, so 21 passes went. The library's +8 and cathedral's +7 come with the four computed-stand approach points each and the rows the round dropped or re-anchored; the test's own list names the extra segments, and no pull was moved to create a pass. Shadowfang Keep's courtyard-door round (2026-12-02, was 373) splits the one cells-to-courtyard crossing into the 40 yd climb to the landing and the crossing itself, so the single segment's 15 passes become 25 (18 of them the same courtyard spawns, each counted once per row pair) and the climb's height brings the four 3877 yard guardsmen (leg 5 rows 5, 6 and 8; 13.5-25.6 yd) inside the level-19 reach; the stand is 3.06 yd from the door and the nearest of them stands 13.5 yd from the climb, so no stand placement on the landing walks clear of them.
	"stormwind_stockade": 180, "stratholme_live": 135, "stratholme_undead": 294, // newly hand-maintained: straight-segment counts for the draft routes.
	// newly hand-maintained (waypoint lint fixes): measured route passes of the four drafts.
	// Re-pinned for the TB plan reconcile: razorfen_kraul 256 -> 309 and dire_maul_north 36 -> 57 (ported/split legs and TB's
	// leg order), scarlet_graveyard 184 -> 178 (the hall split moves the hall rows before the bosses), and dragonmaw_retreat
	// 398 -> 429 (the searistrasz_line split). dire_maul_west and shadowfang_keep keep the live plans' rows (the reconcile
	// port is the same revanchion leg and the same door/courtyard legs, already in them); shadowfang_keep 382 -> 383 is the
	// odo hop's launch point moved to -262.5 2150.3 (4.0 yd from the landing, outside kArriveYd 3).
	// Karrz import batch 2 (2026-12-05): scarlet_graveyard 220 -> 142 (the four crypt groups and the Duke/Scorn legs are
	// gone) and razorfen_kraul 342 -> 373 (the six re-anchored rows and the entrance ledge's direct hop walk the route
	// past more later packs); no other pull moved.
	"crescent_grove": 433, "dragonmaw_retreat": 382, "gilneas_city": 267, "black_morass": 385,
}

// TestNoRouteSegmentPassesALaterPack: no straight segment between two consecutive rows passes within aggro of a spawn
// that a later row pulls (or that no row pulls). See RouteIntoLaterPacks.
func TestNoRouteSegmentPassesALaterPack(t *testing.T) {
	sf := loadSpecT(t)
	checked := 0
	for _, ps := range sf.Plans {
		if !ps.Handwritten {
			continue
		}
		dir := exportDir(ps)
		if dir == "" {
			t.Errorf("%s: no creature export under testdata", ps.Name)
			continue
		}
		p, err := dungeon.Load(filepath.Join(plansDirT, ps.Name+".json"))
		if err != nil {
			t.Errorf("%s: %v", ps.Name, err)
			continue
		}
		cs, err := readCreatures(filepath.Join(dir, "creatures.tsv"))
		if err != nil {
			t.Fatal(err)
		}
		checked++
		found, err := RouteIntoLaterPacks(p, cs, map[int]bool{35: true})
		if err != nil {
			t.Errorf("%s: %v", ps.Name, err)
			continue
		}
		known, listed := routeAggroKnownFailing[ps.Name]
		switch {
		case len(found) == 0 && listed:
			t.Errorf("%s passes now: take it off routeAggroKnownFailing", ps.Name)
		case len(found) != known:
			t.Errorf("%s: %d route segments pass a later pack (known %d):\n  %s", ps.Name, len(found), known, strings.Join(found, "\n  "))
		}
	}
	if checked < 3 {
		t.Errorf("only %d hand-written plans checked", checked)
	}
}

// A boss row owns its own boss and the boss's phase entries (boss.phase_entries, which the export does not carry): the
// final approach walks to the boss row's point, passing the boss at 0 yd and the phase add at 3.6 yd, and that is no
// finding. Before the fix the boss row owned only its First entries, so both were reported as owned by no row.
func TestRouteIntoLaterPacksBossRowOwnsItsBoss(t *testing.T) {
	p := &dungeon.Plan{Name: "probe", Map: 1, Entrance: dungeon.Point{},
		Legs: []dungeon.Leg{{
			Name: "a",
			Boss: &dungeon.Boss{Entry: 7, Position: dungeon.Point{X: 40}, Radius: 5,
				Approach:     []dungeon.Point{{X: 0}},
				PhaseEntries: []uint32{8}},
		}}}
	cs := []creature{
		{GUID: 1, Entry: 7, Name: "Boss", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 40}},
		{GUID: 2, Entry: 8, Name: "Add", LevelMax: 20, Faction: 14, Pos: dungeon.Point{X: 42, Y: 3}},
	}
	if got := mustRoute(t, p, cs); len(got) != 0 {
		t.Fatalf("the final approach passing its own boss and phase add is no finding: %v", got)
	}
}
