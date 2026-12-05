package live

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
)

// statusTimeoutRPC wraps an RPC and fails the first failCount `status` calls
// with the exact timeout message slotClient returns.
type statusTimeoutRPC struct {
	inner     RPC
	failCount int32
	calls     atomic.Int32
}

func (r *statusTimeoutRPC) Call(ctx context.Context, method string, params, out any, timeout time.Duration) error {
	if method == "status" {
		n := r.calls.Add(1)
		if r.failCount < 0 || n <= r.failCount {
			return errors.New("timed out after 10s: the call was aborted and the connection is closed")
		}
	}
	return r.inner.Call(ctx, method, params, out, timeout)
}

// TestSetupStatusTimeoutRetriesThenSucceeds verifies that a transient status
// timeout at setup is retried (2 tries, fresh call) and succeeds on try 2.
func TestSetupStatusTimeoutRetriesThenSucceeds(t *testing.T) {
	s, f := newSetupFake(t)
	f.statusFn = func() map[string]any {
		return map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": 2000, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": false, "in_combat": false}
	}
	f.ownUnit = map[string]any{"guid": gTester, "name": "Acmd", "level": 40, "health": 2000,
		"max_health": 2000, "power": 100, "max_power": 100, "in_combat": false, "auras": []any{}}

	wrapped := &statusTimeoutRPC{inner: f.rpc(), failCount: 1}
	setup, rep := preflightSetup(t, s)
	setup.Client = NewClient(wrapped)
	rep.Client = setup.Client

	doc, err := setup.Run(context.Background(), rep)
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	// This fixture provisions no hire, so the setup as a whole cannot pass;
	// the retry is proved where it happens: the player_state row is ok, the
	// timeout never becomes the setup's reason, and the status was read twice.
	row := checkRow(doc, "player_state")
	if row == nil || !rowOK(row) {
		t.Fatalf("the timed-out status read must be retried and prove the player: %v", doc["checks"])
	}
	if reason := strOf(doc["invalid_reason"]); strings.Contains(reason, statusReadTimeoutReason) {
		t.Fatalf("the retried status read must not leave a timeout reason: %q", reason)
	}
	if got := wrapped.calls.Load(); got < 2 {
		t.Fatalf("expected status retry (at least 2 tries), got %d", got)
	}
}

// TestSetupStatusTimeoutRetriesThenInvalidAcceptedReasonAndTeardownRuns
// verifies that two consecutive status timeouts at setup mark the repeat
// INVALID with 'status read timed out' (not a raw connection error), and that
// the row's teardown still runs.
func TestSetupStatusTimeoutRetriesThenInvalidAcceptedReasonAndTeardownRuns(t *testing.T) {
	s, f := newSetupFake(t)
	s.scriptTB(".tb role clear", "role-begin #T",
		"role bot=Acmd role= seq=8 status=queued #T",
		"role-end role= target=Acmd count=1 records=1 queued=1 #T")
	wrapped := &statusTimeoutRPC{inner: f.rpc(), failCount: -1}
	cl := NewClient(wrapped)

	out := t.TempDir()
	const trialID = "r8-status-timeout"
	if err := writeTrialFile(out, sweepTrialDoc(trialID, ">= 0")); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{
		Out:    out,
		Server: "test2",
		Client: cl,
		Ledger: NewLedger(filepath.Join(out, "ledger.jsonl")),
		Setup: &LiveSetup{
			Client:      cl,
			Player:      "Acmd",
			TBRunner:    s.runner,
			Timeout:     time.Second,
			Server:      "test2",
			GrantPath:   filepath.Join(t.TempDir(), "grants.json"),
			SessionPath: filepath.Join(t.TempDir(), "bench-sessions.json"),
		},
		tbRunner:        s.runner,
		TeardownPoll:    time.Millisecond,
		TeardownTimeout: time.Second,
	}
	doc, err := runner.RunTrial(context.Background(), trialFilePath(out, trialID), 1)
	if err != nil {
		t.Fatalf("RunTrial must record INVALID setup without aborting: %v", err)
	}
	// The scored trial file carries no trial verdict (only a teardown gear
	// failure stamps one); a setup-invalid repeat is INVALID through RUN.json,
	// which is what the sweep and the card read.
	if verdict, why := TrialResult(out, trialID); verdict != "INVALID" {
		t.Fatalf("verdict = %q (%s), want INVALID (%v)", verdict, why, doc)
	}
	setupBytes, rerr := os.ReadFile(filepath.Join(out, trialID, "rep1", "setup.json"))
	if rerr != nil {
		t.Fatalf("read setup.json: %v", rerr)
	}
	var setupDoc map[string]any
	if jerr := json.Unmarshal(setupBytes, &setupDoc); jerr != nil {
		t.Fatalf("unmarshal setup.json: %v", jerr)
	}
	reason := strOf(setupDoc["invalid_reason"])
	if reason != "status read timed out" {
		t.Fatalf("invalid_reason = %q, want %q", reason, "status read timed out")
	}
	if strings.Contains(reason, "connection is closed") {
		t.Fatalf("invalid_reason must not leak raw connection error: %q", reason)
	}
	if got := wrapped.calls.Load(); got < 2 {
		t.Fatalf("expected at least 2 status tries, got %d", got)
	}
	// Teardown ran: the trial teardown always settles the player's own gear
	// record, and that row is its proof. Nothing was provisioned here, so
	// there is no hire to clear and no `.tb` line to send for one.
	led := NewLedger(filepath.Join(out, "ledger.jsonl"))
	if rows := led.OfKind("player_gear_restored"); len(rows) == 0 {
		t.Fatalf("expected the teardown to run after setup failure (ledger rows: %v)", led.Rows())
	}
}

// TestTeardownRefusedRemoveRetriesOutOfCombatAndAliveThenProvenAfterReread
// verifies that when a hired bot's item remove (e.g. 19507) is refused once,
// teardown waits until the bot is out of combat/alive, retries the remove, and
// marks teardown proven only after re-reading the worn list.
func TestTeardownRefusedRemoveRetriesOutOfCombatAndAliveThenProvenAfterReread(t *testing.T) {
	prov, s, bags := bagProv(t)
	prov.OnBench = func(string) bool { return true }
	prov.Baseline = NewRunBaseline()
	prov.CombatWait, prov.CombatPoll = 50*time.Millisecond, time.Millisecond
	prov.ReviveWait, prov.RevivePoll = 50*time.Millisecond, time.Millisecond
	s.runner.now = jumpClock(time.Second)

	const kitItem, ownItem = uint32(19507), uint32(6098)
	slot := kitSlotIndex("shoulder")
	kit, own := stageKitWorn(bags, kitItem, ownItem, slot)
	writeGrants(t, prov.GrantPath, []ItemGrant{{
		Server: "test2", Character: "Bnpri", Item: kitItem, GUID: kit.guid, Units: 1, Baseline: 0,
		Worn: true, EquipSlot: slot + 1, Displaced: own.guid,
	}})
	prov.runBaseline().MarkGiven("Bnpri", kitItem)

	var mu sync.Mutex
	inCombat, dead := true, true
	removeCalls, gearCalls := 0, 0
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == ".tb" {
			switch fields[1] {
			case "state":
				mu.Lock()
				life := "non-combat"
				if dead {
					life = "dead"
				} else if inCombat {
					life = "combat"
					inCombat = false
				}
				mu.Unlock()
				return benchStateAnswer(fields[2], life, 1500, 1500)
			case "revive":
				mu.Lock()
				dead = false
				mu.Unlock()
				return []string{"revive-begin #T",
					"revive bot=" + fields[2] + " tag=PRACTICE status=revived practice=yes #T",
					"revive-end count=1 records=1 tag=PRACTICE target=" + fields[2] + " bots=1 revived=1 refused=0 #T"}
			case "removeitem":
				mu.Lock()
				removeCalls++
				n := removeCalls
				mu.Unlock()
				if n == 1 {
					return []string{"TortoiseBots: " + fields[2] + ": the removal was refused."}
				}
			case "gear":
				mu.Lock()
				gearCalls++
				mu.Unlock()
			}
		}
		return inner(line)
	}

	ev, ok := prov.ClearGiven(context.Background(), "Bnpri")
	if !ok {
		t.Fatalf("teardown must succeed after waiting out of combat/alive and retrying remove: %s", ev)
	}
	if removeCalls != 2 {
		t.Fatalf("expected 2 removeitem calls (initial refusal + retry), got %d", removeCalls)
	}
	if gearCalls < 2 {
		t.Fatalf("expected worn list re-read after restore, got %d gear calls", gearCalls)
	}
	if got := bags.wornAt(slot); got != ownItem {
		t.Fatalf("slot %d must wear own item %d, got %d", slot, ownItem, got)
	}
}

// TestTeardownRefusedRemoveRetrySucceedsButWornRereadFailsNotProven verifies
// that even if the retried remove succeeds, teardown is NOT marked proven if
// the final worn list re-read fails.
func TestTeardownRefusedRemoveRetrySucceedsButWornRereadFailsNotProven(t *testing.T) {
	prov, s, bags := bagProv(t)
	prov.OnBench = func(string) bool { return true }
	prov.Baseline = NewRunBaseline()
	prov.CombatWait, prov.CombatPoll = 20*time.Millisecond, time.Millisecond
	s.runner.now = jumpClock(time.Second)

	const kitItem, ownItem = uint32(19507), uint32(6098)
	slot := kitSlotIndex("shoulder")
	kit, own := stageKitWorn(bags, kitItem, ownItem, slot)
	writeGrants(t, prov.GrantPath, []ItemGrant{{
		Server: "test2", Character: "Bnpri", Item: kitItem, GUID: kit.guid, Units: 1, Baseline: 0,
		Worn: true, EquipSlot: slot + 1, Displaced: own.guid,
	}})
	prov.runBaseline().MarkGiven("Bnpri", kitItem)

	var mu sync.Mutex
	removeCalls, gearAfterEquip := 0, 0
	equipDone := false
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == ".tb" {
			switch fields[1] {
			case "state":
				return benchStateAnswer(fields[2], "non-combat", 1500, 1500)
			case "removeitem":
				mu.Lock()
				removeCalls++
				n := removeCalls
				mu.Unlock()
				if n == 1 {
					return []string{"TortoiseBots: " + fields[2] + ": the removal was refused."}
				}
			case "equip":
				res := inner(line)
				mu.Lock()
				equipDone = true
				mu.Unlock()
				return res
			case "gear":
				mu.Lock()
				if equipDone {
					gearAfterEquip++
				}
				shouldFail := equipDone && gearAfterEquip >= 2
				mu.Unlock()
				if shouldFail {
					return []string{"TortoiseBots: Bnpri: gear read failed."}
				}
			}
		}
		return inner(line)
	}

	ev, ok := prov.ClearGiven(context.Background(), "Bnpri")
	if ok {
		t.Fatalf("teardown must NOT be proven when worn list re-read fails: %s", ev)
	}
}

// TestTeardownRefusedRemoveFallsBackToSwapRestoresGearNotProven verifies that
// when item 19507 remove stays refused after retry, teardown falls back to
// unequip/swap so the hire's own gear IS restored (0 diff lines in
// restoreTrialGear), while never marking teardown proven on a refused remove.
func TestTeardownRefusedRemoveFallsBackToSwapRestoresGearNotProven(t *testing.T) {
	prov, s, bags := bagProv(t)
	prov.OnBench = func(string) bool { return true }
	prov.Baseline = NewRunBaseline()
	prov.CombatWait, prov.CombatPoll = 20*time.Millisecond, time.Millisecond
	s.runner.now = jumpClock(time.Second)

	const kitItem1, ownItem1 = uint32(19507), uint32(6098)
	const kitItem2, ownItem2 = uint32(7720), uint32(6099)
	slot1 := kitSlotIndex("shoulder")
	slot2 := kitSlotIndex("head")
	kit1, own1 := stageKitWorn(bags, kitItem1, ownItem1, slot1)
	kit2, own2 := stageKitWorn(bags, kitItem2, ownItem2, slot2)
	writeGrants(t, prov.GrantPath, []ItemGrant{
		{Server: "test2", Character: "Bnpri", Item: kitItem1, GUID: kit1.guid, Units: 1, Baseline: 0,
			Worn: true, EquipSlot: slot1 + 1, Displaced: own1.guid, Seq: 1},
		{Server: "test2", Character: "Bnpri", Item: kitItem2, GUID: kit2.guid, Units: 1, Baseline: 0,
			Worn: true, EquipSlot: slot2 + 1, Displaced: own2.guid, Seq: 2},
	})
	prov.runBaseline().MarkGiven("Bnpri", kitItem1)
	prov.runBaseline().MarkGiven("Bnpri", kitItem2)

	var mu sync.Mutex
	unequipRefused := false
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == ".tb" {
			switch fields[1] {
			case "state":
				return benchStateAnswer(fields[2], "non-combat", 1500, 1500)
			case "removeitem":
				if len(fields) >= 5 && fields[3] == "guid" && fields[4] == kit1.guid {
					return []string{"TortoiseBots: " + fields[2] + ": the removal was refused."}
				}
			case "unequip":
				if len(fields) >= 5 && fields[3] == "guid" && fields[4] == kit1.guid {
					mu.Lock()
					unequipRefused = true
					mu.Unlock()
					return []string{"unequip bot=" + fields[2] + " guid=" + kit1.guid + " result=refused why=cannot-unequip"}
				}
			}
		}
		return inner(line)
	}

	ev, ok := prov.ClearGiven(context.Background(), "Bnpri")
	if ok {
		t.Fatalf("teardown must NEVER be marked proven when a remove stayed refused: %s", ev)
	}
	if !unequipRefused {
		t.Fatal("expected unequip fallback to be attempted before swap")
	}
	// Swap fallback equipped ownItem1 and restored ownItem2 too!
	if got := bags.wornAt(slot1); got != ownItem1 {
		t.Fatalf("slot %d must be restored to ownItem1 %d via swap path, got %d (%s)", slot1, ownItem1, got, ev)
	}
	if got := bags.wornAt(slot2); got != ownItem2 {
		t.Fatalf("slot %d must also be restored to ownItem2 %d, got %d (%s)", slot2, ownItem2, got, ev)
	}
}

// TestTeardownSwapFallbackDoesNotDisplaceUnrelatedItemAfterUnequipTimeout
// verifies that if unequip times out after moving the kit copy and the bot's
// poll fills the slot with an unrelated piece, the fallback re-reads worn gear
// and refuses to swap out the unrelated occupant.
func TestTeardownSwapFallbackDoesNotDisplaceUnrelatedItemAfterUnequipTimeout(t *testing.T) {
	prov, s, bags := bagProv(t)
	prov.OnBench = func(string) bool { return true }
	prov.Baseline = NewRunBaseline()
	prov.CombatWait, prov.CombatPoll = 20*time.Millisecond, time.Millisecond
	s.runner.now = jumpClock(time.Second)

	const kitItem, ownItem, unrelatedItem = uint32(19507), uint32(6098), uint32(7720)
	slot := kitSlotIndex("shoulder")
	kit, own := stageKitWorn(bags, kitItem, ownItem, slot)
	bags.mu.Lock()
	unrelated := bags.newItemLocked(unrelatedItem, 255, bags.freeBagSlotLocked(), 1, false)
	bags.inv[unrelatedItem]++
	bags.itemSlot[unrelatedItem] = slot
	bags.mu.Unlock()
	writeGrants(t, prov.GrantPath, []ItemGrant{{
		Server: "test2", Character: "Bnpri", Item: kitItem, GUID: kit.guid, Units: 1, Baseline: 0,
		Worn: true, EquipSlot: slot + 1, Displaced: own.guid,
	}})
	prov.runBaseline().MarkGiven("Bnpri", kitItem)

	equipOwnSent := false
	inner := s.tbFn
	s.tbFn = func(line string) []string {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == ".tb" {
			switch fields[1] {
			case "state":
				return benchStateAnswer(fields[2], "non-combat", 1500, 1500)
			case "removeitem":
				if len(fields) >= 5 && fields[3] == "guid" && fields[4] == kit.guid {
					return []string{"TortoiseBots: " + fields[2] + ": the removal was refused."}
				}
			case "unequip":
				if len(fields) >= 5 && fields[3] == "guid" && fields[4] == kit.guid {
					// Simulate unequip landing server-side while its reply is lost,
					// and the poll wearing the unrelated piece into that slot.
					bags.mu.Lock()
					_ = bags.wearBagCopyLocked(unrelated.guid)
					bags.mu.Unlock()
					return nil
				}
			case "equip":
				if len(fields) >= 5 && fields[3] == "guid" && fields[4] == own.guid {
					equipOwnSent = true
				}
			}
		}
		return inner(line)
	}

	ev, ok := prov.ClearGiven(context.Background(), "Bnpri")
	if ok {
		t.Fatalf("teardown must NOT be marked proven: %s", ev)
	}
	if equipOwnSent {
		t.Fatalf("must not equip own piece over an unrelated replacement in the slot (%s)", ev)
	}
	if got := bags.wornAt(slot); got != unrelatedItem {
		t.Fatalf("unrelated item %d must not be displaced without a record, slot holds %d", unrelatedItem, got)
	}
}

// TestSetupDeadPlayerBeforeEquipRevivesAndEquips verifies both dead-player
// setup guards: (1) when status reports dead before playerGearRows, setup
// revives and waits until alive before equipping; (2) when status is stale and
// the serve refuses `equip 10758 slot 15 refused player_dead`, setup forces a
// revive, waits until alive & out of combat, and retries the equip.
func TestSetupDeadPlayerBeforeEquipRevivesAndEquips(t *testing.T) {
	t.Run("status dead before gear rows", func(t *testing.T) {
		gw := newPlayerGearWorld(t)
		s, rep := gearSetup(gw)
		s.CombatWait = 100 * time.Millisecond
		s.CombatPoll = time.Millisecond
		gw.wearOwnGear(0)
		gw.wear(15, 1111)
		gw.mu.Lock()
		gw.dead = true
		gw.mu.Unlock()

		trial := kitTrial("warrior", "dps", 40, "player_gear")
		rows := s.playerGearRows(context.Background(), rep, trial, map[string]bool{"player_gear": true})
		if len(rows) != 1 || !rowOK(rows[0]) {
			t.Fatalf("dead player before gear rows must be revived and equipped: %v", rows)
		}
		if !gwHasGM(gw, ".revive") {
			t.Fatalf("expected .revive to be sent before equipping, gm lines: %v", gw.gmLines)
		}
	})

	t.Run("stale status and equip player_dead refusal", func(t *testing.T) {
		gw := newPlayerGearWorld(t)
		s, rep := gearSetup(gw)
		s.CombatWait = 100 * time.Millisecond
		s.CombatPoll = time.Millisecond
		gw.wearOwnGear(0)
		gw.wear(15, 1111)

		gw.f.statusFn = func() map[string]any {
			gw.mu.Lock()
			target := gw.target
			gw.mu.Unlock()
			return map[string]any{"state": "in_world", "guid": gTester, "character": "Atank", "level": 40, "mono_ms": 1000, "target": target, "dead": false}
		}
		innerHook := gw.f.hook
		gw.f.hook = func(method string, params map[string]any) {
			if method == "equip" {
				gw.mu.Lock()
				isDead := gw.dead
				gw.mu.Unlock()
				if isDead {
					gw.f.mu.Lock()
					gw.f.errCodes["equip"] = append(gw.f.errCodes["equip"], -32003)
					gw.f.errMsg["equip"] = "equip 10758 slot 15 refused player_dead"
					gw.f.mu.Unlock()
					return
				}
			}
			innerHook(method, params)
		}
		gw.mu.Lock()
		gw.dead = true
		gw.mu.Unlock()

		trial := kitTrial("warrior", "dps", 40, "player_gear")
		rows := s.playerGearRows(context.Background(), rep, trial, map[string]bool{"player_gear": true})
		if len(rows) != 1 || !rowOK(rows[0]) {
			t.Fatalf("player_dead equip refusal must force revive and succeed on retry: %v", rows)
		}
		if !gwHasGM(gw, ".revive") {
			t.Fatalf("expected .revive after player_dead refusal, gm lines: %v", gw.gmLines)
		}
	})
}

// TestSetupDeadPlayerPersistsPastCapInvalidReason verifies that when a player
// stays dead past the revive cap, setup ends INVALID with 'player dead at setup'.
func TestSetupDeadPlayerPersistsPastCapInvalidReason(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	s.CombatWait = 30 * time.Millisecond
	s.CombatPoll = time.Millisecond
	gw.wearOwnGear(0)
	gw.mu.Lock()
	gw.dead = true
	gw.reviveFails = true
	gw.mu.Unlock()

	trial := kitTrial("warrior", "dps", 40, "player_gear")
	rows := s.playerGearRows(context.Background(), rep, trial, map[string]bool{"player_gear": true})
	if len(rows) != 1 || rowOK(rows[0]) {
		t.Fatalf("persistent dead player must fail player_gear: %v", rows)
	}
	if ev := rowEvidence(rows[0]); ev != "player dead at setup" {
		t.Fatalf("invalid_reason = %q, want %q", ev, "player dead at setup")
	}
}
