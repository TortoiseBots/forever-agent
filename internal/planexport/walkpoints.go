package planexport

// The walk points of a Forever-exported plan: every point a player-led Forever run makes the party stand on, including the
// stand a pull group is fought from when the plan names no approach point. The run computes that stand itself
// (dungeon.DefaultLookPoint: the look standoff on the line from where the party stands), so the plan cannot show it; the
// check here asks the run's own walk where such a point lands and rejects one the walk cannot complete. The first live
// Wailing Caverns run (2026-11-29) stopped `walk:none` on exactly that: the stand the run computed for a pull group lay
// over a hole in the mesh, and the server answered "goal is not on the navmesh (no walkable polygon within the server's
// 3 x 5 x 3 yd box, nor 3 x 50 x 3)".

import (
	"fmt"
	"math"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

// WalkPoint is one point a Forever run walks the party to.
type WalkPoint struct {
	// Leg is the plan leg's index.
	Leg int
	// Part names the plan element ("via 1", "to", "pull group 3", "pull group 3 approach 1", "boss",
	// "steps[0].use_object.stand").
	Part string
	// Point is where the party stands.
	Point dungeon.Point
	// Stand marks the point a pull group is fought from: the plan's last approach point, or, when the plan gives none,
	// the stand the run computes.
	Stand bool
	// Computed marks a Stand the plan does not give: the run's own look point. Its Z is interpolated on the line from
	// the party to the pack, so it can float above or below the floor it lands on; the check walks to it like any other
	// point, because the run does.
	Computed bool
}

// Label names the point in a report ("leg 3 (kobrahn_b) pull group 3 stand").
func (w WalkPoint) Label(planName string) string {
	return fmt.Sprintf("leg %d (%s) %s", w.Leg, planName, w.Part)
}

// WalkRouter is the run's own walk: navmesh.Planner.PathTo, the route the player-led Forever run's Walker.Path plans
// (PathGenerator::GetPolyByLocation's 3 x 5 x 3 yd box, then 3 x 50 x 3; the 7 yd FAR_FROM_POLY rule; and the
// complete/partial/none verdict the run stops on, `walk:<kind>`).
type WalkRouter interface {
	PathTo(mapID uint32, from, to navmesh.Vec3) (navmesh.Route, error)
}

// walkVec is a plan point as the navmesh takes it.
func walkVec(p dungeon.Point) navmesh.Vec3 { return navmesh.Vec3{p.X, p.Y, p.Z} }

// ForeverWalkPoints lists the walk points of a player-led Forever run in the order the run walks them: each leg's via
// points and `to`, then its pull groups in plan order (the approach points, or the stand the run computes when the plan
// gives none), its steps' stands, and its boss (its approach points, then its position, which playRun.boss walks), and the
// after_boss steps. A point the plan marks needs_walk is left out: plan-check fails it on its own, and the run refuses it.
// An optional leg or a leg the export leaves out is left out too, as plan-export leaves it out of the rows.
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
			for ai, a := range b.Approach {
				add(li, fmt.Sprintf("boss approach %d", ai+1), a, ai == len(b.Approach)-1, false)
			}
			// playRun.boss walks the boss's own position after its approach points (play_fight.go:2980): the run stands
			// there, so the position must be on the mesh too.
			add(li, "boss", b.Position, false, false)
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

// WalkPointIssue is a walk point the run's own walk cannot complete.
type WalkPointIssue struct {
	WalkPoint
	// At is the nearest walkable point the run's walk found (zero when it found none).
	At dungeon.Point
	// DH and DZ are the distance of the found floor sideways and up or down (0 when none was found).
	DH, DZ float64
	// Reason is the report text.
	Reason string
}

// String is the point and the reason; Label names the plan element (the report prints both).
func (i WalkPointIssue) String() string {
	return fmt.Sprintf("%.1f %.1f %.1f: %s", i.Point.X, i.Point.Y, i.Point.Z, i.Reason)
}

// meshMissing is the distance nd_route reports when the poly lookup found no polygon at all (FLT_MAX).
const meshMissing = math.MaxFloat32 / 2

// CheckWalkPoints returns the plan's walk points the run's own walk cannot complete, computed stands included. Each
// point is asked of the same route the live walk plans (WalkRouter.PathTo: nd_route, the client's poly lookup and
// FAR_FROM_POLY rule), from the point to itself, so a complete answer is exactly the point being within FAR_FROM_POLY
// (7 yd) of a walkable polygon on the tiles the walk loads; a point farther from the mesh, or one with no polygon in
// either search box, fails as the run's `walk:<kind>` would stop it. A plan whose pull groups all give approach points
// has no computed stand at all.
func CheckWalkPoints(p *dungeon.Plan, nav WalkRouter) ([]WalkPointIssue, error) {
	var out []WalkPointIssue
	for _, w := range ForeverWalkPoints(p) {
		route, err := nav.PathTo(p.Map, walkVec(w.Point), walkVec(w.Point))
		if err != nil {
			return nil, err
		}
		if route.Kind == navmesh.RouteComplete {
			continue
		}
		issue := WalkPointIssue{WalkPoint: w}
		if route.EndDistance >= meshMissing {
			issue.Reason = "the run's walk answers walk:" + string(route.Kind) +
				": no walkable polygon within the server's 3 x 5 x 3 yd box, nor 3 x 50 x 3"
			out = append(out, issue)
			continue
		}
		issue.At = dungeon.Point{X: route.End[0], Y: route.End[1], Z: route.End[2]}
		issue.DH = math.Hypot(float64(issue.At.X-w.Point.X), float64(issue.At.Y-w.Point.Y))
		issue.DZ = math.Abs(float64(issue.At.Z - w.Point.Z))
		issue.Reason = fmt.Sprintf("the run's walk answers walk:%s with the point %.1f yd from the navmesh, nearest %.1f %.1f %.1f",
			route.Kind, route.EndDistance, issue.At.X, issue.At.Y, issue.At.Z)
		if route.Reason != "" {
			issue.Reason += " (" + route.Reason + ")"
		}
		out = append(out, issue)
	}
	return out, nil
}
