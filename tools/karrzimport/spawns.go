package main

// The spawn audit: what the plan names that a ForeverCore server does not have.
//
// The module matches each exported unit row to a free spawn of its entry within 15 yd (5 yd is the matched band). A
// plan entry with no spawn of itself on the map is Turtle-only content and leaves its pull group; a group left empty
// goes; a boss with no spawn loses his boss. Nothing is moved: a row whose entry has spawns but none within 15 yd of
// the row's point is listed for a hand re-anchor, never nudged by a tool.

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/worldspawn"
)

// planNearYd is the module's plan match radius (the 15 yd "near" band; 5 yd is "matched").
const planNearYd = 15.0

// spawnIndex is the map's creature spawns by entry.
type spawnIndex struct {
	byEntry map[uint32][]dungeon.Point
}

func newSpawnIndex(w *worldspawn.World) *spawnIndex {
	s := &spawnIndex{byEntry: map[uint32][]dungeon.Point{}}
	for _, sp := range w.Spawns {
		s.byEntry[sp.Entry] = append(s.byEntry[sp.Entry], sp.Pos)
	}
	return s
}

func (s *spawnIndex) has(entry uint32) bool { return len(s.byEntry[entry]) > 0 }

// nearest reports the distance from at to the nearest spawn of entry; ok is false when the entry has none.
func (s *spawnIndex) nearest(entry uint32, at dungeon.Point) (float64, bool) {
	spawns, ok := s.byEntry[entry]
	if !ok || len(spawns) == 0 {
		return 0, false
	}
	best := dist3(at, spawns[0])
	for _, p := range spawns[1:] {
		if d := dist3(at, p); d < best {
			best = d
		}
	}
	return best, true
}

// loadSpawns reads --spawns: a ForeverCore world export folder (one map's files, a root of map<N> folders, or the
// folder itself) or the thin TSV spawn list plan-check takes.
func loadSpawns(spec string, mapID uint32) (*worldspawn.World, error) {
	st, err := os.Stat(spec)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		w, _, err := worldspawn.LoadForeverSpawns(spec, mapID)
		return w, err
	}
	mapDir := filepath.Join(spec, fmt.Sprintf("map%d", mapID))
	dir := ""
	switch {
	case hasCreatures(mapDir):
		dir = mapDir
	case hasCreatures(spec):
		dir = spec
	default:
		return nil, fmt.Errorf("no map-%d world export in %s (looked for %s and %s)",
			mapID, spec, filepath.Join(mapDir, "creatures.tsv"), filepath.Join(spec, "creatures.tsv"))
	}
	w, _, err := worldspawn.LoadForeverDB(dir, mapID)
	return w, err
}

func hasCreatures(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, "creatures.tsv"))
	return err == nil && !st.IsDir()
}

// spawnAudit is what the audit found and changed.
type spawnAudit struct {
	index  *spawnIndex
	report spawnAuditReport
}

type spawnAuditReport struct {
	Skipped  bool
	Reason   string
	Dropped  []unitDrop
	Reanchor []reanchorRow
	Notes    []string
}

type unitDrop struct {
	Entry uint32
	Count int
	Legs  []string
}

type reanchorRow struct {
	Entry uint32
	Leg   string
	Group int    // 1-based pull group; 0 for a boss
	Part  string // "pull group 3" or "boss"
	Yd    float64
}

// auditSpawns drops what a ForeverCore server does not have and lists what a hand must re-anchor. sums is the set of
// summoned entries (nil: none known); a summon has no spawn by design and is never dropped. With no spawn index the
// audit is skipped and the plan is left as it is.
func auditSpawns(p *dungeon.Plan, w *worldspawn.World, sums map[uint32]bool) spawnAudit {
	audit := spawnAudit{}
	if w == nil {
		audit.report = spawnAuditReport{Skipped: true, Reason: "no --spawns: the spawn audit is skipped"}
		return audit
	}
	idx := newSpawnIndex(w)
	audit.index = idx
	var dropped []unitDrop
	dropIndex := map[uint32]int{}

	dropEntry := func(e uint32, leg string) {
		i, ok := dropIndex[e]
		if !ok {
			dropIndex[e] = len(dropped)
			dropped = append(dropped, unitDrop{Entry: e, Count: 1, Legs: []string{leg}})
			return
		}
		dropped[i].Count++
		if !containsString(dropped[i].Legs, leg) {
			dropped[i].Legs = append(dropped[i].Legs, leg)
		}
	}

	for li := range p.Legs {
		l := &p.Legs[li]
		name := legName(l, li)
		kept := l.PullGroups[:0]
		for gi, g := range l.PullGroups {
			var entries []uint32
			for _, e := range g.Entries {
				if !idx.has(e) && !sums[e] {
					dropEntry(e, name)
					continue
				}
				entries = append(entries, e)
			}
			g.Entries = entries
			if pullEmpty(g) {
				audit.report.Notes = append(audit.report.Notes,
					fmt.Sprintf("leg %d (%s): pull group %d was removed (all of its entries have no spawn on the map)", li, name, gi+1))
				continue
			}
			kept = append(kept, g)
			audit.report.Reanchor = append(audit.report.Reanchor, reanchorGroups(name, gi+1, g, idx)...)
		}
		l.PullGroups = kept
		if b := l.Boss; b != nil {
			if !idx.has(b.Entry) && !sums[b.Entry] && b.NoSpawn == "" {
				dropEntry(b.Entry, name)
				audit.report.Notes = append(audit.report.Notes,
					fmt.Sprintf("leg %d (%s): boss %d has no spawn on the map and the plan does not say no_spawn: the boss was removed", li, name, b.Entry))
				l.Boss = nil
				continue
			}
			if b.NoSpawn != "" {
				audit.report.Notes = append(audit.report.Notes,
					fmt.Sprintf("leg %d (%s): boss %d has no_spawn, so it was kept", li, name, b.Entry))
			}
			if b.NoSpawn == "" {
				if d, ok := idx.nearest(b.Entry, b.Position); ok && d > planNearYd {
					audit.report.Reanchor = append(audit.report.Reanchor, reanchorRow{
						Entry: b.Entry, Leg: name, Part: "boss", Yd: d})
				}
			}
			for _, e := range b.First {
				if d, ok := idx.nearest(e, b.Position); ok && d > planNearYd {
					audit.report.Reanchor = append(audit.report.Reanchor, reanchorRow{
						Entry: e, Leg: name, Part: "boss first add", Yd: d})
				}
			}
		}
	}

	// A leg left with nothing but its `to` moves that `to` into the next leg's start. The walk rule is the driver's
	// own: the next leg starts where the previous one ended.
	for li := 0; li < len(p.Legs); li++ {
		l := &p.Legs[li]
		if !legEmpty(l) || li == len(p.Legs)-1 {
			continue
		}
		next := &p.Legs[li+1]
		next.Via = append([]dungeon.Waypoint{{Point: l.To}}, next.Via...)
		audit.report.Notes = append(audit.report.Notes,
			fmt.Sprintf("leg %d (%s): left with nothing; its to moved into leg %d's via front", li, legName(l, li), li+1))
		p.Legs = append(p.Legs[:li], p.Legs[li+1:]...)
		li--
	}

	audit.report.Dropped = dropped
	return audit
}

// reanchorGroups lists the rows of one pull group whose entry has spawns on the map but none within planNearYd of the
// row's point. The pairing is the exported rows' own: entry k stands at position min(k, last).
func reanchorGroups(name string, group int, g dungeon.PullGroup, idx *spawnIndex) []reanchorRow {
	var out []reanchorRow
	if len(g.Entries) == 0 || len(g.Positions) == 0 {
		return nil
	}
	n := len(g.Entries)
	if len(g.Positions) > n {
		n = len(g.Positions)
	}
	for k := 0; k < n; k++ {
		entry := g.Entries[min(k, len(g.Entries)-1)]
		at := g.Positions[min(k, len(g.Positions)-1)]
		d, ok := idx.nearest(entry, at)
		if !ok || d <= planNearYd {
			continue
		}
		out = append(out, reanchorRow{Entry: entry, Leg: name, Group: group, Part: "pull group", Yd: d})
	}
	return out
}

// pullEmpty says a pull group has nothing left to pull: no entries of its own and no hold entries. A hold carries a
// scripted event the tool must not touch, so it keeps its group even when the group's own entries were dropped.
func pullEmpty(g dungeon.PullGroup) bool {
	return len(g.Entries) == 0 && (g.Hold == nil || len(g.Hold.Entries) == 0)
}

// legEmpty says the leg carries nothing but its `to`: no walk points, pulls, steps, boss, leave row, skip, optional
// item or note. Anything else is content the tool must not drop.
func legEmpty(l *dungeon.Leg) bool {
	return len(l.Via) == 0 && len(l.PullGroups) == 0 && len(l.Steps) == 0 &&
		len(l.AfterBoss) == 0 && l.Boss == nil && len(l.Leave) == 0 && len(l.Skip) == 0 &&
		len(l.LeftoverEntries) == 0 && l.Optional == nil && len(l.Notes) == 0
}

func legName(l *dungeon.Leg, i int) string {
	if l.Name != "" {
		return l.Name
	}
	return fmt.Sprintf("leg %d", i)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
