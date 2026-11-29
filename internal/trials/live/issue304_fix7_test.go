package live

// issue304_fix7_test.go: round 7 of PR #304. Every case here guards the same
// rule from the round-6 re-review: a party-reused character the bench cannot
// prove it logged in is never recorded as a bench session, revived or healed,
// because a record the bench writes itself would make the later ownership
// proofs (benchOwned, the teardown's ownsSession) pass on a session the bench
// never started. The readiness rule also matches the player's: a live bot at 1
// health is alive, `.tb revive` cannot raise a live character, and a cancelled
// context ends the alive wait instead of busy-polling it.

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// reusedHireProv is a provisioner over the fake with a slot account and a
// session file, the two things that let recordSession write a proof. The
// character is in the module's and the serve's party, and no slots entry and
// no session record proves the bench started it.
func reusedHireProv(t *testing.T) (*Provisioner, *setupFake, *fakeServe) {
	t.Helper()
	s, f := newSetupFake(t)
	prov := levelProv(s)
	prov.Server = "test2"
	prov.Account = "slot-acct"
	prov.SessionPath = filepath.Join(t.TempDir(), "bench-sessions.json")
	prov.GrantPath = filepath.Join(t.TempDir(), "grants.json")
	prov.Pool = map[string][]string{"priest": {"Bheal"}}
	prov.Timeout = 2 * time.Second
	prov.CombatWait = 20 * time.Millisecond
	prov.CombatPoll = time.Millisecond
	partyN(s, 6, "Atank", "Bheal")
	s.scriptTB(".tb party", hireRoster("Atank", "Bheal")...)
	s.scriptTB(".tb state", benchStateAnswer("Bheal", "dead", 0, 1500)...)
	f.units = []map[string]any{{"guid": "0x0000000000000002", "name": "Bheal", "type": "player",
		"level": 40, "health": 1500, "max_health": 1500, "power": 2000, "max_power": 2000,
		"in_combat": false, "auras": []any{}, "casting": nil, "target": ""}}
	return prov, s, f
}

// reuseHireLines wraps the fake's `.tb` answer to record every line the
// provisioning sends.
func reuseHireLines(s *setupFake) func() []string {
	var mu sync.Mutex
	var sent []string
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		if inner != nil {
			return inner(line)
		}
		return nil
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sent...)
	}
}

func sentPrefix(lines []string, prefix string) bool {
	for _, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

// TestReusedHireTheBenchDoesNotOwnIsNotRecorded: Provision's reuse path (the
// previous repeat's hire is still in the party) must not write a session
// record for a character neither the slots file nor this process's own record
// proves. Such a record would make benchOwned and the teardown's ownsSession
// pass on a session the bench did not start.
func TestReusedHireTheBenchDoesNotOwnIsNotRecorded(t *testing.T) {
	prov, s, _ := reusedHireProv(t)
	sent := reuseHireLines(s)
	trial := map[string]any{"bot": map[string]any{"class": "priest", "level": float64(40)}}
	if _, _, err := prov.Provision(context.Background(), trial,
		map[string]any{"player": gTester}, "Bheal"); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := prov.sessions().forSession(prov.Server, prov.Account, "Bheal"); err != nil || ok {
		t.Fatalf("a reused hire the bench does not own must not be recorded as a bench session: ok=%v rec=%+v err=%v",
			ok, rec, err)
	}
	if sentPrefix(sent(), ".tb revive") {
		t.Fatalf("a reused hire the bench does not own must not be revived: %v", sent())
	}
}

// TestReusedHireTheBenchDoesNotOwnIsNotRevived: the main hire's ensureAlive
// sends `.tb revive` and `.tb hurt`; a party-reused hire the bench cannot
// prove it logged in must get neither.
func TestReusedHireTheBenchDoesNotOwnIsNotRevived(t *testing.T) {
	prov, s, _ := reusedHireProv(t)
	sent := reuseHireLines(s)
	trial := map[string]any{"bot": map[string]any{"class": "priest", "level": float64(40)}}
	if _, _, err := prov.Provision(context.Background(), trial,
		map[string]any{"player": gTester}, "Bheal"); err != nil {
		t.Fatal(err)
	}
	lines := sent()
	if sentPrefix(lines, ".tb revive") {
		t.Fatalf("a reused hire the bench does not own must not be revived: %v", lines)
	}
	if sentPrefix(lines, ".tb hurt") {
		t.Fatalf("a reused hire the bench does not own must not be healed: %v", lines)
	}
}

// TestReusedExtraTheBenchDoesNotOwnIsNotRecorded: ProvisionExtras writes the
// session record unconditionally too; a reused extra with no proof must not
// become a bench session.
func TestReusedExtraTheBenchDoesNotOwnIsNotRecorded(t *testing.T) {
	s, f := newSetupFake(t)
	tok := "#T"
	f.units = []map[string]any{{"guid": "0x0000000000000002", "name": "Dru", "type": "player",
		"level": 40, "health": 1500, "max_health": 1500, "power": 2000, "max_power": 2000,
		"in_combat": false, "auras": []any{}, "casting": nil, "target": ""}}
	s.scriptTB(".tb engine", "TortoiseBots: engine on.")
	s.scriptTB(".tb state", benchStateAnswer("Dru", "dead", 0, 1500)...)
	s.scriptTB(".tb role", "role-begin "+tok,
		"role bot=Dru role=healer seq=7 status=queued "+tok,
		"role-end role=healer target=Dru count=1 records=1 queued=1 "+tok)
	s.scriptTB(".tb party", hireRoster("Atank", "Dru")...)
	partyN(s, 4, "Atank", "Dru")
	sent := reuseHireLines(s)
	prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner),
		Guard:  NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester}),
		Ledger: NewLedger(""), Player: "Atank", Pool: map[string][]string{"priest": {"Dru"}},
		Server: "test2", Account: "slot-acct",
		SessionPath: filepath.Join(t.TempDir(), "bench-sessions.json"),
		GrantPath:   filepath.Join(t.TempDir(), "grants.json")}
	trial := map[string]any{"extra_bots": []any{map[string]any{
		"class": "priest", "role": "healer", "level": float64(40)}}}
	_, rows, err := prov.ProvisionExtras(context.Background(), trial,
		map[string]any{"player": gTester}, []string{"Dru"})
	if err != nil {
		t.Fatal(err)
	}
	present := map[string]map[string]any{}
	for _, r := range rows {
		present[strOf(r["id"])] = r
	}
	if row := present["extra_bots_present"]; row == nil || !rowOK(row) {
		t.Fatalf("the reused extra must stay present: %v", rows)
	}
	if rec, ok, serr := prov.sessions().forSession(prov.Server, prov.Account, "Dru"); serr != nil || ok {
		t.Fatalf("a reused extra the bench does not own must not be recorded: ok=%v rec=%+v err=%v",
			ok, rec, serr)
	}
	if sentPrefix(sent(), ".tb revive") {
		t.Fatalf("a reused extra the bench does not own must not be revived: %v", sent())
	}
}

// TestFreshLoginStillRecordsItsSession: the gate must not silence the login
// the bench itself made. A fresh pool login is this process's own session and
// is recorded with the character GUID the roster proves, so the teardown can
// end it.
func TestFreshLoginStillRecordsItsSession(t *testing.T) {
	s, f := newSetupFake(t)
	prov := levelProv(s)
	prov.Server = "test2"
	prov.Account = "slot-acct"
	prov.SessionPath = filepath.Join(t.TempDir(), "bench-sessions.json")
	prov.GrantPath = filepath.Join(t.TempDir(), "grants.json")
	prov.Pool = map[string][]string{"priest": {"Bheal"}}
	prov.Timeout = 2 * time.Second
	prov.CombatWait = 20 * time.Millisecond
	prov.CombatPoll = time.Millisecond
	partyN(s, 6, "Atank", "Bheal")
	s.scriptTB(".tb login", "TortoiseBots: Bheal is logging in.")
	s.scriptTB(".tb party", hireRoster("Atank", "Bheal")...)
	s.scriptTB(".tb state", benchStateAnswer("Bheal", "dead", 0, 1500)...)
	f.units = []map[string]any{{"guid": "0x0000000000000002", "name": "Bheal", "type": "player",
		"level": 40, "health": 1500, "max_health": 1500, "power": 2000, "max_power": 2000,
		"in_combat": false, "auras": []any{}, "casting": nil, "target": ""}}
	trial := map[string]any{"bot": map[string]any{"class": "priest", "level": float64(40)}}
	if _, _, err := prov.Provision(context.Background(), trial,
		map[string]any{"player": gTester}, ""); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := prov.sessions().forSession(prov.Server, prov.Account, "Bheal")
	if err != nil || !ok {
		t.Fatalf("a fresh login the bench started must be recorded: ok=%v err=%v", ok, err)
	}
	if rec.GUID != "0x0000000000000002" {
		t.Fatalf("the record must carry the roster's character GUID: %+v", rec)
	}
}

// TestEnsureAwakeLiveBotAtOneHealthIsNotRevived: only the state's dead flag is
// death, as on the player's side. `.tb revive` cannot raise a live character,
// so a live bot at 1 health must neither be revived nor fail its row.
func TestEnsureAwakeLiveBotAtOneHealthIsNotRevived(t *testing.T) {
	s, _ := newSetupFake(t)
	var mu sync.Mutex
	var sent []string
	s.tbFn = func(line string) []string {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		if line == ".tb state Bheal" {
			return benchStateAnswer("Bheal", "non-combat", 1, 1500)
		}
		return nil
	}
	prov := &Provisioner{TB: tbcmd.NewClient(s.runner), Ledger: NewLedger(""),
		CombatWait: 50 * time.Millisecond, CombatPoll: time.Millisecond}
	row := prov.ensureAwake(context.Background(), "Bheal")
	if row != nil {
		t.Fatalf("a live bot at 1 health must pass the awake check: %v", row)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb revive") {
			t.Fatalf("a live bot at 1 health must not be revived: %v", sent)
		}
	}
}

// TestEnsureAwakeEndsItsWaitWhenTheContextEnds: a cancelled context must end
// the alive wait at once, never busy-poll `.tb state` until the deadline.
func TestEnsureAwakeEndsItsWaitWhenTheContextEnds(t *testing.T) {
	s, _ := newSetupFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.tbFn = func(line string) []string {
		switch {
		case line == ".tb state Bheal":
			return benchStateAnswer("Bheal", "dead", 0, 1500)
		case strings.HasPrefix(line, ".tb revive"):
			cancel()
			return []string{"revive-begin #T",
				"revive bot=Bheal tag=PRACTICE status=revived practice=yes #T",
				"revive-end count=1 records=1 tag=PRACTICE target=Bheal bots=1 revived=1 refused=0 #T"}
		}
		return nil
	}
	prov := &Provisioner{TB: tbcmd.NewClient(s.runner), Ledger: NewLedger(""),
		CombatWait: 2 * time.Second, CombatPoll: time.Millisecond}
	start := time.Now()
	row := prov.ensureAwake(ctx, "Bheal")
	elapsed := time.Since(start)
	if row == nil {
		t.Fatalf("the revive cannot be proved alive on a cancelled context")
	}
	if elapsed > time.Second {
		t.Fatalf("a cancelled context must end the alive wait at once, took %s", elapsed)
	}
}

// TestPartialEarlierRemovalRetiresItsRecord: `.tb removeitem` may remove fewer
// units than asked. The record must not stay with its full `proven` count,
// because a later run would read the same proof and remove units the earlier
// give never created (here 5 of the 15 left). The records are retired and the
// units that stay become the next baseline.
func TestPartialEarlierRemovalRetiresItsRecord(t *testing.T) {
	prov, s, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Run = "run-b"
	bags.set(1708, 25)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "1",
		"units": 20, "baseline": 0, "grant": 7010})
	inner := s.tbFn
	partial := false
	s.tbFn = func(line string) []string {
		if !partial && strings.HasPrefix(line, ".tb removeitem") {
			// The module destroys only half of what it was asked to.
			partial = true
			f := strings.Fields(line)
			line = strings.Join([]string{f[0], f[1], f[2], f[3], "10"}, " ")
		}
		return inner(line)
	}
	if err := prov.benchStart(context.Background(), "Bheal", []uint32{1708}); err == nil {
		t.Fatalf("a partial removal must stop the run start")
	}
	if got := bags.count(1708); got != 15 {
		t.Fatalf("exactly the 10 removed units may go, bags=%d want 15 (removeitem: %v)", got, bags.seen(".tb removeitem"))
	}
	if left := readGrants(t, prov.GrantPath); len(left) != 0 {
		t.Fatalf("a partially removed record must not stay with its full count: %+v", left)
	}
	// A later run must not read the old proof and remove the five units no
	// record proves.
	next := &Provisioner{Client: prov.Client, TB: prov.TB, Ledger: prov.Ledger,
		Player: prov.Player, Server: prov.Server, GrantPath: prov.GrantPath, Run: "run-c",
		OnBench: prov.OnBench}
	if err := next.benchStart(context.Background(), "Bheal", []uint32{1708}); err != nil {
		t.Fatalf("a retired record must not pollute the next run start: %v", err)
	}
	if got := bags.count(1708); got != 15 {
		t.Fatalf("a later run must remove nothing the retired record cannot prove, bags=%d want 15", got)
	}
}
