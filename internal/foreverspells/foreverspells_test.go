package foreverspells

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/spells"
)

func loadTestdata(t *testing.T) *Table {
	t.Helper()
	tab, err := Load(os.DirFS("testdata"))
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

func TestParseTestdata(t *testing.T) {
	tab := loadTestdata(t)
	if !tab.Loaded() {
		t.Error("a loaded table reports not loaded")
	}
	if got := tab.Source(); got != "WOWSTATIC_1_60_1_70399" {
		t.Errorf("Source = %q", got)
	}
	s, ok := tab.Lookup(205)
	if !ok || s.Name != "Frostbolt" || s.Class != "mage" || s.Rank != 2 || s.Level != 8 || s.SkillLine != 6 {
		t.Errorf("Lookup(205) = %+v, %v", s, ok)
	}
	if got := tab.IDsByName("frostbolt"); !reflect.DeepEqual(got, []uint32{116, 205, 837}) {
		t.Errorf("IDsByName(frostbolt) = %v", got)
	}
	if got := tab.ClassOf(1752); got != "rogue" {
		t.Errorf("ClassOf(1752) = %q", got)
	}
	if lvl, ok := tab.FirstRankLevel("Frostbolt"); !ok || lvl != 4 {
		t.Errorf("FirstRankLevel(Frostbolt) = %d, %v", lvl, ok)
	}
	if got := tab.Name(133); got != "Fireball" {
		t.Errorf("Name(133) = %q; 133 is only in names.tsv", got)
	}
	if _, ok := tab.Lookup(133); ok {
		t.Error("an id only in names.tsv parses as a spell row")
	}
	if !tab.HasName("Taunt") || tab.HasName("No Such Spell") {
		t.Error("HasName is wrong")
	}
	if s, ok := tab.Lookup(118); !ok || s.Mechanic != 17 {
		t.Errorf("Lookup(118) = %+v, %v; Polymorph is mechanic 17", s, ok)
	}
}

// TestRankKeptAsStored parses rows whose stored ranks run against id order (837 is stored rank 1,
// 116 stored rank 2): parse must keep the stored rank, never compute it from id order.
func TestRankKeptAsStored(t *testing.T) {
	const head = "# forever-spells v1 source=WOWSTATIC_1_60_1_70399\n" +
		"id\tname\tclass\tskill_line\trank\tlevel\trecovery_ms\tcategory_recovery_ms\tcategory\tgcd_ms\tgcd_category\tmechanic\tdispel\tattr0\n"
	spells := head +
		"116\tFrostbolt\tmage\t6\t2\t4\t0\t0\t0\t1500\t133\t0\t1\t0\n" +
		"837\tFrostbolt\tmage\t6\t1\t14\t0\t0\t0\t1500\t133\t0\t1\t0\n"
	names := "# forever-spell-names v1 source=WOWSTATIC_1_60_1_70399\nid\tname\n116\tFrostbolt\n837\tFrostbolt\n"
	tab, err := Parse(strings.NewReader(spells), strings.NewReader(names))
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := tab.Lookup(837); !ok || s.Rank != 1 {
		t.Errorf("Lookup(837) = %+v, %v; the stored rank 1 must be kept, not id order", s, ok)
	}
	if s, ok := tab.Lookup(116); !ok || s.Rank != 2 {
		t.Errorf("Lookup(116) = %+v, %v; the stored rank 2 must be kept, not id order", s, ok)
	}
}

func TestDefaultEmpty(t *testing.T) {
	var tab *Table
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("Default panics: %v", r)
			}
		}()
		tab = Default()
	}()
	// The test reads the embed FS instead of hard-coding false: true after L1 commits the data.
	_, err := embeddedData.Open("data/spells.tsv")
	if want := err == nil; tab.Loaded() != want {
		t.Errorf("Loaded = %v, the embedded FS holds data/spells.tsv: %v", tab.Loaded(), want)
	}
}

func TestParseErrors(t *testing.T) {
	const (
		spellsHead = "# forever-spells v1 source=WOWSTATIC_1_60_1_70399\n" +
			"id\tname\tclass\tskill_line\trank\tlevel\trecovery_ms\tcategory_recovery_ms\tcategory\tgcd_ms\tgcd_category\tmechanic\tdispel\tattr0\n"
		// namesRow is a valid names body line: cases replace it so every bad row stays line 3.
		namesHead = "# forever-spell-names v1 source=WOWSTATIC_1_60_1_70399\nid\tname\n"
		namesRow  = "116\tFrostbolt\n"
		goodRow   = "116\tFrostbolt\tmage\t6\t1\t4\t0\t0\t0\t1500\t133\t0\t1\t0\n"
	)
	cases := []struct {
		name   string
		spells string
		names  string
		want   string // a fragment of the error
	}{
		{"spells field count", spellsHead + "116\tFrostbolt\tmage\n", namesHead + namesRow, "spells.tsv: line 3"},
		{"number out of range", spellsHead + strings.Replace(goodRow, "\t1\t4\t", "\t256\t4\t", 1), namesHead + namesRow, "spells.tsv: line 3"},
		{"id twice", spellsHead + goodRow + goodRow, namesHead + namesRow, "spells.tsv: line 4"},
		{"bad class", spellsHead + strings.Replace(goodRow, "\tmage\t", "\tdeathknight\t", 1), namesHead + namesRow, "spells.tsv: line 3"},
		{"empty name", spellsHead + strings.Replace(goodRow, "\tFrostbolt\t", "\t\t", 1), namesHead + namesRow, "spells.tsv: line 3"},
		{"bad spells header", "# bogus\n", namesHead + namesRow, "spells.tsv: line 1"},
		{"bad spells columns", spellsHead[:strings.Index(spellsHead, "\n")+1] + "id\tname\n" + goodRow, namesHead + namesRow, "spells.tsv: line 2"},
		{"rows out of order", spellsHead + strings.Replace(goodRow, "116\t", "205\t", 1) + goodRow, namesHead + namesRow, "spells.tsv: line 4"},
		{"names field count", spellsHead + goodRow, namesHead + "117\n", "names.tsv: line 3"},
		{"names id twice", spellsHead + goodRow, namesHead + namesRow + "116\tFrostbolt\n", "names.tsv: line 4"},
		{"names out of order", spellsHead + goodRow, namesHead + "205\tFrostbolt\n116\tFrostbolt\n", "names.tsv: line 4"},
		{"names number out of range", spellsHead + goodRow, namesHead + "4294967296\tBig\n", "names.tsv: line 3"},
		{"sources differ", spellsHead + goodRow, "# forever-spell-names v1 source=WOWSTATIC_0_0_0_0\nid\tname\n116\tFrostbolt\n", "names.tsv: line 1"},
		{"bad names header", spellsHead + goodRow, "# bogus\n", "names.tsv: line 1"},
	}
	for _, c := range cases {
		if _, err := Parse(strings.NewReader(c.spells), strings.NewReader(c.names)); err == nil {
			t.Errorf("%s: accepted", c.name)
		} else if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not mention %q", c.name, err, c.want)
		}
	}
}

func loadV2Testdata(t *testing.T) *Table {
	t.Helper()
	tab, err := Load(os.DirFS("testdata/v2"))
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

// TestParseV1HasNoMeta: the v1 rows carry only the first columns, so HasMeta is false there.
func TestParseV1HasNoMeta(t *testing.T) {
	tab := loadTestdata(t)
	if tab.HasMeta() {
		t.Error("a v1 table reports meta")
	}
	if s, _ := tab.Lookup(116); s.CastMS != 0 || s.Power != 0 || s.Effects != nil {
		t.Errorf("Lookup(116) = %+v; a v1 row has every new field zero", s)
	}
}

func TestParseV2(t *testing.T) {
	tab := loadV2Testdata(t)
	if !tab.HasMeta() {
		t.Fatal("a v2 table reports no meta")
	}
	if got := tab.Source(); got != "WOWSTATIC_1_60_1_70399" {
		t.Errorf("Source = %q", got)
	}
	frost, ok := tab.Lookup(116)
	if !ok {
		t.Fatal("Frostbolt missing")
	}
	if frost.SchoolMask != 16 || frost.CastMS != 2500 || frost.Cost != 100 || frost.CostPct != 15 {
		t.Errorf("Lookup(116) = %+v; want school 16, cast 2500, cost 100, pct 15", frost)
	}
	if frost.RangeMax != 30 || frost.RangeMinFriend != 0 || frost.RangeMaxFriend != 30 {
		t.Errorf("Lookup(116) range = %v..%v friend %v..%v", frost.RangeMin, frost.RangeMax, frost.RangeMinFriend, frost.RangeMaxFriend)
	}
	if want := []Effect{{Effect: 2, Aura: 0, Base: 100, Target: 6, Mechanic: 0}}; !reflect.DeepEqual(frost.Effects, want) {
		t.Errorf("Lookup(116) effects = %+v; want %+v", frost.Effects, want)
	}
	melee, _ := tab.Lookup(1752)
	if melee.Attr0 != 0x4 || melee.Power != 1 || melee.Effects != nil {
		t.Errorf("Lookup(1752) = %+v; want attr0 4, power 1, no effects", melee)
	}
	if !melee.Flags().Has(spells.FlagNextSwing) {
		t.Error("Sinister Strike does not report next_swing")
	}
	channel, _ := tab.Lookup(5143)
	if channel.Attr1 != 0x4 || channel.ChannelInterruptFlags != 8 {
		t.Errorf("Lookup(5143) = %+v; want attr1 4 and channel flags 8", channel)
	}
	if got := channel.Flags(); !got.Has(spells.FlagChanneled | spells.FlagMoveInterrupts) {
		t.Errorf("Arcane Missiles flags = %v; want channeled and move_interrupts", got.Names())
	}
	if got := frost.Flags(); !got.Has(spells.FlagDamage) {
		t.Errorf("Frostbolt flags = %v; want damage", got.Names())
	}
	polymorph, ok := tab.Lookup(118)
	if !ok || polymorph.DurationMS != -1 {
		t.Errorf("Lookup(118) = %+v, %v; want duration -1", polymorph, ok)
	}
}

// TestLookupCopiesEffects: editing a looked-up effect must not change the table's row, so two
// lookups of one id always see the loaded effects.
func TestLookupCopiesEffects(t *testing.T) {
	tab := loadV2Testdata(t)
	first, ok := tab.Lookup(118)
	if !ok || len(first.Effects) == 0 {
		t.Fatal("Polymorph has no effects")
	}
	want := first.Effects[0]
	first.Effects[0].Base = -999
	if again, _ := tab.Lookup(118); again.Effects[0] != want {
		t.Errorf("a second Lookup(118) reads the edited effect %+v; want %+v", again.Effects[0], want)
	}
}

// TestParseV2ColumnCount: a v2 row must carry all 30 columns; 29 is an error naming the line.
func TestParseV2ColumnCount(t *testing.T) {
	head := "# forever-spells v2 source=WOWSTATIC_1_60_1_70399\n" + spellsColumnsV2 + "\n"
	short := strings.Join(strings.Split(frostV2Row, "\t")[:29], "\t")
	names := "# forever-spell-names v1 source=WOWSTATIC_1_60_1_70399\nid\tname\n116\tFrostbolt\n"
	if _, err := Parse(strings.NewReader(head+short+"\n"), strings.NewReader(names)); err == nil {
		t.Error("a 29-column v2 row was accepted")
	} else if !strings.Contains(err.Error(), "spells.tsv: line 3") {
		t.Errorf("error %q does not name line 3", err)
	}
}

// TestParseV2BadNumbers: each malformed v2 number or effects column is a clean error naming the
// line and the column.
func TestParseV2BadNumbers(t *testing.T) {
	names := "# forever-spell-names v1 source=WOWSTATIC_1_60_1_70399\nid\tname\n116\tFrostbolt\n"
	head := "# forever-spells v2 source=WOWSTATIC_1_60_1_70399\n" + spellsColumnsV2 + "\n"
	withColumn := func(i int, value string) string {
		fs := strings.Split(frostV2Row, "\t")
		fs[i] = value
		return strings.Join(fs, "\t")
	}
	cases := []struct {
		name   string
		column int
		value  string
		want   string
	}{
		{"non-numeric school", 14, "x", "school_mask"},
		{"school out of range", 14, "256", "school_mask"},
		{"non-numeric range", 19, "far", "range_min"},
		{"non-numeric power", 23, "mana", "power"},
		{"power out of range", 23, "128", "power"},
		{"too many effects", 29, "2:0:1:6:0,2:0:1:6:0,2:0:1:6:0,2:0:1:6:0", "effects"},
		{"effect group field count", 29, "2:0:1:6", "effects"},
		{"empty effects", 29, "", "effects"},
	}
	for _, c := range cases {
		_, err := Parse(strings.NewReader(head+withColumn(c.column, c.value)+"\n"), strings.NewReader(names))
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if !strings.Contains(err.Error(), "spells.tsv: line 3") {
			t.Errorf("%s: error %q does not name line 3", c.name, err)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not name %q", c.name, err, c.want)
		}
	}
}

// frostV2Row is one valid v2 row, in the writer's column order.
const frostV2Row = "116\tFrostbolt\tmage\t6\t1\t4\t0\t0\t0\t1500\t133\t0\t1\t0\t16\t0\t0\t2500\t0\t0\t30\t0\t30\t0\t100\t15\t0\t0\t0\t2:0:100:6:0"

// TestFlags checks every flag rule from the Spell fields: one positive and one negative case each.
func TestFlags(t *testing.T) {
	cases := []struct {
		name  string
		spell Spell
		want  spells.Flags
	}{
		{"none", Spell{}, 0},
		{"passive", Spell{Attr0: 0x40}, spells.FlagPassive},
		{"passive off", Spell{Attr0: 0x80}, 0},
		{"ranged", Spell{Attr0: 0x2}, spells.FlagRanged},
		{"ranged off", Spell{Attr0: 0x1}, 0},
		{"next swing no damage", Spell{Attr0: 0x4}, spells.FlagNextSwing},
		{"next swing", Spell{Attr0: 0x400}, spells.FlagNextSwing},
		{"next swing off", Spell{Attr0: 0x8}, 0},
		{"channeled", Spell{Attr1: 0x4}, spells.FlagChanneled},
		{"self channeled", Spell{Attr1: 0x40}, spells.FlagChanneled},
		{"channeled off", Spell{Attr1: 0x8}, 0},
		{"combo damage", Spell{Attr1: 0x100000}, spells.FlagComboPoints},
		{"combo duration", Spell{Attr1: 0x400000}, spells.FlagComboPoints},
		{"combo off", Spell{Attr1: 0x200000}, 0},
		{"harmful debuff attribute", Spell{Attr0: 0x04000000}, spells.FlagHarmful},
		{"harmful off", Spell{Attr0: 0x08000000}, 0},
		{"enemy target is not harmful", Spell{Effects: []Effect{{Effect: 2, Target: 6}}}, spells.FlagDamage},
		{"not in combat", Spell{Attr0: 0x10000000}, spells.FlagNotInCombat},
		{"not in combat off", Spell{Attr0: 0x20000000}, 0},
		{"stealth only", Spell{Attr0: 0x20000}, spells.FlagStealthOnly},
		{"stealth only off", Spell{Attr0: 0x10000}, 0},
		{"move interrupts cast", Spell{InterruptFlags: 1}, spells.FlagMoveInterrupts},
		{"move interrupts channel", Spell{ChannelInterruptFlags: 8}, spells.FlagMoveInterrupts},
		{"move interrupts off", Spell{InterruptFlags: 0x2}, 0},
		{"interruptible by channel damage", Spell{ChannelInterruptFlags: 0x2}, spells.FlagInterruptible},
		{"interruptible by channel entering combat", Spell{ChannelInterruptFlags: 0x10000000}, spells.FlagInterruptible},
		{"interruptible by damage cancels", Spell{InterruptFlags: 0x400}, spells.FlagInterruptible},
		{"interruptible by silence", Spell{Prevention: 1}, spells.FlagInterruptible},
		{"stun is not an interrupt", Spell{InterruptFlags: 0x4}, 0},
		{"channel action is not an interrupt", Spell{ChannelInterruptFlags: 0x4}, 0},
		{"pacify is not interruptible", Spell{Prevention: 2}, 0},
		{"interruptible off", Spell{InterruptFlags: 0x2}, 0},
		{"auto repeat", Spell{Attr2: 0x20}, spells.FlagAutoRepeat},
		{"auto repeat off", Spell{Attr2: 0x10}, 0},
		{"cooldown on fade", Spell{Attr0: 0x02000000}, spells.FlagCooldownOnFade},
		{"cooldown on fade off", Spell{Attr0: 0x01000000}, 0},
		{"damage effect", Spell{Effects: []Effect{{Effect: 2}}}, spells.FlagDamage},
		{"damage effect leech", Spell{Effects: []Effect{{Effect: 9}}}, spells.FlagDamage},
		{"damage effect weapon", Spell{Effects: []Effect{{Effect: 17}}}, spells.FlagDamage},
		{"damage effect percent", Spell{Effects: []Effect{{Effect: 31}}}, spells.FlagDamage},
		{"damage effect normal", Spell{Effects: []Effect{{Effect: 58}}}, spells.FlagDamage},
		{"damage effect normalized", Spell{Effects: []Effect{{Effect: 121}}}, spells.FlagDamage},
		{"heal effect", Spell{Effects: []Effect{{Effect: 10}}}, spells.FlagHeal},
		{"heal max health", Spell{Effects: []Effect{{Effect: 67}}}, spells.FlagHeal},
		{"heal mechanical", Spell{Effects: []Effect{{Effect: 75}}}, spells.FlagHeal},
		{"heal off", Spell{Effects: []Effect{{Effect: 2}}}, spells.FlagDamage},
		{"aura", Spell{Effects: []Effect{{Effect: 6}}}, spells.FlagAura},
		{"aura persistent area", Spell{Effects: []Effect{{Effect: 27}}}, spells.FlagAura},
		{"aura party", Spell{Effects: []Effect{{Effect: 35}}}, spells.FlagAura},
		{"aura raid", Spell{Effects: []Effect{{Effect: 65}}}, spells.FlagAura},
		{"aura friend", Spell{Effects: []Effect{{Effect: 128}}}, spells.FlagAura},
		{"aura enemy", Spell{Effects: []Effect{{Effect: 129}}}, spells.FlagAura},
		{"aura owner", Spell{Effects: []Effect{{Effect: 143}}}, spells.FlagAura},
		{"play music is not an aura", Spell{Effects: []Effect{{Effect: 132}}}, 0},
		{"unlearn specialization is not an aura", Spell{Effects: []Effect{{Effect: 133}}}, 0},
		{"aura off", Spell{Effects: []Effect{{Effect: 2, Aura: 3}}}, spells.FlagDamage},
		{"damage aura", Spell{Effects: []Effect{{Effect: 6, Aura: 3}}}, spells.FlagAura | spells.FlagDamage},
		{"damage aura leech", Spell{Effects: []Effect{{Effect: 6, Aura: 53}}}, spells.FlagAura | spells.FlagDamage},
		{"damage aura percent", Spell{Effects: []Effect{{Effect: 6, Aura: 89}}}, spells.FlagAura | spells.FlagDamage},
		{"damage aura on persistent area aura", Spell{Effects: []Effect{{Effect: 27, Aura: 3}}}, spells.FlagAura | spells.FlagDamage},
		{"heal aura", Spell{Effects: []Effect{{Effect: 6, Aura: 8}}}, spells.FlagAura | spells.FlagHeal},
		{"heal aura health", Spell{Effects: []Effect{{Effect: 6, Aura: 20}}}, spells.FlagAura | spells.FlagHeal},
		{"dispel", Spell{Effects: []Effect{{Effect: 38}}}, spells.FlagDispel},
		{"dispel mechanic", Spell{Effects: []Effect{{Effect: 108}}}, spells.FlagDispel},
		{"dispel off", Spell{Effects: []Effect{{Effect: 6}}}, spells.FlagAura},
		{"interrupt", Spell{Effects: []Effect{{Effect: 68}}}, spells.FlagInterrupt},
		{"interrupt off", Spell{Effects: []Effect{{Effect: 69}}}, 0},
		{"resurrect", Spell{Effects: []Effect{{Effect: 18}}}, spells.FlagResurrect},
		{"resurrect new", Spell{Effects: []Effect{{Effect: 329}}}, spells.FlagResurrect},
		{"resurrect off (113 is cancel conversation)", Spell{Effects: []Effect{{Effect: 113}}}, 0},
		{"energize", Spell{Effects: []Effect{{Effect: 30}}}, spells.FlagEnergize},
		{"energize off", Spell{Effects: []Effect{{Effect: 29}}}, 0},
		{"taunt", Spell{Effects: []Effect{{Effect: 114}}}, spells.FlagTaunt},
		{"taunt aura", Spell{Effects: []Effect{{Effect: 6, Aura: 11}}}, spells.FlagAura | spells.FlagTaunt},
		{"taunt off", Spell{Effects: []Effect{{Effect: 11}}}, 0},
	}
	for _, c := range cases {
		if got := c.spell.Flags(); got != c.want {
			t.Errorf("%s: Flags() = %v; want %v", c.name, got.Names(), c.want.Names())
		}
	}
}
