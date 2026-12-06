package driver

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/tactics"
)

// The driver's own geometry: how far from a group's plan positions a unit may stand and still be a member, how far the
// commander may stand from a group's centre and judge it, and how near a hostile has to come to the next walked segment
// to be a hazard.
const (
	DefaultPackRadius = 25.0
	GroupViewYd       = 60.0
	HazardYd          = 20.0
	PatrolClearYd     = 25.0
	SegmentYd         = 25.0
	ArrivedYd         = 2.0
	PortalArriveYd    = 15.0
	MasterFollowYd    = 20.0
	PriestFollowYd    = 25.0
	VoidwalkerEntry   = 8996
	VoidwalkerNearYd  = 10.0
	// MoveClearMarginYd is the margin a bot's move line keeps outside a pack's radius: a bot ordered toward the
	// commander may not be routed within the group's radius (the plan's, or DefaultPackRadius 25 yd) plus this 10 yd.
	MoveClearMarginYd = 10.0
	// RetreatStepYd bounds one step of the commander's walk back toward a straggler behind an uncleared pack.
	RetreatStepYd = 20.0
)

// PlanRefusal names a plan field this round does not run. The command refuses such a plan before it calls any port
// (exit 2): a plan whose steps, holds, ambushes or optional legs are silently left out would run a different dungeon
// than the one its author wrote.
type PlanRefusal struct {
	Where string // the field's path, e.g. legs[2].pull_groups[3].hold
	Field string
	Why   string
}

func (e *PlanRefusal) Error() string {
	if e.Why != "" {
		return fmt.Sprintf("%s: %s: %s", e.Where, e.Field, e.Why)
	}
	return fmt.Sprintf("%s: %s is not run by this round", e.Where, e.Field)
}

// Portal is the entrance portal on the outer map. Reach is the plan's portal.radius (the area trigger's reach): a walk
// that ends within ReachAt of Pos has entered the trigger, so the entrance may be taken from there.
type Portal struct {
	Map   uint32
	Pos   Vec3
	Reach float64
	// Center is the trigger's own centre (the plan's portal.center), nil when Pos is the centre. Pos may stand off it: a
	// walkable point is all a walk can reach, and the centre itself can lie on a polygon no walk reaches.
	Center *Vec3
}

// ReachAt is the distance around Pos within which a character is inside the trigger: Reach when the plan gives no centre,
// else Reach less how far Pos stands off the centre (dungeon.Portal.ReachFromPoint).
func (p *Portal) ReachAt() float64 {
	if p.Center == nil {
		return p.Reach
	}
	dx, dy, dz := float64(p.Pos[0]-p.Center[0]), float64(p.Pos[1]-p.Center[1]), float64(p.Pos[2]-p.Center[2])
	return math.Max(0, p.Reach-math.Sqrt(dx*dx+dy*dy+dz*dz))
}

// Box is a region the party must never stand in or walk through (the plan's avoid boxes: ground that kills although the
// map data calls it walkable).
type Box struct {
	Min, Max Vec3
}

// Contains reports whether p lies inside the box.
func (b Box) Contains(p Vec3) bool {
	return p[0] >= b.Min[0] && p[0] <= b.Max[0] && p[1] >= b.Min[1] && p[1] <= b.Max[1] && p[2] >= b.Min[2] && p[2] <= b.Max[2]
}

// Hits reports whether the segment from a to c touches the box: an end inside it counts, and so does a segment that
// only grazes a face (the slab test's interval is closed). A degenerate segment is the point it names.
func (b Box) Hits(a, c Vec3) bool {
	lo, hi := 0.0, 1.0
	for i := range 3 {
		from, d := float64(a[i]), float64(c[i])-float64(a[i])
		if d == 0 {
			if from < float64(b.Min[i]) || from > float64(b.Max[i]) {
				return false
			}
			continue
		}
		t1 := (float64(b.Min[i]) - from) / d
		t2 := (float64(b.Max[i]) - from) / d
		if t1 > t2 {
			t1, t2 = t2, t1
		}
		lo = math.Max(lo, t1)
		hi = math.Min(hi, t2)
		if lo > hi {
			return false
		}
	}
	return true
}

// Route is the part of a dungeon plan the driver runs: the legs, their packs and patrols, and the boss of each leg.
type Route struct {
	Name         string
	Map          uint32
	Entrance     Vec3
	Trigger      uint32
	EntranceTele string
	OutsideTele  string
	Portal       *Portal
	// OutsideRoute are the plan's points on the portal's map, walked in order before the portal by TRAVEL and by the
	// recovery after a release. Empty: straight to the portal.
	OutsideRoute []Vec3
	// LevelLo and LevelHi are the plan's level band; 0, 0 when the plan gives none.
	LevelLo, LevelHi int
	Fleers           map[uint32]bool
	Avoid            []Box
	Legs             []Leg
	// Raid is a raid watch's group: the plan's raid block (its size and the role split the plan plans for). Nil in every
	// other mode, which refuses a raid plan.
	Raid *dungeon.RaidSpec
	// TankMinHP is the plan's least tank max health. A player run reads it in FORM and stops a weaker tank
	// (tank-too-weak); the other modes refuse the field.
	TankMinHP int
	// KillFirst is the plan's kill order, best first. A player run puts the skull on the first entry of it that is
	// in the pack (P2b); the other modes refuse the field.
	KillFirst []uint32
	// CCPriority, CCAlways and NoCC are the plan's crowd-control lists, filled in the player modes only (the other
	// modes refuse them). A player run marks at most one Moon unit per pull from them: a cc_always entry at any pack
	// size, else a cc_priority entry when the pack holds at least PlayCCBigPack live members, never a no_cc entry.
	CCPriority []uint32
	CCAlways   []uint32
	NoCC       []uint32
	// BossEntries holds every leg's boss entry in the player modes: the Moon mark never goes on a boss's unit.
	BossEntries map[uint32]bool
	// MaxMinutes is the run's time budget. A player run sets it by plan name (90/150/120, D-14); the other modes
	// take the command's own default.
	MaxMinutes int
	// Notes are the plan fields a player run accepted without acting on them (a boss's move_out ground effects,
	// D-8), so the run's record can say so once instead of dropping them silently.
	Notes []string
}

// Leg is one stretch of the dungeon: walk the via points and To, clear the groups in order, then kill the boss.
type Leg struct {
	Index int
	Name  string
	To    Vec3
	Via   []Vec3
	// ViaExact and ViaDirect are a player run's reading of the via points (nil in the other modes, which refuse a
	// plan carrying either): an exact point is stood on within PlayExactYd before the walk goes on, and a direct one
	// is a straight-line hop the map data has no link for.
	ViaExact  []bool
	ViaDirect []bool
	Start     Vec3 // where a wiped party comes back to: the previous leg's end, or the entrance
	Groups    []Group
	Boss      *Boss
	// Steps are the leg's scripted steps in plan order (P4): they run once the leg's packs are down and before its
	// boss, as the module's own stepper orders them.
	Steps []Step
	// Skip lists entries the leg never pulls or waits for.
	Skip map[uint32]bool
}

// Group is one pack of the plan.
type Group struct {
	ID        int
	Leg       int
	Index     int
	Entries   []uint32
	Positions []Vec3
	Radius    float32
	// MemberRadius is the plan's member_radius: the radius the pack match uses where the plan sets one, because the
	// exported row's Radius must cover the whole group from its mean centre while the match works from the positions.
	MemberRadius float32
	Approach     []Vec3
	Patrol       *Patrol
	// StandPull is the plan's stand_pull on a group that declares its own patrol (a patrol's own pull): position holds
	// the party at the group's stand until a unit of the group comes within the group's radius (the patrol walking its
	// loop) and pulls it there. A patrol that does not come within the patrol budget skips the group with the note
	// "patrol not met: <entry> after N s"; it is never a pause. False for every other group: a stand pull without a
	// patrol is refused by the route.
	StandPull bool
	Centre    Vec3
}

// RadiusYd is the group's radius in yards, the plan's or the driver's default.
func (g Group) RadiusYd() float32 {
	if g.Radius > 0 {
		return g.Radius
	}
	return DefaultPackRadius
}

// MatchRadiusYd is the radius a member may stand from one of the group's positions: the plan's member_radius when it
// has one, else RadiusYd.
func (g Group) MatchRadiusYd() float32 {
	if g.MemberRadius > 0 {
		return g.MemberRadius
	}
	return g.RadiusYd()
}

// Patrol is a group of mobs that walks a fixed path.
type Patrol struct {
	Entries []uint32
	Path    []Vec3
	PeriodS float64
}

// Boss is the leg's boss; First lists the entries to kill before the boss itself.
type Boss struct {
	Leg      int
	Entry    uint32
	Pos      Vec3
	First    []uint32
	Radius   float32
	Approach []Vec3
	// WaitS is the plan's wait for a patrolling boss; a watch route keeps it (the module runs the wait), the run
	// route refuses it.
	WaitS float64
	// Patrol is the boss's own beat: the player run sweeps it once the wait is up and the boss is not seen.
	Patrol *Patrol
	// Tactics is the plan's fight tactics for the boss, filled in the player modes only (the run mode refuses them):
	// the player run orders its kill order and never_target, and leaves the cast's circle itself (move_out).
	Tactics *tactics.Tactics
}

// ErrUnknownLeg marks a --last-leg name that the plan has no leg for.
var ErrUnknownLeg = errors.New("unknown leg")

type unknownLegError struct{ msg string }

func (e unknownLegError) Error() string        { return e.msg }
func (e unknownLegError) Is(target error) bool { return target == ErrUnknownLeg }

// LoadRoute reads a dungeon plan file and builds the driver's view of it for a run this client leads: the plan's
// in-fight run fields are refused, because this driver does not run them.
func LoadRoute(path string) (*Route, error) { return loadRoute(path, modeRun, "") }

// LoadWatchRoute reads a dungeon plan file for dungeon-watch: the module's own run executes the fight, so the plan's
// in-fight run fields are accepted unchanged (the loader has validated them).
func LoadWatchRoute(path string) (*Route, error) { return loadRoute(path, modeWatch, "") }

// LoadRaidWatchRoute reads a raid plan file for forever raid-watch: a watch route whose plan must be a raid, with its
// raid block kept as the group's size (Route.Raid).
func LoadRaidWatchRoute(path string) (*Route, error) { return loadRoute(path, modeRaidWatch, "") }

// LoadPlayRoute reads a dungeon plan file for dungeon-play: the player run leads the fights itself and refuses what it
// cannot run (NewPlayRoute).
func LoadPlayRoute(path string) (*Route, error) { return loadRoute(path, modePlay, "") }

// LoadPlayRaidRoute reads a raid plan file for a player-led raid run: the same player run, with the plan's raid block
// as the group it leads (NewPlayRaidRoute).
func LoadPlayRaidRoute(path string) (*Route, error) { return loadRoute(path, modePlayRaid, "") }

// LoadPlayRaidRouteUntil reads a raid plan file for a player-led raid run ending after lastLeg: legs after lastLeg
// stay in the route for stranger counting without refusing their boss fields.
func LoadPlayRaidRouteUntil(path, lastLeg string) (*Route, error) {
	return loadRoute(path, modePlayRaid, lastLeg)
}

func loadRoute(path string, mode routeMode, lastLeg string) (*Route, error) {
	p, err := dungeon.Load(path)
	if err != nil {
		return nil, err
	}
	return newRoute(p, mode, lastLeg)
}

// NewRoute builds the driver's view of a loaded plan for a run this client leads. Every field the driver cannot run is
// a PlanRefusal; the returned route is nil when there is one (a partial route would look runnable). A field is either
// read by the driver or, when the plan sets it to a non-default value, refused by name: a plan whose crowd control,
// kill order, holds or skips were silently left out would run a different dungeon than the one its author wrote. This
// includes the plan's in-fight run fields (kill_first, cc_priority, cc_always, no_cc, summoned_kill_first,
// tank_min_hp and a boss's tactics): they belong to whoever runs the fight, and this driver does not. NewWatchRoute is
// the one exception, for a run the server module's own bot executes. Five more groups are not run inputs and so are
// not refused: the plan's name, status and notes (descriptions), its level band and hire composition (party
// preparation happens before this driver), and entrance_tele, skip_export, a via's check_skip and a patrol's
// period_s/source/period_estimate (they belong to the remote entry mode, to plan-check or to plan-export; the driver
// enters through Portal or EnterAreaTrigger and gates a patrol by its live units, not by its period).
func NewRoute(p *dungeon.Plan) (*Route, error) { return newRoute(p, modeRun, "") }

// NewWatchRoute is NewRoute for dungeon-watch: the run is the server module's own bot's, so the plan's in-fight run
// fields are part of its inputs and are accepted unchanged, and so are the module's own movement and waiting: a
// straight-line or stand-on-the-point hop and a boss wait for a patrolling boss (Wailing Caverns). The loader has
// validated them (ranges, the kill_first/cc_priority rule, the summoned subset); this client neither rewrites nor acts
// on them.
func NewWatchRoute(p *dungeon.Plan) (*Route, error) { return newRoute(p, modeWatch, "") }

// NewPlayRoute is NewRoute for the player run: the party is the owner's four bots and this character, and the run
// walks the plan's legs and pulls its packs itself (P2b). It accepts the in-fight fields the run uses (a kill order,
// the tank preflight, the crowd-control lists and the bosses' fight tactics) and acts on them: the skull and cross
// follow the kill order, one Moon unit is marked per pull from the crowd-control lists, the boss order takes the
// tactics' kill order and never_target, and the leader leaves a boss's move_out cast. P4 reads a leg's four step kinds
// (use_object, gossip, loot_object and wait_for); the step kinds a player run cannot do are refused by their plan
// path. It still refuses what it cannot run: a hold, an ambush, a stand pull, a leg or pack the map data cannot walk,
// an optional leg, an after-boss step, a raid plan and a one-team plan. The time budget comes from the plan's name
// (playMinutes).
func NewPlayRoute(p *dungeon.Plan) (*Route, error) { return newRoute(p, modePlay, "") }

// NewRaidWatchRoute is NewWatchRoute for a raid plan: the module's own run leads the raid, so the plan's in-fight fields
// are its inputs, and the plan's raid block becomes the group's size and role split (Route.Raid). A plan without kind
// raid and its raid block is refused: raid-watch runs a raid, never a five-bot party.
func NewRaidWatchRoute(p *dungeon.Plan) (*Route, error) { return newRoute(p, modeRaidWatch, "") }

// NewPlayRaidRoute is NewPlayRoute for a raid plan: the player leads the raid group himself, so the plan's raid block
// becomes the group's size and role split (Route.Raid), and every rule of the player run holds unchanged — the same
// accepted steps, the same refusals, the same time budget. A plan without kind raid and its raid block is refused:
// a player-led raid runs a raid, never a five-bot party (NewPlayRoute keeps refusing a raid).
func NewPlayRaidRoute(p *dungeon.Plan) (*Route, error) { return newRoute(p, modePlayRaid, "") }

// NewPlayRaidRouteUntil is NewPlayRaidRoute ending after lastLeg (see LoadPlayRaidRouteUntil).
func NewPlayRaidRouteUntil(p *dungeon.Plan, lastLeg string) (*Route, error) {
	return newRoute(p, modePlayRaid, lastLeg)
}

// routeMode says who runs the fight: this client (modeRun), the server module's own bot (modeWatch), the player
// who leads the party himself (modePlay), the server module's own bot leading a raid (modeRaidWatch) or the player
// who leads the raid group himself (modePlayRaid). It decides which plan fields are inputs and which are refused.
type routeMode int

const (
	modeRun routeMode = iota
	modeWatch
	modePlay
	modeRaidWatch
	modePlayRaid
)

// playerRun says the mode is the player leading the group himself: a five-bot party or a raid. Every rule of the
// player run holds for both, so the checks read this instead of modePlay alone.
func (m routeMode) playerRun() bool { return m == modePlay || m == modePlayRaid }

func newRoute(p *dungeon.Plan, mode routeMode, lastLeg string) (*Route, error) {
	lastIdx := -1
	if lastLeg != "" {
		legNames := make([]string, 0, len(p.Legs))
		for i, pl := range p.Legs {
			legNames = append(legNames, pl.Name)
			if lastIdx < 0 && strings.EqualFold(pl.Name, lastLeg) {
				lastIdx = i
			}
		}
		if lastIdx < 0 {
			return nil, unknownLegError{fmt.Sprintf("--last-leg %q is not a leg of %s (legs: %s)", lastLeg, p.Name, strings.Join(legNames, ", "))}
		}
	}
	var refusals []error
	refuse := func(where, field, why string) {
		refusals = append(refusals, &PlanRefusal{Where: where, Field: field, Why: why})
	}
	// A plan the Forever side blocked cannot be run in any mode: its forever_status names the capability the module
	// lacks (a module without the swim flag a plan's water needs, a server setting the run needs), so the party never
	// enters it.
	if word, _, _ := strings.Cut(p.ForeverStatus, " "); word == dungeon.ForeverBlocked {
		refuse("forever_status", "blocked", p.ForeverStatus)
	}
	if p.Team != "" {
		refuse("team", "team", "a plan limited to one team is not run by this round")
	}
	if p.Kind == dungeon.KindRaid && mode != modeRaidWatch && mode != modePlayRaid {
		refuse("kind", "kind", "this round runs a five-bot dungeon party, not a raid")
	}
	if mode == modeRaidWatch && (p.Kind != dungeon.KindRaid || p.Raid == nil) {
		refuse("kind", "kind", "a raid watch runs a raid plan: kind raid with its raid block")
	}
	if mode == modePlayRaid && (p.Kind != dungeon.KindRaid || p.Raid == nil) {
		refuse("kind", "kind", "a player-led raid runs a raid plan: kind raid with its raid block")
	}
	// The in-fight run fields are the watched module's own inputs; a run this client leads does not run them, so it
	// refuses them rather than silently dropping them. A player run is the party's leader and fights itself: it reads
	// the kill order, the tank preflight and the crowd-control lists, and the bosses' tactics.
	if mode == modeRun {
		if len(p.KillFirst) > 0 {
			refuse("kill_first", "kill_first", "a kill order inside a fight is not run by this round")
		}
		if len(p.CCPriority) > 0 {
			refuse("cc_priority", "cc_priority", "crowd control is not run by this round")
		}
		if len(p.CCAlways) > 0 {
			refuse("cc_always", "cc_always", "crowd control is not run by this round")
		}
		if len(p.NoCC) > 0 {
			refuse("no_cc", "no_cc", "crowd control is not run by this round")
		}
		if len(p.SummonedKillFirst) > 0 {
			refuse("summoned_kill_first", "summoned_kill_first", "a kill order inside a fight is not run by this round")
		}
		if p.TankMinHP != 0 {
			refuse("tank_min_hp", "tank_min_hp", "the tank health preflight is not run by this round")
		}
	}
	if mode.playerRun() && len(p.SummonedKillFirst) > 0 {
		refuse("summoned_kill_first", "summoned_kill_first", "a summoned kill target is not run by this round")
	}
	if p.PullCeiling != 0 {
		refuse("pull_ceiling", "pull_ceiling", "the pull-size ceiling is a plan-check rule, not a run rule")
	}
	if p.Watchdog != nil {
		refuse("watchdog", "watchdog", "the plan's stall levels are not used by this round")
	}
	r := &Route{
		Name:         p.Name,
		Map:          p.Map,
		Entrance:     vec(p.Entrance),
		Trigger:      p.EntranceTrigger,
		EntranceTele: p.EntranceTele,
		OutsideTele:  p.OutsideTele,
		Fleers:       map[uint32]bool{},
	}
	if lo, hi := p.Band(); lo > 0 {
		r.LevelLo, r.LevelHi = lo, hi
	}
	if (mode == modeRaidWatch || mode == modePlayRaid) && p.Raid != nil {
		raid := *p.Raid
		r.Raid = &raid
	}
	for _, f := range p.Fleers {
		r.Fleers[f] = true
	}
	if p.Portal != nil {
		r.Portal = &Portal{Map: p.Portal.Map, Pos: vec(p.Portal.Point), Reach: p.Portal.Reach}
		if p.Portal.Center != nil {
			center := vec(*p.Portal.Center)
			r.Portal.Center = &center
		}
	}
	for _, pt := range p.OutsideRoute {
		r.OutsideRoute = append(r.OutsideRoute, vec(pt))
	}
	for _, b := range p.Avoid {
		r.Avoid = append(r.Avoid, Box{Min: vec(b.Min), Max: vec(b.Max)})
	}
	if mode.playerRun() {
		r.KillFirst = append([]uint32(nil), p.KillFirst...)
		r.CCPriority = append([]uint32(nil), p.CCPriority...)
		r.CCAlways = append([]uint32(nil), p.CCAlways...)
		r.NoCC = append([]uint32(nil), p.NoCC...)
		r.TankMinHP = int(p.TankMinHP)
		r.MaxMinutes = playMinutes(p.Name)
	}
	hasTactics := false
	groundTactics := false
	// gossipBy says a plan's gossip step names a bot to talk: a player run talks itself and notes it once.
	gossipBy := false
	standPullGroups := 0
	maxBodiesGroups := 0
	nextID := 0
	for i, pl := range p.Legs {
		where := fmt.Sprintf("legs[%d]", i)
		l := Leg{Index: i, Name: pl.Name, To: vec(pl.To), Skip: map[uint32]bool{}}
		if i == 0 {
			l.Start = r.Entrance
		} else {
			l.Start = vec(p.Legs[i-1].To)
		}
		if len(pl.Steps) > 0 {
			if !mode.playerRun() {
				refuse(where, "steps", "a step is not run by this round")
			} else {
				for j, s := range pl.Steps {
					st, errs := playStep(fmt.Sprintf("%s.steps[%d]", where, j), s)
					refusals = append(refusals, errs...)
					if len(errs) > 0 {
						continue
					}
					l.Steps = append(l.Steps, st)
					if g := st.Gossip; g != nil && g.By != "" && g.By != dungeon.GossipByAgent {
						gossipBy = true
					}
				}
			}
		}
		if len(pl.AfterBoss) > 0 {
			refuse(where, "after_boss", "a step after the boss is not run by this round")
		}
		if pl.Optional != nil {
			refuse(where, "optional", "an optional leg is not run by this round")
		}
		if len(pl.Leave) > 0 {
			refuse(where, "leave", "spawns to leave alone are not run by this round")
		}
		if pl.NeedsWalk {
			refuse(where, "needs_walk", "the leg's end is not on the walkable map data")
		}
		if len(pl.LeftoverEntries) > 0 {
			refuse(where, "leftover_entries", "a sweep for leftovers is not run by this round")
		}
		if pl.Rest != nil {
			refuse(where, "rest", "a leg's own rest gates are not run by this round")
		}
		if pl.CompanionsLoot != nil {
			refuse(where, "companions_loot", "the party's looting is not run by this round")
		}
		for j, w := range pl.Via {
			// A straight-line hop and a stand-on-the-point hop are steps of the module's own (remote) run: the watched
			// bot walks them and the watch only follows the leg, so a watch takes them. A player run walks them too
			// (the walk is its own, and Wailing Caverns' jump needs both) and keeps their flags. A run this client
			// leads without a player keeps refusing them, and a GM hop is refused for every mode: only a GM account
			// travels by GM.
			if w.GMCross || mode == modeRun && w.Direct {
				refuse(fmt.Sprintf("%s.via[%d]", where, j), "via.direct", "a straight-line or GM hop is not run by this round")
			}
			if mode == modeRun && w.Exact {
				refuse(fmt.Sprintf("%s.via[%d]", where, j), "via.exact", "a stand-on-the-point hop is not run by this round")
			}
			l.Via = append(l.Via, vec(w.Point))
			if mode.playerRun() {
				// Wailing Caverns' Serpentis leg: stand on the foot of the jump, then hop it. A player run walks
				// both itself (the walk is this round's), so it keeps the flags instead of refusing the plan.
				l.ViaExact = append(l.ViaExact, w.Exact)
				l.ViaDirect = append(l.ViaDirect, w.Direct)
			}
		}
		for _, e := range pl.Skip {
			l.Skip[e] = true
		}
		for j, pg := range pl.PullGroups {
			gwhere := fmt.Sprintf("%s.pull_groups[%d]", where, j)
			if pg.Hold != nil {
				refuse(gwhere, "hold", "a scripted hold is not run by this round")
			}
			if pg.Ambush {
				refuse(gwhere, "ambush", "a stealthed pack is not run by this round")
			}
			if pg.NeedsWalk {
				refuse(gwhere, "needs_walk", "the pack's positions are not on the walkable map data")
			}
			// A patrol's own pull: the plan's stand_pull on the group that declares the patrol's loop. The party holds
			// at the stand for the patrol and pulls it there (position); any other stand pull is a field this round
			// does not run. A group that merely declares a patrol (a pack guarded by a loop, no stand_pull) keeps the
			// ordinary wait for the patrol to pass and is never a stand pull.
			patrolPull := mode == modeRun && pg.StandPull && pg.Patrol != nil
			if pg.StandPull {
				switch {
				case mode == modePlayRaid:
					standPullGroups++
				case patrolPull:
				default:
					refuse(gwhere, "stand_pull", "a timed stand pull is not run by this round")
				}
			}
			if pg.ClearYd != 0 && mode != modePlayRaid && !patrolPull {
				refuse(gwhere, "clear_yd", "a timed stand pull is not run by this round")
			}
			if pg.MaxBodies != 0 {
				if mode == modePlayRaid {
					maxBodiesGroups++
				} else {
					refuse(gwhere, "max_bodies", "a pull-size ceiling is not run by this round")
				}
			}
			if pg.Team != "" {
				refuse(gwhere, "team", "a pack limited to one team is not run by this round")
			}
			if pg.Equiv != "" {
				refuse(gwhere, "equiv", "equivalent packs are a pull-test rule, not a run rule")
			}
			// A skipped entry is never pulled or waited for: it is not part of the pack's membership, and a group
			// left with no entries is not a group.
			entries := skipEntries(pg.EntriesFor("forever"), l.Skip)
			if len(entries) == 0 {
				continue
			}
			g := Group{ID: nextID, Leg: i, Index: j, Entries: entries, Radius: pg.Radius, MemberRadius: pg.MemberRadius, StandPull: patrolPull}
			nextID++
			for _, pos := range pg.Positions {
				g.Positions = append(g.Positions, vec(pos))
			}
			for _, pos := range pg.Approach {
				g.Approach = append(g.Approach, vec(pos))
			}
			if pg.Patrol != nil {
				pt := &Patrol{Entries: append([]uint32(nil), pg.Patrol.Entries...), PeriodS: float64(pg.Patrol.PeriodS)}
				for _, pos := range pg.Patrol.Path {
					pt.Path = append(pt.Path, vec(pos))
				}
				g.Patrol = pt
			}
			if len(g.Positions) > 0 {
				g.Centre = vec(dungeon.PackCentre(pg))
			}
			l.Groups = append(l.Groups, g)
		}
		if pl.Boss != nil {
			bw := where + ".boss"
			afterLastLeg := mode == modePlayRaid && lastIdx >= 0 && i > lastIdx
			if !afterLastLeg {
				if pl.Boss.NeedsWalk {
					refuse(bw, "needs_walk", "the boss's position is not on the walkable map data")
				}
				if pl.Boss.Hold != nil {
					refuse(bw, "hold", "a scripted hold is not run by this round")
				}
				if pl.Boss.LootItem != nil {
					refuse(bw, "loot_item", "looting the boss is not run by this round")
				}
				if mode == modeRun && pl.Boss.Tactics != nil {
					refuse(bw, "tactics", "the party's fight tactics are not run by this round")
				}
				// The wait for a patrolling boss is the module's own: the watch follows the leg and sees the boss come.
				// A player run waits for it on the walk to the boss (P2b), so it keeps the plan's value.
				if mode == modeRun && pl.Boss.WaitS != 0 {
					refuse(bw, "wait_s", "a boss wait for a patrolling boss is not run by this round")
				}
				if mode == modeRun && pl.Boss.Patrol != nil {
					refuse(bw, "patrol", "a roaming boss's sweep is not run by this round")
				}
				if len(pl.Boss.PhaseEntries) > 0 {
					refuse(bw, "phase_entries", "an encounter's phase entries are not run by this round")
				}
				if pl.Boss.StandPull {
					refuse(bw, "stand_pull", "a timed stand pull is not run by this round")
				}
				if pl.Boss.SummonOpenStep != 0 {
					refuse(bw, "summon_open_step", "a boss-summoning step is not run by this round")
				}
				if pl.Boss.SkipUnreachable != "" {
					refuse(bw, "skip_unreachable", "a boss out of the party's reach is not run by this round")
				}
				if pl.Boss.Team != "" {
					refuse(bw, "team", "a boss limited to one team is not run by this round")
				}
				if pl.Boss.CompanionsLoot != nil {
					refuse(bw, "companions_loot", "the party's looting is not run by this round")
				}
			}
			var bossTactics *tactics.Tactics
			if mode.playerRun() && pl.Boss.Tactics != nil {
				copied := *pl.Boss.Tactics
				bossTactics = &copied
				hasTactics = true
				for _, mo := range copied.MoveOut {
					if mo.Ground != nil {
						groundTactics = true
					}
				}
			}
			l.Boss = &Boss{Leg: i, Entry: pl.Boss.Entry, Pos: vec(pl.Boss.Position), First: skipEntries(pl.Boss.First, l.Skip), Radius: pl.Boss.Radius, Tactics: bossTactics}
			if pl.Boss.Patrol != nil {
				pt := &Patrol{Entries: append([]uint32(nil), pl.Boss.Patrol.Entries...), PeriodS: float64(pl.Boss.Patrol.PeriodS)}
				for _, pos := range pl.Boss.Patrol.Path {
					pt.Path = append(pt.Path, vec(pos))
				}
				l.Boss.Patrol = pt
			}
			if mode != modeRun {
				l.Boss.WaitS = float64(pl.Boss.WaitS)
			}
			for _, p := range pl.Boss.Approach {
				l.Boss.Approach = append(l.Boss.Approach, vec(p))
			}
		}
		r.Legs = append(r.Legs, l)
	}
	if hasTactics {
		r.Notes = append(r.Notes, playTacticsNote)
	}
	if groundTactics {
		r.Notes = append(r.Notes, playMoveOutGroundNote)
	}
	if mode.playerRun() {
		r.BossEntries = map[uint32]bool{}
		for _, l := range r.Legs {
			if l.Boss != nil {
				r.BossEntries[l.Boss.Entry] = true
			}
		}
	}
	if gossipBy {
		r.Notes = append(r.Notes, playGossipByNote)
	}
	if mode == modePlayRaid {
		if standPullGroups > 0 {
			r.Notes = append(r.Notes, fmt.Sprintf("stand_pull read as a plain pull (%d groups)", standPullGroups))
		}
		if maxBodiesGroups > 0 {
			r.Notes = append(r.Notes, fmt.Sprintf("max_bodies read without enforcement (%d groups)", maxBodiesGroups))
		}
	}
	if err := errors.Join(refusals...); err != nil {
		return nil, err
	}
	return r, nil
}

// vec converts a plan point.
func vec(p dungeon.Point) Vec3 { return Vec3{p.X, p.Y, p.Z} }

// skipEntries drops the entries a leg's Skip names: the leg never pulls them or waits for them.
func skipEntries(entries []uint32, skip map[uint32]bool) []uint32 {
	if len(entries) == 0 || len(skip) == 0 {
		return append([]uint32(nil), entries...)
	}
	out := make([]uint32, 0, len(entries))
	for _, e := range entries {
		if !skip[e] {
			out = append(out, e)
		}
	}
	return out
}

// point converts a driver position back to a plan point.
func point(v Vec3) dungeon.Point { return dungeon.Point{X: v[0], Y: v[1], Z: v[2]} }

// LookPoint is where the commander stands to look at a pack: the pack's last approach point when the plan gives one,
// otherwise the driver's default standoff from the pack's centre along the line it came by.
func (g Group) LookPoint(from Vec3) (Vec3, bool) {
	if len(g.Approach) > 0 {
		return g.Approach[len(g.Approach)-1], true
	}
	if len(g.Positions) == 0 {
		return from, false
	}
	p, ok := dungeon.DefaultLookPoint(point(from), point(g.Centre))
	return vec(p), ok
}

// Stand is the point the commander walks to before it pulls the group.
func (g Group) Stand(from Vec3) Vec3 {
	if p, ok := g.LookPoint(from); ok {
		return p
	}
	return from
}

// NearestPosition is the distance from p to the nearest of the group's positions.
func (g Group) NearestPosition(p Vec3) float64 {
	best := math.Inf(1)
	for _, pos := range g.Positions {
		best = math.Min(best, dist3(p, pos))
	}
	return best
}

// InAvoid reports the first avoid box that holds p.
func (r *Route) InAvoid(p Vec3) (Box, bool) {
	for _, b := range r.Avoid {
		if b.Contains(p) {
			return b, true
		}
	}
	return Box{}, false
}

// InAvoidPath reports the first avoid box that holds a point of the polyline or that one of its segments crosses. A
// route whose every end is clear can still cut a corner of the box between two waypoints, so a walk's whole polyline
// is checked before it is walked.
func (r *Route) InAvoidPath(points []Vec3) (Box, bool) {
	for _, b := range r.Avoid {
		if len(points) == 1 && b.Contains(points[0]) {
			return b, true
		}
		for i := 1; i < len(points); i++ {
			if b.Hits(points[i-1], points[i]) {
				return b, true
			}
		}
	}
	return Box{}, false
}

// LegNamed finds a leg by its name, case-insensitively.
func (r *Route) LegNamed(name string) (int, bool) {
	for i, l := range r.Legs {
		if strings.EqualFold(l.Name, name) {
			return i, true
		}
	}
	return 0, false
}

// LegSelection resolves --from-leg and --legs into the indices to run, in plan order. An empty legs list runs from
// fromLeg to the end.
func (r *Route) LegSelection(fromLeg int, legs []string) ([]int, error) {
	if fromLeg < 0 || fromLeg >= len(r.Legs) {
		return nil, fmt.Errorf("from leg %d is outside the plan's %d legs", fromLeg, len(r.Legs))
	}
	if len(legs) == 0 {
		out := make([]int, 0, len(r.Legs)-fromLeg)
		for i := fromLeg; i < len(r.Legs); i++ {
			out = append(out, i)
		}
		return out, nil
	}
	seen := map[int]bool{}
	var out []int
	for _, name := range legs {
		i, ok := r.LegNamed(strings.TrimSpace(name))
		if !ok {
			return nil, fmt.Errorf("no leg named %q", name)
		}
		if i < fromLeg {
			return nil, fmt.Errorf("leg %q comes before --from-leg %d", name, fromLeg)
		}
		if !seen[i] {
			seen[i] = true
			out = append(out, i)
		}
	}
	slices.Sort(out)
	return out, nil
}

// SplitRoute cuts a walk polyline into pieces of at most maxYd yards, so the driver can poll between them.
func SplitRoute(points []Vec3, maxYd float64) [][][3]float32 {
	if len(points) < 2 {
		if len(points) == 1 {
			return [][][3]float32{{points[0]}}
		}
		return nil
	}
	var out [][][3]float32
	cur := [][3]float32{points[0]}
	var d float64
	for i := 1; i < len(points); i++ {
		step := dist3(points[i-1], points[i])
		if d+step > maxYd && len(cur) > 1 {
			out = append(out, cur)
			cur = [][3]float32{points[i-1]}
			d = 0
		}
		cur = append(cur, points[i])
		d += step
	}
	if len(cur) > 1 {
		out = append(out, cur)
	}
	return out
}
