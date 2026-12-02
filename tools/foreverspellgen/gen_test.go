package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
	"github.com/pjerra/forever-agent/internal/foreverspells"
	"github.com/pjerra/forever-agent/internal/spells"
)

// testSource is the schema string the test files carry, the only one the committed data may name.
const testSource = "WOWSTATIC_1_60_1_70399"

// classInputs is the join fixture: three mage ranks of Frostbolt on skill line 6 and one rogue
// ability on line 38, with the levels that order the ranks.
func classInputs() Inputs {
	return Inputs{
		Names: map[uint32]string{
			116:  "Frostbolt",
			205:  "Frostbolt",
			837:  "Frostbolt",
			1752: "Sinister Strike",
		},
		Skills: []SkillLineAbility{
			{ID: 10, SkillLine: 6, Spell: 116},
			{ID: 11, SkillLine: 6, Spell: 205},
			{ID: 12, SkillLine: 6, Spell: 837},
			{ID: 13, SkillLine: 38, Spell: 1752},
		},
		Levels: []SpellLevel{
			{Spell: 116, BaseLevel: 4},
			{Spell: 205, BaseLevel: 8},
			{Spell: 837, BaseLevel: 14},
			{Spell: 1752, BaseLevel: 1},
		},
	}
}

func TestBuildClassAndRank(t *testing.T) {
	rows, _, stats, err := Build(classInputs())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("%d rows; want 4", len(rows))
	}
	want := map[uint32]struct {
		class string
		rank  uint8
	}{
		116:  {"mage", 1},
		205:  {"mage", 2},
		837:  {"mage", 3},
		1752: {"rogue", 0},
	}
	for _, s := range rows {
		w := want[s.ID]
		if s.Class != w.class || s.Rank != w.rank {
			t.Errorf("spell %d: class %q rank %d; want %q rank %d", s.ID, s.Class, s.Rank, w.class, w.rank)
		}
	}
	if stats.Classes["mage"] != 3 || stats.Classes["rogue"] != 1 {
		t.Errorf("stats.Classes = %v; want 3 mage and 1 rogue", stats.Classes)
	}
	// The rank order is (level, id), not the ids: with the levels reversed 837 comes first.
	in := classInputs()
	in.Levels = []SpellLevel{
		{Spell: 116, BaseLevel: 14},
		{Spell: 205, BaseLevel: 8},
		{Spell: 837, BaseLevel: 4},
	}
	rows, _, _, err = Build(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range rows {
		if s.ID == 837 && s.Rank != 1 {
			t.Errorf("spell 837 at level 4: rank %d; want 1", s.Rank)
		}
		if s.ID == 116 && s.Rank != 3 {
			t.Errorf("spell 116 at level 14: rank %d; want 3", s.Rank)
		}
	}
}

func TestBuildTwoClasses(t *testing.T) {
	in := Inputs{
		Names: map[uint32]string{100: "Shared"},
		Skills: []SkillLineAbility{
			{ID: 5, SkillLine: 6, Spell: 100},
			{ID: 6, SkillLine: 38, Spell: 100},
		},
	}
	rows, _, stats, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Class != "" {
		t.Fatalf("rows = %+v; want one row with class \"\"", rows)
	}
	if stats.TwoClass != 1 {
		t.Errorf("stats.TwoClass = %d; want 1", stats.TwoClass)
	}
}

func TestBuildCCOnly(t *testing.T) {
	in := Inputs{
		Names: map[uint32]string{118: "Polymorph", 5782: "Fear"},
		Categories: []SpellCategory{
			{Spell: 118, Mechanic: 17},
			{Spell: 5782, Mechanic: 5},
		},
	}
	rows, _, stats, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != 118 || rows[0].Class != "" {
		t.Fatalf("rows = %+v; want only Polymorph with class \"\"", rows)
	}
	if rows[0].Mechanic != 17 {
		t.Errorf("Polymorph mechanic = %d; want 17", rows[0].Mechanic)
	}
	if stats.CConly != 1 {
		t.Errorf("stats.CConly = %d; want 1", stats.CConly)
	}
}

func TestBuildDifficulty(t *testing.T) {
	in := Inputs{
		Names:  map[uint32]string{116: "Frostbolt"},
		Skills: []SkillLineAbility{{ID: 1, SkillLine: 6, Spell: 116}},
		Levels: []SpellLevel{
			{Spell: 116, DifficultyID: 1, BaseLevel: 99},
			{Spell: 116, BaseLevel: 4},
		},
	}
	rows, _, _, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Level != 4 {
		t.Fatalf("rows = %+v; want one row at level 4", rows)
	}
	in.Levels = append(in.Levels, SpellLevel{Spell: 116, BaseLevel: 8})
	if _, _, _, err := Build(in); err == nil {
		t.Error("two DifficultyID 0 rows for one spell were accepted")
	}
}

// metaInputs is the join fixture for the round R1 numbers: an instant melee ability, a bolt with
// a cast time, range, mana cost and duration, a channel, a heal with two effects, and a spell
// whose cast and range indices name no row.
func metaInputs() Inputs {
	return Inputs{
		Names: map[uint32]string{
			116: "Frostbolt", 133: "Fireball", 1752: "Sinister Strike",
			2061: "Flash Heal", 5143: "Arcane Missiles",
		},
		Skills: []SkillLineAbility{
			{ID: 1, SkillLine: 38, Spell: 1752},
			{ID: 2, SkillLine: 6, Spell: 116},
			{ID: 3, SkillLine: 237, Spell: 5143},
			{ID: 4, SkillLine: 613, Spell: 2061},
			{ID: 5, SkillLine: 8, Spell: 133},
		},
		Misc: []SpellMisc{
			{Spell: 1752, Attr0: 0x4, SchoolMask: 1},
			{Spell: 116, Attr0: 0x2, CastingTimeIndex: 11, DurationIndex: 12, RangeIndex: 13, SchoolMask: 16},
			{Spell: 5143, Attr1: 0x4, CastingTimeIndex: 14, RangeIndex: 13, SchoolMask: 64},
			{Spell: 2061, CastingTimeIndex: 15, RangeIndex: 16, SchoolMask: 2},
			{Spell: 133, CastingTimeIndex: 99, RangeIndex: 98, SchoolMask: 4},
		},
		Categories: []SpellCategory{{Spell: 116, Prevention: 1}},
		CastTimes: []SpellCastTime{
			{ID: 11, Base: 2500},
			{ID: 14, Base: -5}, // a negative base is 0
			{ID: 15, Base: 1500},
		},
		Durations: []SpellDuration{{ID: 12, Duration: 8000}},
		Ranges: []SpellRange{
			{ID: 13, Min: [2]float32{0, 5}, Max: [2]float32{30, 35}},
			{ID: 16, Min: [2]float32{0, 0}, Max: [2]float32{40, 40}},
		},
		Powers: []SpellPower{
			{ID: 20, Spell: 116, OrderIndex: 1, ManaCost: 999, PowerCostPct: 99},
			{ID: 21, Spell: 116, OrderIndex: 0, ManaCost: 100, PowerCostPct: 15},
			{ID: 22, Spell: 1752, OrderIndex: 0, PowerType: 1},
		},
		Effects: []SpellEffect{
			{ID: 30, Spell: 2061, EffectIndex: 1, Effect: 0, Aura: 8, Base: 50, Target: 21},
			{ID: 31, Spell: 2061, EffectIndex: 0, Effect: 10, Base: 100, Target: 21},
			{ID: 32, Spell: 5143, EffectIndex: 0, Effect: 6, Aura: 3, Base: 1, Target: 6},
			{ID: 33, Spell: 116, EffectIndex: 3, Effect: 2}, // ignored
		},
		Interrupts: []SpellInterrupt{{Spell: 5143, ChannelInterruptFlags: 8}},
	}
}

func TestBuildMeta(t *testing.T) {
	rows, _, stats, err := Build(metaInputs())
	if err != nil {
		t.Fatal(err)
	}
	byID := map[uint32]foreverspells.Spell{}
	for _, s := range rows {
		byID[s.ID] = s
	}
	if len(rows) != 5 {
		t.Fatalf("%d rows; want 5", len(rows))
	}
	frost, ok := byID[116]
	if !ok {
		t.Fatal("Frostbolt missing")
	}
	if frost.SchoolMask != 16 || frost.Attr0 != 0x2 || frost.Attr1 != 0 || frost.Attr2 != 0 {
		t.Errorf("Frostbolt attributes = school %d attr0 %#x attr1 %#x attr2 %#x", frost.SchoolMask, frost.Attr0, frost.Attr1, frost.Attr2)
	}
	if frost.CastMS != 2500 || frost.DurationMS != 8000 {
		t.Errorf("Frostbolt cast %d duration %d; want 2500 and 8000", frost.CastMS, frost.DurationMS)
	}
	if frost.RangeMin != 0 || frost.RangeMax != 30 || frost.RangeMinFriend != 5 || frost.RangeMaxFriend != 35 {
		t.Errorf("Frostbolt range %v..%v friend %v..%v; want 0..30 and 5..35",
			frost.RangeMin, frost.RangeMax, frost.RangeMinFriend, frost.RangeMaxFriend)
	}
	if frost.Power != 0 || frost.Cost != 100 || frost.CostPct != 15 {
		t.Errorf("Frostbolt power %d cost %d pct %v; want 0, 100 and 15", frost.Power, frost.Cost, frost.CostPct)
	}
	if frost.Prevention != 1 {
		t.Errorf("Frostbolt prevention = %d; want 1", frost.Prevention)
	}
	if len(frost.Effects) != 0 {
		t.Errorf("Frostbolt effects = %+v; index 3 is ignored", frost.Effects)
	}

	melee := byID[1752]
	if melee.CastMS != 0 || melee.DurationMS != 0 || melee.RangeMax != 0 {
		t.Errorf("Sinister Strike cast %d duration %d range max %v; want zeros", melee.CastMS, melee.DurationMS, melee.RangeMax)
	}
	if melee.Power != 1 || melee.Cost != 0 || melee.CostPct != 0 {
		t.Errorf("Sinister Strike power %d cost %d pct %v; want 1, 0 and 0", melee.Power, melee.Cost, melee.CostPct)
	}
	if !melee.Flags().Has(spells.FlagNextSwing) {
		t.Error("Sinister Strike does not report next_swing")
	}

	channel := byID[5143]
	if channel.CastMS != 0 {
		t.Errorf("Arcane Missiles cast %d; a negative base is 0", channel.CastMS)
	}
	if channel.ChannelInterruptFlags != 8 || !channel.Flags().Has(spells.FlagMoveInterrupts) {
		t.Errorf("Arcane Missiles channel flags %#x; want 8 with move_interrupts", channel.ChannelInterruptFlags)
	}
	wantEffect := foreverspells.Effect{Effect: 6, Aura: 3, Base: 1, Target: 6}
	if len(channel.Effects) != 1 || channel.Effects[0] != wantEffect {
		t.Errorf("Arcane Missiles effects = %+v; want [%+v]", channel.Effects, wantEffect)
	}

	heal := byID[2061]
	if heal.CastMS != 1500 || heal.RangeMax != 40 {
		t.Errorf("Flash Heal cast %d range max %v; want 1500 and 40", heal.CastMS, heal.RangeMax)
	}
	if len(heal.Effects) != 2 || heal.Effects[0].Effect != 10 || heal.Effects[1].Aura != 8 {
		t.Errorf("Flash Heal effects = %+v; want effect 10 then aura 8", heal.Effects)
	}
	if !heal.Flags().Has(spells.FlagHeal) {
		t.Error("Flash Heal does not report heal")
	}

	fire := byID[133]
	if fire.CastMS != 0 || fire.RangeMax != 0 {
		t.Errorf("Fireball cast %d range max %v; missing indices are 0", fire.CastMS, fire.RangeMax)
	}

	if stats.PowerExtra != 1 {
		t.Errorf("stats.PowerExtra = %d; want 1", stats.PowerExtra)
	}
	if stats.EffectOver3 != 1 {
		t.Errorf("stats.EffectOver3 = %d; want 1", stats.EffectOver3)
	}
	if stats.CastIndexMissing != 1 {
		t.Errorf("stats.CastIndexMissing = %d; want 1", stats.CastIndexMissing)
	}
	if stats.RangeIndexMissing != 1 {
		t.Errorf("stats.RangeIndexMissing = %d; want 1", stats.RangeIndexMissing)
	}
}

// TestBuildChannelFlagsHighBit: a channel interrupt flag above 2^31 (leaving combat) is a 32-bit
// mask, not a negative number.
func TestBuildChannelFlagsHighBit(t *testing.T) {
	const high = 0x80000008
	in := Inputs{
		Names:      map[uint32]string{5143: "Arcane Missiles"},
		Skills:     []SkillLineAbility{{ID: 1, SkillLine: 237, Spell: 5143}},
		Misc:       []SpellMisc{{Spell: 5143, Attr1: 0x4}},
		Interrupts: []SpellInterrupt{{Spell: 5143, ChannelInterruptFlags: high}},
	}
	rows, _, _, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ChannelInterruptFlags != high {
		t.Fatalf("rows = %+v; want channel flags %#x", rows, high)
	}
	if !rows[0].Flags().Has(spells.FlagMoveInterrupts) {
		t.Error("channel flags 0x80000008 do not report move_interrupts")
	}
}

func TestBuildEffectDuplicate(t *testing.T) {
	in := metaInputs()
	in.Effects = []SpellEffect{
		{ID: 7, Spell: 116, EffectIndex: 1},
		{ID: 8, Spell: 116, EffectIndex: 1},
	}
	_, _, _, err := Build(in)
	if err == nil {
		t.Fatal("two SpellEffect rows for one (spell, index) were accepted")
	}
	for _, id := range []string{"7", "8"} {
		if !strings.Contains(err.Error(), id) {
			t.Errorf("error %q does not name row id %s", err, id)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	rows, names, _, err := Build(classInputs())
	if err != nil {
		t.Fatal(err)
	}
	var spells, nameFile bytes.Buffer
	if err := WriteSpellsTSV(&spells, testSource, rows); err != nil {
		t.Fatal(err)
	}
	if err := WriteNamesTSV(&nameFile, testSource, names); err != nil {
		t.Fatal(err)
	}
	tab, err := foreverspells.Parse(bytes.NewReader(spells.Bytes()), bytes.NewReader(nameFile.Bytes()))
	if err != nil {
		t.Fatalf("Parse of the generator's files: %v\n%s", err, spells.String())
	}
	for _, want := range rows {
		got, ok := tab.Lookup(want.ID)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("Lookup(%d) = %+v, %v; want %+v", want.ID, got, ok, want)
		}
	}
	if got := tab.IDsByName("frostbolt"); len(got) != 3 {
		t.Errorf("IDsByName(frostbolt) = %v; want three ids", got)
	}
	if tab.Source() != testSource {
		t.Errorf("Source = %q; want %q", tab.Source(), testSource)
	}
}

// TestRoundTripMeta writes v2 rows and reads them back: every new field survives, and two writes
// of one row set are byte-identical.
func TestRoundTripMeta(t *testing.T) {
	rows, names, _, err := Build(metaInputs())
	if err != nil {
		t.Fatal(err)
	}
	var first, second, nameFile bytes.Buffer
	if err := WriteSpellsTSV(&first, testSource, rows); err != nil {
		t.Fatal(err)
	}
	if err := WriteSpellsTSV(&second, testSource, rows); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Error("two writes of one row set differ")
	}
	if !bytes.HasPrefix(first.Bytes(), []byte("# forever-spells v2 source="+testSource+"\n")) {
		t.Errorf("the spells file does not start with a v2 header:\n%s", first.String())
	}
	if err := WriteNamesTSV(&nameFile, testSource, names); err != nil {
		t.Fatal(err)
	}
	tab, err := foreverspells.Parse(bytes.NewReader(first.Bytes()), bytes.NewReader(nameFile.Bytes()))
	if err != nil {
		t.Fatalf("Parse of the generator's v2 file: %v\n%s", err, first.String())
	}
	if !tab.HasMeta() {
		t.Error("a parsed v2 table reports no meta")
	}
	for _, want := range rows {
		got, ok := tab.Lookup(want.ID)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("Lookup(%d) = %+v, %v; want %+v", want.ID, got, ok, want)
		}
	}
}

func TestNamesGzipDeterministic(t *testing.T) {
	names := map[uint32]string{116: "Frostbolt", 133: "Fireball", 1752: "Sinister Strike"}
	a, err := gzipNames(testSource, names)
	if err != nil {
		t.Fatal(err)
	}
	b, err := gzipNames(testSource, names)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Error("two gzip writes of one names file differ")
	}
	zr, err := gzip.NewReader(bytes.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	if !zr.ModTime.IsZero() || zr.Name != "" {
		t.Errorf("the header carries ModTime %v and name %q; want neither", zr.ModTime, zr.Name)
	}
	text, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# forever-spell-names v1 source=" + testSource + "\n", "id\tname\n", "1752\tSinister Strike\n"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the names file lacks %q:\n%s", want, text)
		}
	}
}

// writeDB2 writes the smallest WDC5 file with fieldCount plain 32-bit columns and one record. The
// decoders are tested for their layout refusal here, so every value is zero.
func writeDB2(t *testing.T, path string, layout uint32, fieldCount int) {
	t.Helper()
	const headerLen = 204
	recordSize := 4 * fieldCount
	dataStart := headerLen + 40 + 4*fieldCount
	var b bytes.Buffer
	le := binary.LittleEndian
	u16 := func(v uint16) { _ = binary.Write(&b, le, v) }
	u32 := func(v uint32) { _ = binary.Write(&b, le, v) }
	b.WriteString("WDC5")
	u32(5)
	schema := make([]byte, 128)
	copy(schema, testSource)
	b.Write(schema)
	u32(1)                  // record count
	u32(uint32(fieldCount)) // field count
	u32(uint32(recordSize))
	u32(0)      // string table size
	u32(0x1234) // table hash
	u32(layout)
	u32(0) // min id
	u32(0) // max id
	u32(1) // locale
	u16(0x4)
	u16(0)                  // id index: the ids are in the section ID list
	u32(uint32(fieldCount)) // total fields
	u32(0)                  // packed data offset
	u32(0)                  // parent lookups
	u32(0)                  // column meta size: every column plain
	u32(0)                  // common data size
	u32(0)                  // pallet data size
	u32(1)                  // section count
	_ = binary.Write(&b, le, uint64(0))
	u32(uint32(dataStart)) // the section's file offset
	u32(1)                 // the section's record count
	u32(0)                 // string table size
	u32(0)                 // offset records end
	u32(4)                 // id list size
	u32(0)                 // relationship data
	u32(0)                 // offset map id count
	u32(0)                 // copy table count
	for i := range fieldCount {
		u16(0) // 32 bits wide
		u16(uint16(4 * i))
	}
	if b.Len() != dataStart {
		t.Fatalf("the header blocks end at %d, the data starts at %d", b.Len(), dataStart)
	}
	b.Write(make([]byte, recordSize))
	u32(1) // the record's id
	if b.Len() != dataStart+recordSize+4 {
		t.Fatalf("wrote %d bytes; want %d", b.Len(), dataStart+recordSize+4)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDecodersCheckLayout(t *testing.T) {
	cases := []struct {
		table  string
		layout uint32
		fields int
		decode func(*db2.File) error
	}{
		{"SpellName", spellNameLayout, spellNameFields, func(f *db2.File) error {
			_, _, err := decodeNames(f)
			return err
		}},
		{"SkillLineAbility", skillLineAbilityLayout, skillLineAbilityFields, func(f *db2.File) error {
			_, _, err := decodeSkills(f)
			return err
		}},
		{"SpellLevels", spellLevelsLayout, spellLevelsFields, func(f *db2.File) error {
			_, _, err := decodeLevels(f)
			return err
		}},
		{"SpellCooldowns", spellCooldownsLayout, spellCooldownsFields, func(f *db2.File) error {
			_, _, err := decodeCooldowns(f)
			return err
		}},
		{"SpellCategories", spellCategoriesLayout, spellCategoriesFields, func(f *db2.File) error {
			_, _, err := decodeCategories(f)
			return err
		}},
		{"SpellMisc", spellMiscLayout, spellMiscFields, func(f *db2.File) error {
			_, _, err := decodeMisc(f)
			return err
		}},
		{"SpellCastTimes", spellCastTimesLayout, spellCastTimesFields, func(f *db2.File) error {
			_, _, err := decodeCastTimes(f)
			return err
		}},
		{"SpellDuration", spellDurationLayout, spellDurationFields, func(f *db2.File) error {
			_, _, err := decodeDurations(f)
			return err
		}},
		{"SpellRange", spellRangeLayout, spellRangeFields, func(f *db2.File) error {
			_, _, err := decodeRanges(f)
			return err
		}},
		{"SpellPower", spellPowerLayout, spellPowerFields, func(f *db2.File) error {
			_, _, err := decodePowers(f)
			return err
		}},
		{"SpellEffect", spellEffectLayout, spellEffectFields, func(f *db2.File) error {
			_, _, err := decodeEffects(f)
			return err
		}},
		{"SpellInterrupts", spellInterruptsLayout, spellInterruptsFields, func(f *db2.File) error {
			_, _, err := decodeInterrupts(f)
			return err
		}},
	}
	for _, c := range cases {
		variants := []struct {
			name   string
			layout uint32
			fields int
		}{
			{"layout", c.layout ^ 0xffffffff, c.fields},
			{"fields", c.layout, c.fields + 1},
		}
		for _, v := range variants {
			t.Run(c.table+"/"+v.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), c.table+".db2")
				writeDB2(t, path, v.layout, v.fields)
				f, err := db2.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				err = c.decode(f)
				if err == nil || !strings.Contains(err.Error(), c.table) {
					t.Errorf("decode = %v; want a layout error naming %s", err, c.table)
				}
			})
		}
	}
}

func TestPublishFailureKeepsOldPair(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "spells.tsv"), []byte("old-spells"), 0o644)
	os.WriteFile(filepath.Join(dir, "names.tsv.gz"), []byte("old-names"), 0o644)
	// A directory squats on the second temp name, so its write fails after the first succeeded.
	os.Mkdir(filepath.Join(dir, "names.tsv.gz.tmp"), 0o755)
	err := publish(dir, map[string][]byte{"spells.tsv": []byte("new"), "names.tsv.gz": []byte("new")})
	if err == nil {
		t.Fatal("expected an error")
	}
	for f, want := range map[string]string{"spells.tsv": "old-spells", "names.tsv.gz": "old-names"} {
		got, _ := os.ReadFile(filepath.Join(dir, f))
		if string(got) != want {
			t.Errorf("%s = %q, want %q", f, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "spells.tsv.tmp")); err == nil {
		t.Error("temp file left behind")
	}
}
