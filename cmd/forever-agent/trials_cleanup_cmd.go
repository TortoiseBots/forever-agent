package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/pjerra/forever-agent/internal/trials/live"
)

// trialsCleanupCmd implements `trials cleanup`: list the summons an earlier
// run left in the run's ledger (guid, entry, last seen) and read each one, then
// release the slot leases the ledger holds. A creature guid is only unique
// within one server uptime, so an earlier run's summon is killed only when its
// row carries the realm start time that run read, the realm's start time now
// is the same, the live unit's entry is the ledgered one and the unit is alive;
// the kill goes through the guard like any other. Any other summon that is
// still alive or unread (an old ledger with no stamp, a restarted realm, an
// entry mismatch, no serve) is only listed, and the exit is non-zero. A lease
// row the store no longer knows is already gone; a failed release is a
// leftover row, never silent.
func trialsCleanupCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("trials cleanup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	slotsPath := fs.String("slots", "", "slots file (only needed to release leases)")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	pos := fs.Args()
	if len(pos) != 1 {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	runDir, err := filepath.Abs(pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "trials cleanup: %v\n", err)
		return exitUsage
	}
	ledger := live.NewLedger(filepath.Join(runDir, "ledger.jsonl"))
	rows, err := live.CleanupRun(context.Background(), runDir, ledger, openSlotForCleanup, 10*time.Second)
	if err != nil {
		fmt.Fprintf(stderr, "trials cleanup: %v\n", err)
		return 1
	}
	rows = append(rows, live.ReleaseLedgerLeases(*slotsPath, ledger)...)
	leftovers := 0
	failed := 0
	for _, row := range rows {
		if !live.RowOK(row) {
			if live.CleanupRowKind(row) == "lease_released" {
				failed++
			}
			leftovers++
		}
	}
	fmt.Fprintf(stdout, "cleanup %s: %d rows, %d leftovers\n", pos[0], len(rows), leftovers)
	for _, row := range rows {
		if live.CleanupRowKind(row) == "mobs_dead" {
			fmt.Fprintf(stdout, "  %s\n", live.RowEvidence(row))
		}
	}
	if summons := leftoverSummons(rows); summons > 0 {
		fmt.Fprintf(stderr, "cleanup %s: %d summon(s) of an earlier run still alive or unread; cleanup kills one only when its realm uptime, entry and liveness are proved (a guid may belong to a world creature now), so these were not touched: clear them by hand, see the rows above\n", pos[0], summons)
	}
	if failed > 0 {
		fmt.Fprintf(stderr, "cleanup %s: %d lease releases failed; leases stay until expiry (reap them or pass the slots file)\n", pos[0], failed)
	}
	if leftovers > 0 {
		return 1
	}
	return exitOK
}

// openSlotForCleanup opens a serve dir for cleanup; a missing serve is not
// fatal: its rows report the skip.
func openSlotForCleanup(dir string) (live.RPC, error) {
	c, err := openSlotClient(dir)
	if err != nil {
		return nil, err
	}
	return slotRPC{c}, nil
}

// leftoverSummons counts the summon rows that are not proved gone.
func leftoverSummons(rows []map[string]any) int {
	n := 0
	for _, row := range rows {
		if live.CleanupRowKind(row) == "mobs_dead" && !live.RowOK(row) {
			n++
		}
	}
	return n
}
