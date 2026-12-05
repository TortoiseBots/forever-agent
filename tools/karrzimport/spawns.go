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
	"github.com/pjerra/forever-agent/internal/planexport"
	"github.com/pjerra/forever-agent/internal/worldspawn"
)

// planNearYd is the module's plan match radius (the 15 yd "near" band; 5 yd is "matched").
const planNearYd = 15.0

// firstAddNearYd is how far a boss.first row's nearest spawn may stand from the boss's point before the row is listed
// for a hand re-anchor. The plan match's 15 yd judges a pack or boss row, which carries its own point; a first add has
// none (its row stands at the boss's point) and the reader searches wider there, so this is the boss's default radius
// plus the 5 yd slack plan-probe searches a first-add row with.
const firstAddNearYd = planexport.DefaultBossRad + 5

// foreverServer is the key PullGroup.AltEntries uses for the server this audit reads spawns from: the same name
// plan-export's ServerForever and the driver's pg.EntriesFor("forever") take.
const foreverServer = "forever"

// spawnEntry is the entry a ForeverCore map and driver see for a plan entry: the plan's own entry, or the group's
// alt_entries["forever"] entry when it names one (PullGroup.EntriesFor's rule: same order, same length). A boss carries
// no alt_entries, so its own entry is the map's.
func spawnEntry(g *dungeon.PullGroup, e uint32) uint32 {
	if g == nil || len(g.AltEntries) == 0 {
		return e
	}
	if v := g.AltEntries[foreverServer][e]; v != 0 {
		return v
	}
	return e
}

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
	// folded maps a leg's (post-fold) index to the `to` points of the legs removed before it, in order. The walk pass
	// must never replace them: they are what remains of those legs.
	folded map[int][]dungeon.Point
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
			if g.Hold != nil {
				// A hold is a scripted event. Its units are the event's own and need not stand on the map (a script
				// spawns them), and the plan format needs at least one entry, so nothing is pruned from it. Its
				// positions are scripted spawn points, not rows the 15 yd match can judge.
				if lost := countUnspawned(groupRows(g), idx, sums); lost > 0 {
					audit.report.Notes = append(audit.report.Notes,
						fmt.Sprintf("leg %d (%s): pull group %d carries a hold; %d of its rows have no map spawn, so the event was kept as written", li, name, gi+1, lost))
				}
				kept = append(kept, g)
				continue
			}
			rows := groupRows(g)
			var keptRows, lostRows []pullRow
			for _, r := range rows {
				if !idx.has(r.served) && !sums[r.served] {
					lostRows = append(lostRows, r)
					continue
				}
				keptRows = append(keptRows, r)
				if d, ok := idx.nearest(r.served, r.at); ok && d > planNearYd {
					audit.report.Reanchor = append(audit.report.Reanchor, reanchorRow{
						Entry: r.entry, Leg: name, Group: gi + 1, Part: "pull group", Yd: d})
				}
			}
			if len(keptRows) == 0 {
				// The loader refuses a leg with no pull group, step, boss or after-boss step. Removing the group is
				// only safe when the leg keeps another piece of content, or when what is left is nothing but its `to`
				// and the next leg can take it (the fold after this loop).
				keeps := len(kept) > 0 || len(l.Steps) > 0 || len(l.AfterBoss) > 0 || bossSurvives(l.Boss, idx, sums)
				if !keeps && !legFoldable(p, li, l) {
					audit.report.Notes = append(audit.report.Notes,
						fmt.Sprintf("leg %d (%s): pull group %d has no spawn on the map but is the leg's only content, so it was kept for a hand", li, name, gi+1))
					kept = append(kept, g)
					continue
				}
				for _, r := range lostRows {
					dropEntry(r.entry, name)
				}
				audit.report.Notes = append(audit.report.Notes,
					fmt.Sprintf("leg %d (%s): pull group %d was removed (all of its entries have no spawn on the map)", li, name, gi+1))
				continue
			}
			if len(lostRows) == 0 {
				kept = append(kept, g) // nothing dropped: leave the group's own slices as they are
				continue
			}
			entries, positions := rebuiltPairing(keptRows)
			if g.StandPull && !standInReach(positions, g.Approach) {
				// The loader wants a stand_pull group's stand within RunLeaderSeeYd of the surviving rows' mean:
				// pruning the nearer rows would make the whole conversion unwritable.
				audit.report.Notes = append(audit.report.Notes,
					fmt.Sprintf("leg %d (%s): pull group %d would put its stand more than %d yd from the surviving rows, so it was kept for a hand", li, name, gi+1, dungeon.RunLeaderSeeYd))
				kept = append(kept, g)
				continue
			}
			for _, r := range lostRows {
				dropEntry(r.entry, name)
			}
			g.Entries, g.Positions = entries, positions
			pruneAltEntries(&g, g.Entries)
			kept = append(kept, g)
		}
		l.PullGroups = kept
		if b := l.Boss; b != nil {
			// A boss carries no alt_entries (dungeon.Boss), so its own entry is the map's; the helper keeps one rule
			// for every entry the audit looks up.
			be := spawnEntry(nil, b.Entry)
			if b.Hold != nil {
				// The boss's hold is a scripted event: a script may spawn him, so a missing map spawn never removes
				// the fight, and his point is the event's spot rather than a row to re-anchor.
				if !idx.has(be) && !sums[be] {
					audit.report.Notes = append(audit.report.Notes,
						fmt.Sprintf("leg %d (%s): boss %d carries a hold and has no spawn on the map, so the fight was kept as written", li, name, b.Entry))
				}
				continue
			}
			if !idx.has(be) && !sums[be] && b.NoSpawn == "" {
				keeps := len(l.PullGroups) > 0 || len(l.Steps) > 0 || len(l.AfterBoss) > 0
				if !keeps && !legFoldable(p, li, l) {
					// The boss is the leg's only content: removing him would leave a leg the loader refuses.
					audit.report.Notes = append(audit.report.Notes,
						fmt.Sprintf("leg %d (%s): boss %d has no spawn on the map but is the leg's only content, so it was kept for a hand", li, name, b.Entry))
				} else {
					dropEntry(b.Entry, name)
					audit.report.Notes = append(audit.report.Notes,
						fmt.Sprintf("leg %d (%s): boss %d has no spawn on the map and the plan does not say no_spawn: the boss was removed", li, name, b.Entry))
					l.Boss = nil
					continue
				}
			}
			if b.NoSpawn != "" {
				audit.report.Notes = append(audit.report.Notes,
					fmt.Sprintf("leg %d (%s): boss %d has no_spawn, so it was kept", li, name, b.Entry))
			}
			if b.NoSpawn == "" {
				if d, ok := idx.nearest(be, b.Position); ok && d > planNearYd {
					audit.report.Reanchor = append(audit.report.Reanchor, reanchorRow{
						Entry: b.Entry, Leg: name, Part: "boss", Yd: d})
				}
			}
			for _, e := range b.First {
				if d, ok := idx.nearest(spawnEntry(nil, e), b.Position); ok && d > firstAddNearYd {
					audit.report.Reanchor = append(audit.report.Reanchor, reanchorRow{
						Entry: e, Leg: name, Part: "boss first add", Yd: d})
				}
			}
		}
	}

	// A leg left with nothing but its `to` moves that `to` into the next leg's start. The walk rule is the driver's
	// own: the next leg starts where the previous one ended. A run of such legs folds together, in order, into the
	// first leg that keeps content: folding them one at a time would leave the second with a via but nothing to run,
	// which the loader refuses.
	for li := 0; li < len(p.Legs); {
		l := &p.Legs[li]
		if !legEmpty(l) || !legFoldable(p, li, l) {
			li++
			continue
		}
		j := li
		var tos []dungeon.Point
		for j < len(p.Legs) && legEmpty(&p.Legs[j]) && legFoldable(p, j, &p.Legs[j]) {
			tos = append(tos, p.Legs[j].To)
			j++
		}
		if j == len(p.Legs) {
			// Unreachable for a loaded plan (a last leg is never foldable), but never remove a leg with no successor.
			li++
			continue
		}
		for k := li; k < j; k++ {
			audit.report.Notes = append(audit.report.Notes,
				fmt.Sprintf("leg %d (%s): left with nothing; its to moved into leg %d's via front", k, legName(&p.Legs[k], k), li))
		}
		via := make([]dungeon.Waypoint, 0, len(tos)+len(p.Legs[j].Via))
		for _, to := range tos {
			via = append(via, dungeon.Waypoint{Point: to})
		}
		p.Legs[j].Via = append(via, p.Legs[j].Via...)
		if audit.folded == nil {
			audit.folded = map[int][]dungeon.Point{}
		}
		audit.folded[li] = append(audit.folded[li], tos...)
		p.Legs = append(p.Legs[:li], p.Legs[j:]...)
	}

	audit.report.Dropped = dropped
	return audit
}

// pullRow is one exported unit row of a pull group: the pairing the module and the exporter use, entry k at
// position min(k, last). entry is the plan's own (the row a drop report names); served is the entry the ForeverCore
// map spawns and the driver pulls, after the group's alt_entries["forever"].
type pullRow struct {
	entry  uint32
	served uint32
	at     dungeon.Point
}

// groupRows expands a pull group into the rows the exporter writes for it.
func groupRows(g dungeon.PullGroup) []pullRow {
	if len(g.Entries) == 0 || len(g.Positions) == 0 {
		return nil
	}
	n := len(g.Entries)
	if len(g.Positions) > n {
		n = len(g.Positions)
	}
	rows := make([]pullRow, 0, n)
	for k := range n {
		e := g.Entries[min(k, len(g.Entries)-1)]
		rows = append(rows, pullRow{
			entry:  e,
			served: spawnEntry(&g, e),
			at:     g.Positions[min(k, len(g.Positions)-1)],
		})
	}
	return rows
}

// rebuiltPairing turns the surviving rows back into entries and positions without moving any row: every surviving unit
// keeps one entry and its own point. Positions use the format's repeat-tail rule; entries never compress.
func rebuiltPairing(rows []pullRow) ([]uint32, []dungeon.Point) {
	n := len(rows)
	// One entry per surviving unit: the length of Entries is the unit count, so a repeated entry is a second unit,
	// never padding to drop.
	entries := make([]uint32, n)
	positions := make([]dungeon.Point, n)
	for i, r := range rows {
		entries[i], positions[i] = r.entry, r.at
	}
	// Positions may be fewer than entries: a slice shorter than n repeats its last element, so trim a tail equal to
	// its neighbour. The loader refuses more positions than entries, and the trim never crosses that.
	np := n
	for np > 1 && positions[np-2] == positions[np-1] {
		np--
	}
	return entries, positions[:np]
}

// standInReach says a stand_pull group's last approach point stays within the loader's RunLeaderSeeYd of the
// surviving rows' mean, so a pruned group still loads.
func standInReach(positions, approach []dungeon.Point) bool {
	if len(approach) == 0 || len(positions) == 0 {
		return true
	}
	var cx, cy, cz float64
	for _, p := range positions {
		cx += float64(p.X)
		cy += float64(p.Y)
		cz += float64(p.Z)
	}
	n := float64(len(positions))
	mean := dungeon.Point{X: float32(cx / n), Y: float32(cy / n), Z: float32(cz / n)}
	return dist3(approach[len(approach)-1], mean) <= dungeon.RunLeaderSeeYd
}

// bossSurvives says the spawn audit keeps the boss: he has a map spawn or is summoned, the plan says no_spawn, or he
// carries a hold (a scripted fight).
func bossSurvives(b *dungeon.Boss, idx *spawnIndex, sums map[uint32]bool) bool {
	if b == nil {
		return false
	}
	if b.NoSpawn != "" || b.Hold != nil {
		return true
	}
	be := spawnEntry(nil, b.Entry)
	return idx.has(be) || sums[be]
}

// legFoldable says what is left of the leg would be nothing but its `to` and the next leg can take it as it ran: both
// the pull groups and the boss go, the leg has no walk points, steps, leave row, skip, leftover entries, optional item,
// notes or leg-level behavior (export skip, rest gate, loot switch, needs_walk, the Forever check), and the next leg is
// neither optional nor skipped by export. The folder after the audit moves the `to` into the next leg's via and removes
// the leg; a last leg cannot fold, so its remaining content stays.
func legFoldable(p *dungeon.Plan, li int, l *dungeon.Leg) bool {
	if li >= len(p.Legs)-1 {
		return false
	}
	next := &p.Legs[li+1]
	if next.Optional != nil || next.SkipExport {
		return false // the moved point would run and export only with the next leg
	}
	if l.Optional != nil || l.SkipExport || l.Rest != nil || l.CompanionsLoot != nil || l.NeedsWalk || l.ForeverChecked {
		return false // a leg-level behavior the fold cannot carry
	}
	return len(l.Via) == 0 && len(l.Steps) == 0 && len(l.AfterBoss) == 0 && len(l.Leave) == 0 &&
		len(l.Skip) == 0 && len(l.LeftoverEntries) == 0 && len(l.Notes) == 0
}

// countUnspawned is how many of a group's rows have neither a map spawn nor a summon.
func countUnspawned(rows []pullRow, idx *spawnIndex, sums map[uint32]bool) int {
	n := 0
	for _, r := range rows {
		if !idx.has(r.served) && !sums[r.served] {
			n++
		}
	}
	return n
}

// pruneAltEntries keeps only the alternate entries of group entries that survived. The loader refuses an
// alt_entries key that the group's entries do not name, so a dropped row must take its mappings, on every server, with
// it; a group left with no entries loses them all.
func pruneAltEntries(g *dungeon.PullGroup, entries []uint32) {
	if len(g.AltEntries) == 0 {
		return
	}
	for server, m := range g.AltEntries {
		kept := make(map[uint32]uint32, len(m))
		for e, alt := range m {
			if containsEntry(entries, e) {
				kept[e] = alt
			}
		}
		if len(kept) == 0 {
			delete(g.AltEntries, server)
			continue
		}
		g.AltEntries[server] = kept
	}
	if len(g.AltEntries) == 0 {
		g.AltEntries = nil
	}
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
