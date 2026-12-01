package live

// issue278_rules_test.go: fix round 4 of Forever #278. The three rules of the
// bench's ownership of a hire are tested as tables, each row named after the
// case the review found:
//
//   - rule 1 (sessions.go): a session is the bench's only if the bench itself
//     started THAT login and still holds its proof. A record from an earlier
//     run, a record whose character GUID the server does not show, and a
//     server GUID that differs from the record are all no proof: the bench
//     does NOT log out and the teardown reports it.
//   - rule 2 (items.go): the clear deletes a recorded item instance only while
//     the server shows it holding the very units the give put there; a stack
//     since topped up or used down is left in place and reported.
//   - rule 3 (items.go): the journal write check writes a probe record and
//     reads it back, so an empty journal in a directory that cannot be written
//     is refused, and a confirmed grant survives a journal write that fails.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// gOtherGUID is a character GUID the server could show instead of the one a
// login recorded: a different character with the same name does not exist on
// one server, so this stands for a roster that names another character.
const gOtherGUID = "0x0000000000000099"

// writeSessionRecords plants raw session records: the keys a later fix adds
// are visible here before the struct has them, so each row can name the proof
// it is missing.
func writeSessionRecords(t *testing.T, path string, records ...string) {
	t.Helper()
	body := "[" + strings.Join(records, ",") + "]"
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// liveRoster answers the serve's `party` read with master and, while online,
// the hire at hireGUID. It is the server's own roster as the bench's client
// reads it.
func liveRoster(f *fakeServe, online *atomic.Bool, hire, hireGUID string) {
	f.hook = func(method string, _ map[string]any) {
		if method != "party" {
			return
		}
		members := []any{map[string]any{"name": "Acmd", "guid": gTester, "online": true, "leader": true}}
		if online.Load() {
			row := map[string]any{"name": hire, "online": true, "leader": false}
			if hireGUID != "" {
				row["guid"] = hireGUID
			}
			members = append(members, row)
		}
		f.mu.Lock()
		f.script["party"] = []any{map[string]any{"in_group": true, "leader": gTester, "members": members}}
		f.mu.Unlock()
	}
}

// Rule 1: the bench ends a session only when its own record proves the login
// online now. A record from an earlier run is no proof of a later login, and
// the character GUID the server shows now must be the one the login recorded.
func TestBenchEndsOnlyTheLoginItsRecordProves(t *testing.T) {
	rows := []struct {
		name       string
		records    []string // raw session records planted in the bench's file
		ownLogin   bool     // write the record the way a login of this run does
		liveGUID   string   // the guid the server's roster names for the hire now ("" = none)
		wantLogout bool
		wantReason string
	}{
		{
			name:     "a later login under the same master, recorded by an earlier run",
			records:  []string{`{"server":"test2","account":"slot-acct","character":"Bheal","master":"Acmd","guid":"` + gHire + `","process":"an-earlier-run"}`},
			liveGUID: gHire, wantLogout: false, wantReason: "earlier run",
		},
		{
			name:     "the server shows no guid for the character now",
			records:  []string{`{"server":"test2","account":"slot-acct","character":"Bheal","master":"Acmd","guid":"` + gHire + `","process":"an-earlier-run"}`},
			liveGUID: "", wantLogout: false, wantReason: "guid",
		},
		{
			name:     "the server shows a different guid than the login recorded",
			records:  []string{`{"server":"test2","account":"slot-acct","character":"Bheal","master":"Acmd","guid":"` + gOtherGUID + `","process":"an-earlier-run"}`},
			liveGUID: gHire, wantLogout: false, wantReason: "guid",
		},
		{
			name:     "the login this bench started in this run",
			ownLogin: true, liveGUID: gHire, wantLogout: true,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			s, f := newSetupFake(t)
			online := &atomic.Bool{}
			online.Store(true)
			liveRoster(f, online, "Bheal", row.liveGUID)
			if row.liveGUID != "" {
				f.units = []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
					"health": 1500, "max_health": 1500, "auras": []any{}}}
			}
			sessionPath := filepath.Join(t.TempDir(), "bench-sessions.json")
			var sent []string
			s.tbFn = func(line string) []string {
				sent = append(sent, line)
				switch {
				case strings.HasPrefix(line, ".tb party"):
					return hireRoster("Acmd", "Bheal")
				case strings.HasPrefix(line, ".tb logout"):
					online.Store(false)
					f.mu.Lock()
					f.units = nil
					f.mu.Unlock()
					return []string{"TortoiseBots: Bheal is logging out."}
				case strings.HasPrefix(line, ".tb role clear"):
					return []string{"role-begin #T", "role bot=Acmd role= seq=8 status=queued #T",
						"role-end role= target=Acmd count=1 records=1 queued=1 #T"}
				}
				return nil
			}
			if len(row.records) > 0 {
				writeSessionRecords(t, sessionPath, row.records...)
			}
			if row.ownLogin {
				prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner),
					Ledger: NewLedger(""), Server: "test2", Account: "slot-acct",
					Player: "Acmd", SessionPath: sessionPath, GrantPath: filepath.Join(t.TempDir(), "grants.json")}
				prov.setCharGUID("Bheal", gHire)
				prov.recordSession("Bheal")
			}
			r := teardownRunner(s)
			// The hire's master is the record's: the registry does not carry
			// one here, as after a setup that failed before its party check.
			rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, Account: "slot-acct",
				Server: "test2", BotName: "Bheal", TrialID: "t", Guids: Guids{Bot: gHire},
				SessionPath: sessionPath, GrantPath: filepath.Join(t.TempDir(), "grants.json")}
			rep.noteHire("Bheal", gHire)
			problems := r.trialTeardown(context.Background(), rep, "t")
			logouts := 0
			for _, line := range sent {
				if strings.HasPrefix(line, ".tb logout") {
					logouts++
				}
			}
			if row.wantLogout {
				if logouts == 0 {
					t.Fatalf("the login this run started must be logged out: %v", sent)
				}
				return
			}
			if logouts != 0 {
				t.Fatalf("a session the record does not prove must not be logged out: %v", sent)
			}
			found := false
			for _, p := range problems {
				if strings.Contains(p, "not sent") && strings.Contains(strings.ToLower(p), strings.ToLower(row.wantReason)) {
					found = true
				}
			}
			if !found {
				t.Fatalf("the skipped logout must name the missing proof (%q): %v", row.wantReason, problems)
			}
		})
	}
}

// topUpLocked adds units of one recorded instance's item to that instance,
// the way a loot or a mail merging into a stack does.
func (b *bagModel) topUpLocked(guid string, n int) {
	for _, it := range b.items {
		if it.guid == guid {
			it.count += n
			b.inv[it.item] += n
			return
		}
	}
}

// consumeLocked takes units out of one recorded instance, the way a used
// consumable does.
func (b *bagModel) consumeLocked(guid string, n int) {
	for _, it := range b.items {
		if it.guid == guid {
			it.count -= n
			b.inv[it.item] -= n
			if b.inv[it.item] <= 0 {
				delete(b.inv, it.item)
			}
			return
		}
	}
}

// Rule 2: the clear deletes only units the bench created. With a zero
// baseline, a stack that was used down still holds only the bench's units and
// the remainder goes; a stack the id was topped up in from elsewhere may hold
// units the bench did not create, and is left in place and reported.
func TestClearDeletesOnlyTheUnitsTheGivePutThere(t *testing.T) {
	rows := []struct {
		name        string
		change      func(b *bagModel, guid string)
		wantCount   int
		wantDeleted bool
		wantReason  string
	}{
		{name: "the instance holds exactly what the bench added", wantDeleted: true},
		{
			name:      "a stack topped up with units the bench did not create",
			change:    func(b *bagModel, guid string) { b.topUpLocked(guid, 5) },
			wantCount: 10, wantReason: "no longer proves every unit",
		},
		{
			// A stack the hire used is no longer provably the bench's: three
			// used and one looted reads like a whole stack (the review's case).
			name:      "a stack used down after the grant",
			change:    func(b *bagModel, guid string) { b.consumeLocked(guid, 2) },
			wantCount: 3, wantReason: "no longer proves every unit",
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			prov, _, bags := bagProv(t)
			if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 5); err != nil {
				t.Fatal(err)
			}
			granted := readGrants(t, prov.GrantPath)
			if len(granted) != 1 {
				t.Fatalf("one created instance must be one grant: %+v", granted)
			}
			guid := granted[0].GUID
			if row.change != nil {
				bags.mu.Lock()
				row.change(bags, guid)
				bags.mu.Unlock()
			}
			ev, ok := prov.ClearGiven(context.Background(), "Bheal")
			if row.wantDeleted {
				if !ok || !strings.Contains(ev, "cleared") {
					t.Fatalf("an instance holding only the bench's units must be cleared: ok=%v %q", ok, ev)
				}
				if got := bags.count(1708); got != 0 {
					t.Fatalf("the cleared instance must be gone, bags=%d", got)
				}
				if got := readGrants(t, prov.GrantPath); len(got) != 0 {
					t.Fatalf("the settled grant must retire: %+v", got)
				}
				return
			}
			if ok || !strings.Contains(ev, row.wantReason) {
				t.Fatalf("a stack holding units the bench did not put there must be left and reported: ok=%v %q", ok, ev)
			}
			if got := bags.count(1708); got != row.wantCount {
				t.Fatalf("the stack must stay in place, bags=%d want %d", got, row.wantCount)
			}
			if got := readGrants(t, prov.GrantPath); len(got) != 1 {
				t.Fatalf("the unproved grant must stay for the next run: %+v", got)
			}
			if got := bags.seen(".tb removeitem"); len(got) != 0 {
				t.Fatalf("no removal may be sent for a stack the bench cannot attribute: %v", got)
			}
		})
	}
}

// Rule 3: the write check writes a probe record and reads it back. An empty
// journal in a directory that cannot be written is refused, and a journal
// that holds records is left as it was.
func TestJournalCheckWritesAndReadsBackAProbe(t *testing.T) {
	rows := []struct {
		name    string
		seed    bool
		dirMode os.FileMode
		wantOK  bool
	}{
		{name: "an empty journal in a directory that cannot be written", dirMode: 0o500},
		{name: "an empty journal in a writable directory", dirMode: 0o700, wantOK: true},
		{name: "a journal that already holds a record", seed: true, dirMode: 0o700, wantOK: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("a read-only directory does not stop root")
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "grants.json")
			var before []byte
			if row.seed {
				writeGrants(t, path, []ItemGrant{{Server: "test2", Character: "Bheal", Item: 1708,
					GUID: "00000000000000000000000000000001"}})
				var err error
				if before, err = os.ReadFile(path); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(dir, row.dirMode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			g := &grantFile{path: path}
			err := g.writable()
			if row.wantOK {
				if err != nil {
					t.Fatalf("a writable journal must pass the write check: %v", err)
				}
				got, rerr := os.ReadFile(path)
				if row.seed {
					if rerr != nil || string(got) != string(before) {
						t.Fatalf("the write check must leave the journal as it was: %v\n%s", rerr, got)
					}
				} else if rerr == nil && strings.Contains(string(got), "bench-journal-probe") {
					t.Fatalf("the probe record must not stay in the journal: %s", got)
				}
				return
			}
			if err == nil {
				t.Fatal("an empty journal in a directory that cannot be written must fail the write check")
			}
		})
	}
}

// Rule 3: a give whose created GUIDs the server named is clearable even when
// the journal write then fails: the confirmed records stay in memory for the
// teardown that follows.
func TestGrantWhoseJournalWriteFailsStaysClearable(t *testing.T) {
	prov, s, bags := bagProv(t)
	dir := t.TempDir()
	prov.GrantPath = filepath.Join(dir, "grants.json")
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb additem") {
			// The state dir goes away between the write check and the record.
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Error(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		}
		return inner(line)
	}
	_, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 5)
	if err == nil {
		t.Fatalf("a give whose record cannot be written is an unrecorded grant")
	}
	if got := bags.count(1708); got != 5 {
		t.Fatalf("the give must have landed on the server, bags=%d", got)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("the confirmed GUIDs must still be clearable: %q", ev)
	}
	if got := bags.count(1708); got != 0 {
		t.Fatalf("the confirmed instance must be cleared, bags=%d", got)
	}
}

// Fix round 5: the reviewer's server-window cases, each tested where the
// bench can still act without a server-side handle.
//
//   - the count a grant records is the units the bench granted, never a
//     number a later scan showed, so a loot that merged into the new stack
//     before the read-back is never deleted by the clear;
//   - a pending grant record is written before `.tb additem`, and a crash
//     after the give leaves it behind: the next run must not give into those
//     bags again;
//   - the login's proof is read again immediately before every logout send
//     (the retry included): when it cannot be shown, no send goes out.
func TestFixRound5ServerWindows(t *testing.T) {
	rows := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "merged-loot stack left alone", run: testMergedLootStackLeftAlone},
		{name: "crash after additem leaves a pending record that blocks the next grant", run: testCrashAfterAddItemBlocksTheNextGrant},
		{name: "failed re-verify skips the logout", run: testFailedReVerifySkipsTheLogout},
		{name: "failed re-verify skips the retry", run: testFailedReVerifySkipsTheRetry},
	}
	for _, row := range rows {
		t.Run(row.name, row.run)
	}
}

// Rule 1, fix round 5: a loot or a mail merges into the stack the give just
// created, before the server's instance list is read back. The grant's count
// stays the five units the bench granted, so the clear sees ten where it put
// five and leaves the whole stack in place; the recorded count must never be
// the inflated line of the later read.
func testMergedLootStackLeftAlone(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.mu.Lock()
	bags.mergeAfterAdd = 5
	bags.mu.Unlock()
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 5); err == nil || !strings.Contains(err.Error(), "carried count reads") {
		t.Fatalf("a post-give count the bench did not leave must be reported: %v", err)
	}
	if got := bags.count(1708); got != 10 {
		t.Fatalf("the fixture must hold the bench's 5 units plus the 5 looted: %d", got)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok {
		t.Fatalf("a stack holding units the bench did not create must be left and reported: %q", ev)
	}
	if got := bags.count(1708); got != 10 {
		t.Fatalf("the stack must stay in place, bags=%d want 10", got)
	}
	if got := bags.seen(".tb removeitem"); len(got) != 0 {
		t.Fatalf("no removal may be sent for a stack the bench cannot attribute: %v", got)
	}
}

// Rule 2, fix round 5: the give is applied, but its answer never reaches the
// bench (the process died or the call was aborted). The pending record left
// before `.tb additem` is still there, and the next give to that character is
// refused without a send: the bags hold a copy no grant names.
func testCrashAfterAddItemBlocksTheNextGrant(t *testing.T) {
	prov, s, bags := bagProv(t)
	inner := s.runner.bot
	s.runner.bot = func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		res, err := inner(ctx, line, waitMS, maxLines)
		if strings.HasPrefix(line, ".tb additem") {
			// The server applied the give; the answer is lost.
			return BotResult{}, errors.New("timed out after 20s: the call was aborted and the connection is closed")
		}
		return res, err
	}
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 5); err == nil {
		t.Fatal("a give whose answer is lost must fail")
	}
	if got := bags.count(1708); got != 5 {
		t.Fatalf("the fixture must model a give the server applied, bags=%d", got)
	}
	raw, rerr := os.ReadFile(prov.GrantPath)
	if rerr != nil {
		t.Fatalf("a give sent before the crash must leave a pending record on disk: %v", rerr)
	}
	var recs []map[string]any
	if uerr := json.Unmarshal(raw, &recs); uerr != nil {
		t.Fatalf("the journal is not a JSON list: %v\n%s", uerr, raw)
	}
	var pending map[string]any
	for _, rec := range recs {
		if rec["pending"] == true {
			pending = rec
		}
	}
	if pending == nil || pending["item"] != float64(1708) || pending["units"] != float64(5) {
		t.Fatalf("the pending record must name the item and the units about to be granted: %s", raw)
	}
	sends := len(bags.seen(".tb additem"))
	_, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 5)
	if err == nil {
		t.Fatal("a give into bags with an unresolved pending grant must be refused")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "pending") {
		t.Fatalf("the refusal must name the unresolved pending record: %v", err)
	}
	if got := len(bags.seen(".tb additem")); got != sends {
		t.Fatalf("no additem may go out while a pending grant is unresolved: %d sends, want %d", got, sends)
	}
	if got := bags.count(1708); got != 5 {
		t.Fatalf("the bags must be untouched by the refused give, bags=%d", got)
	}
}

// Rule 3, fix round 5: the session was the bench's when the teardown checked
// it, but the proof is gone by the time of the send (the module's roster no
// longer names the hire as an online bot bound to the master). No logout may
// go out: the teardown reports the skipped send instead.
func testFailedReVerifySkipsTheLogout(t *testing.T) {
	s, f := newSetupFake(t)
	online := &atomic.Bool{}
	online.Store(true)
	liveRoster(f, online, "Bheal", gHire)
	f.units = []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
		"health": 1500, "max_health": 1500, "auras": []any{}}}
	var parties atomic.Int32
	var sent []string
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb party"):
			// The clear gate and the release check both see the hire; every
			// later read is a re-verification immediately before a send, and
			// it no longer names the hire.
			if parties.Add(1) <= 2 {
				return hireRoster("Acmd", "Bheal")
			}
			return hireRoster("Acmd")
		case strings.HasPrefix(line, ".tb logout"):
			sent = append(sent, line)
			online.Store(false)
			return []string{"TortoiseBots: Bheal is logging out."}
		}
		return nil
	}
	sessionPath := filepath.Join(t.TempDir(), "bench-sessions.json")
	seedBenchSession(t, sessionPath, BenchSession{Server: "test2", Account: "slot-acct", Character: "Bheal",
		GUID: gHire, Master: "Acmd"})
	r := teardownRunner(s)
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, Account: "slot-acct", Server: "test2",
		BotName: "Bheal", TrialID: "t", Guids: Guids{Bot: gHire}, SessionPath: sessionPath,
		GrantPath: filepath.Join(t.TempDir(), "grants.json")}
	rep.noteHire("Bheal", gHire)
	problems := r.trialTeardown(context.Background(), rep, "t")
	if len(sent) != 0 {
		t.Fatalf("a session whose proof cannot be shown again must not be logged out: %v", sent)
	}
	found := false
	for _, p := range problems {
		if strings.Contains(p, "not sent") && strings.Contains(strings.ToLower(p), "proof") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the skipped logout must name the lost proof: %v", problems)
	}
}

// Rule 3, fix round 5, the retry half: the first send is aborted and the
// proof is gone before the retry. The second send must not go out.
func testFailedReVerifySkipsTheRetry(t *testing.T) {
	s, f := newSetupFake(t)
	online := &atomic.Bool{}
	online.Store(true)
	liveRoster(f, online, "Bheal", gHire)
	f.units = []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
		"health": 1500, "max_health": 1500, "auras": []any{}}}
	var parties atomic.Int32
	var sends atomic.Int32
	inner := s.runner.bot
	s.runner.bot = func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		if strings.HasPrefix(line, ".tb logout") {
			if sends.Add(1) == 1 {
				return BotResult{}, errors.New("timed out after 20s: the call was aborted and the connection is closed")
			}
		}
		return inner(ctx, line, waitMS, maxLines)
	}
	s.tbFn = func(line string) []string {
		if strings.HasPrefix(line, ".tb party") {
			// The clear gate, the release check and the check before the
			// first send see the hire; the check before the retry does not.
			if parties.Add(1) <= 3 {
				return hireRoster("Acmd", "Bheal")
			}
			return hireRoster("Acmd")
		}
		if strings.HasPrefix(line, ".tb logout") {
			return []string{"TortoiseBots: Bheal is logging out."}
		}
		return nil
	}
	sessionPath := filepath.Join(t.TempDir(), "bench-sessions.json")
	seedBenchSession(t, sessionPath, BenchSession{Server: "test2", Account: "slot-acct", Character: "Bheal",
		GUID: gHire, Master: "Acmd"})
	r := teardownRunner(s)
	var ticks int
	s.runner.now = func() time.Time {
		ticks++
		return time.Unix(0, 0).Add(time.Duration(ticks) * time.Second)
	}
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, Account: "slot-acct", Server: "test2",
		BotName: "Bheal", TrialID: "t", Guids: Guids{Bot: gHire}, SessionPath: sessionPath,
		GrantPath: filepath.Join(t.TempDir(), "grants.json")}
	rep.noteHire("Bheal", gHire)
	problems := r.trialTeardown(context.Background(), rep, "t")
	if got := sends.Load(); got != 1 {
		t.Fatalf("the retry must be skipped when the proof cannot be re-shown (sends=%d): %v", got, problems)
	}
	found := false
	for _, p := range problems {
		if strings.Contains(p, "left alone") && strings.Contains(strings.ToLower(p), "no further logout sent") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the skipped retry must name the lost proof: %v", problems)
	}
}
