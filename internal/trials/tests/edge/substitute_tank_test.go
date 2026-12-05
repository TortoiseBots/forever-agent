package edge

// Tests for the substitute-tank trial (paladin-sub-tank-no-warrior): a party of a mage, a
// retribution paladin with no forced role and a Holy priest healer, where the module makes the
// paladin the tank because there is no warrior. The streams are recordings only, scored the
// same way a live run's are, so the three verdicts (PASS, FAIL, INCONCLUSIVE) are proven
// without a server.

import (
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

// subTankHits is n damage rows from the mob to `dst`, one a second from `from`.
func subTankHits(t *testing.T, dst string, n int, from float64) []any {
	t.Helper()
	out := make([]any, 0, n)
	for i := range n {
		out = append(out, etEvent(t, from+float64(i), "damage", etMob, dst, "", 100))
	}
	return out
}

// TestEdgeSubstituteTankHoldAndPriest: the paladin taking 80 percent of the mob's hits PASSes
// the hold and the priest rule; a priest taking 60 percent FAILs both, because the mob is not
// held by the substitute tank.
func TestEdgeSubstituteTankHoldAndPriest(t *testing.T) {
	const tid = "paladin-sub-tank-no-warrior"
	const secs = 200
	samples := etSeries(secs, etSeriesOpts{MobTarget: new(etBot)})

	held := append(subTankHits(t, etBot, 8, 20), subTankHits(t, etPlayer, 2, 40)...)
	rules := etRules(t, tid, held, samples, secs, nil)
	if got := pyjson.Str(rules["PAL-SUBTANK-HOLDS"]["verdict"]); got != "PASS" {
		t.Fatalf("the paladin takes 8 of 10 hits: %s, want PASS (%v)", got, rules["PAL-SUBTANK-HOLDS"]["evidence"])
	}
	if got := pyjson.Str(rules["PAL-SUBTANK-NOT-HEALER-HIT"]["verdict"]); got != "PASS" {
		t.Fatalf("the priest takes none of 10 hits: %s, want PASS (%v)", got, rules["PAL-SUBTANK-NOT-HEALER-HIT"]["evidence"])
	}

	stolen := append(subTankHits(t, etExtra1, 6, 20), subTankHits(t, etBot, 2, 40)...)
	stolen = append(stolen, subTankHits(t, etPlayer, 2, 50)...)
	rules = etRules(t, tid, stolen, samples, secs, nil)
	if got := pyjson.Str(rules["PAL-SUBTANK-HOLDS"]["verdict"]); got != "FAIL" {
		t.Fatalf("the paladin takes 2 of 10 hits: %s, want FAIL (%v)", got, rules["PAL-SUBTANK-HOLDS"]["evidence"])
	}
	if got := num(t, rules["PAL-SUBTANK-HOLDS"]["k"]); got != 2 {
		t.Fatalf("the paladin takes 2 of 10 hits: k %v, want 2", rules["PAL-SUBTANK-HOLDS"]["k"])
	}
	if got := pyjson.Str(rules["PAL-SUBTANK-NOT-HEALER-HIT"]["verdict"]); got != "FAIL" {
		t.Fatalf("the priest takes 6 of 10 hits: %s, want FAIL (%v)", got, rules["PAL-SUBTANK-NOT-HEALER-HIT"]["evidence"])
	}
	if got := num(t, rules["PAL-SUBTANK-NOT-HEALER-HIT"]["k"]); got != 6 {
		t.Fatalf("the priest takes 6 of 10 hits: k %v, want 6", rules["PAL-SUBTANK-NOT-HEALER-HIT"]["k"])
	}
}

// TestEdgeSubstituteTankTooFewHits: a fight with 6 mob hits holds the paladin (5 of 6 is over
// the bar) but is too small to judge, so both ratios are INCONCLUSIVE through min_n 10, never
// a PASS lifted out of a short fight.
func TestEdgeSubstituteTankTooFewHits(t *testing.T) {
	const tid = "paladin-sub-tank-no-warrior"
	const secs = 200
	events := append(subTankHits(t, etBot, 5, 20), subTankHits(t, etPlayer, 1, 30)...)
	rules := etRules(t, tid, events, etSeries(secs, etSeriesOpts{MobTarget: new(etBot)}), secs, nil)
	for _, rid := range []string{"PAL-SUBTANK-HOLDS", "PAL-SUBTANK-NOT-HEALER-HIT"} {
		row := rules[rid]
		if got := pyjson.Str(row["verdict"]); got != "INCONCLUSIVE" {
			t.Fatalf("%s with 6 mob hits: %s, want INCONCLUSIVE (%v)", rid, got, row["evidence"])
		}
		if got, want := pyjson.Str(row["reason"]), "n 6 < min_n 10"; got != want {
			t.Fatalf("%s reason %q, want %q", rid, got, want)
		}
	}
}

// TestEdgeSubstituteTankFought: five casts on the mob PASS the precondition, and a paladin that
// never casts FAILs it.
func TestEdgeSubstituteTankFought(t *testing.T) {
	const tid = "paladin-sub-tank-no-warrior"
	const secs = 200
	samples := etSeries(secs, etSeriesOpts{MobTarget: new(etBot)})
	if got := etVerdict(t, tid, "PAL-SUBTANK-FOUGHT", etNoise(t), samples, secs, nil); got != "FAIL" {
		t.Fatalf("a paladin that never casts: %s, want FAIL", got)
	}
	casts := []any{}
	for i := range 5 {
		casts = append(casts, etEvent(t, float64(10+i), "cast", etBot, etMob, "Judgement", 100))
	}
	if got := etVerdict(t, tid, "PAL-SUBTANK-FOUGHT", casts, samples, secs, nil); got != "PASS" {
		t.Fatalf("five casts on the mob: %s, want PASS", got)
	}
}

// TestEdgeSubstituteTankTheOpeningAndARefillAreNotCounted: hits in the first 10 s and inside 8 s
// after a refill are the pull race, not the hold. Both would fail the ratio if they counted, so
// the PASS pins the filter.
func TestEdgeSubstituteTankTheOpeningAndARefillAreNotCounted(t *testing.T) {
	const tid = "paladin-sub-tank-no-warrior"
	const secs = 200
	samples := etSeries(secs, etSeriesOpts{MobTarget: new(etBot)})

	// 9 hits on the player before t 10 beside 10 on the paladin: 10/19 would fail, 10/10 passes.
	opening := subTankHits(t, etBot, 10, 20)
	for i := range 9 {
		opening = append(opening, etEvent(t, float64(1+i), "damage", etMob, etPlayer, "", 100))
	}
	if got := etVerdict(t, tid, "PAL-SUBTANK-HOLDS", opening, samples, secs, nil); got != "PASS" {
		t.Fatalf("hits before t 10 count: %s, want PASS", got)
	}

	// 12 hits on the player inside the refill window beside 10 on the paladin: 10/22 would fail.
	refill := subTankHits(t, etBot, 10, 20)
	for i := range 12 {
		refill = append(refill, etEvent(t, 60+float64(i)*0.5, "damage", etMob, etPlayer, "", 100))
	}
	marks := []any{map[string]any{"kind": "refill", "t": int64(60)}}
	if got := etVerdict(t, tid, "PAL-SUBTANK-HOLDS", refill, samples, secs, marks); got != "PASS" {
		t.Fatalf("hits after a refill count: %s, want PASS", got)
	}
}

// TestEdgeSubstituteTankTheRulePins: the file carries the three rules with the checks the trial
// was written for, and its party is the one the module's substitute pick needs: no warrior, no
// forced paladin role and a forced healer.
func TestEdgeSubstituteTankTheRulePins(t *testing.T) {
	trial := etLoad(t, "paladin-sub-tank-no-warrior")
	player := obj(t, trial["player"])
	if got := pyjson.Str(player["class"]); got != "mage" {
		t.Fatalf("player class %q, want mage (no warrior)", got)
	}
	if got := pyjson.Str(player["forced_role"]); got != "dps" {
		t.Fatalf("player forced_role %q, want dps", got)
	}
	bot := obj(t, trial["bot"])
	if got := pyjson.Str(bot["class"]); got != "paladin" {
		t.Fatalf("bot class %q, want paladin", got)
	}
	if got := pyjson.Str(bot["spec"]); got != "retribution" {
		t.Fatalf("bot spec %q, want retribution", got)
	}
	if got := pyjson.Str(bot["role"]); got != "none" {
		t.Fatalf("bot role %q, want none (no forced role)", got)
	}
	extras := list(t, trial["extra_bots"])
	if len(extras) != 1 {
		t.Fatalf("extra_bots %v, want one Holy priest healer", extras)
	}
	priest := obj(t, extras[0])
	if pyjson.Str(priest["class"]) != "priest" || pyjson.Str(priest["spec"]) != "holy" ||
		pyjson.Str(priest["role"]) != "healer" || num(t, priest["level"]) != 40 {
		t.Fatalf("extra1 %v, want a level 40 Holy priest healer", priest)
	}

	holds := etRuleByID(t, trial, "PAL-SUBTANK-HOLDS")
	check := obj(t, holds["check"])
	if got := pyjson.Str(check["metric"]); got != "ratio" {
		t.Fatalf("HOLDS metric %q, want ratio", got)
	}
	if got := pyjson.Str(holds["pass_if"]); got != ">= 0.6" {
		t.Fatalf("HOLDS pass_if %q", got)
	}
	if got := num(t, holds["min_n"]); got != 10 {
		t.Fatalf("HOLDS min_n %v, want 10", holds["min_n"])
	}
	numFilter := obj(t, check["num"])
	if pyjson.Str(numFilter["dst"]) != "$bot" || num(t, numFilter["t_from"]) != 10 {
		t.Fatalf("HOLDS num %v, want the paladin from t 10", numFilter)
	}
	denFilter := obj(t, check["den"])
	denDst := list(t, denFilter["dst"])
	if len(denDst) != 3 || denDst[0] != "$player" || denDst[1] != "$bot" || denDst[2] != "$extra1" {
		t.Fatalf("HOLDS den dst %v, want the three party members", denDst)
	}
	if got := num(t, denFilter["t_from"]); got != 10 {
		t.Fatalf("HOLDS den t_from %v, want 10", denFilter["t_from"])
	}
	span := obj(t, obj(t, check["where"])["not_within_s_after_mark"])
	if pyjson.Str(span["kind"]) != "refill" || num(t, span["s"]) != 8 {
		t.Fatalf("HOLDS refill span %v, want 8 s after a refill", span)
	}

	priestRule := etRuleByID(t, trial, "PAL-SUBTANK-NOT-HEALER-HIT")
	if got := pyjson.Str(priestRule["pass_if"]); got != "<= 0.2" {
		t.Fatalf("NOT-HEALER-HIT pass_if %q", got)
	}
	if got := num(t, priestRule["min_n"]); got != 10 {
		t.Fatalf("NOT-HEALER-HIT min_n %v, want 10", priestRule["min_n"])
	}
	priestNum := obj(t, obj(t, priestRule["check"])["num"])
	if pyjson.Str(priestNum["dst"]) != "$extra1" {
		t.Fatalf("NOT-HEALER-HIT num dst %v, want the priest", priestNum["dst"])
	}

	fought := etRuleByID(t, trial, "PAL-SUBTANK-FOUGHT")
	if got := pyjson.Str(fought["pass_if"]); got != ">= 5" {
		t.Fatalf("FOUGHT pass_if %q", got)
	}
	if !strings.HasPrefix(pyjson.Str(fought["source"]), "precondition") {
		t.Fatalf("FOUGHT source %q is not a precondition", fought["source"])
	}
}
