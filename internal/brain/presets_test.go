package brain

import "testing"

// TestPresetForRotation: a rotation plays the preset that carries it (no second apply) or the one whose class list
// it replaces; a spec preset that already holds the rotation is not applied again.
func TestPresetForRotation(t *testing.T) {
	cases := []struct {
		rotation string
		preset   string
		apply    bool
	}{
		{"fire_mage", "fire_mage", false},               // the preset carries rot:fire_mage
		{"frost_mage", "frost_mage", true},              // the preset's own mage_frost is replaced
		{"fury_warrior", "fury_warrior", true},          // warrior_melee and warrior_fury
		{"arms_warrior", "arms_warrior", true},          // warrior_melee and warrior_arms
		{"kb_protection_paladin", "protection_paladin", false},
		{"kb_feral_bear_druid", "bear_tank_druid", true},
		{"kb_affliction_warlock", "affliction_warlock", true},
		{"kb_arcane_mage", "frost_mage", true},
		{"kb_enhancement_tank_shaman", "tank_shaman", false},
	}
	for _, tc := range cases {
		rot, err := RotationNamed(tc.rotation)
		if err != nil {
			t.Fatalf("%s: %v", tc.rotation, err)
		}
		preset, apply, err := PresetForRotation(rot)
		if err != nil {
			t.Errorf("%s: %v", tc.rotation, err)
			continue
		}
		if preset != tc.preset || apply != tc.apply {
			t.Errorf("%s: preset %q apply %v, want %q %v", tc.rotation, preset, apply, tc.preset, tc.apply)
		}
	}
}
