package edge

// Tests for the low-mana dispel trial (priest-holy-low-mana-dispel): a Holy priest at 15 percent
// mana holds Dispel Magic on Faerie Fire while its bar reads under AiPlayerbot.DispelMinMana
// (25), and dispels once the bar is back. The streams are recordings only, scored the same way
// the live run's are, so the three verdicts (PASS, FAIL, INCONCLUSIVE) are proven without a
// server.

import (
	"testing"

	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

// dispelSamples is a 1 Hz fight where the priest's bar is powerPct(t) percent (power over a 1000
// point pool).
func dispelSamples(secs int, powerPct func(float64) int64) []any {
	return etSeries(secs, etSeriesOpts{BotPower: func(t float64) any { return powerPct(t) * 10 }})
}

// dispelFaerieFireFrom puts Faerie Fire (770) on the player from `from` seconds on, the way the
// situation stages it.
func dispelFaerieFireFrom(t *testing.T, samples []any, from float64) []any {
	t.Helper()
	out := make([]any, len(samples))
	for i, val := range samples {
		sample := obj(t, val)
		if pyjson.Str(sample["guid"]) == etPlayer && num(t, sample["t"]) >= from {
			sample["auras"] = []any{int64(770)}
		}
		out[i] = sample
	}
	return out
}

// dispelFaerieFire puts Faerie Fire (770) on the player from t=2 s on.
func dispelFaerieFire(t *testing.T, samples []any) []any {
	t.Helper()
	return dispelFaerieFireFrom(t, samples, 2)
}

// TestEdgeDispelWorthHoldVerdicts: the hold rule PASSes when the priest sits at 18 percent with
// no Dispel Magic and FAILs on one cast while the bar is still low. The bar reads 30 percent from
// t=60 on: a fight that never dispels there is still the hold, not a miss.
func TestEdgeDispelWorthHoldVerdicts(t *testing.T) {
	const tid = "priest-holy-low-mana-dispel"
	const rid = "PRI-DISPEL-LOWMANA-HOLD"
	const secs = 120
	recovered := func(t float64) int64 {
		if t < 60 {
			return 18
		}
		return 30
	}
	ff := etEvent(t, 2, "aura_on", etMob, etPlayer, "Faerie Fire", 0)
	ff["spell_id"] = int64(770)
	samples := dispelFaerieFire(t, dispelSamples(secs, recovered))

	rules := etRules(t, tid, []any{ff}, samples, secs, nil)
	if got := pyjson.Str(rules[rid]["verdict"]); got != "PASS" {
		t.Fatalf("no dispel while the priest reads 18 percent: %s, want PASS (%v)", got, rules[rid]["evidence"])
	}

	cast := append([]any{ff}, etEvent(t, 30, "cast", etBot, etPlayer, "Dispel Magic", 0))
	rules = etRules(t, tid, cast, samples, secs, nil)
	row := rules[rid]
	if got := pyjson.Str(row["verdict"]); got != "FAIL" {
		t.Fatalf("a Dispel Magic at 18 percent mana: %s, want FAIL (%v)", got, row["evidence"])
	}
	if got := num(t, row["k"]); got != 1 {
		t.Fatalf("a Dispel Magic at 18 percent mana: k %v, want 1", row["k"])
	}
}

// TestEdgeDispelWorthHoldNoAura: a recording with no aura row has no ratio denominator and is
// INCONCLUSIVE; a debuff that lands only after the bar recovered gives the ratio a denominator
// but no overlapping low-mana window, so the opportunity block makes it INCONCLUSIVE too.
// Neither is a PASS from an empty cast count.
func TestEdgeDispelWorthHoldNoAura(t *testing.T) {
	const tid = "priest-holy-low-mana-dispel"
	const rid = "PRI-DISPEL-LOWMANA-HOLD"
	const secs = 120
	low := func(float64) int64 { return 18 }

	rules := etRules(t, tid, etNoise(t), dispelSamples(secs, low), secs, nil)
	row := rules[rid]
	if got := pyjson.Str(row["verdict"]); got != "INCONCLUSIVE" {
		t.Fatalf("Faerie Fire never landed: %s, want INCONCLUSIVE (%v)", got, row["evidence"])
	}
	if got, want := pyjson.Str(row["reason"]), "den 0"; got != want {
		t.Fatalf("reason %q, want %q", got, want)
	}

	recovered := func(t float64) int64 {
		if t < 20 {
			return 18
		}
		return 30
	}
	late := etEvent(t, 30, "aura_on", etMob, etPlayer, "Faerie Fire", 0)
	late["spell_id"] = int64(770)
	rules = etRules(t, tid, []any{late}, dispelFaerieFireFrom(t, dispelSamples(secs, recovered), 30), secs, nil)
	row = rules[rid]
	if got := pyjson.Str(row["verdict"]); got != "INCONCLUSIVE" {
		t.Fatalf("Faerie Fire only after recovery: %s, want INCONCLUSIVE (%v)", got, row["evidence"])
	}
	if got, want := pyjson.Str(row["reason"]), "opportunity 0 s < 5 s"; got != want {
		t.Fatalf("reason %q, want %q", got, want)
	}
}

// TestEdgeDispelWorthHoldNoLowWindow: a priest at 60 percent all fight never held, so the hold
// rule is INCONCLUSIVE from the opportunity block, never a PASS lifted out of an empty window.
func TestEdgeDispelWorthHoldNoLowWindow(t *testing.T) {
	const tid = "priest-holy-low-mana-dispel"
	const rid = "PRI-DISPEL-LOWMANA-HOLD"
	const secs = 120
	ff := etEvent(t, 2, "aura_on", etMob, etPlayer, "Faerie Fire", 0)
	ff["spell_id"] = int64(770)
	events := []any{ff, etEvent(t, 30, "cast", etBot, etPlayer, "Flash Heal", 500)}
	rules := etRules(t, tid, events, dispelFaerieFire(t, dispelSamples(secs, func(float64) int64 { return 60 })), secs, nil)
	row := rules[rid]
	if got := pyjson.Str(row["verdict"]); got != "INCONCLUSIVE" {
		t.Fatalf("a priest at 60 percent all fight: %s, want INCONCLUSIVE (%v)", got, row["evidence"])
	}
	if got, want := pyjson.Str(row["reason"]), "opportunity 0 s < 5 s"; got != want {
		t.Fatalf("reason %q, want %q", got, want)
	}
}

// TestEdgeDispelWorthResumes: once the bar is back at 30 percent a Dispel Magic PASSes the resume
// companion, and a recording with none FAILs it while the hold still held. A cast made while the
// bar still reads 18 percent is the hold's failure, not a resume, so it FAILs this rule too.
func TestEdgeDispelWorthResumes(t *testing.T) {
	const tid = "priest-holy-low-mana-dispel"
	const rid = "PRI-DISPEL-LOWMANA-RESUMES"
	const secs = 120
	recovered := func(t float64) int64 {
		if t < 20 {
			return 18
		}
		return 30
	}
	samples := dispelFaerieFire(t, dispelSamples(secs, recovered))

	if got := etVerdict(t, tid, rid, etNoise(t), samples, secs, nil); got != "FAIL" {
		t.Fatalf("no Dispel Magic at all: %s, want FAIL", got)
	}
	events := []any{etEvent(t, 40, "cast", etBot, etPlayer, "Dispel Magic", 0)}
	rules := etRules(t, tid, events, samples, secs, nil)
	if got := pyjson.Str(rules[rid]["verdict"]); got != "PASS" {
		t.Fatalf("a Dispel Magic at 30 percent mana: %s, want PASS (%v)", got, rules[rid]["evidence"])
	}

	ff := etEvent(t, 2, "aura_on", etMob, etPlayer, "Faerie Fire", 0)
	ff["spell_id"] = int64(770)
	lowCast := []any{ff, etEvent(t, 10, "cast", etBot, etPlayer, "Dispel Magic", 0)}
	rules = etRules(t, tid, lowCast, samples, secs, nil)
	if got := pyjson.Str(rules[rid]["verdict"]); got != "FAIL" {
		t.Fatalf("a Dispel Magic at 18 percent mana: %s, want FAIL (%v)", got, rules[rid]["evidence"])
	}
	if got := pyjson.Str(rules["PRI-DISPEL-LOWMANA-HOLD"]["verdict"]); got != "FAIL" {
		t.Fatalf("the same low-mana cast must still fail the hold: %s", got)
	}
}
