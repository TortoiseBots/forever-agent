package live

// issue278_test.go: rounds 3-4 of the bench fixes.
//
// The 2026-11-27 sweep with this branch still scored 2 of 50. Two defects
// remained:
//
//   - a teardown whose connection was aborted mid-run ("the call was aborted
//     and the connection is closed") left the pool hire online, and the
//     leftover hire made every later trial fail setup with "already logged
//     in or loading". The logout must be retried on a fresh call, a
//     teardown's unproven problems must survive an early return instead of
//     vanishing with it, and a pool bot found already online at setup must
//     be logged out (the pool name is the bench's own character) before it
//     is used.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// teardownRunner wires a Runner's trial teardown over the setup fake, with
// waits short enough for a unit test.
func teardownRunner(s *setupFake) *Runner {
	r := &Runner{Client: s.runner.client, Ledger: NewLedger(""), Server: "test2",
		TeardownPoll: time.Millisecond, LogoutWait: 5 * time.Millisecond}
	r.tbRunner = s.runner
	return r
}

// The live case: the first `.tb logout` ended in an aborted call ("the call
// was aborted and the connection is closed"). That is no proof the hire
// stayed online, so the logout must be attempted again on a fresh call; the
// roster and the unit row then decide. Returning unproved after the first
// transport error left the pool hire online for every later trial.
func TestTrialTeardownRetriesAnAbortedLogoutSend(t *testing.T) {
	s, _ := newSetupFake(t)
	for range 40 {
		s.scriptParty("Atank")
	}
	sends := 0
	inner := s.runner.bot
	s.runner.bot = func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		if strings.HasPrefix(line, ".tb logout") {
			sends++
			if sends == 1 {
				return BotResult{}, errors.New("timed out after 20s: the call was aborted and the connection is closed")
			}
		}
		return inner(ctx, line, waitMS, maxLines)
	}
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb logout") {
			return []string{"TortoiseBots: Bheal is logging out."}
		}
		return nil
	}
	r := teardownRunner(s)
	// The release sends are tokenless and wait a quiet window on the
	// runner's clock; each read advances it a second, so they end at once.
	var ticks int
	s.runner.now = func() time.Time {
		ticks++
		return time.Unix(0, 0).Add(time.Duration(ticks) * time.Second)
	}
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, BotName: "Bheal", TrialID: "t",
		Guids: Guids{Bot: gHire}}
	problems := r.trialTeardown(context.Background(), rep, "t")
	if sends != 2 {
		t.Fatalf("an aborted logout send must be retried once (sends=%d): %v", sends, problems)
	}
	for _, p := range problems {
		if strings.Contains(p, "logout") {
			t.Fatalf("the retried logout must be proved by the roster and the unit row: %v", problems)
		}
	}
}

// A pool bot found already online is this bench's own character (the slot's
// pool names it), so the setup ends that leftover session with `.tb logout`,
// waits for it to leave the party roster, and logs the hire in again. The
// 2026-11-27 sweep left the pool priest online in tank-bear-defensives (an
// aborted teardown); every later trial that wanted it then failed setup with
// "already logged in or loading".
func TestSetupEndsALeftoverSessionBeforeLoggingInAgain(t *testing.T) {
	s, f := newSetupFake(t)
	trial := healLatencyTrial(t)
	var online atomic.Bool
	online.Store(true)
	rosterPage := func() map[string]any {
		members := []any{map[string]any{"name": "Acmd", "guid": "0x0000000000000001", "online": true, "leader": true}}
		if online.Load() {
			members = append(members, map[string]any{"name": "Bheal", "guid": gHire, "online": true, "leader": false})
		}
		return map[string]any{"in_group": true, "leader": "0x0000000000000001", "members": members}
	}
	// The party roster follows the session: a logout takes Bheal off it, a
	// login puts it back.
	f.hook = func(method string, _ map[string]any) {
		if method != "party" {
			return
		}
		f.mu.Lock()
		f.script["party"] = []any{rosterPage()}
		f.mu.Unlock()
	}
	var mu sync.Mutex
	var sent []string
	s.tbFn = func(line string) []string {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		switch {
		case strings.HasPrefix(line, ".tb login"):
			if online.Load() {
				return []string{"TortoiseBots: Bheal not logged in: that bot is already logged in or loading."}
			}
			online.Store(true)
			return []string{"TortoiseBots: Bheal is logging in."}
		case strings.HasPrefix(line, ".tb logout"):
			online.Store(false)
			return []string{"TortoiseBots: Bheal is logging out."}
		}
		return nil
	}
	// The rest of a healthy priest setup: the fake's typed records.
	scriptPriestSetup(s)

	rep := &Repeat{Trial: trial, TrialID: "priest-holy-heal-latency",
		Client: s.runner.client, Ledger: NewLedger(""),
		Marks: NewMarks(t.TempDir() + "/marks.jsonl")}
	rep.Guard = NewGuard(s.runner.client, GuardOptions{PlayerGUID: "0x0000000000000001"})
	setup := &LiveSetup{Player: "Acmd", Pool: map[string][]string{"priest": {"Bheal"}},
		Timeout: 2 * time.Second, TBRunner: s.runner,
		Server: "test2", GrantPath: filepath.Join(t.TempDir(), "grants.json")}
	doc, err := setup.Run(context.Background(), rep)
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	mu.Lock()
	logins, logouts := 0, 0
	for _, line := range sent {
		switch {
		case strings.HasPrefix(line, ".tb login"):
			logins++
		case strings.HasPrefix(line, ".tb logout"):
			logouts++
		}
	}
	mu.Unlock()
	if logouts != 1 {
		t.Fatalf("the leftover session must be logged out once (logouts=%d): %v", logouts, sent)
	}
	if logins != 2 {
		t.Fatalf("the login must be retried after the logout (logins=%d): %v", logins, sent)
	}
	var present map[string]any
	for _, c := range doc["checks"].([]any) {
		if m, ok := c.(map[string]any); ok && strOf(m["id"]) == "bot_present" {
			present = m
		}
	}
	if present == nil || !boolOf(present["ok"]) || strOf(present["value"]) != "Bheal" {
		t.Fatalf("the retried login must adopt the pool bot: %v", present)
	}
	if got := acquiredHires(rep); len(got) != 1 || got[0].name != "Bheal" {
		t.Fatalf("the hire must reach the teardown list: %+v", got)
	}
}

// The extra-hire half of the same rule.
func TestExtraHireEndsALeftoverSessionBeforeLoggingInAgain(t *testing.T) {
	s, f := newSetupFake(t)
	var online atomic.Bool
	online.Store(true)
	f.hook = func(method string, _ map[string]any) {
		if method != "party" {
			return
		}
		members := []any{map[string]any{"name": "Acmd", "guid": "0x0000000000000001", "online": true, "leader": true}}
		if online.Load() {
			members = append(members, map[string]any{"name": "Bx", "guid": gExtra, "online": true, "leader": false})
		}
		f.mu.Lock()
		f.script["party"] = []any{map[string]any{"in_group": true, "leader": "0x0000000000000001", "members": members}}
		f.mu.Unlock()
	}
	var mu sync.Mutex
	var sent []string
	s.tbFn = func(line string) []string {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		switch {
		case strings.HasPrefix(line, ".tb login"):
			if online.Load() {
				return []string{"TortoiseBots: Bx not logged in: that bot is already logged in or loading."}
			}
			online.Store(true)
			return []string{"TortoiseBots: Bx is logging in."}
		case strings.HasPrefix(line, ".tb logout"):
			online.Store(false)
			return []string{"TortoiseBots: Bx is logging out."}
		}
		return nil
	}
	prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner), Server: "test2",
		Ledger: NewLedger(""), Player: "Acmd", Pool: map[string][]string{"priest": {"Bx"}},
		Timeout: 2 * time.Second, LogoutWait: 100 * time.Millisecond, LogoutPoll: 5 * time.Millisecond,
		GrantPath: filepath.Join(t.TempDir(), "grants.json")}
	rep := &Repeat{Client: s.runner.client, Ledger: NewLedger(""), TrialID: "t"}
	prov.OnExtra = func(name string) { rep.noteHire(name, "") }
	prov.OnHireGUID = func(name, guid string) { rep.noteHire(name, guid) }
	trial := map[string]any{"extra_bots": []any{map[string]any{
		"class": "priest", "role": "healer", "level": float64(40)}}}
	if _, _, err := prov.ProvisionExtras(context.Background(), trial, map[string]any{"player": "0x0000000000000001"}, nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	logins, logouts := 0, 0
	for _, line := range sent {
		switch {
		case strings.HasPrefix(line, ".tb login"):
			logins++
		case strings.HasPrefix(line, ".tb logout"):
			logouts++
		}
	}
	mu.Unlock()
	if logouts != 1 || logins != 2 {
		t.Fatalf("the extra hire's leftover session must be ended and the login retried (logins=%d logouts=%d): %v",
			logins, logouts, sent)
	}
	if got := acquiredHires(rep); len(got) != 1 || got[0].name != "Bx" {
		t.Fatalf("the extra hire must reach the teardown list: %+v", got)
	}
}

// An aborted trial must not report its teardown as done: when a repeat ends
// early, the trial teardown still runs, and its unproven problems must come
// back with the error (so a sweep stops instead of starting the next trial
// on a dirty slot) and land in RUN.json.
func TestAbortedTrialReportsItsTeardownProblems(t *testing.T) {
	fake := newFakeServe(t)
	fake.errCodes["status"] = []int{-32601} // no status probe: the report below is the repeat's own failure
	out := t.TempDir()
	runner := &Runner{Out: out, Server: "s1", Label: "t",
		Client: NewClient(fake.rpc()), Ledger: NewLedger(filepath.Join(out, "ledger.jsonl")),
		Setup: &abortingSetup{}, TeardownPoll: time.Millisecond, LogoutWait: 5 * time.Millisecond,
		TeardownTimeout: 2 * time.Second}
	trial := map[string]any{"id": "aborting", "min_valid_s": 0}
	if err := writeTrialFile(out, trial); err != nil {
		t.Fatal(err)
	}
	_, err := runner.RunTrial(context.Background(), trialFilePath(out, "aborting"), 1)
	if err == nil {
		t.Fatal("an aborted trial must not return success")
	}
	var td *TeardownUnproven
	if !errors.As(err, &td) {
		t.Fatalf("the unproven teardown must be reported, got %v", err)
	}
	if len(td.Problems) == 0 {
		t.Fatal("the teardown was abandoned without a problem")
	}
	found := false
	for _, p := range td.Problems {
		if strings.Contains(p, "logout") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the leftover hire's unproved logout must be a problem: %v", td.Problems)
	}
	raw, rerr := os.ReadFile(filepath.Join(out, "RUN.json"))
	if rerr != nil {
		t.Fatalf("RUN.json must record the unproven teardown: %v", rerr)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["teardown_unproven"] == nil {
		t.Fatalf("RUN.json names no teardown_unproven: %s", raw)
	}
}

// One hire's release window must not spend the next hire's: a hire whose
// aborting logout waits its window out left a shared release context
// expired, so the second hire's logout answered "the call was aborted"
// without a send and stayed online. Each hire now gets its own release
// context, so the second is logged out and the first is reported.
func TestEachHireGetsItsOwnReleaseWindow(t *testing.T) {
	s, _ := newSetupFake(t)
	for range 40 {
		s.scriptParty("Atank")
	}
	s.scriptTB(".tb role clear", "role-begin #T",
		"role bot=Acmd role= seq=8 status=queued #T",
		"role-end role= target=Acmd count=1 records=1 queued=1 #T")
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb logout Bx") {
			return []string{"TortoiseBots: Bx is logging out."}
		}
		return nil
	}
	inner := s.runner.bot
	s.runner.bot = func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		if strings.HasPrefix(line, ".tb logout Bheal") {
			select {
			case <-time.After(300 * time.Millisecond):
			case <-ctx.Done():
			}
			return BotResult{}, errors.New("timed out after 20s: the call was aborted and the connection is closed")
		}
		return inner(ctx, line, waitMS, maxLines)
	}
	r := teardownRunner(s)
	r.TeardownTimeout = 200 * time.Millisecond
	// The tokenless release lines collect a quiet window on the runner's
	// clock; each read advances it a second, so they end at once.
	var ticks int
	s.runner.now = func() time.Time {
		ticks++
		return time.Unix(0, 0).Add(time.Duration(ticks) * time.Second)
	}
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, BotName: "Bheal", TrialID: "t",
		Guids: Guids{Bot: gHire, Extras: []string{gExtra}}, ExtraNames: []string{"Bx"}}
	rep.noteHire("Bheal", gHire)
	rep.noteHire("Bx", gExtra)
	problems := r.trialTeardown(context.Background(), rep, "t")
	sawFirst, sawSecond := false, false
	for _, p := range problems {
		if strings.Contains(p, "logout of Bheal") {
			sawFirst = true
		}
		if strings.Contains(p, "logout of Bx") {
			sawSecond = true
		}
	}
	if !sawFirst {
		t.Fatalf("the aborted logout must be reported: %v", problems)
	}
	if sawSecond {
		t.Fatalf("the second hire must get a release window of its own: %v", problems)
	}
}

// abortingSetup logs a hire in (registering it exactly as the live setup
// does) and then fails the repeat with a transport error, like a run whose
// call was aborted.
type abortingSetup struct{}

func (a *abortingSetup) Run(ctx context.Context, rep *Repeat) (map[string]any, error) {
	rep.noteHire("Bheal", gHire)
	rep.BotName, rep.Guids.Bot = "Bheal", gHire
	return nil, errors.New("timed out after 20s: the call was aborted and the connection is closed")
}
