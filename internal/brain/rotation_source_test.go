package brain

import (
	"strings"
	"testing"
)

// testSource is a spell source that names each spell's class, like the Forever table.
type testSource struct {
	names map[string][]uint32
	rows  map[uint32]SpellRow
}

func (s *testSource) Name(id uint32) string {
	for name, ids := range s.names {
		for _, have := range ids {
			if have == id {
				return name
			}
		}
	}
	return ""
}

func (s *testSource) IDsByName(name string) []uint32 { return s.names[name] }

func (s *testSource) Lookup(id uint32) (SpellRow, bool) {
	row, ok := s.rows[id]
	return row, ok
}

// classedSource is a small Forever-shaped table: one mage spell in three ranks, one warrior spell, a
// row with no class word (the Turtle table's shape, which the class check must not read as another
// class), and two names two classes share.
func classedSource() *testSource {
	return &testSource{
		names: map[string][]uint32{
			"Frostbolt":     {116, 205, 837},
			"Heroic Strike": {78},
			"Taunt":         {355},
			"Cure Poison":   {526, 8946},
			"Lacerate":      {24118, 24119, 414647, 1328617, 1328616},
		},
		rows: map[uint32]SpellRow{
			116: {Rank: 1, Level: 4, Class: "mage"},
			205: {Rank: 2, Level: 8, Class: "mage"},
			837: {Rank: 3, Level: 14, Class: "mage"},
			78:  {Rank: 1, Level: 1, Class: "warrior"},
			355: {Rank: 0, Level: 10},
			// Cure Poison: the shaman one is a single spell at 16, the druid one at 14.
			526:  {Rank: 0, Level: 16, Class: "shaman"},
			8946: {Rank: 0, Level: 14, Class: "druid"},
			// Lacerate: two ranks for a hunter, three for a druid.
			24118:   {Rank: 1, Level: 30, Class: "hunter"},
			24119:   {Rank: 2, Level: 40, Class: "hunter"},
			414647:  {Rank: 1, Level: 1, Class: "druid"},
			1328617: {Rank: 2, Level: 25, Class: "druid"},
			1328616: {Rank: 3, Level: 34, Class: "druid"},
		},
	}
}

// TestValidateWithASpellSource: the checks read the source they are given, and a source that names
// the class of its spells refuses another class's spell (the Turtle table has no class column and
// says nothing there).
func TestValidateWithASpellSource(t *testing.T) {
	src := classedSource()
	if _, err := ParseRotationWith(rot("src_good", `{"id":"bolt","spell":"Frostbolt","level":4}`), src); err != nil {
		t.Fatalf("a Frostbolt rotation: %v", err)
	}
	// The source, not the Turtle table, is what is read: a name only it holds passes here and fails there.
	src.names["Arcane Zap"] = []uint32{4242}
	src.rows[4242] = SpellRow{Rank: 0, Level: 1, Class: "mage"}
	only := []byte(`{"version":1,"name":"src_only","class":"mage","replaces":["mage_frost"],"priorities":[{"id":"zap","spell":"Arcane Zap","level":1}]}`)
	if _, err := ParseRotationWith(only, src); err != nil {
		t.Fatalf("a spell only the source holds: %v", err)
	}
	if _, err := ParseRotation(only); err == nil || !strings.Contains(err.Error(), "no spell is named") {
		t.Fatalf("the Turtle table read a name it does not hold: %v", err)
	}
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"wrong class":            {rot("src_class", `{"id":"strike","spell":"Heroic Strike","level":1}`), "a warrior spell, and the file is for a mage"},
		"wrong class by id":      {[]byte(`{"version":1,"name":"src_class_id","class":"mage","replaces":["mage_frost"],"priorities":[{"id":"strike","spell_id":78}]}`), "a warrior spell, and the file is for a mage"},
		"unknown spell":          {rot("src_unknown", `{"id":"zap","spell":"Arcane Zap II","level":1}`), "no spell is named"},
		"rank not in the source": {rot("src_rank", `{"id":"bolt","spell":"Frostbolt","level":4,"rank":4}`), "no rank 4"},
		"level not in the source": {rot("src_level", `{"id":"bolt","spell":"Frostbolt","level":6}`),
			"the first rank is learned at level [4]"},
	} {
		_, err := ParseRotationWith(c.data, src)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// A row with no class word has no class to compare: the check stays silent.
	if _, err := ParseRotationWith(rot("src_classless", `{"id":"taunt","spell":"Taunt","level":10}`), src); err != nil {
		t.Fatalf("a row without a class: %v", err)
	}
	// A name two classes share keeps only the file's own chain: its own ranks and levels, never another class's.
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"another class's chain": {[]byte(`{"version":1,"name":"src_shared_level","class":"druid","replaces":["druid_cat"],"priorities":[{"id":"cure","spell":"Cure Poison","level":16}]}`),
			"learned at level [14]"},
		"another class's rank": {[]byte(`{"version":1,"name":"src_shared_rank","class":"hunter","replaces":["hunter_marksman"],"priorities":[{"id":"lac","spell":"Lacerate","level":30,"rank":3}]}`),
			"no rank 3"},
		"an explicit id of another class": {[]byte(`{"version":1,"name":"src_id_class","class":"druid","replaces":["druid_cat"],"priorities":[{"id":"cure","spell_id":526}]}`),
			"a shaman spell, and the file is for a druid"},
		"an explicit id's own level": {[]byte(`{"version":1,"name":"src_pin_level","class":"druid","replaces":["druid_cat"],"priorities":[{"id":"cure","spell_id":8946,"level":16}]}`),
			"learned at level [14]"},
	} {
		_, err := ParseRotationWith([]byte(c.data), src)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	for name, data := range map[string][]byte{
		"the class's own rank":        []byte(`{"version":1,"name":"src_own_rank","class":"druid","replaces":["druid_cat"],"priorities":[{"id":"lac","spell":"Lacerate","level":1,"rank":3}]}`),
		"the class's own level":       []byte(`{"version":1,"name":"src_own_level","class":"druid","replaces":["druid_cat"],"priorities":[{"id":"cure","spell":"Cure Poison","level":14}]}`),
		"an explicit id of its class": []byte(`{"version":1,"name":"src_own_id","class":"druid","replaces":["druid_cat"],"priorities":[{"id":"cure","spell_id":8946}]}`),
	} {
		if _, err := ParseRotationWith(data, src); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A warrior file naming a warrior spell passes: the spell's class and the file's agree.
	warrior := []byte(`{"version":1,"name":"src_warrior","class":"warrior","replaces":["warrior_arms"],"priorities":[{"id":"strike","spell":"Heroic Strike","level":1}]}`)
	if _, err := ParseRotationWith(warrior, src); err != nil {
		t.Fatalf("a warrior file: %v", err)
	}
	// A file that names no class cannot be told apart from another class: the check stays silent.
	classless := []byte(`{"version":1,"name":"src_noclass","replaces":["mage_frost"],"priorities":[{"id":"strike","spell":"Heroic Strike","level":1}]}`)
	if _, err := ParseRotationWith(classless, src); err != nil {
		t.Fatalf("a file with no class: %v", err)
	}
}

// TestRankAtWithASource: show's rank choice reads the source and the file's class's ids, not the
// Turtle table and not another class's chain.
func TestRankAtWithASource(t *testing.T) {
	src := classedSource()
	if got := rankAt(src, src.IDsByName("Frostbolt"), 14); got != 837 {
		t.Errorf("rankAt at 14 = %d, want 837", got)
	}
	if got := rankAt(src, src.IDsByName("Frostbolt"), 3); got != 0 {
		t.Errorf("rankAt at 3 = %d, want 0", got)
	}
	// Cure Poison is one spell per class: the druid chain is 8946, never the shaman 526 below it.
	if got := rankAt(src, classIDs(src, src.IDsByName("Cure Poison"), "druid"), 16); got != 8946 {
		t.Errorf("druid Cure Poison at 16 = %d, want 8946", got)
	}
}
