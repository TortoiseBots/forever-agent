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

// WalkHop is how the run reaches a walk point: the path call it makes, or the plan's own reason not to plan one.
type WalkHop int

const (
	// WalkPath is a hop the run plans with the client's route (Walker.Path -> navmesh.Planner.PathTo).
	WalkPath WalkHop = iota
	// WalkDirect is a plan `direct` via: the run walks a straight line and makes no path call.
	WalkDirect
	// WalkSkip is a hop the plan marks `check_skip`: the plan says the navmesh cannot judge it, and the run walks it.
	WalkSkip
	// WalkGM is a `gm_cross`: a GM account moves the party there and nothing is walked.
	WalkGM
	// WalkSwim is a hop to a point the map probe finds in deep water: the run swims it at the surface with
	// AiPlayerbot.DungeonRunSwim = 1, so the client's walk is not planned (the module's swim route is not the walk).
	WalkSwim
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
	// Group is the 1-based pull group the point belongs to (its number in Part), 0 when it belongs to no pull group:
	// a check started at a pull group takes the points from its own group on.
	Group int
	// AfterGroups marks a point the run walks after the leg's pull groups: a step's stand and the boss (its approach
	// points and its position). A check started at a pull group whose own points the run does not walk starts here.
	AfterGroups bool
	// Stand marks the point a pull group is fought from: the plan's last approach point, or, when the plan gives none,
	// the stand the run computes.
	Stand bool
	// Computed marks a Stand the plan does not give: the run's own look point. Its Z is interpolated on the line from
	// the party to the pack, so it can float above or below the floor it lands on; the check walks to it like any other
	// point, because the run does. Pack is the pack centre the run computes it from.
	Computed bool
	// Pack is the centre of the pull group a Computed stand is computed for (the zero point otherwise): the run calls
	// dungeon.DefaultLookPoint from where the party stands when it pulls the pack, so the check recomputes the point
	// from the end of the hop before it instead of trusting the plan's previous point.
	Pack dungeon.Point
	// Hop is how the run reaches this point (WalkPath for a point it plans).
	Hop WalkHop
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
//
// Every point names the hop that reaches it: a planned navmesh walk, or the plan's own exemption (a direct waypoint the
// run walks as a straight line, a check_skip hop, or a gm_cross the party is not walked over). A gm_cross point is listed
// as an anchor of the chain even though nothing is walked to it: the party stands there when the plan goes on.
func ForeverWalkPoints(p *dungeon.Plan) []WalkPoint {
	var out []WalkPoint
	cur := p.Entrance
	add := func(w WalkPoint) {
		out = append(out, w)
		cur = w.Point
	}
	viaHop := func(w dungeon.Waypoint) WalkHop {
		switch {
		case w.GMCross:
			return WalkGM
		case w.CheckSkip != "":
			return WalkSkip
		case w.Direct:
			return WalkDirect
		}
		return WalkPath
	}
	for li := range p.Legs {
		l := &p.Legs[li]
		if l.Optional != nil || l.SkipExport {
			continue
		}
		for vi, w := range l.Via {
			add(WalkPoint{Leg: li, Part: fmt.Sprintf("via %d", vi), Point: w.Point, Hop: viaHop(w)})
		}
		if !l.NeedsWalk {
			add(WalkPoint{Leg: li, Part: "to", Point: l.To, Hop: WalkPath})
		}
		for gi := range l.PullGroups {
			g := &l.PullGroups[gi]
			if g.NeedsWalk {
				continue
			}
			part := fmt.Sprintf("pull group %d", gi+1)
			if len(g.Approach) > 0 {
				for ai, a := range g.Approach {
					add(WalkPoint{Leg: li, Group: gi + 1, Part: fmt.Sprintf("%s approach %d", part, ai+1), Point: a,
						Stand: ai == len(g.Approach)-1, Hop: WalkPath})
				}
				continue
			}
			centre := dungeon.PackCentre(*g)
			st, ok := dungeon.DefaultLookPoint(cur, centre)
			if !ok {
				// The party already stands inside the look's standoff: the full run stays where it is, but a run placed
				// elsewhere may still need the stand. Keep the candidate; the check recomputes it from where the party
				// really stands and plans the hop only when the look point is still needed.
				st = cur
			}
			add(WalkPoint{Leg: li, Group: gi + 1, Part: part + " stand", Point: st, Stand: true, Computed: true, Pack: centre, Hop: WalkPath})
		}
		walkStepStands(&out, &cur, li, l.Steps, "steps")
		if b := l.Boss; b != nil && !b.NeedsWalk {
			for ai, a := range b.Approach {
				add(WalkPoint{Leg: li, AfterGroups: true, Part: fmt.Sprintf("boss approach %d", ai+1), Point: a,
					Stand: ai == len(b.Approach)-1, Hop: WalkPath})
			}
			// playRun.boss walks the boss's own position after its approach points (play_fight.go:2980): the run stands
			// there, so the position must be on the mesh too.
			add(WalkPoint{Leg: li, AfterGroups: true, Part: "boss", Point: b.Position, Hop: WalkPath})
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
		*out = append(*out, WalkPoint{Leg: leg, AfterGroups: true, Part: label, Point: *stand})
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

// WalkExemption is a hop of the plan's walk the check does not plan, and why: the plan exempts it (check_skip), the run
// takes it as a straight line (a direct waypoint), a GM move takes the party there (gm_cross), the point lies within
// the run's arrival radius (walkToWithin returns without a path call and the party stays where it is), or the map probe
// finds it in deep water (a swim point the module's run swims at the surface with AiPlayerbot.DungeonRunSwim = 1).
type WalkExemption struct {
	WalkPoint
	Reason string
}

// WalkCheck is the plan's walk as the run walks it: how many hops the check planned (one Path call each), the hops the
// run's own walk cannot complete, and the hops it does not path.
type WalkCheck struct {
	// Planned is how many hops were planned with the run's own route (one Path call each).
	Planned int
	// Issues are the hops the run's own walk cannot complete; the run stops at the first one.
	Issues []WalkPointIssue
	// Exempt are the hops the plan or the run does not path, in walk order.
	Exempt []WalkExemption
}

// walkArriveYd is the run's arrival radius (driver PlayArriveYd, play.go:40): walkToWithin returns without planning a
// path when the goal is this near, and the party stays where it is.
const walkArriveYd = 2.0

// swimReason is why a swim point's hop is not planned: the module swims the point at the surface, and the client's walk
// is not that route. It names the server setting the exported swim rows depend on.
const swimReason = "the map probe finds the point in deep water: the run swims it at the surface (the server needs AiPlayerbot.DungeonRunSwim = 1), so the walk is not planned"

// walkPointOf is a navmesh point as a plan point.
func walkPointOf(v navmesh.Vec3) dungeon.Point { return dungeon.Point{X: v[0], Y: v[1], Z: v[2]} }

// walkVecDist is the 3-D distance between two navmesh points.
func walkVecDist(a, b navmesh.Vec3) float64 {
	dx, dy, dz := float64(a[0]-b[0]), float64(a[1]-b[1]), float64(a[2]-b[2])
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}

// exemptReason says why the run does not plan the hop to w.
func exemptReason(w WalkPoint) string {
	switch w.Hop {
	case WalkSkip:
		return "the plan exempts this hop (check_skip): the navmesh cannot judge it"
	case WalkDirect:
		return "the plan's direct waypoint: the run walks a straight line and makes no path call"
	case WalkGM:
		return "a gm_cross: a GM move takes the party there and nothing is walked"
	}
	return "the run does not path this hop"
}

// CheckWalkPoints walks the plan the way the live run does: from the party's start (the plan's entrance, where the run
// enters: play_fake.go:282 sets SelfPos to route.Entrance) to each walk point in order, one route per hop with the
// call the live walker makes (WalkRouter.PathTo: navmesh.Planner.PathTo, nd_route with the client's poly lookup and
// FAR_FROM_POLY rule), starting each hop where the one before ended (route.End, the point the character walks to).
// A computed stand is recomputed from that end, as the run computes it from p.self when it pulls the pack. A hop the
// run does not path is exempt and listed: a plan's check_skip, a direct waypoint, a gm_cross, a point within the run's
// arrival radius (walkToWithin plans nothing there), and a swim point (a point an exported row carries with FlagSwim,
// which the run swims at the surface with AiPlayerbot.DungeonRunSwim = 1). The check stops at the first hop the walk cannot
// complete: the live run stops there too.
//
// Planning each point to itself (the round-3 check) passed a corridor that breaks between two points on the mesh: each
// point was within FAR_FROM_POLY of a polygon, and no route between them was ever asked for. The route from the point
// before is the one the live walk takes.
func CheckWalkPoints(p *dungeon.Plan, nav WalkRouter) (WalkCheck, error) {
	return CheckWalkPointsFrom(p, nav, 0)
}

// CheckWalkPointsFrom is CheckWalkPoints for a run that starts inside the plan: fromLeg 0 is the whole plan, and fromLeg
// N (> 0) is a run the driver starts at Plan.LegStart(N), with the legs before it only placing the party and no walk
// point of theirs reported (the same start the plan check uses: dungeon.CheckOptions.FromLeg).
func CheckWalkPointsFrom(p *dungeon.Plan, nav WalkRouter, fromLeg int) (WalkCheck, error) {
	return CheckWalkPointsAt(p, nav, fromLeg, nil, nil)
}

// WalkGatherPath is the path a run plans to a gather spot (dungeon.GatherSpot's path argument): the run's own route,
// or the straight line when its route has no complete path there. The walk check, the plan check's start and the lint
// start use it, so a party placed mid-plan is measured from the point the commander actually brings it to.
func WalkGatherPath(nav WalkRouter, mapID uint32) func(from, to dungeon.Point) []dungeon.Point {
	return func(from, to dungeon.Point) []dungeon.Point {
		if nav == nil {
			return nil // no router: GatherSpot falls back to the straight line
		}
		route, err := nav.PathTo(mapID, walkVec(from), walkVec(to))
		if err != nil || route.Kind != navmesh.RouteComplete || len(route.Points) < 2 {
			return nil
		}
		pts := make([]dungeon.Point, 0, len(route.Points))
		for _, v := range route.Points {
			pts = append(pts, walkPointOf(v))
		}
		return pts
	}
}

// CheckWalkPointsAt is CheckWalkPointsFrom with a pull group: fromGroup (nil for the leg's own walk) starts the run at
// Plan.GatherSpot(fromLeg, *fromGroup), where the commander's own move puts the party, and the leg's via points, `to` and
// the groups before it are not walked (dungeon.CheckOptions.FromPullGroup). A group whose stand the full-plan walk does
// not walk (the party already stands inside the look's standoff) keeps its candidate point, so the check walks the stand
// the run computes there from the gather spot.
//
// swim names the points of the exported rows that carry FlagSwim (SwimPoints): a hop to one of them is exempt as a swim
// point, because the module's run swims it at the surface with AiPlayerbot.DungeonRunSwim = 1. Nil: no hop is exempt.
func CheckWalkPointsAt(p *dungeon.Plan, nav WalkRouter, fromLeg int, fromGroup *int, swim map[dungeon.Point]bool) (WalkCheck, error) {
	var out WalkCheck
	cur := walkVec(p.Entrance)
	// gatherPath is the route the commander's own move plans to the gather spot (dungeon.GatherSpot's path): the
	// straight line only when the run's route has no complete path there.
	gatherPath := WalkGatherPath(nav, p.Map)
	switch {
	case fromGroup != nil:
		spot, _ := p.GatherSpot(fromLeg, *fromGroup, gatherPath)
		cur = walkVec(spot)
	case fromLeg > 0:
		start, _ := p.LegStart(fromLeg)
		cur = walkVec(start)
	}
	points := ForeverWalkPoints(p)
	start := len(points)
	for i, w := range points {
		if w.Leg < fromLeg {
			continue
		}
		if fromGroup == nil || w.Leg > fromLeg || w.Group >= *fromGroup+1 || w.AfterGroups {
			start = i
			break
		}
	}
	for _, w := range points[start:] {
		at := walkVec(w.Point)
		if w.Computed {
			st, ok := dungeon.DefaultLookPoint(walkPointOf(cur), w.Pack)
			if !ok {
				continue // the line to the pack is shorter than the standoff: the run stays where it is
			}
			w.Point, at = st, walkVec(st)
		}
		if w.Hop != WalkPath {
			out.Exempt = append(out.Exempt, WalkExemption{WalkPoint: w, Reason: exemptReason(w)})
			cur = at // the party stands at the plan's point when the plan goes on
			continue
		}
		// A swim point is a point of an exported move, pull or boss row that carries FlagSwim (SwimPoints): with
		// AiPlayerbot.DungeonRunSwim = 1 the run swims it at the surface instead of walking it, so the client's walk is
		// not the route and the hop is exempt, with this reason (the points after it keep the chain: the party stands
		// at the swim point when the plan goes on). A point no exported row carries is still walked and judged: a hold
		// or a computed stand has no swim flag.
		if swim[w.Point] {
			sw := w
			sw.Hop = WalkSwim
			out.Exempt = append(out.Exempt, WalkExemption{WalkPoint: sw, Reason: swimReason})
			cur = at
			continue
		}
		if walkVecDist(cur, at) <= walkArriveYd {
			out.Exempt = append(out.Exempt, WalkExemption{WalkPoint: w,
				Reason: fmt.Sprintf("within the run's arrival radius (%.0f yd): no path is planned and the party stays", walkArriveYd)})
			continue
		}
		out.Planned++
		route, err := nav.PathTo(p.Map, cur, at)
		if err != nil {
			return out, err
		}
		if route.Kind == navmesh.RouteComplete {
			cur = route.End
			continue
		}
		issue := WalkPointIssue{WalkPoint: w}
		if route.EndDistance >= meshMissing {
			issue.Reason = "the run's walk answers walk:" + string(route.Kind) +
				": no walkable polygon within the server's 3 x 5 x 3 yd box, nor 3 x 50 x 3"
			out.Issues = append(out.Issues, issue)
			break
		}
		issue.At = walkPointOf(route.End)
		issue.DH = math.Hypot(float64(issue.At.X-w.Point.X), float64(issue.At.Y-w.Point.Y))
		issue.DZ = math.Abs(float64(issue.At.Z - w.Point.Z))
		issue.Reason = fmt.Sprintf("the run's walk answers walk:%s from %.1f %.1f %.1f: the point is %.1f yd from the navmesh, nearest %.1f %.1f %.1f",
			route.Kind, cur[0], cur[1], cur[2], route.EndDistance, issue.At.X, issue.At.Y, issue.At.Z)
		if route.Reason != "" {
			issue.Reason += " (" + route.Reason + ")"
		}
		out.Issues = append(out.Issues, issue)
		break
	}
	return out, nil
}
