package live

// The #275 bench findings fixed here: the live sweep of 2026-11-25 stopped
// every class trial in setup. Three are the bench's own reads and one is a
// kit the server does not hold:
//
//   - `status` keeps the level it had at login after `.levelup`, while the
//     server's own `unit` row carries the new one, so the level row failed
//     UNVERIFIED (item 3).
//   - the power set is read back from one `units` snapshot taken right after
//     the command; a lagging snapshot read 19% for a 15% set (item 4).
//   - `.tb logout` answers before the bot leaves, so the next trial's login
//     found it "already logged in"; teardown must see it leave (item 5).
//   - a spec kit spell the server answers `unknown` for cannot be learned: the
//     trial is SKIPPED with needs=bot_spec, never an INVALID from a learn the
//     server can only answer `unknown` (item 6). The overlay's Forever kits
//     now ask for the core's own spells (rogue combat 13877).

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
	"github.com/pjerra/forever-agent/internal/trials/data"
	"github.com/pjerra/forever-agent/internal/trials/gear"
	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

// TestPlayerLevelReadsTheOwnUnitRow pins item 3: the status snapshot stays at
// the pre-levelup level, the server's unit row carries the new one, and the
// row must pass on that read (with exactly one delta sent).
func TestPlayerLevelReadsTheOwnUnitRow(t *testing.T) {
	f := newFakeServe(t)
	var mu sync.Mutex
	unitLevel := 30
	target := ""
	f.statusFn = func() map[string]any {
		mu.Lock()
		tg := target
		mu.Unlock()
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Atank",
			"level": 30, "mono_ms": 1000, "target": tg}
	}
	f.ownUnit = map[string]any{"guid": gTester, "name": "Atank", "type": "player", "level": 30,
		"health": 2000, "max_health": 2000, "power": 100, "max_power": 100, "auras": []any{}}
	f.hook = func(method string, params map[string]any) {
		if method == "target" {
			mu.Lock()
			target, _ = params["guid"].(string)
			mu.Unlock()
			return
		}
		if method != "gm" {
			return
		}
		text, _ := params["text"].(string)
		if !strings.HasPrefix(text, ".levelup ") {
			return
		}
		var delta int
		if _, err := fmt.Sscanf(text, ".levelup %d", &delta); err != nil {
			return
		}
		time.AfterFunc(20*time.Millisecond, func() {
			mu.Lock()
			unitLevel += delta
			level := unitLevel
			mu.Unlock()
			f.setOwnUnitLevel(level)
		})
	}
	cl := NewClient(f.rpc())
	row, err := levelStepSetup(cl, NewLedger("")).ensureLevel(context.Background(), trialLevelOf(60))
	if err != nil {
		t.Fatal(err)
	}
	lines := levelUpLines(f)
	if len(lines) != 1 || levelUpDelta(t, lines[0]) != 30 {
		t.Fatalf("want one .levelup 30 from the stale read, got %v", lines)
	}
	if !rowOK(row) || intOf(row["value"]) != 60 {
		t.Fatalf("the unit row's new level is the read-back: %v", row)
	}
}

// TestPlayerLevelDoesNotTrustAStaleStatus pins the review's case: the status
// snapshot carries the target level, the player's unit row cannot be read, and
// the world may be at another level. A stale status that happens to equal the
// target is no proof, so the row fails UNVERIFIED and no delta is sent.
func TestPlayerLevelDoesNotTrustAStaleStatus(t *testing.T) {
	f := newFakeServe(t)
	f.statusFn = func() map[string]any {
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Atank",
			"level": 60, "mono_ms": 1000, "target": ""}
	}
	// No ownUnit and no units: `unit <guid>` answers "not in view".
	cl := NewClient(f.rpc())
	row, err := levelStepSetup(cl, NewLedger("")).ensureLevel(context.Background(), trialLevelOf(60))
	if err != nil {
		t.Fatal(err)
	}
	if rowOK(row) {
		t.Fatalf("a stale status equal to the target is no proof of the level: %v", row)
	}
	ev := rowEvidence(row)
	if !strings.Contains(ev, "UNVERIFIED") || !strings.Contains(ev, "unit row") {
		t.Fatalf("the row must say UNVERIFIED on the unit row: %q", ev)
	}
	if lines := levelUpLines(f); len(lines) != 0 {
		t.Fatalf("an unreadable level must send no .levelup: %v", lines)
	}
}

// TestEnsureManaWaitsOutAStaleUnitsSnapshot pins item 4: the first reads
// after `.tb power` still show 19%, a moment later the snapshot carries the
// 15% the command set. The row polls instead of judging one stale read.
func TestEnsureManaWaitsOutAStaleUnitsSnapshot(t *testing.T) {
	var mu sync.Mutex
	sent := false
	reads := 0
	prov, _ := manaProv(t, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		power := 1000
		if sent {
			reads++
			if reads < 3 {
				power = 190
			} else {
				power = 150
			}
		}
		return []map[string]any{{"guid": gHire, "name": "", "type": "player", "level": 40,
			"power": power, "max_power": 1000}}
	}, func(line string) []string {
		if strings.HasPrefix(line, ".tb power") {
			mu.Lock()
			sent, reads = true, 0
			mu.Unlock()
			return []string{"TortoiseBots: Bheal mana is set to 15 percent."}
		}
		return nil
	})
	pct := 15.0
	row := prov.ensureMana(context.Background(), BotSpec{Mana: &pct}, "Bheal")
	if !rowOK(row) {
		t.Fatalf("a lagging snapshot must be polled, not judged on one read: %v", row)
	}
	mu.Lock()
	gotReads := reads
	mu.Unlock()
	if gotReads < 3 {
		t.Fatalf("the row passed before the snapshot carried the set value (%d reads)", gotReads)
	}
	if ev := rowEvidence(row); !strings.Contains(ev, "set 15%") {
		t.Fatalf("the evidence must name the set percentage: %q", ev)
	}
}

// TestTrialTeardownWaitsForTheLogoutToLand pins item 5: the module answers
// `.tb logout` before the bot leaves, so the sweep's next login found it
// already online. Teardown reads the party roster and the hire's unit row
// until both prove it gone.
func TestTrialTeardownWaitsForTheLogoutToLand(t *testing.T) {
	s, f := newSetupFake(t)
	// The server still holds the hire's unit until the logout lands.
	f.units = []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
		"health": 1500, "max_health": 1500, "auras": []any{}}}
	// The serve's roster follows the session (proveHireSessions): it names
	// the bot until the module accepts the logout, so a second read after the
	// send is what proves it gone.
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb logout"):
			f.mu.Lock()
			f.units = nil // the character is gone from the server's world
			f.mu.Unlock()
			return []string{"TortoiseBots: Bheal is logging out."}
		case strings.HasPrefix(line, ".tb role clear"):
			return []string{"role-begin #T", "role bot=Acmd role= seq=8 status=queued #T",
				"role-end role= target=Acmd count=1 records=1 queued=1 #T"}
		}
		return nil
	}
	r := &Runner{Client: s.runner.client, Ledger: NewLedger(""), Server: "test2",
		TeardownWait: time.Second, TeardownPoll: time.Millisecond}
	r.tbRunner = s.runner
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, BotName: "Bheal", TrialID: "t",
		Guids: Guids{Bot: gHire}}
	proveHireSessions(t, s, rep, "test2", "Acmd", "Bheal")
	problems := r.trialTeardown(context.Background(), rep, "t")
	for _, p := range problems {
		if strings.Contains(p, "logout") {
			t.Fatalf("the logout must be waited out, not reported: %v", problems)
		}
	}
	// Two reads are the minimum: the ownership proof before the send and the
	// roster read that sees the bot leave after it.
	if got := f.callCount("party"); got < 2 {
		t.Fatalf("teardown stopped after %d roster read(s); it must see the bot leave", got)
	}
}

// TestTrialTeardownLogsOutWhenTheClearRanOutOfTime pins the live 2026-11-27
// regression: the item clear used the teardown context up (a 20-copy stack
// cost one read and one removal per copy), and the logout sent afterwards on
// that same context answered "cancelled: the call was aborted and the
// connection is closed", so the pool hire stayed online and every later trial
// failed setup with "already logged in or loading". The release steps must
// run on a fresh teardown context, independent of the clear.
func TestTrialTeardownLogsOutWhenTheClearRanOutOfTime(t *testing.T) {
	s, f := newSetupFake(t)
	f.units = []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
		"health": 1500, "max_health": 1500, "auras": []any{}}}
	s.scriptParty("Atank")
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb logout"):
			f.mu.Lock()
			f.units = nil // the character is gone from the server's world
			f.mu.Unlock()
			return []string{"TortoiseBots: Bheal is logging out."}
		case strings.HasPrefix(line, ".tb role clear"):
			return []string{"role-begin #T", "role bot=Acmd role= seq=8 status=queued #T",
				"role-end role= target=Acmd count=1 records=1 queued=1 #T"}
		}
		return nil
	}
	r := &Runner{Client: s.runner.client, Ledger: NewLedger(""), Server: "test2",
		TeardownPoll: time.Millisecond, LogoutWait: time.Millisecond}
	r.tbRunner = s.runner
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, BotName: "Bheal", TrialID: "t",
		Guids: Guids{Bot: gHire}}
	proveHireSessions(t, s, rep, "test2", "Acmd", "Bheal")
	dead, cancel := context.WithCancel(context.Background())
	cancel() // the live case: the teardown context was already used up
	problems := r.trialTeardown(dead, rep, "t")
	for _, p := range problems {
		if strings.Contains(p, "logout") {
			t.Fatalf("the logout must not depend on the item clear's context: %v", problems)
		}
	}
}

// TestTrialTeardownReleaseBudgetStartsAfterTheClear pins the timing half of
// the same live case: the clear runs on a live teardown deadline until it
// expires, and the release budget must not have been counting down beside it.
// Otherwise stay, free and logout start on an expired context and the hire
// stays online. Here the clear blocks until its deadline; the release must
// then still prove the logout.
func TestTrialTeardownReleaseBudgetStartsAfterTheClear(t *testing.T) {
	s, f := newSetupFake(t)
	f.units = []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
		"health": 1500, "max_health": 1500, "auras": []any{}}}
	s.scriptParty("Atank")
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb logout"):
			f.mu.Lock()
			f.units = nil // the character is gone from the server's world
			f.mu.Unlock()
			return []string{"TortoiseBots: Bheal is logging out."}
		case strings.HasPrefix(line, ".tb role clear"):
			return []string{"role-begin #T", "role bot=Acmd role= seq=8 status=queued #T",
				"role-end role= target=Acmd count=1 records=1 queued=1 #T"}
		}
		return nil
	}
	// A grant record gives the clear an instance to read; the itemscan below
	// blocks on the clear's own deadline.
	prov := &Provisioner{Server: "test2", GrantPath: filepath.Join(t.TempDir(), "grants.json")}
	writeGrants(t, prov.GrantPath, []ItemGrant{{Server: "test2", Character: "Bheal", Item: 1708,
		GUID: "00000000000000000000000000000001"}})
	inner := s.runner.bot
	s.runner.bot = func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		if strings.HasPrefix(line, ".tb itemscan") {
			<-ctx.Done() // the clear uses its whole window
			return BotResult{}, ctx.Err()
		}
		return inner(ctx, line, waitMS, maxLines)
	}
	// The release sends are tokenless and wait a 1.5 s quiet window on the
	// runner's clock; each read here advances it a second, so the release
	// steps still complete inside a short real budget.
	var ticks int
	s.runner.now = func() time.Time {
		ticks++
		return time.Unix(0, 0).Add(time.Duration(ticks) * time.Second)
	}
	r := &Runner{Client: s.runner.client, Ledger: NewLedger(""), Server: "test2",
		TeardownTimeout: 500 * time.Millisecond, TeardownPoll: time.Millisecond,
		LogoutWait: time.Second}
	r.tbRunner = s.runner
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, BotName: "Bheal", TrialID: "t",
		Guids: Guids{Bot: gHire}, GrantPath: prov.GrantPath}
	proveHireSessions(t, s, rep, "test2", "Acmd", "Bheal")
	// The clear starts on a deadline far longer than the release budget and
	// holds it until it expires: a release clock started beside it is dead.
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	problems := r.trialTeardown(ctx, rep, "t")
	uncleared := false
	for _, p := range problems {
		if strings.Contains(p, "items of Bheal not cleared") {
			uncleared = true
		}
		if strings.Contains(p, "logout") {
			t.Fatalf("the release budget must start after the clear: %v", problems)
		}
	}
	if !uncleared {
		t.Fatalf("the clear must have used its whole deadline: %v", problems)
	}
}

// TestTrialTeardownDoesNotProveALogoutFromTheRosterAlone pins the review's
// case: the roster drops the name (a kick or a disband) while the server still
// holds the bot's unit row. That is not a logout, and teardown must say so.
func TestTrialTeardownDoesNotProveALogoutFromTheRosterAlone(t *testing.T) {
	s, f := newSetupFake(t)
	f.units = []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
		"health": 1500, "max_health": 1500, "auras": []any{}}}
	for range 20 {
		s.scriptParty("Atank")
	}
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb logout"):
			return []string{"TortoiseBots: Bheal is logging out."}
		case strings.HasPrefix(line, ".tb role clear"):
			return []string{"role-begin #T", "role bot=Acmd role= seq=8 status=queued #T",
				"role-end role= target=Acmd count=1 records=1 queued=1 #T"}
		}
		return nil
	}
	r := &Runner{Client: s.runner.client, Ledger: NewLedger(""), Server: "test2",
		TeardownPoll: time.Millisecond, LogoutWait: time.Millisecond}
	r.tbRunner = s.runner
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, BotName: "Bheal", TrialID: "t",
		Guids: Guids{Bot: gHire}}
	proveHireSessions(t, s, rep, "test2", "Acmd", "Bheal")
	problems := r.trialTeardown(context.Background(), rep, "t")
	found := false
	for _, p := range problems {
		if strings.Contains(p, "logout of Bheal") && strings.Contains(p, "still answers its unit") {
			found = true
		}
	}
	if !found {
		t.Fatalf("a roster drop with the unit still online is no logout: %v", problems)
	}
}

// TestTrialTeardownUnitReadErrorIsNoProof pins the narrow not-in-view match: a
// daemon without the unit method answers method-not-found, which says nothing
// about the character; the logout stays unproved.
func TestTrialTeardownUnitReadErrorIsNoProof(t *testing.T) {
	s, f := newSetupFake(t)
	f.units = []map[string]any{{"guid": gHire, "name": "Bheal", "type": "player", "level": 40,
		"health": 1500, "max_health": 1500, "auras": []any{}}}
	f.mu.Lock()
	f.errCodes["unit"] = []int{-32601, -32601, -32601, -32601, -32601, -32601, -32601, -32601}
	f.errMsg["unit"] = "method not found: unit"
	f.mu.Unlock()
	for range 20 {
		s.scriptParty("Atank")
	}
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb logout"):
			return []string{"TortoiseBots: Bheal is logging out."}
		case strings.HasPrefix(line, ".tb role clear"):
			return []string{"role-begin #T", "role bot=Acmd role= seq=8 status=queued #T",
				"role-end role= target=Acmd count=1 records=1 queued=1 #T"}
		}
		return nil
	}
	r := &Runner{Client: s.runner.client, Ledger: NewLedger(""), Server: "test2",
		TeardownPoll: time.Millisecond, LogoutWait: time.Millisecond}
	r.tbRunner = s.runner
	rep := &Repeat{Client: s.runner.client, Ledger: r.Ledger, BotName: "Bheal", TrialID: "t",
		Guids: Guids{Bot: gHire}}
	proveHireSessions(t, s, rep, "test2", "Acmd", "Bheal")
	problems := r.trialTeardown(context.Background(), rep, "t")
	found := false
	for _, p := range problems {
		if strings.Contains(p, "logout of Bheal") && strings.Contains(p, "unit read failed") {
			found = true
		}
	}
	if !found {
		t.Fatalf("a method-not-found unit read is no proof of a logout: %v", problems)
	}
}

// TestTalentKitAbsentOnForeverIsSkipped pins item 6: when the server answers
// `unknown` for a kit spell, the trial must be SKIPPED with needs=bot_spec,
// never INVALID from the learn. The Forever kit asks for Blade Flurry (13877);
// a server that lacks even that must still skip and name it.
func TestTalentKitAbsentOnForeverIsSkipped(t *testing.T) {
	s, _ := newSetupFake(t)
	s.scriptTB(".tb learn Bnrog 13877", "learn-begin #T",
		"learn bot=Bnrog spell=13877 result=unknown name=Blade%20Flurry #T",
		"learn-end bot=Bnrog count=1 records=1 learned=0 #T")
	prov := levelProv(s)
	prov.TB = tbcmd.NewClient(s.runner)
	row := prov.ensureTalents(context.Background(), BotSpec{Class: "rogue", Spec: "combat"}, "Bnrog")
	if row == nil {
		t.Fatal("no bot_spec row")
	}
	if rowOK(row) {
		t.Fatalf("a kit the server cannot learn is no proof of the spec: %v", row)
	}
	ev := rowEvidence(row)
	if needs := skippedIn(ev); needs != "bot_spec" {
		t.Fatalf("want SKIPPED needs=bot_spec, got %q", ev)
	}
	if !strings.Contains(ev, "13877") || !strings.Contains(ev, "Blade Flurry") || !strings.Contains(ev, "unknown") || !strings.Contains(ev, "module/core gap") {
		t.Fatalf("the skip must name the missing id and spell, the server's answer, and module/core gap: %q", ev)
	}
}

// TestTalentKitInvalidIsStillAFailure keeps the other learn answers a failure:
// the server knows the spell and refused it, which is not a server gap.
func TestTalentKitInvalidIsStillAFailure(t *testing.T) {
	s, _ := newSetupFake(t)
	s.scriptTB(".tb learn Bnrog 13877", "learn-begin #T",
		"learn bot=Bnrog spell=13877 result=not-learned name=Blade%20Flurry #T",
		"learn-end bot=Bnrog count=1 records=1 learned=0 #T")
	prov := levelProv(s)
	prov.TB = tbcmd.NewClient(s.runner)
	row := prov.ensureTalents(context.Background(), BotSpec{Class: "rogue", Spec: "combat"}, "Bnrog")
	if rowOK(row) || skippedIn(rowEvidence(row)) != "" {
		t.Fatalf("not-learned is a failed row, not a SKIP: %v", row)
	}
}

type gearFakeWorld struct {
	mu          sync.Mutex
	f           *fakeServe
	sf          *setupFake
	known       bool
	stale       bool
	staleReason string
	backpack    map[int32]bool
	equipped    map[int]int32
	unconfirmed map[int32]bool
	// eqUnconfirmed marks equipment slots whose row is the client's guess
	// (an own move the server has not confirmed); pending lists the slots an
	// unconfirmed move touched.
	eqUnconfirmed map[int]bool
	pending       []int
	// equipMovesConfirmed is the `equipment` answer's own capability: true
	// models a core whose equipment update the client decodes, false the
	// ForeverCore behaviour (the move's slot stays pending).
	equipMovesConfirmed bool
	// slotGUID overrides the instance GUID the snapshot names for a slot (an
	// older copy of the same entry, an earlier slot view).
	slotGUID map[int]string
	// nextInstance numbers the item instance GUIDs the fake hands out.
	nextInstance int
	learned      []int
	added        []int32
	equipCalls   []int32
	dropAddItem  bool
	unconfirmEq  bool
	equipErr     string

	// The test kit's item commands for the trial player (`.tb equip`,
	// `.tb removeitem`, `.tb unequip`): the bags, the worn slots and the
	// instance the bench's own record names.
	slotOf  map[int32]int
	bagC    map[int32]int
	bagGUID map[int32]string
	eqGUID  map[int]string
	// bagRowGUID makes the inv hook name an instance the module's own answer
	// named (a copy that moved from a slot to the bags).
	bagRowGUID map[int32]string
	nextItemID int
	tbLines    []string
	t          *testing.T
	equipWhy   string // a refusal reason for the next `.tb equip`
	// noOffHandBag drops the bag row after an unequip (a move the client
	// cannot see land).
	noOffHandBag bool
}

// instanceGUID is one item instance's GUID in the fake: distinct per slot, so a
// snapshot row can only prove the instance an equip answer named.
func (gw *gearFakeWorld) instanceGUID(slot int) string {
	if slot < 0 {
		slot = 0
	}
	return fmt.Sprintf("0x%016x", uint64(0x5000000000000000)+uint64(slot)+1)
}

func newGearFakeWorld(t *testing.T) *gearFakeWorld {
	t.Helper()
	sf, f := newSetupFake(t)
	gw := &gearFakeWorld{
		f:             f,
		sf:            sf,
		known:         true,
		backpack:      map[int32]bool{},
		equipped:      map[int]int32{},
		unconfirmed:   map[int32]bool{},
		eqUnconfirmed: map[int]bool{},
		slotGUID:      map[int]string{},
		slotOf:        map[int32]int{},
		bagC:          map[int32]int{},
		bagGUID:       map[int32]string{},
		eqGUID:        map[int]string{},
		bagRowGUID:    map[int32]string{},
		nextItemID:    9000,
		// The default fake answers the test kit's item commands for the
		// player exactly as the module does.
	}
	gw.t = t
	sf.tbFn = gw.botAnswer
	kits := gear.LoadKits()
	for _, roles := range kits {
		for _, levels := range roles {
			for _, items := range levels {
				for _, it := range items {
					gw.slotOf[int32(it.Entry)] = kitSlotIndex(it.Slot)
				}
			}
		}
	}
	target := ""
	f.statusFn = func() map[string]any {
		gw.mu.Lock()
		tg := target
		gw.mu.Unlock()
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Atank", "level": 40, "mono_ms": 1000, "target": tg}
	}
	f.hook = func(method string, params map[string]any) {
		switch method {
		case "target":
			gw.mu.Lock()
			target, _ = params["guid"].(string)
			gw.mu.Unlock()
		case "gm":
			text, _ := params["text"].(string)
			gw.mu.Lock()
			defer gw.mu.Unlock()
			switch {
			case strings.HasPrefix(text, ".learn "):
				var sp int
				if _, err := fmt.Sscanf(text, ".learn %d", &sp); err == nil {
					gw.learned = append(gw.learned, sp)
				}
			case strings.HasPrefix(text, ".additem "):
				var entry int32
				var count int
				if _, err := fmt.Sscanf(text, ".additem %d %d", &entry, &count); err == nil {
					gw.added = append(gw.added, entry)
					if !gw.dropAddItem {
						gw.backpack[entry] = true
					}
				}
			}
		case "inv":
			gw.mu.Lock()
			items := []map[string]any{}
			slot := 35
			for entry := range gw.backpack {
				guid := "0x4000000000000001"
				if g := gw.bagRowGUID[entry]; g != "" {
					guid = g
				}
				items = append(items, map[string]any{
					"guid": guid, "container": 255, "slot": slot,
					"entry": entry, "count": 1, "placed": true, "unconfirmed": gw.unconfirmed[entry],
				})
				slot++
			}
			for eqSlot, entry := range gw.equipped {
				items = append(items, map[string]any{
					"guid": gw.instanceGUID(eqSlot), "container": 255, "slot": eqSlot,
					"entry": entry, "count": 1, "placed": true, "unconfirmed": gw.eqUnconfirmed[eqSlot],
				})
			}
			for entry := range gw.unconfirmed {
				if !gw.backpack[entry] {
					inEq := false
					for _, e := range gw.equipped {
						if e == entry {
							inEq = true
						}
					}
					if !inEq {
						items = append(items, map[string]any{
							"guid": "0x4000000000000003", "container": 255, "slot": 255,
							"entry": entry, "count": 1, "placed": false, "unconfirmed": true,
						})
					}
				}
			}
			ans := map[string]any{
				"known": gw.known, "stale": gw.stale, "stale_reason": gw.staleReason, "items": items,
			}
			f.mu.Lock()
			f.script["inv"] = append(f.script["inv"], ans)
			f.mu.Unlock()
			gw.mu.Unlock()
		case "equipment":
			gw.mu.Lock()
			rows := []map[string]any{}
			for eqSlot, entry := range gw.equipped {
				guid := gw.instanceGUID(eqSlot)
				if over := gw.slotGUID[eqSlot]; over != "" {
					guid = over
				}
				rows = append(rows, map[string]any{
					"slot": eqSlot, "slot_name": slotNameForTest(eqSlot),
					"guid": guid, "item_entry": entry,
					"unconfirmed": gw.eqUnconfirmed[eqSlot],
				})
			}
			ans := map[string]any{"slots": rows, "equip_moves_confirmed": gw.equipMovesConfirmed}
			if len(gw.pending) > 0 {
				ans["pending"] = gw.pending
			}
			f.mu.Lock()
			f.script["equipment"] = append(f.script["equipment"], ans)
			f.mu.Unlock()
			gw.mu.Unlock()
		case "equip":
			entry := int32(numOrZero(params["item_entry"]))
			dst := -1
			if _, ok := params["dst"]; ok {
				dst = int(numOrZero(params["dst"]))
			}
			gw.mu.Lock()
			gw.equipCalls = append(gw.equipCalls, entry)
			if gw.equipErr != "" {
				f.mu.Lock()
				f.errCodes["equip"] = append(f.errCodes["equip"], -32003)
				f.errMsg["equip"] = gw.equipErr
				f.mu.Unlock()
				gw.mu.Unlock()
				return
			}
			delete(gw.backpack, entry)
			slot := dst
			if entry == 10758 { // X'caliboar two-hander: clears off-hand
				slot = 15
				delete(gw.equipped, 16)
				delete(gw.eqUnconfirmed, 16)
			} else if entry == 9404 {
				slot = 16
			} else if slot < 0 {
				for slot = 0; slot == 15 || slot == 16 || gw.equipped[slot] != 0; slot++ {
				}
			}
			gw.equipped[slot] = entry
			gw.nextInstance++
			guid := gw.instanceGUID(slot)
			ans := map[string]any{
				"bag": 255, "slot": slot, "guid": guid, "item_entry": entry, "placed": true, "unconfirmed": false,
			}
			if gw.unconfirmEq {
				// The server never confirms the move: the slot's row is the
				// client's guess and the slot is pending.
				gw.eqUnconfirmed[slot] = true
				gw.pending = append(gw.pending, slot)
				ans["slot"], ans["guid"], ans["placed"], ans["unconfirmed"] = 255, guid, false, true
			}
			f.mu.Lock()
			f.script["equip"] = append(f.script["equip"], ans)
			f.mu.Unlock()
			gw.mu.Unlock()
		}
	}
	return gw
}

// nextInstanceGUID mints one item instance in the module's own form (the
// GUID low part, decimal).
func (gw *gearFakeWorld) nextInstanceGUID() string {
	gw.nextItemID++
	return fmt.Sprintf("0x%016x", uint64(0x6000000000000000)+uint64(gw.nextItemID))
}

// botAnswer is a setupFake.tbFn: the test kit's `.tb equip`, `.tb removeitem`
// and `.tb unequip` on the trial player, as TB-COMMANDS.md writes them.
func (gw *gearFakeWorld) botAnswer(line string) []string {
	f := strings.Fields(line)
	if len(f) < 3 || f[0] != ".tb" {
		return fastTypedError(line)
	}
	gw.mu.Lock()
	defer gw.mu.Unlock()
	gw.tbLines = append(gw.tbLines, line)
	num := func(i int) (int, bool) {
		if i >= len(f) {
			return 0, false
		}
		n, err := strconv.Atoi(f[i])
		return n, err == nil
	}
	switch f[1] {
	case "itemscan":
		// `.tb itemscan` is bot-only: the trial player is refused, and the
		// setup never sends it (the gear path reads inv/equipment instead).
		return []string{"TortoiseBots: itemscan: " + f[2] + " is not a logged-in host bot"}
	case "removeitem":
		id, ok := num(3)
		if !ok {
			return []string{"TortoiseBots: usage: .tb removeitem <character> <item id> [count]"}
		}
		item := int32(id)
		take := gw.bagC[item]
		if n, has := num(4); has && n < take {
			take = n
		}
		gw.bagC[item] -= take
		if gw.bagC[item] <= 0 {
			delete(gw.bagC, item)
			delete(gw.bagGUID, item)
		}
		return []string{fmt.Sprintf("removeitem bot=%s item=%d removed=%d left=%d", f[2], item, take, gw.bagC[item])}
	case "equip":
		id, ok := num(3)
		if !ok {
			return []string{"equip-begin #T", "equip bot=" + f[2] + " item=0 result=refused why=bad-id #T", "equip-end bot=" + f[2] + " count=1 records=1 #T"}
		}
		item := int32(id)
		if gw.equipWhy != "" {
			why := gw.equipWhy
			return []string{"equip-begin #T", fmt.Sprintf("equip bot=%s item=%d result=refused why=%s #T", f[2], item, why), "equip-end bot=" + f[2] + " count=1 records=1 #T"}
		}
		slot, ok := gw.slotOf[item]
		if !ok {
			return []string{"equip-begin #T", fmt.Sprintf("equip bot=%s item=%d result=refused why=unknown-item #T", f[2], item), "equip-end bot=" + f[2] + " count=1 records=1 #T"}
		}
		// The module's swap: a piece in the slot goes to the bags, the new one
		// is worn. The bench removes the bag copy first, so none is left.
		if prev, held := gw.equipped[slot]; held && prev != item {
			gw.bagC[prev]++
			if _, has := gw.bagGUID[prev]; !has {
				gw.bagGUID[prev] = gw.nextInstanceGUID()
			}
		}
		delete(gw.bagC, item)
		delete(gw.bagGUID, item)
		gw.equipped[slot] = item
		guid := gw.nextInstanceGUID()
		gw.eqGUID[slot] = guid
		gw.slotGUID[slot] = guid
		delete(gw.backpack, item)
		delete(gw.bagRowGUID, item)
		return []string{"equip-begin #T", fmt.Sprintf("equip bot=%s item=%d name=Kit%%20%d result=equipped slot=%d why= #T", f[2], item, item, slot), "equip-end bot=" + f[2] + " count=1 records=1 #T"}
	case "unequip":
		at := -1
		for i, w := range f {
			if w == "guid" {
				at = i
				break
			}
		}
		if (at != 2 && at != 3) || at+1 >= len(f) || at+2 != len(f) {
			return []string{"TortoiseBots: usage: .tb unequip [<character>] guid <item guid>"}
		}
		want := f[at+1]
		counter := func(s string) string {
			c, err := tbcmd.ItemInstanceGUID(s)
			if err != nil {
				return ""
			}
			return c
		}
		for slot := range gw.equipped {
			guid := gw.slotGUID[slot]
			if guid == "" {
				guid = gw.instanceGUID(slot)
			}
			if counter(guid) != want {
				continue
			}
			item := gw.equipped[slot]
			delete(gw.equipped, slot)
			delete(gw.eqGUID, slot)
			delete(gw.slotGUID, slot)
			if !gw.noOffHandBag {
				gw.backpack[item] = true
				gw.bagRowGUID[item] = guid
				gw.bagC[item]++
			}
			return []string{fmt.Sprintf("unequip bot=%s guid=%s item=%d result=unequipped bag=255 slot=23", f[2], want, item)}
		}
		return []string{fmt.Sprintf("unequip bot=%s guid=%s result=refused why=no-such-item", f[2], want)}
	}
	return fastTypedError(line)
}

// wornAt is the item the gear fake wears in one equipment slot (0 = empty).
func (gw *gearFakeWorld) wornAt(slot int) int32 {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	return gw.equipped[slot]
}

// tbEquips lists the `.tb equip` lines the bench sent for the player.
func (gw *gearFakeWorld) tbEquips() []string {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	var out []string
	for _, l := range gw.tbLines {
		if strings.HasPrefix(l, ".tb equip ") {
			out = append(out, l)
		}
	}
	return out
}

func slotNameForTest(slot int) string {
	names := []string{
		"head", "neck", "shoulders", "body", "chest", "waist", "legs", "feet", "wrists", "hands",
		"finger1", "finger2", "trinket1", "trinket2", "back", "main_hand", "off_hand", "ranged", "tabard",
	}
	if slot >= 0 && slot < len(names) {
		return names[slot]
	}
	return fmt.Sprintf("slot_%d", slot)
}

func gearTestSetup(gw *gearFakeWorld) (*LiveSetup, *Repeat) {
	cl := NewClient(gw.f.rpc())
	var ticks int
	gw.sf.runner.now = func() time.Time {
		ticks++
		return time.Unix(0, 0).Add(time.Duration(ticks) * time.Second)
	}
	led := NewLedger("")
	rep := &Repeat{
		Client:  cl,
		Ledger:  led,
		Marks:   NewMarks(""),
		Guard:   NewGuard(cl, GuardOptions{Ledger: led, Marks: NewMarks(""), PlayerGUID: gTester}),
		TrialID: "tank-warrior-defensives",
	}
	s := &LiveSetup{
		Client:         cl,
		Ledger:         led,
		Player:         "Atank",
		Server:         "test2",
		EquipWait:      40 * time.Millisecond,
		EquipPoll:      5 * time.Millisecond,
		TBRunner:       gw.sf.runner,
		PlayerGearPath: filepath.Join(gw.t.TempDir(), "player-gear.json"),
	}
	return s, rep
}

func warriorTierTrial() map[string]any {
	return map[string]any{
		"player": map[string]any{
			"class":       "warrior",
			"level":       float64(40),
			"forced_role": "dps",
			"gear":        "tier",
		},
		"setup_checks": []any{"player_gear", "player_no_shield"},
	}
}

// Item (3) of #278: a class or level the Forever overlay has no blue kit for
// still skips cleanly with SKIPPED needs=bot_items before sending any
// additem/itemscan/equip. The overlay now covers every class the trials hire;
// this pins the rule for the next class a trial asks for.
func TestBotItemsMissingBlueKitsSkipWithReason(t *testing.T) {
	cases := []struct {
		class string
		level int
	}{
		{"hunter", 40},
		{"warlock", 40},
		{"shaman", 40},
		{"paladin", 30},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s-%d", tc.class, tc.level), func(t *testing.T) {
			s, _ := newSetupFake(t)
			var seen []string
			s.tbFn = func(line string) []string {
				seen = append(seen, line)
				return nil
			}
			prov := levelProv(s)
			row, _ := prov.ensureBotGear(context.Background(), BotSpec{Class: tc.class, Gear: "blue", Level: tc.level}, "Bbot")
			if row == nil || rowOK(row) {
				t.Fatalf("expected failed SKIPPED row for %+v, got %v", tc, row)
			}
			ev := rowEvidence(row)
			if skippedIn(ev) != "bot_items" {
				t.Fatalf("want SKIPPED needs=bot_items, got %q", ev)
			}
			if !strings.Contains(ev, fmt.Sprintf("no blue kit for %s level %d", tc.class, tc.level)) {
				t.Fatalf("unexpected skip reason: %q", ev)
			}
			for _, line := range seen {
				if strings.HasPrefix(line, ".tb additem") || strings.HasPrefix(line, ".tb itemscan") || strings.HasPrefix(line, ".tb equip") {
					t.Fatalf("unexpected provisioning command before kit check: %q", line)
				}
			}
		})
	}
}

// Every slot a gear kit names must resolve to a real equipment slot: a name
// kitSlotIndex does not know silently falls back to AutoEquip, which touches
// every worn item (the #278 entry-38 unconfirmed move).
func TestEveryKitSlotResolvesToAnEquipmentSlot(t *testing.T) {
	check := func(path string, doc []byte) {
		t.Helper()
		root, err := pyjson.Unmarshal(doc)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		classes, ok := pyjson.Object(root)
		if !ok {
			t.Fatalf("%s: not an object", path)
		}
		for class, gears := range classes {
			byGear, _ := pyjson.Object(gears)
			for gearName, levels := range byGear {
				byLevel, _ := pyjson.Object(levels)
				for level, list := range byLevel {
					items, _ := pyjson.List(list)
					for _, e := range items {
						item, _ := pyjson.Object(e)
						slot, _ := item["slot"].(string)
						if slot == "" {
							continue
						}
						if idx := kitSlotIndex(slot); idx < 0 {
							t.Fatalf("%s: %s/%s/%s names slot %q, which maps to no equipment slot", path, class, gearName, level, slot)
						}
					}
				}
			}
		}
	}
	check("data/gear_kits.json", data.Read("gear_kits.json"))
	if overlay := data.ReadOverlay("gear_kits.json"); len(overlay) > 0 {
		check("forever/gear_kits.json", overlay)
	}
}
