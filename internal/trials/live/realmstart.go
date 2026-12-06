package live

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A creature guid is only unique within one server uptime: the core does not
// reuse creature guids while it runs, but a restart hands them out again from
// the start. The realm's start time, read from `.server info` (its uptime),
// therefore says whether a summon row of an earlier run can still name the
// creature it recorded. Every summon row carries the start time its run read
// (Ledger "realm_start"); `trials cleanup` kills an earlier run's summon only
// while the realm's start time is unchanged, the live unit's entry is the
// ledgered one and the unit is alive.

// realmStartTolerance is how far two reads of the same realm start may differ.
// The uptime is whole seconds and the read is timed on the bench's clock, so
// two reads in one uptime agree to within a couple of seconds; a restart puts
// the new start at least the time the old realm ran for later.
const realmStartTolerance = 10 * time.Second

var (
	uptimeLineRE = regexp.MustCompile(`(?i)server uptime:\s*([^\r\n]+)`)
	uptimePartRE = regexp.MustCompile(`(?i)(\d+)\s*(day|hour|minute|second)`)
)

// parseServerUptime reads the uptime out of the reply lines of `.server info`
// ("Server uptime: 2 Days 3 Hours 5 Minutes 10 Seconds."). ok is false when
// no line carries a readable uptime.
func parseServerUptime(lines []string) (time.Duration, bool) {
	for _, line := range lines {
		m := uptimeLineRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		var total time.Duration
		found := false
		for _, part := range uptimePartRE.FindAllStringSubmatch(m[1], -1) {
			n, err := strconv.ParseInt(part[1], 10, 64)
			if err != nil || n < 0 {
				return 0, false
			}
			unit := map[string]time.Duration{"day": 24 * time.Hour, "hour": time.Hour, "minute": time.Minute, "second": time.Second}[strings.ToLower(part[2])]
			total += time.Duration(n) * unit
			found = true
		}
		if found {
			return total, true
		}
	}
	return 0, false
}

// sameRealmStart reports whether two realm start times (unix seconds) are the
// same uptime. A zero start never matches.
func sameRealmStart(a, b int64) bool {
	if a <= 0 || b <= 0 {
		return false
	}
	d := a - b
	if d < 0 {
		d = -d
	}
	return time.Duration(d)*time.Second <= realmStartTolerance
}

// ReadRealmStart reads the realm's start time (unix seconds) from
// `.server info`: the time the read began minus the uptime the core printed.
func (g *Guard) ReadRealmStart(ctx context.Context) (int64, error) {
	began := time.Now()
	lines, err := g.sendLines(ctx, "server_info", TargetNone, "")
	if err != nil {
		return 0, fmt.Errorf(".server info: %w", err)
	}
	up, ok := parseServerUptime(lines)
	if !ok {
		return 0, fmt.Errorf(".server info: no readable \"Server uptime\" line in the reply (%d line(s))", len(lines))
	}
	return began.Add(-up).Unix(), nil
}

// ensureRealmStart reads the realm start once per run (the first summon) and
// hands it to the ledger, which stamps it on every summon row. A read that
// fails is logged and leaves the rows unstamped: the summon still goes out,
// and `trials cleanup` will only list such a summon, never kill it.
func (g *Guard) ensureRealmStart(ctx context.Context) {
	if g.dryRun || g.ledger == nil || !g.ledger.beginRealmRead() {
		return
	}
	start, err := g.ReadRealmStart(ctx)
	if err != nil {
		g.Logf("realm start unreadable (%v): this run's summons carry no realm_start and `trials cleanup` will not kill them", err)
		return
	}
	g.ledger.SetRealmStart(start)
}

// cleanupSummon is one earlier run's summon row the cleanup path may kill.
type cleanupSummon struct {
	entry      int
	realmStart int64
}

// AllowCleanupSummon names an earlier run's summon row to the guard for
// `trials cleanup`. It only widens what Kill and `.die` will consider a
// summon: the proof (same realm start, same entry, alive) is still run at the
// kill. A row with no entry or no realm start is never accepted.
func (g *Guard) AllowCleanupSummon(guid string, entry int, realmStart int64) {
	v := normGUIDOf(guid)
	if v == "" || entry <= 0 || realmStart <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cleanup == nil {
		g.cleanup = map[string]cleanupSummon{}
	}
	g.cleanup[v] = cleanupSummon{entry: entry, realmStart: realmStart}
}

// cleanupRow is the cleanup row for guid, when AllowCleanupSummon named one.
func (g *Guard) cleanupRow(guid string) (cleanupSummon, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	row, ok := g.cleanup[normGUIDOf(guid)]
	return row, ok
}

// proveCleanupSummon is the proof before the bench kills an earlier run's
// summon: the realm start now is the stamped one (same uptime, so the guid was
// not handed out again), and the live unit is the ledgered entry and alive.
func (g *Guard) proveCleanupSummon(ctx context.Context, kind, guid string, row cleanupSummon) error {
	now, err := g.ReadRealmStart(ctx)
	if err != nil {
		return fmt.Errorf("%s %s: the realm start could not be read, so the summon was not killed: %w", kind, normGUIDOf(guid), err)
	}
	if !sameRealmStart(now, row.realmStart) {
		return g.refuseKillWhy(kind, guid, fmt.Sprintf("the realm restarted since the summon (start %d, now %d): the guid may belong to a world creature now", row.realmStart, now))
	}
	u, err := g.client.Unit(ctx, guid)
	if err != nil {
		return fmt.Errorf("%s %s: the unit read before the kill failed: %w", kind, normGUIDOf(guid), err)
	}
	if u.Entry != row.entry {
		return g.refuseKillWhy(kind, guid, fmt.Sprintf("the unit now at that guid is entry %d, the ledgered summon is entry %d", u.Entry, row.entry))
	}
	if u.Dead {
		return g.refuseKillWhy(kind, guid, "the unit already reads dead")
	}
	return nil
}
