package main

// The run's report: a markdown table for a person and the same data as JSON beside it. It is written even in
// --dry-run, so an acceptance run leaves its numbers behind without touching the plan.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type report struct {
	Plan         string           `json:"plan"`
	Map          uint32           `json:"map"`
	SourceCommit string           `json:"source_commit"`
	DryRun       bool             `json:"dry_run"`
	RouteFiles   []string         `json:"route_files"`
	RouteRows    int              `json:"route_rows"`
	Seq          string           `json:"seq,omitempty"`
	TacticsPath  string           `json:"tactics_file,omitempty"`
	TacticsMobs  int              `json:"tactics_mobs,omitempty"`
	Chain        chainSummary     `json:"chain"`
	SpawnAudit   spawnAuditReport `json:"spawn_audit"`
	Legs         []legReport      `json:"legs"`
	Tactics      tacticsMerge     `json:"tactics"`
	Provenance   provenanceReport `json:"provenance"`
	Commands     []string         `json:"commands"`
}

// summary is the one line the tool prints to stdout.
func (r *report) summary() string {
	kept, swapped, flagged, unchecked := 0, 0, 0, 0
	for _, l := range r.Legs {
		switch {
		case strings.HasPrefix(l.Source, "Karrz"):
			swapped++
		case strings.Contains(l.Source, "do not walk"):
			flagged++
		case strings.Contains(l.Source, "not walked"), strings.HasPrefix(l.Source, "unchecked"):
			unchecked++
		default:
			kept++
		}
	}
	return fmt.Sprintf("%s (map %d): %d legs, %d kept ours, %d Karrz, %d flagged, %d not walked; %d units dropped, %d rows for a hand re-anchor, %d tactics entries added",
		r.Plan, r.Map, len(r.Legs), kept, swapped, flagged, unchecked,
		countDropped(r.SpawnAudit.Dropped), len(r.SpawnAudit.Reanchor), countTactics(r.Tactics))
}

func countDropped(ds []unitDrop) int {
	n := 0
	for _, d := range ds {
		n += d.Count
	}
	return n
}

func countTactics(t tacticsMerge) int {
	n := len(t.CCPriority) + len(t.KillFirst) + len(t.Fleers)
	for _, b := range t.Boss {
		n += len(b.Added)
	}
	return n
}

// reportJSONPath is the JSON report beside a markdown one.
func reportJSONPath(md string) string {
	return strings.TrimSuffix(md, filepath.Ext(md)) + ".json"
}

// writeReport writes the markdown (and the .json beside it).
func writeReport(path string, r *report) error {
	jp := reportJSONPath(path)
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	// The JSON first: a failure there must not leave a report that claims a run whose JSON is missing.
	if err := os.WriteFile(jp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.WriteFile(path, markdownReport(r), 0o644)
}

func markdownReport(r *report) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# karrzimport report: %s (map %d)\n\n", r.Plan, r.Map)
	fmt.Fprintf(&b, "- source commit: %s\n", r.SourceCommit)
	fmt.Fprintf(&b, "- routes: %s (%d rows)\n", strings.Join(r.RouteFiles, ", "), r.RouteRows)
	if r.Seq != "" {
		fmt.Fprintf(&b, "- seq range: %s\n", r.Seq)
	}
	if r.TacticsPath != "" {
		fmt.Fprintf(&b, "- tactics: %s (%d mobs)\n", r.TacticsPath, r.TacticsMobs)
	}
	if r.DryRun {
		fmt.Fprintf(&b, "- dry run: the plan was not written\n")
	}
	fmt.Fprintf(&b, "- chain: %d crumbs, %d component(s), walk checked: %v\n", r.Chain.Crumbs, r.Chain.Components, r.Chain.WalkChecked)
	for _, n := range r.Chain.Notes {
		fmt.Fprintf(&b, "  - %s\n", n)
	}

	fmt.Fprintf(&b, "\n## Legs\n\n| leg | name | walk | crumbs used | our hops | his hops |\n|---|---|---|---|---|---|\n")
	for _, l := range r.Legs {
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s |\n", l.Index, l.Name, l.Source,
			crumbText(l.CrumbSeqs, l.CrumbNote), hopText(l.OurPlanned, l.OurOK, l.OurIssue), hopText(l.HisPlanned, l.HisOK, l.HisIssue))
	}
	for _, l := range r.Legs {
		if l.Reason != "" {
			fmt.Fprintf(&b, "\n- leg %d (%s): %s\n", l.Index, l.Name, l.Reason)
		}
	}

	fmt.Fprintf(&b, "\n## Crumbs dropped\n\n")
	if len(r.Chain.Dropped) == 0 {
		fmt.Fprintf(&b, "none\n")
	} else {
		for _, d := range r.Chain.Dropped {
			fmt.Fprintf(&b, "- seq %d: %.1f yd above its floor (z %.2f, floor %.2f)\n", d.Seq, d.Above, d.Z, d.FloorZ)
		}
	}
	walked, failed := 0, 0
	for _, h := range r.Chain.Hops {
		if h.OK {
			walked++
		} else {
			failed++
		}
	}
	fmt.Fprintf(&b, "\nHop check: %d walked, %d failed.\n", walked, failed)
	for _, h := range r.Chain.Hops {
		if !h.OK {
			fmt.Fprintf(&b, "- seq %d -> %d: walk:%s%s\n", h.FromSeq, h.ToSeq, h.Kind, reasonSuffix(h.Reason))
		}
	}

	fmt.Fprintf(&b, "\n## Units dropped (Turtle-only)\n\n")
	if r.SpawnAudit.Skipped {
		fmt.Fprintf(&b, "%s\n", r.SpawnAudit.Reason)
	} else if len(r.SpawnAudit.Dropped) == 0 {
		fmt.Fprintf(&b, "none\n")
	} else {
		fmt.Fprintf(&b, "| entry | units | legs |\n|---|---|---|\n")
		for _, d := range r.SpawnAudit.Dropped {
			fmt.Fprintf(&b, "| %d | %d | %s |\n", d.Entry, d.Count, strings.Join(d.Legs, ", "))
		}
	}
	for _, n := range r.SpawnAudit.Notes {
		fmt.Fprintf(&b, "\n- %s\n", n)
	}

	fmt.Fprintf(&b, "\n## Rows for a hand re-anchor\n\n")
	if r.SpawnAudit.Skipped {
		fmt.Fprintf(&b, "%s\n", r.SpawnAudit.Reason)
	} else if len(r.SpawnAudit.Reanchor) == 0 {
		fmt.Fprintf(&b, "none\n")
	} else {
		fmt.Fprintf(&b, "| entry | leg | row | nearest spawn |\n|---|---|---|---|\n")
		for _, row := range r.SpawnAudit.Reanchor {
			part := row.Part
			if row.Group > 0 {
				part = fmt.Sprintf("pull group %d", row.Group)
			}
			fmt.Fprintf(&b, "| %d | %s | %s | %.1f yd |\n", row.Entry, row.Leg, part, row.Yd)
		}
	}

	fmt.Fprintf(&b, "\n## Tactics added\n\n")
	fmt.Fprintf(&b, "- cc_priority: %s\n", entryText(r.Tactics.CCPriority))
	fmt.Fprintf(&b, "- kill_first: %s\n", entryText(r.Tactics.KillFirst))
	fmt.Fprintf(&b, "- fleers: %s\n", entryText(r.Tactics.Fleers))
	for _, bt := range r.Tactics.Boss {
		fmt.Fprintf(&b, "- leg %d boss %d tactics.kill_first: %s\n", bt.Leg, bt.Boss, entryText(bt.Added))
	}
	if len(r.Tactics.Skipped) > 0 {
		fmt.Fprintf(&b, "\nSkipped:\n\n")
		for _, s := range r.Tactics.Skipped {
			fmt.Fprintf(&b, "- %d in %s: %s\n", s.Entry, s.List, s.Reason)
		}
	}
	if r.Tactics.Credit != "" {
		fmt.Fprintf(&b, "\n%s.\n", r.Tactics.Credit)
	}

	if r.Provenance.Note == "" {
		fmt.Fprintf(&b, "\n## Provenance note\n\nnone (this run derived no plan data)\n")
	} else {
		fmt.Fprintf(&b, "\n## Provenance note\n\n%s\n", r.Provenance.Note)
	}
	fmt.Fprintf(&b, "\n## Next commands\n\n```sh\n")
	for _, c := range r.Commands {
		fmt.Fprintf(&b, "%s\n", c)
	}
	fmt.Fprintf(&b, "```\n")
	return b.Bytes()
}

// crumbText names the crumbs a leg's walk carries: the exact ids this run wrote, or the endpoints an earlier import's
// note names (a retained leg has no exact ids to count).
func crumbText(seqs []int, note string) string {
	if len(seqs) > 0 {
		return fmt.Sprintf("%d (seq %d-%d)", len(seqs), seqs[0], seqs[len(seqs)-1])
	}
	if note != "" {
		return "earlier import (" + note + ")"
	}
	return "-"
}

func hopText(planned int, ok bool, issue string) string {
	if issue != "" {
		return fmt.Sprintf("%d failed: %s", planned, issue)
	}
	if planned == 0 && ok {
		return "0 (stands at the start)"
	}
	if ok {
		return fmt.Sprintf("%d ok", planned)
	}
	return fmt.Sprintf("%d not judged", planned)
}

func entryText(es []uint32) string {
	if len(es) == 0 {
		return "none"
	}
	ss := make([]string, 0, len(es))
	for _, e := range es {
		ss = append(ss, fmt.Sprint(e))
	}
	return strings.Join(ss, ", ")
}
