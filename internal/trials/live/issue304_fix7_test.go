package live

// issue304_fix7_test.go: round 7 of PR #304. The ownership cases moved to
// issue304_fix8_test.go when round 8 decided ownership once at the top of
// Provision/ProvisionExtras (a reused character the bench does not own is not
// provisioned at all). What stays here: a fresh login the bench itself made
// is recorded with the roster's character GUID, and the readiness rule
// matches the player's — a live bot at 1 health is alive, `.tb revive` cannot
// raise a live character, and a cancelled context ends the alive wait instead
// of busy-polling it.

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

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

// TestEnsureAwakeRefusesADeadHire: the kit precondition raises a dead hire
// once (PR #347 round 10: the bench's own `.tb revive`, before any gear step)
// and refuses it with the INVALID reason when the raise is refused; nothing is
// given or equipped behind it. A cancelled context still ends the check at once.
func TestEnsureAwakeRefusesADeadHire(t *testing.T) {
	s, _ := newSetupFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var sent []string
	s.tbFn = func(line string) []string {
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		switch line {
		case ".tb state Bheal":
			return benchStateAnswer("Bheal", "dead", 0, 1500)
		case ".tb revive Bheal":
			return []string{"error code=revive-refused cmd=revive msg=Bheal cannot be raised #T"}
		}
		return nil
	}
	prov := &Provisioner{TB: tbcmd.NewClient(s.runner), Ledger: NewLedger(""),
		CombatWait: 2 * time.Second, CombatPoll: time.Millisecond}
	start := time.Now()
	row := prov.ensureAwake(ctx, "Bheal")
	elapsed := time.Since(start)
	if row == nil {
		t.Fatalf("a dead hire must fail the kit precondition")
	}
	if ev := rowEvidence(row); !strings.Contains(ev, "character dead at setup") {
		t.Fatalf("the row must name %q: %q", "character dead at setup", ev)
	}
	if elapsed > time.Second {
		t.Fatalf("the refusal must not wait, took %s", elapsed)
	}
	mu.Lock()
	defer mu.Unlock()
	if countLines(sent, ".tb revive") != 1 {
		t.Fatalf("the dead hire must be raised once before the refusal: %v", sent)
	}
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb level") || strings.HasPrefix(line, ".tb equip") || strings.HasPrefix(line, ".tb hurt") {
			t.Fatalf("nothing is provisioned on a dead hire that cannot be raised: %v", sent)
		}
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
