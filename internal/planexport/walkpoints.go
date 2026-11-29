package planexport

// The walk points of a Forever-exported plan: every point a player-led Forever run makes the party stand on, including the
// stand a pull group or boss is fought from when the plan names no approach point. The run computes that stand itself
// (dungeon.DefaultLookPoint: the look standoff on the line from where the party stands), so the plan cannot show it; the
// check here asks the server's own polygon lookup where such a point lands and rejects one the server cannot place. The
// first live Wailing Caverns run (2026-11-29) stopped `walk:none` on exactly that: the stand the run computed for a pull
// group lay over a hole in the mesh, and the server answered "goal is not on the navmesh (no walkable polygon within the
// server's 3 x 5 x 3 yd box, nor 3 x 50 x 3)".

import (
	"fmt"
	"math"

	"github.com/pjerra/forever-agent/internal/dungeon"
)

// WalkPoint is one point a Forever run walks the party to.
type WalkPoint struct {
	// Leg is the plan leg's index.
	Leg int
	// Part names the plan element ("via 1", "to", "pull group 3", "pull group 3 approach 1", "boss stand",
	// "steps[0].use_object.stand").
	Part string
	// Point is where the party stands.
	Point dungeon.Point
	// Stand marks the point a pull group or boss is fought from: the plan's last approach point, or, when the plan gives
	// none, the stand the run computes.
	Stand bool
	// Computed marks a Stand the plan does not give: the run's own look point. Its Z is interpolated on the line from the
	// party to the pack, so it can float above or below the floor it lands on; the check asks only that the server's
	// lookup places it.
	Computed bool
}

// Label names the point in a report ("leg 3 (kobrahn_b) pull group 3 stand").
func (w WalkPoint) Label(planName string) string {
	return fmt.Sprintf("leg %d (%s) %s", w.Leg, planName, w.Part)
}

// WalkSnapper is the server's own polygon lookup (navmesh.Planner.Snap): the walkable point nearest p within the server's
// boxes (3 yd round x 5 yd high, then 3 yd round x 50 yd high), ok false when neither box holds a polygon.
type WalkSnapper interface {
	Snap(mapID uint32, p dungeon.Point) (dungeon.Point, bool, error)
}

// ForeverWalkPoints lists the walk points of a player-led Forever run in the order the run walks them: each leg's via
// points and `to`, then its pull groups in plan order (the approach points, or the stand the run computes when the plan
// gives none), its steps' stands, and its boss, and the after_boss steps. A point the plan marks needs_walk is left out:
// plan-check fails it on its own, and the run refuses it. An optional leg or a leg the export leaves out is left out too,
// as plan-export leaves it out of the rows.
func ForeverWalkPoints(p *dungeon.Plan) []WalkPoint {
	var out []WalkPoint
	cur := p.Entrance
	add := func(leg int, part string, at dungeon.Point, stand, computed bool) {
		out = append(out, WalkPoint{Leg: leg, Part: part, Point: at, Stand: stand, Computed: computed})
		cur = at
	}
	for li := range p.Legs {
		l := &p.Legs[li]
		if l.Optional != nil || l.SkipExport {
			continue
		}
		for vi, w := range l.Via {
			if w.GMCross {
				continue // a GM move: the party is not walked
			}
			add(li, fmt.Sprintf("via %d", vi), w.Point, false, false)
		}
		if !l.NeedsWalk {
			add(li, "to", l.To, false, false)
		}
		for gi := range l.PullGroups {
			g := &l.PullGroups[gi]
			if g.NeedsWalk {
				continue
			}
			part := fmt.Sprintf("pull group %d", gi+1)
			if len(g.Approach) > 0 {
				for ai, a := range g.Approach {
					add(li, fmt.Sprintf("%s approach %d", part, ai+1), a, ai == len(g.Approach)-1, false)
				}
				continue
			}
			if st, ok := dungeon.DefaultLookPoint(cur, dungeon.PackCentre(*g)); ok {
				add(li, part+" stand", st, true, true)
			}
		}
		walkStepStands(&out, &cur, li, l.Steps, "steps")
		if b := l.Boss; b != nil && !b.NeedsWalk {
			if len(b.Approach) > 0 {
				for ai, a := range b.Approach {
					add(li, fmt.Sprintf("boss approach %d", ai+1), a, ai == len(b.Approach)-1, false)
				}
			} else if st, ok := dungeon.DefaultLookPoint(cur, b.Position); ok {
				add(li, "boss stand", st, true, true)
			}
		}
		walkStepStands(&out, &cur, li, l.AfterBoss, "after_boss")
	}
	return out
}

// walkStepStands adds the stand point of every step that has one, in the order the run stands the party there: the walk
// the run's step pass takes (a gossip the agent talks to leaves the party where it is; a step with no stand stands
// wherever its object is approached from, which only a run can say).
func walkStepStands(out *[]WalkPoint, cur *dungeon.Point, leg int, steps []dungeon.Step, list string) {
	for si, st := range steps {
		var stand *dungeon.Point
		label := fmt.Sprintf("%s[%d]", list, si)
		switch {
		case st.UseObject != nil && st.UseObject.Stand != nil:
			stand, label = st.UseObject.Stand, label+".use_object.stand"
		case st.LootObject != nil && st.LootObject.Stand != nil:
			stand, label = st.LootObject.Stand, label+".loot_object.stand"
		case st.Ritual != nil && st.Ritual.Stand != nil:
			stand, label = st.Ritual.Stand, label+".ritual.stand"
		case st.AreaTrigger != nil && st.AreaTrigger.By != dungeon.TriggerAgent:
			stand, label = &st.AreaTrigger.Stand, label+".area_trigger.stand"
		case st.Gossip != nil && st.Gossip.Stand != nil:
			if st.Gossip.Talker() == dungeon.GossipByAgent {
				continue // the agent's own character walks to it
			}
			stand, label = st.Gossip.Stand, label+".gossip.stand"
		}
		if stand == nil {
			continue
		}
		*out = append(*out, WalkPoint{Leg: leg, Part: label, Point: *stand})
		*cur = *stand
	}
}

// WalkPointIssue is a walk point the server's polygon lookup rejects: no polygon in either of its boxes, or an authored
// point (one the plan gives) whose nearest floor is further than a walk point takes (dungeon.WalkFloorDH sideways,
// WalkFloorDZ up or down).
type WalkPointIssue struct {
	WalkPoint
	// At is the nearest walkable point the server's lookup found (zero when it found none).
	At dungeon.Point
	// DH and DZ are the distance of the found floor sideways and up or down (0 when none was found).
	DH, DZ float64
	// Reason is the report text.
	Reason string
}

func (i WalkPointIssue) String() string {
	return fmt.Sprintf("%s %.1f %.1f %.1f: %s", i.Part, i.Point.X, i.Point.Y, i.Point.Z, i.Reason)
}

// CheckWalkPoints returns the plan's walk points the server's own polygon lookup cannot place. A computed stand is judged
// by the lookup alone (the run's own standoff point: the server must find it a polygon, else its walk answers
// "goal is not on the navmesh"); a point the plan gives must also stand on the floor it finds, by the plan check's walk
// rule. A plan whose pull groups and boss all give approach points has no computed stand at all.
func CheckWalkPoints(p *dungeon.Plan, nav WalkSnapper) ([]WalkPointIssue, error) {
	var out []WalkPointIssue
	for _, w := range ForeverWalkPoints(p) {
		at, ok, err := nav.Snap(p.Map, w.Point)
		if err != nil {
			return nil, err
		}
		if !ok {
			out = append(out, WalkPointIssue{WalkPoint: w, Reason: "no walkable polygon within the server's 3 x 5 x 3 yd box, nor 3 x 50 x 3"})
			continue
		}
		if w.Computed {
			continue
		}
		dh := math.Hypot(float64(at.X-w.Point.X), float64(at.Y-w.Point.Y))
		dz := math.Abs(float64(at.Z - w.Point.Z))
		if dh > dungeon.WalkFloorDH || dz > dungeon.WalkFloorDZ {
			out = append(out, WalkPointIssue{WalkPoint: w, At: at, DH: dh, DZ: dz, Reason: fmt.Sprintf(
				"the nearest floor %.1f %.1f %.1f is %.1f yd sideways and %.1f yd up or down (a walk point takes %.1f and %.1f)",
				at.X, at.Y, at.Z, dh, dz, dungeon.WalkFloorDH, dungeon.WalkFloorDZ)})
		}
	}
	return out, nil
}
