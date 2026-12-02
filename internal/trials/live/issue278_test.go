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
	"fmt"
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
	proveHireSessions(t, s, rep, "test2", "Acmd", "Bheal")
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
	sessions := filepath.Join(t.TempDir(), "bench-sessions.json")
	seedBenchSession(t, sessions, BenchSession{Server: "test2", Account: "slot-acct", Character: "Bheal", GUID: gHire, Master: "Acmd"})
	setup := &LiveSetup{Player: "Acmd", Pool: map[string][]string{"priest": {"Bheal"}},
		Timeout: 2 * time.Second, TBRunner: s.runner,
		Server: "test2", GrantPath: filepath.Join(t.TempDir(), "grants.json"),
		Account: "slot-acct", SessionPath: sessions}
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
		case strings.HasPrefix(line, ".tb party"):
			// The session online under the pool name is the bench's own: the
			// module reports it bound to the master the record names.
			return hireRoster("Acmd", "Bx")
		}
		return nil
	}
	sessions := filepath.Join(t.TempDir(), "bench-sessions.json")
	seedBenchSession(t, sessions, BenchSession{Server: "test2", Account: "slot-acct", Character: "Bx", GUID: gExtra, Master: "Acmd"})
	prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner), Server: "test2",
		Ledger: NewLedger(""), Player: "Acmd", Pool: map[string][]string{"priest": {"Bx"}},
		Timeout: 2 * time.Second, LogoutWait: 100 * time.Millisecond, LogoutPoll: 5 * time.Millisecond,
		GrantPath: filepath.Join(t.TempDir(), "grants.json"),
		Account:   "slot-acct", SessionPath: sessions}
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
	fake.botFn = func(line string) []string {
		tok := ""
		if i := strings.LastIndex(line, " #"); i >= 0 {
			tok = line[i+1:]
		}
		if strings.HasPrefix(line, ".tb party") {
			out := hireRoster("Acmd", "Bheal")
			for i := range out {
				out[i] = strings.ReplaceAll(out[i], "#T", tok)
			}
			return out
		}
		return nil
	}
	out := t.TempDir()
	runner := &Runner{Out: out, Server: "s1", Label: "t", Account: "slot-acct",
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
	proveHireSessions(t, s, rep, "test2", "Acmd", "Bheal", "Bx")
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
	// The login recorded the session (sessions.go): the teardown can tie the
	// hire's live session to this run's master, as a live login does.
	rep.Account = "slot-acct"
	rep.SessionPath = joinPath(rep.Dir, "bench-sessions.json")
	_ = (&sessionFile{path: rep.SessionPath}).add(BenchSession{Server: rep.Server, Account: rep.Account,
		Character: "Bheal", Master: "Acmd"})
	return nil, errors.New("timed out after 20s: the call was aborted and the connection is closed")
}

// seedBenchSession writes one bench-started session record (see sessions.go):
// the proof a leftover session under a pool name is the bench's own.
func seedBenchSession(t *testing.T, path string, rec BenchSession) {
	t.Helper()
	sf := &sessionFile{path: path}
	if err := sf.add(rec); err != nil {
		t.Fatalf("seed a session record: %v", err)
	}
}

// hireRoster is the module's party roster answer with master leading and each
// hire an online bot bound to it: what the module reports for the sessions a
// bench logged in itself.
func hireRoster(master string, names ...string) []string {
	out := []string{"party-begin #T",
		"party member=" + master + " leader=yes online=yes bot=no class=warrior level=40 role=tank engine=no master= commanded=no #T"}
	for _, name := range names {
		out = append(out, "party member="+name+" leader=no online=yes bot=yes class=priest level=40 role=healer engine=yes master="+master+" commanded=yes #T")
	}
	out = append(out, fmt.Sprintf("party-end leader=%s count=%d records=%d bots=%d raid=no commander= #T",
		master, len(names)+1, len(names)+1, len(names)))
	return out
}

// proveHireSessions makes the hires' live sessions provable in a teardown
// test: one bench record per hire naming the master it was logged in with and
// the character GUID the server's roster gives it (sessions.go), the module's
// party roster answering with each hire bound to that master, and the serve's
// roster naming the hire at its GUID until its logout is accepted. A teardown
// ends only a session the record and both rosters agree on.
func proveHireSessions(t *testing.T, s *setupFake, rep *Repeat, server, master string, names ...string) {
	t.Helper()
	rep.Server = server
	rep.Account = "slot-acct"
	if rep.SessionPath == "" {
		rep.SessionPath = filepath.Join(t.TempDir(), "bench-sessions.json")
	}
	var mu sync.Mutex
	guids := map[string]string{}
	online := map[string]bool{}
	sf := &sessionFile{path: rep.SessionPath}
	for i, name := range names {
		guid := testHireGUID(rep, name, i)
		if have, ok, err := sf.forSession(server, rep.Account, name); err == nil && ok && have.GUID != "" {
			// The login recorded its own proof: keep the GUID it read from
			// the server rather than a test stand-in.
			guid = have.GUID
		} else {
			seedBenchSession(t, rep.SessionPath, BenchSession{Server: server, Account: rep.Account,
				Character: name, GUID: guid, Master: master})
		}
		guids[strings.ToLower(name)] = guid
		online[strings.ToLower(name)] = true
	}
	s.fake.mu.Lock()
	s.fake.partyFn = func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		members := []any{map[string]any{"name": master, "guid": gTester, "online": true, "leader": true}}
		for _, name := range names {
			if !online[strings.ToLower(name)] {
				continue
			}
			members = append(members, map[string]any{"name": name, "guid": guids[strings.ToLower(name)],
				"online": true, "leader": false})
		}
		return map[string]any{"in_group": true, "leader": gTester, "members": members}
	}
	s.fake.mu.Unlock()
	roster := hireRoster(master, names...)
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb party") {
			return roster
		}
		var out []string
		if inner != nil {
			out = inner(line)
		}
		if strings.HasPrefix(line, ".tb logout ") {
			// The server's roster drops the hire only when the module
			// accepted the logout; an aborted send or a refusal leaves it.
			name := strings.TrimSpace(strings.TrimPrefix(line, ".tb logout "))
			if i := strings.Index(name, " #"); i >= 0 {
				name = name[:i]
			}
			joined := strings.ToLower(strings.Join(out, " "))
			if !strings.Contains(joined, "not logged in") && !strings.Contains(joined, "usage") &&
				!strings.Contains(joined, "error") {
				mu.Lock()
				online[strings.ToLower(name)] = false
				mu.Unlock()
			}
		}
		return out
	}
}

// testHireGUID is the character GUID a teardown test gives a hire: the one
// the repeat recorded, or a fixed stand-in when the setup document has none.
func testHireGUID(rep *Repeat, name string, i int) string {
	if rep.BotName != "" && strings.EqualFold(rep.BotName, name) && rep.Guids.Bot != "" {
		return rep.Guids.Bot
	}
	for j, extra := range rep.ExtraNames {
		if strings.EqualFold(extra, name) && j < len(rep.Guids.Extras) {
			return rep.Guids.Extras[j]
		}
	}
	if i < len(rep.Guids.Extras) {
		return rep.Guids.Extras[i]
	}
	return fmt.Sprintf("0x%016x", 0xa0+i)
}

// An online pool bot with no bench record is not the bench's to end: the
// `already logged in` answer names no owner, so it may be a human's login, a
// hire of another runner, or another account's character with the same name.
// The setup sends no logout and SKIPS the trial with the reason.
func TestSetupSkipsAnOnlineSessionItDidNotStart(t *testing.T) {
	s, _ := newSetupFake(t)
	trial := healLatencyTrial(t)
	var mu sync.Mutex
	var sent []string
	s.tbFn = func(line string) []string {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		if strings.HasPrefix(line, ".tb login") {
			return []string{"TortoiseBots: Bheal not logged in: that bot is already logged in or loading."}
		}
		return nil
	}
	scriptPriestSetup(s)

	rep := &Repeat{Trial: trial, TrialID: "priest-holy-heal-latency",
		Client: s.runner.client, Ledger: NewLedger(""),
		Marks: NewMarks(t.TempDir() + "/marks.jsonl")}
	rep.Guard = NewGuard(s.runner.client, GuardOptions{PlayerGUID: "0x0000000000000001"})
	setup := &LiveSetup{Player: "Acmd", Pool: map[string][]string{"priest": {"Bheal"}},
		Timeout: 2 * time.Second, TBRunner: s.runner,
		Server: "test2", GrantPath: filepath.Join(t.TempDir(), "grants.json")}
	_, err := setup.Run(context.Background(), rep)
	needs, skipped := IsSkipped(err)
	if !skipped || needs != "bot_present" {
		t.Fatalf("an online session the bench did not start must SKIP needs=bot_present, got %v", err)
	}
	if !strings.Contains(err.Error(), "did not start") {
		t.Fatalf("the skip must say why the session was left alone: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb logout") {
			t.Fatalf("a session the bench did not start must never be logged out: %v", sent)
		}
	}
	if got := acquiredHires(rep); len(got) != 0 {
		t.Fatalf("no hire was acquired, so the teardown list must stay empty: %+v", got)
	}
}

// A record of the same pool name on another account (or another server) is a
// different session: the record must match server AND account AND character.
func TestLeftoverSessionNeedsTheSameAccountAndCharacter(t *testing.T) {
	s, _ := newSetupFake(t)
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb login") {
			return []string{"TortoiseBots: Bheal not logged in: that bot is already logged in or loading."}
		}
		return nil
	}
	sessions := filepath.Join(t.TempDir(), "bench-sessions.json")
	seedBenchSession(t, sessions, BenchSession{Server: "test2", Account: "another-acct", Character: "Bheal", Master: "Acmd"})
	seedBenchSession(t, sessions, BenchSession{Server: "other-server", Account: "slot-acct", Character: "Bheal", Master: "Acmd"})
	prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner), Server: "test2",
		Ledger: NewLedger(""), Player: "Acmd", Pool: map[string][]string{"priest": {"Bheal"}},
		Timeout: 2 * time.Second, LogoutWait: 20 * time.Millisecond, LogoutPoll: 5 * time.Millisecond,
		GrantPath: filepath.Join(t.TempDir(), "grants.json"),
		Account:   "slot-acct", SessionPath: sessions}
	trial := map[string]any{"bot": map[string]any{"class": "priest", "role": "healer", "level": float64(40)}}
	_, rows, err := prov.Provision(context.Background(), trial, map[string]any{"player": "0x0000000000000001"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rowOK(rows[0]) || !strings.Contains(rowEvidence(rows[0]), "SKIPPED needs=bot_present") {
		t.Fatalf("a record of another account or server must not end the session: %v", rows)
	}
}

// The record's server, account and character all match, but the session online
// now is a login from another master: the bench's hire disconnected and the
// character logged in again. The name cannot tell the two logins apart; the
// master the module reports for the live session can. The bench must leave
// that session alone and SKIP, never send it a logout.
func TestLeftoverSessionBoundToAnotherMasterIsLeftAlone(t *testing.T) {
	s, f := newSetupFake(t)
	// The server's roster still names the character at the guid the login
	// recorded: only the module's master binding differs.
	f.hook = func(method string, _ map[string]any) {
		if method != "party" {
			return
		}
		members := []any{
			map[string]any{"name": "Acmd", "guid": gTester, "online": true, "leader": true},
			map[string]any{"name": "Bheal", "guid": gHire, "online": true, "leader": false},
		}
		f.mu.Lock()
		f.script["party"] = []any{map[string]any{"in_group": true, "leader": gTester, "members": members}}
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
			return []string{"TortoiseBots: Bheal not logged in: that bot is already logged in or loading."}
		case strings.HasPrefix(line, ".tb party"):
			return hireRoster("Zother", "Bheal")
		}
		return nil
	}
	sessions := filepath.Join(t.TempDir(), "bench-sessions.json")
	seedBenchSession(t, sessions, BenchSession{Server: "test2", Account: "slot-acct",
		Character: "Bheal", GUID: gHire, Master: "Acmd"})
	prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner), Server: "test2",
		Ledger: NewLedger(""), Player: "Acmd", Pool: map[string][]string{"priest": {"Bheal"}},
		Timeout: 2 * time.Second, LogoutWait: 20 * time.Millisecond, LogoutPoll: 5 * time.Millisecond,
		GrantPath: filepath.Join(t.TempDir(), "grants.json"),
		Account:   "slot-acct", SessionPath: sessions}
	trial := map[string]any{"bot": map[string]any{"class": "priest", "role": "healer", "level": float64(40)}}
	_, rows, err := prov.Provision(context.Background(), trial, map[string]any{"player": "0x0000000000000001"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rowOK(rows[0]) || !strings.Contains(rowEvidence(rows[0]), "SKIPPED needs=bot_present") {
		t.Fatalf("a session another master logged in must not end: %v", rows)
	}
	if !strings.Contains(rowEvidence(rows[0]), "Zother") {
		t.Fatalf("the skip must name the master the live session carries: %v", rows)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb logout") {
			t.Fatalf("a session that logged in after the bench's own must never be logged out: %v", sent)
		}
	}
}

// The teardown has the same rule: between acquisition and teardown the hire's
// session may end and the character log in again, so `.tb logout` acts on a
// session this run never started. The record and the module's live binding do
// not agree, so no logout is sent and the unproven release is reported.
func TestTeardownLeavesAReplacementSessionAlone(t *testing.T) {
	s, _ := newSetupFake(t)
	var mu sync.Mutex
	var sent []string
	s.tbFn = func(line string) []string {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		switch {
		case strings.HasPrefix(line, ".tb role clear"):
			return []string{"role-begin #T", "role bot=Acmd role= seq=8 status=queued #T",
				"role-end role= target=Acmd count=1 records=1 queued=1 #T"}
		}
		return nil
	}
	r := teardownRunner(s)
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, BotName: "Bheal", TrialID: "t",
		Guids: Guids{Bot: gHire}}
	proveHireSessions(t, s, rep, "test2", "Acmd", "Bheal")
	// The live session is now bound to another master: the replacement login.
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb party") {
			return hireRoster("Zother", "Bheal")
		}
		return inner(line)
	}
	problems := r.trialTeardown(context.Background(), rep, "t")
	mu.Lock()
	defer mu.Unlock()
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb logout") {
			t.Fatalf("the teardown must not log out a session it did not start: %v", sent)
		}
	}
	found := false
	for _, p := range problems {
		if strings.Contains(p, "not sent") && strings.Contains(p, "Zother") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the skipped logout must be a teardown problem naming the live master: %v", problems)
	}
}

// A give the module applied whose answer cannot name the copies it created is
// an unrecorded grant: no grant names the copy's GUID, so no later clear can
// prove it removed. The setup stops with that reason (a fatal error), never as
// a SKIPPED row that lets the next trial give into the same bags again.
func TestSetupStopsOnAGiveItsAnswerCannotName(t *testing.T) {
	s, _ := newSetupFake(t)
	trial := healLatencyTrial(t)
	// The module answers the human line only: no `additem ... created=` record.
	s.tbFn = answerNoCreated
	scriptPriestSetup(s)
	// status/units: the player and the hire at their levels, so provisioning
	// reaches the gear give.
	s.fake.status = map[string]any{"state": "in_world", "guid": "0x0000000000000001",
		"character": "Acmd", "level": 40, "health": 2000, "max_health": 2000,
		"power": 100, "max_power": 100, "mono_ms": 1000, "target": "", "x": 0, "y": 0, "z": 0}
	s.fake.units = []map[string]any{
		{"guid": "0x0000000000000002", "name": "Bheal", "level": 40, "health": 1500, "max_health": 1500,
			"power": 2000, "max_power": 2000, "in_combat": false, "auras": []any{}, "casting": nil, "target": ""},
	}
	s.fake.script["unit"] = []any{map[string]any{"guid": "0x0000000000000001", "name": "Acmd",
		"health": 2000, "max_health": 2000, "power": 100, "max_power": 100,
		"auras": []any{map[string]any{"spell_id": 71}}, "casting": nil, "target": ""}}
	s.scriptParty("Acmd", "Bheal")
	rep := &Repeat{Trial: trial, TrialID: "priest-holy-heal-latency",
		Client: s.runner.client, Ledger: NewLedger(""),
		Marks: NewMarks(t.TempDir() + "/marks.jsonl")}
	rep.Guard = NewGuard(s.runner.client, GuardOptions{PlayerGUID: "0x0000000000000001"})
	setup := &LiveSetup{Player: "Acmd", Pool: map[string][]string{"priest": {"Bheal"}},
		Timeout: 2 * time.Second, TBRunner: s.runner,
		Server: "test2", GrantPath: filepath.Join(t.TempDir(), "grants.json")}
	_, err := setup.Run(context.Background(), rep)
	if err == nil {
		t.Fatal("a give whose answer names no copy must stop the setup")
	}
	if needs, skipped := IsSkipped(err); skipped {
		t.Fatalf("an unrecorded grant is no SKIP (needs=%s): %v", needs, err)
	}
	if !strings.Contains(err.Error(), "cannot be recorded") {
		t.Fatalf("the stop must say the grant could not be recorded: %v", err)
	}
	got := readGrants(t, setup.GrantPath)
	if len(got) != 1 || !got[0].Pending {
		t.Fatalf("no grant may be recorded; the pending record must stay to block the next run: %+v", got)
	}
}

// hireThenAbortSetup provisions a hire in its first repeat and aborts the
// second in player setup, before provisioning: the earlier repeat's hire is
// still online when the trial ends.
type hireThenAbortSetup struct{ runs int }

func (h *hireThenAbortSetup) Run(ctx context.Context, rep *Repeat) (map[string]any, error) {
	h.runs++
	if h.runs > 1 {
		return nil, errors.New("levelup: the call was aborted and the connection is closed")
	}
	rep.noteHireBy("Bheal", gHire, "Acmd")
	return map[string]any{
		"ok": true, "bot_name": "Bheal", "extra_names": []any{},
		"guids": map[string]any{"player": "0x0000000000000001", "bot": gHire,
			"pet": nil, "mobs": []any{}, "marked": nil},
		"checks": []any{map[string]any{"id": "bot_present", "ok": true, "value": "Bheal", "evidence": "test"}},
		"config": map[string]any{"critical": 20, "low": 50, "medium": 70, "ok": false, "source": "default"},
	}, nil
}

// A hire outlives its repeat. When repeat 1 acquired the hire and repeat 2
// aborts in player setup before provisioning anything, the last repeat's own
// release list is empty; the trial teardown must still log out repeat 1's
// hire, so it reads the trial-scoped list.
func TestTrialTeardownReleasesHiresOfEveryRepeat(t *testing.T) {
	s, _ := newSetupFake(t)
	s.scriptTB(".tb role clear", "role-begin #T",
		"role bot=Acmd role= seq=8 status=queued #T",
		"role-end role= target=Acmd count=1 records=1 queued=1 #T")
	var mu sync.Mutex
	var sent []string
	s.tbFn = func(line string) []string {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		switch {
		case strings.HasPrefix(line, ".tb logout"):
			return []string{"TortoiseBots: The character is logging out."}
		case strings.HasPrefix(line, ".tb party"):
			return hireRoster("Acmd", "Bheal")
		}
		return nil
	}
	r := teardownRunner(s)
	r.Out = t.TempDir()
	r.Setup = &hireThenAbortSetup{}
	trial := map[string]any{"id": "two-reps", "min_valid_s": float64(0)}
	if err := r.runRepeat(context.Background(), trial, "two-reps", "two-reps", 1); err != nil {
		t.Fatalf("repeat 1: %v", err)
	}
	if err := r.runRepeat(context.Background(), trial, "two-reps", "two-reps", 2); err == nil {
		t.Fatal("the aborted second repeat must fail")
	}
	if rep := r.lastRep; rep == nil || len(rep.Hires) != 0 {
		t.Fatalf("the last repeat provisioned nothing, its own list must be empty: %+v", rep)
	}
	// The first repeat's login supplied the record and the server's roster of
	// the hire (rule 1), so the teardown may end that session.
	proveHireSessions(t, s, r.lastRep, "test2", "Acmd", "Bheal")
	problems := r.trialTeardown(context.Background(), r.lastRep, "two-reps")
	mu.Lock()
	defer mu.Unlock()
	loggedOut := false
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb logout Bheal") {
			loggedOut = true
		}
	}
	if !loggedOut {
		t.Fatalf("the first repeat's hire must be released by the trial teardown: %v", sent)
	}
	for _, p := range problems {
		if strings.Contains(p, "Bheal") {
			t.Fatalf("the first repeat's hire must be released without a problem: %v", problems)
		}
	}
}

// answerNoCreated answers a give and its preflight the way a module that
// cannot name the copies it created does: itemscan names the carried count
// (inv=, the module's own form), and additem answers the human line only (no
// `created=` record).
func answerNoCreated(line string) []string {
	f := strings.Fields(line)
	switch {
	case len(f) >= 4 && f[1] == "itemscan":
		ids := f[3:]
		out := []string{"itemscan-begin #T"}
		for _, id := range ids {
			out = append(out, fmt.Sprintf("itemscan bot=%s item=%s exists=yes class=0:0 inv=0 canequip=no #T",
				f[2], id))
		}
		out = append(out, fmt.Sprintf("itemscan-end bot=%s count=%d records=%d exist=%d canequip=0 #T",
			f[2], len(ids), len(ids), len(ids)))
		return out
	case len(f) >= 4 && f[1] == "gear" && f[3] == "show":
		// The pre-trial gear read: nothing is worn in this fake.
		return []string{"gear-begin #T", fmt.Sprintf("gear-end count=0 records=0 bots=1 target=%s #T", f[2])}
	case len(f) >= 4 && f[1] == "additem":
		return []string{"TortoiseBots: " + f[2] + " now carries the item."}
	}
	return nil
}
