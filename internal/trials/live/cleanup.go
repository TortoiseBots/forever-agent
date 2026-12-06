package live

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/slots"
	"github.com/pjerra/forever-agent/internal/trials/pyjson"
)

// CleanupRun reports the summons an earlier run left in the ledger, and kills
// the ones it can prove are still that run's own. A creature guid is only
// unique within one server uptime, so a summon row of another run may name a
// world creature now: cleanup kills such a summon (through Guard.Kill) only
// when the row carries the realm start time its run read, the realm's start
// time now is the same (same uptime), the live unit's entry is the ledgered
// entry, and the unit is alive. Any other row (no stamp, a restarted realm, an
// entry mismatch) is listed and never killed. openSlot maps a serve dir to its
// RPC. Each summon row of another run (rows with no run id count as another
// run) is listed with its guid, entry and last-seen time, and read once: a
// unit that is gone or dead is a passing row, a unit still alive that was not
// killed is a failing row that says to clear it by hand, and so is a row the
// cleanup could not read. It returns one row per summon ({id, ok, value,
// evidence}).
func CleanupRun(ctx context.Context, runDir string, ledger *Ledger, openSlot func(dir string) (RPC, error), timeout time.Duration) ([]map[string]any, error) {
	_ = runDir
	rows := []map[string]any{}
	// A repeat that died before its teardown may have left the core's GM combat-log watch running. Every serve dir
	// the ledger names is told to stop it first: off takes no unit, and a serve that has no watch answers that
	// anyway. The stop is best-effort and writes no row.
	watchDirs := map[string]bool{}
	for _, row := range ledger.Rows() {
		if d, _ := row["dir"].(string); d != "" {
			watchDirs[d] = true
		}
	}
	watchOrder := make([]string, 0, len(watchDirs))
	for dir := range watchDirs {
		watchOrder = append(watchOrder, dir)
	}
	sort.Strings(watchOrder)
	watchTimeout := timeout
	if watchTimeout <= 0 {
		watchTimeout = 10 * time.Second
	}
	clients := map[string]*Client{}
	guards := map[string]*Guard{}
	openErrs := map[string]error{}
	for _, dir := range watchOrder {
		rpc, err := openSlot(dir)
		if err != nil {
			openErrs[dir] = err
			continue
		}
		clients[dir] = NewClient(rpc)
		guards[dir] = NewGuard(clients[dir], GuardOptions{Ledger: ledger})
		cctx, cancel := context.WithTimeout(ctx, watchTimeout)
		_ = clients[dir].GMCombatLog(cctx, "", "off")
		cancel()
	}
	seen := map[string]bool{}
	for _, s := range ledger.OtherRunSummons() {
		guid, _ := s["guid"].(string)
		if guid == "" || seen[normGUIDOf(guid)] {
			continue
		}
		seen[normGUIDOf(guid)] = true
		dir, _ := s["dir"].(string)
		rows = append(rows, listOtherRunSummon(ctx, s, guid, dir, clients[dir], guards[dir], openErrs[dir], timeout))
	}
	sort.SliceStable(rows, func(i, j int) bool { return strOf(rows[i]["value"]) < strOf(rows[j]["value"]) })
	return rows, nil
}

// manualClearSteps is the by-hand procedure a leftover summon row names.
const manualClearSteps = "by hand: as a GM, run `.server info`; if the uptime is shorter than the time since that run, the realm restarted, the summon is gone with it and the unit at that guid is a world creature (leave it); otherwise target the creature, run `.npc info`, check its entry and guid against this row, and only then run `.die`"

// listOtherRunSummon reads one summon row of another run and reports it. A
// unit that still reads alive is killed only when guard can prove it is the
// run's own summon (see CleanupRun); every other case sends nothing.
func listOtherRunSummon(ctx context.Context, row map[string]any, guid, dir string, client *Client, guard *Guard, openErr error, timeout time.Duration) map[string]any {
	entry := int(intOf(row["entry"]))
	seenAt, _ := row["at"].(string)
	if seenAt == "" {
		seenAt = "unknown"
	}
	desc := fmt.Sprintf("%s (entry %d, last seen %s)", guid, entry, seenAt)
	failSent := func(why string, sent bool) map[string]any {
		note := "nothing was sent"
		if sent {
			note = "a kill was sent"
		}
		return map[string]any{"id": "mobs_dead", "ok": false, "value": guid,
			"evidence": "summon of an earlier run " + desc + ": " + why + "; " + note + ", clear it " + manualClearSteps}
	}
	fail := func(why string) map[string]any { return failSent(why, false) }
	if dir == "" {
		return fail("no serve dir in the ledger row, so it could not be read")
	}
	if openErr != nil || client == nil {
		return fail("no serve to read it from")
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	u, err := client.Unit(rctx, guid)
	if err != nil {
		if notInView(err) {
			return map[string]any{"id": "mobs_dead", "ok": true, "value": guid,
				"evidence": "summon of an earlier run " + desc + ": not in view; nothing was sent"}
		}
		return fail("the unit read failed: " + trimReason(err.Error()))
	}
	if u.Dead {
		return map[string]any{"id": "mobs_dead", "ok": true, "value": guid,
			"evidence": "summon of an earlier run " + desc + ": reads dead; nothing was sent"}
	}
	if entry > 0 && u.Entry != entry {
		return map[string]any{"id": "mobs_dead", "ok": true, "value": guid,
			"evidence": fmt.Sprintf("summon of an earlier run %s: the guid now belongs to entry %d, not the summon; nothing was sent", desc, u.Entry)}
	}
	stamp := RowRealmStart(row)
	if stamp <= 0 {
		return fail("STILL ALIVE, and its row carries no realm start time, so it cannot be proved to be the same creature (old ledger)")
	}
	if entry <= 0 || guard == nil {
		return fail("STILL ALIVE, but the row has no entry or no serve guard to prove it with")
	}
	guard.AllowCleanupSummon(guid, entry, stamp)
	kctx, kcancel := context.WithTimeout(ctx, 3*timeout)
	defer kcancel()
	if kerr := guard.Kill(kctx, guid); kerr != nil {
		return fail("STILL ALIVE, not killed (" + trimLen(kerr.Error(), 300) + ")")
	}
	// The kill's proof: the unit reads dead or is gone.
	pctx, pcancel := context.WithTimeout(ctx, timeout)
	defer pcancel()
	deadline := time.Now().Add(timeout)
	for {
		after, rerr := client.Unit(pctx, guid)
		if rerr != nil && notInView(rerr) || rerr == nil && after.Dead {
			return map[string]any{"id": "mobs_dead", "ok": true, "value": guid,
				"evidence": "summon of an earlier run " + desc + ": same realm uptime, same entry, alive: killed by cleanup and read dead"}
		}
		if rerr != nil && !notInView(rerr) {
			return failSent("a kill was sent but the unit read after it failed: "+trimReason(rerr.Error()), true)
		}
		if !time.Now().Before(deadline) || pctx.Err() != nil {
			return failSent("STILL ALIVE after the kill", true)
		}
		sleepCtx(pctx, 500*time.Millisecond)
	}
}

// RowOK reports a cleanup row's ok flag.
func RowOK(row map[string]any) bool { return boolOf(row["ok"]) }

// RowEvidence is a cleanup row's evidence text.
func RowEvidence(row map[string]any) string { return pyjson.Str(row["evidence"]) }

// CleanupRowKind names the row for the CLI's leftover summary.
func CleanupRowKind(row map[string]any) string { return pyjson.Str(row["id"]) }

// ReleaseLedgerLeases releases every lease row the ledger holds. slotsPath
// is the same file the run leased from; when it is empty or unreadable no
// store exists to release against and every lease row reports the skip, so
// `trials cleanup` can never claim a release it did not make. A lease the
// store no longer knows (already released or taken over) counts as gone.
func ReleaseLedgerLeases(slotsPath string, ledger *Ledger) []map[string]any {
	rows := ledger.Slots()
	if len(rows) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(rows))
	if strings.TrimSpace(slotsPath) == "" {
		for _, r := range rows {
			out = append(out, map[string]any{"id": "lease_released", "ok": false,
				"value":    leaseRowValue(r),
				"evidence": "no slots file: lease not released, expires on its own"})
		}
		return out
	}
	cfg, err := slots.Load(slotsPath)
	if err != nil {
		for _, r := range rows {
			out = append(out, map[string]any{"id": "lease_released", "ok": false,
				"value": leaseRowValue(r), "evidence": "slots file unreadable: " + err.Error()})
		}
		return out
	}
	store := slots.NewStore(cfg, slotsPath)
	for _, r := range rows {
		server, _ := r["server"].(string)
		slot, _ := r["slot"].(string)
		holder, _ := r["holder"].(string)
		leaseID, _ := r["lease_id"].(string)
		if server == "" || slot == "" || holder == "" || leaseID == "" {
			out = append(out, map[string]any{"id": "lease_released", "ok": false,
				"value": leaseRowValue(r), "evidence": "ledger lease row incomplete: skipped"})
			continue
		}
		if _, rerr := store.Release(server, slot, holder, leaseID, false); rerr != nil {
			if cur, gerr := store.Get(server, slot); gerr == nil && cur == nil {
				out = append(out, map[string]any{"id": "lease_released", "ok": true,
					"value": leaseRowValue(r), "evidence": "already released"})
				continue
			}
			out = append(out, map[string]any{"id": "lease_released", "ok": false,
				"value": leaseRowValue(r), "evidence": "release: " + rerr.Error()})
			continue
		}
		out = append(out, map[string]any{"id": "lease_released", "ok": true,
			"value": leaseRowValue(r), "evidence": "lease released"})
	}
	return out
}

func leaseRowValue(r map[string]any) string {
	server, _ := r["server"].(string)
	slot, _ := r["slot"].(string)
	holder, _ := r["holder"].(string)
	if server == "" && slot == "" {
		return pyjson.Str(r["ledger"])
	}
	return server + "/" + slot + " (" + holder + ")"
}
