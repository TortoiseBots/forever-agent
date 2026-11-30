package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
	"github.com/pjerra/forever-agent/internal/trials/live"
)

// trialsLeftoversCmd implements `trials leftovers`: a READ-ONLY listing of the
// bench items one or more bench characters still hold, from the bench's own
// records and, when a serve is given, from the serve's inventory dump, the
// module's worn-slot read and its carried counts. It changes nothing on the
// server.
func trialsLeftoversCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("trials leftovers", flag.ContinueOnError)
	fs.SetOutput(stderr)
	slotsPath := fs.String("slots", "", "slots file (the default set is its bench characters)")
	server := fs.String("server", "", "server name the records are keyed by (required)")
	dir := fs.String("dir", "", "serve dir to read live (its own character's inventory, worn gear and carried counts)")
	stateDir := fs.String("state-dir", "", "directory of the bench records (default: the arena state dir)")
	asJSON := fs.Bool("json", false, "write the rows as JSON")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	if *server == "" {
		fmt.Fprintln(stderr, "trials leftovers: --server is required")
		return exitUsage
	}
	opts := live.LeftoverOptions{Server: *server, StateDir: *stateDir}
	var sf *live.SlotsFile
	if *slotsPath != "" {
		loaded, err := live.LoadSlotsFile(*slotsPath)
		if err != nil {
			fmt.Fprintf(stderr, "trials leftovers: %v\n", err)
			return 1
		}
		sf = loaded
	}
	names := live.LeftoverNames(sf, *server, fs.Args())
	if len(names) == 0 {
		fmt.Fprintln(stderr, "trials leftovers: no character named and no slots file to name one")
		return exitUsage
	}
	notes := []string{}
	if *dir != "" {
		c, err := openSlotClient(*dir)
		if err != nil {
			fmt.Fprintf(stderr, "trials leftovers: %v\n", err)
			return 1
		}
		client := live.NewClient(slotRPC{c})
		if st, serr := client.StatusOf(ctx); serr == nil {
			opts.Self = st.Character
		}
		opts.Client = client
		opts.TB = tbcmd.NewClient(live.NewTBRunner(client))
	}
	if opts.Client == nil && *stateDir != "" && !live.LeftoverDirExists(*stateDir) {
		notes = append(notes, "the state directory "+*stateDir+" does not exist")
	}
	var rows []live.LeftoverRow
	unreadable := 0
	for _, name := range names {
		got, err := live.ListLeftovers(ctx, name, opts)
		if err != nil {
			fmt.Fprintf(stderr, "trials leftovers: %v\n", err)
			unreadable++
			continue
		}
		rows = append(rows, got...)
	}
	if *asJSON {
		raw, err := json.MarshalIndent(map[string]any{"rows": rows, "notes": notes}, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "trials leftovers: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(raw))
	} else {
		for _, note := range notes {
			fmt.Fprintln(stdout, "leftovers: "+note)
		}
		for _, row := range rows {
			fmt.Fprintln(stdout, live.LeftoverLine(row))
		}
		fmt.Fprintf(stdout, "leftovers: %d character(s), %d row(s)\n", len(names)-unreadable, len(rows))
	}
	if unreadable > 0 {
		return 1
	}
	return exitOK
}
