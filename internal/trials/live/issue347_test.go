package live

// issue347_test.go: PR #347, round 6 bench follow-up. A bench character a
// crashed run, a stopped gate or an earlier manual session left dead has no
// teardown in the sweep that follows: the sweep raises it once, before its
// first trial, with the teardown's own `.tb revive` and alive read-back, and
// never again in that sweep.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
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

	// The character dies again between trials: the sweep does not raise it a
	// second time. The dead read is the later trial's own INVALID reason.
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
	if gotRevives != 1 {
		t.Fatalf("a later trial of the same sweep must not revive again, saw %d revives", gotRevives)
	}
	named := false
	for _, row := range rows {
		if strings.Contains(rowEvidence(row), "character dead at setup") {
			named = true
		}
	}
	if !named {
		t.Fatalf("a dead hire at a later trial must end the setup INVALID with its reason: %v", rows)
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
	if err != nil {
		t.Fatal(err)
	}
	skipped := false
	for _, row := range rows {
		if strings.Contains(rowEvidence(row), "SKIPPED needs=bot_present") {
			skipped = true
		}
	}
	if !skipped {
		t.Fatalf("an unowned reuse must SKIP: %v", rows)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, line := range sent {
		if strings.HasPrefix(line, ".tb revive") || strings.HasPrefix(line, ".tb state") {
			t.Fatalf("an unowned session must never be read or revived: %v", sent)
		}
	}
}
