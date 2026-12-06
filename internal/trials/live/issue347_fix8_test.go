package live

// The 2026-12-03 bench smoke on ForeverCore 0.1.40 (PR #347) lost every trial to two setup/teardown paths:
//
//   - a bot left inside an instance by an earlier run cannot attach its engine (the module refuses the catch-up
//     teleport for a bot in an instance), so 7 of 8 trials read as `SKIPPED needs=bot_engine`; setup must bring the bot
//     out with the module's own teleport or report a clear setup failure, never a missing-engine SKIP.
//   - the item clear runs one itemscan and one removal per recorded copy: with one budget for the whole clear it
//     expired mid-way and every later call answered "cancelled: the call was aborted and the connection is closed",
//     leaving the bot's gear and copies behind. Every teardown call needs its own bound.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// parkedState is one `.tb state` answer for a bot parked in an instance or with its engine attached. The values are
// percent-encoded like the module's own records.
func parkedState(stuck, engine string) []string {
	return []string{
		"state-begin #T",
		"state bot=Bheal role=dps rolesrc=forced class=priest level=40 hp=1500 hpmax=1500 hppct=100 " +
			"power=mana pw=100 pwmax=100 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no " +
			"mv=follow stuck=" + stuck + " engine=" + engine + " pos=1.0,2.0,3.0 map=389 inst=1 dl=self dm=2.4 " +
			"ord=7:ok lastorder=stay co= nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 " +
			"eating=no drinking=no resting=no rest_why= #T",
		"state-end count=1 records=1 resting=0 ready=yes target= #T",
	}
}

// TestEngineOnBringsAParkedHireOutOfTheInstance pins the smoke: the engine state names the instance block, the
// module's own `.tb tele <bot> to <master>` moves the bot out, and the next state read proves engine=yes.
func TestEngineOnBringsAParkedHireOutOfTheInstance(t *testing.T) {
	s, _ := newSetupFake(t)
	prov := levelProv(s)
	prov.Player = "Atank"
	teleported := false
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb engine"):
			return []string{"TortoiseBots: engine on."}
		case strings.HasPrefix(line, ".tb tele Bheal to Atank"):
			teleported = true
			return []string{"tele-begin #T", "tele bot=Bheal to=Atank status=started #T",
				"tele-end target=Bheal count=1 records=1 bots=1 started=1 refused=0 #T"}
		case strings.HasPrefix(line, ".tb state"):
			if teleported {
				return parkedState("", "yes")
			}
			return parkedState("blocked:bot%20in%20an%20instance", "no")
		}
		return nil
	}
	ok, why := prov.engineOn(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("a bot parked in an instance must be brought out, got %q", why)
	}
	if !teleported {
		t.Fatal("engineOn judged the bot's engine without bringing it out of the instance")
	}
}

// TestEngineOnReportsAParkedHireAsASetupError pins the other half: when the teleport is refused the trial fails with
// the block named, never as a capability SKIP (the smoke hid the cause behind `needs=bot_engine`).
func TestEngineOnReportsAParkedHireAsASetupError(t *testing.T) {
	s, _ := newSetupFake(t)
	prov := levelProv(s)
	prov.Player = "Atank"
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb engine"):
			return []string{"TortoiseBots: engine on."}
		case strings.HasPrefix(line, ".tb tele Bheal to Atank"):
			return []string{"error code=in-combat cmd=tele msg=the%20bot%20is%20in%20combat #T"}
		case strings.HasPrefix(line, ".tb state"):
			return parkedState("blocked:bot%20in%20an%20instance", "no")
		}
		return nil
	}
	ok, why := prov.engineOn(context.Background(), "Bheal")
	if ok {
		t.Fatal("a failed escape reported the engine on")
	}
	if !strings.Contains(why, "parked in an instance") {
		t.Fatalf("the failure must name the instance block: %q", why)
	}
	if strings.Contains(why, "SKIPPED") {
		t.Fatalf("an instance park is a setup failure, not a missing-engine SKIP: %q", why)
	}
}

// TestEngineOnDoesNotTeleportForACommanderInAnInstance pins the block the bot must not "fix": the module's
// `commander in an instance` reason means the bot's master is inside, and teleporting the bot to it could put the bot
// into the dungeon. Setup reports the block and moves nobody.
func TestEngineOnDoesNotTeleportForACommanderInAnInstance(t *testing.T) {
	s, _ := newSetupFake(t)
	prov := levelProv(s)
	prov.Player = "Atank"
	teleported := false
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb engine"):
			return []string{"TortoiseBots: engine on."}
		case strings.HasPrefix(line, ".tb tele"):
			teleported = true
			return nil
		case strings.HasPrefix(line, ".tb state"):
			return parkedState("blocked:commander%20in%20an%20instance", "no")
		}
		return nil
	}
	ok, why := prov.engineOn(context.Background(), "Bheal")
	if ok {
		t.Fatal("a commander block reported the engine on")
	}
	if teleported {
		t.Fatal("the bot was teleported into the commander's instance")
	}
	if !strings.Contains(why, "commander in an instance") {
		t.Fatalf("the failure must name the block: %q", why)
	}
	if strings.Contains(why, "SKIPPED") {
		t.Fatalf("a commander block is a setup failure, not a SKIP: %q", why)
	}
}

// TestEngineOnStillSkipsAModuleWithoutTheEngine keeps the capability SKIP for the case it describes: no instance
// block, and the module has no engine at all.
func TestEngineOnStillSkipsAModuleWithoutTheEngine(t *testing.T) {
	s, _ := newSetupFake(t)
	prov := levelProv(s)
	s.tbFn = func(line string) []string {
		switch {
		case strings.HasPrefix(line, ".tb engine"):
			return []string{"TortoiseBots: engine on."}
		case strings.HasPrefix(line, ".tb state"):
			return parkedState("noengine", "no")
		}
		return nil
	}
	ok, why := prov.engineOn(context.Background(), "Bheal")
	if ok {
		t.Fatal("a module without the bot engine reported it on")
	}
	if !strings.Contains(why, "SKIPPED needs=bot_engine") {
		t.Fatalf("a missing bot engine is the SKIP this needs: %q", why)
	}
}

// abortWhenDone models the serve client: a call whose context is already done aborts before it sends anything, which
// is the answer the live clear got for every copy after its shared budget expired.
func abortWhenDone(base func(context.Context, string, int, int) (BotResult, error)) func(context.Context, string, int, int) (BotResult, error) {
	return func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		if err := ctx.Err(); err != nil {
			return BotResult{}, fmt.Errorf("cancelled: the call was aborted and the connection is closed")
		}
		return base(ctx, line, waitMS, maxLines)
	}
}

// TestClearGivenFinishesEveryCallOnItsOwnLiveContext pins the smoke's failed clear: the phase budget is already spent
// when the clear starts, and with a per-call context every itemscan and removal still goes out, so the give's copies
// are destroyed and counted.
func TestClearGivenFinishesEveryCallOnItsOwnLiveContext(t *testing.T) {
	prov, s, bags := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatalf("the give: %v", err)
	}
	base := s.runner.bot
	s.runner.bot = abortWhenDone(base)
	prov.Step = func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }
	dead, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	ev, ok := prov.ClearGiven(dead, "Bheal")
	if !ok {
		t.Fatalf("the clear must finish on a live per-call context: %s", ev)
	}
	if strings.Contains(ev, "cancelled") {
		t.Fatalf("a call ran on the spent phase budget: %s", ev)
	}
	bags.mu.Lock()
	left := bags.inv[1708]
	bags.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d unit(s) of the give stayed in the bags", left)
	}
}

// TestClearGivenKeepsTheJournalWhenTheSessionIsGone pins the failure half: when the session answers nothing even on
// its own fresh context, the clear reports it and the grant records stay on disk, so the next start can replay them.
func TestClearGivenKeepsTheJournalWhenTheSessionIsGone(t *testing.T) {
	prov, s, _ := bagProv(t)
	if _, err := prov.giveItem(context.Background(), "Bheal", "Sweet Nectar", 1708, 20); err != nil {
		t.Fatalf("the give: %v", err)
	}
	s.runner.bot = func(context.Context, string, int, int) (BotResult, error) {
		return BotResult{}, fmt.Errorf("cancelled: the call was aborted and the connection is closed")
	}
	prov.Step = func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok {
		t.Fatalf("a dead session cannot prove the clear: %s", ev)
	}
	if !strings.Contains(ev, "item 1708") {
		t.Fatalf("the failure must name the item it could not clear: %s", ev)
	}
	grants := readGrants(t, prov.GrantPath)
	if len(grants) == 0 {
		t.Fatal("the grant journal was dropped on a failed clear: the next start cannot replay it")
	}
}
