package brain

// The Forever class-default rotations (#313 piece 1 phase 6): one forever_<spec>_<class>.json per
// ClassPresets "dps" default, checked against the Forever spell data the binary embeds. This is the
// CI check the phase asks for: a file naming a Turtle-only spell, or a level the Forever data does
// not give its first rank, fails here instead of on a live session.

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/foreverspells"
)

// foreverCheckpoints are the character levels a forever_ rotation is checked at: every spell of an
// entry whose first rank is learnt by then must have a rank the class casts at that level.
var foreverCheckpoints = []int{10, 20, 30, 40, 50, 60}

// foreverFiles reads the forever_*.json built-ins from the embedded folder.
func foreverFiles(t *testing.T) map[string][]byte {
	t.Helper()
	ents, err := fs.ReadDir(builtinRotationFiles, "rotations")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "forever_") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := builtinRotationFiles.ReadFile("rotations/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = data
	}
	return out
}

// classIDsByName maps the nine class words to the brain's class ids.
func classIDsByName() map[string]uint8 {
	out := map[string]uint8{}
	for id, ci := range classTable {
		out[ci.Name] = id
	}
	return out
}

func TestForeverRotationsCheckAgainstForeverData(t *testing.T) {
	if !foreverspells.Default().Loaded() {
		t.Fatal("no Forever spell data is embedded: the forever_ rotations cannot be checked")
	}
	src := ForeverSpells{}
	classes := classIDsByName()
	files := foreverFiles(t)
	if len(files) != 9 {
		t.Errorf("%d forever_ rotation files, want the nine class defaults", len(files))
	}
	for name, data := range files {
		r, err := ParseRotationWith(data, src)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want := strings.TrimSuffix(name, ".json")
		if r.Name != want {
			t.Errorf("%s: the file names the rotation %q", name, r.Name)
		}
		if len(r.Sources) == 0 || r.Notes == "" {
			t.Errorf("%s: a rotation names its sources and says what it plays", name)
		}
		id, ok := classes[r.Class]
		if !ok {
			t.Errorf("%s: class %q is not one of the nine", name, r.Class)
			continue
		}
		preset, err := DefaultPreset(id, "dps")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got, apply, err := PresetForRotation(r)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got != preset || !apply {
			t.Errorf("%s: plays in %s (apply %v), want the class default %s", name, got, apply, preset)
		}
		// The engine keys actions by name: an entry id another active strategy defines would silently
		// replace it (or be replaced), so the file must resolve in its preset with no clash.
		if err := CheckParams(Params{Strategies: []string{preset}, Rotation: r.Name}); err != nil {
			t.Errorf("%s in %s: %v", name, preset, err)
		}
		for _, level := range foreverCheckpoints {
			for _, p := range r.Priorities {
				if p.Spell == "" || p.Talent || p.Level == 0 || p.Level > level {
					continue
				}
				ids := classIDs(src, src.IDsByName(p.Spell), r.Class)
				if rankAt(src, ids, level) == 0 {
					t.Errorf("%s/%s: no rank of %s at level %d (the file says its first rank is %d)", name, p.ID, p.Spell, level, p.Level)
				}
			}
		}
	}
}

// TestForeverRotationsLeaveTurtleResolutionAlone pins risk b: the Turtle presets resolve to the
// same strategies as before, never to a forever_ file.
func TestForeverRotationsLeaveTurtleResolutionAlone(t *testing.T) {
	for id, roles := range ClassPresets {
		preset, ok := roles["dps"]
		if !ok {
			t.Errorf("%s has no dps default", ClassOf(id).Name)
			continue
		}
		_, names, err := ResolveFor([]string{preset}, ResolveOpts{})
		if err != nil {
			t.Errorf("%s: %v", preset, err)
			continue
		}
		if slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "rot:forever_") }) {
			t.Errorf("%s: a Turtle session resolved a Forever rotation: %v", preset, names)
		}
	}
	// The frost mage's class list is the one a forever file replaces: without one it is still there.
	_, names, err := ResolveFor([]string{"frost_mage"}, ResolveOpts{})
	if err != nil || !slices.Contains(names, "mage_frost") {
		t.Fatalf("frost_mage without a rotation: %v %v", names, err)
	}
}

// TestForeverRotationCheckRefusesATurtleOnlySpell is the failure the CI check must give: a file
// naming a spell the Forever data does not carry fails with the spell's name.
func TestForeverRotationCheckRefusesATurtleOnlySpell(t *testing.T) {
	fixture := `{"version":1,"name":"fixture_turtle_only","class":"warlock","spec":"affliction",
	 "replaces":["warlock_affliction"],
	 "priorities":[{"id":"dark_harvest","spell":"Dark Harvest","talent":true,"target":"fight","when":{}}]}`
	_, err := ParseRotationWith([]byte(fixture), ForeverSpells{})
	if err == nil {
		t.Fatal("a Turtle-only spell passed the Forever check")
	}
	if !strings.Contains(err.Error(), "Dark Harvest") {
		t.Fatalf("the refusal does not name the spell: %v", err)
	}
	// The same file is what the check must not refuse when the spell is in the data: the name is
	// only refused because the Forever table has no row for it.
	if _, err := ParseRotationWith([]byte(strings.Replace(fixture, "Dark Harvest", "Shadow Bolt", 1)), ForeverSpells{}); err != nil {
		t.Fatalf("Shadow Bolt is in the Forever data: %v", err)
	}
}

func TestForeverRotationFilesAreNamedForTheirPreset(t *testing.T) {
	classes := classIDsByName()
	for name, data := range foreverFiles(t) {
		r, err := ParseRotationWith(data, ForeverSpells{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		id := classes[r.Class]
		preset, err := DefaultPreset(id, "dps")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		// forever_<spec>_<class> holds the class word last and the preset's own spec in front of it;
		// the preset name is not always spec_class (ret_paladin, marksman_hunter), so the spec comes from
		// the file's `spec` and the check is that the name is built from the file's own fields.
		want := fmt.Sprintf("forever_%s_%s", r.Spec, r.Class)
		if r.Name != want {
			t.Errorf("%s: %s is a %s %s rotation, so its name should be %s", name, r.Name, r.Spec, r.Class, want)
		}
		if _, apply, err := PresetForRotation(r); err != nil || !apply || preset == "" {
			t.Errorf("%s: not playable as %s: %v", name, preset, err)
		}
	}
}
