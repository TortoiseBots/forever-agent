package brain

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// ClassPresets is the preset a class plays in a role when a run names none: one per class and role. The role is "dps"
// unless the caller says otherwise. A class without a preset for the role is refused with the roles it has.
//
// This is the table `forever dungeon-play --brain` reads when its value names a rotation instead of a preset: the
// rotation replaces the class list of the preset that role plays, as a dungeon run's leader mode does on the Turtle
// side.
var ClassPresets = map[uint8]map[string]string{
	ClassWarrior: {"dps": "arms_warrior", "tank": "tank_warrior"},
	ClassPaladin: {"dps": "ret_paladin", "healer": "holy_paladin"},
	ClassHunter:  {"dps": "marksman_hunter"},
	ClassRogue:   {"dps": "combat_rogue"},
	ClassPriest:  {"dps": "shadow_priest", "healer": "holy_priest"},
	ClassShaman:  {"dps": "enhancement_shaman", "healer": "resto_shaman"},
	ClassMage:    {"dps": "frost_mage"},
	ClassWarlock: {"dps": "affliction_warlock"},
	ClassDruid:   {"dps": "feral_cat_druid", "tank": "bear_tank_druid", "healer": "resto_druid"},
}

// DefaultPreset is the preset of a class and role. An empty role is "dps". A class the brain does not know, and a role
// the class has no preset for, are errors that name what the table holds.
func DefaultPreset(class uint8, role string) (string, error) {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		role = "dps"
	}
	rows, ok := ClassPresets[class]
	if !ok {
		return "", fmt.Errorf("the character's class (%d) is not known to the brain: pass brain", class)
	}
	if p, ok := rows[role]; ok {
		return p, nil
	}
	have := make([]string, 0, len(rows))
	for r := range rows {
		have = append(have, r)
	}
	sort.Strings(have)
	return "", fmt.Errorf("%s has no default preset for the role %q (it has %s): pass brain", ClassOf(class).Name, role, strings.Join(have, ", "))
}

// PresetForRotation is the preset a rotation belongs to, and whether the rotation must be applied to it. A rotation
// file either replaces a class list of a preset (apply true) or a spec preset already carries it (apply false: the
// preset's list has "rot:<name>").
//
// The preset is the one the rotation's KB reference names (its `kb.preset`), else the spec_named one (the rotation's
// spec and class, e.g. protection_paladin), when it exists and really holds the rotation or everything it replaces;
// else the one preset whose list contains every strategy the rotation replaces. An add-mode rotation (it replaces
// nothing) belongs to the preset that holds role_healer. Ambiguity is an error naming the presets: the caller passes
// the preset name instead.
func PresetForRotation(r *Rotation) (preset string, apply bool, err error) {
	if r == nil {
		return "", false, fmt.Errorf("no rotation")
	}
	token := "rot:" + r.Name
	base := func(name string) ([]string, bool) {
		_, names, err := ResolveFor([]string{name}, ResolveOpts{})
		return names, err == nil
	}
	holds := func(names []string) bool {
		if slices.Contains(names, token) {
			return true
		}
		if r.Mode == "add" {
			return slices.Contains(names, "role_healer")
		}
		if len(r.Replaces) == 0 {
			return false
		}
		for _, rep := range r.Replaces {
			if !slices.Contains(names, rep) {
				return false
			}
		}
		return true
	}
	// A KB rotation names the preset it was written for; it is the first word, ahead of the name guess.
	if r.KB != nil && r.KB.Preset != "" {
		if names, ok := base(r.KB.Preset); ok && holds(names) {
			return r.KB.Preset, !slices.Contains(names, token), nil
		}
	}
	specName := strings.ToLower(strings.TrimSpace(r.Spec + "_" + r.Class))
	if names, ok := base(specName); ok && holds(names) {
		return specName, !slices.Contains(names, token), nil
	}
	var matches []string
	for name := range presets {
		if name == specName {
			continue
		}
		if names, ok := base(name); ok && holds(names) {
			matches = append(matches, name)
		}
	}
	switch len(matches) {
	case 0:
		return "", false, fmt.Errorf("rotation %q replaces nothing of any preset", r.Name)
	case 1:
		names, _ := base(matches[0])
		return matches[0], !slices.Contains(names, token), nil
	}
	sort.Strings(matches)
	return "", false, fmt.Errorf("rotation %q fits more than one preset (%s): pass the preset name with the rotation", r.Name, strings.Join(matches, ", "))
}
