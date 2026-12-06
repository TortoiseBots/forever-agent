package live

// issue347_round16_test.go: PR #347 round 16 (smoke 11, 2026-12-06). World
// creatures at the start spot kept bench characters in combat, and refusing every
// kill of a non-summon left setup and teardown failing on "still in combat".
// The bench may now kill a world creature, and only when it is the proven cause
// of a roster character's fight, a creature (no owner), alive, in combat and
// hostile, within worldKillRange of a start spot of the trial, and within the
// bound of maxWorldKills per trial. The kill is its own ledger kind
// (fight_cause, action world_kill).

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

const (
	spotX, spotY, spotZ = -12788.0, -400.0, 12.0
	spotMap             = 0
	otherRoster         = "0x08011800000000000000000000000099"
)

// setMap makes the fake's status row name the map the session is on.
func setMap(f *fakeServe, m int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status == nil {
		f.status = map[string]any{}
	}
	f.status["map"] = m
}

func ptrBool(b bool) *bool { return &b }

// goodWorldMob is a unit row that satisfies every rule of worldKillWhy for a
// guard whose roster holds gHire and whose start spot is (spotX, spotY, spotZ).
func goodWorldMob() Unit {
	return Unit{GUID: causeMob, Name: "Shadowmaw Panther", Type: "unit", Entry: 684, Level: 38,
		Health: 100, MaxHealth: 100, InCombat: true, Target: normGUIDOf(gHire), Hostile: ptrBool(true),
		X: float32(spotX + 20), Y: float32(spotY), Z: float32(spotZ)}
}

func worldGuard() (*Guard, map[string]bool) {
	g := NewGuard(nil, GuardOptions{PlayerGUID: gTester})
	g.AddBench(gHire)
	g.AddStartSpot(spotMap, spotX, spotY, spotZ)
	bench := map[string]bool{}
	for _, b := range g.BenchGUIDs() {
		bench[normGUIDOf(b)] = true
	}
	return g, bench
}

// Each of the rules (a) to (e) failing alone refuses the kill; all holding
// allows it.
func TestWorldKillDecisionOneRuleAtATime(t *testing.T) {
	g, bench := worldGuard()
	if why := g.worldKillWhy(goodWorldMob(), bench, spotMap); why != "" {
		t.Fatalf("a proven cause that satisfies every rule must be killable, refused: %s", why)
	}
	cases := []struct {
		name string
		mut  func(*Unit)
		want string
	}{
		{"a: not in combat", func(u *Unit) { u.InCombat = false }, "not in combat"},
		{"a: target is not on the roster", func(u *Unit) { u.Target = normGUIDOf(otherRoster) }, "not a character of this run"},
		{"a: no target", func(u *Unit) { u.Target = "" }, "not a character of this run"},
		{"b: a player", func(u *Unit) { u.Type = "player" }, "not a creature"},
		{"b: an active player", func(u *Unit) { u.Type = "active player" }, "not a creature"},
		{"b: a game object", func(u *Unit) { u.Type = "game object" }, "not a creature"},
		{"b: a pet with an owner", func(u *Unit) { u.Owner, u.OwnerKind = normGUIDOf(otherRoster), "summoned_by" }, "owned"},
		{"b: a charmed unit", func(u *Unit) { u.Owner, u.OwnerKind = normGUIDOf(otherRoster), "charmed_by" }, "owned"},
		{"c: dead", func(u *Unit) { u.Dead = true }, "dead"},
		{"c: reaction not read", func(u *Unit) { u.Hostile = nil }, "not proven hostile"},
		{"c: not hostile", func(u *Unit) { u.Hostile = ptrBool(false) }, "not hostile"},
		{"d: beyond the range", func(u *Unit) { u.X = float32(spotX + worldKillRange + 25) }, "start spot"},
	}
	for _, c := range cases {
		u := goodWorldMob()
		c.mut(&u)
		why := g.worldKillWhy(u, bench, spotMap)
		if why == "" || !strings.Contains(why, c.want) {
			t.Errorf("%s: want a refusal containing %q, got %q", c.name, c.want, why)
		}
	}
	// (d) with no start spot at all nothing is near anything.
	bare := NewGuard(nil, GuardOptions{PlayerGUID: gTester})
	bare.AddBench(gHire)
	if why := bare.worldKillWhy(goodWorldMob(), bench, spotMap); !strings.Contains(why, "no start spot") {
		t.Errorf("d: without a start spot no kill is allowed, got %q", why)
	}
	// (d) the same numbers on another map, or a map that was not read, are not near.
	if why := g.worldKillWhy(goodWorldMob(), bench, spotMap+1); !strings.Contains(why, "map") {
		t.Errorf("d: coordinates on another map must not count as near, got %q", why)
	}
	if why := g.worldKillWhy(goodWorldMob(), bench, -1); !strings.Contains(why, "map") {
		t.Errorf("d: an unread map must refuse the kill, got %q", why)
	}
	// (d) the second start spot (the arena) counts as near.
	g2, _ := worldGuard()
	g2.AddStartSpot(spotMap, spotX+500, spotY, spotZ)
	far := goodWorldMob()
	far.X = float32(spotX + 520)
	if why := g2.worldKillWhy(far, bench, spotMap); why != "" {
		t.Errorf("d: a creature near the arena start spot must be killable, refused: %s", why)
	}
}

// The bound: after maxWorldKills kills the next one is refused with the named
// reason and nothing is sent.
func TestWorldKillBoundIsEnforced(t *testing.T) {
	prov, f, _ := hireProv(t, true)
	g := prov.Guard
	g.AddBench(gHire)
	g.AddStartSpot(spotMap, spotX, spotY, spotZ)
	setMap(f, spotMap)
	bench := map[string]bool{normGUIDOf(gHire): true, normGUIDOf(gTester): true}
	for i := 0; i < maxWorldKills; i++ {
		u := goodWorldMob()
		if err := g.KillWorldCause(context.Background(), u, u, bench); err != nil {
			t.Fatalf("kill %d of %d must be allowed: %v", i+1, maxWorldKills, err)
		}
	}
	if n := f.callCount("gm_kill"); n != maxWorldKills {
		t.Fatalf("%d gm_kill calls expected, saw %d", maxWorldKills, n)
	}
	u := goodWorldMob()
	err := g.KillWorldCause(context.Background(), u, u, bench)
	if err == nil || !strings.Contains(err.Error(), "bound") {
		t.Fatalf("the kill past the bound must be refused naming the bound, got %v", err)
	}
	if n := f.callCount("gm_kill"); n != maxWorldKills {
		t.Fatalf("a refused kill sent a gm_kill: %d calls", n)
	}
	if g.WorldKills() != maxWorldKills {
		t.Fatalf("the guard counts %d world kills, want %d", g.WorldKills(), maxWorldKills)
	}
	// The approval does not outlive the kill: the guard's scope is back to normal.
	if g.where(causeMob) != "" {
		t.Fatalf("a world creature stays in scope after its kill: %q", g.where(causeMob))
	}
}

// A fresh read of another entry at the guid (the core reuses guids) is refused.
func TestWorldKillRefusesAReusedGUID(t *testing.T) {
	g, bench := worldGuard()
	snap, fresh := goodWorldMob(), goodWorldMob()
	fresh.Entry = 1234
	if err := g.KillWorldCause(context.Background(), snap, fresh, bench); err == nil || !strings.Contains(err.Error(), "entry") {
		t.Fatalf("a guid that now holds another entry must be refused: %v", err)
	}
}

// worldKillProv is the smoke 11 situation: a hostile world creature near the
// start spot keeps the hire in combat. tweak edits the creature's unit row.
func worldKillProv(t *testing.T, spot bool, tweak func(map[string]any)) (*Provisioner, *fakeServe, *causeWorld) {
	t.Helper()
	prov, f, w := hireProv(t, true)
	inner := f.unitsFn
	f.unitsFn = func() []map[string]any {
		rows := inner()
		for _, r := range rows {
			if canonGUID(strOf(r["guid"])) == canonGUID(causeMob) {
				r["x"], r["y"], r["z"] = spotX+20, spotY, spotZ
				r["hostile"] = true
				if tweak != nil {
					tweak(r)
				}
			}
		}
		return rows
	}
	setMap(f, spotMap)
	if spot {
		prov.Guard.AddStartSpot(spotMap, spotX, spotY, spotZ)
	}
	return prov, f, w
}

// Smoke 11: the world creature that fights the hire is killed, the fight ends,
// the setup passes, and the kill is a world_kill row with entry, guid, target.
func TestSetupKillsAProvenWorldCauseAndRecordsAWorldKill(t *testing.T) {
	prov, f, w := worldKillProv(t, true, nil)
	if why := prov.waitOutOfCombatFor(context.Background(), causeBenchOf); why != "" {
		t.Fatalf("the proven world cause must be killed and the setup pass: %s", why)
	}
	if w.isAlive() || f.callCount("gm_kill") != 1 {
		t.Fatalf("one gm_kill expected: alive=%v gm_kill=%d", w.isAlive(), f.callCount("gm_kill"))
	}
	rows := prov.Ledger.OfKind("fight_cause")
	if len(rows) != 1 || strOf(rows[0]["action"]) != "world_kill" || !boolOf(rows[0]["ok"]) {
		t.Fatalf("one ok world_kill row expected: %v", rows)
	}
	r := rows[0]
	if canonGUID(strOf(r["guid"])) != canonGUID(causeMob) || intOf(r["entry"]) != 684 ||
		canonGUID(strOf(r["target"])) != canonGUID(gHire) {
		t.Fatalf("the world_kill row must carry entry, guid and target: %v", r)
	}
	if !strings.Contains(w.logged(), "world creature") {
		t.Fatalf("a named log line must record the world kill: %q", w.logged())
	}
	if prov.Guard.WorldKills() != 1 {
		t.Fatalf("the world kill must spend one of the bound, spent %d", prov.Guard.WorldKills())
	}
}

// Every rule that fails keeps the old behaviour: no gm_kill, a world_creature
// row, and the setup fails with the named reason.
func TestSetupDoesNotKillAWorldCauseWhenARuleFails(t *testing.T) {
	cases := []struct {
		name  string
		spot  bool
		tweak func(map[string]any)
		want  string
	}{
		{"not hostile", true, func(r map[string]any) { r["hostile"] = false }, "not hostile"},
		{"reaction unread", true, func(r map[string]any) { delete(r, "hostile") }, "not proven hostile"},
		{"too far from the start spot", true, func(r map[string]any) { r["x"] = spotX + 300 }, "start spot"},
		{"no start spot known", false, nil, "no start spot"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prov, f, w := worldKillProv(t, c.spot, c.tweak)
			why := prov.waitOutOfCombatFor(context.Background(), causeBenchOf)
			if !strings.Contains(why, "world creature in the fight: entry 684") {
				t.Fatalf("the setup must fail naming the creature: %q", why)
			}
			if !w.isAlive() || f.callCount("gm_kill") != 0 {
				t.Fatalf("no kill may be sent: alive=%v gm_kill=%d", w.isAlive(), f.callCount("gm_kill"))
			}
			rows := prov.Ledger.OfKind("fight_cause")
			if len(rows) != 1 || strOf(rows[0]["action"]) != "world_creature" || boolOf(rows[0]["ok"]) ||
				!strings.Contains(strOf(rows[0]["evidence"]), c.want) {
				t.Fatalf("one unproved world_creature row naming %q expected: %v", c.want, rows)
			}
		})
	}
}

// With the bound spent the setup fails the old way, naming the bound.
func TestSetupFailsNamingTheBoundWhenItIsSpent(t *testing.T) {
	prov, f, w := worldKillProv(t, true, nil)
	prov.Guard.mu.Lock()
	prov.Guard.worldKills = maxWorldKills
	prov.Guard.mu.Unlock()
	why := prov.waitOutOfCombatFor(context.Background(), causeBenchOf)
	if !strings.Contains(why, "world creature in the fight: entry 684") {
		t.Fatalf("a spent bound must fail the setup naming the creature: %q", why)
	}
	if !w.isAlive() || f.callCount("gm_kill") != 0 {
		t.Fatalf("no kill past the bound: alive=%v gm_kill=%d", w.isAlive(), f.callCount("gm_kill"))
	}
	rows := prov.Ledger.OfKind("fight_cause")
	if len(rows) != 1 || !strings.Contains(strOf(rows[0]["evidence"]), "bound") {
		t.Fatalf("the world_creature row must name the bound: %v", rows)
	}
}

// The approval of a world kill does not outlive the kill: the last unit
// allowlist the serve was told no longer holds the creature, so a later hand
// (gm_set_hp, gm_aura) cannot find the guid on it.
func TestWorldKillWithdrawsTheCreatureFromTheServesAllowlist(t *testing.T) {
	prov, f, _ := worldKillProv(t, true, nil)
	var mu sync.Mutex
	var lists [][]any
	inner := f.hook
	f.hook = func(method string, params map[string]any) {
		if method == "trial_units" {
			l, _ := params["guids"].([]any)
			mu.Lock()
			lists = append(lists, l)
			mu.Unlock()
		}
		inner(method, params)
	}
	if why := prov.waitOutOfCombatFor(context.Background(), causeBenchOf); why != "" {
		t.Fatalf("the proven world cause must be killed: %s", why)
	}
	mu.Lock()
	defer mu.Unlock()
	withMob := -1
	for i, l := range lists {
		for _, g := range l {
			if canonGUID(strOf(g)) == canonGUID(causeMob) {
				withMob = i
			}
		}
	}
	if withMob < 0 {
		t.Fatalf("the creature must be registered for the kill: %v", lists)
	}
	if withMob != len(lists)-2 || len(lists) < 2 {
		t.Fatalf("the allowlist must be registered again without the creature right after the kill: %v", lists)
	}
	for _, g := range lists[len(lists)-1] {
		if canonGUID(strOf(g)) == canonGUID(causeMob) {
			t.Fatalf("the last allowlist still holds the creature: %v", lists[len(lists)-1])
		}
	}
}

// A kill whose reply is lost after the serve sent `.die` is read back: the row
// is a world_kill that says the kill is not proven when the creature merely
// left view, and never "nothing was sent".
func TestALostWorldKillReplyIsReadBackNotClaimedUnsent(t *testing.T) {
	prov, f, w := worldKillProv(t, true, nil)
	f.errCodes["gm_kill"] = []int{-32000}
	f.errMsg["gm_kill"] = "connection closed"
	if why := prov.waitOutOfCombatFor(context.Background(), causeBenchOf); why != "" {
		t.Fatalf("a creature that reads dead after the kill ends the fight: %s", why)
	}
	if w.isAlive() {
		t.Fatal("the fake mob should be dead")
	}
	rows := prov.Ledger.OfKind("fight_cause")
	if len(rows) != 1 || strOf(rows[0]["action"]) != "world_kill" || boolOf(rows[0]["ok"]) ||
		!strings.Contains(strOf(rows[0]["evidence"]), "not proven") {
		t.Fatalf("one unproven world_kill row expected after the read back: %v", rows)
	}
	if strings.Contains(strOf(rows[0]["evidence"]), "nothing was sent") {
		t.Fatalf("an uncertain outcome must never claim nothing was sent: %v", rows[0])
	}
}

// The session on another map than every start spot: no kill.
func TestSetupDoesNotKillAWorldCauseOnAnotherMap(t *testing.T) {
	prov, f, w := worldKillProv(t, true, nil)
	setMap(f, spotMap+1)
	why := prov.waitOutOfCombatFor(context.Background(), causeBenchOf)
	if !strings.Contains(why, "world creature in the fight: entry 684") {
		t.Fatalf("the setup must fail naming the creature: %q", why)
	}
	if !w.isAlive() || f.callCount("gm_kill") != 0 {
		t.Fatalf("no kill on another map: alive=%v gm_kill=%d", w.isAlive(), f.callCount("gm_kill"))
	}
}

// A registration whose reply is lost (the serve applied it): the allowlist is
// written again without the creature, and no kill is read back as sent.
func TestALostRegistrationReplyStillWithdrawsTheCreature(t *testing.T) {
	prov, f, _ := worldKillProv(t, true, nil)
	g := prov.Guard
	g.AddBench(gHire)
	bench := map[string]bool{normGUIDOf(gHire): true, normGUIDOf(gTester): true}
	var mu sync.Mutex
	var lists [][]any
	inner := f.hook
	f.hook = func(method string, params map[string]any) {
		if method == "trial_units" {
			l, _ := params["guids"].([]any)
			mu.Lock()
			lists = append(lists, l)
			mu.Unlock()
		}
		inner(method, params)
	}
	// Prime the cache with the baseline scope, then lose the next registration.
	if err := g.ensureUnits(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.errCodes["trial_units"] = []int{-32000}
	f.errMsg["trial_units"] = "connection closed"
	u := goodWorldMob()
	err := g.KillWorldCause(context.Background(), u, u, bench)
	var unsure *worldKillUncertain
	if err == nil || errors.As(err, &unsure) {
		t.Fatalf("a registration that failed before the kill call must be a plain error, not an uncertain kill: %v", err)
	}
	if n := f.callCount("gm_kill"); n != 0 {
		t.Fatalf("no gm_kill may follow a failed registration: %d", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lists) < 3 {
		t.Fatalf("the baseline, the failed registration and the withdrawal were expected: %v", lists)
	}
	for _, x := range lists[len(lists)-1] {
		if canonGUID(strOf(x)) == canonGUID(causeMob) {
			t.Fatalf("the allowlist written after the failure still holds the creature: %v", lists[len(lists)-1])
		}
	}
}
