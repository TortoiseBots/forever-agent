package planexport

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/worldspawn"
)

func loadRFC(t *testing.T) *dungeon.Plan {
	t.Helper()
	p, err := dungeon.Load("../../dungeons/ragefire_chasm.json")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func buildRFC(t *testing.T) ForeverReport {
	t.Helper()
	rep, err := BuildForever(loadRFC(t), Options{Source: "forever-agent dungeons/ragefire_chasm.json"})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// The golden file is the RFC export as the tool writes it. Its first 30 rows were read line by line against the plan.
func TestForeverRagefireGolden(t *testing.T) {
	rep := buildRFC(t)
	got := WriteForeverSQL([]ForeverReport{rep})
	want, err := os.ReadFile("testdata/forever/ragefire_chasm.sql")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		_, a := firstLineDiff(string(want), string(got))
		t.Fatalf("the export differs from the golden file at line %d:\n  golden: %q\n  export: %q", a.line, a.want, a.got)
	}
	if n := len(rep.Rows.Legs); n != 9 {
		t.Fatalf("%d legs, want 9", n)
	}
	if n := len(rep.Rows.Steps); n != 73 {
		t.Fatalf("%d steps, want 73", n)
	}
	if n := len(rep.Units); n != 103 {
		t.Fatalf("%d unit rows, want 103 (93 pack + 4 boss + 6 patrol)", n)
	}
	if n := len(rep.Bosses); n != 4 {
		t.Fatalf("%d boss rows, want 4", n)
	}
	if len(rep.Refused) != 0 {
		t.Fatalf("the first dungeon must export, refused %v", rep.Refused)
	}
}

type diffLine struct {
	line      int
	want, got string
}

func firstLineDiff(want, got string) (int, diffLine) {
	wl, gl := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(wl) || i < len(gl); i++ {
		w, g := "", ""
		if i < len(wl) {
			w = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		if w != g {
			return i + 1, diffLine{line: i + 1, want: w, got: g}
		}
	}
	return 0, diffLine{}
}

func TestForeverDeterministic(t *testing.T) {
	a := WriteForeverSQL([]ForeverReport{buildRFC(t)})
	for i := 0; i < 3; i++ {
		if b := WriteForeverSQL([]ForeverReport{buildRFC(t)}); a != b {
			t.Fatalf("export %d differs from the first", i)
		}
	}
}

func TestForeverUnitRowsFromThePlan(t *testing.T) {
	p := loadRFC(t)
	rep := buildRFC(t)
	var want []UnitRow
	perRole := map[string]int{}
	for li, l := range p.Legs {
		rowLeg, ok := rep.Rows.LegNumber(p, li)
		if !ok {
			continue
		}
		var steps []StepRow
		for _, s := range rep.Rows.Steps {
			if s.Leg == rowLeg {
				steps = append(steps, s)
			}
		}
		pi := 0
		for _, s := range steps {
			switch s.Kind {
			case KindPull:
				if pi >= len(l.PullGroups) {
					t.Fatalf("leg %d: more pull rows than plan groups", li)
				}
				g := l.PullGroups[pi]
				pi++
				n := max(len(g.Entries), len(g.Positions))
				for k := 0; k < n; k++ {
					e := g.Entries[min(k, len(g.Entries)-1)]
					at := g.Positions[min(k, len(g.Positions)-1)]
					want = append(want, UnitRow{Plan: rep.Rows.Plan.Plan, Leg: rowLeg, Seq: s.Seq, Idx: k, Entry: e, X: at.X, Y: at.Y, Z: at.Z, Role: UnitPack})
					perRole[UnitPack]++
				}
				if g.Patrol != nil {
					for j, e := range g.Patrol.Entries {
						at := g.Patrol.Path[0]
						want = append(want, UnitRow{Plan: rep.Rows.Plan.Plan, Leg: rowLeg, Seq: s.Seq, Idx: n + j, Entry: e, X: at.X, Y: at.Y, Z: at.Z, Role: UnitPatrol})
						perRole[UnitPatrol]++
					}
				}
			case KindBoss:
				b := l.Boss
				want = append(want, UnitRow{Plan: rep.Rows.Plan.Plan, Leg: rowLeg, Seq: s.Seq, Idx: 0, Entry: b.Entry, X: b.Position.X, Y: b.Position.Y, Z: b.Position.Z, Role: UnitBoss})
				perRole[UnitBoss]++
				for j, e := range b.First {
					want = append(want, UnitRow{Plan: rep.Rows.Plan.Plan, Leg: rowLeg, Seq: s.Seq, Idx: 1 + j, Entry: e, X: b.Position.X, Y: b.Position.Y, Z: b.Position.Z, Role: UnitFirst})
					perRole[UnitFirst]++
				}
			}
		}
	}
	if len(rep.Units) != len(want) {
		t.Fatalf("%d unit rows, the plan gives %d", len(rep.Units), len(want))
	}
	for i := range want {
		if rep.Units[i] != want[i] {
			t.Fatalf("unit row %d: %+v, the plan gives %+v", i, rep.Units[i], want[i])
		}
	}
	if perRole[UnitPack] != 93 || perRole[UnitBoss] != 4 || perRole[UnitPatrol] != 6 || perRole[UnitFirst] != 0 {
		t.Fatalf("roles %v", perRole)
	}
}

// A boss.first add stands at the boss's point with its own role, and a patrol unit stands at the first path point, so the
// reader knows to search wider than for a pack member.
func TestForeverFirstAddAndPatrolRoles(t *testing.T) {
	p := &dungeon.Plan{
		Version: 1, Name: "roles", Status: "live-checked", Map: 1,
		Entrance: dungeon.Point{},
		Legs: []dungeon.Leg{{
			Name: "a", To: dungeon.Point{X: 1},
			PullGroups: []dungeon.PullGroup{{
				Entries: []uint32{2}, Positions: []dungeon.Point{{X: 2}},
				Patrol: &dungeon.Patrol{Entries: []uint32{3}, Path: []dungeon.Point{{X: 3}, {X: 4}}},
			}},
			Boss: &dungeon.Boss{Entry: 4, Position: dungeon.Point{X: 5}, First: []uint32{6, 7}},
		}},
	}
	rep, err := BuildForever(p, Options{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	byEntry := map[uint32]UnitRow{}
	for _, u := range rep.Units {
		byEntry[u.Entry] = u
	}
	for _, c := range []struct {
		entry uint32
		role  string
		idx   int
		x     float32
	}{
		{2, UnitPack, 0, 2},
		{3, UnitPatrol, 1, 3}, // the first path point, not the second
		{4, UnitBoss, 0, 5},
		{6, UnitFirst, 1, 5}, // at the boss's point
		{7, UnitFirst, 2, 5},
	} {
		u, ok := byEntry[c.entry]
		if !ok {
			t.Fatalf("entry %d has no unit row: %+v", c.entry, rep.Units)
		}
		if u.Role != c.role || u.Idx != c.idx || u.X != c.x {
			t.Errorf("entry %d: role %q idx %d x %v, want %q %d %v", c.entry, u.Role, u.Idx, u.X, c.role, c.idx, c.x)
		}
	}
	found := false
	for _, w := range rep.Warnings {
		if strings.Contains(w, "role=first") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no first-add warning names the role: %v", rep.Warnings)
	}
}

// TestForeverNoSpawnLeavesTheBossRowOut: no_spawn says the boss has no creature spawn row (a script summons him), so his own
// unit row is left out; the boss row itself waits at his point for the summon.
func TestForeverNoSpawnLeavesTheBossRowOut(t *testing.T) {
	p := &dungeon.Plan{
		Version: 1, Name: "summoned", Status: "live-checked", Map: 1,
		Entrance: dungeon.Point{},
		Legs: []dungeon.Leg{{
			Name: "a", To: dungeon.Point{X: 1},
			Boss: &dungeon.Boss{Entry: 4, Position: dungeon.Point{X: 5}, NoSpawn: "the script summons him"},
		}},
	}
	rep, err := BuildForever(p, Options{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Units) != 0 {
		t.Fatalf("unit rows %+v, want none: the boss has no spawn row and no first adds", rep.Units)
	}
	if len(rep.Bosses) != 1 || rep.Bosses[0].Entry != 4 {
		t.Fatalf("boss rows %+v, want the boss row 4", rep.Bosses)
	}
}

// TestForeverNoSpawnWithFirstAddsIsRefused: the module's boss search reads every matched unit on the step and accepts a loaded
// non-own corpse without matching its entry, so a first add's corpse could mark the summoned boss dead and advance the run.
// Until the search matches the boss entry through its spawn data, the export refuses the combination.
func TestForeverNoSpawnWithFirstAddsIsRefused(t *testing.T) {
	p := &dungeon.Plan{
		Version: 1, Name: "summoned", Status: "live-checked", Map: 1,
		Entrance: dungeon.Point{},
		Legs: []dungeon.Leg{{
			Name: "a", To: dungeon.Point{X: 1},
			Boss: &dungeon.Boss{Entry: 4, Position: dungeon.Point{X: 5}, NoSpawn: "the script summons him", First: []uint32{6}},
		}},
	}
	_, err := BuildForever(p, Options{Source: "test"})
	if err == nil || !strings.Contains(err.Error(), "cannot be combined with first adds on the boss step") {
		t.Fatalf("err = %v, want the no_spawn + first-adds refusal", err)
	}
}

// TestBuildChecksNoSpawnBoss: the shared boss builder runs the same check the plan loader does, so a caller that constructs
// a plan and calls Build directly cannot emit a boss step with first adds on a summoned boss, or a blank reason.
func TestBuildChecksNoSpawnBoss(t *testing.T) {
	for _, c := range []struct {
		name    string
		noSpawn string
		first   []uint32
		want    string
	}{
		{"reason with first adds", "the script summons him", []uint32{6}, "cannot be combined with first adds on the boss step"},
		{"whitespace-only reason", "  ", nil, "required to be non-empty"},
	} {
		p := &dungeon.Plan{
			Version: 1, Name: "summoned", Status: "live-checked", Map: 1,
			Entrance: dungeon.Point{},
			Legs: []dungeon.Leg{{
				Name: "a", To: dungeon.Point{X: 1},
				Boss: &dungeon.Boss{Entry: 4, Position: dungeon.Point{X: 5}, NoSpawn: c.noSpawn, First: c.first},
			}},
		}
		if _, err := Build(p, Options{Source: "test"}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

// Each field the Forever format cannot carry is refused by its JSON path.
func TestForeverRefusals(t *testing.T) {
	base := func() *dungeon.Plan {
		return &dungeon.Plan{
			Version: 1, Name: "cave", Status: "live-checked", Map: 70,
			Entrance: dungeon.Point{X: 0, Y: 0, Z: 0},
			Legs: []dungeon.Leg{{
				Name: "a", To: dungeon.Point{X: 1, Y: 0, Z: 0},
				Boss: &dungeon.Boss{Entry: 1, Position: dungeon.Point{X: 5, Y: 0, Z: 0}},
			}},
		}
	}
	cases := []struct {
		name  string
		plan  func(*dungeon.Plan)
		field string
	}{
		{"unit wait", func(p *dungeon.Plan) {
			p.Legs[0].Steps = []dungeon.Step{{WaitFor: &dungeon.WaitFor{Unit: &dungeon.UnitWait{Entries: []uint32{9}, State: dungeon.UnitSeen}, TimeoutS: 30}}}
		}, "legs[0].steps[0].wait_for"},
		{"boss loot", func(p *dungeon.Plan) {
			p.Legs[0].Boss.LootItem = &dungeon.ItemRef{Entry: 2}
		}, "legs[0].boss.loot_item"},
		{"phase entries", func(p *dungeon.Plan) {
			p.Legs[0].Boss.PhaseEntries = []uint32{3}
		}, "legs[0].boss.phase_entries"},
		{"leftover entries", func(p *dungeon.Plan) {
			p.Legs[0].LeftoverEntries = []uint32{4}
		}, "legs[0].leftover_entries"},
		{"gm cross", func(p *dungeon.Plan) {
			p.Legs[0].Via = []dungeon.Waypoint{{Point: dungeon.Point{X: 2}, GMCross: true}}
		}, "legs[0].via[0].gm_cross"},
		// A raid plan's kind and raid block are not refused fields: BuildForever refuses it without a --last-leg selection and
		// drops the block with a note once one is given (TestForeverRaidLegSelection).
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := base()
			tc.plan(p)
			rep, err := BuildForever(p, Options{})
			if err == nil {
				t.Fatalf("exported, want a refusal of %s", tc.field)
			}
			found := false
			for _, r := range rep.Refused {
				if r.Field == tc.field {
					found = true
				}
			}
			if !found || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("refused %v, error %v; want %s", rep.Refused, err, tc.field)
			}
		})
	}
}

// Every string is a SQL literal that reads back byte for byte: a quote, a backslash, a newline and non-ASCII included.
func TestForeverEscaping(t *testing.T) {
	text := "q'uo\\te\nline two, café"
	rep := ForeverReport{
		Rows: Rows{
			Plan: PlanRow{Plan: text, Map: 1, Source: "src " + text, Comment: "comment " + text},
			Legs: []LegRow{{Plan: text, Leg: 0, Name: text, Comment: text}},
			Steps: []StepRow{{
				Plan: text, Leg: 0, Seq: 0, Kind: KindMove, X: -1.5, Y: 2.25, Z: -3, Comment: text,
			}},
		},
		Units:  []UnitRow{{Plan: text, Leg: 0, Seq: 0, Idx: 0, Entry: 7, X: 1, Y: 2.5, Z: 3, Role: UnitPack, Comment: text}},
		Bosses: []BossRow{{Map: 1, Entry: 7, Name: text}},
	}
	sql := WriteForeverSQL([]ForeverReport{rep})
	for _, want := range []string{`\n`, `\\`, `''`, "café"} {
		if !strings.Contains(sql, want) {
			t.Fatalf("the SQL lacks %q:\n%s", want, sql)
		}
	}
	back, err := ParseForever(sql)
	if err != nil {
		t.Fatal(err)
	}
	if err := EqualForever([]ForeverReport{rep}, back); err != nil {
		t.Fatal(err)
	}
	if got := back[0].Rows.Plan.Plan; got != text {
		t.Fatalf("plan name read back %q, want %q", got, text)
	}
	if got := back[0].Units[0].Comment; got != text {
		t.Fatalf("unit comment read back %q, want %q", got, text)
	}
}

// The float columns are fixed-point, three decimals, with no locale separator and no exponent.
func TestForeverNumericFormat(t *testing.T) {
	sql := WriteForeverSQL([]ForeverReport{buildRFC(t)})
	if !strings.Contains(sql, "-15.990, -50.170, -21.780, 11.000,") {
		t.Fatal("the pull row is not written with three decimals")
	}
	for _, bad := range []string{"-50.169998", "e+0", "e-0", "NaN", "Inf"} {
		if strings.Contains(sql, bad) {
			t.Fatalf("the SQL holds %q", bad)
		}
	}
	if regexp.MustCompile(`\d,\d{3}\.\d{3}`).MatchString(sql) {
		t.Fatal("a float column has a thousands separator")
	}
}

func TestForeverRoundTrip(t *testing.T) {
	rep := buildRFC(t)
	sql := WriteForeverSQL([]ForeverReport{rep})
	back, err := ParseForever(sql)
	if err != nil {
		t.Fatal(err)
	}
	if err := EqualForever([]ForeverReport{rep}, back); err != nil {
		t.Fatal(err)
	}
}

// A unit position that needs more than the three decimals the columns carry (Kresh's X -3.64081, written -3.641) still
// reads back: the check allows the column's precision, like the step rows. A real mismatch (a moved unit, a wrong
func TestForeverUnitRoundTripPrecision(t *testing.T) {
	mk := func(x float32, entry uint32) ForeverReport {
		return ForeverReport{
			Rows:  Rows{Plan: PlanRow{Plan: "t", Map: 43}, Legs: []LegRow{{Plan: "t", Leg: 0, Name: "kresh"}}},
			Units: []UnitRow{{Plan: "t", Leg: 3, Seq: 1, Idx: 0, Entry: entry, X: x, Y: 229.268, Z: -106.189, Role: UnitBoss}},
		}
	}
	want := []ForeverReport{mk(-3.64081, 3653)}
	sql := WriteForeverSQL(want)
	if !strings.Contains(sql, "-3.641") {
		t.Fatalf("the column does not hold -3.641:\n%s", sql)
	}
	back, err := ParseForever(sql)
	if err != nil {
		t.Fatal(err)
	}
	if err := EqualForever(want, back); err != nil {
		t.Fatalf("a value that round-trips within the column's precision fails: %v", err)
	}
	moved := []ForeverReport{mk(-3.65, 3653)}
	movedBack, err := ParseForever(WriteForeverSQL(moved))
	if err != nil {
		t.Fatal(err)
	}
	movedBack[0].Units[0].X = -3.64
	if err := EqualForever(moved, movedBack); err == nil {
		t.Fatal("a unit moved by a hundredth of a yard reads back equal")
	}
	wrongEntry := []ForeverReport{mk(-3.64081, 3654)}
	wrongBack, err := ParseForever(WriteForeverSQL([]ForeverReport{mk(-3.64081, 3653)}))
	if err != nil {
		t.Fatal(err)
	}
	if err := EqualForever(wrongEntry, wrongBack); err == nil {
		t.Fatal("a unit with the wrong entry reads back equal")
	}
}

// No row carries a spawn id: a pack is its entries and the members' positions.
func TestForeverNoSpawnIDs(t *testing.T) {
	sql := strings.ToLower(WriteForeverSQL([]ForeverReport{buildRFC(t)}))
	if strings.Contains(sql, "guid") {
		t.Fatal("the SQL mentions a guid")
	}
	if strings.Contains(sql, "spawn_id") || strings.Contains(sql, "`spawn`") {
		t.Fatal("the SQL has a spawn id column")
	}
	// The unit table's columns are the ten the module reads.
	if !strings.Contains(sql, "(`plan`, `leg`, `seq`, `idx`, `entry`, `x`, `y`, `z`, `role`, `comment`)") {
		t.Fatal("the unit table's column list changed")
	}
}

// The float columns never take exponent form and never write a negative zero: a value that rounds to zero is 0.000.
func TestForeverNumericFormatEdgeCases(t *testing.T) {
	for _, c := range []struct {
		in   float32
		want string
	}{
		{-0.004, "-0.004"},
		{-1e-7, "0.000"},
		{1e-7, "0.000"},
		{-0.0004, "0.000"},
		{math.Float32frombits(0x80000000), "0.000"}, // -0.0
	} {
		if got := foreverNum(c.in); got != c.want {
			t.Errorf("%v: %q, want %q", c.in, got, c.want)
		}
	}
	for _, v := range []float32{1e20, -1e20, 123456789} {
		if s := foreverNum(v); strings.ContainsAny(s, "eE") || s == "" || s[0] == '-' && strings.Trim(s[1:], "0.") == "" {
			t.Errorf("%v: %q is exponent form or a negative zero", v, s)
		}
	}
}

// foreverState is the rows of one plan in the export, by key, for the shrink test.
type foreverState struct {
	legs   map[int]bool
	steps  map[[2]int]bool
	units  map[[3]int]bool
	bosses map[uint32]bool
}

func stateOf(rep ForeverReport) foreverState {
	s := foreverState{legs: map[int]bool{}, steps: map[[2]int]bool{}, units: map[[3]int]bool{}, bosses: map[uint32]bool{}}
	for _, l := range rep.Rows.Legs {
		s.legs[l.Leg] = true
	}
	for _, st := range rep.Rows.Steps {
		s.steps[[2]int{st.Leg, st.Seq}] = true
	}
	for _, u := range rep.Units {
		s.units[[3]int{u.Leg, u.Seq, u.Idx}] = true
	}
	for _, b := range rep.Bosses {
		s.bosses[b.Entry] = true
	}
	return s
}

func (s *foreverState) clear(table string) {
	switch table {
	case "ai_dungeon_leg":
		s.legs = map[int]bool{}
	case "ai_dungeon_step":
		s.steps = map[[2]int]bool{}
	case "ai_dungeon_step_unit":
		s.units = map[[3]int]bool{}
	}
}

func (s foreverState) add(o foreverState) {
	for k := range o.legs {
		s.legs[k] = true
	}
	for k := range o.steps {
		s.steps[k] = true
	}
	for k := range o.units {
		s.units[k] = true
	}
	for k := range o.bosses {
		s.bosses[k] = true
	}
}

func (s foreverState) equal(o foreverState) bool {
	for k := range s.legs {
		if !o.legs[k] {
			return false
		}
	}
	for k := range s.steps {
		if !o.steps[k] {
			return false
		}
	}
	for k := range s.units {
		if !o.units[k] {
			return false
		}
	}
	for k := range s.bosses {
		if !o.bosses[k] {
			return false
		}
	}
	return len(s.legs) == len(o.legs) && len(s.steps) == len(o.steps) && len(s.units) == len(o.units) && len(s.bosses) == len(o.bosses)
}

// deletedTables reads the DELETE statements of a migration and checks their scope: every delete names the plan, and none
// touches the shared boss table. The order they are returned in is the file's order.
func deletedTables(t *testing.T, sql, plan string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(sql, "\n") {
		if !strings.HasPrefix(line, "DELETE FROM `") {
			continue
		}
		i := strings.Index(line, "`")
		j := strings.Index(line[i+1:], "`")
		table := line[i+1 : i+1+j]
		if table == "ai_dungeon_boss" {
			t.Fatalf("the export deletes from the shared boss table: %s", line)
		}
		if !strings.Contains(line, "WHERE `plan` = '"+plan+"';") {
			t.Fatalf("%s does not delete the plan's rows", line)
		}
		out = append(out, table)
	}
	return out
}

// A plan that shrinks takes its old plan rows with it: the migration deletes the plan's rows child first inside one
// transaction, and a smaller export of the same plan, applied after the larger one, leaves none of the larger one's plan
// rows. Boss rows are shared with every plan on the map, so they are upserted and survive.
func TestForeverShrinkingPlanRemovesOldRows(t *testing.T) {
	large := ForeverReport{
		Rows: Rows{
			Plan: PlanRow{Plan: "shrink", Map: 389, Source: "s", Comment: "c"},
			Legs: []LegRow{{Plan: "shrink", Leg: 0, Name: "a"}, {Plan: "shrink", Leg: 1, Name: "b"}, {Plan: "shrink", Leg: 2, Name: "c"}},
			Steps: []StepRow{
				{Plan: "shrink", Leg: 0, Seq: 0, Kind: KindMove},
				{Plan: "shrink", Leg: 0, Seq: 1, Kind: KindPull},
				{Plan: "shrink", Leg: 1, Seq: 0, Kind: KindMove},
				{Plan: "shrink", Leg: 1, Seq: 1, Kind: KindPull},
				{Plan: "shrink", Leg: 2, Seq: 0, Kind: KindBoss},
			},
		},
		Units: []UnitRow{
			{Plan: "shrink", Leg: 0, Seq: 1, Idx: 0, Entry: 10, Role: UnitPack},
			{Plan: "shrink", Leg: 0, Seq: 1, Idx: 1, Entry: 10, Role: UnitPack},
			{Plan: "shrink", Leg: 1, Seq: 1, Idx: 0, Entry: 11, Role: UnitPack},
			{Plan: "shrink", Leg: 2, Seq: 0, Idx: 0, Entry: 12, Role: UnitBoss},
		},
		Bosses: []BossRow{{Map: 389, Entry: 12}, {Map: 389, Entry: 13}},
	}
	small := ForeverReport{
		Rows: Rows{
			Plan: PlanRow{Plan: "shrink", Map: 389, Source: "s", Comment: "c"},
			Legs: []LegRow{{Plan: "shrink", Leg: 0, Name: "a"}},
			Steps: []StepRow{
				{Plan: "shrink", Leg: 0, Seq: 0, Kind: KindMove},
				{Plan: "shrink", Leg: 0, Seq: 1, Kind: KindPull},
			},
		},
		Units:  []UnitRow{{Plan: "shrink", Leg: 0, Seq: 1, Idx: 0, Entry: 10, Role: UnitPack}},
		Bosses: []BossRow{{Map: 389, Entry: 12}},
	}
	bigSQL := WriteForeverSQL([]ForeverReport{large})
	smallSQL := WriteForeverSQL([]ForeverReport{small})
	bigBack, err := ParseForever(bigSQL)
	if err != nil {
		t.Fatal(err)
	}
	smallBack, err := ParseForever(smallSQL)
	if err != nil {
		t.Fatal(err)
	}
	got := stateOf(bigBack[0])
	if len(got.legs) != 3 || len(got.steps) != 5 || len(got.units) != 4 || len(got.bosses) != 2 {
		t.Fatalf("the large export reads back %d legs, %d steps, %d units, %d bosses", len(got.legs), len(got.steps), len(got.units), len(got.bosses))
	}
	wantDel := []string{"ai_dungeon_step_unit", "ai_dungeon_step", "ai_dungeon_leg", "ai_dungeon_plan"}
	del := deletedTables(t, smallSQL, "shrink")
	if strings.Join(del, ",") != strings.Join(wantDel, ",") {
		t.Fatalf("the deletes are %v, want child first %v", del, wantDel)
	}
	if n := strings.Count(smallSQL, "START TRANSACTION;"); n != 1 {
		t.Fatalf("%d START TRANSACTION for one plan", n)
	}
	if n := strings.Count(smallSQL, "COMMIT;"); n != 1 {
		t.Fatalf("%d COMMIT for one plan", n)
	}
	// Apply the smaller migration: only the plan tables its own DELETEs name are cleared, then its rows are inserted.
	for _, table := range del {
		got.clear(table)
	}
	got.add(stateOf(smallBack[0]))
	want := stateOf(smallBack[0])
	want.bosses[13] = true // the larger export's second boss row stays: boss rows are not the plan's
	if !got.equal(want) {
		t.Fatalf("after the smaller export the rows are %+v, want %+v", got, want)
	}
	if got.legs[1] || got.steps[[2]int{1, 0}] || got.units[[3]int{1, 1, 0}] {
		t.Fatal("a plan row of the larger export survived the smaller one")
	}
	if !got.bosses[12] || !got.bosses[13] {
		t.Fatal("the smaller export removed a boss row")
	}
}

// The clause every boss statement ends with: keep an existing row's name unless the plan supplies a non-empty one.
const bossUpsertClause = "ON DUPLICATE KEY UPDATE `name` = IF(VALUES(`name`) <> '', VALUES(`name`), `name`);"

// bossNames applies a migration to a boss table keyed by map and entry the way the upsert the export writes does: a new
// key inserts its row, an existing row's name changes only when the migration carries a non-empty name. It also checks
// that the migration is that upsert and that nothing in it deletes or replaces shared boss rows.
func bossNames(t *testing.T, names map[[2]uint32]string, sql string) {
	t.Helper()
	if strings.Contains(sql, "DELETE FROM `ai_dungeon_boss`") {
		t.Fatalf("a migration deletes shared boss rows:\n%s", sql)
	}
	if strings.Contains(sql, "REPLACE INTO `ai_dungeon_boss`") {
		t.Fatalf("a migration replaces shared boss rows:\n%s", sql)
	}
	if n := strings.Count(sql, bossUpsertClause); n > 1 {
		t.Fatalf("%d guarded boss upserts in one migration", n)
	}
	reps, err := ParseForever(sql)
	if err != nil {
		t.Fatal(err)
	}
	for _, rep := range reps {
		for _, bo := range rep.Bosses {
			k := [2]uint32{bo.Map, bo.Entry}
			if _, ok := names[k]; !ok || bo.Name != "" {
				names[k] = bo.Name
			}
		}
	}
}

// The boss table is shared by every plan on a map: applying two plans' exports in either order keeps both plans' boss
// rows, because the export upserts by map and entry and never deletes from that table.
func TestForeverTwoPlansOnOneMapKeepBothBossRows(t *testing.T) {
	plan := func(name string, entries ...uint32) ForeverReport {
		rep := ForeverReport{Rows: Rows{Plan: PlanRow{Plan: name, Map: 389}}}
		for _, e := range entries {
			rep.Bosses = append(rep.Bosses, BossRow{Map: 389, Entry: e})
		}
		return rep
	}
	a, b := plan("north", 11, 12), plan("south", 13, 14)
	sa, sb := WriteForeverSQL([]ForeverReport{a}), WriteForeverSQL([]ForeverReport{b})
	for _, s := range []struct{ plan, sql string }{{"north", sa}, {"south", sb}} {
		if del := deletedTables(t, s.sql, s.plan); len(del) != 4 {
			t.Fatalf("%s deletes %v, want the four plan tables", s.plan, del)
		}
	}
	for name, order := range map[string][]string{"north then south": {sa, sb}, "south then north": {sb, sa}} {
		names := map[[2]uint32]string{}
		for _, sql := range order {
			bossNames(t, names, sql)
		}
		for _, e := range []uint32{11, 12, 13, 14} {
			if _, ok := names[[2]uint32{389, e}]; !ok {
				t.Fatalf("%s: boss %d is gone", name, e)
			}
		}
	}
}

// A plan carries no boss display name: an upsert with an empty name leaves an existing row's name alone, and a name the
// plan does carry is written.
func TestForeverBossUpsertKeepsAnExistingName(t *testing.T) {
	rep := ForeverReport{
		Rows:   Rows{Plan: PlanRow{Plan: "named", Map: 389}},
		Bosses: []BossRow{{Map: 389, Entry: 11}},
	}
	names := map[[2]uint32]string{{389, 11}: "Oggleflint"}
	bossNames(t, names, WriteForeverSQL([]ForeverReport{rep}))
	if got := names[[2]uint32{389, 11}]; got != "Oggleflint" {
		t.Fatalf("the empty name overwrote the display name: %q", got)
	}
	rep.Bosses[0].Name = "Taragaman the Hungerer"
	bossNames(t, names, WriteForeverSQL([]ForeverReport{rep}))
	if got := names[[2]uint32{389, 11}]; got != "Taragaman the Hungerer" {
		t.Fatalf("the plan's name was not written: %q", got)
	}
}

// The reader understands the upsert the export writes: the clause closes a multi-row boss statement without ending the
// parse, and a name reads back unchanged.
func TestForeverParserReadsTheBossUpsert(t *testing.T) {
	rep := ForeverReport{
		Rows:   Rows{Plan: PlanRow{Plan: "upsert", Map: 389}},
		Bosses: []BossRow{{Map: 389, Entry: 11, Name: "Boss One"}, {Map: 389, Entry: 12}},
	}
	back, err := ParseForever(WriteForeverSQL([]ForeverReport{rep}))
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != 1 || len(back[0].Bosses) != 2 {
		t.Fatalf("read back %d plans", len(back))
	}
	if back[0].Bosses[0] != (BossRow{Map: 389, Entry: 11, Name: "Boss One"}) || back[0].Bosses[1].Entry != 12 {
		t.Fatalf("boss rows read back %+v", back[0].Bosses)
	}
}

// Deadmines' object steps are the module's own rows: the six door waits (wait_object), three opens, the two fights the
// loot and the cannon raise (wait_clear) and the gunpowder chest (loot) — the set slice 9 of the server module runs.
func TestForeverDeadminesObjectRows(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/deadmines.json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := BuildForever(p, Options{Source: "forever-agent TESTREV dungeons/deadmines.json"})
	if err != nil {
		t.Fatalf("the plan does not export: %v (refused %v)", err, rep.Refused)
	}
	count := map[string]int{}
	for _, s := range rep.Rows.Steps {
		count[s.Kind]++
	}
	for kind, want := range map[string]int{KindWaitObject: 6, KindOpen: 3, KindWaitClear: 2, KindLoot: 1} {
		if count[kind] != want {
			t.Errorf("%d %s rows, want %d (%v)", count[kind], kind, want, count)
		}
	}
	// The two doors the plan's own server opens by 17153 are 16400 (Mast Room Door) and 16399 (Foundry Door) here; the two
	// clicked Heavy Doors are 17153 on both servers and keep it.
	waits := map[[2]float32]uint32{}
	for _, s := range rep.Rows.Steps {
		if s.Kind == KindWaitObject {
			waits[[2]float32{s.X, s.Y}] = s.Entry
		}
	}
	for _, c := range []struct {
		x, y  float32
		entry uint32
	}{
		{-290.294, -536.96, 16400},  // Sneed's death
		{-168.514, -579.861, 16399}, // Gilnid's death
		{-262.714, -482.361, 17153}, // the clicked Heavy Door
	} {
		if got := waits[[2]float32{c.x, c.y}]; got != c.entry {
			t.Errorf("the wait at %.3f %.3f is on %d, want %d", c.x, c.y, got, c.entry)
		}
	}
	// The run leader's export names its own server's objects: the alt_entries belong to the Forever export alone.
	res, err := Build(p, Options{Source: "forever-agent TESTREV dungeons/deadmines.json"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Rows.Steps {
		if s.Kind != KindWaitObject {
			continue
		}
		if s.Entry == 16400 || s.Entry == 16399 {
			t.Fatalf("the run leader's rows carry %d (the Forever server's entry): every other reader keeps the plan's own entry", s.Entry)
		}
	}
	// The rows round-trip through the migration, the dock pull's -93.3125 unit row included.
	back, err := ParseForever(WriteForeverSQL([]ForeverReport{rep}))
	if err != nil {
		t.Fatal(err)
	}
	if err := EqualForever([]ForeverReport{rep}, back); err != nil {
		t.Fatalf("the export does not read back: %v", err)
	}
}

// TestForeverBossPatrolIsNotExported: a boss's own beat is a driver-side input; the run leader's rows have no patrol
// column, so the same plan with and without it writes the same bytes.
func TestForeverBossPatrolIsNotExported(t *testing.T) {
	const base = `{"version":1,"name":"Tiny_Cave","map":70,"entrance":{"x":0,"y":0,"z":0},"legs":[
	 {"name":"first","to":{"x":20,"y":0,"z":0},"boss":{"entry":6906,"position":{"x":30,"y":0,"z":0},"wait_s":30}}]}`
	const patrol = `{"entries":[6906],"path":[{"x":30,"y":0,"z":0},{"x":50,"y":0,"z":0}],"period_s":30,"source":"spawn 7"}`
	plain := parsePlan(t, base)
	withPatrol := parsePlan(t, strings.Replace(base, `"wait_s":30`, `"wait_s":30,"patrol":`+patrol, 1))
	if withPatrol.Legs[0].Boss.Patrol == nil {
		t.Fatal("the test plan carries no patrol")
	}
	a, err := BuildForever(plain, Options{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildForever(withPatrol, Options{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if ga, gb := WriteForeverSQL([]ForeverReport{a}), WriteForeverSQL([]ForeverReport{b}); ga != gb {
		_, diff := firstLineDiff(ga, gb)
		t.Fatalf("boss.patrol reached the rows at line %d:\n  without: %q\n  with:    %q", diff.line, diff.want, diff.got)
	}
}

// Wailing Caverns has no object step; the golden file is the export of the plan after the 2026-12-03 named stands (the #301
// plan round and the 12 approach points added then), so the bytes stay pinned when a later plan edit is not meant to reach
// the rows.
func TestForeverWailingCavernsUnchanged(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := BuildForever(p, Options{Source: "forever-agent TESTREV dungeons/wailing_caverns.json"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range rep.Rows.Steps {
		switch s.Kind {
		case KindOpen, KindOpenProof, KindUseOn, KindLoot, KindWaitObject, KindWaitClear:
			t.Fatalf("wailing_caverns gains a %s row: %+v", s.Kind, s)
		}
	}
	got := WriteForeverSQL([]ForeverReport{rep})
	want, err := os.ReadFile("testdata/forever/wailing_caverns.sql")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		_, a := firstLineDiff(string(want), got)
		t.Fatalf("the export differs from the golden file at line %d:\n  golden: %q\n  export: %q", a.line, a.want, a.got)
	}
}

// TestForeverWailingCavernsRowsMatchTheCoreSpawns pins the #301 plan round's counts and its whole spawn match: the plan
// exports 13 legs, the steps below, 184 pack units, 205 unit rows and 7 boss rows (Lady Anacondra's row included), and
// every unit row takes a free ForeverCore map-43 spawn of its entry within the module's plan match (5 yd matched, 15 yd
// near: one spawn per row, nearest first). A row whose entry has no spawn is optional (the module's D4 rule) and counted,
// not skipped, and every step must still be the module's ok: one member found, no non-optional member missing. The rows
// are checked against the committed ForeverCore export so a later plan edit that moves a row off its spawn fails here,
// not only on a server.
func TestForeverWailingCavernsRowsMatchTheCoreSpawns(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := BuildForever(p, Options{Source: "test"})
	if err != nil {
		t.Fatalf("refused %v: %v", rep.Refused, err)
	}
	pulls, moves, packs := 0, 0, 0
	for _, s := range rep.Rows.Steps {
		switch s.Kind {
		case KindPull:
			pulls++
		case KindMove, KindMoveDirect, KindMoveHopExact:
			moves++
		}
	}
	for _, u := range rep.Units {
		if u.Role == UnitPack {
			packs++
		}
	}
	if len(rep.Rows.Legs) != 13 || len(rep.Rows.Steps) != 169 || pulls != 89 || moves != 73 ||
		packs != 184 || len(rep.Units) != 205 || len(rep.Bosses) != 7 {
		t.Fatalf("rows: %d legs, %d steps (%d pull, %d move), %d pack units, %d unit rows, %d boss rows; want 13, 169 (89, 73), 184, 205, 7",
			len(rep.Rows.Legs), len(rep.Rows.Steps), pulls, moves, packs, len(rep.Units), len(rep.Bosses))
	}

	w, _, err := worldspawn.LoadForeverDB("../../tools/dungeongen/testdata/map43-forever", 43)
	if err != nil {
		t.Fatal(err)
	}
	matches := matchPlanUnitRowsNear(rep.Units, w.Spawns, planUnitNearYd)
	missing, matched, near, optional := 0, 0, 0, 0
	for _, m := range matches {
		switch m.state {
		case planMatched:
			matched++
		case planNear:
			near++
		case planOptional:
			optional++
		case planMissing:
			missing++
			best := math.Inf(1)
			for _, s := range w.Spawns {
				if s.Entry == m.unit.Entry {
					best = math.Min(best, planUnitDist(m.unit, s))
				}
			}
			t.Errorf("unit leg %d seq %d idx %d (%s entry %d at %.3f %.3f %.3f): no free spawn of the entry within %g yd (nearest %.2f)",
				m.unit.Leg, m.unit.Seq, m.unit.Idx, m.unit.Role, m.unit.Entry, m.unit.X, m.unit.Y, m.unit.Z, planUnitNearYd(m.unit), best)
		}
	}
	if missing != 0 {
		t.Errorf("%d unit rows miss a ForeverCore map-43 spawn under the module's plan match; want 0 (%d matched, %d near, %d optional)",
			missing, matched, near, optional)
	}
	// MatchPlanUnits counts a step short when it found no member or a non-optional member is missing; the row states
	// alone would pass a step whose only rows are optional (an entry with no spawn), which is the module's error.
	steps, okSteps, short := planStepTally(matches)
	if short != 0 {
		t.Errorf("%d of %d steps are short under the module's rule (%d ok): a step needs one matched or near member and no non-optional member missing",
			short, steps, okSteps)
	}
	t.Logf("%d unit rows: %d matched, %d near, %d optional, %d missing; %d of %d steps ok", len(matches), matched, near, optional, missing, okSteps, steps)
}

// TestForeverShadowfangKeepRowsMatchTheCoreSpawns pins the 2026-12-05 Ragetooth patrol round: the plan exports 11 legs,
// 126 steps without a navmesh (the courtyard door's stand and the patrol's own pull add a move row each), 125 pack unit
// rows (the step-75 pack no longer lists 3859), 4 patrol unit rows (the Ragetooth loops, 2026-12-04), 6 boss.first rows,
// 143 unit rows and 8 boss rows, and every unit row takes a free ForeverCore map-33 spawn of its entry under the
// module's plan match (5 yd matched, 15 yd near: one spawn per row, nearest first). The Turtle-only east upper court is gone from the plan, so no row is optional and every step with
// rows is the module's ok. The rows are checked against the committed ForeverCore export so a later plan edit that moves
// a row off its spawn fails here, not only on a server. The stable's three Fel Steed/Shadow Charger pairs are
// pools 3301-3303 at one point each: the match pins the catalog rows the module matches, while at a reset only one of
// each pair is up, and the step's end rule reads live units and live pack residue, so an absent pool member cannot
// hold the step open.
func TestForeverShadowfangKeepRowsMatchTheCoreSpawns(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/shadowfang_keep.json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := BuildForever(p, Options{Source: "test"})
	if err != nil {
		t.Fatalf("refused %v: %v", rep.Refused, err)
	}
	pulls, moves, packs, first := 0, 0, 0, 0
	for _, s := range rep.Rows.Steps {
		switch s.Kind {
		case KindPull:
			pulls++
		case KindMove, KindMoveDirect, KindMoveHopExact:
			moves++
		}
	}
	for _, u := range rep.Units {
		switch u.Role {
		case UnitPack:
			packs++
		case UnitFirst:
			first++
		}
	}
	if len(rep.Rows.Legs) != 11 || len(rep.Rows.Steps) != 126 || pulls != 65 || moves != 49 ||
		packs != 125 || first != 6 || len(rep.Units) != 143 || len(rep.Bosses) != 8 {
		t.Fatalf("rows: %d legs, %d steps (%d pull, %d move), %d pack units, %d first adds, %d unit rows, %d boss rows; want 11, 126 (65, 49), 125, 6, 143, 8",
			len(rep.Rows.Legs), len(rep.Rows.Steps), pulls, moves, packs, first, len(rep.Units), len(rep.Bosses))
	}
	w, _, err := worldspawn.LoadForeverDB("../../tools/dungeongen/testdata/map33-forever", 33)
	if err != nil {
		t.Fatal(err)
	}
	matches := matchPlanUnitRows(rep.Units, w.Spawns)
	missing, matched, near, optional := 0, 0, 0, 0
	for _, m := range matches {
		switch m.state {
		case planMatched:
			matched++
		case planNear:
			near++
		case planOptional:
			optional++
		case planMissing:
			missing++
			best := math.Inf(1)
			for _, s := range w.Spawns {
				if s.Entry == m.unit.Entry {
					best = math.Min(best, planUnitDist(m.unit, s))
				}
			}
			t.Errorf("unit leg %d seq %d idx %d (%s entry %d at %.3f %.3f %.3f): no free spawn of the entry within %.0f yd (nearest %.2f)",
				m.unit.Leg, m.unit.Seq, m.unit.Idx, m.unit.Role, m.unit.Entry, m.unit.X, m.unit.Y, m.unit.Z, planNearYd, best)
		}
	}
	if missing != 0 || optional != 0 || matched != 135 || near != 8 {
		t.Errorf("%d unit rows: %d matched, %d near, %d optional, %d missing; want 135 matched, 8 near, 0 optional, 0 missing",
			len(matches), matched, near, optional, missing)
	}
	steps, okSteps, short := planStepTally(matches)
	if short != 0 || steps != 73 || okSteps != 73 {
		t.Errorf("%d of %d steps are short under the module's rule (%d ok); want 73 of 73 ok", short, steps, okSteps)
	}
	// The Turtle-only east upper court is not content a Forever run can clear: no row may name its entries.
	for _, e := range []uint32{61969, 61970, 14682, 4075} {
		for _, u := range rep.Units {
			if u.Entry == e {
				t.Errorf("leg %d seq %d idx %d: Turtle-only entry %d is still a unit row", u.Leg, u.Seq, u.Idx, e)
			}
		}
	}
}

// TestForeverShadowfangKeepUnchanged pins the exported bytes: any plan edit that is not meant to reach the rows fails
// here, and the courtyard gossip, the move rows and the two stair-seam direct hops stay visible in the diff.
func TestForeverShadowfangKeepUnchanged(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/shadowfang_keep.json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := BuildForever(p, Options{Source: "forever-agent TESTREV dungeons/shadowfang_keep.json"})
	if err != nil {
		t.Fatal(err)
	}
	got := WriteForeverSQL([]ForeverReport{rep})
	want, err := os.ReadFile("testdata/forever/shadowfang_keep.sql")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		_, a := firstLineDiff(string(want), got)
		t.Fatalf("the export differs from the golden file at line %d:\n  golden: %q\n  export: %q", a.line, a.want, a.got)
	}
}

// TestForeverWailingCavernsPooledBossRow: Lady Anacondra is one of four spawn rows in a pool with one up per reset. The
// plan keeps her a pack member at all four spots (the pack that is up pulls and kills her) and carries the boss row the
// module change (TBF #725) makes work: at cobrahn_a's spot 4, wait_s 5 (she is dead by the time the row runs) and radius
// 30, so the run's instance search reads every spawn of her entry and records the kill wherever the pool put her. This
// pins the exported rows: the boss step and rank row, the four pack rows unchanged, no out-of-reach flag on any row, and
// no second unit row at the boss point (the plan match gives one spawn per row; the pack row there is that spawn's row,
// and the boss step reads its own entry).
func TestForeverWailingCavernsPooledBossRow(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range p.Legs {
		if l.Boss == nil {
			continue
		}
		if l.Boss.Entry == 3671 && l.Name != "cobrahn_a" {
			t.Fatalf("legs[%d] (%s): the Lady Anacondra row is on %s, want cobrahn_a (the route's last of her spots)", i, l.Name, l.Name)
		}
		if l.Boss.SkipUnreachable != "" {
			t.Errorf("legs[%d] (%s): boss %d carries skip_unreachable, which a player-led run refuses", i, l.Name, l.Boss.Entry)
		}
	}
	rep, err := BuildForever(p, Options{Source: "test"})
	if err != nil {
		t.Fatalf("refused %v: %v", rep.Refused, err)
	}
	cobrahnLeg := -1
	for _, l := range rep.Rows.Legs {
		if l.Name == "cobrahn_a" {
			cobrahnLeg = l.Leg
		}
	}
	if cobrahnLeg < 0 {
		t.Fatalf("the rows carry no cobrahn_a leg")
	}
	var bossStep *StepRow
	for i, s := range rep.Rows.Steps {
		if s.Flags&FlagSkipUnreachable != 0 {
			t.Errorf("step %d/%d (%s entry %d) carries the out-of-reach flag: a player-led run refuses the plan", s.Leg, s.Seq, s.Kind, s.Entry)
		}
		if s.Kind == KindBoss && s.Entry == 3671 {
			bossStep = &rep.Rows.Steps[i]
		}
	}
	if bossStep == nil {
		t.Fatalf("no boss step for Lady Anacondra (3671) in the exported rows")
	}
	if bossStep.Leg != cobrahnLeg {
		t.Errorf("the Lady Anacondra boss step is on exported leg %d, want cobrahn_a (%d)", bossStep.Leg, cobrahnLeg)
	}
	if d := math.Abs(float64(bossStep.X) + 54); d > 0.001 {
		t.Errorf("the Lady Anacondra boss step x is %v, want -54", bossStep.X)
	}
	if d := math.Abs(float64(bossStep.Y) - 271.4); d > 0.001 {
		t.Errorf("the Lady Anacondra boss step y is %v, want 271.4", bossStep.Y)
	}
	if d := math.Abs(float64(bossStep.Z) + 92.8); d > 0.001 {
		t.Errorf("the Lady Anacondra boss step z is %v, want -92.8", bossStep.Z)
	}
	if bossStep.Radius != 30 || bossStep.TimeoutS != 5 {
		t.Errorf("the Lady Anacondra boss step is radius %v timeout_s %d, want 30 and 5", bossStep.Radius, bossStep.TimeoutS)
	}
	foundRank := false
	for _, b := range rep.Bosses {
		if b.Map == 43 && b.Entry == 3671 {
			foundRank = true
		}
	}
	if !foundRank {
		t.Errorf("the boss rank rows %+v carry no map-43 entry 3671", rep.Bosses)
	}
	type stepKey struct{ leg, seq int }
	stepAt := map[stepKey]StepRow{}
	for _, s := range rep.Rows.Steps {
		stepAt[stepKey{s.Leg, s.Seq}] = s
	}
	var anas []UnitRow
	othersOf := map[stepKey]int{}
	for _, u := range rep.Units {
		if u.Entry == 3671 {
			anas = append(anas, u)
			continue
		}
		othersOf[stepKey{u.Leg, u.Seq}]++
	}
	if len(anas) != 4 {
		t.Fatalf("%d Lady Anacondra unit rows, want four (one per spawn spot)", len(anas))
	}
	spots := map[[2]float32]bool{}
	anaSteps := map[stepKey]bool{}
	for _, u := range anas {
		if u.Role != UnitPack {
			t.Errorf("leg %d seq %d idx %d: role %s, want %s (the boss step has no row of its own at that spot)", u.Leg, u.Seq, u.Idx, u.Role, UnitPack)
		}
		at := [2]float32{u.X, u.Y}
		if spots[at] {
			t.Errorf("leg %d seq %d: a second Lady Anacondra unit row at %.1f %.1f: one row per pool spot", u.Leg, u.Seq, u.X, u.Y)
		}
		spots[at] = true
		if u.Leg == bossStep.Leg && u.Seq == bossStep.Seq {
			t.Errorf("leg %d seq %d: a unit row on the boss step duplicates the pack row of the same spawn; the plan match is one spawn per row", u.Leg, u.Seq)
		}
		anaSteps[stepKey{u.Leg, u.Seq}] = true
	}
	if len(anaSteps) != 4 {
		t.Fatalf("%d steps carry Lady Anacondra's pack rows, want four (one per spawn spot)", len(anaSteps))
	}
	for k := range anaSteps {
		s := stepAt[k]
		if s.Kind != KindPull {
			t.Errorf("step %d/%d: kind %s, want %s", k.leg, k.seq, s.Kind, KindPull)
		}
		if !slices.Contains(s.Entries, uint32(3671)) {
			t.Errorf("step %d/%d: the pull's entries %v do not list her", k.leg, k.seq, s.Entries)
		}
		// Every reset: one of the four spots is up, so at this step her row is present only when this is the up
		// spot; at the other three it is absent (dead already, or alive elsewhere). The step must still pull.
		if othersOf[k] == 0 {
			t.Errorf("step %d/%d: a pull whose only member is Lady Anacondra: a reset that puts her elsewhere has nothing to pull", k.leg, k.seq)
		}
	}
	noted := false
	for _, w := range rep.Warnings {
		noted = noted || strings.Contains(w, "boss 3671: no unit row of its own")
	}
	if !noted {
		t.Errorf("no warning says the Lady Anacondra boss row has no unit row of its own: %v", rep.Warnings)
	}
}

// TestForeverBossAtAPackMemberSpotKeepsThatRow: the plan match gives one spawn per row, so a boss whose point is a pull
// member's spot of its own entry (a pooled boss at the spot its row names) has no second unit row: the member's row is
// the row of that spawn, and the boss step reads its own entry. A boss 2 yd off keeps its own row.
func TestForeverBossAtAPackMemberSpotKeepsThatRow(t *testing.T) {
	plan := func(bossX float32) *dungeon.Plan {
		return parsePlan(t, fmt.Sprintf(`{"version":1,"name":"pool","status":"live-checked","map":43,
 "entrance":{"x":0,"y":0,"z":0},"legs":[{"name":"a","to":{"x":50,"y":0,"z":0},
 "pull_groups":[{"entries":[100],"positions":[{"x":0,"y":0,"z":0}]}],
 "boss":{"entry":100,"position":{"x":%.1f,"y":0,"z":0}}}]}`, bossX))
	}
	same, err := BuildForever(plan(0), Options{Source: "test"})
	if err != nil {
		t.Fatalf("refused %v: %v", same.Refused, err)
	}
	if len(same.Units) != 1 || same.Units[0].Entry != 100 || same.Units[0].Role != UnitPack {
		t.Fatalf("the boss at the pack member's spot has units %+v, want the one pack row", same.Units)
	}
	noted := false
	for _, w := range same.Warnings {
		noted = noted || strings.Contains(w, "boss 100: no unit row of its own")
	}
	if !noted {
		t.Errorf("no warning says the boss row has no unit row of its own: %v", same.Warnings)
	}
	near, err := BuildForever(plan(2), Options{Source: "test"})
	if err != nil {
		t.Fatalf("refused %v: %v", near.Refused, err)
	}
	roles := 0
	for _, u := range near.Units {
		if u.Entry == 100 && u.Role == UnitBoss {
			roles++
		}
	}
	if len(near.Units) != 2 || roles != 1 {
		t.Fatalf("the boss 2 yd from the pack member has units %+v, want the pack row and one boss row", near.Units)
	}
}

// TestForeverBossAtAPackMemberSpotInAnExcludedLeg: only a pack row the export writes can stand for the boss's spawn. A
// pull group in a leg `--last-leg` leaves out is not in the SQL, so the boss keeps its own unit row and no warning claims
// a replacement the export never wrote.
func TestForeverBossAtAPackMemberSpotInAnExcludedLeg(t *testing.T) {
	p := parsePlan(t, `{"version":1,"name":"pool","status":"live-checked","map":43,
 "entrance":{"x":0,"y":0,"z":0},"legs":[
 {"name":"a","to":{"x":50,"y":0,"z":0},"boss":{"entry":100,"position":{"x":0,"y":0,"z":0}}},
 {"name":"b","to":{"x":80,"y":0,"z":0},"pull_groups":[{"entries":[100],"positions":[{"x":0,"y":0,"z":0}]}]}]}`)
	res, err := BuildForever(p, Options{Source: "test", LastLeg: "a"})
	if err != nil {
		t.Fatalf("refused %v: %v", res.Refused, err)
	}
	bossRows, packRows := 0, 0
	for _, u := range res.Units {
		switch u.Role {
		case UnitBoss:
			bossRows++
		case UnitPack:
			packRows++
		}
	}
	if bossRows != 1 || packRows != 0 {
		t.Fatalf("units %+v, want the boss row alone: the matching pull group's leg is not exported", res.Units)
	}
	for _, w := range res.Warnings {
		if strings.Contains(w, "no unit row of its own") {
			t.Errorf("a warning names a pack row the export never wrote: %s", w)
		}
	}
}

// TestForeverWailingCavernsSingleViperStandClearOfTheNextPack: the cobrahn_b single-Viper pack's approach point stood
// inside the aggro of the next pack's Druid of the Fang and Viper (12.9 and 2.9 yd away), so the party body-pulled that
// pack before the single Viper (#307 round 2). The run's own aggro estimate (worldspawn.AggroRadius, shared with the two
// tools) plus the tools' 8 yd margin and a random mover's wander must leave every member of the next pack out, at the
// plan's band high end and at the level plan-check uses.
func TestForeverWailingCavernsSingleViperStandClearOfTheNextPack(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	leg := -1
	for i := range p.Legs {
		if p.Legs[i].Name == "cobrahn_b" {
			leg = i
		}
	}
	if leg < 0 {
		t.Fatal("no cobrahn_b leg")
	}
	gi := -1
	for i, g := range p.Legs[leg].PullGroups {
		if len(g.Entries) == 1 && g.Entries[0] == 5755 {
			gi = i
		}
	}
	if gi < 0 || gi+1 >= len(p.Legs[leg].PullGroups) {
		t.Fatal("no single-Viper group before the next pack")
	}
	g, next := p.Legs[leg].PullGroups[gi], p.Legs[leg].PullGroups[gi+1]
	if len(g.Approach) == 0 {
		t.Fatal("the single-Viper group has no approach point")
	}
	stand := g.Approach[len(g.Approach)-1]
	w, _, err := worldspawn.LoadForeverDB("../../tools/dungeongen/testdata/map43-forever", 43)
	if err != nil {
		t.Fatal(err)
	}
	nextEntries := map[uint32]bool{}
	for _, e := range next.Entries {
		nextEntries[e] = true
	}
	own := float64(g.Radius)
	if own == 0 {
		own = 25
	}
	checked := 0
	for _, sp := range w.Spawns {
		if !nextEntries[sp.Entry] || !sp.Hostile() {
			continue
		}
		fromPack := math.Sqrt(float64((sp.Pos.X-g.Positions[0].X)*(sp.Pos.X-g.Positions[0].X) +
			(sp.Pos.Y-g.Positions[0].Y)*(sp.Pos.Y-g.Positions[0].Y) + (sp.Pos.Z-g.Positions[0].Z)*(sp.Pos.Z-g.Positions[0].Z)))
		if fromPack <= own {
			continue // this group's own member
		}
		d := math.Sqrt(float64((sp.Pos.X-stand.X)*(sp.Pos.X-stand.X) +
			(sp.Pos.Y-stand.Y)*(sp.Pos.Y-stand.Y) + (sp.Pos.Z-stand.Z)*(sp.Pos.Z-stand.Z)))
		if d > 45 {
			continue
		}
		checked++
		for _, level := range []int{23, 60} {
			reach := float64(worldspawn.AggroRadius(sp, level, 1)) + 8
			if sp.MovementType == 1 && sp.Wander < worldspawn.WanderCapYd {
				reach += float64(sp.Wander)
			}
			if d < reach {
				t.Errorf("the stand %.1f %.1f %.1f is %.1f yd from %s %d spawn %d; its level-%d aggro plus 8 yd is %.1f: the party wakes the next pack before the single Viper",
					stand.X, stand.Y, stand.Z, d, sp.Name, sp.Entry, sp.GUID, level, reach)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no next-pack spawn within 45 yd of the stand: the test checks nothing")
	}
}

// planStepTally is MatchPlanUnits' step summary over the matched rows: a step is ok when at least one member was found
// (matched or near) and no non-optional member is missing. An optional row found nothing and does not make the step
// short by itself.
func planStepTally(matches []planUnitMatch) (steps, okSteps, short int) {
	type key struct{ leg, seq int }
	type tally struct{ found, shortMember bool }
	byStep := map[key]tally{}
	for _, m := range matches {
		k := key{m.unit.Leg, m.unit.Seq}
		t := byStep[k]
		switch m.state {
		case planMatched, planNear:
			t.found = true
		case planMissing:
			t.shortMember = true
		}
		byStep[k] = t
	}
	for _, t := range byStep {
		steps++
		if t.found && !t.shortMember {
			okSteps++
		} else {
			short++
		}
	}
	return steps, okSteps, short
}

// TestMatchPlanUnitRowsIsTheModuleTable runs the Go copy of MatchPlanUnits over the cases of the module's own test
// table. The module is C++ and cannot be called from this repository, so the cases are not invented here: they are
// generated from tools/test_forever_plan_match.cpp (MatcherOrder, PatrolTakesAFreeSpawn,
// PatrolNeverTakesAnotherMembersSpawn, PatrolOfAnotherStepOrEntryDoesNotShare, OptionalAndTally) by
// tools/planmatchgen/planmatchgen.py, which also pins a hash of each function and the module's 5/15 yd radii. When the
// module's table changes, regenerate the file; its new cases fail here until the Go copy follows the rule:
//
//	python3 tools/planmatchgen/planmatchgen.py --cpp <the module checkout>/tools/test_forever_plan_match.cpp \
//	    --out internal/planexport/testdata/plan_match_cases.json
//	python3 tools/planmatchgen/planmatchgen.py --cpp <...> --check internal/planexport/testdata/plan_match_cases.json
//
// C++'s UnitResult::Missing plus optional is this copy's planOptional state (the copy keeps optional as a state, the
// module as a flag on a missing row); every other result maps one to one.
func TestMatchPlanUnitRowsIsTheModuleTable(t *testing.T) {
	raw, err := os.ReadFile("testdata/plan_match_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc planMatchCaseFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("testdata/plan_match_cases.json: %v", err)
	}
	if doc.MatchedYd != planMatchedYd || doc.NearYd != planNearYd {
		t.Errorf("the module's radii are %g/%g yd, the copy's %g/%g: the rule changed", doc.MatchedYd, doc.NearYd, planMatchedYd, planNearYd)
	}
	if len(doc.MatcherFunctions) != 5 {
		t.Errorf("%d matcher functions in the table, want 5", len(doc.MatcherFunctions))
	}
	state := map[string]int{"matched": planMatched, "near": planNear, "missing": planMissing}
	byName := map[string][]planUnitMatch{}
	for _, tc := range doc.Cases {
		spawns := make([]worldspawn.Spawn, len(tc.Spawns))
		for i, s := range tc.Spawns {
			spawns[i] = worldspawn.Spawn{GUID: s.GUID, Entry: uint32(s.Entry), Pos: dungeon.Point{X: s.X, Y: s.Y, Z: s.Z}}
		}
		rows := make([]UnitRow, len(tc.Rows))
		for i, r := range tc.Rows {
			rows[i] = UnitRow{Leg: r.Leg, Seq: r.Seq, Idx: r.Idx, Entry: uint32(r.Entry), X: r.X, Y: r.Y, Z: r.Z, Role: r.Role}
		}
		got := matchPlanUnitRows(rows, spawns)
		byName[tc.Name] = got
		for _, w := range tc.Want {
			m := planMatchOf(t, got, w.Leg, w.Seq, w.Idx)
			if w.State != nil {
				if want, ok := state[*w.State]; !ok {
					t.Fatalf("%s: unknown module result %q", tc.Name, *w.State)
				} else if want == planMissing && m.state == planOptional {
					// The module states an optional missing row as Missing with optional set; the copy keeps the state.
				} else if m.state != want {
					t.Errorf("%s: row %d/%d/%d state %d, want %d (%s)", tc.Name, w.Leg, w.Seq, w.Idx, m.state, want, *w.State)
				}
			}
			if w.Spawn != nil && m.spawn != *w.Spawn {
				t.Errorf("%s: row %d/%d/%d spawn %d, want %d", tc.Name, w.Leg, w.Seq, w.Idx, m.spawn, *w.Spawn)
			}
			if w.Optional != nil {
				if optional := m.state == planOptional; optional != *w.Optional {
					t.Errorf("%s: row %d/%d/%d optional %v, want %v", tc.Name, w.Leg, w.Seq, w.Idx, optional, *w.Optional)
				}
			}
		}
		// The module counts an optional row in missingCount too (result Missing, optional set); the copy keeps it
		// as its own state, so both states are the module's missing here.
		matched, missing, optional := 0, 0, 0
		for _, m := range got {
			switch m.state {
			case planMatched, planNear:
				matched++
			case planMissing, planOptional:
				missing++
			}
			if m.state == planOptional {
				optional++
			}
		}
		steps, okSteps, short := planStepTally(got)
		counts := map[string]int{
			"matchedCount": matched, "missingCount": missing, "optionalCount": optional,
			"steps": steps, "stepsOk": okSteps, "stepsShort": short,
		}
		for name, want := range tc.Tally {
			if counts[name] != want {
				t.Errorf("%s: %s = %d, want %d", tc.Name, name, counts[name], want)
			}
		}
		if tc.SameAs != "" {
			other, ok := byName[tc.SameAs]
			if !ok {
				t.Errorf("%s: same_as names %q, which is not a case before it", tc.Name, tc.SameAs)
				continue
			}
			for i := range got {
				if got[i].state != other[i].state || got[i].spawn != other[i].spawn {
					t.Errorf("%s: row %d repeats as %d/%d, the module asks the same bytes as %q (%d/%d)",
						tc.Name, i, got[i].state, got[i].spawn, tc.SameAs, other[i].state, other[i].spawn)
				}
			}
		}
	}
}

// planMatchOf finds the match of one row.
func planMatchOf(t *testing.T, ms []planUnitMatch, leg, seq, idx int) planUnitMatch {
	t.Helper()
	for _, m := range ms {
		if m.unit.Leg == leg && m.unit.Seq == seq && m.unit.Idx == idx {
			return m
		}
	}
	t.Fatalf("no match for row %d/%d/%d", leg, seq, idx)
	return planUnitMatch{}
}

// planMatchCaseFile is testdata/plan_match_cases.json, generated from the module's test table.
type planMatchCaseFile struct {
	Source           string            `json:"source"`
	MatchedYd        float64           `json:"matched_yd"`
	NearYd           float64           `json:"near_yd"`
	MatcherFunctions []string          `json:"matcher_functions"`
	FunctionSHA256   map[string]string `json:"function_sha256"`
	Cases            []struct {
		Name       string `json:"name"`
		ModuleCase string `json:"module_case"`
		Spawns     []struct {
			GUID  uint64  `json:"guid"`
			Entry int     `json:"entry"`
			X     float32 `json:"x"`
			Y     float32 `json:"y"`
			Z     float32 `json:"z"`
		} `json:"spawns"`
		Rows []struct {
			Leg   int     `json:"leg"`
			Seq   int     `json:"seq"`
			Idx   int     `json:"idx"`
			Entry int     `json:"entry"`
			X     float32 `json:"x"`
			Y     float32 `json:"y"`
			Z     float32 `json:"z"`
			Role  string  `json:"role"`
		} `json:"rows"`
		Want []struct {
			Leg      int     `json:"leg"`
			Seq      int     `json:"seq"`
			Idx      int     `json:"idx"`
			State    *string `json:"state"`
			Spawn    *uint64 `json:"spawn"`
			Optional *bool   `json:"optional"`
		} `json:"want"`
		Tally  map[string]int `json:"tally"`
		SameAs string         `json:"same_as"`
	} `json:"cases"`
}

// planFirstAddYd is the band a role=first row is searched in: PLAN-EXPORT-NOTES says a first add carries no position
// of its own, its row stands at the boss's point, and the reader searches wider there. The band is the boss's default
// radius plus plan-probe's 5 yd slack, so a first add up to 35 yd from the boss's point has its spawn.
const planFirstAddYd = DefaultBossRad + 5

// planUnitNearYd is the search band of one exported row: the reader's wider first-add band for role=first, the
// module's plan match for every other row.
func planUnitNearYd(u UnitRow) float64 {
	if u.Role == UnitFirst {
		return planFirstAddYd
	}
	return planNearYd
}

// matchPlanUnitRows is the module's MatchPlanUnits rule for a pack, boss or patrol row (the module's own table has no
// first-add row), as the server applies it to ai_dungeon_step_unit rows: every pair within planNearYd is taken nearest
// first (ties by the row's (leg, seq, idx) order, then spawn id), one spawn per row and one row per spawn, in three
// passes: the pack, boss and first-add rows; the patrol rows; then a patrol row still unmatched takes the spawn of the
// pack row it duplicates in the same step, when that spawn stands within planNearYd. A row with no spawn of its entry
// is optional; any other unmatched row is missing.
const (
	planMatchedYd = 5.0
	planNearYd    = 15.0
)

const (
	planMatched = iota
	planNear
	planMissing
	planOptional
)

type planUnitMatch struct {
	unit  UnitRow
	yd    float64
	spawn uint64
	state int
}

func planUnitDist(u UnitRow, s worldspawn.Spawn) float64 {
	return planGap(u, s.Pos)
}

func planGap(u UnitRow, p dungeon.Point) float64 {
	dx, dy, dz := float64(u.X-p.X), float64(u.Y-p.Y), float64(u.Z-p.Z)
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}

func matchPlanUnitRows(units []UnitRow, spawns []worldspawn.Spawn) []planUnitMatch {
	return matchPlanUnitRowsNear(units, spawns, func(UnitRow) float64 { return planNearYd })
}

// matchPlanUnitRowsNear is matchPlanUnitRows with a per-row search band: planUnitNearYd gives a first add the reader's
// wider band while every other row keeps the module's plan match.
func matchPlanUnitRowsNear(units []UnitRow, spawns []worldspawn.Spawn, nearYd func(UnitRow) float64) []planUnitMatch {
	byEntry := make(map[uint32][]worldspawn.Spawn)
	for _, s := range spawns {
		byEntry[s.Entry] = append(byEntry[s.Entry], s)
	}
	rows := slices.Clone(units)
	slices.SortFunc(rows, func(a, b UnitRow) int {
		if a.Leg != b.Leg {
			return a.Leg - b.Leg
		}
		if a.Seq != b.Seq {
			return a.Seq - b.Seq
		}
		return a.Idx - b.Idx
	})
	out := make([]planUnitMatch, len(rows))
	for i, u := range rows {
		out[i] = planUnitMatch{unit: u, state: planMissing}
		if len(byEntry[u.Entry]) == 0 {
			out[i].state = planOptional
		}
	}
	usedRow := make([]bool, len(rows))
	usedSpawn := make(map[uint64]bool)
	type pair struct {
		yd    float64
		row   int
		spawn uint64
	}
	pass := func(patrol bool) {
		var pairs []pair
		for i, u := range rows {
			if (u.Role == UnitPatrol) != patrol || usedRow[i] {
				continue
			}
			for _, s := range byEntry[u.Entry] {
				if yd := planUnitDist(u, s); yd <= nearYd(u) {
					pairs = append(pairs, pair{yd: yd, row: i, spawn: s.GUID})
				}
			}
		}
		slices.SortFunc(pairs, func(a, b pair) int {
			switch {
			case a.yd < b.yd:
				return -1
			case a.yd > b.yd:
				return 1
			case a.row != b.row:
				return a.row - b.row
			case a.spawn < b.spawn:
				return -1
			case a.spawn > b.spawn:
				return 1
			}
			return 0
		})
		for _, p := range pairs {
			if usedRow[p.row] || usedSpawn[p.spawn] {
				continue
			}
			usedRow[p.row], usedSpawn[p.spawn] = true, true
			out[p.row].yd, out[p.row].spawn = p.yd, p.spawn
			if p.yd <= planMatchedYd {
				out[p.row].state = planMatched
			} else {
				out[p.row].state = planNear
			}
		}
	}
	pass(false)
	pass(true)
	for i, u := range rows {
		if usedRow[i] || u.Role != UnitPatrol {
			continue
		}
		link, linkYd := -1, 0.0
		for j, o := range rows {
			if j == i || o.Role == UnitPatrol || o.Leg != u.Leg || o.Seq != u.Seq || o.Entry != u.Entry {
				continue
			}
			yd := planGap(u, dungeon.Point{X: o.X, Y: o.Y, Z: o.Z})
			if link < 0 || yd < linkYd {
				link, linkYd = j, yd
			}
		}
		if link < 0 || out[link].state == planMissing || out[link].state == planOptional {
			continue
		}
		for _, s := range byEntry[u.Entry] {
			if s.GUID != out[link].spawn {
				continue
			}
			if yd := planUnitDist(u, s); yd <= nearYd(u) {
				out[i].yd, out[i].spawn = yd, s.GUID
				if yd <= planMatchedYd {
					out[i].state = planMatched
				} else {
					out[i].state = planNear
				}
			}
			break
		}
	}
	return out
}

// TestForeverWailingCavernsPullsCoverTheirMembers: the module selects a pull's units around the pull row's point, the
// mean of the group's member positions, and a living member beyond the row's radius is read as a patroller and can be
// left alive when the wait gives up. The #301 fix split the cobrahn_b python pair off its 3840 leader (64.7 yd apart)
// and widened the anacondra_a pack's radius, so every pull step of those two legs must cover every pack row it carries.
func TestForeverWailingCavernsPullsCoverTheirMembers(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := BuildForever(p, Options{Source: "test"})
	if err != nil {
		t.Fatalf("refused %v: %v", rep.Refused, err)
	}
	legName := make(map[int]string, len(rep.Rows.Legs))
	for _, l := range rep.Rows.Legs {
		legName[l.Leg] = l.Name
	}
	units := make(map[[2]int][]UnitRow)
	for _, u := range rep.Units {
		units[[2]int{u.Leg, u.Seq}] = append(units[[2]int{u.Leg, u.Seq}], u)
	}
	touched := map[string]bool{"anacondra_a": true, "cobrahn_b": true}
	pulls := 0
	for _, s := range rep.Rows.Steps {
		if s.Kind != KindPull || !touched[legName[s.Leg]] {
			continue
		}
		pulls++
		radius := s.Radius
		if radius == 0 {
			radius = DefaultPullYd
		}
		center := worldspawn.Spawn{Pos: dungeon.Point{X: s.X, Y: s.Y, Z: s.Z}}
		for _, u := range units[[2]int{s.Leg, s.Seq}] {
			if u.Role != UnitPack {
				continue
			}
			if d := planUnitDist(u, center); d > float64(radius) {
				t.Errorf("pull leg %d seq %d (%s): member idx %d (entry %d at %.3f %.3f %.3f) stands %.1f yd from the pull point %.3f %.3f %.3f, radius %.1f",
					s.Leg, s.Seq, legName[s.Leg], u.Idx, u.Entry, u.X, u.Y, u.Z, d, s.X, s.Y, s.Z, radius)
			}
		}
	}
	if pulls == 0 {
		t.Fatal("no pull steps in the touched legs")
	}
}

// Every object-backed step kind is carried as its row, by name: a use_object is an open, an open_proof or a use_on, a
// loot_object a loot, a wait_for on a game object a wait_object and a hostiles-gone wait a wait_clear.
func TestForeverObjectRowsAreCarried(t *testing.T) {
	p := parsePlan(t, `{"version":1,"name":"objs","status":"live-checked","map":36,"entrance":{"x":0,"y":0,"z":0},
 "legs":[{"name":"d","to":{"x":20,"y":0,"z":0},"steps":[
  {"use_object":{"entry":900,"near":{"x":10,"y":0,"z":0}}},
  {"use_object":{"entry":148830,"near":{"x":12,"y":0,"z":0},"proof":{"gameobject":148883,"radius":10}}},
  {"use_object":{"entry":901,"near":{"x":14,"y":0,"z":0},"stand":{"x":13,"y":0,"z":0},"requires_item":{"entry":9240,"name":"Mallet"},"via_item":true}},
  {"loot_object":{"entry":902,"near":{"x":16,"y":0,"z":0}}},
  {"wait_for":{"gameobject":{"entry":903,"near":{"x":18,"y":0,"z":0},"state":"active"},"timeout_s":60}},
  {"wait_for":{"hostiles_gone":{"radius":10},"timeout_s":30}}]}]}`)
	rep, err := BuildForever(p, Options{Source: "test"})
	if err != nil {
		t.Fatalf("refused %v: %v", rep.Refused, err)
	}
	want := "move open open_proof move use_on loot wait_object wait_clear"
	if got := strings.Join(kinds(rep.Rows, 0), " "); got != want {
		t.Fatalf("rows %q, want %q", got, want)
	}
	// The fields are named as carried, not refused, and the rows keep the plan's entries (no alt_entries here).
	for _, f := range rep.Carried {
		for _, r := range rep.Refused {
			if r.Field == f {
				t.Fatalf("%s is carried and refused", f)
			}
		}
	}
	if back, err := ParseForever(WriteForeverSQL([]ForeverReport{rep})); err != nil {
		t.Fatal(err)
	} else if err := EqualForever([]ForeverReport{rep}, back); err != nil {
		t.Fatalf("the object rows do not read back: %v", err)
	}
}

// A coordinate exactly on the halfway point of the three-decimal columns reads back: Deadmines' dock pull at -93.3125
// (entry 657) is written -93.312, and float32(-93.312) sits 0.00050354 yd from it. A unit moved by two thousandths is
// still a mismatch.
func TestForeverRoundTripHalfThousandth(t *testing.T) {
	mk := func(x float32) []ForeverReport {
		return []ForeverReport{{
			Rows:  Rows{Plan: PlanRow{Plan: "t", Map: 36}, Legs: []LegRow{{Plan: "t", Leg: 0, Name: "dock"}}},
			Units: []UnitRow{{Plan: "t", Leg: 0, Seq: 0, Idx: 0, Entry: 657, X: x, Y: -785.65, Z: 27.2112, Role: UnitPack}},
		}}
	}
	want := mk(-93.3125)
	sql := WriteForeverSQL(want)
	if !strings.Contains(sql, "-93.312, -785.650, 27.211,") {
		t.Fatalf("the halfway point is not written -93.312:\n%s", sql)
	}
	back, err := ParseForever(sql)
	if err != nil {
		t.Fatal(err)
	}
	if err := EqualForever(want, back); err != nil {
		t.Fatalf("a coordinate on the columns' halfway point does not read back: %v", err)
	}
	moved := []ForeverReport{{
		Rows:  Rows{Plan: PlanRow{Plan: "t", Map: 36}, Legs: []LegRow{{Plan: "t", Leg: 0, Name: "dock"}}},
		Units: []UnitRow{{Plan: "t", Leg: 0, Seq: 0, Idx: 0, Entry: 657, X: -93.3145, Y: -785.65, Z: 27.2112, Role: UnitPack}},
	}}
	movedBack, err := ParseForever(WriteForeverSQL(moved))
	if err != nil {
		t.Fatal(err)
	}
	if err := EqualForever(want, movedBack); err == nil {
		t.Fatal("a unit moved by two thousandths reads back equal")
	}
}

func TestExportPullAltEntriesForever(t *testing.T) {
	p := parsePlan(t, `{"version":1,"name":"alt_pull","status":"live-checked","map":309,"entrance":{"x":0,"y":0,"z":0},
 "legs":[{"name":"jeklik","to":{"x":10,"y":0,"z":0},
  "pull_groups":[{"entries":[11372,11350],"positions":[{"x":20,"y":0,"z":0},{"x":22,"y":0,"z":0}],"alt_entries":{"forever":{"11372":11371}}}]}]}`)
	rep, err := BuildForever(p, Options{Source: "test"})
	if err != nil {
		t.Fatalf("BuildForever: %v", err)
	}
	var pullRow *StepRow
	for i := range rep.Rows.Steps {
		if rep.Rows.Steps[i].Kind == KindPull {
			pullRow = &rep.Rows.Steps[i]
			break
		}
	}
	if pullRow == nil || fmt.Sprint(pullRow.Entries) != "[11371 11350]" {
		t.Fatalf("forever pull row = %+v; want entries [11371 11350]", pullRow)
	}
	if len(rep.Units) != 2 || rep.Units[0].Entry != 11371 || rep.Units[1].Entry != 11350 {
		t.Fatalf("forever units = %+v; want [11371 11350]", rep.Units)
	}
	turtleRes, err := Build(p, Options{Source: "test"})
	if err != nil {
		t.Fatalf("Build (turtle): %v", err)
	}
	var turtlePull *StepRow
	for i := range turtleRes.Rows.Steps {
		if turtleRes.Rows.Steps[i].Kind == KindPull {
			turtlePull = &turtleRes.Rows.Steps[i]
			break
		}
	}
	if turtlePull == nil || fmt.Sprint(turtlePull.Entries) != "[11372 11350]" {
		t.Fatalf("turtle pull row = %+v; want entries [11372 11350]", turtlePull)
	}
}

func loadZG(t *testing.T) *dungeon.Plan {
	t.Helper()
	p, err := dungeon.Load("../../dungeons/zul_gurub.json")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestForeverZulGurubLeg0: the raid's first leg is the one a Forever check reached, and --last-leg exports exactly it: the leg's
// 16 packs (the ForeverCore pack at pull group 0 in place of the plan's serpent), its radius columns, its boss and its boss row,
// with no leg 1-8 row. The export reads back as it was built.
func TestForeverZulGurubLeg0(t *testing.T) {
	p := loadZG(t)
	if !p.Legs[0].ForeverChecked {
		t.Fatal("zul_gurub leg 0 (high_priestess_jeklik) is the leg remapped on ForeverCore data (#279) and must be forever_checked")
	}
	rep, err := BuildForever(p, Options{LastLeg: "high_priestess_jeklik", Source: "forever-agent dungeons/zul_gurub.json"})
	if err != nil {
		t.Fatalf("BuildForever: %v", err)
	}
	if len(rep.Rows.Legs) != 1 || rep.Rows.Legs[0].Name != "high_priestess_jeklik" || rep.Rows.Legs[0].Leg != 0 {
		t.Fatalf("legs = %+v; want only high_priestess_jeklik as leg 0", rep.Rows.Legs)
	}
	pulls := 0
	for _, s := range rep.Rows.Steps {
		if s.Leg != 0 {
			t.Fatalf("step %d is in leg %d; the export stops after leg 0", s.Seq, s.Leg)
		}
		if s.Kind == KindPull {
			pulls++
		}
	}
	if pulls != len(p.Legs[0].PullGroups) {
		t.Fatalf("%d pull rows; want the leg's %d groups", pulls, len(p.Legs[0].PullGroups))
	}
	// Pull group 0: the ForeverCore serpent (11371) for both plan members, and the widened radius in the row.
	var row *StepRow
	for i := range rep.Rows.Steps {
		if rep.Rows.Steps[i].Kind == KindPull {
			row = &rep.Rows.Steps[i]
			break
		}
	}
	if row == nil {
		t.Fatal("no pull row")
	}
	if fmt.Sprint(row.Entries) != "[11371]" || row.Radius != 11 {
		t.Fatalf("pull group 0 row = entries %v radius %v; want the ForeverCore serpent [11371] and radius 11", row.Entries, row.Radius)
	}
	var units []UnitRow
	for _, u := range rep.Units {
		if u.Seq == row.Seq && u.Role == UnitPack {
			units = append(units, u)
		}
	}
	if len(units) != 2 || units[0].Entry != 11371 || units[1].Entry != 11371 ||
		units[0].X != p.Legs[0].PullGroups[0].Positions[0].X || units[0].Y != p.Legs[0].PullGroups[0].Positions[0].Y {
		t.Fatalf("pull group 0 unit rows = %+v; want the two 11371 pack members at the plan's positions", units)
	}
	if len(rep.Bosses) != 1 || rep.Bosses[0].Entry != 14517 || rep.Bosses[0].Map != 309 {
		t.Fatalf("boss rows = %+v; want Jeklik (14517) on map 309", rep.Bosses)
	}
	if len(rep.Refused) != 0 {
		t.Fatalf("refused fields %v", rep.Refused)
	}
	kindCarried := false
	for _, c := range rep.Carried {
		if c == "kind" {
			kindCarried = true
		}
	}
	if !kindCarried {
		t.Fatal("kind is not carried for the selected raid export")
	}
	sql := WriteForeverSQL([]ForeverReport{rep})
	back, err := ParseForever(sql)
	if err != nil {
		t.Fatalf("the export does not read back: %v", err)
	}
	if err := EqualForever([]ForeverReport{rep}, back); err != nil {
		t.Fatalf("the export does not read back as its rows: %v", err)
	}
}

// TestForeverRaidLegSelection: a raid plan needs --last-leg, and every leg the selection writes must be forever_checked; a leg the
// plan has not remapped refuses the export by name instead of writing rows the server may not have spawns for.
func TestForeverRaidLegSelection(t *testing.T) {
	p := loadZG(t)
	if _, err := BuildForever(p, Options{}); err == nil || !strings.Contains(err.Error(), "--last-leg") {
		t.Fatalf("no selection: err = %v; want a refusal that names --last-leg", err)
	}
	_, err := BuildForever(p, Options{LastLeg: "high_priest_venoxis"})
	if err == nil || !strings.Contains(err.Error(), "leg 1 (high_priest_venoxis)") || !strings.Contains(err.Error(), "forever_checked") {
		t.Fatalf("--last-leg high_priest_venoxis: err = %v; want a refusal of leg 1, not remapped", err)
	}
	if _, err := BuildForever(p, Options{LastLeg: "nowhere"}); err == nil || !strings.Contains(err.Error(), "not a leg of the plan") {
		t.Fatalf("--last-leg nowhere: err = %v; want an unknown-leg refusal", err)
	}
	// A leg that names itself checked is exported; the check is the plan's, so clearing it refuses the export.
	q := *p
	q.Legs = slices.Clone(p.Legs)
	q.Legs[0].ForeverChecked = false
	if _, err := BuildForever(&q, Options{LastLeg: "high_priestess_jeklik"}); err == nil || !strings.Contains(err.Error(), "no leg is remapped") {
		t.Fatalf("no checked leg: err = %v; want a refusal that names forever_checked", err)
	}

	// With the selection, the plan-level raid fields no longer refuse: kind is carried and the raid block is dropped with a
	// note, because the module's plan table has no raid column.
	rp := parsePlan(t, `{"version":1,"name":"raidcave","kind":"raid","status":"live-checked","map":309,
 "entrance":{"x":0,"y":0,"z":0},"raid":{"size":20,"tanks":3,"healers":5,"dps":12},
 "legs":[{"name":"a","forever_checked":true,"to":{"x":1,"y":0,"z":0},
          "pull_groups":[{"entries":[11371],"positions":[{"x":1,"y":0,"z":0}]}]}]}`)
	got, err := BuildForever(rp, Options{LastLeg: "a"})
	if err != nil {
		t.Fatalf("a selected, checked raid leg must export: %v", err)
	}
	if len(got.Refused) != 0 {
		t.Fatalf("refused %v", got.Refused)
	}
	raidDropped := false
	for _, d := range got.Dropped {
		if d.Field == "raid" {
			raidDropped = true
		}
	}
	if !raidDropped {
		t.Fatalf("the raid block is not dropped with a note: %+v", got.Dropped)
	}
}

// TestExportedLegsLastLeg: --last-leg numbers the legs it writes from 0 and leaves the rest out, with the skip rules as before.
func TestExportedLegsLastLeg(t *testing.T) {
	p := parsePlan(t, `{"version":1,"name":"three","status":"live-checked","map":1,"entrance":{"x":0,"y":0,"z":0},
 "legs":[{"name":"a","to":{"x":1,"y":0,"z":0},"pull_groups":[{"entries":[1],"positions":[{"x":1,"y":0,"z":0}]}]},
         {"name":"b","to":{"x":2,"y":0,"z":0},"pull_groups":[{"entries":[2],"positions":[{"x":2,"y":0,"z":0}]}]},
         {"name":"c","to":{"x":3,"y":0,"z":0},"pull_groups":[{"entries":[3],"positions":[{"x":3,"y":0,"z":0}]}]}]}`)
	m := ExportedLegs(p, Options{LastLeg: "b"})
	if len(m) != 2 || m[0] != 0 || m[1] != 1 {
		t.Fatalf("ExportedLegs = %v; want legs 0 and 1", m)
	}
	if _, ok := m[2]; ok {
		t.Fatal("leg 2 is in the map; --last-leg b stops before it")
	}
}

// TestForeverWailingCavernsPatrolsAreTheirOwnSpawns pins the two split Druid of the Fang rows (the single-entry 3840
// groups) to the world export's loop of the spawn each row stands on: the row's position is that spawn's own position in
// the map-43 Forever export, and the patrol block's path is that spawn's creature_movement loop, in order, with the same
// guid in its source. A patrol block copied from another Druid of the Fang would pass a path-shape check but fail this
// one; so would a row moved off its spawn.
func TestForeverWailingCavernsPatrolsAreTheirOwnSpawns(t *testing.T) {
	p, err := dungeon.Load("../../dungeons/wailing_caverns.json")
	if err != nil {
		t.Fatal(err)
	}
	w, _, err := worldspawn.LoadForeverDB("../../tools/dungeongen/testdata/map43-forever", 43)
	if err != nil {
		t.Fatal(err)
	}
	patrols := 0
	for li := range p.Legs {
		for gi := range p.Legs[li].PullGroups {
			g := &p.Legs[li].PullGroups[gi]
			if g.Patrol == nil || len(g.Entries) != 1 || g.Entries[0] != 3840 {
				continue // the plan's other patrols are attached to mixed packs and predate this round
			}
			patrols++
			if len(g.Positions) == 0 {
				t.Fatalf("leg %d (%s) group %d: a patrol with no position to stand on", li, p.Legs[li].Name, gi+1)
			}
			var spawn worldspawn.Spawn
			found := false
			for _, s := range w.Spawns {
				if slices.Contains(g.Patrol.Entries, s.Entry) && planGap(UnitRow{X: g.Positions[0].X, Z: g.Positions[0].Z, Y: g.Positions[0].Y}, s.Pos) <= 0.5 {
					spawn, found = s, true
					break
				}
			}
			if !found {
				t.Fatalf("leg %d (%s) group %d: no spawn of %v at the row's position %.1f %.1f %.1f",
					li, p.Legs[li].Name, gi+1, g.Patrol.Entries, g.Positions[0].X, g.Positions[0].Y, g.Positions[0].Z)
			}
			var loop *worldspawn.Patrol
			for i := range w.Patrols {
				if len(w.Patrols[i].SpawnGUIDs) > 0 && w.Patrols[i].SpawnGUIDs[0] == spawn.GUID {
					loop = &w.Patrols[i]
					break
				}
			}
			if loop == nil {
				t.Fatalf("leg %d (%s) group %d: spawn %d (entry %d) has no waypoint loop in the export", li, p.Legs[li].Name, gi+1, spawn.GUID, spawn.Entry)
			}
			if len(loop.Path) != len(g.Patrol.Path) {
				t.Fatalf("leg %d (%s) group %d: patrol has %d points, spawn %d's loop %d", li, p.Legs[li].Name, gi+1, len(g.Patrol.Path), spawn.GUID, len(loop.Path))
			}
			for i := range loop.Path {
				if d := planGap(UnitRow{X: g.Patrol.Path[i].X, Y: g.Patrol.Path[i].Y, Z: g.Patrol.Path[i].Z}, loop.Path[i]); d > 0.01 {
					t.Errorf("leg %d (%s) group %d: patrol point %d is %.2f yd from spawn %d's waypoint %d (%.3f %.3f %.3f against %.3f %.3f %.3f)",
						li, p.Legs[li].Name, gi+1, i, d, spawn.GUID, i,
						g.Patrol.Path[i].X, g.Patrol.Path[i].Y, g.Patrol.Path[i].Z, loop.Path[i].X, loop.Path[i].Y, loop.Path[i].Z)
				}
			}
			if want := fmt.Sprintf("spawn %d", spawn.GUID); !strings.Contains(g.Patrol.Source, want) {
				t.Errorf("leg %d (%s) group %d: patrol source %q does not name its spawn %d", li, p.Legs[li].Name, gi+1, g.Patrol.Source, spawn.GUID)
			}
		}
	}
	if patrols != 2 {
		t.Errorf("%d split Druid of the Fang patrol rows, want 2", patrols)
	}
}

// foreverSpawnPin is one plan's Forever export as the plan round pins it: the row counts without a navmesh, the unit
// rows by role, and the whole spawn match of every unit row against the map's committed ForeverCore export.
type foreverSpawnPin struct {
	Legs, Steps, Pulls, Moves, Packs, First, Units, Bosses int
	Matched, Near, Optional                                int
	StepsWithRows, OkSteps                                 int
}

// pinForeverSpawnRows exports planName and pins it against the map's ForeverCore spawn export: every unit row must
// take a free spawn of its entry under the module's plan match (5 yd matched, 15 yd near: one spawn per row, nearest
// first), no entry may be optional, and every step with rows must be the module's ok. The rows are checked against
// the committed export so a later plan edit that moves a row off its spawn fails here, not only on a server.
func pinForeverSpawnRows(t *testing.T, planName, spawnsDir string, mapID uint32, want foreverSpawnPin) {
	t.Helper()
	p, err := dungeon.Load("../../dungeons/" + planName + ".json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := BuildForever(p, Options{Source: "test"})
	if err != nil {
		t.Fatalf("refused %v: %v", rep.Refused, err)
	}
	pulls, moves, packs, first := 0, 0, 0, 0
	for _, s := range rep.Rows.Steps {
		switch s.Kind {
		case KindPull:
			pulls++
		case KindMove, KindMoveDirect, KindMoveHopExact:
			moves++
		}
	}
	for _, u := range rep.Units {
		switch u.Role {
		case UnitPack:
			packs++
		case UnitFirst:
			first++
		}
	}
	if len(rep.Rows.Legs) != want.Legs || len(rep.Rows.Steps) != want.Steps || pulls != want.Pulls || moves != want.Moves ||
		packs != want.Packs || first != want.First || len(rep.Units) != want.Units || len(rep.Bosses) != want.Bosses {
		t.Fatalf("rows: %d legs, %d steps (%d pull, %d move), %d pack units, %d first adds, %d unit rows, %d boss rows; want %d, %d (%d, %d), %d, %d, %d, %d",
			len(rep.Rows.Legs), len(rep.Rows.Steps), pulls, moves, packs, first, len(rep.Units), len(rep.Bosses),
			want.Legs, want.Steps, want.Pulls, want.Moves, want.Packs, want.First, want.Units, want.Bosses)
	}

	w, _, err := worldspawn.LoadForeverDB("../../tools/dungeongen/testdata/"+spawnsDir, mapID)
	if err != nil {
		t.Fatal(err)
	}
	matches := matchPlanUnitRowsNear(rep.Units, w.Spawns, planUnitNearYd)
	missing, matched, near, optional := 0, 0, 0, 0
	for _, m := range matches {
		switch m.state {
		case planMatched:
			matched++
		case planNear:
			near++
		case planOptional:
			optional++
		case planMissing:
			missing++
			best := math.Inf(1)
			for _, s := range w.Spawns {
				if s.Entry == m.unit.Entry {
					best = math.Min(best, planUnitDist(m.unit, s))
				}
			}
			t.Errorf("unit leg %d seq %d idx %d (%s entry %d at %.3f %.3f %.3f): no free spawn of the entry within %g yd (nearest %.2f)",
				m.unit.Leg, m.unit.Seq, m.unit.Idx, m.unit.Role, m.unit.Entry, m.unit.X, m.unit.Y, m.unit.Z, planUnitNearYd(m.unit), best)
		}
	}
	if missing != 0 || optional != 0 || matched != want.Matched || near != want.Near {
		t.Errorf("%d unit rows: %d matched, %d near, %d optional, %d missing; want %d matched, %d near, 0 optional, 0 missing",
			len(matches), matched, near, optional, missing, want.Matched, want.Near)
	}
	steps, okSteps, short := planStepTally(matches)
	if short != 0 || steps != want.StepsWithRows || okSteps != want.OkSteps {
		t.Errorf("%d of %d steps are short under the module's rule (%d ok); want %d of %d ok", short, steps, okSteps, want.OkSteps, want.StepsWithRows)
	}
}

// pinForeverGolden pins planName's exported rows byte for byte against its golden file, so a plan edit that is not
// meant to reach the rows (a note, a walk source, a spawn re-anchor already exported) cannot change the migration
// silently.
func pinForeverGolden(t *testing.T, planName string) {
	t.Helper()
	p, err := dungeon.Load("../../dungeons/" + planName + ".json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := BuildForever(p, Options{Source: "forever-agent TESTREV dungeons/" + planName + ".json"})
	if err != nil {
		t.Fatalf("refused %v: %v", rep.Refused, err)
	}
	got := WriteForeverSQL([]ForeverReport{rep})
	want, err := os.ReadFile("testdata/forever/" + planName + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		_, a := firstLineDiff(string(want), got)
		t.Fatalf("the export differs from the golden file at line %d:\n  golden: %q\n  export: %q", a.line, a.want, a.got)
	}
}

// TestForeverStormwindStockadeRowsMatchTheCoreSpawns pins the 2026-12-02 Karrz import batch 1's tactics merge: the
// plan's rows and walk do not change (the fleers list it adds has no column), so the counts stay the 2026-11-24
// batch-1 ones. The spawn match is the whole Forever check: every unit row takes a free map-34 spawn of its entry.
func TestForeverStormwindStockadeRowsMatchTheCoreSpawns(t *testing.T) {
	pinForeverSpawnRows(t, "stormwind_stockade", "map34-forever", 34, foreverSpawnPin{
		Legs: 5, Steps: 44, Pulls: 34, Moves: 5, Packs: 77, First: 8, Units: 90, Bosses: 5,
		Matched: 81, Near: 9, StepsWithRows: 39, OkSteps: 39,
	})
}

func TestForeverStormwindStockadeUnchanged(t *testing.T) { pinForeverGolden(t, "stormwind_stockade") }

// TestForeverScarletCathedralRowsMatchTheCoreSpawns pins the 2026-12-02 Karrz import batch 1: the Turtle-only
// Quartermaster's boss is gone (only the shared plan's 2 bosses remain), the two misplaced rows take their free
// map-189 spawns, and Fairbanks stands exactly on his own spawn 20040039. His first add 4540's nearest Monk spawn is
// 16.1 yd from that point: the add's row is written at the boss's point and cannot move, and the reader searches
// wider there, so role=first is matched in the boss's radius plus 5 yd (35), not the plan match's 15. All 99 unit
// rows match; no step is short.
func TestForeverScarletCathedralRowsMatchTheCoreSpawns(t *testing.T) {
	pinForeverSpawnRows(t, "scarlet_cathedral", "map189-forever", 189, foreverSpawnPin{
		Legs: 2, Steps: 68, Pulls: 53, Moves: 13, Packs: 91, First: 1, Units: 99, Bosses: 2,
		Matched: 97, Near: 2, StepsWithRows: 55, OkSteps: 55,
	})
}

func TestForeverScarletCathedralUnchanged(t *testing.T) { pinForeverGolden(t, "scarlet_cathedral") }

// TestForeverScarletLibraryRowsMatchTheCoreSpawns pins the 2026-12-02 Karrz import batch 1: Brother Wystan 61983 (the
// Turtle-only boss) is gone, and the 5 surplus 4540 rows the map has no monk spawn for (22 rows against the wing's 17
// Monk spawns, all already held by the rows that match exactly) leave their groups, two of which emptied. Every
// remaining row takes a free map-189 spawn of its entry.
func TestForeverScarletLibraryRowsMatchTheCoreSpawns(t *testing.T) {
	pinForeverSpawnRows(t, "scarlet_library", "map189-forever", 189, foreverSpawnPin{
		Legs: 3, Steps: 49, Pulls: 40, Moves: 7, Packs: 73, First: 1, Units: 77, Bosses: 2,
		Matched: 76, Near: 1, StepsWithRows: 42, OkSteps: 42,
	})
}

func TestForeverScarletLibraryUnchanged(t *testing.T) { pinForeverGolden(t, "scarlet_library") }

// TestForeverScarletArmoryRowsMatchTheCoreSpawns pins the 2026-12-02 Karrz import batch 1: Armory Quartermaster
// Daghelm 61982 (the Turtle-only boss) is gone, and the 14 rows that stood in the wing's northern rooms, where the
// map has no spawn of their entry (it has 7 Guardsmen, 4 Protectors, 11 Protectors of the flock's entries and 13
// Myrmidons against the plan's 9, 5, 14 and 16), leave their groups; five groups emptied and went. Every remaining row
// takes a free map-189 spawn of its entry.
func TestForeverScarletArmoryRowsMatchTheCoreSpawns(t *testing.T) {
	pinForeverSpawnRows(t, "scarlet_armory", "map189-forever", 189, foreverSpawnPin{
		Legs: 2, Steps: 40, Pulls: 35, Moves: 4, Packs: 66, First: 0, Units: 74, Bosses: 1,
		Matched: 71, Near: 3, StepsWithRows: 36, OkSteps: 36,
	})
}

func TestForeverScarletArmoryUnchanged(t *testing.T) { pinForeverGolden(t, "scarlet_armory") }

// TestForeverScarletGraveyardRowsMatchTheCoreSpawns pins the 2026-12-05 Karrz import batch 2: the Turtle-only Duke
// Dreadmoore crypt and Scorn's boss-only leg are gone (the core has no map-189 spawn of 61971/61972/14693 and the crypt
// holds no spawn at all), the four crypt-event rows of the Thalnos leg take their spawns at the crypt point, and the
// stairwell packs the run's computed stand could not reach carry approach points. Every remaining row takes a free
// map-189 spawn of its entry under the module's plan match.
func TestForeverScarletGraveyardRowsMatchTheCoreSpawns(t *testing.T) {
	pinForeverSpawnRows(t, "scarlet_graveyard", "map189-forever", 189, foreverSpawnPin{
		Legs: 3, Steps: 48, Pulls: 38, Moves: 8, Packs: 93, First: 1, Units: 97, Bosses: 2,
		Matched: 96, Near: 1, StepsWithRows: 40, OkSteps: 40,
	})
}

func TestForeverScarletGraveyardUnchanged(t *testing.T) { pinForeverGolden(t, "scarlet_graveyard") }

// TestForeverRazorfenKraulRowsMatchTheCoreSpawns pins the 2026-12-05 Karrz import batch 2's row work: the 15 Turtle-only
// units of 62501/62502/62503, the five rotthorn crypt groups and his Turtle boss are gone, the six rows the report
// listed take their free core spawn, and every remaining row takes a free map-47 spawn of its entry. The plan stays
// refused for the walk between the first room and the lower cave (see its forever_status), not for its rows.
func TestForeverRazorfenKraulRowsMatchTheCoreSpawns(t *testing.T) {
	pinForeverSpawnRows(t, "razorfen_kraul", "map47-forever", 47, foreverSpawnPin{
		Legs: 9, Steps: 222, Pulls: 115, Moves: 101, Packs: 167, First: 6, Units: 180, Bosses: 6,
		Matched: 165, Near: 15, StepsWithRows: 121, OkSteps: 121,
	})
}

func TestForeverRazorfenKraulUnchanged(t *testing.T) { pinForeverGolden(t, "razorfen_kraul") }

// TestForeverRazorfenDownsRowsMatchTheCoreSpawns pins the 2026-12-05 Karrz import batch 3: the Turtle-only Death's
// Head room (62676/62677/62678 packs and boss 62679) is gone, the 7353 row stands on its core spawn 20087206, the rare
// 7354 row left its pack (its core spawn is 88 yd away), the duplicate patrol notes the module's one-spawn-per-row
// match cannot place are trimmed, and nine computed stands that failed the run's own walk carry approach points. All
// 210 unit rows take a free map-129 spawn of their entry (207 matched within 5 yd, 3 near within 15) and no step is
// short.
func TestForeverRazorfenDownsRowsMatchTheCoreSpawns(t *testing.T) {
	pinForeverSpawnRows(t, "razorfen_downs", "map129-forever", 129, foreverSpawnPin{
		Legs: 3, Steps: 96, Pulls: 59, Moves: 34, Packs: 200, First: 0, Units: 210, Bosses: 3,
		Matched: 207, Near: 3, StepsWithRows: 62, OkSteps: 62,
	})
}

func TestForeverRazorfenDownsUnchanged(t *testing.T) { pinForeverGolden(t, "razorfen_downs") }

// TestForeverDeadminesRowsMatchTheCoreSpawns pins the same round on map 36: the 8 Defias Companions (3450), the upper
// hall's four Turtle-only packs, the rows on a Turtle-only spawn and the duplicate patrol notes are gone, the hall leg
// folded into gilnid, and five computed stands carry approach points. All 168 unit rows take a free map-36 spawn of
// their entry (161 matched, 7 near) and no step is short.
func TestForeverDeadminesRowsMatchTheCoreSpawns(t *testing.T) {
	pinForeverSpawnRows(t, "deadmines", "map36-forever", 36, foreverSpawnPin{
		Legs: 14, Steps: 171, Pulls: 121, Moves: 32, Packs: 154, First: 4, Units: 168, Bosses: 6,
		Matched: 161, Near: 7, StepsWithRows: 127, OkSteps: 127,
	})
}

func TestForeverDeadminesUnchanged(t *testing.T) { pinForeverGolden(t, "deadmines") }
