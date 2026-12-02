// Package foreverspells reads the Forever spell data (Classic 1.60 DB2): one row
// per class ability and crowd-control aura with its cooldown, category, GCD and
// mechanic numbers, plus a v2 file's school, attributes, cast time, duration, both
// range pairs, power cost, prevention, interrupt flags and effects, and every
// SpellName id and name. The data files are generated (tools/foreverspellgen) and
// embedded in the binary.
package foreverspells

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/spells"
)

// Spell is one class ability or crowd-control aura of the Forever spell data (Classic 1.60 DB2).
type Spell struct {
	ID                    uint32
	Name                  string
	Class                 string // warrior, paladin, hunter, rogue, priest, shaman, mage, warlock, druid; "" none
	SkillLine             uint16
	Rank                  uint8    // 1..n within (class, name) by (level, id); 0 for a single-id name
	Level                 uint16   // SpellLevels.BaseLevel
	RecoveryMS            uint32   // SpellCooldowns.RecoveryTime
	CategoryRecoveryMS    uint32   // SpellCooldowns.CategoryRecoveryTime
	Category              uint16   // SpellCategories.Category
	GCDMS                 uint16   // SpellCooldowns.StartRecoveryTime
	GCDCategory           uint16   // SpellCategories.StartRecoveryCategory
	Mechanic              uint8    // SpellCategories.Mechanic
	Dispel                uint8    // SpellCategories.DispelType
	Attr0                 uint32   // SpellMisc.Attributes[0]
	SchoolMask            uint8    // SpellMisc.SchoolMask (DB2Structure.h:4080): one bit per school
	Attr1                 uint32   // SpellMisc.Attributes[1] (DB2Structure.h:4074)
	Attr2                 uint32   // SpellMisc.Attributes[2] (DB2Structure.h:4074)
	CastMS                uint32   // SpellCastTimes.Base (DB2Structure.h:3839); 0 for an instant spell
	DurationMS            int32    // SpellDuration.Duration (DB2Structure.h:3906); -1 until cancelled, 0 none
	RangeMin              float32  // SpellRange.RangeMin[0] (DB2Structure.h:4160): hostile
	RangeMax              float32  // SpellRange.RangeMax[0] (DB2Structure.h:4161): hostile
	RangeMinFriend        float32  // SpellRange.RangeMin[1] (DB2Structure.h:4160): friendly
	RangeMaxFriend        float32  // SpellRange.RangeMax[1] (DB2Structure.h:4161): friendly
	Power                 int8     // SpellPower.PowerType (DB2Structure.h:4099): -2 health, 0 mana, 1 rage, 2 focus, 3 energy
	Cost                  uint32   // SpellPower.ManaCost (DB2Structure.h:4099)
	CostPct               float32  // SpellPower.PowerCostPct (DB2Structure.h:4099)
	Prevention            uint32   // SpellCategories.PreventionType (DB2Structure.h:3858)
	InterruptFlags        uint32   // SpellInterrupts.InterruptFlags (DB2Structure.h:3982)
	ChannelInterruptFlags uint32   // SpellInterrupts.ChannelInterruptFlags[0] (DB2Structure.h:3982)
	Effects               []Effect // SpellEffect rows with EffectIndex 0..2, in index order; a missing index compacts (DB2Structure.h:3915)
}

// Effect is one of a spell's up to three effects: the effect id, the aura id it applies, its
// base points, the first implicit target and the mechanic.
type Effect struct {
	Effect   uint16  // SpellEffect.Effect (DB2Structure.h:3915)
	Aura     int16   // SpellEffect.EffectAura (DB2Structure.h:3915)
	Base     float32 // SpellEffect.EffectBasePoints (DB2Structure.h:3915)
	Target   int16   // SpellEffect.ImplicitTarget[0] (DB2Structure.h:3915)
	Mechanic uint8   // SpellEffect.EffectMechanic (DB2Structure.h:3915)
}

// Passive reports SPELL_ATTR0_PASSIVE (SharedDefines.h:444).
func (s Spell) Passive() bool { return s.Attr0&0x00000040 != 0 }

// CooldownOnEvent reports SPELL_ATTR0_COOLDOWN_ON_EVENT (:463).
func (s Spell) CooldownOnEvent() bool { return s.Attr0&0x02000000 != 0 }

// The numbers Spell.Flags reads, each with the ForeverCore line it mirrors. The effect and
// aura ids are ForeverCore's; where internal/spells.FlagsOf (the brain's rule set) names a
// 1.12 id that ForeverCore uses for another effect, the comment says so.
const (
	attr0Ranged          = 0x00000002              // SharedDefines.h:439 SPELL_ATTR0_USES_RANGED_SLOT
	attr0NextSwing       = 0x00000004 | 0x00000400 // SharedDefines.h:440,448 SPELL_ATTR0_ON_NEXT_SWING_NO_DAMAGE, SPELL_ATTR0_ON_NEXT_SWING
	attr0Passive         = 0x00000040              // SharedDefines.h:444 SPELL_ATTR0_PASSIVE
	attr0StealthOnly     = 0x00020000              // SharedDefines.h:455 SPELL_ATTR0_ONLY_STEALTHED
	attr0CooldownOnEvent = 0x02000000              // SharedDefines.h:463 SPELL_ATTR0_COOLDOWN_ON_EVENT
	attr0Debuff          = 0x04000000              // SharedDefines.h:464 SPELL_ATTR0_AURA_IS_DEBUFF
	attr0NotInCombat     = 0x10000000              // SharedDefines.h:466 SPELL_ATTR0_NOT_IN_COMBAT_ONLY_PEACEFUL

	attr1Channeled   = 0x00000004 | 0x00000040 // SharedDefines.h:477,481 SPELL_ATTR1_IS_CHANNELLED, SPELL_ATTR1_IS_SELF_CHANNELLED
	attr1ComboPoints = 0x00100000 | 0x00400000 // SharedDefines.h:495,497 SPELL_ATTR1_FINISHING_MOVE_DAMAGE, SPELL_ATTR1_FINISHING_MOVE_DURATION
	attr2AutoRepeat  = 0x00000020              // SharedDefines.h:517 SPELL_ATTR2_AUTO_REPEAT

	// The two interrupt columns are different masks (SpellInfo.h:389-392): InterruptFlags is
	// SpellInterruptFlags (SpellDefines.h:59-73), ChannelInterruptFlags is SpellAuraInterruptFlags
	// (SpellDefines.h:77-115). Movement (0x1) breaks a cast; Stun (0x4, :64) is marked "useless,
	// even spells without it get interrupted" and is not an interrupt bit. Moving (0x8) breaks a
	// channel; Damage (0x2) and EnteringCombat (0x10000000) make it kickable.
	interruptMoving        = 0x00000001 // SpellDefines.h:62 Movement
	interruptDamageCancels = 0x00000400 // SpellDefines.h:72 DamageCancels
	channelInterruptDamage = 0x00000002 // SpellDefines.h:81 Damage
	channelInterruptMoving = 0x00000008 // SpellDefines.h:83 Moving
	channelInterruptCombat = 0x10000000 // SpellDefines.h:108 EnteringCombat
	preventionSilence      = 0x00000001 // SharedDefines.h:3159 SPELL_PREVENTION_TYPE_SILENCE

	effectSchoolDamage        = 2   // SharedDefines.h:1350 SPELL_EFFECT_SCHOOL_DAMAGE
	effectApplyAura           = 6   // SharedDefines.h:1354 SPELL_EFFECT_APPLY_AURA
	effectHealthLeech         = 9   // SharedDefines.h:1357 SPELL_EFFECT_HEALTH_LEECH
	effectHeal                = 10  // SharedDefines.h:1358 SPELL_EFFECT_HEAL
	effectWeaponNoSchool      = 17  // SharedDefines.h:1365 SPELL_EFFECT_WEAPON_DAMAGE_NOSCHOOL
	effectResurrect           = 18  // SharedDefines.h:1366 SPELL_EFFECT_RESURRECT
	effectPersistentAreaAura  = 27  // SharedDefines.h:1375 SPELL_EFFECT_PERSISTENT_AREA_AURA
	effectEnergize            = 30  // SharedDefines.h:1378 SPELL_EFFECT_ENERGIZE
	effectWeaponPercent       = 31  // SharedDefines.h:1379 SPELL_EFFECT_WEAPON_PERCENT_DAMAGE
	effectApplyAreaAuraParty  = 35  // SharedDefines.h:1383 SPELL_EFFECT_APPLY_AREA_AURA_PARTY
	effectDispel              = 38  // SharedDefines.h:1386 SPELL_EFFECT_DISPEL
	effectWeaponDamage        = 58  // SharedDefines.h:1406 SPELL_EFFECT_WEAPON_DAMAGE
	effectApplyAreaAuraRaid   = 65  // SharedDefines.h:1413 SPELL_EFFECT_APPLY_AREA_AURA_RAID; the brain's 132 is PLAY_MUSIC (:1480)
	effectHealMaxHealth       = 67  // SharedDefines.h:1415 SPELL_EFFECT_HEAL_MAX_HEALTH
	effectInterruptCast       = 68  // SharedDefines.h:1416 SPELL_EFFECT_INTERRUPT_CAST
	effectHealMechanical      = 75  // SharedDefines.h:1423 SPELL_EFFECT_HEAL_MECHANICAL
	effectDispelMechanic      = 108 // SharedDefines.h:1456 SPELL_EFFECT_DISPEL_MECHANIC
	effectAttackMe            = 114 // SharedDefines.h:1462 SPELL_EFFECT_ATTACK_ME
	effectNormalizedWeapon    = 121 // SharedDefines.h:1469 SPELL_EFFECT_NORMALIZED_WEAPON_DMG
	effectApplyAreaAuraFriend = 128 // SharedDefines.h:1476 SPELL_EFFECT_APPLY_AREA_AURA_FRIEND
	effectApplyAreaAuraEnemy  = 129 // SharedDefines.h:1477 SPELL_EFFECT_APPLY_AREA_AURA_ENEMY
	effectApplyAreaAuraOwner  = 143 // SharedDefines.h:1491 SPELL_EFFECT_APPLY_AREA_AURA_OWNER; the brain's 133 is UNLEARN_SPECIALIZATION (:1481)
	effectResurrectNew        = 329 // SharedDefines.h:1677 SPELL_EFFECT_RESURRECT_NEW; the brain's 113 is CANCEL_CONVERSATION (:1461)

	auraPeriodicDamage        = 3  // SpellAuraDefines.h:90 SPELL_AURA_PERIODIC_DAMAGE
	auraPeriodicHeal          = 8  // SpellAuraDefines.h:95 SPELL_AURA_PERIODIC_HEAL
	auraModTaunt              = 11 // SpellAuraDefines.h:98 SPELL_AURA_MOD_TAUNT
	auraObsModHealth          = 20 // SpellAuraDefines.h:107 SPELL_AURA_OBS_MOD_HEALTH
	auraPeriodicLeech         = 53 // SpellAuraDefines.h:140 SPELL_AURA_PERIODIC_LEECH
	auraPeriodicDamagePercent = 89 // SpellAuraDefines.h:176 SPELL_AURA_PERIODIC_DAMAGE_PERCENT
)

// Flags reports what the spell is, from its attributes and effects, in the bit names of
// internal/spells (the Flags the Turtle table uses). The rule set is internal/spells.FlagsOf's,
// effect for effect, with ForeverCore's effect and aura ids; an aura's damage, heal or taunt
// counts only when the effect applies that aura. The interrupt bits follow the server, not the
// 1.12 brain's template numbers: internal/spells.FlagsOf reads bit 0 of both columns as movement
// and bit 2 of both as interruptible, but ForeverCore's cast-side column is SpellInterruptFlags,
// whose bit 0 is Movement and whose bit 2 is Stun. FlagInterruptible is therefore what
// SpellInfo::CanBeInterrupted (SpellInfo.cpp:1807-1816) answers from the data this table holds:
// a channel with Damage or EnteringCombat, DamageCancels, or PreventionType SILENCE. The server
// also asks the target's mechanic immunity and PREVENT_INTERRUPT auras, which are live state
// this table does not have; DamageCancelsPlayerOnly (player targets only) and attr7's
// NO_UI_NOT_INTERRUPTIBLE are not read, the latter because attr7 is not a column.
func (s Spell) Flags() spells.Flags {
	var fl spells.Flags
	set := func(cond bool, f spells.Flags) {
		if cond {
			fl |= f
		}
	}
	set(s.Attr0&attr0Passive != 0, spells.FlagPassive)
	set(s.Attr0&attr0Ranged != 0, spells.FlagRanged)
	set(s.Attr0&attr0NextSwing != 0, spells.FlagNextSwing)
	set(s.Attr1&attr1Channeled != 0, spells.FlagChanneled)
	set(s.Attr1&attr1ComboPoints != 0, spells.FlagComboPoints)
	set(s.Attr0&attr0Debuff != 0, spells.FlagHarmful)
	set(s.Attr0&attr0NotInCombat != 0, spells.FlagNotInCombat)
	set(s.Attr0&attr0StealthOnly != 0, spells.FlagStealthOnly)
	set(s.InterruptFlags&interruptMoving != 0 ||
		s.ChannelInterruptFlags&channelInterruptMoving != 0, spells.FlagMoveInterrupts)
	set(s.ChannelInterruptFlags&(channelInterruptDamage|channelInterruptCombat) != 0 ||
		s.InterruptFlags&interruptDamageCancels != 0 ||
		s.Prevention&preventionSilence != 0, spells.FlagInterruptible)
	set(s.Attr2&attr2AutoRepeat != 0, spells.FlagAutoRepeat)
	set(s.Attr0&attr0CooldownOnEvent != 0, spells.FlagCooldownOnFade)
	for _, e := range s.Effects {
		appliesAura := false
		switch e.Effect {
		case effectSchoolDamage, effectHealthLeech, effectWeaponNoSchool, effectWeaponPercent,
			effectWeaponDamage, effectNormalizedWeapon:
			fl |= spells.FlagDamage
		case effectHeal, effectHealMaxHealth, effectHealMechanical:
			fl |= spells.FlagHeal
		case effectApplyAura, effectPersistentAreaAura, effectApplyAreaAuraParty,
			effectApplyAreaAuraRaid, effectApplyAreaAuraFriend, effectApplyAreaAuraEnemy,
			effectApplyAreaAuraOwner:
			fl |= spells.FlagAura
			appliesAura = true
		case effectDispel, effectDispelMechanic:
			fl |= spells.FlagDispel
		case effectInterruptCast:
			fl |= spells.FlagInterrupt
		case effectResurrect, effectResurrectNew:
			fl |= spells.FlagResurrect
		case effectEnergize:
			fl |= spells.FlagEnergize
		case effectAttackMe:
			fl |= spells.FlagTaunt
		}
		if appliesAura {
			switch e.Aura {
			case auraPeriodicDamage, auraPeriodicLeech, auraPeriodicDamagePercent:
				fl |= spells.FlagDamage
			case auraPeriodicHeal, auraObsModHealth:
				fl |= spells.FlagHeal
			case auraModTaunt:
				fl |= spells.FlagTaunt
			}
		}
	}
	return fl
}

func (s Spell) Meta() spells.Meta {
	m := spells.Meta{
		ID:           s.ID,
		Rank:         s.Rank,
		Level:        uint8(min(s.Level, 255)),
		Power:        s.Power,
		Cost:         s.Cost,
		CostPct:      uint32(s.CostPct + 0.5),
		CastMS:       s.CastMS,
		RangeMin:     s.RangeMin,
		RangeMax:     s.RangeMax,
		CooldownMS:   s.RecoveryMS,
		Category:     uint32(s.Category),
		CategoryCDMS: s.CategoryRecoveryMS,
		GCDCategory:  uint32(s.GCDCategory),
		GCDMS:        uint32(s.GCDMS),
		School:       schoolOf(s.SchoolMask),
		Dispel:       s.Dispel,
		Mechanic:     s.Mechanic,
		DurationMS:   s.DurationMS,
		Flags:        s.Flags(),
	}
	for i, e := range s.Effects {
		if i == len(m.Effects) {
			break
		}
		// Effect.Base is the DB2 base points; the 1.12 shape adds a die roll this table does not
		// carry, so Dice, Sides and PerLevel stay zero and a direct effect reads as its base + 1,
		// the smallest value the 1.12 shape gives one.
		m.Effects[i] = spells.Effect{Effect: uint8(min(e.Effect, 255)), Aura: uint8(max(min(e.Aura, 255), 0)), Base: int32(e.Base)}
	}
	return m
}

// schoolOf turns SpellMisc.SchoolMask (one bit per school) into the 1.12 school number the
// brain's rules use: the lowest bit set, 0 physical through 6 arcane. A multi-school spell
// reads as its first school; 0 when the mask names none.
func schoolOf(mask uint8) uint8 {
	for i := range 8 {
		if mask&(1<<i) != 0 {
			return uint8(i)
		}
	}
	return 0
}

// classSet is the nine class words a spells.tsv row may carry ("" for a crowd-control-only row).
var classSet = map[string]bool{
	"": true, "warrior": true, "paladin": true, "hunter": true, "rogue": true,
	"priest": true, "shaman": true, "mage": true, "warlock": true, "druid": true,
}

const (
	spellsHeaderV1  = "# forever-spells v1 source="
	spellsHeaderV2  = "# forever-spells v2 source="
	spellsColumns   = "id\tname\tclass\tskill_line\trank\tlevel\trecovery_ms\tcategory_recovery_ms\tcategory\tgcd_ms\tgcd_category\tmechanic\tdispel\tattr0"
	spellsColumnsV2 = spellsColumns + "\tschool_mask\tattr1\tattr2\tcast_ms\tduration_ms\trange_min\trange_max\trange_min_friend\trange_max_friend\tpower\tcost\tcost_pct\tprevention\tinterrupt_flags\tchannel_interrupt_flags\teffects"
	namesHeader     = "# forever-spell-names v1 source="
	namesColumns    = "id\tname"
)

// Table is the parsed spell data: the class/CC rows by id, every name by id,
// and the ids of each name for case-insensitive lookup.
type Table struct {
	byID   map[uint32]Spell
	names  map[uint32]string
	byName map[string][]uint32
	source string // the schema the data came from, from the header
	meta   bool   // the rows carried the v2 columns
	loaded bool
}

// Parse reads the spells and names files (plain readers; the caller unzips).
func Parse(spells io.Reader, names io.Reader) (*Table, error) {
	t := &Table{byID: map[uint32]Spell{}, names: map[uint32]string{}, byName: map[string][]uint32{}}
	spellSource, err := parseSpells(t, spells)
	if err != nil {
		return nil, err
	}
	nameSource, err := parseNames(t, names)
	if err != nil {
		return nil, err
	}
	if spellSource != nameSource {
		return nil, fmt.Errorf("names.tsv: line 1: source %q differs from spells.tsv source %q", nameSource, spellSource)
	}
	t.source = spellSource
	for key, ids := range t.byName {
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		// An id in both files names one spell: keep each id once per lower-case name.
		seen := make(map[uint32]bool, len(ids))
		uniq := ids[:0]
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				uniq = append(uniq, id)
			}
		}
		t.byName[key] = uniq
	}
	t.loaded = true
	return t, nil
}

// parseSpells reads the spells.tsv rows into the table, keeping the stored rank as-is; it returns
// the source. A v1 file has the first 14 columns; a v2 file appends the meta columns.
func parseSpells(t *Table, r io.Reader) (string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	line := 0
	var source string
	var lastID uint32 // rows are sorted by id
	first := true
	v2 := false
	addName := func(id uint32, name string) {
		key := strings.ToLower(name)
		t.byName[key] = append(t.byName[key], id)
	}
	next := func() bool { ok := sc.Scan(); line++; return ok }
	if !next() {
		if err := sc.Err(); err != nil {
			return "", fmt.Errorf("spells.tsv: line 1: %v", err)
		}
		return "", fmt.Errorf("spells.tsv: line 1: want header %q", spellsHeaderV1+"<schema>")
	}
	head := sc.Text()
	switch {
	case strings.HasPrefix(head, spellsHeaderV2) && len(head) > len(spellsHeaderV2):
		source = head[len(spellsHeaderV2):]
		v2 = true
	case strings.HasPrefix(head, spellsHeaderV1) && len(head) > len(spellsHeaderV1):
		source = head[len(spellsHeaderV1):]
	default:
		return "", fmt.Errorf("spells.tsv: line 1: unknown header %q", head)
	}
	columns, fields := spellsColumns, 14
	if v2 {
		columns, fields = spellsColumnsV2, 30
		t.meta = true
	}
	if !next() {
		return "", fmt.Errorf("spells.tsv: line 2: want %q", columns)
	}
	if sc.Text() != columns {
		return "", fmt.Errorf("spells.tsv: line 2: unknown columns %q; want %q", sc.Text(), columns)
	}
	for next() {
		text := sc.Text()
		fs := strings.Split(text, "\t")
		if len(fs) != fields {
			return "", fmt.Errorf("spells.tsv: line %d: %d fields; want %d", line, len(fs), fields)
		}
		id, err := parseU32(fs[0], 32)
		if err != nil {
			return "", fmt.Errorf("spells.tsv: line %d: bad id %q", line, fs[0])
		}
		name := fs[1]
		class := fs[2]
		if err := checkName(name); err != nil {
			return "", fmt.Errorf("spells.tsv: line %d: bad name: %v", line, err)
		}
		if !classSet[class] {
			return "", fmt.Errorf("spells.tsv: line %d: bad class %q", line, class)
		}
		nums := fs[3:14]
		parsed := make([]uint64, len(nums))
		widths := []int{16, 8, 16, 32, 32, 16, 16, 16, 8, 8, 32}
		for i, s := range nums {
			v, err := parseU32(s, widths[i])
			if err != nil {
				return "", fmt.Errorf("spells.tsv: line %d: bad number %q", line, s)
			}
			parsed[i] = uint64(v)
		}
		if _, dup := t.byID[id]; dup {
			return "", fmt.Errorf("spells.tsv: line %d: id %d twice", line, id)
		}
		if !first && id <= lastID {
			return "", fmt.Errorf("spells.tsv: line %d: id %d out of order", line, id)
		}
		first = false
		lastID = id
		spell := Spell{
			ID: id, Name: name, Class: class,
			SkillLine: uint16(parsed[0]), Rank: uint8(parsed[1]), Level: uint16(parsed[2]),
			RecoveryMS: uint32(parsed[3]), CategoryRecoveryMS: uint32(parsed[4]),
			Category: uint16(parsed[5]), GCDMS: uint16(parsed[6]), GCDCategory: uint16(parsed[7]),
			Mechanic: uint8(parsed[8]), Dispel: uint8(parsed[9]), Attr0: uint32(parsed[10]),
		}
		if v2 {
			if err := parseMeta(fs[14:], &spell); err != nil {
				return "", fmt.Errorf("spells.tsv: line %d: %v", line, err)
			}
		}
		t.byID[id] = spell
		addName(id, name)
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("spells.tsv: line %d: %v", line, err)
	}
	return source, nil
}

// parseMeta reads the v2 columns after attr0 into the spell.
func parseMeta(fs []string, s *Spell) error {
	u := func(i int, bits int) (uint64, error) {
		v, err := parseU32(fs[i], bits)
		if err != nil {
			return 0, fmt.Errorf("bad %s %q", metaColumns[i], fs[i])
		}
		return uint64(v), nil
	}
	school, err := u(0, 8)
	if err != nil {
		return err
	}
	attr1, err := u(1, 32)
	if err != nil {
		return err
	}
	attr2, err := u(2, 32)
	if err != nil {
		return err
	}
	cast, err := u(3, 32)
	if err != nil {
		return err
	}
	dur, err := parseInt(fs[4], 32)
	if err != nil {
		return fmt.Errorf("bad %s %q", metaColumns[4], fs[4])
	}
	var ranges [4]float32
	for i := range ranges {
		v, err := parseF32(fs[5+i])
		if err != nil {
			return fmt.Errorf("bad %s %q", metaColumns[5+i], fs[5+i])
		}
		ranges[i] = v
	}
	power, err := parseInt(fs[9], 8)
	if err != nil {
		return fmt.Errorf("bad %s %q", metaColumns[9], fs[9])
	}
	cost, err := u(10, 32)
	if err != nil {
		return err
	}
	costPct, err := parseF32(fs[11])
	if err != nil {
		return fmt.Errorf("bad %s %q", metaColumns[11], fs[11])
	}
	prevention, err := u(12, 32)
	if err != nil {
		return err
	}
	interrupt, err := u(13, 32)
	if err != nil {
		return err
	}
	channel, err := u(14, 32)
	if err != nil {
		return err
	}
	effects, err := parseEffects(fs[15])
	if err != nil {
		return fmt.Errorf("%s: %v", metaColumns[15], err)
	}
	s.SchoolMask = uint8(school)
	s.Attr1, s.Attr2 = uint32(attr1), uint32(attr2)
	s.CastMS = uint32(cast)
	s.DurationMS = int32(dur)
	s.RangeMin, s.RangeMax, s.RangeMinFriend, s.RangeMaxFriend = ranges[0], ranges[1], ranges[2], ranges[3]
	s.Power = int8(power)
	s.Cost = uint32(cost)
	s.CostPct = costPct
	s.Prevention = uint32(prevention)
	s.InterruptFlags = uint32(interrupt)
	s.ChannelInterruptFlags = uint32(channel)
	s.Effects = effects
	return nil
}

// metaColumns names the v2 columns after attr0, in column order, for error messages.
var metaColumns = []string{
	"school_mask", "attr1", "attr2", "cast_ms", "duration_ms", "range_min", "range_max",
	"range_min_friend", "range_max_friend", "power", "cost", "cost_pct", "prevention",
	"interrupt_flags", "channel_interrupt_flags", "effects",
}

// parseEffects reads the effects column: "-" for none, else up to three
// effect:aura:base:target:mechanic groups by EffectIndex.
func parseEffects(text string) ([]Effect, error) {
	if text == "-" {
		return nil, nil
	}
	groups := strings.Split(text, ",")
	if len(groups) > 3 {
		return nil, fmt.Errorf("%d groups; want at most 3", len(groups))
	}
	out := make([]Effect, 0, len(groups))
	for _, g := range groups {
		fs := strings.Split(g, ":")
		if len(fs) != 5 {
			return nil, fmt.Errorf("%q: %d fields; want 5", g, len(fs))
		}
		effect, err := parseU32(fs[0], 16)
		if err != nil {
			return nil, fmt.Errorf("%q: bad effect %q", g, fs[0])
		}
		aura, err := parseInt(fs[1], 16)
		if err != nil {
			return nil, fmt.Errorf("%q: bad aura %q", g, fs[1])
		}
		base, err := parseF32(fs[2])
		if err != nil {
			return nil, fmt.Errorf("%q: bad base %q", g, fs[2])
		}
		target, err := parseInt(fs[3], 16)
		if err != nil {
			return nil, fmt.Errorf("%q: bad target %q", g, fs[3])
		}
		mechanic, err := parseU32(fs[4], 8)
		if err != nil {
			return nil, fmt.Errorf("%q: bad mechanic %q", g, fs[4])
		}
		out = append(out, Effect{
			Effect: uint16(effect), Aura: int16(aura), Base: base,
			Target: int16(target), Mechanic: uint8(mechanic),
		})
	}
	return out, nil
}

// parseNames reads the names.tsv rows into the table; it returns the source.
func parseNames(t *Table, r io.Reader) (string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	line := 0
	var source string
	var lastID uint32
	first := true
	next := func() bool { ok := sc.Scan(); line++; return ok }
	if !next() {
		if err := sc.Err(); err != nil {
			return "", fmt.Errorf("names.tsv: line 1: %v", err)
		}
		return "", fmt.Errorf("names.tsv: line 1: want header %q", namesHeader+"<schema>")
	}
	if !strings.HasPrefix(sc.Text(), namesHeader) || len(sc.Text()) <= len(namesHeader) {
		return "", fmt.Errorf("names.tsv: line 1: unknown header %q", sc.Text())
	}
	source = sc.Text()[len(namesHeader):]
	if !next() {
		return "", fmt.Errorf("names.tsv: line 2: want %q", namesColumns)
	}
	if sc.Text() != namesColumns {
		return "", fmt.Errorf("names.tsv: line 2: unknown columns %q; want %q", sc.Text(), namesColumns)
	}
	for next() {
		text := sc.Text()
		fs := strings.Split(text, "\t")
		if len(fs) != 2 {
			return "", fmt.Errorf("names.tsv: line %d: %d fields; want 2", line, len(fs))
		}
		id, err := parseU32(fs[0], 32)
		if err != nil {
			return "", fmt.Errorf("names.tsv: line %d: bad id %q", line, fs[0])
		}
		if err := checkName(fs[1]); err != nil {
			return "", fmt.Errorf("names.tsv: line %d: bad name: %v", line, err)
		}
		if _, dup := t.names[id]; dup {
			return "", fmt.Errorf("names.tsv: line %d: id %d twice", line, id)
		}
		if !first && id <= lastID {
			return "", fmt.Errorf("names.tsv: line %d: id %d out of order", line, id)
		}
		first = false
		lastID = id
		t.names[id] = fs[1]
		t.byName[strings.ToLower(fs[1])] = append(t.byName[strings.ToLower(fs[1])], id)
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("names.tsv: line %d: %v", line, err)
	}
	return source, nil
}

// parseU32 parses an unsigned decimal in a type of bits width.
func parseU32(s string, bits int) (uint32, error) {
	if s == "" {
		return 0, fmt.Errorf("empty number")
	}
	v, err := strconv.ParseUint(s, 10, bits)
	if err != nil {
		return 0, err
	}
	return uint32(v), nil
}

// parseInt parses a signed decimal in a type of bits width.
func parseInt(s string, bits int) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("empty number")
	}
	return strconv.ParseInt(s, 10, bits)
}

// parseF32 parses a decimal into a 32-bit float.
func parseF32(s string) (float32, error) {
	if s == "" {
		return 0, fmt.Errorf("empty number")
	}
	v, err := strconv.ParseFloat(s, 32)
	if err != nil {
		return 0, err
	}
	return float32(v), nil
}

// checkName refuses an empty name or one with a tab or a newline.
func checkName(name string) error {
	if name == "" {
		return fmt.Errorf("empty name")
	}
	if strings.ContainsAny(name, "\t\n\r") {
		return fmt.Errorf("bad name %q", name)
	}
	return nil
}

// openSpells reads the spells table and the names table at the root of fsys: names.tsv.gz first,
// then plain names.tsv (the testdata form). It returns the two files' bytes.
func openSpells(fsys fs.FS) (spells, names []byte, err error) {
	var sf fs.File
	sf, err = fsys.Open("spells.tsv")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = sf.Close() }()
	spells, err = io.ReadAll(sf)
	if err != nil {
		return nil, nil, fmt.Errorf("spells.tsv: %v", err)
	}
	readPlain := func() ([]byte, error) {
		var nf fs.File
		nf, err = fsys.Open("names.tsv")
		if err != nil {
			return nil, err
		}
		defer func() { _ = nf.Close() }()
		return io.ReadAll(nf)
	}
	var nf fs.File
	nf, err = fsys.Open("names.tsv.gz")
	if err != nil {
		names, err = readPlain()
		return spells, names, err
	}
	defer func() { _ = nf.Close() }()
	var gz *gzip.Reader
	gz, err = gzip.NewReader(nf)
	if err != nil {
		return nil, nil, fmt.Errorf("names.tsv.gz: %v", err)
	}
	names, err = io.ReadAll(gz)
	_ = gz.Close()
	if err != nil {
		return nil, nil, fmt.Errorf("names.tsv.gz: %v", err)
	}
	return spells, names, nil
}

// Load reads spells.tsv and names.tsv.gz (or plain names.tsv, for testdata) at the root of fsys.
func Load(fsys fs.FS) (*Table, error) {
	spells, names, err := openSpells(fsys)
	if err != nil {
		return nil, err
	}
	return Parse(bytes.NewReader(spells), bytes.NewReader(names))
}

// Loaded reports whether the table holds data.
func (t *Table) Loaded() bool { return t != nil && t.loaded }

// HasMeta reports whether the rows carry the v2 numbers: school, attributes 1 and 2, cast time,
// duration, range, power cost, prevention, interrupts and effects. A v1 table holds them all zero.
func (t *Table) HasMeta() bool { return t != nil && t.meta }

// Source is the schema the data came from, from the header.
func (t *Table) Source() string {
	if t == nil {
		return ""
	}
	return t.source
}

// Lookup returns the spell row for id. Its Effects slice is a copy, so a caller that edits a
// result cannot change the table's rows or race with another lookup.
func (t *Table) Lookup(id uint32) (Spell, bool) {
	s, ok := t.byID[id]
	if ok && len(s.Effects) > 0 {
		s.Effects = append([]Effect(nil), s.Effects...)
	}
	return s, ok
}

// Name returns the spell's name: the names file first, then the spells row; "" when neither has it.
func (t *Table) Name(id uint32) string {
	if n, ok := t.names[id]; ok {
		return n
	}
	if s, ok := t.byID[id]; ok {
		return s.Name
	}
	return ""
}

// IDsByName returns the ids of a name, case-insensitive, trimmed, ascending, from both files.
func (t *Table) IDsByName(name string) []uint32 {
	ids := t.byName[strings.ToLower(strings.TrimSpace(name))]
	out := append([]uint32(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// HasName reports whether any row carries the name.
func (t *Table) HasName(name string) bool { return len(t.IDsByName(name)) > 0 }

// ClassOf returns the spell's class word, "" when the id is not a class row.
func (t *Table) ClassOf(id uint32) string {
	s, ok := t.byID[id]
	if !ok {
		return ""
	}
	return s.Class
}

// FirstRankLevel returns the lowest level above 0 among the class rows of a name.
func (t *Table) FirstRankLevel(name string) (int, bool) {
	best := 0
	found := false
	for _, id := range t.IDsByName(name) {
		s, ok := t.byID[id]
		if !ok || s.Class == "" || s.Level == 0 {
			continue
		}
		if !found || int(s.Level) < best {
			best, found = int(s.Level), true
		}
	}
	return best, found
}
