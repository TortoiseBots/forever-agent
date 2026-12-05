package live

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// blockingStatusRPC delegates to inner until statusCalls exceeds allowCalls,
// then blocks status calls until ctx is done (or until sleep+fail fires).
type blockingStatusRPC struct {
	inner       RPC
	allowCalls  int32
	statusCalls atomic.Int32
	delayErr    time.Duration
	errText     string
}

func (r *blockingStatusRPC) Call(ctx context.Context, method string, params, out any, timeout time.Duration) error {
	if method == "status" {
		n := r.statusCalls.Add(1)
		if n > r.allowCalls {
			if r.delayErr > 0 {
				timer := time.NewTimer(r.delayErr)
				defer timer.Stop()
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-timer.C:
					return errors.New(r.errText)
				}
			}
			<-ctx.Done()
			return ctx.Err()
		}
	}
	return r.inner.Call(ctx, method, params, out, timeout)
}

// TestPollLoopsBoundStatusReadsByDeadline verifies that waitPlayerAlive,
// waitOwnCombat, endOwnFight, and playerRevive bound each statusReadWithRetry
// by the loop's remaining deadline, never run a second try past the deadline,
// and return promptly when the status port blocks.
func TestPollLoopsBoundStatusReadsByDeadline(t *testing.T) {
	const (
		capWait = 50 * time.Millisecond
		maxTook = 150 * time.Millisecond
	)

	t.Run("waitPlayerAlive", func(t *testing.T) {
		_, f := newSetupFake(t)
		rpc := &blockingStatusRPC{inner: f.rpc()}
		s := &LiveSetup{CombatWait: capWait, CombatPoll: 100 * time.Millisecond}
		start := time.Now()
		why := s.waitPlayerAlive(context.Background(), NewClient(rpc))
		took := time.Since(start)
		if took > maxTook {
			t.Fatalf("waitPlayerAlive overran deadline %s: took %s", capWait, took)
		}
		if why != statusReadTimeoutReason {
			t.Fatalf("waitPlayerAlive = %q, want %q", why, statusReadTimeoutReason)
		}
		if got := rpc.statusCalls.Load(); got != 1 {
			t.Fatalf("expected 1 status call (no second try past deadline), got %d", got)
		}
	})

	t.Run("waitOwnCombat", func(t *testing.T) {
		_, f := newSetupFake(t)
		rpc := &blockingStatusRPC{inner: f.rpc()}
		cl := NewClient(rpc)
		g := NewGuard(cl, GuardOptions{PlayerGUID: gTester})
		s := &LiveSetup{CombatWait: capWait, CombatPoll: 100 * time.Millisecond}
		start := time.Now()
		why := s.waitOwnCombat(context.Background(), cl, g)
		took := time.Since(start)
		if took > maxTook {
			t.Fatalf("waitOwnCombat overran deadline %s: took %s", capWait, took)
		}
		if why != statusReadTimeoutReason {
			t.Fatalf("waitOwnCombat = %q, want %q", why, statusReadTimeoutReason)
		}
		if got := rpc.statusCalls.Load(); got != 1 {
			t.Fatalf("expected 1 status call (no second try past deadline), got %d", got)
		}
	})

	t.Run("endOwnFight", func(t *testing.T) {
		_, f := newSetupFake(t)
		rpc := &blockingStatusRPC{inner: f.rpc()}
		cl := NewClient(rpc)
		g := NewGuard(cl, GuardOptions{PlayerGUID: gTester})
		st := Status{GUID: gTester, Character: "Acmd", InCombat: true}
		start := time.Now()
		why := endOwnFight(context.Background(), cl, g, st, capWait, 100*time.Millisecond)
		took := time.Since(start)
		if took > maxTook {
			t.Fatalf("endOwnFight overran deadline %s: took %s", capWait, took)
		}
		if why != statusReadTimeoutReason {
			t.Fatalf("endOwnFight = %q, want %q", why, statusReadTimeoutReason)
		}
		if got := rpc.statusCalls.Load(); got != 1 {
			t.Fatalf("expected 1 status call (no second try past deadline), got %d", got)
		}
	})

	t.Run("playerRevive", func(t *testing.T) {
		_, f := newSetupFake(t)
		f.status = map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": 0, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": true, "in_combat": false}
		// Call 1: initial status read in playerRevive; Call 2: selectUnit inside
		// Guard.Send; Call 3+: poll loop inside playerRevive (must block and
		// return at capWait without a second try).
		rpc := &blockingStatusRPC{inner: f.rpc(), allowCalls: 2}
		cl := NewClient(rpc)
		g := NewGuard(cl, GuardOptions{PlayerGUID: gTester})
		revive := playerRevive(cl, g, NewLedger(""), "Acmd", capWait, 100*time.Millisecond)
		start := time.Now()
		err := revive(context.Background(), false)
		took := time.Since(start)
		if took > maxTook {
			t.Fatalf("playerRevive overran deadline %s: took %s", capWait, took)
		}
		if err == nil {
			t.Fatal("playerRevive must fail when status blocks")
		}
		if errors.Is(err, errPlayerDeadAtSetup) {
			t.Fatalf("blocked status must not be reported as %v: %v", errPlayerDeadAtSetup, err)
		}
		if err.Error() != statusReadTimeoutReason {
			t.Fatalf("err = %q, want %q", err.Error(), statusReadTimeoutReason)
		}
		// 1 initial read + 1 selectUnit read + 1 bounded poll read.
		if got := rpc.statusCalls.Load(); got != 3 {
			t.Fatalf("expected 3 status calls total (no second poll try past deadline), got %d", got)
		}
	})

	t.Run("no second try when first attempt finishes past deadline", func(t *testing.T) {
		_, f := newSetupFake(t)
		rpc := &blockingStatusRPC{
			inner:    f.rpc(),
			delayErr: 30 * time.Millisecond,
			errText:  "timed out after 10s",
		}
		cl := NewClient(rpc)
		deadline := time.Now().Add(20 * time.Millisecond)
		_, err, timedOut := statusReadWithRetryUntil(context.Background(), cl, deadline)
		if err == nil || !timedOut {
			t.Fatalf("expected timeout error, got err=%v timedOut=%v", err, timedOut)
		}
		if got := rpc.statusCalls.Load(); got != 1 {
			t.Fatalf("expected 1 status call (no second try past deadline), got %d", got)
		}
	})
}

// TestSetupReviveSendErrorAndNonDeadCauseKeepEvidence verifies that a `.revive`
// send error (or missing guard, or ctx cancel) keeps its own cause in the row
// evidence instead of collapsing to 'player dead at setup', while a status
// that still reads dead after the revive cap still reports 'player dead at setup'.
func TestSetupReviveSendErrorAndNonDeadCauseKeepEvidence(t *testing.T) {
	t.Run("ensurePlayerReady keeps .revive send error and missing guard", func(t *testing.T) {
		s, f := newSetupFake(t)
		f.status = map[string]any{"state": "in_world", "guid": gTester, "character": "Acmd", "level": 40,
			"mono_ms": 1000, "health": 0, "max_health": 2000, "power": 100, "max_power": 100,
			"dead": true, "in_combat": false}
		// The ensurePlayer* steps are LiveSetup methods; the fake supplies only the
		// client and status port, so the wait bounds are set on a LiveSetup here.
		ls := &LiveSetup{CombatWait: 20 * time.Millisecond, CombatPoll: time.Millisecond}

		// Nil guard.
		row := ls.ensurePlayerReady(context.Background(), &Repeat{Client: s.runner.client})
		if rowOK(row) {
			t.Fatalf("dead player with no guard must fail: %v", row)
		}
		if ev := rowEvidence(row); ev == playerDeadSetupReason || !strings.Contains(ev, "no GM guard") {
			t.Fatalf("row evidence must name missing guard, got %q", ev)
		}
		if why := ls.ensurePlayerAlive(context.Background(), &Repeat{Client: s.runner.client}); why == playerDeadSetupReason || !strings.Contains(why, "no GM guard") {
			t.Fatalf("ensurePlayerAlive must name missing guard, got %q", why)
		}

		// `.revive` RPC error.
		f.mu.Lock()
		f.errCodes["gm"] = []int{-32000, -32000}
		f.errMsg["gm"] = "revive blocked by guard"
		f.mu.Unlock()
		rep := &Repeat{Client: s.runner.client, Guard: NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester})}
		row = ls.ensurePlayerReady(context.Background(), rep)
		if rowOK(row) {
			t.Fatalf("dead player with failed .revive must fail: %v", row)
		}
		if ev := rowEvidence(row); ev == playerDeadSetupReason || !strings.Contains(ev, "revive blocked by guard") {
			t.Fatalf("row evidence must keep .revive send error, got %q", ev)
		}
		if why := ls.ensurePlayerAlive(context.Background(), rep); why == playerDeadSetupReason || !strings.Contains(why, "revive blocked by guard") {
			t.Fatalf("ensurePlayerAlive must keep .revive send error, got %q", why)
		}
	})

	t.Run("equip keeps Revive guard refusal in row evidence", func(t *testing.T) {
		gw := newPlayerGearWorld(t)
		s, rep := gearSetup(gw)
		s.CombatWait = 30 * time.Millisecond
		s.CombatPoll = time.Millisecond
		gw.wearOwnGear(0)
		gw.wear(15, 1111)
		// Stale status says alive, serve refuses equip with player_dead, and
		// forced `.revive` is refused by the guard/server.
		gw.f.statusFn = func() map[string]any {
			gw.mu.Lock()
			target := gw.target
			gw.mu.Unlock()
			return map[string]any{"state": "in_world", "guid": gTester, "character": "Atank", "level": 40,
				"mono_ms": 1000, "target": target, "dead": false}
		}
		innerHook := gw.f.hook
		gw.f.hook = func(method string, params map[string]any) {
			if method == "equip" {
				gw.f.mu.Lock()
				gw.f.errCodes["equip"] = append(gw.f.errCodes["equip"], -32003)
				gw.f.errMsg["equip"] = "equip 10758 slot 15 refused player_dead"
				gw.f.mu.Unlock()
				return
			}
			innerHook(method, params)
		}
		gw.f.mu.Lock()
		gw.f.errCodes["gm"] = []int{-32000, -32000}
		gw.f.errMsg["gm"] = "revive refused by server"
		gw.f.mu.Unlock()

		trial := kitTrial("warrior", "dps", 40, "player_gear")
		rows := s.playerGearRows(context.Background(), rep, trial, map[string]bool{"player_gear": true})
		if len(rows) != 1 || rowOK(rows[0]) {
			t.Fatalf("failed revive must fail player_gear: %v", rows)
		}
		if ev := rowEvidence(rows[0]); ev == playerDeadSetupReason || !strings.Contains(ev, "revive refused by server") {
			t.Fatalf("player_gear row evidence must keep .revive cause, got %q", ev)
		}
	})

	t.Run("unequip keeps Revive error cause in row evidence", func(t *testing.T) {
		gw := newPlayerGearWorld(t)
		s, rep := gearSetup(gw)
		s.CombatWait = 30 * time.Millisecond
		s.CombatPoll = time.Millisecond
		gw.wearOwnGear(0)
		gw.wear(16, 2222)
		// Stale status says alive, module refuses unequip with player_dead, and
		// forced `.revive` fails via RPC error. Every revive is refused and a
		// refused revive does not raise the character, so the cause stays the
		// RPC error (the row's retry cannot find it alive by accident).
		gw.f.statusFn = func() map[string]any {
			gw.mu.Lock()
			target := gw.target
			gw.mu.Unlock()
			return map[string]any{"state": "in_world", "guid": gTester, "character": "Atank", "level": 40,
				"mono_ms": 1000, "target": target, "dead": false}
		}
		gw.mu.Lock()
		gw.dead = true
		gw.reviveFails = true
		gw.mu.Unlock()
		gw.f.mu.Lock()
		gw.f.errMsg["gm"] = "revive refused on shield unequip"
		gw.f.mu.Unlock()
		innerHook := gw.f.hook
		gw.f.hook = func(method string, params map[string]any) {
			if method == "gm" {
				gw.f.mu.Lock()
				gw.f.errCodes["gm"] = append(gw.f.errCodes["gm"], -32000)
				gw.f.mu.Unlock()
			}
			innerHook(method, params)
		}

		trial := kitTrial("warrior", "dps", 40, "player_no_shield")
		rows := s.playerGearRows(context.Background(), rep, trial, map[string]bool{"player_no_shield": true})
		if len(rows) != 1 || rowOK(rows[0]) {
			t.Fatalf("failed revive must fail player_no_shield: %v", rows)
		}
		if ev := rowEvidence(rows[0]); ev == playerDeadSetupReason || !strings.Contains(ev, "revive refused on shield unequip") {
			t.Fatalf("player_no_shield row evidence must keep .revive cause, got %q", ev)
		}
	})

	t.Run("equip/unequip Revive ctx cancel is not errPlayerDeadAtSetup", func(t *testing.T) {
		gw := newPlayerGearWorld(t)
		s, rep := gearSetup(gw)
		gw.wearOwnGear(0)
		gw.wear(16, 2222)
		io := s.playerGearIOOf(rep, "Atank")
		io.Revive = func(context.Context, bool) error {
			return context.Canceled
		}
		_, _, err := io.equip(context.Background(), playerGearPiece{Slot: 15, Entry: 10758, GUID: "100"}, nil)
		if err == nil || errors.Is(err, errPlayerDeadAtSetup) || !errors.Is(err, context.Canceled) {
			t.Fatalf("equip must preserve Revive error without wrapping errPlayerDeadAtSetup, got %v", err)
		}
		_, _, _, uerr := io.unequip(context.Background(), playerGearPiece{Slot: 16, Entry: 2222, GUID: gw.wornGUID(16)})
		if uerr == nil || errors.Is(uerr, errPlayerDeadAtSetup) || !errors.Is(uerr, context.Canceled) {
			t.Fatalf("unequip must preserve Revive error without wrapping errPlayerDeadAtSetup, got %v", uerr)
		}
	})

	t.Run("playerRevive still dead past cap returns errPlayerDeadAtSetup", func(t *testing.T) {
		gw := newPlayerGearWorld(t)
		s, rep := gearSetup(gw)
		s.CombatWait = 20 * time.Millisecond
		s.CombatPoll = time.Millisecond
		gw.mu.Lock()
		gw.dead = true
		gw.reviveFails = true
		gw.mu.Unlock()
		io := s.playerGearIOOf(rep, "Atank")
		err := io.Revive(context.Background(), false)
		if !errors.Is(err, errPlayerDeadAtSetup) {
			t.Fatalf("status still reading dead after cap must return errPlayerDeadAtSetup, got %v", err)
		}
	})
}

// TestRestoreKitWearFailsWornProofOnEmptyGUID verifies that a kit grant with an
// empty GUID is not silently skipped by the worn-list proof in restoreKitWear.
func TestRestoreKitWearFailsWornProofOnEmptyGUID(t *testing.T) {
	prov, _, bags := bagProv(t)
	prov.OnBench = func(string) bool { return true }
	prov.Baseline = NewRunBaseline()

	const ownItem = uint32(6098)
	const kitItem = uint32(19507)
	slot := kitSlotIndex("shoulder")
	bags.mu.Lock()
	own := bags.newItemLocked(ownItem, 255, slot, 1, true)
	bags.worn[slot] = ownItem
	bags.inv[ownItem]++
	bags.itemSlot[ownItem] = slot
	bags.mu.Unlock()

	writeGrants(t, prov.GrantPath, []ItemGrant{{
		Server:     "test2",
		Character:  "Bnpri",
		Item:       kitItem,
		GUID:       "",
		Units:      1,
		Baseline:   0,
		GearBefore: map[string]string{"1": own.guid},
	}})

	ok, notes := prov.restoreKitWear(context.Background(), "Bnpri")
	if ok {
		t.Fatalf("restoreKitWear must fail the worn proof when a kit grant has an empty GUID, got ok=true notes=%v", notes)
	}
	joined := strings.Join(notes, "; ")
	if !strings.Contains(joined, "no recorded instance") {
		t.Fatalf("expected empty-GUID proof failure note, got %q", joined)
	}
}
