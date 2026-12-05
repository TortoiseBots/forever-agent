package dungeon

// The Shadowfang Ragetooth 3859 walks a waypoint loop at four of its map-33 spawns. The plan pulls each of those as
// its own step, so the plan carries the loop on the pull group: a run leader then treats the unit as the patrol it
// is (a patrol that does not come by is waited for, never counted as a static pack member that failed to engage).

import (
	"encoding/csv"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	shadowfangPlan = "../../dungeons/shadowfang_keep.json"
	shadowfangData = "../../tools/dungeongen/testdata/map33-forever" // the ForeverCore map-33 export the plan was written from
)

// sfkTSV reads one of the export's tab-separated tables.
func sfkTSV(t *testing.T, name string) []map[string]string {
	t.Helper()
	f, err := os.Open(filepath.Join(shadowfangData, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.Comma, r.LazyQuotes = '\t', true
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var out []map[string]string
	for _, rec := range recs[1:] {
		m := map[string]string{}
		for i, h := range recs[0] {
			if i < len(rec) {
				m[h] = rec[i]
			}
		}
		out = append(out, m)
	}
	return out
}

func sfkFloat(t *testing.T, m map[string]string, k string) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(m[k], 64)
	if err != nil {
		t.Fatalf("%s = %q: %v", k, m[k], err)
	}
	return v
}

// TestShadowfangKeepRagetoothPatrolsAreDeclared: every pull group whose 3859 stands on a ForeverCore waypoint spawn
// declares that spawn's movement loop, with the path exactly as the export walks it and a period estimated from the
// path's length at the mobs' 2.5 yd/s; a stationary 3859 spawn carries no patrol. The live 2026-12-03 run paused at
// the tower_lower step-75 pack on a 3859 that "did not come within 60 s"; its row stood 15 yd from the waypoint spawn
// 20016243, whose loop is declared here, so the patrol has its own pull (TestShadowfangKeepPatrolHasItsOwnPull)
// rather than counting in the pack's clear check.
func TestShadowfangKeepRagetoothPatrolsAreDeclared(t *testing.T) {
	p := loadPlan(t, shadowfangPlan)
	cs, mv := sfkTSV(t, "creatures.tsv"), sfkTSV(t, "movement.tsv")
	const ragetooth = 3859
	spawn := regexp.MustCompile(`creature_movement of spawn (\d+)`)

	waypoints := map[string]bool{}
	for _, r := range cs {
		if r["entry"] == strconv.Itoa(ragetooth) && r["movement_type"] == "2" && r["patrol"] == "1" {
			waypoints[r["guid"]] = true
		}
	}
	if len(waypoints) != 4 {
		t.Fatalf("%d waypoint 3859 spawns in the export, want 4: the plan's patrol list changes with the export", len(waypoints))
	}

	declared := map[string]bool{}
	for _, l := range p.Legs {
		for gi, g := range l.PullGroups {
			if g.Patrol == nil {
				continue
			}
			if len(g.Patrol.Entries) != 1 || g.Patrol.Entries[0] != ragetooth {
				continue
			}
			m := spawn.FindStringSubmatch(g.Patrol.Source)
			if m == nil {
				t.Errorf("%s pull group %d: the patrol source names no creature_movement guid: %q", l.Name, gi, g.Patrol.Source)
				continue
			}
			guid := m[1]
			if !waypoints[guid] {
				t.Errorf("%s pull group %d: patrol spawn %s is not a waypoint patrol of 3859 in the export", l.Name, gi, guid)
				continue
			}
			declared[guid] = true
			var rows []map[string]string
			for _, r := range mv {
				if r["guid"] == guid {
					rows = append(rows, r)
				}
			}
			sort.Slice(rows, func(a, b int) bool {
				pa, _ := strconv.Atoi(rows[a]["point"])
				pb, _ := strconv.Atoi(rows[b]["point"])
				return pa < pb
			})
			if len(rows) != len(g.Patrol.Path) || len(rows) < 2 {
				t.Errorf("%s pull group %d: %d patrol points, creature_movement of %s has %d", l.Name, gi, len(g.Patrol.Path), guid, len(rows))
				continue
			}
			var round float64
			for k := range rows {
				q, r := g.Patrol.Path[k], rows[k]
				if math.Abs(sfkFloat(t, r, "x")-float64(q.X)) > 0.06 || math.Abs(sfkFloat(t, r, "y")-float64(q.Y)) > 0.06 ||
					math.Abs(sfkFloat(t, r, "z")-float64(q.Z)) > 0.06 {
					t.Errorf("%s pull group %d: patrol point %d is %v, creature_movement of %s says %s %s %s", l.Name, gi, k, q, guid, r["x"], r["y"], r["z"])
				}
				next := g.Patrol.Path[(k+1)%len(rows)]
				round += math.Sqrt(sq(float64(next.X-q.X)) + sq(float64(next.Y-q.Y)) + sq(float64(next.Z-q.Z)))
			}
			if !g.Patrol.PeriodEstimate {
				t.Errorf("%s pull group %d: the patrol of %s has no measured round and must keep period_estimate: true", l.Name, gi, guid)
			}
			if want := round / 2.5; math.Abs(float64(g.Patrol.PeriodS)-want) > 0.2 {
				t.Errorf("%s pull group %d: period_s %g, the path at 2.5 yd/s is %.1f s", l.Name, gi, g.Patrol.PeriodS, want)
			}
			if !containsEntry(g.Entries, ragetooth) {
				t.Errorf("%s pull group %d: the patrol of %s is declared on a group that does not pull 3859", l.Name, gi, guid)
			}
		}
	}
	var missing []string
	for g := range waypoints {
		if !declared[g] {
			missing = append(missing, g)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("waypoint 3859 spawns without a declared patrol: %v", missing)
	}
}

func sq(v float64) float64 { return v * v }

func containsEntry(es []uint32, e uint32) bool {
	for _, x := range es {
		if x == e {
			return true
		}
	}
	return false
}

// sfkDist is the 3-D distance between two plan points.
func sfkDist(a, b Point) float64 {
	return math.Sqrt(sq(float64(a.X-b.X)) + sq(float64(a.Y-b.Y)) + sq(float64(a.Z-b.Z)))
}

// sfkPathDist is the distance from p to the closed patrol path (the last point walks back to the first).
func sfkPathDist(path []Point, p Point) float64 {
	best := math.Inf(1)
	for i := range path {
		best = math.Min(best, sfkSegmentDist(p, path[i], path[(i+1)%len(path)]))
	}
	return best
}

// sfkSegmentDist is the distance from p to the segment a-b.
func sfkSegmentDist(p, a, b Point) float64 {
	dx, dy, dz := float64(b.X-a.X), float64(b.Y-a.Y), float64(b.Z-a.Z)
	l := dx*dx + dy*dy + dz*dz
	t := 0.0
	if l > 0 {
		t = (float64(p.X-a.X)*dx + float64(p.Y-a.Y)*dy + float64(p.Z-a.Z)*dz) / l
		t = math.Max(0, math.Min(1, t))
	}
	ax, ay, az := float64(a.X)+t*dx, float64(a.Y)+t*dy, float64(a.Z)+t*dz
	return math.Sqrt(sq(float64(p.X)-ax) + sq(float64(p.Y)-ay) + sq(float64(p.Z)-az))
}

// TestShadowfangKeepPatrolHasItsOwnPull: the 2026-12-03 run paused at tower_lower because the step-75 pack's 3859 row
// stood 15 yd from ForeverCore spawn 20016243, so the pack's clear check owned the patroller ("pack not cleared: 3859
// ... is 21.3 yd out and did not come within 60 s"). The pack no longer lists the Ragetooth, and the patrol has its own
// stand pull right after it: the party walks to a stand ON the declared loop and waits there for the patrol to come
// within the pull radius. The stand is 15 yd or more from the point of every other pack the run has not pulled yet, so
// the wait cannot wake one. The test fails if the pack lists 3859 again, if the patrol pull is not right after it, if
// the stand leaves the loop, or if the stand comes within 15 yd of a later pack.
func TestShadowfangKeepPatrolHasItsOwnPull(t *testing.T) {
	p := loadPlan(t, shadowfangPlan)
	legIdx := -1
	for i, l := range p.Legs {
		if l.Name == "tower_lower" {
			legIdx = i
		}
	}
	if legIdx < 0 {
		t.Fatal("the plan has no tower_lower leg")
	}
	leg := p.Legs[legIdx]
	// The step-75 pack is the 3863/2110 pack at -151.53 2180.30: the 2026-12-03 run paused on its 3859 row, whose
	// spawn 20016243 sits 15.0 yd from the exported row centre (radius 16.5), so the module waited for the patrol.
	packIdx := -1
	for gi, g := range leg.PullGroups {
		for _, pos := range g.Positions {
			if math.Abs(float64(pos.X)+150.907) < 0.01 && math.Abs(float64(pos.Y)-2182.17) < 0.01 {
				packIdx = gi
			}
		}
	}
	if packIdx < 0 {
		t.Fatal("the step-75 pack (3863/2110 at -150.907 2182.17) is not in tower_lower")
	}
	pack := leg.PullGroups[packIdx]
	if containsEntry(pack.Entries, 3859) {
		t.Errorf("tower_lower pull group %d still lists 3859: the patrol is not part of the pack's clear check", packIdx)
	}
	if len(pack.Positions) != len(pack.Entries) {
		t.Errorf("tower_lower pull group %d: %d positions for %d entries", packIdx, len(pack.Positions), len(pack.Entries))
	}
	patrolIdx := packIdx + 1
	if patrolIdx >= len(leg.PullGroups) {
		t.Fatalf("no pull group after the step-75 pack (index %d)", packIdx)
	}
	patrol := leg.PullGroups[patrolIdx]
	if patrol.Patrol == nil {
		t.Fatalf("tower_lower pull group %d (right after the step-75 pack) declares no patrol", patrolIdx)
	}
	if !patrol.StandPull {
		t.Errorf("tower_lower pull group %d: the patrol's own pull is not a stand_pull", patrolIdx)
	}
	if !containsEntry(patrol.Entries, 3859) {
		t.Errorf("tower_lower pull group %d does not pull 3859: %v", patrolIdx, patrol.Entries)
	}
	if !strings.Contains(patrol.Patrol.Source, "20016243") {
		t.Errorf("tower_lower pull group %d patrol source %q does not name the loop spawn 20016243", patrolIdx, patrol.Patrol.Source)
	}
	if len(patrol.Approach) == 0 {
		t.Fatalf("tower_lower pull group %d has no stand (its last approach point)", patrolIdx)
	}
	stand := patrol.Approach[len(patrol.Approach)-1]
	if d := sfkPathDist(patrol.Patrol.Path, stand); d > 0.5 {
		t.Errorf("the patrol stand %.3f %.3f %.3f is %.1f yd off its declared loop; it must stand on it", stand.X, stand.Y, stand.Z, d)
	}
	for li := legIdx; li < len(p.Legs); li++ {
		for gi, g := range p.Legs[li].PullGroups {
			if li == legIdx && gi <= patrolIdx {
				continue // already pulled (or the patrol itself)
			}
			centre := PackCentre(g)
			d := sfkDist(stand, centre)
			nearest := math.Inf(1)
			for _, pos := range g.Positions {
				nearest = math.Min(nearest, sfkDist(stand, pos))
			}
			t.Logf("%s pull group %d %v: centre %.1f yd, nearest member %.1f yd from the stand", p.Legs[li].Name, gi, g.Entries, d, nearest)
			if d < 15 {
				t.Errorf("%s pull group %d %v stands %.1f yd from the patrol stand (%.3f %.3f %.3f): the wait would wake it; want 15 yd or more",
					p.Legs[li].Name, gi, g.Entries, d, stand.X, stand.Y, stand.Z)
			}
		}
	}
}
