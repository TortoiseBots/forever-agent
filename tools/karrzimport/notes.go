package main

// Provenance in the plan itself: one plan-level note that names the source files and commit, replaced (never
// duplicated) on a re-run, and exactly one walk note per leg.

import (
	"fmt"
	"strings"

	"github.com/pjerra/forever-agent/internal/dungeon"
)

// sourceNoteMarker sits in the one plan-level note and finds an earlier run's note to replace, whichever subjects
// that run derived. The text after it changes only when the inputs or the commit do.
const sourceNoteMarker = "derived from Karrz's ForeverCore forever-bots ("

// provenanceNote is the note text for one run's inputs. subjects say what the run derived ("route points" only with
// --mmaps, "tactics lists" only with --tactics), so the note never claims a conversion the run did not make.
func provenanceNote(subjects, files []string, commit string) string {
	return noteSubjects(subjects) + " " + sourceNoteMarker + strings.Join(files, ", ") + ", commit " + commit +
		"), GPL-2.0, used with permission."
}

// noteSubjects starts the note: "Route points and tactics lists", "Tactics lists".
func noteSubjects(subjects []string) string {
	out := strings.Join(subjects, " and ")
	if out == "" {
		return ""
	}
	return strings.ToUpper(out[:1]) + out[1:]
}

// setProvenance replaces the note in place, or appends it; any extra copies are removed. It reports the note and
// whether the plan changed. A run that derived nothing (no subjects) leaves the plan's notes alone.
func setProvenance(p *dungeon.Plan, subjects, files []string, commit string) provenanceReport {
	if len(subjects) == 0 {
		return provenanceReport{}
	}
	want := provenanceNote(subjects, files, commit)
	rep := provenanceReport{Note: want}
	found := false
	kept := p.Notes[:0]
	for _, n := range p.Notes {
		if strings.Contains(n, sourceNoteMarker) {
			if !found {
				found = true
				if n != want {
					n = want
					rep.Changed = true
				}
				kept = append(kept, n)
				continue
			}
			rep.Changed = true
			continue // a second copy is never kept
		}
		kept = append(kept, n)
	}
	p.Notes = kept
	if !found {
		p.Notes = append(p.Notes, want)
		rep.Changed, rep.Added = true, true
	}
	return rep
}

// setLegWalkNote replaces the leg's one walk note, keeping its place in the notes. A leg that has none gets the note
// appended.
func setLegWalkNote(l *dungeon.Leg, note string) {
	kept := l.Notes[:0]
	found := false
	for _, n := range l.Notes {
		if strings.HasPrefix(n, "walk: ") {
			if !found {
				kept = append(kept, note)
				found = true
			}
			continue
		}
		kept = append(kept, n)
	}
	if !found {
		kept = append(kept, note)
	}
	l.Notes = kept
}

type provenanceReport struct {
	Note    string
	Changed bool
	Added   bool
}

// nextCommands are the commands a reader runs after a dry-run or a conversion, in order.
func nextCommands(p *dungeon.Plan, c *config) []string {
	mmaps := c.mmapsDir
	if mmaps == "" {
		mmaps = "<mmaps>"
	}
	spawns := c.spawnsPath
	if spawns == "" {
		spawns = "<export>"
	}
	name := p.Name
	return []string{
		fmt.Sprintf("forever-agent plan-export --forever --mmaps %s --spawns %s --out <migrations> %s", mmaps, spawns, name),
		fmt.Sprintf("forever-agent plan-check --forever --mmaps %s --spawns %s %s", mmaps, spawns, name),
		fmt.Sprintf("forever-agent plan-scout --forever %s --mmaps %s --spawns %s --out <report-dir>", name, mmaps, spawns),
	}
}
