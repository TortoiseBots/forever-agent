package live

// issue304_fix9_test.go: round 9 of PR #304, the final polish of the round-8
// ownership gate.
//
//   - An extra's fallback record never overwrites the record of an owned
//     reuse with an empty GUID: when the party roster does not name the
//     character and the unit row names nobody, the login's identity is
//     unknown and the record keeps the GUID the first read gave (Provision
//     already records under that rule).
//   - benchOwned proves the session against the bench's own master
//     (p.Player): a record whose login named another master is not this
//     bench's session, even when the module's live roster still binds it to
//     that other master.

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestUnreadableGUIDKeepsAnOwnedReuseSessionRecord: a reused extra the gate
// accepted (this process's record, the server's GUID, the module's binding)
// must keep that record when the later party read names no GUID and the unit
// row names nobody. The record's GUID is the only identity a teardown can
// require, so an empty one would leave the session unprovable.
func TestUnreadableGUIDKeepsAnOwnedReuseSessionRecord(t *testing.T) {
	s, f := newSetupFake(t)
	prov := levelProv(s)
	prov.Server = "test2"
	prov.Account = "slot-acct"
	prov.SessionPath = filepath.Join(t.TempDir(), "bench-sessions.json")
	prov.GrantPath = filepath.Join(t.TempDir(), "grants.json")
	prov.Pool = map[string][]string{"priest": {"Dru"}}
	prov.Timeout = 2 * time.Second
	prov.CombatWait = 20 * time.Millisecond
	prov.CombatPoll = time.Millisecond
	prov.OnBench = func(string) bool { return true }
	const guid = "0x0000000000000002"
	benchSessionRecord(t, prov, "Dru", guid)
	prov.setCharGUID("Dru", guid)
	// The module's roster names the reuse and binds it to the bench's player,
	// so the ownership gate passes; the serve's party roster never names Dru
	// (the party check fails), and only the gate's unit read shows the GUID.
	var sessionPoolRead atomic.Bool
	var rosterReads atomic.Int64
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb party") {
			// The first roster read is the reuse check, the second the gate's
			// live-binding read: from the second on, the world drops the
			// character from view.
			if rosterReads.Add(1) > 1 {
				sessionPoolRead.Store(true)
			}
			return hireRoster("Atank", "Dru")
		}
		return nil
	}
	partyN(s, 6, "Atank")
	f.unitsFn = func() []map[string]any {
		if !sessionPoolRead.Load() {
			return []map[string]any{{"guid": guid, "name": "Dru", "type": "player",
				"level": 40, "health": 1500, "max_health": 1500, "power": 2000, "max_power": 2000,
				"in_combat": false, "auras": []any{}, "casting": nil, "target": ""}}
		}
		// The core sends no names in its unit rows: the later read names nobody.
		return nil
	}
	trial := map[string]any{"extra_bots": []any{map[string]any{
		"class": "priest", "role": "healer", "level": float64(40)}}}
	_, rows, err := prov.ProvisionExtras(context.Background(), trial, map[string]any{"player": gTester}, []string{"Dru"})
	if err != nil {
		t.Fatalf("an owned reuse must not end the setup with an error: %v", err)
	}
	// The setup did reach the GUID fallback and refused the extra there: a
	// pass that never read the fallback would prove nothing.
	ev := ""
	for _, r := range rows {
		if strOf(r["id"]) == "extra_bots_present" {
			ev += rowEvidence(r)
		}
	}
	if !strings.Contains(ev, "has no distinct party guid") {
		t.Fatalf("the setup must reach the no-GUID fallback for the extra: %q", ev)
	}
	// The record this process wrote still names the login's GUID.
	rec, ok, serr := prov.sessions().forSession(prov.Server, prov.Account, "Dru")
	if serr != nil || !ok {
		t.Fatalf("the owned reuse must keep its session record: ok=%v err=%v", ok, serr)
	}
	if rec.GUID != guid {
		t.Fatalf("an unreadable GUID must not overwrite the record's identity: got %q, want %q", rec.GUID, guid)
	}
	if got := prov.charGUID("Dru"); got != guid {
		t.Fatalf("an unreadable GUID must not overwrite the character's known GUID: got %q, want %q", got, guid)
	}
}

// TestReusedExtraBoundToAnotherMasterIsRefused: a session record whose login
// named a different master is another player's session, not this bench's.
// The gate must prove the record against the bench's own master (p.Player)
// instead of accepting any record that the module's roster binds to the
// master the record itself names.
func TestReusedExtraBoundToAnotherMasterIsRefused(t *testing.T) {
	s, _ := newSetupFake(t)
	prov := levelProv(s)
	prov.Server = "test2"
	prov.Account = "slot-acct"
	prov.SessionPath = filepath.Join(t.TempDir(), "bench-sessions.json")
	prov.GrantPath = filepath.Join(t.TempDir(), "grants.json")
	prov.Pool = map[string][]string{"priest": {"Dru"}}
	prov.Timeout = 2 * time.Second
	prov.CombatWait = 20 * time.Millisecond
	prov.CombatPoll = time.Millisecond
	const guid = "0x0000000000000002"
	seedBenchSession(t, prov.SessionPath, BenchSession{Server: prov.Server, Account: prov.Account,
		Character: "Dru", GUID: guid, Master: "Somemaster", Process: benchProcess,
		At: time.Now().UTC().Format(time.RFC3339)})
	prov.setCharGUID("Dru", guid)
	// The module's roster answers for both masters, so before the fix the
	// gate could read the record's own master (Somemaster) and accept the
	// session as a live bot of that party.
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb party Atank"):
			return hireRoster("Atank", "Dru")
		case strings.HasPrefix(line, ".tb party Somemaster"):
			return hireRoster("Somemaster", "Dru")
		}
		return nil
	}
	sent := reuseHireLines(s)
	partyN(s, 6, "Atank", "Dru")
	trial := map[string]any{"extra_bots": []any{map[string]any{
		"class": "priest", "role": "healer", "level": float64(40)}}}
	_, _, err := prov.ProvisionExtras(context.Background(), trial, map[string]any{"player": gTester}, []string{"Dru"})
	needs, skipped := IsSkipped(err)
	if !skipped || needs != "extra_bots_present" {
		t.Fatalf("a reuse whose record names another master must end the trial SKIPPED needs=extra_bots_present, got %v", err)
	}
	if !strings.Contains(err.Error(), reusedUnowned("healer")) {
		t.Fatalf("the SKIP reason must name the unowned reuse: %v", err)
	}
	why := ""
	for _, rec := range prov.Ledger.OfKind("reuse_unowned") {
		why += strOf(rec["why"])
	}
	if !strings.Contains(why, "names Somemaster as the login's master, not Atank") {
		t.Fatalf("the gate must refuse the record by its master, saw %q", why)
	}
	for _, line := range sent() {
		if provisioningCommand(line) && strings.Contains(strings.ToLower(line), "dru") {
			t.Fatalf("another player's session must get no provisioning command, saw %q", line)
		}
	}
}
