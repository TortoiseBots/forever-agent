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
// the tower_lower pull of spawn 20016249, whose loop is declared here, so the step is its own patrol pull rather than
// a pack member that "did not come within 60 s".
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
