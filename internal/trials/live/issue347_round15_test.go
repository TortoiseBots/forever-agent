package live

// issue347_round15_test.go: PR #347 round 15, lead decisions on the review.
// Every summon row carries the realm start time its run read (`.server info`
// uptime); `trials cleanup` kills an earlier run's summon only on the same
// uptime, a matching entry and a live unit; the tank and dummy claim takes a
// unit only when it is the ONE new unit of the entry in the whole scan.

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const oldRunMob = "0x200118000000C10000000000000010E7"

// uptimeReply is the fake core's `.server info` answer for a realm that has
// been up for up.
func uptimeReply(up time.Duration) func(text string) []string {
	return func(text string) []string {
		if text != ".server info" {
			return nil
		}
		secs := int64(up / time.Second)
		return []string{"ForeverCore rev. test", "Connected players: 1 (max: 1).",
			"Server uptime: " + itoa(int(secs/3600)) + " Hours " + itoa(int(secs%3600/60)) + " Minutes " + itoa(int(secs%60)) + " Seconds.",
			"Update time diff: 12ms."}
	}
}

// cleanupWorld is a fake serve whose one creature dies when it is killed.
type cleanupWorld struct {
	mu    sync.Mutex
	entry int
	dead  bool
}

func (w *cleanupWorld) rows() []map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	return []map[string]any{{"guid": oldRunMob, "entry": w.entry, "type": "creature", "distance": 5.0,
		"level": 40, "dead": w.dead}}
}

func (w *cleanupWorld) hook(method string, params map[string]any) {
	if method == "gm_kill" {
		w.mu.Lock()
		w.dead = true
		w.mu.Unlock()
	}
}

// earlierRun writes one summon row of an earlier run (stamped with realmStart
// unless it is 0) and returns the ledger a new cleanup process opens over it.
func earlierRun(t *testing.T, f *fakeServe, entry int, realmStart int64) *Ledger {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	prev := NewLedger(path)
	if realmStart > 0 {
		prev.SetRealmStart(realmStart)
	}
	prev.Add(map[string]any{"kind": "summon", "guid": oldRunMob, "entry": entry, "dir": f.server.URL, "at": "2026-12-05T10:00:00Z"})
	return NewLedger(path)
}

func runCleanup(t *testing.T, f *fakeServe, ledger *Ledger) []map[string]any {
	t.Helper()
	rows, err := CleanupRun(context.Background(), t.TempDir(), ledger, func(dir string) (RPC, error) { return f.rpc(), nil }, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want one per earlier-run summon: %v", len(rows), rows)
	}
	return rows
}

// Same uptime, matching entry, alive: cleanup kills through the guard and proves the death.
func TestCleanupKillsAnEarlierRunsSummonOnTheSameUptimeEntryAndLiveUnit(t *testing.T) {
	f := newFakeServe(t)
	w := &cleanupWorld{entry: 2320}
	f.unitsFn, f.hook = w.rows, w.hook
	f.gmFn = uptimeReply(3 * time.Hour)
	ledger := earlierRun(t, f, 2320, time.Now().Add(-3*time.Hour).Unix())
	rows := runCleanup(t, f, ledger)
	if !RowOK(rows[0]) || !strings.Contains(RowEvidence(rows[0]), "killed by cleanup") {
		t.Fatalf("the proved summon must be killed and read dead: %v", rows[0])
	}
	if n := f.callCount("gm_kill"); n != 1 {
		t.Fatalf("gm_kill calls = %d, want 1", n)
	}
}

// A different uptime: the realm restarted, the guid may be a world creature now. Listed, never killed.
func TestCleanupOnlyListsWhenTheRealmRestartedSinceTheSummon(t *testing.T) {
	f := newFakeServe(t)
	w := &cleanupWorld{entry: 2320}
	f.unitsFn, f.hook = w.rows, w.hook
	f.gmFn = uptimeReply(1 * time.Hour) // the summon was stamped 3 h ago: this realm started 2 h after it
	ledger := earlierRun(t, f, 2320, time.Now().Add(-3*time.Hour).Unix())
	rows := runCleanup(t, f, ledger)
	if RowOK(rows[0]) {
		t.Fatalf("a restarted realm must leave the row a leftover (non-zero exit): %v", rows[0])
	}
	ev := RowEvidence(rows[0])
	for _, want := range []string{"STILL ALIVE", "restarted", "by hand", ".npc info", ".die"} {
		if !strings.Contains(ev, want) {
			t.Fatalf("the row must say %q: %s", want, ev)
		}
	}
	if n := f.callCount("gm_kill"); n != 0 {
		t.Fatalf("gm_kill calls = %d after a restart, want 0", n)
	}
	if leftoverSummonRows(rows) != 1 {
		t.Fatal("the row must count as a leftover summon")
	}
}

// leftoverSummonRows mirrors what the CLI counts for its exit code.
func leftoverSummonRows(rows []map[string]any) int {
	n := 0
	for _, r := range rows {
		if CleanupRowKind(r) == "mobs_dead" && !RowOK(r) {
			n++
		}
	}
	return n
}

// An entry mismatch: the unit at the guid is not the summon. Never killed, by the cleanup read or by the guard.
func TestCleanupNeverKillsAUnitWhoseEntryDiffers(t *testing.T) {
	f := newFakeServe(t)
	w := &cleanupWorld{entry: 9999}
	f.unitsFn, f.hook = w.rows, w.hook
	f.gmFn = uptimeReply(3 * time.Hour)
	stamp := time.Now().Add(-3 * time.Hour).Unix()
	ledger := earlierRun(t, f, 2320, stamp)
	rows := runCleanup(t, f, ledger)
	if !strings.Contains(RowEvidence(rows[0]), "entry 9999") {
		t.Fatalf("the row must name the other entry: %v", rows[0])
	}
	if n := f.callCount("gm_kill"); n != 0 {
		t.Fatalf("gm_kill calls = %d on an entry mismatch, want 0", n)
	}
	// the guard's own proof refuses it too, even when asked directly
	g := NewGuard(NewClient(f.rpc()), GuardOptions{Ledger: ledger})
	g.AllowCleanupSummon(oldRunMob, 2320, stamp)
	if err := g.Kill(context.Background(), oldRunMob); err == nil || !strings.Contains(err.Error(), "entry 9999") {
		t.Fatalf("the guard must refuse an entry mismatch: %v", err)
	}
	if n := f.callCount("gm_kill"); n != 0 {
		t.Fatalf("gm_kill calls = %d after the guard refusal, want 0", n)
	}
}

// A row with no stamp (an old ledger) is never killed.
func TestCleanupNeverKillsARowWithoutARealmStamp(t *testing.T) {
	f := newFakeServe(t)
	w := &cleanupWorld{entry: 2320}
	f.unitsFn, f.hook = w.rows, w.hook
	f.gmFn = uptimeReply(3 * time.Hour)
	ledger := earlierRun(t, f, 2320, 0)
	rows := runCleanup(t, f, ledger)
	if RowOK(rows[0]) || !strings.Contains(RowEvidence(rows[0]), "no realm start") {
		t.Fatalf("an unstamped row must stay a leftover that says why: %v", rows[0])
	}
	if n := f.callCount("gm_kill"); n != 0 {
		t.Fatalf("gm_kill calls = %d for an unstamped row, want 0", n)
	}
	// and a guard never accepts one: a zero stamp is not a cleanup row at all
	g := NewGuard(NewClient(f.rpc()), GuardOptions{Ledger: ledger})
	g.AllowCleanupSummon(oldRunMob, 2320, 0)
	if err := g.Kill(context.Background(), oldRunMob); err == nil {
		t.Fatal("the guard killed a row with no stamp")
	}
}

// A normal run never accepts an earlier run's row, stamped or not.
func TestARunWithoutTheCleanupPathNeverKillsAStampedEarlierRunRow(t *testing.T) {
	f := newFakeServe(t)
	w := &cleanupWorld{entry: 2320}
	f.unitsFn, f.hook = w.rows, w.hook
	f.gmFn = uptimeReply(3 * time.Hour)
	ledger := earlierRun(t, f, 2320, time.Now().Add(-3*time.Hour).Unix())
	g := NewGuard(NewClient(f.rpc()), GuardOptions{Ledger: ledger, Summons: ledger.SummonGUIDs})
	if err := g.Kill(context.Background(), oldRunMob); err == nil {
		t.Fatal("a normal run killed an earlier run's stamped summon")
	}
	if n := f.callCount("gm_kill"); n != 0 {
		t.Fatalf("gm_kill calls = %d, want 0", n)
	}
}

// The realm start is read once per run, before the first summon, and every summon row carries it and the serve dir.
func TestSummonRowsCarryTheRealmStartReadOncePerRun(t *testing.T) {
	h := newTankHarness(t, 2, 1)
	h.fake.gmFn = uptimeReply(5 * time.Hour)
	h.ledger.SetServeDir("serve-dir-1")
	h.sit.Now = jumpClock(3 * time.Second)
	tr := h.tank()
	for range 2 {
		if g := tr.summonOne(context.Background(), "melee"); g == "" {
			t.Fatal("a lone unit at the spawn point must be claimed")
		}
	}
	reads := 0
	for _, line := range h.fake.gmLines() {
		if line == ".server info" {
			reads++
		}
	}
	if reads != 1 {
		t.Fatalf(".server info reads = %d, want 1 per run", reads)
	}
	want := time.Now().Add(-5 * time.Hour).Unix()
	rows := h.ledger.Summons()
	if len(rows) != 2 {
		t.Fatalf("summon rows = %d, want 2", len(rows))
	}
	for _, r := range rows {
		if !sameRealmStart(RowRealmStart(r), want) {
			t.Fatalf("summon row realm_start = %d, want about %d: %v", RowRealmStart(r), want, r)
		}
		if r["dir"] != "serve-dir-1" {
			t.Fatalf("summon row dir = %v: %v", r["dir"], r)
		}
	}
}

// A realm start that cannot be read leaves the rows unstamped; the summon still goes out.
func TestAnUnreadableRealmStartLeavesTheSummonRowsUnstamped(t *testing.T) {
	h := newTankHarness(t, 1, 1) // the fake answers .server info with no lines
	h.sit.Now = jumpClock(3 * time.Second)
	if g := h.tank().summonOne(context.Background(), "melee"); g == "" {
		t.Fatal("the summon must still go out")
	}
	rows := h.ledger.Summons()
	if len(rows) != 1 || RowRealmStart(rows[0]) != 0 {
		t.Fatalf("an unreadable realm start must leave the row unstamped: %v", rows)
	}
}

func TestParseServerUptime(t *testing.T) {
	cases := []struct {
		line string
		want time.Duration
		ok   bool
	}{
		{"Server uptime: 2 Days 3 Hours 5 Minutes 10 Seconds.", 2*24*time.Hour + 3*time.Hour + 5*time.Minute + 10*time.Second, true},
		{"Server uptime: 1 Hour 1 Minute 1 Second.", time.Hour + time.Minute + time.Second, true},
		{"Server uptime: 3 Hour(s) 12 Minute(s)", 3*time.Hour + 12*time.Minute, true},
		{"Server uptime: soon", 0, false},
		{"Connected players: 3", 0, false},
	}
	for _, c := range cases {
		got, ok := parseServerUptime([]string{"x", c.line})
		if ok != c.ok || got != c.want {
			t.Fatalf("%q = %v %v, want %v %v", c.line, got, ok, c.want, c.ok)
		}
	}
}

// ---- decision 2: the claim needs exactly ONE new unit of the entry in the whole scan --------

func TestTankTwoNewUnitsOfTheEntryClaimNothingAndTheStepIsInvalid(t *testing.T) {
	h := newTankHarness(t, 1, 1)
	h.fake.hook = func(method string, params map[string]any) {
		if text, _ := params["text"].(string); method == "gm" && strings.HasPrefix(text, ".npc add temp ") {
			h.world.mu.Lock()
			for _, d := range []int{1, 2} { // both within 3 yd of the spawn point
				guid := h.world.guid()
				h.world.mobs[guid] = map[string]any{"guid": guid, "name": "", "type": "unit", "entry": 2734,
					"level": 41, "distance": d, "in_combat": false, "dead": false, "health": 500, "max_health": 500}
			}
			h.world.mu.Unlock()
			return
		}
		h.world.hook(method, params)
	}
	h.sit.Now = jumpClock(3 * time.Second)
	tr := h.tank()
	if g := tr.summonOne(context.Background(), "melee"); g != "" {
		t.Fatalf("two new units were in the scan, but %s was claimed", g)
	}
	if n := len(h.ledger.Summons()); n != 0 {
		t.Fatalf("summon rows = %d, want none", n)
	}
	if n := len(h.ledger.OfKind("candidate")); n != 2 {
		t.Fatalf("candidate rows = %d, want both units", n)
	}
	if !tr.blocked || !strings.Contains(tr.blockedWhy, "summon not identified") {
		t.Fatalf("the step must be INVALID 'summon not identified': blocked=%v why=%q", tr.blocked, tr.blockedWhy)
	}
	if h.rep.Unidentified != 1 {
		t.Fatalf("unidentified = %d, want 1", h.rep.Unidentified)
	}
	fastTeardownRunner().repeatTeardown(context.Background(), h.rep)
	if len(h.world.killed) != 0 {
		t.Fatalf("nothing may be killed, saw %v", h.world.killed)
	}
}

func TestDummyTwoNewUnitsOfTheEntryClaimNothingAndTheStepIsInvalid(t *testing.T) {
	h := newDummyHarness(t, 1)
	h.fake.hook = func(method string, params map[string]any) {
		if text, _ := params["text"].(string); method == "gm" && strings.HasPrefix(text, ".npc add temp ") {
			h.world.mu.Lock()
			for _, d := range []int{1, 8} { // one within 3 yd of the spawn point, one beyond
				guid := h.world.guid()
				h.world.mobs[guid] = map[string]any{"guid": guid, "name": "", "type": "unit", "entry": 2734,
					"level": 41, "distance": d, "in_combat": false, "dead": false, "health": 500, "max_health": 500}
			}
			h.world.mu.Unlock()
			return
		}
		h.world.hook(method, params)
	}
	h.sit.Now = jumpClock(3 * time.Second)
	run := &dummyRun{sit: h.sit, r: h.rep}
	if g := run.summonDummy(context.Background(), 2734); g != "" {
		t.Fatalf("two new units were in the scan, but %s was claimed", g)
	}
	if n := len(h.ledger.Summons()); n != 0 {
		t.Fatalf("summon rows = %d, want none", n)
	}
	if n := len(h.ledger.OfKind("candidate")); n != 2 {
		t.Fatalf("candidate rows = %d, want both units", n)
	}
	if !strings.Contains(run.spawnInvalid, "summon not identified") {
		t.Fatalf("the step must be INVALID 'summon not identified': %q", run.spawnInvalid)
	}
	if h.rep.Unidentified != 1 {
		t.Fatalf("unidentified = %d, want 1", h.rep.Unidentified)
	}
}
