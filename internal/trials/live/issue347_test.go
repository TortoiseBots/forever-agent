package live

// issue347_test.go: PR #347, round 6 bench follow-up. A bench character a
// crashed run, a stopped gate or an earlier manual session left dead has no
// teardown in the sweep that follows: the sweep raises it once, before its
// first trial, with the teardown's own `.tb revive` and alive read-back, and
// never again in that sweep.

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

// sweepProv is one trial's provisioner over the fake, sharing the sweep's
// start set with the other trials of the same sweep.
func sweepProv(s *setupFake, starts *SweepStart) *Provisioner {
	return &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner), Server: "test2",
		Ledger: NewLedger(""), Player: "Atank", Pool: map[string][]string{"priest": {"Bheal"}},
		Timeout: 2 * time.Second, CombatWait: time.Millisecond, CombatPoll: time.Millisecond,
		LogoutWait: time.Millisecond, LogoutPoll: time.Millisecond,
		SweepStart: starts, ReviveWait: time.Second, RevivePoll: time.Millisecond}
}

// TestSweepStartRevivesAHireFoundDead: the first trial of a character the
// sweep found dead raises it with `.tb revive` before any hurt, heals it and
// carries on; a later trial of the same character never raises it again, and
// a dead read there stays the setup's INVALID reason.
func TestSweepStartRevivesAHireFoundDead(t *testing.T) {
	s, f := newSetupFake(t)
	var mu sync.Mutex
	dead, revives := true, 0
	var sent []string
	s.tbFn = func(line string) []string {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, line)
		switch {
		case line == ".tb state Bheal":
			if dead {
				return benchStateAnswer("Bheal", "dead", 0, 1500)
			}
			return benchStateAnswer("Bheal", "non-combat", 1500, 1500)
		case line == ".tb revive Bheal":
			dead = false
			revives++
			return []string{"revive-begin #T",
				"revive bot=Bheal tag=PRACTICE status=revived practice=yes #T",
				"revive-end count=1 records=1 tag=PRACTICE target=Bheal bots=1 revived=1 refused=0 #T"}
		}
		return nil
	}
	s.scriptTB(".tb login", "TortoiseBots: Bheal is logging in.")
	s.scriptTB(".tb party", hireRoster("Atank", "Bheal")...)
	partyN(s, 20, "Atank", "Bheal")
	f.units = []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
		"health": 1500, "max_health": 1500, "power": 2000, "max_power": 2000,
		"in_combat": false, "auras": []any{}, "casting": nil, "target": ""}}
	starts := NewSweepStart()
	trial := map[string]any{"bot": map[string]any{"class": "priest", "role": "healer", "level": float64(40)}}

	_, rows, err := sweepProv(s, starts).Provision(context.Background(), trial,
		map[string]any{"player": gTester}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if ev := rowEvidence(row); strings.Contains(ev, "character dead") {
			t.Fatalf("a hire the sweep raised must not read dead at setup: %v", rows)
		}
	}
	mu.Lock()
	gotRevives, gotSent := revives, append([]string(nil), sent...)
	mu.Unlock()
	if gotRevives != 1 {
		t.Fatalf("the sweep must revive the dead hire exactly once, saw %d", gotRevives)
	}
	reviveAt, hurtAt := -1, -1
	for i, line := range gotSent {
		if line == ".tb revive Bheal" && reviveAt < 0 {
			reviveAt = i
		}
		if line == ".tb hurt Bheal 100" && hurtAt < 0 {
			hurtAt = i
		}
	}
	if reviveAt < 0 || (hurtAt >= 0 && hurtAt < reviveAt) {
		t.Fatalf("the revive must precede the heal (revive=%d hurt=%d): %v", reviveAt, hurtAt, gotSent)
	}

	// The character dies again between trials. The start raise is spent, but
	// the later trial's own gear step raises a hire its state reads dead before
	// the heal (PR #347 round 10: a corpse refuses every heal and equip), so the
	// setup does not stop on the corpse.
	mu.Lock()
	dead = true
	mu.Unlock()
	_, rows, err = sweepProv(s, starts).Provision(context.Background(), trial,
		map[string]any{"player": gTester}, "")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	gotRevives = revives
	mu.Unlock()
	if gotRevives != 2 {
		t.Fatalf("a later trial must raise a hire its state reads dead before its heal, saw %d revives", gotRevives)
	}
	for _, row := range rows {
		if strings.Contains(rowEvidence(row), "character dead") {
			t.Fatalf("a hire the trial raised must not read dead at setup: %v", rows)
		}
	}
}

// TestSweepStartLeavesAnUnownedDeadHireAlone: the start raise is not a way
// around the ownership gate. A reused character whose session the bench
// cannot prove is never read or revived, and the trial SKIPs.
func TestSweepStartLeavesAnUnownedDeadHireAlone(t *testing.T) {
	s, _ := newSetupFake(t)
	var mu sync.Mutex
	var sent []string
	s.tbFn = func(line string) []string {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		return nil
	}
	s.scriptTB(".tb party", hireRoster("Atank", "Bheal")...)
	partyN(s, 6, "Atank", "Bheal")
	prov := sweepProv(s, NewSweepStart())
	trial := map[string]any{"bot": map[string]any{"class": "priest", "role": "healer", "level": float64(40)}}
	_, rows, err := prov.Provision(context.Background(), trial, map[string]any{"player": gTester}, "Bheal")
	if needs, skipped := IsSkipped(err); !skipped || needs != "bot_present" {
		t.Fatalf("an unowned reuse must SKIP needs=bot_present: err=%v rows=%v", err, rows)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb revive") || strings.HasPrefix(line, ".tb state") {
			t.Fatalf("an unowned session must never be read or revived: %v", sent)
		}
	}
}

// TestSetupKeepsAFailedStartReviveWithoutBotPresent: a trial whose
// setup_checks omits bot_present still ends INVALID when the sweep could not
// raise its dead hire: the failed row is never dropped, and nothing behind it
// is provisioned on the corpse.
func TestSetupKeepsAFailedStartReviveWithoutBotPresent(t *testing.T) {
	s, f := newSetupFake(t)
	trial := healLatencyTrial(t)
	checks, _ := pyjson.List(trial["setup_checks"])
	kept := []any{}
	for _, c := range checks {
		if pyjson.Str(c) != "bot_present" {
			kept = append(kept, c)
		}
	}
	trial["setup_checks"] = kept

	f.status = map[string]any{"state": "in_world", "guid": "0x0000000000000001",
		"character": "Acmd", "level": 40, "health": 2000, "max_health": 2000,
		"power": 100, "max_power": 100, "mono_ms": 1000, "target": "",
		"x": 0, "y": 0, "z": 0}
	f.units = []map[string]any{
		{"guid": gHire, "name": "Bheal", "level": 40, "health": 0, "max_health": 1500,
			"power": 2000, "max_power": 2000, "in_combat": false, "auras": []any{}, "casting": nil, "target": ""},
	}
	f.script["unit"] = []any{map[string]any{"guid": gTester, "name": "Acmd",
		"health": 2000, "max_health": 2000, "power": 100, "max_power": 100,
		"auras": []any{map[string]any{"spell_id": 71}}, "casting": nil, "target": ""}}
	scriptPriestSetup(s)
	s.scriptParty("Acmd", "Bheal")
	// The hire reads dead and the revive gets the module's typed error
	// record: the raise cannot be proved.
	s.tbFn = func(line string) []string {
		if line == ".tb state Bheal" {
			return benchStateAnswer("Bheal", "dead", 0, 1500)
		}
		return nil
	}
	sent := reuseHireLines(s)

	rep := &Repeat{Trial: trial, TrialID: "priest-holy-heal-latency", Client: s.runner.client,
		Ledger: NewLedger(""), Marks: NewMarks(filepath.Join(t.TempDir(), "marks.jsonl")),
		SweepStart: NewSweepStart()}
	rep.Guard = NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester})
	setup := &LiveSetup{Player: "Acmd", Pool: map[string][]string{"priest": {"Bheal"}},
		TBRunner: s.runner, Server: "test2",
		GrantPath: filepath.Join(t.TempDir(), "grants.json"), Account: "slot-acct",
		SessionPath: filepath.Join(t.TempDir(), "bench-sessions.json")}
	doc, err := setup.Run(context.Background(), rep)
	if err != nil {
		t.Fatalf("a failed raise is the setup's INVALID reason, not an abort: %v", err)
	}
	if boolOf(doc["ok"]) {
		t.Fatalf("a failed start revive must not leave a passing setup: %v", doc["checks"])
	}
	if reason := strOf(doc["invalid_reason"]); reason == "" {
		t.Fatalf("a failed setup must carry an invalid reason")
	}
	present := false
	for _, c := range doc["checks"].([]any) {
		m, _ := c.(map[string]any)
		if m == nil || strOf(m["id"]) != "bot_present" || boolOf(m["ok"]) {
			continue
		}
		present = true
		if ev := rowEvidence(m); !strings.Contains(ev, "character dead at sweep start") {
			t.Fatalf("the kept presence row must name the failed raise: %q", ev)
		}
	}
	if !present {
		t.Fatalf("the failed bot_present row must stay in the document it was not asked for: %v", doc["checks"])
	}
	revives := 0
	for _, line := range sent() {
		if line == ".tb revive Bheal" {
			revives++
		}
		if strings.HasPrefix(line, ".tb level Bheal") {
			t.Fatalf("nothing is provisioned behind a failed raise: %v", sent())
		}
	}
	if revives != 1 {
		t.Fatalf("the setup must ask for the revive exactly once, saw %d: %v", revives, sent())
	}
}

// TestSweepRowKeepsTheGearInvalidOverASkip: a setup that skipped after a kit
// give and left the character's gear unproven is INVALID in the sweep row,
// not SKIPPED: the scorer's trial.json and the gear record carry the verdict.
func TestSweepRowKeepsTheGearInvalidOverASkip(t *testing.T) {
	out := t.TempDir()
	dir := joinPath(out, "t")
	if err := mkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	reason := "Bheal: slot 15: instance 00000000000000f0 is not worn (gear shows empty)"
	if err := dumpDoc(RunJSONPath(out), map[string]any{"skipped": map[string]any{"t": "needs=bot_items"}}); err != nil {
		t.Fatal(err)
	}
	if err := dumpDoc(TrialJSONPath(out, "t"), map[string]any{"trial": "t", "verdict": "INVALID",
		"verdict_reason": reason, "verdicts": []any{}}); err != nil {
		t.Fatal(err)
	}
	if err := dumpDoc(joinPath(dir, "gear-not-restored.json"), map[string]any{"reason": reason}); err != nil {
		t.Fatal(err)
	}
	if verdict, why := TrialResult(out, "t"); verdict != "INVALID" || why != reason {
		t.Fatalf("a gear failure must outrank the setup skip: verdict=%q reason=%q", verdict, why)
	}
	// Without the gear record the skip stands: the precedence is the gear
	// failure's alone, never a blanket "an INVALID trial file wins".
	if err := removeFile(joinPath(dir, "gear-not-restored.json")); err != nil {
		t.Fatal(err)
	}
	if verdict, _ := TrialResult(out, "t"); verdict != "SKIPPED" {
		t.Fatalf("a plain skip must stay SKIPPED, got %q", verdict)
	}
}

// TestSweepStartFailedExtraReviveStopsItsProvisioning: an extra the sweep
// found dead and could not raise is not provisioned behind the failure — no
// engine, level, talent or role command touches the corpse — and its presence
// row carries the reason.
func TestSweepStartFailedExtraReviveStopsItsProvisioning(t *testing.T) {
	s, f := newSetupFake(t)
	f.units = []map[string]any{
		{"guid": "0x0000000000000004", "name": "Dru", "type": "player", "level": 60,
			"health": 0, "max_health": 3000, "power": 2000, "max_power": 2000,
			"in_combat": false, "auras": []any{}, "casting": nil, "target": ""},
	}
	s.scriptTB(".tb login", "TortoiseBots: Dru is logging in.")
	s.tbFn = func(line string) []string {
		if line == ".tb state Dru" {
			return benchStateAnswer("Dru", "dead", 0, 3000)
		}
		return nil
	}
	sent := reuseHireLines(s)
	partyN(s, 6, "Atank", "Dru")
	trial := map[string]any{"extra_bots": []any{map[string]any{
		"class": "hunter", "role": "dps", "level": float64(60), "items": []any{},
	}}}
	prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner),
		Guard:  NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester}),
		Ledger: NewLedger(""), Player: "Atank", Pool: map[string][]string{"hunter": {"Dru"}},
		SweepStart: NewSweepStart(), ReviveWait: time.Second, RevivePoll: time.Millisecond}
	_, rows, err := prov.ProvisionExtras(context.Background(), trial, map[string]any{"player": gTester}, nil)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, r := range rows {
		byID[strOf(r["id"])] = r
	}
	present := byID["extra_bots_present"]
	if present == nil || rowOK(present) {
		t.Fatalf("a failed raise must fail the extra's presence: %v", present)
	}
	if ev := rowEvidence(present); !strings.Contains(ev, "character dead at sweep start") {
		t.Fatalf("the presence row must name the failed raise: %q", ev)
	}
	revives := 0
	for _, line := range sent() {
		if line == ".tb revive Dru" {
			revives++
		}
		for _, cmd := range []string{".tb engine Dru", ".tb level Dru", ".tb train Dru", ".tb learn Dru", ".tb role Dru"} {
			if strings.HasPrefix(line, cmd) {
				t.Fatalf("nothing is provisioned behind a failed raise: %v", sent())
			}
		}
	}
	if revives != 1 {
		t.Fatalf("the extra must be raised exactly once, saw %d: %v", revives, sent())
	}
}

// TestSweepStartKeepsItsAttemptWhenTheStateIsUnreadable: an unreadable
// `.tb state` is no proof of death: the start raise sends nothing and does
// not spend the sweep's one attempt, and the setup refuses rather than
// sending a hurt at a character whose life it cannot prove. A later trial
// that can read the dead character raises it exactly once.
func TestSweepStartKeepsItsAttemptWhenTheStateIsUnreadable(t *testing.T) {
	s, _ := newSetupFake(t)
	var mu sync.Mutex
	readable, dead, revives := false, true, 0
	s.tbFn = func(line string) []string {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case line == ".tb state Bheal":
			if !readable {
				return nil
			}
			if dead {
				return benchStateAnswer("Bheal", "dead", 0, 1500)
			}
			return benchStateAnswer("Bheal", "non-combat", 1500, 1500)
		case line == ".tb revive Bheal":
			dead = false
			revives++
			return []string{"revive-begin #T",
				"revive bot=Bheal tag=PRACTICE status=revived practice=yes #T",
				"revive-end count=1 records=1 tag=PRACTICE target=Bheal bots=1 revived=1 refused=0 #T"}
		}
		return nil
	}
	sent := reuseHireLines(s)
	starts := NewSweepStart()
	prov := sweepProv(s, starts)

	if ok, why := prov.startRevive(context.Background(), "Bheal"); !ok {
		t.Fatalf("an unreadable state must not fail the start raise: %s", why)
	}
	if starts.spent("Bheal") {
		t.Fatal("an unreadable state must not spend the sweep's one raise")
	}
	if row := prov.ensureAlive(context.Background(), "Bheal"); row == nil || rowOK(row) {
		t.Fatalf("an unreadable state must refuse the setup, got %v", row)
	} else if ev := rowEvidence(row); !strings.Contains(ev, "character state unproved at setup") {
		t.Fatalf("the refusal must name the unproved state: %q", ev)
	}
	for _, line := range sent() {
		if line == ".tb revive Bheal" || strings.HasPrefix(line, ".tb hurt Bheal") {
			t.Fatalf("an unreadable state must send neither a revive nor a hurt: %v", sent())
		}
	}

	// The next trial reads the dead character: the unspent attempt raises it.
	mu.Lock()
	readable = true
	mu.Unlock()
	if ok, why := prov.startRevive(context.Background(), "Bheal"); !ok {
		t.Fatalf("the sweep must raise a dead character once it can read it: %s", why)
	}
	mu.Lock()
	gotRevives := revives
	mu.Unlock()
	if gotRevives != 1 {
		t.Fatalf("the unspent attempt must raise the dead character exactly once, saw %d", gotRevives)
	}
	if !starts.spent("Bheal") {
		t.Fatal("a raise that ran must spend the sweep's one attempt")
	}
}

// TestExtraFoundDeadAtSetupIsNotProvisioned: an extra the sweep's start check
// proved alive but that reads dead before its kit is not provisioned behind
// the failure — no engine, level, talent or role command touches the corpse —
// and its presence row carries the reason.
func TestExtraFoundDeadAtSetupIsNotProvisioned(t *testing.T) {
	s, f := newSetupFake(t)
	f.units = []map[string]any{
		{"guid": "0x0000000000000004", "name": "Dru", "type": "player", "level": 60,
			"health": 3000, "max_health": 3000, "power": 2000, "max_power": 2000,
			"in_combat": false, "auras": []any{}, "casting": nil, "target": ""},
	}
	s.scriptTB(".tb login", "TortoiseBots: Dru is logging in.")
	reads := 0
	s.tbFn = func(line string) []string {
		if line == ".tb state Dru" {
			reads++
			if reads == 1 {
				return benchStateAnswer("Dru", "non-combat", 3000, 3000)
			}
			return benchStateAnswer("Dru", "dead", 0, 3000)
		}
		return nil
	}
	sent := reuseHireLines(s)
	partyN(s, 6, "Atank", "Dru")
	trial := map[string]any{"extra_bots": []any{map[string]any{
		"class": "hunter", "role": "dps", "level": float64(60), "items": []any{},
	}}}
	prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner),
		Guard:  NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester}),
		Ledger: NewLedger(""), Player: "Atank", Pool: map[string][]string{"hunter": {"Dru"}},
		SweepStart: NewSweepStart(), ReviveWait: time.Second, RevivePoll: time.Millisecond}
	_, rows, err := prov.ProvisionExtras(context.Background(), trial, map[string]any{"player": gTester}, nil)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, r := range rows {
		byID[strOf(r["id"])] = r
	}
	present := byID["extra_bots_present"]
	if present == nil || rowOK(present) {
		t.Fatalf("a dead extra must fail the extra's presence: %v", present)
	}
	if ev := rowEvidence(present); !strings.Contains(ev, "character dead at setup") {
		t.Fatalf("the presence row must name the dead character: %q", ev)
	}
	for _, line := range sent() {
		for _, cmd := range []string{".tb engine Dru", ".tb level Dru", ".tb train Dru", ".tb learn Dru",
			".tb role Dru", ".tb hurt Dru"} {
			if strings.HasPrefix(line, cmd) {
				t.Fatalf("nothing is provisioned behind a dead extra: %v", sent())
			}
		}
	}
}

// TestSweepStartSendsTheReviveFromAProvedDeadRead: the read that proves the
// death is the proof the raise acts on. A dropped `.tb state` between that
// proof and the command (here every read after the revive) cannot swallow the
// `.tb revive` or leave the sweep with an unspent attempt and a still-dead
// character; the missing alive proof is the trial's reason.
func TestSweepStartSendsTheReviveFromAProvedDeadRead(t *testing.T) {
	s, _ := newSetupFake(t)
	var mu sync.Mutex
	reads, revives := 0, 0
	s.tbFn = func(line string) []string {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case line == ".tb state Bheal":
			reads++
			if reads == 1 {
				return benchStateAnswer("Bheal", "dead", 0, 1500)
			}
			return nil // the alive read-back is dropped
		case line == ".tb revive Bheal":
			revives++
			return []string{"revive-begin #T",
				"revive bot=Bheal tag=PRACTICE status=revived practice=yes #T",
				"revive-end count=1 records=1 tag=PRACTICE target=Bheal bots=1 revived=1 refused=0 #T"}
		}
		return nil
	}
	prov := sweepProv(s, NewSweepStart())
	prov.ReviveWait = 20 * time.Millisecond
	if ok, why := prov.startRevive(context.Background(), "Bheal"); ok || why == "" {
		t.Fatalf("an unproved raise must fail with its reason: ok=%v why=%q", ok, why)
	}
	mu.Lock()
	got := revives
	mu.Unlock()
	if got != 1 {
		t.Fatalf("the proved-dead read must send .tb revive exactly once, saw %d", got)
	}
}
