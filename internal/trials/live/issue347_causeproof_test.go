package live

// issue347_causeproof_test.go: PR #347 final review. A fight cause must be a
// world creature the bench can prove it fights now: its own current target is
// a bench character, it is in combat, no owner or charmer names it, and the
// read right before the kill succeeds and still shows the same. A bench
// selection is never evidence, and a read that fails (a timeout included)
// sends no kill.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// causeOver runs the whole cause pass over rows, with bench as the guard's
// bench, and returns the pass and the fake.
func causeOver(t *testing.T, bench []string, rows []map[string]any) (fightCauseResult, *fakeServe, *Guard) {
	t.Helper()
	fastCauses(t)
	f := newFakeServe(t)
	f.unitsFn = func() []map[string]any { return rows }
	cl := NewClient(f.rpc())
	g := NewGuard(cl, GuardOptions{PlayerGUID: gTester})
	for _, b := range bench {
		g.AddBench(b)
	}
	return removeFightCauses(context.Background(), cl, g), f, g
}

// A hire that merely has a mob selected while the mob fights a real player is
// not a cause: the selection alone proves nothing, so nothing is killed.
func TestASelectionAloneIsNotAFightCause(t *testing.T) {
	rows := []map[string]any{
		{"guid": gTester, "name": "Atank", "type": "player", "distance": 1.0, "in_combat": false},
		{"guid": gHire, "name": causeBenchOf, "type": "player", "distance": 5.0, "in_combat": true,
			"target": causeMob},
		{"guid": causeMob, "name": "Shadowmaw Panther", "type": "creature", "entry": 684, "distance": 12.0,
			"in_combat": true, "target": "0x0000000000000099"},
	}
	res, f, _ := causeOver(t, []string{gHire}, rows)
	if len(res.Killed) != 0 || len(res.Remaining) != 0 {
		t.Fatalf("a selected creature fighting someone else is never a cause: %+v", res)
	}
	if n := f.callCount("gm_kill"); n != 0 {
		t.Fatalf("no kill may be sent for a selection alone, saw %d", n)
	}
}

// A pet, guardian or charmed unit carries an owner: it is its owner's fight,
// never a world creature the bench may kill.
func TestAnOwnedUnitIsNotAFightCause(t *testing.T) {
	for _, kind := range []string{"summoned_by", "created_by", "charmed_by"} {
		t.Run(kind, func(t *testing.T) {
			rows := []map[string]any{
				{"guid": gTester, "name": "Atank", "type": "player", "distance": 1.0, "in_combat": false},
				{"guid": causeMob, "name": "Shadowmaw Panther", "type": "creature", "entry": 684, "distance": 12.0,
					"in_combat": true, "target": gHire, "owner": "0x0000000000000099", "owner_kind": kind},
			}
			res, f, _ := causeOver(t, []string{gHire}, rows)
			if len(res.Killed) != 0 || len(res.Remaining) != 0 {
				t.Fatalf("a %s unit is never a fight cause: %+v", kind, res)
			}
			if n := f.callCount("gm_kill"); n != 0 {
				t.Fatalf("an owned unit must not be killed, saw %d kills", n)
			}
		})
	}
}

// The creature whose own target is a bench character, in combat and unowned,
// is the one cause and is killed.
func TestAMobTargetingABenchCharacterIsKilled(t *testing.T) {
	fastCauses(t)
	f := newFakeServe(t)
	var mu sync.Mutex
	alive := true
	f.unitsFn = func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		if !alive {
			return nil
		}
		return []map[string]any{
			{"guid": gTester, "name": "Atank", "type": "player", "distance": 1.0, "in_combat": false},
			{"guid": causeMob, "name": "Shadowmaw Panther", "type": "creature", "entry": 684, "distance": 12.0,
				"in_combat": true, "target": gHire},
		}
	}
	f.hook = func(method string, params map[string]any) {
		if method != "gm_kill" {
			return
		}
		if g, _ := params["guid"].(string); canonGUID(g) == canonGUID(causeMob) {
			mu.Lock()
			alive = false
			mu.Unlock()
		}
	}
	cl := NewClient(f.rpc())
	g := NewGuard(cl, GuardOptions{PlayerGUID: gTester})
	g.AddBench(gHire)
	res := removeFightCauses(context.Background(), cl, g)
	if len(res.Killed) != 1 || len(res.Remaining) != 0 {
		t.Fatalf("the mob fighting the bench must be killed and proved: %+v", res)
	}
	if n := f.callCount("gm_kill"); n != 1 {
		t.Fatalf("exactly one kill expected, saw %d", n)
	}
}

// causeErrRPC answers the unit list, fails every single-unit read with a
// timeout, and counts any kill it is asked for.
type causeErrRPC struct {
	mu    sync.Mutex
	rows  []map[string]any
	kills int
}

func (r *causeErrRPC) Call(ctx context.Context, method string, params, out any, timeout time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch method {
	case "units":
		if p, ok := out.(*[]map[string]any); ok {
			*p = r.rows
		}
		return nil
	case "unit":
		return context.DeadlineExceeded
	case "gm_kill":
		r.kills++
		return nil
	}
	return nil
}

// The read that has to prove the creature right before the kill times out:
// no kill goes out and the creature is named in the reason.
func TestAFailedReadBeforeTheKillSendsNothing(t *testing.T) {
	r := &causeErrRPC{rows: []map[string]any{
		{"guid": gTester, "name": "Atank", "type": "player", "distance": 1.0, "in_combat": false},
		{"guid": causeMob, "name": "Shadowmaw Panther", "type": "creature", "entry": 684, "distance": 12.0,
			"in_combat": true, "target": gHire},
	}}
	var logs []string
	cl := NewClient(r)
	g := NewGuard(cl, GuardOptions{PlayerGUID: gTester, Log: func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}})
	g.AddBench(gHire)
	res := removeFightCauses(context.Background(), cl, g)
	if len(res.Killed) != 0 {
		t.Fatalf("no kill may be claimed on a failed read: %+v", res)
	}
	if r.kills != 0 {
		t.Fatalf("no kill may be sent on a failed read, saw %d", r.kills)
	}
	if len(res.Remaining) != 1 || canonGUID(res.Remaining[0].GUID) != canonGUID(causeMob) {
		t.Fatalf("the unread creature must stay named as remaining: %+v", res)
	}
	why := stillAttacking(context.Background(), cl, g, res)
	if !strings.Contains(why, "entry 684") || !strings.Contains(why, canonGUID(causeMob)) {
		t.Fatalf("the reason must name the creature whose read failed: %q", why)
	}
	if got := strings.Join(logs, "\n"); !strings.Contains(got, "read before the kill failed") {
		t.Fatalf("the log must name the failed read: %q", got)
	}
}

// A clear that fails once is retried; when the retry succeeds both the serve's
// list and the guard's own list are empty again.
func TestAFightListClearIsRetried(t *testing.T) {
	f := newFakeServe(t)
	f.errCodes["fight_units"] = []int{-32000}
	cl := NewClient(f.rpc())
	g := NewGuard(cl, GuardOptions{PlayerGUID: gTester})
	g.AddFightCreature(causeMob)
	if err := g.ClearFightCreatures(context.Background()); err != nil {
		t.Fatalf("a retried clear must succeed: %v", err)
	}
	if got := g.fightScope(); len(got) != 0 {
		t.Fatalf("a successful clear must empty the guard's own fight list: %v", got)
	}
	if n := f.callCount("fight_units"); n != 2 {
		t.Fatalf("one failed clear and one retry expected, saw %d calls", n)
	}
}

// clearBlockRPC runs the first fight_units clear to its deadline and answers
// the second from a live context, recording whether that context was live.
type clearBlockRPC struct {
	mu         sync.Mutex
	calls      int
	secondLive bool
}

func (r *clearBlockRPC) Call(ctx context.Context, method string, params, out any, timeout time.Duration) error {
	if method != "fight_units" {
		return nil
	}
	r.mu.Lock()
	r.calls++
	n := r.calls
	r.mu.Unlock()
	if n == 1 {
		<-ctx.Done()
		return ctx.Err()
	}
	r.mu.Lock()
	r.secondLive = ctx.Err() == nil
	r.mu.Unlock()
	return nil
}

// A clear attempt that runs out its whole bound does not eat the retry's
// context: each attempt has its own bound inside the caller's budget.
func TestAFightListClearRetryGetsItsOwnDeadline(t *testing.T) {
	old := fightClearAttempt
	fightClearAttempt = 20 * time.Millisecond
	t.Cleanup(func() { fightClearAttempt = old })
	r := &clearBlockRPC{}
	cl := NewClient(r)
	g := NewGuard(cl, GuardOptions{PlayerGUID: gTester})
	g.AddFightCreature(causeMob)
	if err := g.ClearFightCreatures(context.Background()); err != nil {
		t.Fatalf("the retry must succeed on its own bound: %v", err)
	}
	if r.calls != 2 || !r.secondLive {
		t.Fatalf("the retry must reach the serve with a live context (calls %d, live %v)", r.calls, r.secondLive)
	}
	if got := g.fightScope(); len(got) != 0 {
		t.Fatalf("a successful retry must empty the guard's own fight list: %v", got)
	}
}

// A clear that fails both times reports its error and keeps the list, so a
// later clear can retry it.
func TestAFightListClearThatKeepsFailingKeepsTheList(t *testing.T) {
	f := newFakeServe(t)
	f.errCodes["fight_units"] = []int{-32000, -32000}
	cl := NewClient(f.rpc())
	g := NewGuard(cl, GuardOptions{PlayerGUID: gTester})
	g.AddFightCreature(causeMob)
	if err := g.ClearFightCreatures(context.Background()); err == nil {
		t.Fatal("a clear that failed twice must report its error")
	}
	if got := g.fightScope(); len(got) != 1 || canonGUID(got[0]) != canonGUID(causeMob) {
		t.Fatalf("the guard's fight list must stay on a failed clear: %v", got)
	}
	if n := f.callCount("fight_units"); n != 2 {
		t.Fatalf("exactly one retry expected, saw %d calls", n)
	}
}
