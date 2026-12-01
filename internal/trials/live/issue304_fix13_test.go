package live

// issue304_fix13_test.go: round 13 of PR #304. ProvisionExtras can leave an
// extra unconfigured without setting BotContext.Skip: ensureTalents answers
// `SKIPPED needs=bot_spec` when the server cannot learn the kit, and
// ensureRole answers `SKIPPED needs=bot_role` when `.tb role` refuses the bot;
// both land in the extra_bots_role row, which the setup used to read only when
// setup_checks listed it, and only for its ok flag. The setup must read every
// extra_bots_* row the provisioning wrote, listed or not: a SKIPPED need ends
// the trial SKIPPED with that need (never INVALID, never a score on an extra
// the bench could not configure), and an ordinary failure beside a SKIP keeps
// the trial INVALID with the failure's reason. A failed extra_bots_in_group is
// such an ordinary failure.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

// extrasSkipFixture builds the round-12 extras fake with the party roster
// proving the extra grouped when grouped is true. Without it, `.tb party`
// answers nothing and the extra_bots_in_group row fails on its ordinary
// reason.
func extrasSkipFixture(t *testing.T, grouped bool) *setupFake {
	t.Helper()
	s := extrasSetup(t, false)
	if !grouped {
		delete(s.tb, ".tb party Atank")
	}
	return s
}

// extraRowOf returns the setup document's row with the given id.
func extraRowOf(t *testing.T, doc map[string]any, id string) map[string]any {
	t.Helper()
	list, ok := doc["checks"].([]any)
	if !ok {
		t.Fatalf("the setup document has no checks: %v", doc)
	}
	for _, c := range list {
		m, ok := c.(map[string]any)
		if ok && strOf(m["id"]) == id {
			return m
		}
	}
	return nil
}

// TestExtraTalentSkipEndsTheSetup: an extra whose talent kit the server
// answers `unknown` for leaves the role row failed with SKIPPED needs=bot_spec
// while BotContext.Skip stays nil. The trial must end SKIPPED needs=bot_spec
// both when setup_checks lists extra_bots_role and when it does not: the row
// joins the document whatever the trial lists.
func TestExtraTalentSkipEndsTheSetup(t *testing.T) {
	cases := map[string][]any{
		"listed":   {"extra_bots_role", "extra_bots_in_group"},
		"unlisted": {"player_visible"},
	}
	for name, checks := range cases {
		t.Run(name, func(t *testing.T) {
			s := extrasSkipFixture(t, true)
			s.scriptTB(".tb learn Dru 13877", "learn-begin #T",
				"learn bot=Dru spell=13877 result=unknown name=Blade%20Flurry #T",
				"learn-end bot=Dru count=1 records=1 learned=0 #T")
			extras := []any{map[string]any{
				"class": "rogue", "spec": "combat", "role": "dps", "level": float64(60),
			}}
			doc, err := extrasRun(t, s, checks, extras, map[string][]string{"rogue": {"Dru"}})
			needs, ok := IsSkipped(err)
			if !ok || needs != "bot_spec" {
				t.Fatalf("an extra's unlearnable talent kit must SKIP needs=bot_spec, got %q (err %v)", needs, err)
			}
			if !strings.Contains(err.Error(), "answered unknown for spell") {
				t.Fatalf("the skip must name the spell the server refused: %v", err)
			}
			if doc == nil {
				t.Fatal("a skipped setup must keep the rows it read")
			}
			if row := extraRowOf(t, doc, "extra_bots_role"); row == nil || rowOK(row) {
				t.Fatalf("the skipped document must keep the failed role row: %v", doc["checks"])
			}
		})
	}
}

// TestExtraRoleSkipEndsTheSetup: `.tb role` refusing the extra (not-a-bot)
// leaves the role row failed with SKIPPED needs=bot_role while
// BotContext.Skip stays nil. The trial must end SKIPPED needs=bot_role both
// listed and unlisted.
func TestExtraRoleSkipEndsTheSetup(t *testing.T) {
	cases := map[string][]any{
		"listed":   {"extra_bots_role", "extra_bots_in_group"},
		"unlisted": {"player_visible"},
	}
	for name, checks := range cases {
		t.Run(name, func(t *testing.T) {
			s := extrasSkipFixture(t, true)
			s.tb[".tb role Dru dps"] = []string{"error code=not-a-bot cmd=role msg=Dru%20is%20not%20a%20bot #T"}
			extras := []any{map[string]any{
				"class": "hunter", "role": "dps", "level": float64(60),
			}}
			doc, err := extrasRun(t, s, checks, extras, map[string][]string{"hunter": {"Dru"}})
			if doc != nil && boolOf(doc["ok"]) {
				t.Fatalf("the setup claimed ok while its extra's role SKIPped: %v", doc["checks"])
			}
			needs, ok := IsSkipped(err)
			if !ok || needs != "bot_role" {
				t.Fatalf("a refused role must SKIP needs=bot_role, got %q (err %v)", needs, err)
			}
			if !strings.Contains(err.Error(), "not-a-bot") {
				t.Fatalf("the skip must name the server's answer: %v", err)
			}
		})
	}
}

// TestExtraGroupFailureCannotBeDropped: an extra that failed to join the
// party is an ordinary setup failure, not a capability SKIP. The row must
// fail the setup even when the trial lists no extra_bots_in_group, so the
// repeat never scores on an extra outside the fight.
func TestExtraGroupFailureCannotBeDropped(t *testing.T) {
	cases := map[string][]any{
		"listed":   {"extra_bots_in_group"},
		"unlisted": {"player_visible"},
	}
	for name, checks := range cases {
		t.Run(name, func(t *testing.T) {
			s := extrasSkipFixture(t, false)
			extras := []any{map[string]any{
				"class": "hunter", "role": "dps", "level": float64(60),
			}}
			doc, err := extrasRun(t, s, checks, extras, map[string][]string{"hunter": {"Dru"}})
			if needs, skipped := IsSkipped(err); skipped {
				t.Fatalf("a failed party join is not a capability SKIP: needs=%s (err %v)", needs, err)
			}
			if err != nil {
				t.Fatalf("setup: %v", err)
			}
			if boolOf(doc["ok"]) {
				t.Fatalf("the setup must fail when the extra is not grouped: %v", doc["checks"])
			}
			row := extraRowOf(t, doc, "extra_bots_in_group")
			if row == nil {
				t.Fatalf("the unlisted extra_bots_in_group row must not be dropped: %v", doc["checks"])
			}
			if rowOK(row) {
				t.Fatalf("the extra is not grouped: %v", row)
			}
		})
	}
}

// TestExtraRoleSkipBesidePartyFailureStaysInvalid: a role SKIP and a failed
// party join land in two rows of one aggregate result. The ordinary failure
// is the verdict (INVALID), never the SKIP.
func TestExtraRoleSkipBesidePartyFailureStaysInvalid(t *testing.T) {
	s := extrasSkipFixture(t, false)
	s.tb[".tb role Dru dps"] = []string{"error code=not-a-bot cmd=role msg=Dru%20is%20not%20a%20bot #T"}
	extras := []any{map[string]any{
		"class": "hunter", "role": "dps", "level": float64(60),
	}}
	doc, err := extrasRun(t, s, []any{"extra_bots_role", "extra_bots_in_group"}, extras,
		map[string][]string{"hunter": {"Dru"}})
	if needs, skipped := IsSkipped(err); skipped {
		t.Fatalf("an ungrouped extra beside a role SKIP must stay INVALID, got needs=%s (err %v)", needs, err)
	}
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	if boolOf(doc["ok"]) {
		t.Fatalf("the setup must fail: %v", doc["checks"])
	}
	role := extraRowOf(t, doc, "extra_bots_role")
	group := extraRowOf(t, doc, "extra_bots_in_group")
	if role == nil || rowOK(role) {
		t.Fatalf("the role row must carry the SKIP and fail: %v", role)
	}
	if group == nil || rowOK(group) {
		t.Fatalf("the group row must fail: %v", group)
	}
}

// TestExtraMixedRoleRowStaysInvalid: one extra's role row joins a talent SKIP
// and an ordinary role refusal from the same walk. The ordinary failure is
// the verdict: the setup may not end SKIPPED on the marker beside it.
func TestExtraMixedRoleRowStaysInvalid(t *testing.T) {
	s := extrasSkipFixture(t, true)
	s.scriptTB(".tb learn Dru 13877", "learn-begin #T",
		"learn bot=Dru spell=13877 result=unknown name=Blade%20Flurry #T",
		"learn-end bot=Dru count=1 records=1 learned=0 #T")
	s.tb[".tb role Dru dps"] = []string{"error code=unsupported-core cmd=role msg=the core has no role #T"}
	extras := []any{map[string]any{
		"class": "rogue", "spec": "combat", "role": "dps", "level": float64(60),
	}}
	doc, err := extrasRun(t, s, []any{"extra_bots_role"}, extras, map[string][]string{"rogue": {"Dru"}})
	if needs, skipped := IsSkipped(err); skipped {
		t.Fatalf("an ordinary role failure beside a talent SKIP must stay INVALID, got needs=%s (err %v)", needs, err)
	}
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	if boolOf(doc["ok"]) {
		t.Fatalf("the setup must fail: %v", doc["checks"])
	}
	role := extraRowOf(t, doc, "extra_bots_role")
	if role == nil || rowOK(role) {
		t.Fatalf("the role row must carry both and fail: %v", role)
	}
	for _, want := range []string{"needs=bot_spec", "unsupported-core"} {
		if ev := rowEvidence(role); !strings.Contains(ev, want) {
			t.Fatalf("the role row must keep both reasons (%q missing): %q", want, ev)
		}
	}
}

// TestSetupVerdictKeepsTheOrdinaryReason: the setup document's invalid reason
// is the ordinary failure that decided the verdict, never a capability SKIP
// row beside it (the extras' role row precedes their group row).
func TestSetupVerdictKeepsTheOrdinaryReason(t *testing.T) {
	checks := []any{
		rowOf("extra_bots_role", false, nil,
			"extra1 Dru: SKIPPED needs=bot_role: .tb role refuses this server (not-a-bot)"),
		rowOf("extra_bots_in_group", false, 0, "in_group=false, members=Atank"),
	}
	ok, invalid := setupVerdict(checks)
	if ok {
		t.Fatalf("two failed rows are not ok: %v", checks)
	}
	if strings.Contains(invalid, "SKIPPED needs=") {
		t.Fatalf("the skip row must not name the invalid reason: %q", invalid)
	}
	if !strings.Contains(invalid, "in_group=false") {
		t.Fatalf("the ordinary failure must name the invalid reason: %q", invalid)
	}
}

// extrasRunBlocked runs the extras setup with one character blocked by an
// earlier teardown.
func extrasRunBlocked(t *testing.T, s *setupFake, checks []any, extras []any,
	pool map[string][]string, blocked string) (map[string]any, error) {
	t.Helper()
	trial := map[string]any{
		"id":           "extras-blocked-mixed",
		"setup_checks": checks,
		"extra_bots":   extras,
	}
	rep := &Repeat{Trial: trial, TrialID: "extras-blocked-mixed", Client: s.runner.client,
		Ledger: NewLedger(""), Marks: NewMarks(t.TempDir() + "/marks.jsonl"),
		Blocked: NewBlockedCharacters(), Run: "run-b",
		OnBench: func(n string) bool { return strings.EqualFold(n, "Dru") }}
	rep.Blocked.Block(blocked, "items not cleared: unequip refused")
	rep.Guard = NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester})
	setup := &LiveSetup{Player: "Atank", Pool: pool,
		TBRunner: s.runner, Server: "test2",
		SessionPath: filepath.Join(t.TempDir(), "bench-sessions.json")}
	return setup.Run(context.Background(), rep)
}

// TestBlockedExtraBesideARoleFailureStaysInvalid: one extra is blocked by an
// earlier teardown (a capability SKIP) and another fails its role command for
// an ordinary reason. The ordinary failure is the verdict: the SKIP may not
// swallow it because it was collected first.
func TestBlockedExtraBesideARoleFailureStaysInvalid(t *testing.T) {
	s := extrasSkipFixture(t, true)
	s.tb[".tb role Dru dps"] = []string{"error code=unsupported-core cmd=role msg=the core has no role #T"}
	extras := []any{
		map[string]any{"class": "warrior", "role": "tank", "level": float64(60)},
		map[string]any{"class": "hunter", "role": "dps", "level": float64(60)},
	}
	doc, err := extrasRunBlocked(t, s, []any{"extra_bots_role"}, extras,
		map[string][]string{"warrior": {"Tank"}, "hunter": {"Dru"}}, "Tank")
	if needs, skipped := IsSkipped(err); skipped {
		t.Fatalf("an ordinary role failure beside a blocked extra must stay INVALID, got needs=%s (err %v)", needs, err)
	}
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	if boolOf(doc["ok"]) {
		t.Fatalf("the setup must fail: %v", doc["checks"])
	}
	role := extraRowOf(t, doc, "extra_bots_role")
	if role == nil || rowOK(role) {
		t.Fatalf("the role row must carry the failure: %v", role)
	}
	if ev := rowEvidence(role); !strings.Contains(ev, "unsupported-core") {
		t.Fatalf("the role row must name the ordinary failure: %q", ev)
	}
}

// skippedRowsSetup is a setup that read one row and then SKIPped the trial.
type skippedRowsSetup struct{}

func (skippedRowsSetup) Run(ctx context.Context, r *Repeat) (map[string]any, error) {
	ev := "extra1 Dru: SKIPPED needs=bot_role: .tb role refuses this server (not-a-bot)"
	return map[string]any{
		"ok": false, "invalid_reason": "", "bot_name": "", "extra_names": []any{},
		"guids":  map[string]any{"player": nil, "bot": nil, "pet": nil, "mobs": []any{}, "marked": nil},
		"checks": []any{rowOf("extra_bots_role", false, nil, ev)},
	}, &skippedTrial{needs: "bot_role", why: ev}
}

// TestSkippedSetupKeepsItsRowsInSetupJSON: a SKIPPED repeat still records the
// rows its setup read before the gap, with the skip reason as the verdict.
func TestSkippedSetupKeepsItsRowsInSetupJSON(t *testing.T) {
	s, f := newSetupFake(t)
	f.status = map[string]any{"state": "in_world", "guid": "",
		"health": 1, "max_health": 1, "power": 1, "max_power": 1}
	id := "sw-skip-rows"
	dir := filepath.Join(t.TempDir(), id)
	if err := writeTrialFile(dir, sweepTrialDoc(id, ">= 0")); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Out: dir, Server: "test2", Client: NewClient(f.rpc()),
		Ledger: NewLedger(filepath.Join(dir, "ledger.jsonl")), Setup: skippedRowsSetup{}}
	r.tbRunner = s.runner
	// The teardown clears the player's forced role on every way out.
	s.scriptTB(".tb role clear", "role-begin #T",
		"role bot=Atank role= seq=8 status=queued #T",
		"role-end role= target=Atank count=1 records=1 queued=1 #T")
	if _, err := r.RunTrial(context.Background(), trialFilePath(dir, id), 1); err != nil {
		t.Fatalf("a skipped trial: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, id, "rep1", "setup.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := pyjson.Unmarshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := doc.(map[string]any)
	list, _ := m["checks"].([]any)
	if len(list) != 1 {
		t.Fatalf("the skipped setup.json must keep the row it read: %v", m["checks"])
	}
	sk, _ := m["skipped"].(map[string]any)
	if strOf(sk["needs"]) != "bot_role" {
		t.Fatalf("the skipped setup.json must name the need: %v", m["skipped"])
	}
}
