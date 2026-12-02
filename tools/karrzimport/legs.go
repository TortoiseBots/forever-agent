package main

// The route chain: split at jumps, pick the wing, judge every hop on the ForeverCore tiles, then use it leg by leg.
//
// A leg's start is the driver's own rule (dungeon.Plan.LegStart): the previous leg's boss position when it has one,
// else its `to`; leg 0 starts at the entrance. Its end is its `to`. A candidate is the nearest crumb to the start
// within 60 yd and the nearest crumb to the end within 80 yd in one chain component, taken in chain order (his chains
// run some legs backwards). A candidate whose walk is more than 3 x the straight line + 80 yd is refused.
//
// Our own leg is walked first, hop by hop, with the same client route plan-check uses. When it walks it is kept
// untouched. Only when it fails and the candidate walks completely does the candidate replace the leg's plain via;
// a `direct`, `exact` or `check_skip` waypoint of ours (and the special hop it belongs to) is kept. When the candidate
// does not walk either, our leg stays and is flagged.

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

const (
	chainJumpYd    = 60.0 // a jump over this splits the chain
	candidateSyYd  = 60.0 // the start crumb's radius
	candidateEndYd = 80.0 // the end crumb's radius
	floatAboveYd   = 2.0  // a crumb more than this above its floor is dropped
	floorBandYd    = 10.0 // how far up and down the floor lookup looks
	arriveYd       = 2.0  // the run's arrival radius: a nearer hop plans no path
	exactArriveYd  = 1.5  // the driver's directArrive: an exact launch point is stood on within this many yards
)

// walkRouter is the client's own route (navmesh.Planner.PathTo); tests use a fake.
type walkRouter interface {
	PathTo(mapID uint32, from, to navmesh.Vec3) (navmesh.Route, error)
}

// hopChecker is what the chain check needs from a planner: the floor under a crumb and the walk between two crumbs.
// navmesh.Planner implements it; tests use a fake to prove both rules without tile files.
type hopChecker interface {
	walkRouter
	Floors(mapID uint32, x, y, lo, hi float32) ([]navmesh.Floor, error)
}

// chain is the selected wing's crumbs after the hop check.
type chain struct {
	crumbs      []crumb
	comps       [][]int // indexes into crumbs
	walkChecked bool
	dropped     []crumbDrop
	hops        []hopResult
	notes       []string
}

type crumbDrop struct {
	Seq    int
	Z      float32
	FloorZ float32
	Above  float64
	Reason string
}

type hopResult struct {
	FromSeq, ToSeq int
	Kind           string
	OK             bool
	Reason         string
}

// newChain filters the parsed rows to one wing and splits it at long jumps.
func newChain(r *route, entrance dungeon.Point) *chain {
	c := &chain{crumbs: r.rows}
	if len(c.crumbs) == 0 {
		return c
	}
	comps := splitComponents(c.crumbs)
	if len(comps) > 1 {
		pick := nearestComponent(comps, c.crumbs, entrance)
		c.notes = append(c.notes, fmt.Sprintf("the rows split into %d components at %0.f yd jumps; picked the one nearest the entrance (%d crumbs, seq %d-%d)",
			len(comps), chainJumpYd, len(comps[pick]), c.crumbs[comps[pick][0]].Seq, c.crumbs[comps[pick][len(comps[pick])-1]].Seq))
		c.crumbs = append([]crumb(nil), keepIndexes(c.crumbs, comps[pick])...)
	}
	c.comps = splitComponents(c.crumbs)
	return c
}

// splitComponents splits at hops longer than chainJumpYd; every crumb belongs to exactly one component.
func splitComponents(crumbs []crumb) [][]int {
	if len(crumbs) == 0 {
		return nil
	}
	out := [][]int{{0}}
	for i := 1; i < len(crumbs); i++ {
		if dist3(crumbs[i-1].P, crumbs[i].P) > chainJumpYd {
			out = append(out, []int{i})
			continue
		}
		last := len(out) - 1
		out[last] = append(out[last], i)
	}
	return out
}

func keepIndexes(crumbs []crumb, idx []int) []crumb {
	out := make([]crumb, 0, len(idx))
	for _, i := range idx {
		out = append(out, crumbs[i])
	}
	return out
}

func nearestComponent(comps [][]int, crumbs []crumb, at dungeon.Point) int {
	best, bestD := 0, math.Inf(1)
	for ci, comp := range comps {
		for _, i := range comp {
			if d := dist3(at, crumbs[i].P); d < bestD {
				best, bestD = ci, d
			}
		}
	}
	return best
}

// checkHops walks every crumb hop with the client's route. A crumb more than floatAboveYd above its floor is dropped;
// a hop that does not complete splits the component. A route the planner cannot answer is returned as an error, and
// walkChecked stays false: the chain was not judged.
func (c *chain) checkHops(pl hopChecker, mapID uint32) error {
	c.walkChecked = false
	for i := range c.crumbs {
		cr := &c.crumbs[i]
		floors, err := pl.Floors(mapID, cr.P.X, cr.P.Y, cr.P.Z-float32(floorBandYd), cr.P.Z+float32(floorBandYd))
		if err != nil {
			return err
		}
		if len(floors) == 0 {
			continue // no floor within the band: the hop walk is the judge
		}
		floor := floors[0]
		for _, f := range floors[1:] {
			if math.Abs(float64(f.Z-cr.P.Z)) < math.Abs(float64(floor.Z-cr.P.Z)) {
				floor = f
			}
		}
		above := float64(cr.P.Z - floor.Z)
		if above > floatAboveYd {
			cr.Dropped = fmt.Sprintf("%.1f yd above its floor (z %.1f, floor %.1f)", above, cr.P.Z, floor.Z)
			c.dropped = append(c.dropped, crumbDrop{Seq: cr.Seq, Z: cr.P.Z, FloorZ: floor.Z, Above: above, Reason: "above its floor"})
		}
	}

	var alive []crumb
	for _, cr := range c.crumbs {
		if cr.Dropped == "" {
			alive = append(alive, cr)
		}
	}
	c.comps = nil
	var comp []int
	for i := range alive {
		if i > 0 {
			if dist3(alive[i-1].P, alive[i].P) > chainJumpYd {
				c.comps = append(c.comps, comp)
				comp = nil
			} else {
				route, err := pl.PathTo(mapID, navVec(alive[i-1].P), navVec(alive[i].P))
				if err != nil {
					return err
				}
				c.hops = append(c.hops, hopResult{FromSeq: alive[i-1].Seq, ToSeq: alive[i].Seq, Kind: string(route.Kind), OK: route.Kind == navmesh.RouteComplete, Reason: route.Reason})
				if route.Kind != navmesh.RouteComplete {
					c.comps = append(c.comps, comp)
					comp = nil
				}
			}
		}
		comp = append(comp, i)
	}
	if len(comp) > 0 {
		c.comps = append(c.comps, comp)
	}
	c.crumbs = alive
	c.walkChecked = true
	return nil
}

// chainSummary is the chain part of the report.
type chainSummary struct {
	Crumbs      int
	Components  int
	WalkChecked bool
	Dropped     []crumbDrop
	Hops        []hopResult
	Notes       []string
}

func (c *chain) summary() chainSummary {
	return chainSummary{
		Crumbs:      len(c.crumbs),
		Components:  len(c.comps),
		WalkChecked: c.walkChecked,
		Dropped:     c.dropped,
		Hops:        c.hops,
		Notes:       c.notes,
	}
}

// candidate is one leg's possible replacement via.
type candidate struct {
	comp     int
	idx      []int // indexes into chain.crumbs, in walking order
	startD   float64
	endD     float64
	pathLen  float64
	straight float64
}

func (c *candidate) seqs(ch *chain) []int {
	out := make([]int, 0, len(c.idx))
	for _, i := range c.idx {
		out = append(out, ch.crumbs[i].Seq)
	}
	return out
}

// findCandidate looks for the leg's crumb span. It reports the best candidate and, when none fits, why.
func (ch *chain) findCandidate(start, end dungeon.Point) (*candidate, string) {
	straight := dist3(start, end)
	var best *candidate
	var why []string
	for ci, comp := range ch.comps {
		i, dS := nearestIn(comp, ch.crumbs, start)
		if dS > candidateSyYd {
			why = append(why, fmt.Sprintf("component %d: no crumb within %.0f yd of the start (nearest %.1f)", ci, candidateSyYd, dS))
			continue
		}
		j, dE := nearestIn(comp, ch.crumbs, end)
		if dE > candidateEndYd {
			why = append(why, fmt.Sprintf("component %d: no crumb within %.0f yd of the end (nearest %.1f)", ci, candidateEndYd, dE))
			continue
		}
		lo, hi := i, j
		if i > j {
			lo, hi = j, i
		}
		idx := make([]int, 0, hi-lo+1)
		if i <= j {
			for k := lo; k <= hi; k++ {
				idx = append(idx, comp[k])
			}
		} else {
			for k := hi; k >= lo; k-- {
				idx = append(idx, comp[k])
			}
		}
		pathLen := dS
		for k := 1; k < len(idx); k++ {
			pathLen += dist3(ch.crumbs[idx[k-1]].P, ch.crumbs[idx[k]].P)
		}
		pathLen += dE
		if pathLen > 3*straight+80 {
			why = append(why, fmt.Sprintf("component %d: crumb path %.0f yd > 3 x %.0f + 80", ci, pathLen, straight))
			continue
		}
		cand := &candidate{comp: ci, idx: idx, startD: dS, endD: dE, pathLen: pathLen, straight: straight}
		if best == nil || cand.startD+cand.endD < best.startD+best.endD {
			best = cand
		}
	}
	if best != nil {
		return best, ""
	}
	if len(why) == 0 {
		why = append(why, "the chain has no component")
	}
	return nil, joinReasons(why)
}

// nearestIn returns the nearest crumb's position in the component and its distance.
func nearestIn(comp []int, crumbs []crumb, at dungeon.Point) (int, float64) {
	best, bestD := 0, math.Inf(1)
	for pos, i := range comp {
		if d := dist3(at, crumbs[i].P); d < bestD {
			best, bestD = pos, d
		}
	}
	return best, bestD
}

func joinReasons(rs []string) string {
	out := rs[0]
	for _, r := range rs[1:] {
		out += "; " + r
	}
	return out
}

// hopPoint is one point of a planned hop chain: skipWalk exempts the hop into it (a direct step, a check_skip hop or
// a gm_cross), and exact marks a launch point, which is always walked and must be reached within exactArriveYd.
type hopPoint struct {
	p        dungeon.Point
	skipWalk bool
	exact    bool
}

// hopPointsOf builds a leg's hop chain: its via, then its `to`.
func hopPointsOf(via []dungeon.Waypoint, to dungeon.Point) []hopPoint {
	out := make([]hopPoint, 0, len(via)+1)
	for _, w := range via {
		out = append(out, hopPoint{p: w.Point, skipWalk: walkSkipped(w), exact: w.Exact})
	}
	return append(out, hopPoint{p: to})
}

// walkPoints plans the hops start -> points..., reporting the count and the first failure. A point marked skipWalk is
// exempt from the walk (a direct step, a check_skip hop or a gm_cross): the party stands there, but no route is asked
// for. An exact point is not skipped: it is where the direct step is launched from, so the walk into it is judged
// against the driver's own arrival tolerance. A hop within the run's arrival radius plans nothing.
func walkPoints(w walkRouter, mapID uint32, start dungeon.Point, points []hopPoint) (planned int, ok bool, first string, err error) {
	cur := start
	for i, hp := range points {
		if hp.skipWalk {
			cur = hp.p
			continue
		}
		d := dist3(cur, hp.p)
		if hp.exact {
			// The exact arrival tolerance replaces the run's: an exact point the leader already stands on needs no
			// walk, and one it stands within arriveYd of is still walked.
			if d == 0 {
				continue
			}
		} else if d <= arriveYd {
			continue
		}
		planned++
		route, err := w.PathTo(mapID, navVec(cur), navVec(hp.p))
		if err != nil {
			return planned, false, "", err
		}
		if route.Kind != navmesh.RouteComplete {
			return planned, false, fmt.Sprintf("hop %d to %.1f %.1f %.1f answers walk:%s%s",
				i+1, hp.p.X, hp.p.Y, hp.p.Z, route.Kind, reasonSuffix(route.Reason)), nil
		}
		if hp.exact {
			if end := pointOfVec(route.End); dist3(end, hp.p) > exactArriveYd {
				return planned, false, fmt.Sprintf("hop %d ends %.1f yd from its exact point; the driver stands within %.1f",
					i+1, dist3(end, hp.p), exactArriveYd), nil
			}
		}
		cur = pointOfVec(route.End)
	}
	return planned, true, "", nil
}

func reasonSuffix(r string) string {
	if r == "" {
		return ""
	}
	return " (" + r + ")"
}

func navVec(p dungeon.Point) navmesh.Vec3 { return navmesh.Vec3{p.X, p.Y, p.Z} }

func pointOfVec(v navmesh.Vec3) dungeon.Point { return dungeon.Point{X: v[0], Y: v[1], Z: v[2]} }

// legReport is one leg's walk result. Replaced says this run wrote the leg's via from the source's crumbs (a leg
// that already carried a crumb note keeps it but was not replaced).
type legReport struct {
	Index      int
	Name       string
	Source     string
	CrumbSeqs  []int
	CrumbNote  string // the seq span a retained crumb note names; CrumbSeqs is empty because this run wrote none
	Replaced   bool
	OurPlanned int
	OurOK      bool
	OurIssue   string
	HisPlanned int
	HisOK      bool
	HisIssue   string
	Reason     string
}

// legWalk judges each leg and writes the walk notes. folded are the points the spawn audit moved into a leg from the
// legs it removed: a replacement via must keep them.
func legWalk(p *dungeon.Plan, ch *chain, w walkRouter, mapID uint32, rep *report, folded map[int][]dungeon.Point) {
	rep.Legs = make([]legReport, 0, len(p.Legs))
	for li := range p.Legs {
		l := &p.Legs[li]
		start, _ := p.LegStart(li)
		lr := legReport{Index: li, Name: legName(l, li)}
		if w == nil {
			lr.Source = "ours (not walked: no --mmaps)"
			lr.OurOK = false
			lr.OurIssue = "the walk was not checked: --mmaps was not given"
			rep.Legs = append(rep.Legs, lr)
			continue
		}
		planned, ok, issue, err := walkPoints(w, mapID, start, hopPointsOf(l.Via, l.To))
		lr.OurPlanned, lr.OurOK, lr.OurIssue = planned, ok, issue
		if err != nil {
			// The planner could not answer, so nothing about this leg was judged: it is not "ours" (walked) and not
			// "Karrz crumbs" (walked and refused) either.
			lr.Source = "unchecked"
			lr.Reason = err.Error()
			rep.Legs = append(rep.Legs, lr)
			setLegWalkNote(l, "walk: unchecked")
			continue
		}
		cand, why := ch.findCandidate(start, l.To)
		if ok {
			// The leg walks. A leg that already names the source's crumbs keeps that note: its via is unchanged, so
			// this run judged the walk, it did not replace the points, and the credit must survive later reruns whose
			// route selection no longer matches the candidate.
			if prev := legWalkNote(l); strings.HasPrefix(prev, "walk: Karrz ") {
				lr.Source = strings.TrimPrefix(prev, "walk: ")
				lr.CrumbNote = crumbNoteSpan(prev)
				rep.Legs = append(rep.Legs, lr)
				continue
			}
			lr.Source = "ours"
			setLegWalkNote(l, "walk: ours")
			rep.Legs = append(rep.Legs, lr)
			continue
		}
		if cand == nil {
			lr.Source = "ours (Karrz crumbs do not walk)"
			lr.Reason = why
			setLegWalkNote(l, "walk: ours (Karrz crumbs do not walk)")
			rep.Legs = append(rep.Legs, lr)
			continue
		}
		hisPts := make([]hopPoint, 0, len(cand.idx)+1)
		for _, i := range cand.idx {
			hisPts = append(hisPts, hopPoint{p: ch.crumbs[i].P})
		}
		hisPts = append(hisPts, hopPoint{p: l.To})
		hisPlanned, hisOK, hisIssue, err := walkPoints(w, mapID, start, hisPts)
		lr.HisPlanned, lr.HisOK, lr.HisIssue = hisPlanned, hisOK, hisIssue
		if err != nil || !hisOK {
			lr.Source = "ours (Karrz crumbs do not walk)"
			if err != nil {
				lr.Reason = err.Error()
			} else {
				lr.Reason = "his crumb walk fails: " + hisIssue
			}
			setLegWalkNote(l, "walk: ours (Karrz crumbs do not walk)")
			rep.Legs = append(rep.Legs, lr)
			continue
		}
		via, err := swappedVia(l.Via, ch, cand)
		if err == nil {
			err = foldedKept(via, folded[li])
		}
		if err == nil {
			err = validateVia(mapID, start, l.To, via)
		}
		var finalPlanned int
		var finalOK bool
		var finalIssue string
		if err == nil {
			// The route that will be written, special hops included: the bare crumb walk is not enough, because a
			// reinserted direct or exact waypoint changes the hop on each side of it.
			finalPlanned, finalOK, finalIssue, err = walkPoints(w, mapID, start, hopPointsOf(via, l.To))
		}
		if err == nil && !finalOK {
			err = fmt.Errorf("the swapped walk fails: %s", finalIssue)
		}
		if err != nil {
			lr.Source = "ours (Karrz crumbs do not walk)"
			lr.Reason = err.Error()
			setLegWalkNote(l, "walk: ours (Karrz crumbs do not walk)")
			rep.Legs = append(rep.Legs, lr)
			continue
		}
		lr.HisPlanned, lr.HisOK, lr.HisIssue = finalPlanned, finalOK, finalIssue
		l.Via = via
		first, last := ch.crumbs[cand.idx[0]], ch.crumbs[cand.idx[len(cand.idx)-1]]
		lr.CrumbSeqs = cand.seqs(ch)
		lr.Replaced = true
		lr.Source = fmt.Sprintf("Karrz %s seq %d-%d", first.File, first.Seq, last.Seq)
		setLegWalkNote(l, "walk: "+lr.Source)
		rep.Legs = append(rep.Legs, lr)
	}
}

// legWalkNote is the leg's one walk note, or "".
func legWalkNote(l *dungeon.Leg) string {
	for _, n := range l.Notes {
		if strings.HasPrefix(n, "walk: ") {
			return n
		}
	}
	return ""
}

// crumbNoteSpan reads the seq endpoints a retained crumb note names ("walk: Karrz <file> seq A-B"), for the report. It
// never rebuilds the sequence ids: a route may number its rows sparsely, so the endpoints stand for the walk.
func crumbNoteSpan(note string) string {
	i := strings.LastIndex(note, " seq ")
	if i < 0 {
		return ""
	}
	span := note[i+len(" seq "):]
	from, to, ok := strings.Cut(span, "-")
	if !ok {
		return ""
	}
	if _, err := strconv.Atoi(from); err != nil {
		return ""
	}
	if _, err := strconv.Atoi(to); err != nil {
		return ""
	}
	return "seq " + from + "-" + to
}

// foldedKept refuses a swapped via that lost a point the spawn audit folded into the leg, or reordered them: those
// points are the walk of removed legs, not crumbs to replace.
func foldedKept(via []dungeon.Waypoint, anchors []dungeon.Point) error {
	if len(anchors) == 0 {
		return nil
	}
	k := 0
	for _, w := range via {
		if k < len(anchors) && nearPoint(w.Point, anchors[k]) {
			k++
		}
	}
	if k != len(anchors) {
		return fmt.Errorf("the swapped via does not keep the %d folded walk point(s) of removed legs", len(anchors)-k)
	}
	return nil
}

func nearPoint(a, b dungeon.Point) bool {
	return dist3(a, b) < 0.01
}

// isSpecial says whether a waypoint is one of ours the swap must keep as a block, with the hop it launches: a direct
// or gm_cross step, an exact launch point or a check_skip hop.
func isSpecial(w dungeon.Waypoint) bool {
	return w.Direct || w.GMCross || w.Exact || w.CheckSkip != ""
}

// walkSkipped says the hop into a waypoint is not asked of the planner: a direct or gm_cross destination, whose step
// is a line, or a check_skip hop. An exact waypoint is walked to even when it also carries check_skip: the lead bot
// must stand on it before the step is sent, so its approach has to be reachable.
func walkSkipped(w dungeon.Waypoint) bool {
	if w.Exact {
		return false
	}
	return w.Direct || w.GMCross || w.CheckSkip != ""
}

// swappedVia builds the leg's new via: the candidate's crumbs with every special block of ours kept in its place.
// A special block is a run of consecutive special waypoints (an `exact` waypoint and the `direct` step it launches
// stay together), so no crumb is ever inserted into a special hop. A direct step that launches from an ordinary
// waypoint of ours takes that waypoint into its block: moving the launch point would move the straight line.
func swappedVia(ours []dungeon.Waypoint, ch *chain, cand *candidate) ([]dungeon.Waypoint, error) {
	crumbs := make([]dungeon.Waypoint, 0, len(cand.idx))
	for _, i := range cand.idx {
		crumbs = append(crumbs, dungeon.Waypoint{Point: ch.crumbs[i].P})
	}
	hasSpecial := false
	for _, w := range ours {
		if isSpecial(w) {
			hasSpecial = true
			break
		}
	}
	if !hasSpecial {
		return crumbs, nil
	}
	type block struct{ lo, hi int } // ours[lo:hi]
	var blocks []block
	for i := 0; i < len(ours); i++ {
		if !isSpecial(ours[i]) {
			continue
		}
		lo := i
		for i < len(ours) && isSpecial(ours[i]) {
			i++
		}
		// A direct step starts where the party stands: when it is the block's first waypoint, an ordinary waypoint of
		// ours before it is its launch point, and the block starts there. A gm_cross has no launch point (the party
		// is moved onto it), and an `exact` one is already the block's first point.
		if lo > 0 && ours[lo].Direct && !ours[lo].GMCross && !isSpecial(ours[lo-1]) {
			lo--
		}
		blocks = append(blocks, block{lo: lo, hi: i})
	}
	out := make([]dungeon.Waypoint, 0, len(crumbs)+len(ours))
	pos := 0
	for _, b := range blocks {
		idx := nearestCrumbFrom(crumbs, pos, ours[b.lo].Point)
		out = append(out, crumbs[pos:idx]...)
		out = append(out, ours[b.lo:b.hi]...)
		pos = idx
	}
	out = append(out, crumbs[pos:]...)
	return out, nil
}

// nearestCrumbFrom returns the index of the crumb nearest to at, looking from index from on. When none is left the
// crumb list is exhausted and the block goes at the end.
func nearestCrumbFrom(crumbs []dungeon.Waypoint, from int, at dungeon.Point) int {
	if from >= len(crumbs) {
		return len(crumbs)
	}
	best, bestD := from, math.Inf(1)
	for i := from; i < len(crumbs); i++ {
		if d := dist3(at, crumbs[i].Point); d < bestD {
			best, bestD = i, d
		}
	}
	return best
}

// validateVia loads a one-leg plan with the new via, so the loader's own rules (a direct step's limits, an exact
// waypoint only before a direct one) judge the swap before it reaches the plan file.
func validateVia(mapID uint32, start, end dungeon.Point, via []dungeon.Waypoint) error {
	// A leg must hold one thing besides its `to`; the dummy pull is far from the via and the loader only judges the
	// walk points here.
	one := &dungeon.Plan{Version: dungeon.Version, Name: "via_check", Map: mapID, Entrance: start}
	one.Legs = []dungeon.Leg{{To: end, Via: via, PullGroups: []dungeon.PullGroup{{
		Entries: []uint32{1}, Positions: []dungeon.Point{end},
	}}}}
	b, err := dungeon.Marshal(one)
	if err != nil {
		return err
	}
	return validatePlan(b)
}
