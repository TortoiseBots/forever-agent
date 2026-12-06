package dungeon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// turtleCustomPlans are the plans of Turtle-custom content: a Forever server has none of it, so the plan says n/a.
var turtleCustomPlans = []string{
	"black_morass", "crescent_grove", "dragonmaw_retreat", "emerald_sanctum", "frostmane_hollow",
	"gilneas_city", "hateforge_quarry", "karazhan_crypt", "lower_karazhan_halls", "stormwind_vault",
	"stormwrought_ruins", "timbermaw_hold", "upper_karazhan_halls", "windhorn_canyon",
}

// TestEveryPlanHasForeverStatus: every plan file says where it stands on the Forever side, and it says so with one of
// the six words: the 14 Turtle-custom plans are n/a, and every other plan is todo, exported, refused, blocked or
// live-checked once it has been through that step. The plans checked against the Forever world export in batches (issue #223) are the
// exported and refused ones; the rest still wait for a batch.
func TestEveryPlanHasForeverStatus(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(plansDir, "*.json"))
	if err != nil || len(files) < 40 {
		t.Fatalf("%d plan files: %v", len(files), err)
	}
	custom := map[string]bool{}
	for _, n := range turtleCustomPlans {
		custom[n] = true
	}
	words := []string{ForeverNA, ForeverTodo, ForeverExported, ForeverRefused, ForeverBlocked, ForeverLiveChecked}
	seen := map[string]int{}
	for _, f := range files {
		p, err := Load(f)
		if err != nil {
			t.Errorf("%v", err)
			continue
		}
		word, _, _ := strings.Cut(p.ForeverStatus, " ")
		if p.ForeverStatus == "" || !contains(words, word) {
			t.Errorf("%s: forever_status %q: start with %s", f, p.ForeverStatus, strings.Join(words, ", "))
			continue
		}
		seen[word]++
		switch {
		case p.Name == "ragefire_chasm" && word != ForeverExported:
			t.Errorf("%s: %q, want %s", f, p.ForeverStatus, ForeverExported)
		case p.Name == "blackfathom_deeps" && word != ForeverExported:
			t.Errorf("%s: %q, want %s (the deep-water legs export with the swim flag)", f, p.ForeverStatus, ForeverExported)
		case custom[p.Name] && word != ForeverNA:
			t.Errorf("%s: %q, want %s", f, p.ForeverStatus, ForeverNA)
		}
	}
	if seen[ForeverNA] != len(turtleCustomPlans) {
		t.Errorf("n/a plans: %v, want the %d Turtle-custom ones", seen[ForeverNA], len(turtleCustomPlans))
	}
	if seen[ForeverExported] < 1 {
		t.Errorf("forever_status words: %v, want at least one exported", seen)
	}
}

// TestTurtleCustomPlansAreNotApplicable: the 14 plans of Turtle-custom content name it, so a reader knows a Forever
// server cannot run them at all.
func TestTurtleCustomPlansAreNotApplicable(t *testing.T) {
	for _, n := range turtleCustomPlans {
		p, err := Load(filepath.Join(plansDir, n+".json"))
		if err != nil {
			t.Errorf("%s: %v", n, err)
			continue
		}
		if !strings.HasPrefix(p.ForeverStatus, ForeverNA) || !strings.Contains(p.ForeverStatus, "Turtle") {
			t.Errorf("%s: forever_status %q", n, p.ForeverStatus)
		}
	}
}

// TestSharedPlansKeepTurtleContent: a plan file serves both stacks, so checking a plan against ForeverCore data must
// not delete a spawn a Turtle run needs. Where ForeverCore has no spawn of a Turtle content row, the plan keeps the row
// and says refused for Forever: a Forever run cannot clear it, a Turtle run still can. The counts are the units the
// plan's pull groups and boss rows carry (a boss's `first` and `phase_entries` included), so dropping one member of a
// pack fails the test, not just dropping the entry.
func TestSharedPlansKeepTurtleContent(t *testing.T) {
	tests := []struct {
		plan    string
		entries map[uint32]int // Turtle content ForeverCore has no spawn for: entry -> units in the plan
	}{
		// Deadmines' Defias Companions (3450, summoned by the old server's scripts; ForeverCore summons none), the upper
		// hall's Turtle-only Overseer/Craftsman/Engineer packs and the rows that stood on a Turtle-only spawn were dropped
		// by the 2026-12-05 Karrz import round, so the plan exports (TestForeverDeadminesRowsMatchTheCoreSpawns).
		{"deadmines", nil},
		// Shadowfang Keep's Turtle-only east upper court (Sever 14682, Prelate Ironmane 61969, the Spectral Clerics
		// 61970 and its Rat 4075) was dropped by the 2026-12-01 Forever re-anchor: every row takes a ForeverCore spawn
		// of its entry (TestForeverShadowfangKeepRowsMatchTheCoreSpawns), so the plan no longer keeps Turtle content.
		{"shadowfang_keep", nil},
		// Blackfathom Deeps' Turtle-only Velthelaxx the Defiler wing (62528/62529/62530 and its 4798/4799
		// spawns) is not in the plan: the 2026-12-01 Forever round dropped it at the owner's instruction (the
		// core has no spawn of the wing and no tiles there), so the plan now exports.
		{"blackfathom_deeps", nil},
		// Razorfen Kraul's Turtle-only units (Bramblehide Rootshaper 62501, its Gnarled Bramblehide 62502 and
		// Rotthorn 62503) were dropped by the 2026-12-05 Karrz import batch 2, with the rotthorn crypt groups:
		// the core has no map-47 spawn of them and every remaining row takes a core spawn
		// (TestForeverRazorfenKraulRowsMatchTheCoreSpawns). The plan stays refused for its walk.
		{"razorfen_kraul", nil},
		// Scarlet Graveyard's Turtle spawns (the Scarlet Jailer pack, Duke Dreadmoore and Scorn) were dropped by the
		// same round: the core has no map-189 spawn of them and the crypt holds no core spawn at all
		// (TestForeverScarletGraveyardRowsMatchTheCoreSpawns).
		{"scarlet_graveyard", nil},
		// Scarlet Library's Turtle boss Brother Wystan (61983) was dropped by the 2026-12-02 Karrz import round:
		// the core has no map-189 spawn of him and the leg keeps its real pulls (TestForeverScarletLibraryRowsMatchTheCoreSpawns).
		{"scarlet_library", nil},
		// Scarlet Armory's Turtle boss Armory Quartermaster Daghelm (61982) was dropped by the same round for the
		// same reason (TestForeverScarletArmoryRowsMatchTheCoreSpawns).
		{"scarlet_armory", nil},
		// Scarlet Cathedral has no Turtle-only entry: its Mograine hold is carried as a hold row and pinned by
		// TestScarletCathedralKeepsMograineHold.
		{"scarlet_cathedral", nil},
		// Razorfen Downs' Turtle-only Death's Head room (the Worshipper pack, the Servitor and Battleguard pairs and
		// packs, and the boss Death Prophet Rakameg) was dropped by the 2026-12-05 Karrz import round: every row takes
		// a core spawn.
		{"razorfen_downs", nil},
		// Uldaman has no Turtle-only entry: its refused fields are Revelosh's loot_item and use_item and the two rituals
		// (the holds export since #314).
		{"uldaman", nil},
		// Sunken Temple has no Turtle-only entry: its refused fields are the Atal'alarion unit wait and hold.
		{"sunken_temple", nil},
		// Zul'Farrak's Turtle content: Zel'jeb the Ancient (62495) and the 11 Sandfury Ritualists (62500) of his
		// wing, the Farraki Arena (the boss 62498, its first adds 62496/62497), Gahz'rilla (7273, summoned by the
		// Gong) and the stairs event's Sezz'ziz (7275) and Nekrum Gutchewer (7796).
		{"zulfarrak", map[uint32]int{7273: 1, 7275: 1, 7796: 1, 62495: 1, 62496: 1, 62497: 1, 62498: 1, 62500: 11}},
		// Maraudon Purple has no Turtle-only entry: its refused reason is the core's own spawn positions.
		{"maraudon_purple", nil},
		// Maraudon Orange and Lower Blackrock Spire have no Turtle-only entry: their refused reason is the core's own
		// spawn positions and segments.
		{"maraudon_orange", nil},
		{"lower_blackrock_spire", nil},
		// Blackrock Depths keeps Shan-xi Watershaper (61139), a Turtle NPC with no map-230 spawn in the core.
		{"blackrock_depths", map[uint32]int{61139: 1}},
		// Scholomance keeps Lord Blackwood (14695), the Turtle boss of its leg-7 hall pack, in both packs.
		{"scholomance", map[uint32]int{14695: 2}},
		// The three Dire Maul wings have no Turtle-only entry: their refused reasons are the spawn positions (east,
		// north) and the holds the format cannot carry (west).
		{"dire_maul_east", nil},
		{"dire_maul_north", nil},
		{"dire_maul_west", nil},
		// Stratholme Live's missing units are a transform (10813) and summons (16101, 16102), not Turtle content; its
		// refused reason is the spawn positions and two short segments.
		{"stratholme_live", nil},
		// Stratholme Undead refuses Baron Rivendare's hold; it has no Turtle-only entry.
		{"stratholme_undead", nil},
		// Wailing Caverns Extra refuses the Naralex event's unit waits, gossip and hold; its units are ordinary map-43
		// spawns.
		{"wailing_caverns-extra", nil},
		// Wailing Caverns has no Turtle-only entry: its three core spawn rows and the off-tiles point were re-placed in
		// the #301 plan round, so it is exported rather than refused.
		{"wailing_caverns", nil},
		// Upper Blackrock Spire has no Turtle-only entry: Lord Valthalak (16042) is a ForeverCore encounter
		// (boss_lord_valthalak.cpp, dungeon encounter 3070) whose quest summon (8995, brazier 181050) leaves him
		// without a static spawn; TestUpperBlackrockSpireKeepsValthalak pins the boss row.
		{"upper_blackrock_spire", nil},
		// Molten Core's Turtle-only Basalthar/Smoldaris/Incindis/Thaurissan wing: its bosses (65020, 52145, 57642),
		// Basalthar's twin and `first` add Smoldaris (65021), and the 52150-52152 Shadowforge trash have no map-409
		// spawn in the core.
		{"molten_core", map[uint32]int{65020: 1, 65021: 1, 52145: 1, 52150: 15, 52151: 7, 52152: 8, 57642: 1}},
		// Onyxia's Lair keeps the Turtle trash Onyxian Inciter (49016) and Flamespawn (49017), which have no map-249
		// spawn, and its Turtle phase targets Cindarion (50143) and the Onyxian Hatcher (50144), which the core's
		// Onyxia script replaces with Onyxian Whelps (11262).
		{"onyxias_lair", map[uint32]int{49016: 5, 49017: 3, 50143: 1, 50144: 1}},
		// Blackwing Lair has no Turtle-only entry: the core randomizes any Corrupted Whelp spawn among 14022-14025
		// (GetCreatureEntry), so the four colours are one family, and its refused reasons are the spawn positions and
		// the holds and gossip.
		{"blackwing_lair", nil},
	}
	for _, tc := range tests {
		p, err := Load(filepath.Join(plansDir, tc.plan+".json"))
		if err != nil {
			t.Errorf("%s: %v", tc.plan, err)
			continue
		}
		got := map[uint32]int{}
		for _, l := range p.Legs {
			for _, g := range l.PullGroups {
				for _, e := range g.Entries {
					got[e]++
				}
			}
			if l.Boss != nil {
				got[l.Boss.Entry]++
				for _, e := range l.Boss.First {
					got[e]++
				}
				for _, e := range l.Boss.PhaseEntries {
					got[e]++
				}
			}
		}
		for e, want := range tc.entries {
			if got[e] != want {
				t.Errorf("%s: entry %d has %d units, want %d: it is Turtle content ForeverCore lacks and must stay in the plan", tc.plan, e, got[e], want)
			}
		}
		// A plan with Turtle-only units cannot be cleared for Forever, so it says refused. Wailing Caverns has no such
		// unit, and its three core spawn rows and the off-tiles point were re-placed in the #301 plan round; the Naralex
		// event (#314) has none either and exports since gossip and hold rows are carried. Shadowfang Keep dropped its
		// Turtle-only court rows in the 2026-12-01 re-anchor, and the 2026-12-02 Karrz import round dropped the two
		// Scarlet Turtle bosses and re-anchored the other rows, so those three wings export too; Blackfathom Deeps'
		// deep-water legs export with the swim flag (flag 524288) since 2026-12-05, so it is exported.
		want := ForeverRefused
		switch tc.plan {
		case "wailing_caverns", "wailing_caverns-extra", "shadowfang_keep", "scarlet_library", "scarlet_armory", "scarlet_cathedral",
			"scarlet_graveyard", "razorfen_downs", "deadmines":
			want = ForeverExported
		case "blackfathom_deeps":
			want = ForeverExported
		}
		if word, _, _ := strings.Cut(p.ForeverStatus, " "); word != want {
			t.Errorf("%s: forever_status %q, want %s", tc.plan, p.ForeverStatus, want)
		}
	}
}

// TestUpperBlackrockSpireKeepsValthalak: Lord Valthalak (16042) has no static ForeverCore map-229 spawn at difficulty 1,
// but the core ships his boss script (boss_lord_valthalak.cpp), registers the encounter (dungeon encounter 3070) and
// holds the questline's summon (quest 8995 and the brazier spell focus 181050), like Gyth's summon-only row. The plan
// keeps the boss row: a Forever remap must not drop an encounter the core supports just because its placement is
// scripted.
func TestUpperBlackrockSpireKeepsValthalak(t *testing.T) {
	p, err := Load(filepath.Join(plansDir, "upper_blackrock_spire.json"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range p.Legs {
		if l.Boss != nil && l.Boss.Entry == 16042 {
			found = true
		}
	}
	if !found {
		t.Errorf("upper_blackrock_spire: no boss row for Lord Valthalak (16042): the core registers his encounter and the plan must keep it")
	}
	if word, _, _ := strings.Cut(p.ForeverStatus, " "); word != ForeverRefused {
		t.Errorf("upper_blackrock_spire: forever_status %q, want %s: no leg is remapped", p.ForeverStatus, ForeverRefused)
	}
}

// TestScarletWingsDroppedTheirTurtleBosses pins the owner decision of the 2026-12-02 import round: Brother Wystan
// (61983, Scarlet Library) and Armory Quartermaster Daghelm (61982, Scarlet Armory) are Turtle additions ForeverCore
// does not spawn, and the shared plans no longer carry them, so a Forever run can clear both wings. A Turtle draft run
// of these wings therefore no longer represents those two encounters; the plans stay draft and neither stack has
// live-checked them, and the manual's shared-plan note records the decision.
func TestScarletWingsDroppedTheirTurtleBosses(t *testing.T) {
	for _, tc := range []struct {
		plan  string
		entry uint32
	}{
		{"scarlet_library", 61983},
		{"scarlet_armory", 61982},
	} {
		p, err := Load(filepath.Join(plansDir, tc.plan+".json"))
		if err != nil {
			t.Errorf("%s: %v", tc.plan, err)
			continue
		}
		for _, l := range p.Legs {
			if l.Boss != nil && l.Boss.Entry == tc.entry {
				t.Errorf("%s: boss %d (Turtle-only) is still in the plan; the 2026-12-02 round dropped it", tc.plan, tc.entry)
			}
			for _, g := range l.PullGroups {
				for _, e := range g.Entries {
					if e == tc.entry {
						t.Errorf("%s: entry %d (Turtle-only boss) is still a pull member", tc.plan, tc.entry)
					}
				}
			}
		}
	}
}

// TestScarletCathedralKeepsMograineHold: Scarlet Cathedral's Forever export now carries the Mograine hold as a hold
// row (the event: instance data 1 at 4, Whitemane 3977 summoned when it ends), and the plan keeps it for the Turtle
// stack. The 2026-12-02 Karrz import round must not delete it to make the plan export.
func TestScarletCathedralKeepsMograineHold(t *testing.T) {
	p, err := Load(filepath.Join(plansDir, "scarlet_cathedral.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Legs) < 2 || p.Legs[1].Boss == nil {
		t.Fatalf("scarlet_cathedral: leg 1 has no boss, so the Mograine hold is gone")
	}
	h := p.Legs[1].Boss.Hold
	if h == nil {
		t.Fatalf("scarlet_cathedral: legs[1].boss.hold is the Mograine/Whitemane event and must stay in the plan")
	}
	if h.Data != 1 || h.Value == nil || *h.Value != 4 {
		t.Errorf("scarlet_cathedral: the hold reads instance data %d at %v, want 1 at 4", h.Data, h.Value)
	}
	whitemane := false
	for _, e := range h.Entries {
		if e == 3977 {
			whitemane = true
		}
	}
	if !whitemane {
		t.Errorf("scarlet_cathedral: the hold's entries %v name no Whitemane (3977)", h.Entries)
	}
	if word, _, _ := strings.Cut(p.ForeverStatus, " "); word != ForeverExported {
		t.Errorf("scarlet_cathedral: forever_status %q, want %s", p.ForeverStatus, ForeverExported)
	}
}

// TestBatchPlansKeepTheirContent pins the Turtle content of the twenty plans the #223 batches checked: batch 2's five
// (razorfen_kraul, the four Scarlet Monastery wings), batch 3's five (razorfen_downs, uldaman, sunken_temple,
// zulfarrak, maraudon_purple) and batch 4's ten (maraudon_orange, lower_blackrock_spire, blackrock_depths,
// scholomance, the three Dire Maul wings, both Stratholme plans and wailing_caverns-extra). A Forever check may add
// forever_status or a note, but no leg, step, unit or point may change: the counts catch a deleted move, door or wait
// step, and the hash catches a spawn moved with the counts unchanged (notes, status and forever_status are left out, so
// text a Forever check writes does not fail it).
func TestBatchPlansKeepTheirContent(t *testing.T) {
	tests := []struct {
		plan         string
		legs, steps  int
		pulls, units int
		hash         string
	}{
		// Karrz import batch 2 (2026-12-05), under the owner-accepted shared-plan exception above: Razorfen Kraul
		// dropped its 15 Turtle units, five rotthorn crypt groups and Turtle boss (122 pulls / 194 units -> 115 /
		// 179), and Scarlet Graveyard dropped its Duke Dreadmoore crypt and Scorn leg (5 legs / 49 pulls / 140 units
		// -> 3 / 38 / 96, with four crypt rows re-anchored and four approach points added).
		{"razorfen_kraul", 9, 0, 115, 179,
			"f23995f6f793d5f87a80478fb40597475e658e7e1055c3bcc1b3b501992c19dc"},
		{"scarlet_graveyard", 3, 0, 38, 96,
			"46e2dc2e417e713f22b1cc83e9f7f41855e1cc0842667eea575b4672df075067"},
		{"scarlet_library", 3, 0, 40, 76,
			"9c74dffd571dbe8154f265a697fe9e30572809f1c6038f0c92d14bc4f3219a0c"},
		{"scarlet_armory", 2, 0, 35, 67,
			"ef736483ecdf6b04220c974a259891aa39cdb3767d01eb496237099f6d0d2f9e"},
		{"scarlet_cathedral", 2, 0, 53, 95,
			"e05a8674b2aaa1e4284dfc5081c72efa5899c7e187042aa213c0960847e524e5"},
		{"razorfen_downs", 3, 0, 59, 203,
			"75a429bc09279b7f59fd910647a2b272c9bd6068f65ef4cda66a99efcbdeaf4f"},
		{"uldaman", 14, 10, 65, 209,
			"230fefadf7b03ce62d8064caf75895df7184c62529c6b98974d382955dee2388"},
		{"sunken_temple", 6, 7, 92, 315,
			"099bbcb3a971007a520b7218fd7f76a7689122de39a7cb5e7c457944254eab2d"},
		{"zulfarrak", 20, 46, 67, 178,
			"636cfd123748fc35c1b7c8ac7705c380121780ee642b7807af1a1c29c027329d"},
		{"maraudon_purple", 6, 0, 141, 392,
			"83e50abe58b76d89c66becb65efb41be9fb62e2cf4fd2873972f43761fc30dd9"},
		{"maraudon_orange", 6, 0, 120, 344,
			"84f6643e0ee16e8c1dd5ad238ccaf53de4c475d9a7c397eb5641c44476ddc37d"},
		{"lower_blackrock_spire", 7, 0, 113, 356,
			"c139d970e11e4a8dcc39bf2438307213d6e3f5b0a63191ec5649a224a665e670"},
		{"blackrock_depths", 10, 0, 257, 938,
			"8c0d95efc285f736f0aa7b03dd0d2467be468644ca00d9e71c9c44b7c30b1f29"},
		{"scholomance", 10, 0, 165, 454,
			"a2aaecfae5eea4ada003da9270edc5a81adb06f1a5f64d9f7e8bc3afa7780bb9"},
		{"dire_maul_east", 4, 0, 89, 272,
			"93abfb7d3867223e4785a81313719617e3f2c22485c78607b522c437441996a3"},
		{"dire_maul_north", 5, 0, 71, 232,
			"a32a2d316ca93f187a53a4328c29bc851b020959254e9f3a2ca3d3ed20c370b4"},
		{"dire_maul_west", 6, 0, 93, 256,
			"fadee28a875aa1755bc8c0c5f7f95bfa72b22256b5f511d21cda0bb69b587b74"},
		{"stratholme_live", 3, 0, 51, 231,
			"1c1d874cba85875b64cc74fbec47ca6303415fb0c44bfdc0beb9fa728363111e"},
		{"stratholme_undead", 6, 0, 83, 286,
			"6b21f869f6494ddd306614c78e24716e50fdc716d0870fc4c3ba2774811536dc"},
		{"wailing_caverns-extra", 12, 17, 4, 22,
			"9147159aee2ea17bdd53381c4a4a2bfb2683299b097c78977d72a3b19e3c067a"},
	}
	for _, tc := range tests {
		path := filepath.Join(plansDir, tc.plan+".json")
		p, err := Load(path)
		if err != nil {
			t.Errorf("%s: %v", tc.plan, err)
			continue
		}
		steps := 0
		for _, l := range p.Legs {
			steps += len(l.Steps) + len(l.AfterBoss)
		}
		pulls, units := 0, 0
		for _, l := range p.Legs {
			pulls += len(l.PullGroups)
			for _, g := range l.PullGroups {
				units += len(g.Entries)
				if g.Hold != nil {
					units += len(g.Hold.Entries)
				}
			}
			if b := l.Boss; b != nil {
				units += 1 + len(b.First)
				if b.Hold != nil {
					units += len(b.Hold.Entries)
				}
			}
		}
		if len(p.Legs) != tc.legs || steps != tc.steps || pulls != tc.pulls || units != tc.units {
			t.Errorf("%s: %d legs, %d steps, %d pulls, %d units; want %d, %d, %d, %d: the plan is shared with the Turtle stack, so its content must not change for a Forever check",
				tc.plan, len(p.Legs), steps, pulls, units, tc.legs, tc.steps, tc.pulls, tc.units)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: %v", tc.plan, err)
			continue
		}
		got, err := sharedContentHash(raw)
		if err != nil {
			t.Errorf("%s: %v", tc.plan, err)
			continue
		}
		if got != tc.hash {
			t.Errorf("%s: Turtle content hash %s; want %s: a spawn, a step or a point moved", tc.plan, got, tc.hash)
		}
	}
}

// sharedContentHash hashes a plan file after the text a Forever check writes is removed: the per-server forever_status,
// the status line and the notes (at every level). Everything else - legs, steps, pulls, units, points, holds - stays in.
func sharedContentHash(raw []byte) (string, error) {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", err
	}
	stripServerText(doc)
	out, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(out)
	return hex.EncodeToString(sum[:]), nil
}

func stripServerText(v any) {
	switch x := v.(type) {
	case map[string]any:
		delete(x, "notes")
		delete(x, "status")
		delete(x, "forever_status")
		for _, c := range x {
			stripServerText(c)
		}
	case []any:
		for _, c := range x {
			stripServerText(c)
		}
	}
}

// TestForeverStatusRejectsUnknownWord: the first word is a closed set, so a plan cannot say where it stands in words
// no reader knows.
func TestForeverStatusRejectsUnknownWord(t *testing.T) {
	bad := `{"version":1,"name":"t","forever_status":"shipped (2026-11-20)","map":1,"entrance":{"x":0,"y":0,"z":0},"legs":[{"to":{"x":0,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":0,"y":0,"z":0}]}]}]}`
	_, err := Parse("bad.json", []byte(bad))
	if err == nil || !strings.Contains(err.Error(), "forever_status") {
		t.Fatalf("%v", err)
	}
	for _, s := range []string{
		ForeverNA + " (Turtle custom content)", ForeverTodo, ForeverExported + " (2026-11-20)", ForeverRefused + " (the gossip step has no row)", ForeverLiveChecked + " (one pull)",
	} {
		doc := `{"version":1,"name":"t","forever_status":"` + s + `","map":1,"entrance":{"x":0,"y":0,"z":0},"legs":[{"to":{"x":0,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":0,"y":0,"z":0}]}]}]}`
		if _, err := Parse("t.json", []byte(doc)); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
}

// TestMarshalKeepsForeverStatus: the key is written back where the file keeps it, so a regenerated file does not lose it.
func TestMarshalKeepsForeverStatus(t *testing.T) {
	const doc = `{"version":1,"name":"t","status":"mapped (not live-checked)","forever_status":"exported (2026-11-20)","map":1,"entrance":{"x":0,"y":0,"z":0},"legs":[{"to":{"x":0,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":0,"y":0,"z":0}]}]}]}`
	p, err := Parse("t.json", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	out, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"forever_status": "exported (2026-11-20)"`) {
		t.Fatalf("Marshal dropped the key:\n%s", out)
	}
	q, err := Parse("t.json", out)
	if err != nil {
		t.Fatal(err)
	}
	if q.ForeverStatus != p.ForeverStatus {
		t.Errorf("%q, want %q", q.ForeverStatus, p.ForeverStatus)
	}
}

// TestZulGurubForeverStatusChecked pins Zul'Gurub's Forever offline-check status and its shared Turtle content counts
// (9 legs, 148 pull groups, 8 bosses, and every leg-0 pull group's base entries).
func TestZulGurubForeverStatusChecked(t *testing.T) {
	p, err := Load(filepath.Join(plansDir, "zul_gurub.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.ForeverStatus, ForeverTodo+" (") || !strings.Contains(p.ForeverStatus, "offline-checked") {
		t.Fatalf("zul_gurub forever_status = %q; want %q", p.ForeverStatus, "todo (...offline-checked...)")
	}
	pulls, bosses := 0, 0
	for _, l := range p.Legs {
		pulls += len(l.PullGroups)
		if l.Boss != nil {
			bosses++
		}
	}
	if len(p.Legs) != 9 || pulls != 148 || bosses != 8 {
		t.Fatalf("zul_gurub: %d legs, %d pull groups, %d bosses; want 9, 148, 8", len(p.Legs), pulls, bosses)
	}
	wantLeg0 := [][]uint32{
		{11372, 11372},
		{11350, 11350},
		{11371},
		{11372},
		{11371, 11371, 11371, 11372},
		{11351, 11351, 11831},
		{11368, 14750, 11368, 11368},
		{11368, 11368, 14750, 11368, 11368},
		{11352},
		{11351, 11351, 11831},
		{11368, 14750},
		{11368, 14750},
		{11368, 11368, 14750, 14750, 11368},
		{11351, 11351, 11831},
		{14750, 11368, 11368, 11368, 11368, 11368},
		{11831, 11831, 11351, 11368, 11368, 11368, 11368, 11368, 14750, 14750},
	}
	if len(p.Legs[0].PullGroups) != len(wantLeg0) {
		t.Fatalf("leg 0 has %d pull groups; want %d", len(p.Legs[0].PullGroups), len(wantLeg0))
	}
	for i, g := range p.Legs[0].PullGroups {
		if len(g.Entries) != len(wantLeg0[i]) {
			t.Errorf("leg 0 pull group %d entries = %v; want %v", i, g.Entries, wantLeg0[i])
			continue
		}
		for j, e := range wantLeg0[i] {
			if g.Entries[j] != e {
				t.Errorf("leg 0 pull group %d entries = %v; want %v", i, g.Entries, wantLeg0[i])
				break
			}
		}
	}
}

// TestBlackwingLairWhelpBreakdownSums: Blackwing Lair's Forever check accounts for every pack unit row. The core loads
// any Corrupted Whelp spawn as one of 14022-14025 at random, so the check counts the four entries as one family; the
// status text splits the whelp rows into exact-entry matches, family matches and misses, and the other pack rows into
// matches and misses. Each part must add up to its group and the groups to the plan's own pack unit rows (counted
// here), so a reader can see where all 273 rows went and a count that drifts from the plan fails.
func TestBlackwingLairWhelpBreakdownSums(t *testing.T) {
	p, err := Load(filepath.Join(plansDir, "blackwing_lair.json"))
	if err != nil {
		t.Fatal(err)
	}
	whelps := map[uint32]bool{14022: true, 14023: true, 14024: true, 14025: true}
	rows, whelpRows := 0, 0
	for _, l := range p.Legs {
		for _, g := range l.PullGroups {
			for _, e := range g.Entries {
				rows++
				if whelps[e] {
					whelpRows++
				}
			}
		}
	}
	// the status text's own breakdown sentence
	re := regexp.MustCompile(`the (\d+) Corrupted Whelp rows are (\d+) matched by exact entry, (\d+) matched as the randomized family and (\d+) missing, and its (\d+) other pack rows are (\d+) matched and (\d+) missing, so (\d+) of the (\d+) pack unit rows match`)
	m := re.FindStringSubmatch(p.ForeverStatus)
	if m == nil {
		t.Fatalf("forever_status does not state the whelp breakdown and its total: %q", p.ForeverStatus)
	}
	n := make([]int, len(m))
	for i := 1; i < len(m); i++ {
		if n[i], err = strconv.Atoi(m[i]); err != nil {
			t.Fatalf("breakdown number %q: %v", m[i], err)
		}
	}
	gWhelp, exact, family, whelpMiss := n[1], n[2], n[3], n[4]
	gOther, otherMatch, otherMiss, matched, total := n[5], n[6], n[7], n[8], n[9]
	if gWhelp != whelpRows {
		t.Errorf("breakdown names %d Corrupted Whelp rows; the plan has %d of 14022-14025", gWhelp, whelpRows)
	}
	if gWhelp+gOther != total || total != rows {
		t.Errorf("breakdown groups %d + %d name %d rows; the plan has %d pack unit rows", gWhelp, gOther, total, rows)
	}
	if exact+family+whelpMiss != gWhelp {
		t.Errorf("whelp rows: %d exact + %d family + %d missing = %d; want %d", exact, family, whelpMiss, exact+family+whelpMiss, gWhelp)
	}
	if otherMatch+otherMiss != gOther {
		t.Errorf("other rows: %d matched + %d missing = %d; want %d", otherMatch, otherMiss, otherMatch+otherMiss, gOther)
	}
	if matched != exact+family+otherMatch || matched+whelpMiss+otherMiss != total {
		t.Errorf("%d of %d rows match; the parts give %d matched and %d missing", matched, total, exact+family+otherMatch, whelpMiss+otherMiss)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
