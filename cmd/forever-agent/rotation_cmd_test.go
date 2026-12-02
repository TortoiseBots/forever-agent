package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotationCommand(t *testing.T) {
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := rotationCmd(args, &out, &errb)
		return code, out.String(), errb.String()
	}
	code, out, _ := run("list")
	if code != exitOK || !strings.Contains(out, "frost_mage") || !strings.Contains(out, "arms_warrior") || !strings.Contains(out, "replaces mage_frost") {
		t.Fatalf("%d %s", code, out)
	}
	code, out, _ = run("show", "--level", "44", "frost_mage")
	if code != exitOK || !strings.Contains(out, "frostbolt") || !strings.Contains(out, "level 44: id 10179 rank 8") {
		t.Fatalf("%d %s", code, out)
	}
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(good, []byte(`{"version":1,"name":"mine","class":"mage","replaces":["mage_frost"],"priorities":[{"id":"bolt","spell":"Frostbolt","level":4}]}`), 0o600)
	os.WriteFile(bad, []byte(`{"version":1,"name":"mine","class":"mage","replaces":["mage_frost"],"priorities":[{"id":"bolt","spell":"Frostbolt","level":9}]}`), 0o600)
	if code, out, _ = run("check", good); code != exitOK || !strings.Contains(out, "good.json: ok") {
		t.Fatalf("%d %s", code, out)
	}
	if code, _, errs := run("check", good, bad); code == exitOK || !strings.Contains(errs, "bad.json") || !strings.Contains(errs, "learned at level") {
		t.Fatalf("%d %s", code, errs)
	}
	if code, out, _ = run("show", good); code != exitOK || !strings.Contains(out, "rotation mine") {
		t.Fatalf("a file by path: %d %s", code, out)
	}
	for _, args := range [][]string{{}, {"nope"}, {"show"}, {"check"}, {"show", "no_such_rotation"}} {
		if code, _, _ := run(args...); code == exitOK {
			t.Errorf("%v was accepted", args)
		}
	}
	// A file name that starts with a dash is read after --, which ends the flags.
	t.Chdir(t.TempDir())
	os.WriteFile("-mine.json", []byte(`{"version":1,"name":"mine_dash","class":"mage","replaces":["mage_frost"],"priorities":[{"id":"bolt","spell":"Frostbolt","level":4}]}`), 0o600)
	if code, out, _ := run("check", "--", "-mine.json"); code != exitOK || !strings.Contains(out, "-mine.json: ok") {
		t.Fatalf("a dash file after --: %d %s", code, out)
	}
}

// TestRotationCommandForever checks rotation files against the Forever spell data: a file that
// validates, one that names an unknown spell, one with another class's spell, and a table from
// --spells DIR.
func TestRotationCommandForever(t *testing.T) {
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := rotationCmd(args, &out, &errb)
		return code, out.String(), errb.String()
	}
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// The levels and ranks are the Forever table's: Frostbolt's first rank is level 4, Frost Nova's level 10.
	good := write("forever_frost_mage.json", `{"version":1,"name":"forever_frost_mage","class":"mage","spec":"frost","replaces":["mage_frost"],
 "notes":"the frost priority list, checked against the Forever spell data","sources":["the Forever spell data (Classic 1.60)"],
 "priorities":[
  {"id":"frost_nova","spell":"Frost Nova","level":10,"target":"melee_mob","when":{"mobs_in_reach_min":2}},
  {"id":"frostbolt","spell":"Frostbolt","level":4,"target":"fight"}]}`)
	unknown := write("unknown.json", `{"version":1,"name":"forever_unknown","class":"mage","replaces":["mage_frost"],"priorities":[{"id":"doom","spell":"Frostbolt Of Doom","level":4}]}`)
	wrongClass := write("wrong_class.json", `{"version":1,"name":"forever_wrong_class","class":"mage","replaces":["mage_frost"],"priorities":[{"id":"strike","spell":"Heroic Strike","level":1}]}`)
	if code, out, _ := run("check", "--forever", good); code != exitOK || !strings.Contains(out, "forever_frost_mage.json: ok") {
		t.Fatalf("%d %s", code, out)
	}
	if code, _, errs := run("check", "--forever", unknown); code == exitOK || !strings.Contains(errs, `no spell is named "Frostbolt Of Doom"`) {
		t.Fatalf("%d %s", code, errs)
	}
	if code, _, errs := run("check", "--forever", wrongClass); code == exitOK || !strings.Contains(errs, "a warrior spell, and the file is for a mage") {
		t.Fatalf("%d %s", code, errs)
	}
	// A name two classes share keeps the file's own chain: the shaman's Cure Poison id is not a
	// druid spell, and the druid's level and the hunter's ranks are not lent to the other class.
	shamanID := write("druid_cure_poison_shaman.json", `{"version":1,"name":"forever_cure_shaman","class":"druid","replaces":["druid_cat"],"priorities":[{"id":"cure","spell_id":526}]}`)
	druidID := write("druid_cure_poison.json", `{"version":1,"name":"forever_cure_druid","class":"druid","replaces":["druid_cat"],"priorities":[{"id":"cure","spell_id":8946}]}`)
	shamanLevel := write("druid_cure_poison_16.json", `{"version":1,"name":"forever_cure_16","class":"druid","replaces":["druid_cat"],"priorities":[{"id":"cure","spell":"Cure Poison","level":16}]}`)
	hunterRank := write("hunter_lacerate_rank_6.json", `{"version":1,"name":"forever_lacerate_6","class":"hunter","replaces":["hunter_marksman"],"priorities":[{"id":"lac","spell":"Lacerate","level":30,"rank":6}]}`)
	if code, _, errs := run("check", "--forever", shamanID); code == exitOK || !strings.Contains(errs, "a shaman spell, and the file is for a druid") {
		t.Fatalf("%d %s", code, errs)
	}
	if code, out, _ := run("check", "--forever", druidID); code != exitOK || !strings.Contains(out, "druid_cure_poison.json: ok") {
		t.Fatalf("%d %s", code, out)
	}
	if code, _, errs := run("check", "--forever", shamanLevel); code == exitOK || !strings.Contains(errs, "learned at level [14]") {
		t.Fatalf("%d %s", code, errs)
	}
	if code, _, errs := run("check", "--forever", hunterRank); code == exitOK || !strings.Contains(errs, "no rank 6") {
		t.Fatalf("%d %s", code, errs)
	}
	// show reads the same source: level 20 Frostbolt is rank 4, id 7322 in the Forever data.
	if code, out, _ := run("show", "--forever", "--level", "20", good); code != exitOK || !strings.Contains(out, "rotation forever_frost_mage") ||
		!strings.Contains(out, "level 20: id 7322 rank 4") {
		t.Fatalf("%d %s", code, out)
	}
	// --spells DIR reads that directory's spells.tsv and names.tsv instead of the table in the build.
	spellsDir := t.TempDir()
	writeAt := func(dir, name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeAt(spellsDir, "spells.tsv", "# forever-spells v1 source=TESTDATA\n"+
		"id\tname\tclass\tskill_line\trank\tlevel\trecovery_ms\tcategory_recovery_ms\tcategory\tgcd_ms\tgcd_category\tmechanic\tdispel\tattr0\n"+
		"116\tFrostbolt\tmage\t6\t1\t4\t0\t0\t0\t1500\t133\t0\t1\t0\n")
	writeAt(spellsDir, "names.tsv", "# forever-spell-names v1 source=TESTDATA\nid\tname\n116\tFrostbolt\n")
	bolt := write("bolt.json", `{"version":1,"name":"forever_bolt","class":"mage","replaces":["mage_frost"],"priorities":[{"id":"bolt","spell":"Frostbolt","level":4}]}`)
	badLevel := write("bolt_level_9.json", `{"version":1,"name":"forever_bolt_9","class":"mage","replaces":["mage_frost"],"priorities":[{"id":"bolt","spell":"Frostbolt","level":9}]}`)
	if code, out, _ := run("check", "--spells", spellsDir, bolt); code != exitOK || !strings.Contains(out, "bolt.json: ok") {
		t.Fatalf("%d %s", code, out)
	}
	if code, _, errs := run("check", "--spells", spellsDir, badLevel); code == exitOK || !strings.Contains(errs, "file says 9") {
		t.Fatalf("%d %s", code, errs)
	}
	// Frost Nova is not in that table: the same file that passes on the embedded data fails on it.
	if code, _, errs := run("check", "--spells", spellsDir, good); code == exitOK || !strings.Contains(errs, "Frost Nova") {
		t.Fatalf("%d %s", code, errs)
	}
	if code, _, errs := run("check", "--spells", filepath.Join(dir, "no_such_dir"), bolt); code == exitOK || !strings.Contains(errs, "no_such_dir") {
		t.Fatalf("%d %s", code, errs)
	}
}
