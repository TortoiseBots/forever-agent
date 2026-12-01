package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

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
		// The journals are keyed by --server; the daemon serves the server in its own slot.json. Live reads from
		// another server would mark this server's journal instances worn, bagged or absent from the wrong realm,
		// so a mismatch is refused before any read.
		if !strings.EqualFold(c.manifest.Server, *server) {
			fmt.Fprintf(stderr, "trials leftovers: the serve dir serves server %q, the records are keyed by %q; pass the same --server\n",
				c.manifest.Server, *server)
			return exitUsage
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
	var incompleteErrs []error
	for _, name := range names {
		got, err := live.ListLeftovers(ctx, name, opts)
		if err != nil {
			fmt.Fprintf(stderr, "trials leftovers: %v\n", err)
			incompleteErrs = append(incompleteErrs, err)
			continue
		}
		rows = append(rows, got...)
	}
	incomplete := len(incompleteErrs)
	if *asJSON {
		out := map[string]any{"rows": rows, "notes": notes}
		if incomplete > 0 {
			out["incomplete"] = true
		}
		raw, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "trials leftovers: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(raw))
	} else {
		// A partial listing is never a clean-up list: the header and the failed characters' status lines stand in
		// for the normal summary, so a reader cannot take the rows above them for "what is left".
		if incomplete > 0 {
			fmt.Fprintln(stdout, "INCOMPLETE: do not clean up from this listing")
			for _, err := range incompleteErrs {
				fmt.Fprintf(stdout, "leftovers: INCOMPLETE: %v\n", err)
			}
		}
		for _, note := range notes {
			fmt.Fprintln(stdout, "leftovers: "+note)
		}
		for _, row := range rows {
			fmt.Fprintln(stdout, live.LeftoverLine(row))
		}
		if incomplete == 0 {
			fmt.Fprintf(stdout, "leftovers: %d character(s), %d row(s)\n", len(names), len(rows))
		}
	}
	if incomplete > 0 {
		fmt.Fprintf(stderr, "leftovers: INCOMPLETE: %d character(s) could not be listed; do not clean from this listing\n",
			incomplete)
		return 1
	}
	return exitOK
}
