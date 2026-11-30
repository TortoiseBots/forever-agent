package live

// issue304_fix12_test.go: round 12 of PR #304. An extra's gear step can name
// a capability SKIP (here: a baseline its run start cannot prove), and that
// SKIP belongs to the trial whatever setup_checks lists: the setup must end
// SKIPPED needs=bot_items, never a setup failure, and the row must not be the
// only carrier (an unlisted extra_bots_present drops it). The benign
// "no overlay kit" SKIP stays nonblocking and never turns another extra's
// ordinary missing hire into a skip.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// extrasSetup builds a bench extra "Dru" behind the fake; a polluted journal
// carries a legacy record (no units), so its gear step refuses the bags.
func extrasSetup(t *testing.T, polluted bool) *setupFake {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s, f := newSetupFake(t)
	f.units = []map[string]any{
		{"guid": "0x0000000000000004", "name": "Dru", "type": "player", "level": 60,
			"health": 3000, "max_health": 3000, "power": 2000, "max_power": 2000,
			"in_combat": false, "auras": []any{}, "casting": nil, "target": ""},
	}
	tok := "#T"
	s.scriptTB(".tb login", "TortoiseBots: Dru is logging in.")
	s.scriptTB(".tb engine", "TortoiseBots: engine on.")
	state := "state bot=Dru role=dps rolesrc=forced class=hunter level=60 hp=3000 hpmax=3000 hppct=100 " +
		"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no " +
		"mv=follow stuck= engine=yes pos=1.0,2.0,3.0 map=0 inst=0 dl=self dm=2.4 ord=7:ok lastorder=stay " +
		"co= nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 eating=no drinking=no " +
		"resting=no rest_why= " + tok
	s.scriptTB(".tb state", "state-begin "+tok, state,
		"state-end count=1 records=1 resting=0 ready=yes target= "+tok)
	s.scriptTB(".tb role Dru dps", "role-begin "+tok,
		"role bot=Dru role=dps seq=7 status=queued "+tok,
		"role-end role=dps target=Dru count=1 records=1 queued=1 "+tok)
	partyN(s, 4, "Atank", "Dru")
	// The module roster proves the extra grouped; a fixture that means to
	// fail extra_bots_in_group drops this script.
	s.scriptTB(".tb party Atank", hireRoster("Atank", "Dru")...)
	if polluted {
		journal := GrantPathFor("test2", "Dru")
		if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
			t.Fatal(err)
		}
		seedEarlierGrant(t, journal, map[string]any{
			"server": "test2", "character": "Dru", "item": 1708, "guid": "1", "grant": 7003})
	}
	return s
}

// extrasRun runs the setup of a trial with the given extras and check list.
func extrasRun(t *testing.T, s *setupFake, checks []any, extras []any, pool map[string][]string) (map[string]any, error) {
	t.Helper()
	trial := map[string]any{
		"id":           "extras-baseline",
		"setup_checks": checks,
		"extra_bots":   extras,
	}
	rep := &Repeat{Trial: trial, TrialID: "extras-baseline", Client: s.runner.client,
		Ledger: NewLedger(""), Marks: NewMarks(t.TempDir() + "/marks.jsonl"),
		Blocked: NewBlockedCharacters(), Run: "run-b",
		OnBench: func(n string) bool { return strings.EqualFold(n, "Dru") }}
	rep.Guard = NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester})
	setup := &LiveSetup{Player: "Atank", Pool: pool,
		TBRunner: s.runner, Server: "test2",
		SessionPath: filepath.Join(t.TempDir(), "bench-sessions.json")}
	return setup.Run(context.Background(), rep)
}

// TestExtrasUnprovenBaselineSkipsTheSetup: the extra's bot_items SKIP (the
// unproven baseline) must end the trial SKIPPED needs=bot_items, both when
// setup_checks lists extra_bots_present and when it does not: the skip is
// carried by the extras' own result, so dropping the row cannot hide it and
// the trial never scores on an inventory the bench cannot account for.
func TestExtrasUnprovenBaselineSkipsTheSetup(t *testing.T) {
	cases := map[string][]any{
		"listed":   {"extra_bots_present", "extra_bots_role", "extra_bots_in_group"},
		"unlisted": {"player_visible"},
	}
	for name, checks := range cases {
		t.Run(name, func(t *testing.T) {
			s := extrasSetup(t, true)
			extras := []any{map[string]any{
				"class": "hunter", "role": "dps", "level": float64(60), "gear": "blue", "items": []any{},
			}}
			doc, err := extrasRun(t, s, checks, extras, map[string][]string{"hunter": {"Dru"}})
			if doc != nil && boolOf(doc["ok"]) {
				t.Fatalf("the setup claimed ok while its extra's gear SKIPped: %v", doc["checks"])
			}
			needs, ok := IsSkipped(err)
			if !ok || needs != "bot_items" {
				t.Fatalf("an extra's unproven baseline must SKIP needs=bot_items, got %q (err %v)", needs, err)
			}
			if !strings.Contains(err.Error(), "polluted baseline") {
				t.Fatalf("the skip must name the unproven baseline: %v", err)
			}
		})
	}
}

// TestExtrasBenignKitSkipDoesNotMaskAMissingHire: one extra has no overlay
// kit (a benign SKIP that leaves it present) beside an extra whose pool hire
// is missing. The presence row is an ordinary setup failure, never a
// capability SKIP: the benign marker in the aggregate evidence must not turn
// the trial SKIPPED and point at gear instead of the missing hire.
func TestExtrasBenignKitSkipDoesNotMaskAMissingHire(t *testing.T) {
	s := extrasSetup(t, false)
	extras := []any{
		map[string]any{"class": "hunter", "role": "dps", "level": float64(60), "gear": "blue"},
		map[string]any{"class": "warrior", "role": "tank", "level": float64(60)},
	}
	doc, err := extrasRun(t, s, []any{"extra_bots_present"}, extras,
		map[string][]string{"hunter": {"Dru"}, "warrior": {}})
	if needs, skipped := IsSkipped(err); skipped {
		t.Fatalf("an ordinary missing hire must not become a capability SKIP: needs=%s (err %v)", needs, err)
	}
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	if boolOf(doc["ok"]) {
		t.Fatalf("a missing pool hire must fail the setup: %v", doc["checks"])
	}
	var present map[string]any
	if list, ok := doc["checks"].([]any); ok {
		for _, c := range list {
			if m, ok := c.(map[string]any); ok && strOf(m["id"]) == "extra_bots_present" {
				present = m
			}
		}
	}
	if present == nil {
		t.Fatalf("no extra_bots_present row: %v", doc["checks"])
	}
	if ev := rowEvidence(present); !strings.Contains(ev, "no pool bot for class warrior") {
		t.Fatalf("the row must name the missing hire: %q", ev)
	}
}

// TestExtrasUnprovenGearRestoreCannotBeDropped: an extra whose recorded worn
// kit cannot be proved restored (the gear read fails) is not in the fight.
// The presence row must fail the setup even when the trial lists no
// extra_bots_present, so the repeat never scores on unverified gear; this is
// an ordinary failure (INVALID), not a capability SKIP.
func TestExtrasUnprovenGearRestoreCannotBeDropped(t *testing.T) {
	s := extrasSetup(t, false)
	bags := newBagModel()
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb gear") {
			return []string{"error code=unsupported-core cmd=gear msg=the core has no gear read #T"}
		}
		switch {
		case strings.HasPrefix(line, ".tb itemscan"), strings.HasPrefix(line, ".tb additem"),
			strings.HasPrefix(line, ".tb equip"), strings.HasPrefix(line, ".tb unequip"):
			return bags.answer(line)
		}
		return nil
	}
	journal := GrantPathFor("test2", "Dru")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	seedEarlierGrant(t, journal, map[string]any{
		"server": "test2", "character": "Dru", "item": 9420,
		"guid": "a0000000000000000000000000000001", "units": 1, "grant": 7003,
		"run": "run-a", "worn": true, "equip_slot": 1, "seq": 1})
	extras := []any{map[string]any{"class": "hunter", "role": "dps", "level": float64(60), "gear": "blue"}}
	doc, err := extrasRun(t, s, nil, extras, map[string][]string{"hunter": {"Dru"}})
	if needs, skipped := IsSkipped(err); skipped {
		t.Fatalf("an unproved gear restore is not a capability SKIP: needs=%s (err %v)", needs, err)
	}
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	if boolOf(doc["ok"]) {
		t.Fatalf("the setup must fail when the extra's worn kit cannot be proved restored: %v", doc["checks"])
	}
	var present map[string]any
	if list, ok := doc["checks"].([]any); ok {
		for _, c := range list {
			if m, ok := c.(map[string]any); ok && strOf(m["id"]) == "extra_bots_present" {
				present = m
			}
		}
	}
	if present == nil {
		t.Fatalf("the unlisted presence row must not be dropped: %v", doc["checks"])
	}
	if ev := rowEvidence(present); !strings.Contains(ev, "gear read") {
		t.Fatalf("the row must name the unproved gear read: %q", ev)
	}
}

// TestExtrasPlainFailureBesideABlockingSkipStaysInvalid: a blocking item SKIP
// on one extra must not turn another extra's missing hire into a SKIPPED
// verdict: the plain failure is the setup's verdict (INVALID) and the
// presence row keeps both reasons, with and without extra_bots_present.
func TestExtrasPlainFailureBesideABlockingSkipStaysInvalid(t *testing.T) {
	skipExtra := map[string]any{"class": "hunter", "role": "dps", "level": float64(60), "gear": "blue"}
	plainExtra := map[string]any{"class": "warrior", "role": "tank", "level": float64(60)}
	cases := []struct {
		name   string
		checks []any
		extras []any
	}{
		{"listed-skip-then-plain", []any{"extra_bots_present"}, []any{skipExtra, plainExtra}},
		{"listed-plain-then-skip", []any{"extra_bots_present"}, []any{plainExtra, skipExtra}},
		{"unlisted-plain-then-skip", nil, []any{plainExtra, skipExtra}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := extrasSetup(t, true)
			doc, err := extrasRun(t, s, tc.checks, tc.extras,
				map[string][]string{"hunter": {"Dru"}, "warrior": {}})
			if needs, skipped := IsSkipped(err); skipped {
				t.Fatalf("a missing hire beside a blocking SKIP must stay INVALID, got needs=%s (err %v)", needs, err)
			}
			if err != nil {
				t.Fatalf("setup: %v", err)
			}
			if boolOf(doc["ok"]) {
				t.Fatalf("a missing pool hire must fail the setup: %v", doc["checks"])
			}
			var present map[string]any
			if list, ok := doc["checks"].([]any); ok {
				for _, c := range list {
					if m, ok := c.(map[string]any); ok && strOf(m["id"]) == "extra_bots_present" {
						present = m
					}
				}
			}
			if present == nil {
				t.Fatalf("no extra_bots_present row: %v", doc["checks"])
			}
			ev := rowEvidence(present)
			for _, want := range []string{"polluted baseline", "no pool bot for class warrior"} {
				if !strings.Contains(ev, want) {
					t.Fatalf("the presence row must keep both reasons (%q missing): %q", want, ev)
				}
			}
		})
	}
}

// TestExtraPresenceWaitsForTheRoster: the login is asynchronous, so a party
// read that lands before the extra's roster update must not fail its
// presence: the setup waits (bounded) for the party identity.
func TestExtraPresenceWaitsForTheRoster(t *testing.T) {
	s := extrasSetup(t, false)
	// The first roster read does not show Dru yet; the next one does.
	s.scriptParty("Atank")
	partyN(s, 4, "Atank", "Dru")
	trial := map[string]any{
		"id":         "extras-late-roster",
		"extra_bots": []any{map[string]any{"class": "hunter", "role": "dps", "level": float64(60)}},
	}
	prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner),
		Guard:  NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester}),
		Ledger: NewLedger(""), Player: "Atank", Pool: map[string][]string{"hunter": {"Dru"}},
		Server: "test2", SessionPath: filepath.Join(t.TempDir(), "bench-sessions.json"),
		OnBench: func(n string) bool { return strings.EqualFold(n, "Dru") }}
	_, rows, err := prov.ProvisionExtras(context.Background(), trial, map[string]any{"player": gTester}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var present map[string]any
	for _, r := range rows {
		if strOf(r["id"]) == "extra_bots_present" {
			present = r
		}
	}
	if present == nil {
		t.Fatalf("no extra_bots_present row: %v", rows)
	}
	if !rowOK(present) {
		t.Fatalf("a roster update a moment after the login is not a missing hire: %v", present)
	}
	if ev := rowEvidence(present); !strings.Contains(ev, "Dru") {
		t.Fatalf("the presence row must name the hired extra: %q", ev)
	}
}
