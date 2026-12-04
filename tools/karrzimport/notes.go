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

// routeUnusedNote follows the credit when a run walked and judged the source's route but kept every leg's own walk:
// the note then names the tactics lists it took, not a route point it did not.
const routeUnusedNote = " His route rows were walked and judged; no route point was used (every leg keeps our own walk)."

// provenanceNote is the note text for one run's inputs. subjects say what the run derived ("route points" only when
// a leg's walk was replaced by the source's crumbs, "tactics lists" only with --tactics), so the note never claims a
// conversion the run did not make.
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

// routePointsTaken says this run replaced a leg's walk with the source's crumbs (a leg that already carried the note
// is proven from the plan's own note, not counted as this run's work).
func routePointsTaken(legs []legReport) bool {
	for _, lr := range legs {
		if lr.Replaced {
			return true
		}
	}
	return false
}

// planRouteWalkNote says the plan already carries the source's crumbs: a leg's walk note still names them.
func planRouteWalkNote(p *dungeon.Plan) bool {
	for i := range p.Legs {
		if strings.HasPrefix(legWalkNote(&p.Legs[i]), "walk: Karrz ") {
			return true
		}
	}
	return false
}

// provenanceNoteOf is the plan's current provenance note, or "".
func provenanceNoteOf(p *dungeon.Plan) string {
	for _, n := range p.Notes {
		if strings.Contains(n, sourceNoteMarker) {
			return n
		}
	}
	return ""
}

// retainedRouteCredit pulls an earlier note's credit out: the files and commit between the marker and the licence.
func retainedRouteCredit(old string) (files, commit string, ok bool) {
	i := strings.Index(old, sourceNoteMarker)
	if i < 0 {
		return "", "", false
	}
	rest := old[i+len(sourceNoteMarker):]
	j := strings.Index(rest, "), GPL-2.0")
	if j < 0 {
		return "", "", false
	}
	inner := rest[:j]
	k := strings.LastIndex(inner, ", commit ")
	if k < 0 {
		return "", "", false
	}
	return inner[:k], inner[k+len(", commit "):], true
}

// provenanceText is the note one run writes. routesUsed says this run wrote a crumb; priorCrumbs says the plan already
// carried one before the walk (legWalk keeps that leg's note, so a rerun cannot silently drop the credit). A retained
// crumb set keeps its earlier import's files and commit, not this run's, so a rerun with another route selection
// cannot relabel points it did not make; when this run also replaces another leg, both credits are written. It returns
// false when the run derived nothing, and the plan's notes are then left alone.
func provenanceText(c *config, legs []legReport, priorCrumbs bool, old string) (string, bool) {
	routesUsed := routePointsTaken(legs)
	var subjects, files []string
	if c.mmapsDir != "" && routesUsed {
		subjects = append(subjects, "route points")
		files = append(files, baseNames(c.routeFiles)...)
	}
	if c.tacticsPath != "" {
		subjects = append(subjects, "tactics lists")
		files = append(files, baseName(c.tacticsPath))
	}
	out := ""
	if len(subjects) > 0 {
		out = provenanceNote(subjects, files, c.sourceCommit)
	}
	switch {
	case routesUsed && priorCrumbs:
		// Some legs kept an earlier import's points while this run replaced others: both sources stay credited, the
		// retained one first so the marker still parses on the next rerun.
		out = joinNotes(retainedRouteNote(old), out)
	case priorCrumbs && !routesUsed:
		// The plan's points came from an earlier import: credit that import, first, so the marker parses on the next
		// rerun and the earlier files and commit stay with the points even when this run's route input differs.
		out = joinNotes(retainedRouteNote(old), out)
	case c.mmapsDir != "" && !routesUsed && out != "":
		out += routeUnusedNote
	}
	return out, out != ""
}

// retainedRouteNote credits the route points an earlier import left in the plan, under that import's own files and
// commit (the plan's note is the only place the commit survives a rerun).
func retainedRouteNote(old string) string {
	if f, commit, ok := retainedRouteCredit(old); ok {
		return strings.TrimSuffix(provenanceNote([]string{"route points"}, []string{f}, commit), ".") +
			" (retained from an earlier import)."
	}
	return strings.TrimSuffix(provenanceNote([]string{"route points"}, []string{"the earlier import"}, "not recorded"), ".") +
		" (retained from an earlier import)."
}

// joinNotes adds a sentence to a note, or starts the note with it.
func joinNotes(note, sentence string) string {
	if note == "" {
		return sentence
	}
	return note + " " + sentence
}

// setProvenance replaces the note in place, or appends it; any extra copies are removed. routesUnused says the run
// judged the route and took no crumb from it, and the note then says so. It reports the note and whether the plan
// changed. A run that derived nothing leaves the plan's notes alone (the tests use this form).
func setProvenance(p *dungeon.Plan, subjects, files []string, commit string, routesUnused bool) provenanceReport {
	if len(subjects) == 0 {
		return provenanceReport{}
	}
	want := provenanceNote(subjects, files, commit)
	if routesUnused {
		want += routeUnusedNote
	}
	return setProvenanceNote(p, want)
}

// setProvenanceNote replaces the plan's provenance note with want, or appends it; any extra copies are removed.
func setProvenanceNote(p *dungeon.Plan, want string) provenanceReport {
	if want == "" {
		return provenanceReport{}
	}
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
