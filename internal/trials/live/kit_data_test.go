package live

// The #115 druid kit: the Forever overlay's specs.json had only priest/holy, so
// a Balance druid had no Forever-proved talent kit. The overlay now carries one,
// and every id of it is checked against the generated Forever spell table
// (internal/foreverspells, tools/foreverspellgen from the 1.60 spell data): a
// hand-typed id that the table does not know fails here.

import (
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/foreverspells"
	"github.com/pjerra/forever-agent/internal/trials/pyjson"
	"github.com/pjerra/forever-agent/internal/trials/trialdefs"
)

// The ForeverCore spec kits carry the core's own spell, never a Turtle-only
// talent: Righteous Defense (51328) and Blade Rush (52507) are not on this
// core, so the paladin protection and rogue combat kits name vanilla
// talents the generated Forever spell table knows.
func TestForeverCoreKitsAskForSpellsTheCoreKnows(t *testing.T) {
	table := foreverspells.Default()
	if !table.Loaded() {
		t.Fatal("this build carries no generated Forever spell table")
	}
	for _, k := range []struct{ class, spec, want string }{
		{"paladin", "protection", "Holy Shield"},
		{"rogue", "combat", "Blade Flurry"},
	} {
		ids := talentKit(k.class, k.spec)
		if len(ids) == 0 {
			t.Fatalf("no %s/%s kit in the Forever overlay", k.class, k.spec)
		}
		names := map[string]bool{}
		for _, id := range ids {
			if id == 51328 || id == 52507 {
				t.Fatalf("%s/%s kit asks for the Turtle-only spell %d", k.class, k.spec, id)
			}
			sp, ok := table.Lookup(id)
			if !ok {
				t.Fatalf("%s/%s kit id %d is not in the Forever spell table", k.class, k.spec, id)
			}
			if sp.Class != k.class {
				t.Fatalf("%s/%s kit id %d (%s) is a %q spell", k.class, k.spec, id, sp.Name, sp.Class)
			}
			names[sp.Name] = true
		}
		if !names[k.want] {
			t.Fatalf("%s/%s kit lacks %s: %v", k.class, k.spec, k.want, ids)
		}
	}
}

// Every blue-gear trial outside the fixtures resolves a ForeverCore kit: a
// class the overlay does not cover would skip the trial with needs=bot_items
// before it scanned or equipped anything (the 2026-11-27 bench skipped 6).
func TestEveryBlueGearTrialResolvesAForeverKit(t *testing.T) {
	for _, path := range trialdefs.Paths() {
		if strings.HasPrefix(path, "_fixtures/") || strings.HasPrefix(path, "smoke-") {
			continue
		}
		raw, err := trialdefs.Read(path)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := pyjson.Unmarshal(raw)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		trial, _ := pyjson.Object(doc)
		if trial == nil {
			continue
		}
		bots := []any{trial["bot"]}
		if extras, ok := pyjson.List(trial["extra_bots"]); ok {
			bots = append(bots, extras...)
		}
		for _, rawBot := range bots {
			bot, _ := pyjson.Object(rawBot)
			if bot == nil {
				continue
			}
			if pyjson.Str(bot["gear"]) != "blue" {
				continue
			}
			class := pyjson.Str(bot["class"])
			level := 0
			if f, ok := pyjson.Num(bot["level"]); ok {
				level = int(f)
			}
			if level <= 0 {
				continue
			}
			kit := botGearKit(class, "blue", level)
			if len(kit) == 0 {
				t.Fatalf("%s: no ForeverCore blue kit for %s level %d", path, class, level)
			}
			for _, item := range kit {
				if item.Entry == 0 || item.Name == "" {
					t.Fatalf("%s: the %s level %d kit has an item without an entry or name: %+v", path, class, level, item)
				}
			}
		}
	}
}

func TestDruidBalanceKitCarriesInnervateAndTheBalanceBasics(t *testing.T) {
	ids := talentKit("druid", "balance")
	if len(ids) == 0 {
		t.Fatal("no druid/balance kit from specs.json")
	}
	table := foreverspells.Default()
	if !table.Loaded() {
		t.Fatal("this build carries no generated Forever spell table")
	}
	names := map[string]uint32{}
	for _, id := range ids {
		sp, ok := table.Lookup(id)
		if !ok {
			t.Fatalf("druid/balance kit id %d is not in the Forever spell table: the kit must come from it", id)
		}
		if sp.Class != "druid" {
			t.Fatalf("druid/balance kit id %d (%s) is a %q spell", id, sp.Name, sp.Class)
		}
		if sp.Level > MaxPlayerLevel {
			t.Fatalf("druid/balance kit id %d (%s) needs level %d, above the cap %d", id, sp.Name, sp.Level, MaxPlayerLevel)
		}
		names[sp.Name] = id
	}
	for _, want := range []string{"Innervate", "Wrath", "Starfire", "Moonfire"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("druid/balance kit lacks %s: %v", want, ids)
		}
	}
	if got := names["Innervate"]; got != 29166 {
		t.Fatalf("Innervate is %d in the Forever spell table, the kit has %d", got, got)
	}
}
