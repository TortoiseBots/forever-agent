package live

// issue304_fix8_test.go: round 8 of PR #304 — the lead's decision that ends
// the partial-ownership class. Ownership is decided ONCE, at the top of
// Provision and ProvisionExtras, before any provisioning command: a character
// the bench does not own (no session record of THIS process that the module's
// live roster still binds to that login) is not provisioned at all — no
// hired/hiredExtra, no recordSession, no engineOn, level, train, talents,
// role, gear, revive, heal or clear. The slots file and bot_pool name
// characters the bench may log in; they prove nothing about the session
// online now. The trial SKIPs with the reason and nothing on the character is
// touched.
//
// The one table drives both procedures over the reuse and the fresh paths of
// both a main hire and an extra, and asserts that the unowned character gets
// no provisioning command (only the ownership proof's roster read and, on the
// fresh path, the login attempt that discovers the foreign session).

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// provisioningCommand reports whether a `.tb` line is a provisioning step (a
// mutation or a read that belongs to provisioning). The ownership proof reads
// the module roster with `.tb party <master>`, and the fresh path's login
// attempt names the character; neither provisions.
func provisioningCommand(line string) bool {
	if strings.HasPrefix(line, ".tb party ") || strings.HasPrefix(line, ".tb login ") {
		return false
	}
	for _, prefix := range []string{
		".tb engine", ".tb level", ".tb train", ".tb learn", ".tb equip", ".tb additem",
		".tb role", ".tb power", ".tb group", ".tb order", ".tb hurt", ".tb revive",
		".tb state", ".tb itemscan", ".tb gear", ".tb removeitem", ".tb loot", ".tb kill",
	} {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

// benchSessionRecord seeds one session record this process wrote, with the
// character GUID the serve's roster shows and the master the login named: the
// proof ownsSession needs to read the session as the bench's own.
func benchSessionRecord(t *testing.T, prov *Provisioner, character, guid string) {
	t.Helper()
	seedBenchSession(t, prov.SessionPath, BenchSession{Server: prov.Server, Account: prov.Account,
		Character: character, GUID: guid, Master: prov.Player, Process: benchProcess,
		At: time.Now().UTC().Format(time.RFC3339)})
}

// unownedFixture is a provisioner with a slot account and a session file, the
// two things a session record needs; the tested character can be reached
// through the slots file (OnBench says yes) and through the module's party,
// but no record of this process's own login proves the session online now.
func unownedFixture(t *testing.T, character string) (*Provisioner, *setupFake) {
	t.Helper()
	s, f := newSetupFake(t)
	prov := levelProv(s)
	prov.Server = "test2"
	prov.Account = "slot-acct"
	prov.SessionPath = filepath.Join(t.TempDir(), "bench-sessions.json")
	prov.GrantPath = filepath.Join(t.TempDir(), "grants.json")
	prov.Pool = map[string][]string{"priest": {character}}
	prov.Timeout = 2 * time.Second
	prov.CombatWait = 20 * time.Millisecond
	prov.CombatPoll = time.Millisecond
	// The slots file (and bot_pool) names every character: the MEDIUM's shortcut.
	prov.OnBench = func(string) bool { return true }
	// The fresh path's login discovers a session the bench did not start.
	s.scriptTB(".tb login", "TortoiseBots: "+character+" not logged in: that bot is already logged in or loading.")
	partyN(s, 6, "Atank", character)
	s.scriptTB(".tb party", hireRoster("Atank", character)...)
	f.units = []map[string]any{{"guid": "0x0000000000000002", "name": character, "type": "player",
		"level": 40, "health": 1500, "max_health": 1500, "power": 2000, "max_power": 2000,
		"in_combat": false, "auras": []any{}, "casting": nil, "target": ""}}
	return prov, s
}

// TestUnownedCharacterIsRefusedBeforeAnyProvisioning is the round-8 gate:
// every path that can reach an unowned party-reused character SKIPs and sends
// it no provisioning command at all.
func TestUnownedCharacterIsRefusedBeforeAnyProvisioning(t *testing.T) {
	cases := []struct {
		name       string
		character  string
		role       string
		extra      bool
		fresh      bool
		wantNeeds  string
		wantReason string
	}{
		{
			name: "main reuse", character: "Bheal", role: "tank",
			wantNeeds:  "bot_present",
			wantReason: "needs a bench-owned bot: tank is a reused character the bench does not own",
		},
		{
			name: "main fresh (foreign session)", character: "Bheal", role: "tank", fresh: true,
			wantNeeds:  "bot_present",
			wantReason: "the character is online in a session this bench did not start",
		},
		{
			name: "extra reuse", character: "Dru", role: "healer", extra: true,
			wantNeeds:  "extra_bots_present",
			wantReason: "needs a bench-owned bot: healer is a reused character the bench does not own",
		},
		{
			name: "extra fresh (foreign session)", character: "Dru", role: "healer", extra: true, fresh: true,
			wantNeeds:  "extra_bots_present",
			wantReason: "online in a session this bench did not start",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prov, s := unownedFixture(t, tc.character)
			sent := reuseHireLines(s)
			var trial map[string]any
			var rows []map[string]any
			var err error
			if tc.extra {
				trial = map[string]any{"extra_bots": []any{map[string]any{
					"class": "priest", "role": tc.role, "level": float64(40)}}}
				previous := []string(nil)
				if !tc.fresh {
					previous = []string{tc.character}
				}
				_, rows, err = prov.ProvisionExtras(context.Background(), trial,
					map[string]any{"player": gTester}, previous)
			} else {
				trial = map[string]any{"bot": map[string]any{
					"class": "priest", "role": tc.role, "level": float64(40)}}
				previous := ""
				if !tc.fresh {
					previous = tc.character
				}
				_, rows, err = prov.Provision(context.Background(), trial,
					map[string]any{"player": gTester}, previous)
			}
			// The refusal: a SKIPPED row naming the need, and the new gate's
			// reason on the reuse paths (the fresh path already refused at the
			// foreign-session login).
			rowID := "bot_present"
			if tc.extra {
				rowID = "extra_bots_present"
			}
			var row map[string]any
			for _, r := range rows {
				if strOf(r["id"]) == rowID {
					row = r
				}
			}
			if row == nil {
				t.Fatalf("no %s row: %v", rowID, rows)
			}
			if rowOK(row) {
				t.Fatalf("%s must not pass for an unowned character: %v", rowID, row)
			}
			ev := rowEvidence(row)
			if !strings.Contains(ev, "SKIPPED needs="+tc.wantNeeds) || !strings.Contains(ev, tc.wantReason) {
				t.Fatalf("%s evidence must be the SKIP with the reason %q: %q", rowID, tc.wantReason, ev)
			}
			if tc.fresh && !tc.extra {
				if err != nil {
					t.Fatalf("the main hire's fresh foreign-session path refuses with a row, not an error: %v", err)
				}
			} else {
				// Round 10: an extra's foreign session is an environment
				// SKIP too, not an INVALID trial (setup.go's skippedNeed).
				needs, skipped := IsSkipped(err)
				if !skipped || needs != tc.wantNeeds {
					t.Fatalf("the gate must end the trial SKIPPED needs=%s, got %v", tc.wantNeeds, err)
				}
				if !strings.Contains(err.Error(), tc.wantReason) {
					t.Fatalf("the SKIP reason must say %q: %q", tc.wantReason, err.Error())
				}
			}
			// Nothing on the character is touched: no provisioning command,
			// and no line that names it beyond the fresh path's login attempt
			// (which only discovers the foreign session).
			for _, line := range sent() {
				if provisioningCommand(line) {
					t.Fatalf("an unowned character must get no provisioning command, saw %q: %v", line, sent())
				}
				if !strings.Contains(strings.ToLower(line), strings.ToLower(tc.character)) {
					continue
				}
				if tc.fresh && strings.HasPrefix(line, ".tb login ") {
					continue
				}
				t.Fatalf("an unowned character must get no command of its own, saw %q: %v", line, sent())
			}
			// The MEDIUM: no record is written for a session the bench did not
			// start, whatever the slots file says.
			if rec, ok, serr := prov.sessions().forSession(prov.Server, prov.Account, tc.character); serr != nil || ok {
				t.Fatalf("an unowned character must get no session record: ok=%v rec=%+v err=%v", ok, rec, serr)
			}
		})
	}
}

// TestOwnedReuseStillProvisions is the control: a session THIS process logged
// in and can still prove (record, server GUID and the module's binding) is
// provisioned as before, so the gate refuses only the sessions the bench does
// not own — for the main hire and for an extra.
func TestOwnedReuseStillProvisions(t *testing.T) {
	for _, extra := range []bool{false, true} {
		name := "Bheal"
		if extra {
			name = "Dru"
		}
		t.Run(map[bool]string{false: "main", true: "extra"}[extra], func(t *testing.T) {
			prov, s := unownedFixture(t, name)
			benchSessionRecord(t, prov, name, "0x0000000000000002")
			s.scriptTB(".tb state", benchStateAnswer(name, "non-combat", 1500, 1500)...)
			s.scriptTB(".tb engine", "TortoiseBots: engine on.")
			sent := reuseHireLines(s)
			var rows []map[string]any
			var err error
			if extra {
				trial := map[string]any{"extra_bots": []any{map[string]any{
					"class": "priest", "level": float64(40)}}}
				_, rows, err = prov.ProvisionExtras(context.Background(), trial,
					map[string]any{"player": gTester}, []string{name})
			} else {
				trial := map[string]any{"bot": map[string]any{"class": "priest", "level": float64(40)}}
				_, rows, err = prov.Provision(context.Background(), trial,
					map[string]any{"player": gTester}, name)
			}
			if err != nil {
				t.Fatalf("an owned reuse must be provisioned, got %v", err)
			}
			saw := false
			for _, line := range sent() {
				if strings.HasPrefix(line, ".tb engine ") && strings.Contains(line, name) {
					saw = true
				}
			}
			if !saw {
				t.Fatalf("an owned reuse must run the engine step for %s: %v", name, sent())
			}
			rowID := "bot_present"
			if extra {
				rowID = "extra_bots_present"
			}
			ok := false
			for _, r := range rows {
				if strOf(r["id"]) == rowID && rowOK(r) {
					ok = true
				}
			}
			if !ok {
				t.Fatalf("an owned reuse must keep %s ok: %v", rowID, rows)
			}
		})
	}
}
