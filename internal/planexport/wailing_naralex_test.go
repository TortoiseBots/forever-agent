package planexport

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
)

// TestWailingCavernsExportNeedsNoGMFlagAndNoCut: the mapped route (13 legs to Verdan: zandara and vangros dropped for the
// second server) has no gm_cross and no step the run leader cannot
// do, so the export needs neither --gm-cross-direct nor a cut. Without a navmesh it is 155 steps (169 rows with the plan row and the
// 13 legs); with --mmaps and --approach-hops the step count grows with the cut hops. The Naralex event lives in
// dungeons/wailing_caverns-extra.json.
func TestWailingCavernsExportNeedsNoGMFlagAndNoCut(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Build(p, Options{Source: "test", DropCompanionsLoot: true})
	if err != nil {
		t.Fatalf("the export without --gm-cross-direct: %v", err)
	}
	if res.Cut != "" {
		t.Fatalf("the export is cut: %s", res.Cut)
	}
	for _, w := range res.Warnings {
		if strings.Contains(w, "gm_cross") {
			t.Errorf("a gm_cross warning: %s", w)
		}
	}
	if n := len(res.Rows.Legs); n != 13 || res.Rows.Legs[n-1].Name != "verdan" {
		t.Fatalf("%d legs, want 13 with verdan last (zandara and vangros dropped)", n)
	}
	if len(res.Rows.Steps) != 155 || res.Rows.Count() != 169 {
		t.Fatalf("%d steps and %d rows, want 155 and 169 (no navmesh: the mapped route only)", len(res.Rows.Steps), res.Rows.Count())
	}
}

// TestWailingCavernsExtraEscortHoldNeedsItsGossip: the module reads an escort hold's NPC through the gossip row before it
// (EventGossipStartStep); a plan whose escort hold has no gossip before it would load and then sit in the hold until its timeout.
// The export refuses that row sequence.
func TestWailingCavernsExtraEscortHoldNeedsItsGossip(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/wailing_caverns-extra.json")
	if err != nil {
		t.Fatal(err)
	}
	var steps []dungeon.Step
	for _, st := range p.Legs[0].Steps {
		if st.Gossip == nil {
			steps = append(steps, st)
		}
	}
	if len(steps) != 1 || len(p.Legs[0].Steps) != 2 {
		t.Fatalf("leg 0 has %d steps; want the presence hold and the gossip", len(p.Legs[0].Steps))
	}
	p.Legs[0].Steps = steps // the gate hold stays, the gossip goes
	_, err = BuildForever(p, Options{Source: "test"})
	if err == nil || !strings.Contains(err.Error(), "escort-npc hold needs the gossip row") {
		t.Fatalf("%v, want the escort hold refused for its missing gossip", err)
	}
}

// TestWailingCavernsExtraPlanExportsTheEvent: the Naralex event needs the module's hold and gossip rows, which this format carries
// since #314: the Disciple's gate is a hold on instance data 4 reading SPECIAL (4, the state the instance sets once the four
// Fanglords die), the gossip is a gossip row (the module counts the menu from 1: the plan's option 0 is its param 1), each wave
// is a units hold with the escort flag (65536: the run reads the Disciple around the lead bot and stops the event if he is dead or
// gone), and Mutanus is a boss row at his summon point with no unit row (no_spawn). The event's unit waits are the agent driver's
// own: each carries the reason the run leader needs no row for it and is left out with a note.
func TestWailingCavernsExtraPlanExportsTheEvent(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/wailing_caverns-extra.json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := BuildForever(p, Options{Source: "test"})
	if err != nil {
		t.Fatalf("refused %v: %v", rep.Refused, err)
	}
	if len(rep.Refused) != 0 {
		t.Fatalf("the event exports with no refused field: %v", rep.Refused)
	}
	if len(rep.Rows.Legs) != 12 || len(rep.Rows.Legs[0].Name) == 0 {
		t.Fatalf("%d legs, want the event's 12", len(rep.Rows.Legs))
	}
	if len(rep.Bosses) != 1 || rep.Bosses[0].Entry != 3654 || rep.Bosses[0].Map != 43 {
		t.Fatalf("boss rows %+v, want Mutanus 3654 on map 43", rep.Bosses)
	}
	// No unit rows: the event's packs are summoned (no spawn row), and the boss says so in no_spawn.
	if len(rep.Units) != 0 {
		t.Fatalf("%d unit rows, want none: every wave is summoned and Mutanus has no_spawn", len(rep.Units))
	}
	gate, gossip, boss, clear := -1, -1, -1, -1
	escort := map[uint32]StepRow{}
	for i, s := range rep.Rows.Steps {
		switch {
		case s.Kind == KindHold && s.Flags&FlagDoneData != 0:
			if gate >= 0 {
				t.Fatalf("a second instance-data hold at %d/%d", s.Leg, s.Seq)
			}
			gate = i
			if s.Entry != 4 || s.Param != 4 || s.Flags != FlagDoneData {
				t.Errorf("the gate hold %+v, want instance data 4 = 4 with flag %d", s, FlagDoneData)
			}
		case s.Kind == KindGossip:
			gossip = i
			if s.Entry != 3678 || s.Param != 1 {
				t.Errorf("the gossip row %+v, want the Disciple 3678 with the module's option 1", s)
			}
		case s.Kind == KindHold && s.Flags&FlagEscortNpc != 0:
			if len(s.Entries) == 0 {
				t.Errorf("escort hold %d/%d carries no entries", s.Leg, s.Seq)
			}
			for _, e := range s.Entries {
				escort[e] = s
			}
		case s.Kind == KindBoss:
			boss = i
			if s.Entry != 3654 || s.TimeoutS != 300 {
				t.Errorf("the boss row %+v, want Mutanus 3654 with wait_s 300", s)
			}
		case s.Kind == KindWaitClear:
			clear = i
		case s.Kind == KindPull:
			t.Errorf("step %d/%d is a pull row: the waves are units holds, not pulls", s.Leg, s.Seq)
		}
	}
	if gate < 0 || gossip < 0 || boss < 0 || clear < 0 {
		t.Fatalf("gate %d, gossip %d, boss %d, wait_clear %d: all four rows are needed", gate, gossip, boss, clear)
	}
	if gate >= gossip {
		t.Errorf("the gate hold (row %d) comes after the gossip row (%d): the gossip needs the four Fanglords dead", gate, gossip)
	}
	if boss <= gossip {
		t.Errorf("the boss row (row %d) comes before the gossip (%d)", boss, gossip)
	}
	for _, e := range []uint32{3636, 5755, 5762, 5763} {
		s, ok := escort[e]
		if !ok {
			t.Errorf("no escort hold lists the wave entry %d", e)
			continue
		}
		want := 240
		if e == 5762 || e == 5763 {
			want = 300
		}
		if s.TimeoutS != want || s.Radius != 40 {
			t.Errorf("escort hold of %d: %+v, want timeout %d and radius 40", e, s, want)
		}
	}
	dropped := 0
	for _, d := range rep.Dropped {
		if strings.Contains(d.Field, ".wait_for") && strings.Contains(d.Why, "needs no row for it") {
			dropped++
		}
	}
	if dropped != 14 {
		t.Errorf("%d unit waits left out with the reason, want 14", dropped)
	}
	// The rows read back from the migration.
	back, err := ParseForever(WriteForeverSQL([]ForeverReport{rep}))
	if err != nil {
		t.Fatal(err)
	}
	if err := EqualForever([]ForeverReport{rep}, back); err != nil {
		t.Fatalf("the export does not read back: %v", err)
	}
}

// TestNaralexReturnHopRows: the hop pair of the event's first leg (the ramp lip, then the foot) is written as the same row kinds as the
// Serpentis hop of the base plan: an exact move (flags FlagExact) at the lip, the move_hop_exact at the foot, then the walk to the leg's
// target. The leg is cut to its via points and target (the unit wait after them is what the run leader lacks), and needs no
// --gm-cross-direct.
func TestNaralexReturnHopRows(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/wailing_caverns-extra.json")
	if err != nil {
		t.Fatal(err)
	}
	leg := p.Legs[0]
	if leg.Name != "return_gossip" {
		t.Fatalf("leg 0 is %s", leg.Name)
	}
	leg.Steps = nil
	q := *p
	q.Legs = []dungeon.Leg{leg}
	res, err := Build(&q, Options{Source: "test", DropCompanionsLoot: true})
	if err != nil {
		t.Fatalf("the hop pair and the walk to the stand: %v", err)
	}
	for _, w := range res.Warnings {
		if strings.Contains(w, "gm_cross") {
			t.Errorf("a gm_cross warning: %s", w)
		}
	}
	s := res.Rows.Steps
	if len(s) != 3 {
		t.Fatalf("%d steps, want the exact move, the hop and the move to the stand: %+v", len(s), s)
	}
	if s[0].Kind != KindMove || s[0].Flags != FlagExact || s[0].X != -287.5 || s[0].Y != 5 || s[0].Z != -63.6 {
		t.Errorf("step 0 %+v, want an exact move to the lip -287.5 5 -63.6", s[0])
	}
	if s[1].Kind != KindMoveHopExact || s[1].Flags != 0 || s[1].X != -293.3 || s[1].Y != 0.5 || s[1].Z != -58 {
		t.Errorf("step 1 %+v, want the move_hop_exact to the foot -293.3 0.5 -58", s[1])
	}
	if s[2].Kind != KindMove || s[2].Flags != 0 || s[2].X != -134 || s[2].Y != 128.5 {
		t.Errorf("step 2 %+v, want the plain move to the gossip's stand -134 128.5", s[2])
	}
}

// wcForeverSpawn is one creature spawn row of the ForeverCore map export.
type wcForeverSpawn struct {
	entry uint32
	pos   dungeon.Point
}

// wcForeverSpawns reads the creature spawns of the ForeverCore export in dir.
func wcForeverSpawns(t *testing.T, dir string) []wcForeverSpawn {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "creatures.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.Comma, r.LazyQuotes = '\t', true
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := map[string]int{}
	for i, h := range recs[0] {
		col[h] = i
	}
	var out []wcForeverSpawn
	for _, rec := range recs[1:] {
		e, _ := strconv.ParseUint(rec[col["entry"]], 10, 32)
		x, _ := strconv.ParseFloat(rec[col["x"]], 32)
		y, _ := strconv.ParseFloat(rec[col["y"]], 32)
		z, _ := strconv.ParseFloat(rec[col["z"]], 32)
		out = append(out, wcForeverSpawn{uint32(e), dungeon.Point{X: float32(x), Y: float32(y), Z: float32(z)}})
	}
	return out
}

// TestNaralexWaveHoldsStaticUnitsArePulledByTheBasePlan: an escort hold ends when every unit of its entries within its radius is dead
// after one was seen awake, so a static spawn of a wave entry could be fought and killed before the scripted wave arrives. The base
// plan takes those statics on its route, and this test pins that: every static spawn of a hold's entries inside the hold's radius
// lies within a pull row of the base export (the row's point is the group's gather point, its radius the group's). It does not
// claim they are still dead when the separate event segment runs: a respawn before it is the module gap
// docs/forever/ESCORT-HOLD-SUMMONS.md names. The spawns are the ForeverCore map export's (the run's own data), not another
// server's. The first hold's three static Ravagers are pinned to their rows: anacondra_a's pull groups 2 and 3 (one-based, as
// `pull group N` names them), two in group 2 and one in group 3.
func TestNaralexWaveHoldsStaticUnitsArePulledByTheBasePlan(t *testing.T) {
	extra, err := dungeon.Load("../../dungeons/wailing_caverns-extra.json")
	if err != nil {
		t.Fatal(err)
	}
	base, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	spawns := wcForeverSpawns(t, "../../tools/dungeongen/testdata/map43-forever")
	// The base export, not the plan: the rows the run leader checks its pull against.
	res, err := Build(base, Options{Source: "test", DropCompanionsLoot: true})
	if err != nil {
		t.Fatalf("the base export: %v", err)
	}
	if res.Cut != "" {
		t.Fatalf("the base export is cut: %s", res.Cut)
	}
	type pullRow struct {
		leg     string
		group   int // one-based
		center  dungeon.Point
		radius  float64
		entries []uint32
	}
	var pulls []pullRow
	for i, o := range res.Origins {
		s := res.Rows.Steps[i]
		if o.Part != "pull" || s.Kind != KindPull {
			continue
		}
		if o.Leg < 0 || o.Leg >= len(base.Legs) {
			t.Fatalf("pull row %d/%d names plan leg %d", s.Leg, s.Seq, o.Leg)
		}
		pulls = append(pulls, pullRow{leg: base.Legs[o.Leg].Name, group: o.Group + 1,
			center: dungeon.Point{X: s.X, Y: s.Y, Z: s.Z}, radius: float64(s.Radius), entries: s.Entries})
	}
	covers := func(sp wcForeverSpawn, h *dungeon.Hold) []pullRow {
		var out []pullRow
		for _, pr := range pulls {
			if slices.Contains(pr.entries, sp.entry) && dist3(sp.pos, pr.center) <= pr.radius {
				out = append(out, pr)
			}
		}
		return out
	}
	type groupKey struct {
		leg   string
		group int
	}
	holds := 0
	for _, l := range extra.Legs {
		for _, g := range l.PullGroups {
			if g.Hold == nil || !g.Hold.EscortNPC {
				continue
			}
			holds++
			inside := 0
			firstCover := map[groupKey]int{}
			for _, sp := range spawns {
				if !slices.Contains(g.Entries, sp.entry) || dist3(sp.pos, g.Hold.Spot) > float64(g.Hold.Radius) {
					continue
				}
				inside++
				cs := covers(sp, g.Hold)
				if len(cs) == 0 {
					t.Errorf("%s: static %d at %v is %.1f yd from the hold's spot and no exported base pull row takes it: the party could kill it before the wave spawns and end the hold early", l.Name, sp.entry, sp.pos, dist3(sp.pos, g.Hold.Spot))
				}
				if l.Name == "ravager_pack" {
					for _, c := range cs {
						firstCover[groupKey{c.leg, c.group}]++
					}
				}
			}
			if l.Name != "ravager_pack" {
				continue
			}
			if inside != 3 {
				t.Errorf("%s: %d static spawns of the hold's entries inside its %.0f-yd radius, want 3 (the three road Ravagers)", l.Name, inside, g.Hold.Radius)
			}
			want := map[groupKey]int{{"anacondra_a", 2}: 2, {"anacondra_a", 3}: 1}
			if len(firstCover) != len(want) {
				t.Errorf("%s: the statics are covered by %v, want two in anacondra_a pull group 2 and one in group 3", l.Name, firstCover)
				continue
			}
			for k, n := range want {
				if firstCover[k] != n {
					t.Errorf("%s: %d of the statics in %s pull group %d, want %d", l.Name, firstCover[k], k.leg, k.group, n)
				}
			}
		}
	}
	if holds != 4 {
		t.Fatalf("%d escort holds, want 4", holds)
	}
}
