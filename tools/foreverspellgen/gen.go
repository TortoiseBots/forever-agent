package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/db2"
	"github.com/pjerra/forever-agent/internal/foreverspells"
)

// The 1.60 build 70399 layouts (DB2Metadata.h): total fields and layout hash per table, with the
// ID and the parent outside the record where the meta says so.
const (
	spellNameLayout, spellNameFields               = 0x782EE721, 1
	skillLineAbilityLayout, skillLineAbilityFields = 0x224F7EA0, 18
	spellLevelsLayout, spellLevelsFields           = 0x7EB86FDC, 5
	spellCooldownsLayout, spellCooldownsFields     = 0xDC945B8C, 5
	spellCategoriesLayout, spellCategoriesFields   = 0x679EF94C, 9
	spellMiscLayout, spellMiscFields               = 0x434B3607, 16
	spellCastTimesLayout, spellCastTimesFields     = 0x75B6BD3A, 2
	spellDurationLayout, spellDurationFields       = 0x4FDF0951, 4
	spellRangeLayout, spellRangeFields             = 0xADA13705, 5
	spellPowerLayout, spellPowerFields             = 0x61AD223F, 14
	spellEffectLayout, spellEffectFields           = 0x5362E3D4, 29
	spellInterruptsLayout, spellInterruptsFields   = 0x6FFC0306, 4
)

// The file field indices the decoders read (DB2Metadata.h order, the ID and the parent not
// counted where the meta keeps them outside the record).
const (
	spellNameField = 0 // Name

	skillLineField  = 3 // SkillLine
	skillSpellField = 4 // Spell

	levelsDiffField = 0 // DifficultyID
	levelsBaseField = 3 // BaseLevel

	cooldownsDiffField  = 0 // DifficultyID
	cooldownsCatField   = 1 // CategoryRecoveryTime
	cooldownsRecField   = 2 // RecoveryTime
	cooldownsStartField = 3 // StartRecoveryTime

	categoriesDiffField       = 0 // DifficultyID
	categoriesCatField        = 1 // Category
	categoriesDispelField     = 4 // DispelType
	categoriesMechanicField   = 5 // Mechanic
	categoriesPreventionField = 6 // PreventionType
	categoriesStartCatField   = 7 // StartRecoveryCategory

	miscAttrsField    = 0 // Attributes[17]
	miscDiffField     = 1 // DifficultyID
	miscCastField     = 2 // CastingTimeIndex
	miscDurationField = 3 // DurationIndex
	miscRangeField    = 5 // RangeIndex
	miscSchoolField   = 6 // SchoolMask

	castBaseField = 0 // Base

	durationField = 0 // Duration

	rangeMinField = 3 // RangeMin[2]: index 0 hostile, 1 friendly
	rangeMaxField = 4 // RangeMax[2]

	powerOrderField   = 1  // OrderIndex
	powerCostField    = 2  // ManaCost
	powerCostPctField = 7  // PowerCostPct
	powerTypeField    = 11 // PowerType

	effectAuraField     = 0  // EffectAura
	effectDiffField     = 1  // DifficultyID
	effectIndexField    = 2  // EffectIndex
	effectEffectField   = 3  // Effect
	effectMechanicField = 11 // EffectMechanic
	effectBaseField     = 22 // EffectBasePoints
	effectTargetField   = 28 // ImplicitTarget[2]

	interruptDiffField    = 0 // DifficultyID
	interruptFlagsField   = 1 // InterruptFlags
	interruptChannelField = 3 // ChannelInterruptFlags[2]
)

// classLines is D5: the 27 Classic class skill lines, measured in SkillLineAbility.db2.
var classLines = map[uint16]string{
	26: "warrior", 256: "warrior", 257: "warrior",
	594: "paladin", 267: "paladin", 184: "paladin",
	50: "hunter", 163: "hunter", 51: "hunter",
	253: "rogue", 38: "rogue", 39: "rogue",
	613: "priest", 56: "priest", 78: "priest",
	375: "shaman", 373: "shaman", 374: "shaman",
	237: "mage", 8: "mage", 6: "mage",
	355: "warlock", 354: "warlock", 593: "warlock",
	574: "druid", 134: "druid", 573: "druid",
}

// classes is the order the stats line prints the nine class words in.
var classes = []string{"warrior", "paladin", "hunter", "rogue", "priest", "shaman", "mage", "warlock", "druid"}

// ccMechanics is D15: the crowd-control mechanics (SharedDefines.h:2874-2903). Gouge (mechanic
// 5, fear) and the other non-CC mechanics are not here.
var ccMechanics = map[int64]bool{10: true, 13: true, 14: true, 17: true, 18: true, 20: true, 23: true, 30: true}

// Inputs is every decoded table the join reads: plain structs, so the tests need no DB2 bytes.
type Inputs struct {
	Names      map[uint32]string // SpellName: every id and name
	Skills     []SkillLineAbility
	Levels     []SpellLevel
	Cooldowns  []SpellCooldown
	Categories []SpellCategory
	Misc       []SpellMisc
	CastTimes  []SpellCastTime
	Durations  []SpellDuration
	Ranges     []SpellRange
	Powers     []SpellPower
	Effects    []SpellEffect
	Interrupts []SpellInterrupt
	Notes      []string // the decoders' notes, printed with the stats
}

// SkillLineAbility is one SkillLineAbility row: which spell a skill line teaches.
type SkillLineAbility struct {
	ID        uint32
	SkillLine uint16
	Spell     uint32
}

// SpellLevel is one SpellLevels row.
type SpellLevel struct {
	Spell        uint32
	DifficultyID int64
	BaseLevel    int64
}

// SpellCooldown is one SpellCooldowns row.
type SpellCooldown struct {
	Spell              uint32
	DifficultyID       int64
	CategoryRecoveryMS int64
	RecoveryMS         int64
	StartRecoveryMS    int64
}

// SpellCategory is one SpellCategories row.
type SpellCategory struct {
	Spell                 uint32
	DifficultyID          int64
	Category              int64
	Dispel                int64
	Mechanic              int64
	Prevention            int64
	StartRecoveryCategory int64
}

// SpellMisc is one SpellMisc row.
type SpellMisc struct {
	Spell               uint32
	DifficultyID        int64
	Attr0, Attr1, Attr2 uint32
	CastingTimeIndex    uint16
	DurationIndex       uint16
	RangeIndex          uint16
	SchoolMask          uint8
}

// SpellCastTime is one SpellCastTimes row, keyed by its own id.
type SpellCastTime struct {
	ID   uint32
	Base int64
}

// SpellDuration is one SpellDuration row, keyed by its own id.
type SpellDuration struct {
	ID       uint32
	Duration int64
}

// SpellRange is one SpellRange row, keyed by its own id: index 0 is the hostile range, 1 the
// friendly one.
type SpellRange struct {
	ID       uint32
	Min, Max [2]float32
}

// SpellPower is one SpellPower row; a spell has one per OrderIndex.
type SpellPower struct {
	ID           uint32
	Spell        uint32
	OrderIndex   uint8
	ManaCost     int64
	PowerCostPct float32
	PowerType    int64
}

// SpellEffect is one SpellEffect row.
type SpellEffect struct {
	ID           uint32
	Spell        uint32
	DifficultyID int64
	EffectIndex  int64
	Effect       int64
	Aura         int64
	Base         float32
	Mechanic     int64
	Target       int64
}

// SpellInterrupt is one SpellInterrupts row.
type SpellInterrupt struct {
	Spell                 uint32
	DifficultyID          int64
	InterruptFlags        int64
	ChannelInterruptFlags int64
}

// Stats is what the generator prints besides the files.
type Stats struct {
	Classes           map[string]int // rows per class word
	TwoClass          int            // spells on the class lines of two classes, written with class ""
	CConly            int            // rows that exist only for a crowd-control mechanic
	PowerExtra        int            // SpellPower rows after the lowest OrderIndex of a spell
	EffectOver3       int            // SpellEffect rows of EffectIndex above 2, left out
	CastIndexMissing  int            // rows whose non-zero CastingTimeIndex names no SpellCastTimes row
	RangeIndexMissing int            // rows whose non-zero RangeIndex names no SpellRange row
	Notes             []string       // what the decoders left out
}

// Build joins the decoded tables into the spells.tsv rows and the names file (D5-D7, D15). A
// second DifficultyID 0 row for one spell is an error: the join would otherwise pick one
// arbitrarily, and the numbers would depend on the file's record order.
func Build(in Inputs) (rows []foreverspells.Spell, names map[uint32]string, stats Stats, err error) {
	levels, err := diffZero(in.Levels, func(r SpellLevel) (uint32, int64) { return r.Spell, r.DifficultyID }, "SpellLevels")
	if err != nil {
		return nil, nil, Stats{}, err
	}
	cooldowns, err := diffZero(in.Cooldowns, func(r SpellCooldown) (uint32, int64) { return r.Spell, r.DifficultyID }, "SpellCooldowns")
	if err != nil {
		return nil, nil, Stats{}, err
	}
	categories, err := diffZero(in.Categories, func(r SpellCategory) (uint32, int64) { return r.Spell, r.DifficultyID }, "SpellCategories")
	if err != nil {
		return nil, nil, Stats{}, err
	}
	misc, err := diffZero(in.Misc, func(r SpellMisc) (uint32, int64) { return r.Spell, r.DifficultyID }, "SpellMisc")
	if err != nil {
		return nil, nil, Stats{}, err
	}
	interrupts, err := diffZero(in.Interrupts, func(r SpellInterrupt) (uint32, int64) { return r.Spell, r.DifficultyID }, "SpellInterrupts")
	if err != nil {
		return nil, nil, Stats{}, err
	}

	stats = Stats{Classes: map[string]int{}, Notes: in.Notes}
	casts := make(map[uint32]SpellCastTime, len(in.CastTimes))
	for _, c := range in.CastTimes {
		casts[c.ID] = c
	}
	durations := make(map[uint32]SpellDuration, len(in.Durations))
	for _, d := range in.Durations {
		durations[d.ID] = d
	}
	ranges := make(map[uint32]SpellRange, len(in.Ranges))
	for _, r := range in.Ranges {
		ranges[r.ID] = r
	}
	powers, powerExtra := lowestPowers(in.Powers)
	stats.PowerExtra = powerExtra
	effects, effectOver, err := effectRows(in.Effects)
	if err != nil {
		return nil, nil, Stats{}, err
	}
	stats.EffectOver3 = effectOver
	j := &join{casts: casts, durations: durations, ranges: ranges, powers: powers, interrupts: interrupts, effects: effects, stats: &stats}

	// D5 and D7: a spell's class comes from every class line it is on, and its skill line from
	// its first SkillLineAbility row by that row's own id.
	type classRow struct {
		row     SkillLineAbility
		classes map[string]bool
	}
	bySpell := map[uint32]*classRow{}
	for _, s := range in.Skills {
		class, ok := classLines[s.SkillLine]
		if !ok {
			continue
		}
		if _, named := in.Names[s.Spell]; !named {
			continue
		}
		c := bySpell[s.Spell]
		if c == nil {
			c = &classRow{row: s, classes: map[string]bool{}}
			bySpell[s.Spell] = c
		} else if s.ID < c.row.ID {
			c.row = s
		}
		c.classes[class] = true
	}

	rows = make([]foreverspells.Spell, 0, len(bySpell))
	added := make(map[uint32]bool, len(bySpell))
	for id, c := range bySpell {
		name := in.Names[id]
		class := ""
		if len(c.classes) == 1 {
			for only := range c.classes {
				class = only
			}
		} else {
			stats.TwoClass++
		}
		s, err := spellRow(id, name, class, c.row.SkillLine, levels[id], cooldowns[id], categories[id], misc[id], j)
		if err != nil {
			return nil, nil, Stats{}, err
		}
		rows = append(rows, s)
		added[id] = true
	}

	// D7's second part: a crowd-control mechanic with no class line is a row with class "".
	for id, cat := range categories {
		if added[id] || !ccMechanics[cat.Mechanic] {
			continue
		}
		name, named := in.Names[id]
		if !named {
			continue
		}
		s, err := spellRow(id, name, "", 0, levels[id], cooldowns[id], cat, misc[id], j)
		if err != nil {
			return nil, nil, Stats{}, err
		}
		rows = append(rows, s)
		stats.CConly++
	}

	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	rank(rows)
	for _, s := range rows {
		if s.Class != "" {
			stats.Classes[s.Class]++
		}
	}
	return rows, in.Names, stats, nil
}

// diffZero keeps the DifficultyID 0 rows of one table by spell; a second one for a spell is an
// error.
func diffZero[T any](rows []T, key func(T) (uint32, int64), table string) (map[uint32]T, error) {
	out := make(map[uint32]T, len(rows))
	for _, r := range rows {
		id, diff := key(r)
		if diff != 0 {
			continue
		}
		if _, dup := out[id]; dup {
			return nil, fmt.Errorf("%s: spell %d has two DifficultyID 0 rows", table, id)
		}
		out[id] = r
	}
	return out, nil
}

// join is the tables keyed for one row's lookup, with the stats the missing-index counts go to.
type join struct {
	casts      map[uint32]SpellCastTime
	durations  map[uint32]SpellDuration
	ranges     map[uint32]SpellRange
	powers     map[uint32]SpellPower
	interrupts map[uint32]SpellInterrupt
	effects    map[uint32][]foreverspells.Effect
	stats      *Stats
}

// spellRow fills one row's numbers from the spell's DifficultyID 0 rows; a missing row leaves
// zeros (D7). A number outside the Spell field's type is an error naming the spell.
func spellRow(id uint32, name, class string, skillLine uint16, lvl SpellLevel, cd SpellCooldown, cat SpellCategory, misc SpellMisc, j *join) (foreverspells.Spell, error) {
	s := foreverspells.Spell{
		ID: id, Name: name, Class: class, SkillLine: skillLine,
		Attr0: misc.Attr0, Attr1: misc.Attr1, Attr2: misc.Attr2, SchoolMask: misc.SchoolMask,
	}
	nums := []struct {
		field string
		v     int64
		bits  uint
	}{
		{"level", lvl.BaseLevel, 16},
		{"recovery", cd.RecoveryMS, 32},
		{"category recovery", cd.CategoryRecoveryMS, 32},
		{"category", cat.Category, 16},
		{"gcd", cd.StartRecoveryMS, 16},
		{"gcd category", cat.StartRecoveryCategory, 16},
		{"mechanic", cat.Mechanic, 8},
		{"dispel", cat.Dispel, 8},
		{"prevention", cat.Prevention, 32},
	}
	for _, n := range nums {
		if n.v < 0 || n.v > int64(uint64(1)<<n.bits-1) {
			return s, fmt.Errorf("spell %d (%s): %s %d does not fit %d bits", id, name, n.field, n.v, n.bits)
		}
	}
	s.Level = uint16(lvl.BaseLevel)
	s.RecoveryMS = uint32(cd.RecoveryMS)
	s.CategoryRecoveryMS = uint32(cd.CategoryRecoveryMS)
	s.Category = uint16(cat.Category)
	s.GCDMS = uint16(cd.StartRecoveryMS)
	s.GCDCategory = uint16(cat.StartRecoveryCategory)
	s.Mechanic = uint8(cat.Mechanic)
	s.Dispel = uint8(cat.Dispel)
	s.Prevention = uint32(cat.Prevention)

	// B: a cast or range index that names no row is left zero and counted; a duration index that
	// names no row is left zero like an absent one.
	if misc.CastingTimeIndex != 0 {
		if c, ok := j.casts[uint32(misc.CastingTimeIndex)]; ok {
			if c.Base > math.MaxUint32 {
				return s, fmt.Errorf("spell %d (%s): cast time %d does not fit 32 bits", id, name, c.Base)
			}
			if c.Base > 0 {
				s.CastMS = uint32(c.Base)
			}
		} else {
			j.stats.CastIndexMissing++
		}
	}
	if misc.DurationIndex != 0 {
		if d, ok := j.durations[uint32(misc.DurationIndex)]; ok {
			if d.Duration < math.MinInt32 || d.Duration > math.MaxInt32 {
				return s, fmt.Errorf("spell %d (%s): duration %d does not fit 32 bits", id, name, d.Duration)
			}
			s.DurationMS = int32(d.Duration)
		}
	}
	if misc.RangeIndex != 0 {
		if r, ok := j.ranges[uint32(misc.RangeIndex)]; ok {
			s.RangeMin, s.RangeMax = r.Min[0], r.Max[0]
			s.RangeMinFriend, s.RangeMaxFriend = r.Min[1], r.Max[1]
		} else {
			j.stats.RangeIndexMissing++
		}
	}
	if p, ok := j.powers[id]; ok {
		if p.PowerType < -128 || p.PowerType > 127 {
			return s, fmt.Errorf("spell %d (%s): power type %d does not fit 8 bits", id, name, p.PowerType)
		}
		if p.ManaCost < 0 || p.ManaCost > math.MaxUint32 {
			return s, fmt.Errorf("spell %d (%s): cost %d does not fit 32 bits", id, name, p.ManaCost)
		}
		s.Power = int8(p.PowerType)
		s.Cost = uint32(p.ManaCost)
		s.CostPct = p.PowerCostPct
	}
	if i, ok := j.interrupts[id]; ok {
		if i.InterruptFlags < 0 || i.InterruptFlags > math.MaxUint32 {
			return s, fmt.Errorf("spell %d (%s): interrupt flags %d do not fit 32 bits", id, name, i.InterruptFlags)
		}
		if i.ChannelInterruptFlags < 0 || i.ChannelInterruptFlags > math.MaxUint32 {
			return s, fmt.Errorf("spell %d (%s): channel interrupt flags %d do not fit 32 bits", id, name, i.ChannelInterruptFlags)
		}
		s.InterruptFlags = uint32(i.InterruptFlags)
		s.ChannelInterruptFlags = uint32(i.ChannelInterruptFlags)
	}
	s.Effects = j.effects[id]
	return s, nil
}

// lowestPowers keeps the row with the lowest OrderIndex of each spell, a tie going to the lower
// row id, and returns how many further rows were ignored.
func lowestPowers(rows []SpellPower) (map[uint32]SpellPower, int) {
	sorted := append([]SpellPower(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Spell != sorted[j].Spell {
			return sorted[i].Spell < sorted[j].Spell
		}
		if sorted[i].OrderIndex != sorted[j].OrderIndex {
			return sorted[i].OrderIndex < sorted[j].OrderIndex
		}
		return sorted[i].ID < sorted[j].ID
	})
	out := make(map[uint32]SpellPower, len(sorted))
	extra := 0
	for _, p := range sorted {
		if _, ok := out[p.Spell]; ok {
			extra++
			continue
		}
		out[p.Spell] = p
	}
	return out, extra
}

// effectRows keeps the DifficultyID 0 effects of EffectIndex 0..2 by (spell, index) in index
// order and counts the higher indexes left out. Two rows for one (spell, index) is an error
// naming both row ids: the join would otherwise pick one arbitrarily.
func effectRows(in []SpellEffect) (map[uint32][]foreverspells.Effect, int, error) {
	zero, err := diffZero(in, func(r SpellEffect) (uint32, int64) { return r.ID, r.DifficultyID }, "SpellEffect")
	if err != nil {
		return nil, 0, err
	}
	rows := make([]SpellEffect, 0, len(zero))
	for _, r := range zero {
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Spell != rows[j].Spell {
			return rows[i].Spell < rows[j].Spell
		}
		if rows[i].EffectIndex != rows[j].EffectIndex {
			return rows[i].EffectIndex < rows[j].EffectIndex
		}
		return rows[i].ID < rows[j].ID
	})
	over := 0
	seen := make(map[[2]int64]uint32, len(rows))
	out := map[uint32][]foreverspells.Effect{}
	for _, r := range rows {
		if r.EffectIndex < 0 || r.EffectIndex > 2 {
			over++
			continue
		}
		key := [2]int64{int64(r.Spell), r.EffectIndex}
		if prev, dup := seen[key]; dup {
			return nil, 0, fmt.Errorf("SpellEffect: spell %d effect index %d has rows %d and %d", r.Spell, r.EffectIndex, prev, r.ID)
		}
		seen[key] = r.ID
		e, err := spellEffect(r)
		if err != nil {
			return nil, 0, err
		}
		out[r.Spell] = append(out[r.Spell], e)
	}
	return out, over, nil
}

// spellEffect checks one decoded effect against the Effect field types.
func spellEffect(r SpellEffect) (foreverspells.Effect, error) {
	var e foreverspells.Effect
	nums := []struct {
		field    string
		v        int64
		min, max int64
	}{
		{"effect", r.Effect, 0, math.MaxUint16},
		{"aura", r.Aura, math.MinInt16, math.MaxInt16},
		{"target", r.Target, math.MinInt16, math.MaxInt16},
		{"mechanic", r.Mechanic, 0, math.MaxUint8},
	}
	for _, n := range nums {
		if n.v < n.min || n.v > n.max {
			return e, fmt.Errorf("SpellEffect %d (spell %d): %s %d does not fit", r.ID, r.Spell, n.field, n.v)
		}
	}
	e.Effect = uint16(r.Effect)
	e.Aura = int16(r.Aura)
	e.Base = r.Base
	e.Target = int16(r.Target)
	e.Mechanic = uint8(r.Mechanic)
	return e, nil
}

// rank numbers the class rows of one (class, lower-case name) by (level, id) 1..n (D6); a name
// with one id keeps rank 0.
func rank(rows []foreverspells.Spell) {
	groups := map[string][]int{}
	for i := range rows {
		if rows[i].Class == "" {
			continue
		}
		key := rows[i].Class + "\x00" + strings.ToLower(rows[i].Name)
		groups[key] = append(groups[key], i)
	}
	for _, idx := range groups {
		if len(idx) < 2 {
			continue
		}
		sort.Slice(idx, func(a, b int) bool {
			x, y := rows[idx[a]], rows[idx[b]]
			if x.Level != y.Level {
				return x.Level < y.Level
			}
			return x.ID < y.ID
		})
		for k, i := range idx {
			rows[i].Rank = uint8(k + 1)
		}
	}
}

// decodeNames reads SpellName.db2: every row's id and name. A row with an empty name is skipped
// and counted: the names file cannot hold an empty name.
func decodeNames(f *db2.File) (map[uint32]string, []string, error) {
	if err := f.CheckLayout("SpellName", spellNameLayout, spellNameFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	names := make(map[uint32]string, len(rows))
	empty := 0
	for _, r := range rows {
		name, err := f.String(r, spellNameField)
		if err != nil {
			return nil, nil, fmt.Errorf("SpellName %d: %v", r.ID, err)
		}
		if name == "" {
			empty++
			continue
		}
		names[r.ID] = name
	}
	if empty > 0 {
		notes = append(notes, fmt.Sprintf("%d SpellName rows skipped: empty name", empty))
	}
	return names, notes, nil
}

// decodeSkills reads SkillLineAbility.db2: which skill line teaches which spell. The row id is
// the table's inline id, which the join orders by.
func decodeSkills(f *db2.File) ([]SkillLineAbility, []string, error) {
	if err := f.CheckLayout("SkillLineAbility", skillLineAbilityLayout, skillLineAbilityFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make([]SkillLineAbility, 0, len(rows))
	for _, r := range rows {
		line, err := f.Uint(r, skillLineField)
		if err != nil {
			return nil, nil, fmt.Errorf("SkillLineAbility %d: %v", r.ID, err)
		}
		spell, err := f.Int(r, skillSpellField)
		if err != nil {
			return nil, nil, fmt.Errorf("SkillLineAbility %d: %v", r.ID, err)
		}
		if line > math.MaxUint16 {
			return nil, nil, fmt.Errorf("SkillLineAbility %d: skill line %d does not fit 16 bits", r.ID, line)
		}
		if spell <= 0 || spell > math.MaxUint32 {
			return nil, nil, fmt.Errorf("SkillLineAbility %d: spell %d is not a spell id", r.ID, spell)
		}
		out = append(out, SkillLineAbility{ID: r.ID, SkillLine: uint16(line), Spell: uint32(spell)})
	}
	return out, notes, nil
}

// decodeLevels reads SpellLevels.db2's rows that name their spell.
func decodeLevels(f *db2.File) ([]SpellLevel, []string, error) {
	if err := f.CheckLayout("SpellLevels", spellLevelsLayout, spellLevelsFields); err != nil {
		return nil, nil, err
	}
	out := []SpellLevel{}
	notes, err := parented(f, "SpellLevels", func(r db2.Row) error {
		diff, err := f.Int(r, levelsDiffField)
		if err != nil {
			return fmt.Errorf("SpellLevels %d: %v", r.ID, err)
		}
		base, err := f.Int(r, levelsBaseField)
		if err != nil {
			return fmt.Errorf("SpellLevels %d: %v", r.ID, err)
		}
		out = append(out, SpellLevel{Spell: r.Parent, DifficultyID: diff, BaseLevel: base})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return out, notes, nil
}

// decodeCooldowns reads SpellCooldowns.db2's rows that name their spell.
func decodeCooldowns(f *db2.File) ([]SpellCooldown, []string, error) {
	if err := f.CheckLayout("SpellCooldowns", spellCooldownsLayout, spellCooldownsFields); err != nil {
		return nil, nil, err
	}
	out := []SpellCooldown{}
	notes, err := parented(f, "SpellCooldowns", func(r db2.Row) error {
		diff, err := f.Int(r, cooldownsDiffField)
		if err != nil {
			return fmt.Errorf("SpellCooldowns %d: %v", r.ID, err)
		}
		cat, err := f.Int(r, cooldownsCatField)
		if err != nil {
			return fmt.Errorf("SpellCooldowns %d: %v", r.ID, err)
		}
		rec, err := f.Int(r, cooldownsRecField)
		if err != nil {
			return fmt.Errorf("SpellCooldowns %d: %v", r.ID, err)
		}
		start, err := f.Int(r, cooldownsStartField)
		if err != nil {
			return fmt.Errorf("SpellCooldowns %d: %v", r.ID, err)
		}
		out = append(out, SpellCooldown{Spell: r.Parent, DifficultyID: diff, CategoryRecoveryMS: cat, RecoveryMS: rec, StartRecoveryMS: start})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return out, notes, nil
}

// decodeCategories reads SpellCategories.db2's rows that name their spell.
func decodeCategories(f *db2.File) ([]SpellCategory, []string, error) {
	if err := f.CheckLayout("SpellCategories", spellCategoriesLayout, spellCategoriesFields); err != nil {
		return nil, nil, err
	}
	out := []SpellCategory{}
	notes, err := parented(f, "SpellCategories", func(r db2.Row) error {
		diff, err := f.Int(r, categoriesDiffField)
		if err != nil {
			return fmt.Errorf("SpellCategories %d: %v", r.ID, err)
		}
		cat, err := f.Int(r, categoriesCatField)
		if err != nil {
			return fmt.Errorf("SpellCategories %d: %v", r.ID, err)
		}
		dispel, err := f.Int(r, categoriesDispelField)
		if err != nil {
			return fmt.Errorf("SpellCategories %d: %v", r.ID, err)
		}
		mechanic, err := f.Int(r, categoriesMechanicField)
		if err != nil {
			return fmt.Errorf("SpellCategories %d: %v", r.ID, err)
		}
		prevention, err := f.Int(r, categoriesPreventionField)
		if err != nil {
			return fmt.Errorf("SpellCategories %d: %v", r.ID, err)
		}
		startCat, err := f.Int(r, categoriesStartCatField)
		if err != nil {
			return fmt.Errorf("SpellCategories %d: %v", r.ID, err)
		}
		out = append(out, SpellCategory{Spell: r.Parent, DifficultyID: diff, Category: cat, Dispel: dispel, Mechanic: mechanic, Prevention: prevention, StartRecoveryCategory: startCat})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return out, notes, nil
}

// decodeMisc reads SpellMisc.db2's rows that name their spell, keeping Attributes[0..2], the cast,
// duration and range indices and the school mask.
func decodeMisc(f *db2.File) ([]SpellMisc, []string, error) {
	if err := f.CheckLayout("SpellMisc", spellMiscLayout, spellMiscFields); err != nil {
		return nil, nil, err
	}
	out := []SpellMisc{}
	notes, err := parented(f, "SpellMisc", func(r db2.Row) error {
		attrs, err := f.Uints(r, miscAttrsField)
		if err != nil {
			return fmt.Errorf("SpellMisc %d: %v", r.ID, err)
		}
		if len(attrs) < 3 {
			return fmt.Errorf("SpellMisc %d: %d attributes; want at least 3", r.ID, len(attrs))
		}
		diff, err := f.Int(r, miscDiffField)
		if err != nil {
			return fmt.Errorf("SpellMisc %d: %v", r.ID, err)
		}
		cast, err := f.Uint(r, miscCastField)
		if err != nil {
			return fmt.Errorf("SpellMisc %d: %v", r.ID, err)
		}
		duration, err := f.Uint(r, miscDurationField)
		if err != nil {
			return fmt.Errorf("SpellMisc %d: %v", r.ID, err)
		}
		spellRange, err := f.Uint(r, miscRangeField)
		if err != nil {
			return fmt.Errorf("SpellMisc %d: %v", r.ID, err)
		}
		school, err := f.Uint(r, miscSchoolField)
		if err != nil {
			return fmt.Errorf("SpellMisc %d: %v", r.ID, err)
		}
		if cast > math.MaxUint16 {
			return fmt.Errorf("SpellMisc %d: cast index %d does not fit 16 bits", r.ID, cast)
		}
		if duration > math.MaxUint16 {
			return fmt.Errorf("SpellMisc %d: duration index %d does not fit 16 bits", r.ID, duration)
		}
		if spellRange > math.MaxUint16 {
			return fmt.Errorf("SpellMisc %d: range index %d does not fit 16 bits", r.ID, spellRange)
		}
		if school > math.MaxUint8 {
			return fmt.Errorf("SpellMisc %d: school mask %d does not fit 8 bits", r.ID, school)
		}
		out = append(out, SpellMisc{
			Spell: r.Parent, DifficultyID: diff,
			Attr0: attrs[0], Attr1: attrs[1], Attr2: attrs[2],
			CastingTimeIndex: uint16(cast), DurationIndex: uint16(duration),
			RangeIndex: uint16(spellRange), SchoolMask: uint8(school),
		})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return out, notes, nil
}

// decodeCastTimes reads SpellCastTimes.db2, keyed by the row's id.
func decodeCastTimes(f *db2.File) ([]SpellCastTime, []string, error) {
	if err := f.CheckLayout("SpellCastTimes", spellCastTimesLayout, spellCastTimesFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make([]SpellCastTime, 0, len(rows))
	for _, r := range rows {
		base, err := f.Int(r, castBaseField)
		if err != nil {
			return nil, nil, fmt.Errorf("SpellCastTimes %d: %v", r.ID, err)
		}
		out = append(out, SpellCastTime{ID: r.ID, Base: base})
	}
	return out, notes, nil
}

// decodeDurations reads SpellDuration.db2, keyed by the row's id.
func decodeDurations(f *db2.File) ([]SpellDuration, []string, error) {
	if err := f.CheckLayout("SpellDuration", spellDurationLayout, spellDurationFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make([]SpellDuration, 0, len(rows))
	for _, r := range rows {
		duration, err := f.Int(r, durationField)
		if err != nil {
			return nil, nil, fmt.Errorf("SpellDuration %d: %v", r.ID, err)
		}
		out = append(out, SpellDuration{ID: r.ID, Duration: duration})
	}
	return out, notes, nil
}

// decodeRanges reads SpellRange.db2, keyed by the row's id: the two strings are skipped and both
// range pairs are kept, index 0 hostile and 1 friendly.
func decodeRanges(f *db2.File) ([]SpellRange, []string, error) {
	if err := f.CheckLayout("SpellRange", spellRangeLayout, spellRangeFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make([]SpellRange, 0, len(rows))
	for _, r := range rows {
		mins, err := f.Uints(r, rangeMinField)
		if err != nil {
			return nil, nil, fmt.Errorf("SpellRange %d: %v", r.ID, err)
		}
		maxs, err := f.Uints(r, rangeMaxField)
		if err != nil {
			return nil, nil, fmt.Errorf("SpellRange %d: %v", r.ID, err)
		}
		if len(mins) != 2 || len(maxs) != 2 {
			return nil, nil, fmt.Errorf("SpellRange %d: %d minimums and %d maximums; want 2 and 2", r.ID, len(mins), len(maxs))
		}
		out = append(out, SpellRange{
			ID:  r.ID,
			Min: [2]float32{math.Float32frombits(mins[0]), math.Float32frombits(mins[1])},
			Max: [2]float32{math.Float32frombits(maxs[0]), math.Float32frombits(maxs[1])},
		})
	}
	return out, notes, nil
}

// decodePowers reads SpellPower.db2's rows that name their spell: every order index is kept here,
// the join takes the lowest one per spell.
func decodePowers(f *db2.File) ([]SpellPower, []string, error) {
	if err := f.CheckLayout("SpellPower", spellPowerLayout, spellPowerFields); err != nil {
		return nil, nil, err
	}
	out := []SpellPower{}
	notes, err := parented(f, "SpellPower", func(r db2.Row) error {
		order, err := f.Uint(r, powerOrderField)
		if err != nil {
			return fmt.Errorf("SpellPower %d: %v", r.ID, err)
		}
		cost, err := f.Int(r, powerCostField)
		if err != nil {
			return fmt.Errorf("SpellPower %d: %v", r.ID, err)
		}
		pct, err := f.Uint(r, powerCostPctField)
		if err != nil {
			return fmt.Errorf("SpellPower %d: %v", r.ID, err)
		}
		powerType, err := f.Int(r, powerTypeField)
		if err != nil {
			return fmt.Errorf("SpellPower %d: %v", r.ID, err)
		}
		if order > math.MaxUint8 {
			return fmt.Errorf("SpellPower %d: order index %d does not fit 8 bits", r.ID, order)
		}
		out = append(out, SpellPower{
			ID: r.ID, Spell: r.Parent, OrderIndex: uint8(order),
			ManaCost: cost, PowerCostPct: math.Float32frombits(uint32(pct)), PowerType: powerType,
		})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return out, notes, nil
}

// decodeEffects reads SpellEffect.db2's rows that name their spell. Only the fields the spell
// table needs are kept; the join calls the higher effect indexes and the duplicate rows out.
func decodeEffects(f *db2.File) ([]SpellEffect, []string, error) {
	if err := f.CheckLayout("SpellEffect", spellEffectLayout, spellEffectFields); err != nil {
		return nil, nil, err
	}
	out := []SpellEffect{}
	notes, err := parented(f, "SpellEffect", func(r db2.Row) error {
		aura, err := f.Int(r, effectAuraField)
		if err != nil {
			return fmt.Errorf("SpellEffect %d: %v", r.ID, err)
		}
		diff, err := f.Int(r, effectDiffField)
		if err != nil {
			return fmt.Errorf("SpellEffect %d: %v", r.ID, err)
		}
		index, err := f.Int(r, effectIndexField)
		if err != nil {
			return fmt.Errorf("SpellEffect %d: %v", r.ID, err)
		}
		effect, err := f.Uint(r, effectEffectField)
		if err != nil {
			return fmt.Errorf("SpellEffect %d: %v", r.ID, err)
		}
		mechanic, err := f.Int(r, effectMechanicField)
		if err != nil {
			return fmt.Errorf("SpellEffect %d: %v", r.ID, err)
		}
		base, err := f.Uint(r, effectBaseField)
		if err != nil {
			return fmt.Errorf("SpellEffect %d: %v", r.ID, err)
		}
		targets, err := f.Uints(r, effectTargetField)
		if err != nil {
			return fmt.Errorf("SpellEffect %d: %v", r.ID, err)
		}
		if len(targets) == 0 {
			return fmt.Errorf("SpellEffect %d: no implicit target", r.ID)
		}
		if effect > math.MaxUint16 {
			return fmt.Errorf("SpellEffect %d: effect %d does not fit 16 bits", r.ID, effect)
		}
		out = append(out, SpellEffect{
			ID: r.ID, Spell: r.Parent, DifficultyID: diff, EffectIndex: index,
			Effect: int64(effect), Aura: aura, Base: math.Float32frombits(uint32(base)),
			Mechanic: mechanic, Target: int64(int16(uint16(targets[0]))),
		})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return out, notes, nil
}

// decodeInterrupts reads SpellInterrupts.db2's rows that name their spell, keeping the cast
// interrupt flags and the first channel interrupt flags.
func decodeInterrupts(f *db2.File) ([]SpellInterrupt, []string, error) {
	if err := f.CheckLayout("SpellInterrupts", spellInterruptsLayout, spellInterruptsFields); err != nil {
		return nil, nil, err
	}
	out := []SpellInterrupt{}
	notes, err := parented(f, "SpellInterrupts", func(r db2.Row) error {
		diff, err := f.Int(r, interruptDiffField)
		if err != nil {
			return fmt.Errorf("SpellInterrupts %d: %v", r.ID, err)
		}
		flags, err := f.Uint(r, interruptFlagsField)
		if err != nil {
			return fmt.Errorf("SpellInterrupts %d: %v", r.ID, err)
		}
		channels, err := f.Uints(r, interruptChannelField)
		if err != nil {
			return fmt.Errorf("SpellInterrupts %d: %v", r.ID, err)
		}
		if len(channels) == 0 {
			return fmt.Errorf("SpellInterrupts %d: no channel interrupt flags", r.ID)
		}
		out = append(out, SpellInterrupt{
			Spell: r.Parent, DifficultyID: diff, InterruptFlags: int64(flags),
			ChannelInterruptFlags: int64(channels[0]),
		})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return out, notes, nil
}

// parented runs read over the rows that name a parent spell and counts the rows that do not: a
// row of a parent-keyed table without a parent joins to no spell.
func parented(f *db2.File, table string, read func(db2.Row) error) ([]string, error) {
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, err
	}
	skipped := 0
	for _, r := range rows {
		if !r.HasParent {
			skipped++
			continue
		}
		if err := read(r); err != nil {
			return nil, err
		}
	}
	if skipped > 0 {
		notes = append(notes, fmt.Sprintf("%d %s rows skipped: no parent spell", skipped, table))
	}
	return notes, nil
}

// WriteSpellsTSV writes spells.tsv in the v2 format: the header, the column line, then the rows
// by id, so a diff of two runs shows only real changes. Floats are written with the shortest
// 32-bit form, so the file is byte-stable.
func WriteSpellsTSV(w io.Writer, source string, rows []foreverspells.Spell) error {
	sorted := append([]foreverspells.Spell(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	bw := bufio.NewWriter(w)
	fmt.Fprintf(bw, "# forever-spells v2 source=%s\n", source)
	bw.WriteString("id\tname\tclass\tskill_line\trank\tlevel\trecovery_ms\tcategory_recovery_ms\tcategory\tgcd_ms\tgcd_category\tmechanic\tdispel\tattr0" +
		"\tschool_mask\tattr1\tattr2\tcast_ms\tduration_ms\trange_min\trange_max\trange_min_friend\trange_max_friend" +
		"\tpower\tcost\tcost_pct\tprevention\tinterrupt_flags\tchannel_interrupt_flags\teffects\n")
	for _, s := range sorted {
		effects := "-"
		if len(s.Effects) > 0 {
			groups := make([]string, len(s.Effects))
			for i, e := range s.Effects {
				groups[i] = fmt.Sprintf("%d:%d:%s:%d:%d", e.Effect, e.Aura, formatF32(e.Base), e.Target, e.Mechanic)
			}
			effects = strings.Join(groups, ",")
		}
		fmt.Fprintf(bw, "%d\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d"+
			"\t%d\t%d\t%d\t%d\t%d\t%s\t%s\t%s\t%s"+
			"\t%d\t%d\t%s\t%d\t%d\t%d\t%s\n",
			s.ID, s.Name, s.Class, s.SkillLine, s.Rank, s.Level,
			s.RecoveryMS, s.CategoryRecoveryMS, s.Category, s.GCDMS, s.GCDCategory,
			s.Mechanic, s.Dispel, s.Attr0,
			s.SchoolMask, s.Attr1, s.Attr2, s.CastMS, s.DurationMS,
			formatF32(s.RangeMin), formatF32(s.RangeMax), formatF32(s.RangeMinFriend), formatF32(s.RangeMaxFriend),
			s.Power, s.Cost, formatF32(s.CostPct), s.Prevention, s.InterruptFlags, s.ChannelInterruptFlags,
			effects)
	}
	return bw.Flush()
}

// formatF32 is a float's shortest 32-bit decimal form, the form the parser reads back exactly.
func formatF32(f float32) string {
	return strconv.FormatFloat(float64(f), 'g', -1, 32)
}

// WriteNamesTSV writes names.tsv in the 5.3 format: the header, the column line, then the ids
// and names by id.
func WriteNamesTSV(w io.Writer, source string, names map[uint32]string) error {
	ids := make([]uint32, 0, len(names))
	for id := range names {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	bw := bufio.NewWriter(w)
	fmt.Fprintf(bw, "# forever-spell-names v1 source=%s\n", source)
	bw.WriteString("id\tname\n")
	for _, id := range ids {
		fmt.Fprintf(bw, "%d\t%s\n", id, names[id])
	}
	return bw.Flush()
}

// gzipNames is the gzipped names file. The header carries no timestamp and no name, so a rerun
// on the same data is byte-identical.
func gzipNames(source string, names map[uint32]string) ([]byte, error) {
	var b bytes.Buffer
	zw, err := gzip.NewWriterLevel(&b, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if err := WriteNamesTSV(zw, source, names); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
