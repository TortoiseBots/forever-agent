package driver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/botcmd"
	"github.com/pjerra/forever-agent/internal/forever/party"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

// The player run's fight (round P2b): the pull that marks the pack's kill order and orders the tank, the fight the
// leader runs with his own character, the rest after it, and the boss's pull and its evidence. The numbers are the
// spec's §3.5-§3.9. Orders, not marks, drive the bots (D-4): a mark is set for the people watching the run, and every
// order is a `.bot attack` on the unit the agent has selected.

const (
	// PlayPullYd is how near the way a live pack unit stands before the run pulls it (20 yd): a pack in the way is
	// fought before the walk goes on.
	PlayPullYd = 20.0
	// PlayPullGatherYd is how near the agent every bot must stand before a pull is marked and ordered (10 yd): the
	// tank follows behind, so a pull taken before it is beside the agent can leave it out of the pack's sight.
	PlayPullGatherYd = 10.0
	// PlayPullStepYd is how far a retry pull steps toward the skull after a first pull no one answered (5 yd); the
	// step never ends nearer than PlayPullMinYd to the skull (10 yd), and an agent already inside that ring does not
	// move.
	PlayPullStepYd = 5.0
	PlayPullMinYd  = 10.0
	// PlayRestHP and PlayRestMana are REST's bars: every member's health at 80 per cent, and a mana user's pool at 70
	// (§3.8).
	PlayRestHP   = 80
	PlayRestMana = 70
	// PlayModuleSightYd is the range of the module's own "can the tank see its rti target" check: the 3D distance to the
	// marked unit must be within AiPlayerbot.SightDistance (60 yd; forever/conf/aiplayerbot.conf.dist:896) of the bot.
	// RtiTargetValue::CalculateMark (ai/playerbot/strategy/values/RtiTargetValue.h:89) calls
	// PossibleAttackTargetsValue::IsPossibleTarget with that distance (PossibleAttackTargetsValue.cpp:387,
	// IsWithinDistInMap), and then requires bot->IsWithinLOSInMap(unit) (RtiTargetValue.h:92). A mark that fails either
	// test makes AttackRTITargetAction whisper "I dont see my rti attack target" (AttackAction.cpp:163) and the tank
	// never moves. Both tests are made from the TANK's own position, not the agent's.
	PlayModuleSightYd = 60.0
	// PlaySightStepYd is how finely the close-in samples the navmesh path to the skull (2 yd): the first sample with a
	// clear ray is the stand it walks to. A straight line toward the skull can keep the party on a ledge whose lip
	// hides it (the trogg cave's shelf, proof 2026-11-23: four straight steps to 9.7 yd and still no sight), and the
	// path is where the party can walk.
	PlaySightStepYd = 2.0
	// PlaySightTouchYd is the nearest the close-in stands to the skull (5 yd): a sight stand nearer than a body's
	// reach is the skull's own feet, not a place to pull from.
	PlaySightTouchYd = 5.0
	// PlayTankBesideYd is how near the tank must stand to the sight stand before the sight is read from its own
	// position (5 yd): the module reads the line from the TANK, and a tank a ledge behind or a wall away sees nothing.
	PlayTankBesideYd = 5.0
	// PlayTankWait is how long one close-in stand waits for the tank to come beside it (15 s): a tank that cannot
	// follow is not waited for forever, and the pull is ordered from where the party stands (the module is the judge).
	PlayTankWait = 15 * time.Second
	// The close-in that puts the tank where that check passes is bounded two ways: at most PlayCloseTries steps and at
	// most PlayCloseTime from the first look.
	PlayCloseTries = 4
	PlayCloseTime  = 90 * time.Second
	// The tank's refusal (the module's whisper "I dont see my rti attack target") is the module's own verdict on
	// sight, whatever the agent's navmesh ray said (live 2026-11-24: the ray clear at 21 yd, the core's line of sight
	// not). Each refusal steps the party PlayPullStepYd along the navmesh path toward the skull (never nearer than
	// PlaySightTouchYd), waits for the tank and orders again (the order re-sends the mark); at most PlayRefuseTries
	// steps and PlayRefuseTime from the first refusal, then the agent pulls the skull itself to the party
	// (agentPull), and a pull that fails there too stops pull-failed. The module whispers once for a mark it cannot
	// find (live 2026-11-24: three orders, one whisper), so the bounds count from the first refusal of the pull, not
	// from the last order's whisper.
	PlayRefuseTries = 4
	PlayRefuseTime  = 90 * time.Second
	// PlayAgentReachYd is the agent's own melee reach (5 yd): a skull inside it after the tank's explicit sight refusal
	// needs no further step-closer retry, so the agent pulls it from where it stands. PlayTankEngageYd is how near the
	// tank the brought-back mob must stand before the tank is ordered onto it again (10 yd: close enough that the
	// module's own line of sight from the tank passes). PlayAgentPullHP is the agent's health floor while it pulls a
	// mob to the party (40 per cent): under it (or with its health unknown) the agent keeps walking back and never
	// stands and tanks.
	PlayAgentReachYd = 5.0
	PlayTankEngageYd = 10.0
	PlayAgentPullHP  = 40
	// PlayAssistYd is the core's creature assistance radius (10 yd, the same number the fake models): a hostile within
	// it of the unit the character hits is drawn into the fight too. A plan boss inside it of the mob the agent would
	// pull is the boss's own pull, never a swing's neighbour: the agent does not pull there (agent_pull_skipped).
	PlayAssistYd = 10.0
	// PlayAgentPullMarginYd is the margin inside the agent's own pull range that its approach stops at (2 yd): the
	// walk's own arrival tolerance (PlayArriveYd) must still land inside the range of the attack the pull opens with.
	PlayAgentPullMarginYd = 2.0
	// PlayAgentApproachPathYd is the longest navmesh path the agent's own approach may walk to reach its pull range
	// (40 yd): a mob farther on is the leg walk's business, not a pull's.
	PlayAgentApproachPathYd = 40.0
	// PlayAgentApproachPastYd is how far past the plan's pull stand the agent's approach may end (30 yd): the party
	// waits at the stand, and a pull taken beyond it drags the mob and whatever lies past it onto the group.
	PlayAgentApproachPastYd = 30.0
	// PlayAgentApproachPackYd is the clearance the approach keeps from every live hostile it is not pulling (22 yd):
	// proximity aggro at equal level is about 20 yd, larger for a lower-level agent, so the core's 10 yd assistance
	// radius is not enough. The approach is checked against the units of other plan groups, patrols no group claims and
	// strangers; a unit within PlayAssistYd of the skull is the pull's own social add and is not counted, nor is one
	// already fighting the party. The plan carries no aggro margin of its own, so this is where such a margin would be
	// read once a plan has one. A pack the view does not carry is unknown and counts for nothing (the check fails
	// open there); the manual says so.
	PlayAgentApproachPackYd = 22.0
	// PlayAgentApproachStartEpsYd is the slack of the clearance's start-inside rule (0.5 yd): when the agent already
	// stands inside a hostile's clearance, a point of its path blocks only when it is nearer to that hostile than the
	// agent's own distance by more than this, so a path that walks away (or only sidesteps) is not refused for the
	// ground the agent already stands on.
	PlayAgentApproachStartEpsYd = 0.5
	// The server's own sight query (#262). The module refuses an attack order whose mark its own line-of-sight test
	// cannot see from the BOT's position (RtiTargetValue.h), which the agent's navmesh ray is not: so the pull asks the
	// server, read-only, before and after a refusal.
	//
	// PlaySrvSightStepYd is how finely the search samples the navmesh path from the tank toward the unit (2 yd), and
	// PlayLosEyeYd is the height above the ground the spot query is asked from (2 yd, the core's standing eye), so a
	// sample asks the ray a character standing there would.
	//
	// PlayAgentLeadYd is how far the agent steps ahead of the tank on one try (2 yd): the tank's follow trails a body
	// behind, so the agent's own stand alone brings the tank no sight. PlaySightLeadArriveYd is the arrival tolerance
	// of one of those steps (0.5 yd): a step is one path sample, and PlayArriveYd would swallow a whole one and leave
	// the agent standing where it was for every try.
	//
	// PlayTankSightTries bounds the search's lead steps (8). PlayTankSightSpots and PlayTankSightTime bound one
	// search's whole budget: 24 queries and 60 s from the pull's first look, the skull pick and the stand walk on the
	// path together, then the pull goes on as it stands and the module is the judge. At the module's 250 ms rate the
	// query budget is spent well inside the time one.
	PlaySrvSightStepYd    = 2.0
	PlayLosEyeYd          = 2.0
	PlayAgentLeadYd       = 2.0
	PlaySightLeadArriveYd = 0.5
	// PlaySightPastStandYd is how far past the plan's stand the sight search may sample for every pull (30 yd, the
	// fallback approach's own bound): a boss and a stranger have no group, and their own stand is where the agent stands.
	PlaySightPastStandYd = PlayAgentApproachPastYd
	PlayTankSightTries   = 8
	PlayTankSightTime    = 60 * time.Second
	PlayTankSightSpots   = 24
)

// closePullOnExit closes the open pull's record at the state that leaves it without a fight, so a later pull does not
// close it as superseded with this exit's time nowhere in it. fought says the pull's pack was killed (the bots finished
// it during the refusals): the pull then has its summary row. Otherwise the record is aborted with why, so the trace
// still pairs its pull_start with a pull_end at the right time. The stale set and skull go with it; between pulls the
// call is a no-op.
func (p *playRun) closePullOnExit(why string, fought bool) {
	if p.rec.CurrentPull() == nil {
		return
	}
	p.skull, p.pullSet, p.pullGone = wire.GUID{}, p.pullSet[:0], p.pullGone[:0]
	if fought {
		p.rec.PullEnd(p.now(), 0)
		// The ground the pack died on is cleared: a later wipe may raise there.
		p.refreshSelf()
		p.markSafe(p.self)
		return
	}
	p.rec.PullAbort(p.now(), why)
}

// pull is the pack in the way: the agent first walks to the plan's stand with the party beside it, then the skull goes
// on the plan's kill order's entry in the pack (else on the unit nearest the agent), the cross on the nearest other
// one, the agent selects the skull and orders the tank onto it, and the run waits for the pack to turn on the party.
// A pull no one answers is tried once more from PlayPullStepYd nearer the skull. Only after the tank was ordered and
// answered with an explicit sight refusal (through the refusal's own bounds) is the pull the leading player's own
// (agentPull) — a fallback, never taken from nearness alone — and a pull that fails there too stops the run.
func (p *playRun) pull(ctx context.Context) string {
	// The sight work is one budget per pull: the pick, the stand walk and the refusals' leads share it.
	p.sight = nil
	if !p.stranger.IsZero() {
		return p.pullStranger(ctx)
	}
	if p.bossRun {
		if leg := p.leg(); leg != nil && leg.Boss != nil {
			return p.pullBoss(ctx, leg.Boss)
		}
		p.bossRun = false
		return StateLegWalk
	}
	g, ok := p.route.GroupByID(p.pack)
	if !ok {
		p.pack = -1
		return StateLegWalk
	}
	p.refreshSelf()
	members := p.liveMembers(g)
	if len(members) == 0 {
		// Everything of the pack that was ever in view is down (or it was killed as an add).
		p.pulled[g.ID] = true
		p.pack = -1
		return StateLegWalk
	}
	// The pull's record opens once the party is gathered and the marks go out (#256): a gather a regroup interrupts is
	// no pull that happened, and it leaves no pull_start without its pull_end behind it.
	// A pack pull is made from the plan's stand with the party beside the agent: the tank follows behind, so a pull
	// taken wherever the leg walk stopped can leave it out of the pack's sight (proof-3 part A).
	if !p.pullApproach(ctx, g) {
		return ""
	}
	members = p.liveMembers(g)
	if len(members) == 0 {
		p.pulled[g.ID] = true
		p.pack = -1
		return StateLegWalk
	}
	// The module orders the tank onto the mark only when the tank itself sees it: the server's own sight says which
	// member that is, and walks the tank into sight of one when it sees none. With no answer from the module (no port,
	// an older module, a rate refusal) this is the navmesh close-in as before.
	if !p.tankSightBefore(ctx, g.ID, members) {
		return ""
	}
	members = p.liveMembers(g)
	if len(members) == 0 {
		p.pulled[g.ID] = true
		p.pack = -1
		return StateLegWalk
	}
	p.rec.PullStart(p.now(), PullRecord{Leg: p.legName(), Group: g.ID, Entries: g.Entries, Mobs: len(members)})
	// The agent's own pull is a fallback, never the first move (the review of 2026-11-24): the tank is ordered and
	// answers with an explicit sight refusal at least once before the agent may take the pull, however near the skull
	// it stands after the close-in walk. Only the REMAINING step-closer retries are skipped when it already stands in
	// its own reach (engageSeen's own reach shortcut).
	for attempt := range 2 {
		if attempt > 0 {
			p.rec.Event(p.now(), "pull_retry", map[string]any{"group": g.ID})
		}
		skull, cross := p.skullAndCross(members)
		if !p.markMoon(ctx, members, skull, cross, nil) {
			return ""
		}
		if p.engageSeen(ctx, g.ID, members, skull, cross) {
			return StateFight
		}
		if p.stopReason != "" {
			return ""
		}
		if p.stall != "" {
			// #256: a member found down mid-pull is the regroup's (or the fight's, when the pack already has the party):
			// no retry step and no second order.
			return ""
		}
		if p.refusedOut {
			break
		}
		members = p.liveMembers(g)
		if len(members) == 0 {
			p.pulled[g.ID] = true
			p.pack = -1
			p.closePullOnExit("cleared", true)
			return StateLegWalk
		}
		if attempt == 0 {
			if u, ok := unitByGUID(members, p.skull); ok && !p.pullStep(ctx, u) {
				return ""
			}
		}
	}
	// A pull nobody answered and a pull whose skull died under the orders are told apart before the fallback: a pack
	// with nothing left to pull (the bots killed it while the tank refused) walks the leg on rather than stopping on a
	// cleared pack.
	members = p.liveMembers(g)
	if len(members) == 0 {
		p.pulled[g.ID] = true
		p.pack = -1
		p.closePullOnExit("cleared", true)
		return StateLegWalk
	}
	if p.refusedOut {
		// The tank never saw the skull through every try: the agent pulls it to the party itself, the way a leading
		// player does, and the tank takes it once it stands beside them.
		skull, _ := p.skullAndCross(members)
		why := "sight"
		if p.reachedOut {
			why = "reach"
		}
		if p.agentPulled[g.ID] {
			p.agentPullFailed(g.ID, "already-pulled")
		} else if p.agentPull(ctx, g.ID, members, skull, why) {
			return StateFight
		}
		if p.stopReason != "" {
			return ""
		}
		// One more normal attempt before the stop: the fallback's own walk moved the party's ground, and the pack may
		// now stand in the tank's sight (live 2026-11-25: the fallback itself is what brings the mob close enough).
		members = p.liveMembers(g)
		if len(members) == 0 {
			p.pulled[g.ID] = true
			p.pack = -1
			p.closePullOnExit("cleared", true)
			return StateLegWalk
		}
		retrySkull, retryCross := p.skullAndCross(members)
		if !p.markMoon(ctx, members, retrySkull, retryCross, nil) {
			return ""
		}
		p.rec.Event(p.now(), "pull_retry", map[string]any{"group": g.ID, "after": "agent-pull"})
		if p.tankRetry(ctx, members, retrySkull, retryCross) {
			return StateFight
		}
		if p.stopReason != "" {
			return ""
		}
		p.stop("pull-failed")
		return ""
	}
	p.stopPullFailed()
	return ""
}

// cannotAttackCode says whether the module's refusal code of an attack order means the unit cannot be attacked or is
// no longer there to be attacked: the codes the pull flow's refusal handling knows (dungeon.classify's dead,
// no-target and unreachable kinds, and the core's own not-attackable). Waiting or retrying does not change them. An
// evade is not one of them: the unit is attackable again in a second or two (evadeCode).
func cannotAttackCode(code string) bool {
	switch strings.ToLower(code) {
	case "not-attackable", "no-target", "dead-target", "dead", "unreachable":
		return true
	}
	return false
}

// evadeCode says whether the module's refusal code says the unit is evading: it is resetting to its path after a
// leash, which lasts a second or two, so the order is sent again (engage, within the pull's own window) or the unit
// is left alone for PlayEvadeWait and pulled again (a stranger: giveBackEvader).
func evadeCode(code string) bool {
	switch strings.ToLower(code) {
	case "evading", "evade":
		return true
	}
	return false
}

// PlayEvadeWait is how long a patrol candidate that answered `evading` is left alone before the hold may pull it
// again, and how long the pull's own window waits between attack orders the module refused as evading.
const PlayEvadeWait = 5 * time.Second

// maxStrangerPulls bounds the pulls of one stranger: a unit pulled twice that ends back on the way (an evade) is left
// behind on the third hold, so a mobile unknown cannot keep the leg from its boss.
const maxStrangerPulls = 2

// pullStranger pulls the unit the patrol hold gave up waiting on as its own pull: the plan's sight stand, the skull
// mark, the tank's order and the same two attempts from a step nearer as a pack's pull. The unit was only a patrol
// candidate, never a planned pull, so a pull that cannot be done does not end the run: the tank's refusal that the unit
// cannot be attacked (a friendly quest giver), the sight refused out, or two attempts no one answered give the unit up
// with the reason in the record (giveUpStranger) and the leg walks on to its next pull. A unit gone from the view by
// now is dropped the same way. A stop of the run's own (time, a lost link) stays the run's.
func (p *playRun) pullStranger(ctx context.Context) string {
	guid := p.stranger
	p.refreshSelf()
	u, ok := unitByGUID(p.ports.World.Units(), guid)
	if !ok || u.Dead || u.Friendly {
		p.rec.Event(p.now(), "patrol_gone", map[string]any{"guid": guid.String()})
		p.closePullOnExit("stranger-gone", ok && u.Dead)
		p.stranger = wire.GUID{}
		return StateLegWalk
	}
	members := []Unit{u}
	// The stranger's own pull stand is where the agent stood: there is no plan point for a unit the plan does not know.
	p.pullStand = p.self
	if !p.tankSightBefore(ctx, -1, members) {
		return ""
	}
	p.rec.PullStart(p.now(), PullRecord{Leg: p.legName(), Group: -1, Entries: []uint32{u.Entry}, Mobs: 1})
	// The same rule as a pack's pull: the tank is ordered first, and the agent pulls only after its explicit sight
	// refusal (engageSeen's reach shortcut then skips the remaining step-closer retries).
	reason := "no-answer"
	for attempt := range 2 {
		if attempt > 0 {
			p.rec.Event(p.now(), "pull_retry", map[string]any{"entry": u.Entry})
		}
		skull, ok := unitByGUID(p.ports.World.Units(), guid)
		if !ok || skull.Dead || skull.Friendly {
			p.closePullOnExit("stranger-gone", ok && skull.Dead)
			p.stranger = wire.GUID{}
			return StateLegWalk
		}
		if !p.markMoon(ctx, []Unit{skull}, skull, Unit{}, nil) {
			return ""
		}
		if p.engageSeen(ctx, -1, members, skull, Unit{}) {
			p.stranger = wire.GUID{}
			return StateFight
		}
		if p.stopReason != "" || p.stall != "" {
			return ""
		}
		if evadeCode(p.orderCode) {
			return p.giveBackEvader(u)
		}
		if cannotAttackCode(p.orderCode) {
			reason = "order-refused:" + p.orderCode
			break
		}
		if p.refusedOut {
			// The tank never saw it: the agent pulls the stranger to the party itself (a held unit is only let go when
			// that pull fails too).
			if skull, ok := unitByGUID(p.ports.World.Units(), guid); ok && !p.agentPulledUnit[skull.GUID] {
				why := "sight"
				if p.reachedOut {
					why = "reach"
				}
				if p.agentPull(ctx, -1, members, skull, why) {
					p.stranger = wire.GUID{}
					return StateFight
				}
				if p.stopReason != "" {
					return ""
				}
				return p.giveUpStranger(skull, "agent-pull")
			}
			reason = "refused"
			if p.sightBlocked {
				reason = "no-sight"
			}
			break
		}
		if attempt == 0 {
			if skull, ok := unitByGUID(p.ports.World.Units(), guid); ok && !p.pullStep(ctx, skull) {
				return ""
			}
		}
	}
	return p.giveUpStranger(u, reason)
}

// giveUpStranger lets a patrol candidate go: the reason is recorded, the unit is no candidate any more (the hold does
// not start on it again) and the leg walks on. It is bounded by the unit's own two pulls at most.
func (p *playRun) giveUpStranger(u Unit, reason string) string {
	p.rec.Event(p.now(), "patrol_unpullable", map[string]any{
		"guid": u.GUID.String(), "entry": u.Entry, "reason": reason,
		"x": u.Pos[0], "y": u.Pos[1], "z": u.Pos[2],
	})
	p.strangerGaveUp[u.GUID] = true
	p.stranger = wire.GUID{}
	p.closePullOnExit("stranger", false)
	return StateLegWalk
}

// giveBackEvader lets an evading patrol candidate be for now: it is not given up (an evade lasts a second or two,
// the unit is attackable again), only left alone for PlayEvadeWait so the same hold does not restart on it at once.
// The next waypoint inside its circle holds it again; maxStrangerPulls bounds the pulls, and endHold remembers the
// unit once they are spent.
func (p *playRun) giveBackEvader(u Unit) string {
	p.rec.Event(p.now(), "patrol_evade", map[string]any{
		"guid": u.GUID.String(), "entry": u.Entry, "pulls": p.strangerPulls[u.GUID],
		"retry_seconds": PlayEvadeWait.Seconds(),
	})
	p.strangerRetry[u.GUID] = p.now().Add(PlayEvadeWait)
	p.stranger = wire.GUID{}
	p.closePullOnExit("evade", false)
	return StateLegWalk
}

// stopPullFailed ends a pull no one answered: "pull-no-sight" when the last look said the tank could not see the skull
// (the module's own refusal, closeToSee's bounds spent), else "pull-failed".
func (p *playRun) stopPullFailed() {
	if p.sightBlocked {
		p.stop("pull-no-sight")
		return
	}
	p.stop("pull-failed")
}

// skullSeen is the module's check for the tank (see PlayModuleSightYd): the skull within PlayModuleSightYd of where the
// tank stands, and in line of sight from there. The agent holds no collision geometry, so the line is the navmesh's
// walkability ray (the same stand-in plan-scout uses); known is false when there is no such port or the mesh cannot
// say, and the caller then lets the module judge. The tank's position is its live unit in the view (the roster lags a
// follow order by a poll or two); the roster's row stands in, and the agent's own position when the roster has none on
// the run's map (the tank follows beside the agent).
func (p *playRun) skullSeen(skull Unit) (seen, known bool) {
	from := p.self
	if at, ok := p.tankPos(); ok {
		from = at
	}
	if dist3(from, skull.Pos) > PlayModuleSightYd {
		return false, true
	}
	in, ok := p.sightAt(from, skull.Pos)
	if !ok {
		return true, false
	}
	return in, true
}

// closeToSee puts the tank where the module's check passes before the pull is ordered. While the skull is out of the
// tank's sight, the agent walks to the nearest point of the navmesh path to the skull that has a clear ray (the path
// goes down a shelf the straight line stays on top of; proof 2026-11-23), waits for the tank to come beside that stand
// and looks again from where the tank actually stands. With no path answer it steps toward the skull along
// pullStepPoint's line as before. It is bounded by PlayCloseTries and PlayCloseTime; spent, or with no step left to
// take, the pull is ordered as it stands (the module is the judge) and p.sightBlocked names the refusal if it comes. A
// stop of the run's own is the run's.
func (p *playRun) closeToSee(ctx context.Context, group int, skull Unit) {
	p.sightBlocked = false
	if skull.GUID.IsZero() {
		return
	}
	start := p.now()
	for try := 0; ; try++ {
		p.refreshSelf()
		u, ok := unitByGUID(p.ports.World.Units(), skull.GUID)
		if !ok {
			return
		}
		seen, known := p.skullSeen(u)
		p.rec.Event(p.now(), "pull_sight", map[string]any{
			"group": group, "seen": seen, "known": known, "try": try, "yd": dist3(p.self, u.Pos),
		})
		if !known || seen {
			return
		}
		p.sightBlocked = true
		if try >= PlayCloseTries || p.now().Sub(start) >= PlayCloseTime {
			return
		}
		// The agent's own stand is left alone when it has sight and the tank has not yet come beside it (it trails the
		// follow a step or two behind): the tank has only to catch up, and the next look reads the line from where it
		// then stands. A tank already beside the agent and still blind needs a stand further on instead.
		if in, ok := p.sightAt(p.self, u.Pos); ok && in && !p.tankNear(p.self, PlayTankBesideYd) {
			if !p.waitTankNear(ctx, p.self, PlayTankBesideYd) {
				return
			}
			p.sightBlocked = false
			continue
		}
		stand, ok := p.sightStand(u.Pos)
		if !ok {
			stand = pullStepPoint(p.self, u.Pos)
		}
		if dist3(p.self, stand) <= 0.01 {
			return // nothing nearer to try
		}
		p.pullWalk = true
		p.walkTo(ctx, stand, false, false)
		p.pullWalk = false
		if p.stopReason != "" || p.stall != "" {
			return
		}
		// The module reads the line from the TANK's own position: a stand that gives the agent sight gives the tank
		// none until it comes beside it. Bounded, and looked at again from where it stands.
		if !p.waitTankNear(ctx, stand, PlayTankBesideYd) {
			return
		}
		p.sightBlocked = false
	}
}

// sightAt is the Sight port's answer for one line, known false when it cannot say; with no port it never knows.
func (p *playRun) sightAt(from, to Vec3) (in, known bool) {
	if p.ports.Sight == nil {
		return false, false
	}
	return p.ports.Sight.InSight(from, to)
}

// sightStand is the nearest point of the navmesh path from the agent to the skull with a clear walkability ray to it,
// sampled every PlaySightStepYd and never nearer than PlaySightTouchYd: where the party can walk and the tank can
// then see the skull (the trogg cave's shelf is crossed only by the path down its west end). ok is false when there
// is no path, the mesh cannot answer or no sample clears, and the caller then steps along the straight line.
func (p *playRun) sightStand(skull Vec3) (Vec3, bool) {
	if p.ports.Sight == nil {
		return Vec3{}, false
	}
	p.refreshSelf()
	route, err := p.ports.Walker.Path(p.self, skull)
	if err != nil || len(route.Points) < 2 {
		return Vec3{}, false
	}
	for _, at := range sightSamples(route.Points, PlaySightStepYd) {
		if dist3(at, skull) < PlaySightTouchYd {
			return Vec3{}, false // the rest of the path stands on the skull
		}
		if dist3(at, p.self) < 1 {
			continue // the agent's own stand was looked at already
		}
		in, known := p.ports.Sight.InSight(at, skull)
		if known && in {
			return at, true
		}
	}
	return Vec3{}, false
}

// sightSamples is the path's points every yd or so, the first point included.
func sightSamples(points []Vec3, yd float64) []Vec3 {
	if len(points) == 0 || yd <= 0 {
		return nil
	}
	out := []Vec3{points[0]}
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		n := max(1, int(math.Ceil(dist3(a, b)/yd)))
		for k := 1; k <= n; k++ {
			f := float64(k) / float64(n)
			out = append(out, Vec3{
				a[0] + float32(float64(b[0]-a[0])*f),
				a[1] + float32(float64(b[1]-a[1])*f),
				a[2] + float32(float64(b[2]-a[2])*f),
			})
		}
	}
	return out
}

// --- The server's own sight of the skull (#262) ---

// tankSight is the ServerSight port's answer for the unit as the TANK sees it; known false when the module cannot say.
func (p *playRun) tankSight(u Unit) (in bool, dist float64, known bool) {
	p.noteSightUnsupported()
	if p.ports.ServerSight == nil || len(p.cfg.Bots) == 0 || u.GUID.IsZero() {
		return false, 0, false
	}
	in, dist, known = p.ports.ServerSight.TankSees(p.cfg.Bots[0], u.GUID)
	if !known {
		p.noteSightUnsupported()
	}
	return in, dist, known
}

// pointSight asks the ServerSight port whether a spot on the ground sees the unit. at is a point on the floor; the
// query is made from the core's standing eye above it (PlayLosEyeYd). known false when the module cannot say.
func (p *playRun) pointSight(at Vec3, u Unit) (in bool, dist float64, known bool) {
	p.noteSightUnsupported()
	if p.ports.ServerSight == nil || u.GUID.IsZero() {
		return false, 0, false
	}
	in, dist, known = p.ports.ServerSight.PointSees(Vec3{at[0], at[1], at[2] + float32(PlayLosEyeYd)}, u.GUID)
	if !known {
		p.noteSightUnsupported()
	}
	return in, dist, known
}

// noteSightUnsupported records the module's refusal to answer sight once for the run, with the port's reason: the
// query came back as the player's own say (the account may not ask), or the build has no sight command. Every later
// pull reads unknown at once, so the run keeps today's flow without paying a quiet wait for the same answer.
func (p *playRun) noteSightUnsupported() {
	if p.sightUnsupported != "" || p.ports.ServerSight == nil {
		return
	}
	reason := p.ports.ServerSight.Unsupported()
	if reason == "" {
		return
	}
	p.sightUnsupported = reason
	p.rec.Event(p.now(), "pull_sight_unsupported", map[string]any{"reason": reason})
}

// sightBudget is one PULL's whole sight work in one budget: PlayTankSightSpots queries and PlayTankSightTime from the
// first look cover the skull pick, the stand walk and every refusal's lead together, so neither a large member list
// nor a run of refusals can outrun the bounds the search is documented with. limit is the refusal path's own bound
// (PlayRefuseTime from the pull's first refusal), set when it starts, and it caps what is left. take claims one
// query; false means the caller falls back to the navmesh flow (or goes on as it stands) because the budget is spent.
type sightBudget struct {
	start time.Time
	limit time.Time
	used  int
}

func (b *sightBudget) take(now time.Time) bool {
	if b.used >= PlayTankSightSpots {
		return false
	}
	if !b.start.IsZero() && now.Sub(b.start) >= PlayTankSightTime {
		return false
	}
	if !b.limit.IsZero() && !now.Before(b.limit) {
		return false
	}
	b.used++
	return true
}

// end is when the budget's time runs out: PlayTankSightTime from the pull's first look, capped by the refusal path's
// own bound. The zero time is an unbounded one. The sight search's waits for the tank are held inside it too, so a
// tank that cannot follow never costs time a query could still use.
func (b *sightBudget) end() time.Time {
	end := time.Time{}
	if !b.start.IsZero() {
		end = b.start.Add(PlayTankSightTime)
	}
	if !b.limit.IsZero() && (end.IsZero() || b.limit.Before(end)) {
		end = b.limit
	}
	return end
}

// tankSightPick is the pull's marks read from the server's own sight: the skull on the first live member of the kill
// order the TANK sees from where it stands, the cross on the next one in that order. seen is false when the tank sees
// none (the caller's search then walks it into sight of the first). ok is false when the module cannot answer at all,
// when the budget is spent, and the caller keeps the navmesh flow exactly as it was.
func (p *playRun) tankSightPick(members []Unit, budget *sightBudget) (skull, cross Unit, seen, ok bool) {
	if p.ports.ServerSight == nil || len(p.cfg.Bots) == 0 || len(members) == 0 {
		return Unit{}, Unit{}, false, false
	}
	order := p.killOrder(members)
	for i, u := range order {
		if !budget.take(p.now()) {
			return Unit{}, Unit{}, false, false
		}
		in, _, known := p.tankSight(u)
		if !known {
			return Unit{}, Unit{}, false, false
		}
		if !in {
			continue
		}
		skull = order[i]
		for _, o := range order {
			if o.GUID != skull.GUID {
				cross = o
				break
			}
		}
		return skull, cross, true, true
	}
	skull = order[0]
	if len(order) > 1 {
		cross = order[1]
	}
	return skull, cross, false, true
}

// tankSightStand puts the tank in the server's own sight of u before the pull is ordered (#262 step 4). The search
// walks the navmesh path the tank would take toward u: its samples are asked through the server's spot query (the eye
// at PlayLosEyeYd), never nearer than PlaySightTouchYd to the unit to pull from, never more than PlaySightPastStandYd
// past the pull's stand and never into another pack's clearance (tankSightSamples); the agent walks to the first
// sample the server clears, then steps forward along the path — from the sample nearest its own stand, never back
// toward the tank — until the TANK itself sees the unit, so the follow advances with it. After every walk the search
// waits for the tank to close up (waitTankFollow, bounded) before the sight is read: a live follow lands a body's
// length behind the agent, and a look taken while it still stands at the last spot reports the ground it left, not
// the ground it is on; the step that reaches the path's end gets that wait and look like every other, and a search
// with no step left does not wait twice on the same ground. Bounded by PlayTankSightTries and the pull's one
// sightBudget (PlayTankSightSpots queries and PlayTankSightTime from the pull's first look, the pick and the refusals
// included; the tank waits spend that same time). seen is whether the tank sees the unit at the end; known is false
// when the module stopped answering (a rate refusal, an error) or the budget is spent, and the caller then keeps its
// older flow. A stop of the run's own is the run's.
func (p *playRun) tankSightStand(ctx context.Context, group int, u Unit, budget *sightBudget) (seen, known bool) {
	if p.ports.ServerSight == nil || len(p.cfg.Bots) == 0 {
		return false, false
	}
	if !budget.take(p.now()) {
		return false, false
	}
	if in, _, ok := p.tankSight(u); !ok {
		return false, false
	} else if in {
		return true, true
	}
	p.refreshSelf()
	tries := 0
	from := p.self
	if at, ok := p.tankPos(); ok {
		from = at
	}
	route, err := p.ports.Walker.Path(from, u.Pos)
	if err != nil || route.Kind != navmesh.RouteComplete || len(route.Points) < 2 {
		// The module answered and says the tank cannot see it, and the mesh has no complete path to walk: the pull
		// goes on as it stands (the module is the judge).
		return false, true
	}
	samples, blocker := p.tankSightSamples(group, route.Points, u)
	if !blocker.GUID.IsZero() {
		// Another pack's clearance cut the search: the trace says which unit's ground would have been walked into.
		p.rec.Event(p.now(), "pull_sight_cut", map[string]any{
			"group": group, "target": u.GUID.String(),
			"blocker": map[string]any{"guid": guidText(blocker.GUID), "entry": blocker.Entry, "yd": dist3(blocker.Pos, u.Pos)},
		})
	}
	stand := Vec3{}
	walked := false
	// The scan starts at the sample nearest the agent's own stand, never at the tank's first one: a spot behind the
	// agent that clears (it stands between the agent and the tank) would walk the leader BACK toward the tank, which is
	// the live failure the lead step fixed.
	near := nearestSample(samples, p.self)
	for _, at := range samples[max(near, 0):] {
		// The budget is read before every query: a long, wholly blocked path is no unbounded loop. A spent budget is
		// NOT an answer that the server sees from no point (that would hand the pull to the fallback): it is unknown,
		// and the caller keeps today's flow.
		if !budget.take(p.now()) {
			return false, false
		}
		in, _, ok := p.pointSight(at, u)
		if !ok {
			return false, false
		}
		if !in {
			continue
		}
		stand = at
		// The stand walked to is the sample the server cleared: the arrival tolerance is the lead step's own, not the
		// pull's PlayArriveYd (which could stop the agent short of the sample it asked about).
		p.pullWalk = true
		p.walkToWithin(ctx, at, PlaySightLeadArriveYd, false, true)
		p.pullWalk = false
		if p.stopReason != "" || p.stall != "" {
			return false, true
		}
		// The stand just moved the agent: the tank's follow is a body's length behind, and a look taken at once reads
		// the spot it still stands on. Wait (bounded) for it to close up before the sight is read.
		p.waitTankFollow(ctx, budget)
		walked = true
		break
	}
	if !walked {
		return false, true
	}
	record := func(in, ok bool) {
		p.rec.Event(p.now(), "pull_sight_stand", map[string]any{
			"group": group, "target": u.GUID.String(), "seen": in, "known": ok, "tries": tries,
			"x": stand[0], "y": stand[1], "z": stand[2],
		})
	}
	for {
		// A spent budget is unknown, never "the server sees from no point": the caller must keep today's flow.
		if !budget.take(p.now()) {
			record(false, false)
			return false, false
		}
		if seen, _, ok := p.tankSight(u); !ok {
			record(false, false)
			return false, false
		} else if seen {
			record(true, true)
			return true, true
		}
		if tries >= PlayTankSightTries {
			record(false, true)
			return false, true
		}
		tries++
		next, ok := p.leadPoint(samples, u)
		if !ok {
			// The path's end, and the loop's order is what makes it safe: the walk that reached the last sample was
			// followed by its own wait, and the look above is taken after it. Waiting again here would buy the tank no
			// new ground and could spend the budget's last seconds, which would turn the server's known NO into an
			// unknown and hand the pull to the fallback the search exists to prevent.
			record(false, true)
			return false, true
		}
		p.pullWalk = true
		p.walkToWithin(ctx, next, PlaySightLeadArriveYd, false, true)
		p.pullWalk = false
		if p.stopReason != "" || p.stall != "" {
			return false, true
		}
		// The lead step moved the agent: wait for the tank to follow before the next look (never at the spot it
		// still stands on).
		p.waitTankFollow(ctx, budget)
	}
}

// tankSightSamples is the path points the sight search may use: every PlaySrvSightStepYd along the path, cut where it
// comes within PlaySightTouchYd of the unit (a stand nearer than a body's reach is its own feet), cut where it first
// enters another pack's clearance (packOnPath's own rule, the one the fallback approach keeps; the blocker is returned
// for the trace), and never further than PlaySightPastStandYd past the stand — every pull's, a boss's and a
// stranger's too, whose stand is where the agent stands.
func (p *playRun) tankSightSamples(group int, points []Vec3, u Unit) ([]Vec3, Unit) {
	cut := math.Inf(1)
	var blocker Unit
	// The sample build reads the clearance with a baseline of its own: the path starts at the TANK, and writing the
	// tank's distances into the agent approach's baseline would let a later approach walk nearer a pack than the agent's
	// own stand allowed (the sight search is read-only toward that state).
	if enter, b, blocked := p.packOnPath(group, u.Pos, points, 0, nil); blocked {
		cut, blocker = math.Max(0, enter-PlayAgentPullMarginYd), b
	}
	out := make([]Vec3, 0, len(points))
	walked, prev := 0.0, points[0]
	for _, at := range sightSamples(points, PlaySrvSightStepYd) {
		walked += dist3(prev, at)
		prev = at
		if walked >= cut {
			break
		}
		if dist3(at, u.Pos) < PlaySightTouchYd {
			break
		}
		if dist3(at, p.pullStand) > PlaySightPastStandYd {
			continue
		}
		out = append(out, at)
	}
	return out, blocker
}

// leadPoint is the next spot the agent steps to in the sight search: the first path sample ahead of the agent's own
// stand at least PlayAgentLeadYd from it (the path's last sample ahead when the usable path is shorter than a step,
// so the search still advances), never a sample at or behind the agent and never one within PlaySightTouchYd of the
// unit. The samples start at the TANK's position, so the search starts from the sample nearest the agent, never from
// the first one: a search from index 0 names the ground BEHIND the agent (where the tank stood) and walks the agent
// back toward the tank, which is the live failure (#262). ok is false when the path has no sample left ahead.
func (p *playRun) leadPoint(samples []Vec3, u Unit) (Vec3, bool) {
	p.refreshSelf()
	from := nearestSample(samples, p.self)
	lead, have := Vec3{}, false
	for i := from + 1; i >= 0 && i < len(samples); i++ {
		at := samples[i]
		if dist3(at, u.Pos) < PlaySightTouchYd {
			break
		}
		if dist3(at, p.self) >= PlayAgentLeadYd {
			return at, true
		}
		lead, have = at, true
	}
	if have {
		return lead, true
	}
	return Vec3{}, false
}

// nearestSample is the index of the sample nearest at, -1 when there is none.
func nearestSample(samples []Vec3, at Vec3) int {
	best, idx := math.Inf(1), -1
	for i, s := range samples {
		if d := dist3(s, at); d < best {
			best, idx = d, i
		}
	}
	return idx
}

// tankSightBefore is the pull's sight before its first order (#262 steps 3 and 4). With the server's port the skull goes
// on the first member of the kill order the tank sees, and a tank that sees none is walked along the path into sight
// of the first. With no port, or an answer the module cannot give, it is today's flow: the plan's marks and the
// navmesh close-in (closeToSee). false means the run stopped or a regroup is next.
func (p *playRun) tankSightBefore(ctx context.Context, group int, members []Unit) bool {
	p.noteSightUnsupported()
	p.skullPick = wire.GUID{}
	p.sightBlocked = false
	fallback := func() bool {
		first, _ := p.skullAndCross(members)
		p.closeToSee(ctx, group, first)
		return p.stopReason == "" && p.stall == ""
	}
	if p.ports.ServerSight == nil || len(p.cfg.Bots) == 0 || len(members) == 0 {
		return fallback()
	}
	if p.sight == nil {
		p.sight = &sightBudget{start: p.now()}
	}
	budget := p.sight
	skull, _, seen, ok := p.tankSightPick(members, budget)
	if !ok {
		return fallback()
	}
	p.skullPick = skull.GUID
	seenNow := seen
	if !seen {
		var known bool
		seenNow, known = p.tankSightStand(ctx, group, skull, budget)
		if p.stopReason != "" || p.stall != "" {
			return false
		}
		if !known {
			return fallback()
		}
	}
	if !seenNow {
		// No point of the path is in the tank's server sight: the order goes out as it stands, and a pull it refuses
		// through everything stops pull-no-sight, as the navmesh close-in's own bound did.
		p.sightBlocked = true
	}
	p.rec.Event(p.now(), "pull_tank_sight", map[string]any{
		"group": group, "target": skull.GUID.String(), "seen": seenNow, "yd": dist3(p.self, skull.Pos),
	})
	return true
}

// tankNear says whether the tank's live position stands within yd of at.
func (p *playRun) tankNear(at Vec3, yd float64) bool {
	tank, ok := p.tankPos()
	return ok && dist3(tank, at) <= yd
}

// waitTankNear waits until the tank's live position stands within yd of at, up to PlayTankWait. It reports whether it
// did: a tank that cannot come beside the stand (a ledge it cannot follow down) is one bounded wait, and the pull is
// then ordered from where the party stands and the module judges.
func (p *playRun) waitTankNear(ctx context.Context, at Vec3, yd float64) bool {
	return p.waitTankNearUntil(ctx, at, yd, p.now().Add(PlayTankWait))
}

// waitTankNearUntil is waitTankNear with the caller's own deadline (orderTank's take window, a sight budget): the
// wait never runs past what its caller may still spend.
func (p *playRun) waitTankNearUntil(ctx context.Context, at Vec3, yd float64, until time.Time) bool {
	for {
		if p.tankNear(at, yd) {
			return true
		}
		if !p.now().Before(until) {
			return false
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return false
		}
	}
}

// waitTankFollow waits for the tank to close up with the agent after a sight-search walk, before the sight is read
// again: a live follow lands a body's length behind the agent, and a look taken while the tank still stands on the
// spot it left reports that spot's line, not the walk's. The wait is PlayTankWait at most, held inside the pull's one
// sight budget (budget.end), and it is no query: a tank that cannot follow costs one bound and the look is read from
// where it stands. The tolerance is one yard past the beside distance, so a tank at its follow spot counts.
func (p *playRun) waitTankFollow(ctx context.Context, budget *sightBudget) bool {
	p.refreshSelf()
	until := p.now().Add(PlayTankWait)
	if end := budget.end(); !end.IsZero() && end.Before(until) {
		until = end
	}
	return p.waitTankNearUntil(ctx, p.self, PlayTankBesideYd+1, until)
}

// pullApproach walks the agent to the plan's stand for the group (unless it already stands within PlayArriveYd of it),
// records `pull_stand`, and waits for the party at PlayPullGatherYd: the pull is marked and ordered only then.
func (p *playRun) pullApproach(ctx context.Context, g Group) bool {
	stand := g.Stand(p.self)
	if dist3(p.self, stand) > PlayArriveYd {
		// No nested pull and no patrol hold on the way to the stand: the walk is the pull's own approach.
		p.pullWalk = true
		p.walkTo(ctx, stand, false, false)
		p.pullWalk = false
		if p.stopReason != "" || p.stall != "" {
			// #256: the approach writes no pull_stand for a walk that did not arrive, and the pull is no pull's until the
			// stand is reached again after the regroup.
			return false
		}
	}
	p.rec.Event(p.now(), "pull_stand", map[string]any{
		"group": g.ID, "x": stand[0], "y": stand[1], "z": stand[2], "yd": dist3(stand, g.Centre),
	})
	// The stand bounds the agent's own pull: it never walks further than the pull distance beyond it.
	p.pullStand = stand
	// #256 (iv): the gather is a wait where the party can be left behind like any other (the live run stood here while
	// its four bots stayed 100 yd back), so the gate holds here too: wait, one follow, a bounded walk back.
	if !p.holdParty(ctx, "gather") {
		return false
	}
	if !p.backToStand(ctx, stand) {
		return false
	}
	if !p.waitNear(ctx, PlayPullGatherYd, p.lim.FollowAt, p.lim.SummonAt, p.lim.StopAt, "gather") {
		return false
	}
	// The gather's own waits run the party gate (a walk back of up to PlayRegroupBackYd), so the leader may stand off the
	// stand when the party is in: it goes back to the stand before the pull is marked and ordered, and the party that
	// follows it is gathered once more.
	if dist3(p.self, stand) > PlayArriveYd {
		if !p.backToStand(ctx, stand) {
			return false
		}
		return p.waitNear(ctx, PlayPullGatherYd, p.lim.FollowAt, p.lim.SummonAt, p.lim.StopAt, "gather")
	}
	// The gathered stand is cleared ground: a wipe raises from here (or from the newest of these still clear).
	p.markSafe(stand)
	return true
}

// backToStand walks the leader back to the pull's stand when it stands off it (the gate's walk back took it away): the
// pull is marked and ordered from the stand. It reports false when the run stopped or a regroup is next.
func (p *playRun) backToStand(ctx context.Context, stand Vec3) bool {
	p.refreshSelf()
	if dist3(p.self, stand) <= PlayArriveYd {
		return true
	}
	p.pullWalk = true
	p.walkTo(ctx, stand, false, false)
	p.pullWalk = false
	return p.stopReason == "" && p.stall == ""
}

// pullStep moves the agent closer after a pull no one answered: the walk goes to PlayPullStepYd along the line to the
// skull, never nearer than PlayPullMinYd to it, records `pull_step`, and gathers the party again before the retry.
func (p *playRun) pullStep(ctx context.Context, skull Unit) bool {
	p.refreshSelf()
	to := pullStepPoint(p.self, skull.Pos)
	if d := dist3(p.self, to); d > 0.01 {
		p.rec.Event(p.now(), "pull_step", map[string]any{"x": to[0], "y": to[1], "z": to[2], "yd": d})
		p.pullWalk = true
		p.walkTo(ctx, to, false, false)
		p.pullWalk = false
		if p.stopReason != "" || p.stall != "" {
			return false
		}
	}
	return p.waitNear(ctx, PlayPullGatherYd, p.lim.FollowAt, p.lim.SummonAt, p.lim.StopAt, "gather")
}

// pullStepPoint is the point a retry pull steps to: PlayPullStepYd from `from` toward the skull, and no nearer than
// PlayPullMinYd to the skull; `from` itself when it already stands inside that ring.
func pullStepPoint(from, skull Vec3) Vec3 {
	d := dist3(from, skull)
	if d <= PlayPullMinYd {
		return from
	}
	step := math.Min(PlayPullStepYd, d-PlayPullMinYd)
	if step <= 0 {
		return from
	}
	f := step / d
	return Vec3{
		from[0] + float32(float64(skull[0]-from[0])*f),
		from[1] + float32(float64(skull[1]-from[1])*f),
		from[2] + float32(float64(skull[2]-from[2])*f),
	}
}

// pullBoss is the boss of the leg: the pull's orders with the boss as the skull and the plan's entries to kill before
// it as its adds. The party is gathered within the pull's distance and rests to its bars before the boss is marked and
// ordered (the boss walk keeps the bots at PlayFollowYd), and a retry reads the pull again: an add that died in the
// wait is no longer its skull.
func (p *playRun) pullBoss(ctx context.Context, b *Boss) string {
	p.refreshSelf()
	u, ok := p.bossUnit(b.Entry)
	if !ok {
		p.stop("bosses-alive")
		return ""
	}
	p.bossGUID = u.GUID
	// The party first: the boss walk pauses only past PlayFollowYd, and a boss pulled with the tank 35 yd behind is
	// the tank's pull to lose.
	if !p.waitNear(ctx, PlayPullGatherYd, p.lim.FollowAt, p.lim.SummonAt, p.lim.StopAt, "gather") {
		return ""
	}
	// And the bars: the gate is read even when ready() says the party is rested, because ready() skips a corpse (and
	// any row it lacks) and the gate may not.
	if !p.restWait(ctx) {
		return ""
	}
	// The boss pull's own stand is where the party gathered: the sight search's past-stand bound is every pull's, and a
	// pack pull's stand is no part of this one.
	p.pullStand = p.self
	members := p.bossMembers(b, u)
	// The plan's entries to kill before the boss are the skull first, in its order; the boss is the skull once they are
	// down, and the cross goes on the next unit of the order.
	skull, cross := p.bossOrder(b, members)
	p.closeToSee(ctx, -1, skull)
	if p.stopReason != "" {
		return ""
	}
	if p.stall != "" {
		return ""
	}
	p.rec.PullStart(p.now(), PullRecord{Leg: p.legName(), Group: -1, Entries: []uint32{b.Entry}, Boss: true, Mobs: len(members)})
	for attempt := range 2 {
		if attempt > 0 {
			p.rec.Event(p.now(), "pull_retry", map[string]any{"entry": b.Entry})
			bu, ok := p.bossUnit(b.Entry)
			if !ok {
				// The boss is off the view for a moment: a missing snapshot is not its death, so the retry walks
				// toward its last known position and looks again for a pull's window before the leg's walk judges it.
				bu, ok = p.reacquireBoss(ctx, b)
			}
			if !ok {
				// Gone for good: dead (its kill is latched) or gone. The leg's walk judges it.
				p.bossRun = false
				p.closePullOnExit("boss-gone", p.bossKilled[b.Entry])
				return StateLegWalk
			}
			p.bossGUID = bu.GUID
			members = p.bossMembers(b, bu)
			skull, cross = p.bossOrder(b, members)
			if skull.GUID.IsZero() {
				p.bossRun = false
				p.closePullOnExit("boss-gone", p.bossKilled[b.Entry])
				return StateLegWalk
			}
		}
		if !p.markMoon(ctx, members, skull, cross, b) {
			return ""
		}
		if p.engageSeen(ctx, -1, members, skull, cross) {
			return StateFight
		}
		if p.stopReason != "" || p.stall != "" {
			return ""
		}
		if p.refusedOut {
			break
		}
	}
	p.stopPullFailed()
	return ""
}

// reacquireBoss looks for the leg's boss again after a missing snapshot: the party steps toward the boss's plan
// position, at most a retry's step each poll, and re-reads the view within a pull's own window. A unit that never comes
// back is no pull's: ok false sends the run to the leg's walk, which has its own wait and then the stop.
func (p *playRun) reacquireBoss(ctx context.Context, b *Boss) (Unit, bool) {
	deadline := p.now().Add(p.lim.Pull)
	for {
		if u, ok := p.bossUnit(b.Entry); ok {
			return u, true
		}
		if p.timeUp() {
			p.stop("time")
			return Unit{}, false
		}
		if !p.now().Before(deadline) {
			return Unit{}, false
		}
		p.refreshSelf()
		if to := pullStepPoint(p.self, b.Pos); dist3(p.self, to) > 0 {
			p.walkTo(ctx, to, false, false)
			if p.stopReason != "" || p.stall != "" {
				return Unit{}, false
			}
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return Unit{}, false
		}
	}
}

// bossMembers is the boss pull's set: the boss, the plan's First entries that are living in the view, and the live
// units of the boss's tactics kill_first entries that are fighting the party (a summoned add).
func (p *playRun) bossMembers(b *Boss, boss Unit) []Unit {
	members := []Unit{boss}
	for _, x := range p.ports.World.Units() {
		if x.Dead || x.Friendly || x.GUID == boss.GUID {
			continue
		}
		inFirst := slices.Contains(b.First, x.Entry)
		inKill := b.Tactics != nil && slices.Contains(b.Tactics.KillFirst, x.Entry) && p.partyMember(x.Target)
		if inFirst || inKill {
			members = append(members, x)
		}
	}
	return members
}

// bossOrder is the boss fight's kill order over the living units of the pull: the leg's First entries in the plan's
// order, then the boss's tactics kill_first entries in their order, then the boss, then the rest of the pull set. A
// tactics never_target entry is dropped (it is never the skull or the cross), and the Moon unit goes last. It
// returns the first as the skull and the next as the cross.
func (p *playRun) bossOrder(b *Boss, units []Unit) (Unit, Unit) {
	var order []Unit
	add := func(u Unit) {
		if u.Dead || u.Friendly || slices.ContainsFunc(order, func(o Unit) bool { return o.GUID == u.GUID }) {
			return
		}
		if b.Tactics != nil && slices.Contains(b.Tactics.NeverTarget, u.Entry) {
			return
		}
		order = append(order, u)
	}
	for _, e := range b.First {
		for _, u := range units {
			if u.Entry == e {
				add(u)
			}
		}
	}
	if b.Tactics != nil {
		for _, e := range b.Tactics.KillFirst {
			for _, u := range units {
				if u.Entry == e {
					add(u)
				}
			}
		}
	}
	for _, u := range units {
		if u.Entry == b.Entry {
			add(u)
			break
		}
	}
	for _, u := range units {
		if slices.Contains(p.pullSet, u.GUID) {
			add(u)
		}
	}
	return p.skullAndCrossFrom(p.moonLast(order))
}

// engage is one pull: the two marks, the agent's selection of the skull and `.bot attack <Tank>`, then the wait for the
// pack to turn on the party (the skull on the tank, or any of the pack on a member). It reports false when the wait ran
// out, true as soon as the pack is fighting; a stop of its own is the run's.
func (p *playRun) engage(ctx context.Context, members []Unit, skull, cross Unit) bool {
	if !p.mark(ctx, skull.GUID, party.MarkSkull) || !p.mark(ctx, cross.GUID, party.MarkCross) {
		return false
	}
	p.skull = skull.GUID
	p.pullSet = p.pullSet[:0]
	for _, u := range members {
		p.pullSet = append(p.pullSet, u.GUID)
	}
	p.refused = false
	p.orderCode = ""
	before := p.sightRefusals()
	if !p.order(ctx, p.cfg.Bots[0], skull.GUID) {
		return false
	}
	if !p.stranger.IsZero() && cannotAttackCode(p.orderCode) {
		// The held unit may not be attacked: waiting out the pull window would not change the module's answer.
		return false
	}
	// An evade is not that answer: the unit is attackable again in a second or two, so the order goes again a
	// PlayEvadeWait later while the pull's window lasts (bounded orders, not a stop and not a give-up).
	orderAgain := time.Time{}
	if evadeCode(p.orderCode) {
		orderAgain = p.now().Add(PlayEvadeWait)
	}
	deadline := p.now().Add(p.lim.Pull)
	// seenDead is the pull's kills this order has observed: a unit seen dead stays dead for the pull even when its
	// corpse despawns before the next snapshot.
	seenDead := map[wire.GUID]bool{}
	for {
		units := p.ports.World.Units()
		for _, g := range p.pullSet {
			if u, ok := unitByGUID(units, g); ok && u.Dead {
				seenDead[g] = true
			}
		}
		// A pull whose set is seen dead before it ever turned on the party is answered: a one-shot add and a mob killed
		// by a dot never aggro, and waiting out the window would only fail a won pull. A unit merely missing from the
		// view was never seen dead, so it does not clear the pull (the review of 2026-11-24): the wait goes on and the
		// boss is pulled for real.
		if p.pullCleared(units, seenDead) {
			return true
		}
		if p.aggro() {
			return true
		}
		if !orderAgain.IsZero() && !p.now().Before(orderAgain) {
			p.rec.Event(p.now(), "order_again", map[string]any{"target": skull.GUID.String(), "code": p.orderCode})
			if !p.order(ctx, p.cfg.Bots[0], skull.GUID) {
				return false
			}
			orderAgain = time.Time{}
			if evadeCode(p.orderCode) {
				orderAgain = p.now().Add(PlayEvadeWait)
			}
		}
		// The module's whisper is its verdict: the tank found no rti target. Waiting out the window would not change
		// it (the tank stands still), so the caller reacts now.
		if p.sightRefusals() > before {
			p.refused = true
			tankYd := -1.0
			if at, ok := p.tankPos(); ok {
				tankYd = dist3(at, skull.Pos)
			}
			p.rec.Event(p.now(), "pull_refused", map[string]any{
				"target": skull.GUID.String(), "yd": dist3(p.self, skull.Pos), "tank_yd": tankYd,
			})
			return false
		}
		if p.timeUp() {
			p.stop("time")
			return false
		}
		if !p.now().Before(deadline) {
			return false
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return false
		}
	}
}

// sightRefusals is the tank's refusal count so far, 0 with no Refusals port.
func (p *playRun) sightRefusals() int {
	if p.ports.Refusals == nil || len(p.cfg.Bots) == 0 {
		return 0
	}
	return p.ports.Refusals.SightRefusals(p.cfg.Bots[0])
}

// engageSeen is engage plus the reaction to the tank's refusal. A refused order means the module did not find the
// skull from where the tank stands, whatever the agent's own check said. With the server's own sight (the port) the
// pull runs the same search the sight-before step runs (#262 step 5): the tank is walked along the navmesh path into
// the server's sight of the skull, and the marks and the order go out again from there. With no answer from the module
// it is the older step, which is measured FROM the tank (refusalStand): the agent steps toward the skull along the
// navmesh path, waits (bounded) for the tank to come beside the new stand, and orders again.
//
// Bounded by PlayRefuseTries steps and PlayRefuseTime from the pull's first refusal; spent, with no step left to take
// (or no point on the path the server clears), or with the skull already inside the agent's own reach (the remaining
// retries would not add sight), refusedOut is set and the caller pulls the skull itself (agentPull). A pull that is not
// refused at all (no answer, no whisper) is engage's as before: the caller's own second try and then the stop.
//
// The bounds are read from the pull's first refusal, not from the order in hand: the module whispers once for a mark
// it cannot find (live 2026-11-24: the tank refused the first order and stayed silent on the next two, and the run
// stopped 58 s in against its 90 s bound, the outer two-try loop spending the pull on two silent orders).
func (p *playRun) engageSeen(ctx context.Context, group int, members []Unit, skull, cross Unit) bool {
	p.refusedOut, p.reachedOut = false, false
	start := p.sightRefusals()
	var first time.Time
	for try := 0; ; try++ {
		if p.engage(ctx, members, skull, cross) {
			return true
		}
		if p.stopReason != "" {
			return false
		}
		// Not refused and no refusal since the pull began: the order's window ran out with no answer at all.
		if !p.refused && p.sightRefusals() <= start {
			return false
		}
		if first.IsZero() {
			first = p.now()
		}
		p.refreshSelf()
		u, ok := unitByGUID(p.ports.World.Units(), skull.GUID)
		if !ok || u.Dead {
			return false
		}
		// Inside the agent's own melee reach the remaining step-closer retries would not add sight: the agent pulls it
		// from where it stands. The first tank order and its explicit refusal above are not skipped by this.
		if p.agentInReach(u) {
			p.refusedOut, p.reachedOut = true, true
			return false
		}
		if try >= PlayRefuseTries || p.now().Sub(first) >= PlayRefuseTime {
			p.refusedOut = true
			return false
		}
		skull = u
		if p.sight == nil {
			p.sight = &sightBudget{start: p.now()}
		}
		if p.sight.limit.IsZero() {
			// One budget per pull, and the refusal path's own bound caps what is left of it: a search begun late in
			// the refusals cannot run its 60 s past PlayRefuseTime from the first refusal.
			p.sight.limit = first.Add(PlayRefuseTime)
		}
		if seen, known := p.tankSightStand(ctx, group, u, p.sight); known {
			if p.stopReason != "" || p.stall != "" {
				return false
			}
			if seen {
				// The tank has the server's sight of the skull from where the search ended: the marks and the order go
				// out again from there.
				continue
			}
			if group >= 0 {
				// The server sees the skull from no point of the path: no step adds sight, and the agent pulls it.
				p.sightBlocked = true
				p.refusedOut = true
				return false
			}
			// A boss and a stranger have no fallback pull of this kind: the older step from the tank is all that is
			// left, and the module stays the judge of the order.
		}
		stand := p.refusalStand(skull.Pos)
		d := dist3(p.self, stand)
		if d <= 0.01 {
			p.refusedOut = true // nothing nearer to try
			return false
		}
		p.rec.Event(p.now(), "pull_step", map[string]any{"x": stand[0], "y": stand[1], "z": stand[2], "yd": d, "refused": true})
		p.pullWalk = true
		p.walkTo(ctx, stand, false, false)
		p.pullWalk = false
		if p.stopReason != "" || p.stall != "" {
			return false
		}
		// The module reads the line from the TANK: the next order waits (bounded) for it to come beside the stand,
		// and goes out regardless (the module is the judge).
		p.waitTankNear(ctx, stand, PlayTankBesideYd)
		if p.stopReason != "" {
			return false
		}
	}
}

// refusalStand is where the party steps after a refusal. The module reads the line from the TANK, so the step is
// measured from where the tank stands: PlayPullStepYd along the navmesh path from the tank to the skull (the way the
// party can walk, round a lip or a pillar), never nearer than PlaySightTouchYd to the skull; the straight line when
// the mesh gives no path, and the agent's own position when the tank's is unknown. An agent already on the skull's
// feet steps onto the mob itself: what a blind tank that trails needs then is the party closer, not a stand further
// on (a stand measured from the agent there was the agent's own position, and one refusal ended the pull).
func (p *playRun) refusalStand(skull Vec3) Vec3 {
	p.refreshSelf()
	if dist3(p.self, skull) <= PlaySightTouchYd+0.01 {
		return skull
	}
	from := p.self
	if at, ok := p.tankPos(); ok {
		from = at
	}
	d := dist3(from, skull)
	if d-PlaySightTouchYd <= 0.01 {
		return from
	}
	step := math.Min(PlayPullStepYd, d-PlaySightTouchYd)
	if route, err := p.ports.Walker.Path(from, skull); err == nil && len(route.Points) >= 2 {
		return alongPath(route.Points, step, skull, PlaySightTouchYd)
	}
	f := step / d
	return Vec3{
		from[0] + float32(float64(skull[0]-from[0])*f),
		from[1] + float32(float64(skull[1]-from[1])*f),
		from[2] + float32(float64(skull[2]-from[2])*f),
	}
}

// alongPath is the point yd along the polyline from its first point, cut short where the path would first come
// within floor of skull: the last point of the path when it is shorter.
func alongPath(points []Vec3, yd float64, skull Vec3, floor float64) Vec3 {
	at := points[0]
	left := yd
	for i := 1; i < len(points) && left > 0; i++ {
		a, b := points[i-1], points[i]
		seg := dist3(a, b)
		if seg <= 0 {
			continue
		}
		n := max(1, int(math.Ceil(seg/0.5)))
		part := seg / float64(n)
		for k := 1; k <= n; k++ {
			next := lerpVec(a, b, float64(k)/float64(n))
			if dist3(next, skull) < floor {
				return at
			}
			if part >= left {
				return lerpVec(at, next, left/part)
			}
			left -= part
			at = next
		}
	}
	return at
}

// lerpVec is the point f of the way from a to b.
func lerpVec(a, b Vec3, f float64) Vec3 {
	return Vec3{
		a[0] + float32(float64(b[0]-a[0])*f),
		a[1] + float32(float64(b[1]-a[1])*f),
		a[2] + float32(float64(b[2]-a[2])*f),
	}
}

// agentInReach says whether the skull already stands inside the agent's own melee reach: the remaining step-closer
// retries of a refused pull are skipped then (the tank order and its explicit refusal came first).
func (p *playRun) agentInReach(u Unit) bool {
	if u.GUID.IsZero() || u.Dead || u.Friendly {
		return false
	}
	p.refreshSelf()
	return dist3(p.self, u.Pos) <= PlayAgentReachYd
}

// agentHealth is the character's own health as a per cent of its maximum, from the roster row of the group's leader
// (the roster is this character included). ok is false when the roster has no row or no maximum for it.
func (p *playRun) agentHealth() (pct int, ok bool) {
	lead := p.ports.Group.Leader()
	if lead.IsZero() {
		return 0, false
	}
	for _, m := range p.roster() {
		if m.GUID == lead && m.MaxHP > 0 {
			return m.HP * 100 / m.MaxHP, true
		}
	}
	return 0, false
}

// agentSafeToPull says whether the character's own health is known and at or above PlayAgentPullHP: only then may the
// agent walk into melee and pull. Unknown health fails CLOSED (the review of 2026-11-24): a missing leader, a roster
// row that has not arrived or a row without a maximum is not safe to pull on, so the agent waits for a fresh row
// instead of walking in blind.
func (p *playRun) agentSafeToPull() bool {
	pct, ok := p.agentHealth()
	return ok && pct >= PlayAgentPullHP
}

// playAgentHealthStatsEvery is how often the agent's own pull asks for a fresh member state while its own health row
// is missing or unreadable; the pull's own bound still ends the wait.
const playAgentHealthStatsEvery = 3 * time.Second

// agentPullFailed records why the agent's own pull did not reach the mob. The reason names the cause the caller then
// stops pull-failed with (a stranger is given up instead).
func (p *playRun) agentPullFailed(group int, reason string) {
	p.agentPullFailedDetail(group, reason, "")
}

// agentPullFailedDetail is agentPullFailed with the bound that refused the approach (path, path-length, past-stand,
// pack-near), so a no-path reads its cause from the trace alone.
func (p *playRun) agentPullFailedDetail(group int, reason, detail string) {
	p.agentPullFailedBlocker(group, reason, detail, Unit{}, 0)
}

// agentPullFailedBlocker is agentPullFailedDetail that also names the hostile a pack-near bound stopped short of: its
// guid, its entry and how far it stood from the mob (one `blocker` field of the event), so the trace says WHICH pack
// the ground would have dragged in.
func (p *playRun) agentPullFailedBlocker(group int, reason, detail string, blocker Unit, yd float64) {
	d := map[string]any{"group": group, "reason": reason}
	if detail != "" {
		d["detail"] = detail
	}
	if !blocker.GUID.IsZero() {
		d["blocker"] = map[string]any{"guid": guidText(blocker.GUID), "entry": blocker.Entry, "yd": yd}
	}
	p.rec.Event(p.now(), "agent_pull_failed", d)
}

// mobOnTank says whether the mob is fighting the configured tank: the tank's take, which the fallback's hand-off
// waits for. A mob on the healer or a damage dealer is the party's fight, but it is not the tank's take, and the
// bring-back keeps ordering (or fails at its own bound) instead of calling the hand-off done.
func (p *playRun) mobOnTank(u Unit) bool {
	tank := p.tankGUID()
	return !tank.IsZero() && u.Target == tank
}

// agentPull is the leading player's own pull (part of #88's live 2026-11-24 pull): a fallback, taken only after the
// tank was ordered and refused the sight of the marked skull at least once (the review of 2026-11-24). The agent
// walks into the range its own attack opens from, in line of sight of the skull (agentReach's approach, bounded by the
// approach's own limits), attacks it the way a player leading a group would, and as soon as the mob is fighting it,
// walks back to where the party waits so the mob follows. The tank is ordered onto it again once the mob stands within
// PlayTankEngageYd of it (a body beside the tank is inside the module's own line of sight), and the normal fight goes
// on from there. It is bounded by the limits' PullReach (the approach and the wait for the mob to turn) and PullBack
// (the walk back), and it never stands and tanks under PlayAgentPullHP of the agent's health or with that health
// unknown. At most one per group. false means the pull failed: the caller takes one more tank attempt and then stops
// pull-failed (a pack) or gives the stranger up.
func (p *playRun) agentPull(ctx context.Context, group int, members []Unit, skull Unit, why string) bool {
	if p.stopReason != "" {
		return false
	}
	// The clearance's baseline is this pull's own: a later pull stands somewhere else, and its approaches are measured
	// from where it began.
	p.approachBase = map[wire.GUID]float64{}
	if skull.GUID.IsZero() || skull.Dead || skull.Friendly {
		p.agentPullFailed(group, "gone")
		return false
	}
	// A plan boss inside the core's assistance radius of the mob would join the fight on the agent's own hit: that is
	// the boss's pull, not a leading player's, so the agent does not pull here (the caller stops as it would have). A
	// boss that is a member of the pack being pulled is that pack's own unit (a pooled boss at the spot its pack stands
	// on): its pull is this pull, not a neighbour's.
	if entry, yd, near := p.bossNear(skull.Pos, PlayAssistYd, members); near {
		p.rec.Event(p.now(), "agent_pull_skipped", map[string]any{
			"group": group, "reason": "boss-near", "target": skull.GUID.String(), "entry": skull.Entry,
			"boss": entry, "boss_yd": yd,
		})
		return false
	}
	if group >= 0 {
		if p.agentPulled[group] {
			p.agentPullFailed(group, "already-pulled")
			return false
		}
		p.agentPulled[group] = true
	} else {
		if p.agentPulledUnit[skull.GUID] {
			p.agentPullFailed(group, "already-pulled")
			return false
		}
		p.agentPulledUnit[skull.GUID] = true
	}
	p.refreshSelf()
	// The pull stand is where the party waited (the plan's point for a pack, the agent's own for a stranger): the
	// agent walks back there, so the mob comes to the bots.
	wait := p.pullStand
	p.rec.Event(p.now(), "agent_pull", map[string]any{
		"group": group, "why": why, "refusals": p.sightRefusals(),
		"yd": dist3(p.self, skull.Pos), "stand_yd": dist3(p.self, wait),
		"x": wait[0], "y": wait[1], "z": wait[2],
	})
	// The marks and the selection are the pull's own: the skull is the unit the agent hits and the bots are ordered on,
	// the cross the next of the pack the plan kills.
	_, cross := p.skullAndCross(members)
	if !p.mark(ctx, skull.GUID, party.MarkSkull) || !p.mark(ctx, cross.GUID, party.MarkCross) {
		return false
	}
	p.skull = skull.GUID
	p.pullSet = p.pullSet[:0]
	for _, u := range members {
		p.pullSet = append(p.pullSet, u.GUID)
	}
	if err := p.ports.Player.Select(skull.GUID); err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
		} else {
			p.stop("select")
		}
		return false
	}
	u, ok := p.agentReach(ctx, group, skull, wait)
	if !ok {
		_ = p.ports.Player.StopAttack()
		return false
	}
	p.rec.Event(p.now(), "agent_pull_engaged", map[string]any{
		"target": u.GUID.String(), "entry": u.Entry, "yd": dist3(p.self, u.Pos),
	})
	if !p.agentBringBack(ctx, wait, u.GUID) {
		_ = p.ports.Player.StopAttack()
		if p.stopReason == "" {
			p.agentPullFailed(group, "bring-back")
		}
		return false
	}
	return true
}

// tankRetry is the one normal attempt a pack gets after its agent pull failed: the same marks and the tank's order as
// the pull makes them, and a wait (the pull's own window) for the TANK's take - the mob on a bot, never merely on the
// agent, whose own fight is exactly what failed. The module's sight refusal ends the attempt at once: the order is
// spent, and waiting out the window would not change its verdict. A mob the pull has already killed (or one the party
// holds) answers it. It is the caller's stop when false.
func (p *playRun) tankRetry(ctx context.Context, members []Unit, skull, cross Unit) bool {
	if skull.GUID.IsZero() {
		return false
	}
	if !p.mark(ctx, skull.GUID, party.MarkSkull) || !p.mark(ctx, cross.GUID, party.MarkCross) {
		return false
	}
	p.skull = skull.GUID
	p.pullSet = p.pullSet[:0]
	for _, u := range members {
		p.pullSet = append(p.pullSet, u.GUID)
	}
	p.refused, p.orderCode = false, ""
	before := p.sightRefusals()
	if !p.order(ctx, p.cfg.Bots[0], skull.GUID) {
		return false
	}
	deadline := p.now().Add(p.lim.Pull)
	seenDead := map[wire.GUID]bool{}
	for {
		units := p.ports.World.Units()
		for _, g := range p.pullSet {
			if u, ok := unitByGUID(units, g); ok && u.Dead {
				seenDead[g] = true
			}
		}
		if p.pullCleared(units, seenDead) {
			return true
		}
		// The retry's take is the skull's own: an add the party's social aggro put on the tank is no proof that the
		// mob the agent pulled is off the agent and on the tank.
		for _, u := range units {
			if u.GUID != skull.GUID || u.Dead || u.Friendly {
				continue
			}
			if p.mobOnTank(u) {
				return true
			}
		}
		if p.sightRefusals() > before {
			p.refused = true
			return false
		}
		if p.timeUp() {
			p.stop("time")
			return false
		}
		if !p.now().Before(deadline) {
			return false
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return false
		}
	}
}

// agentPullTimeoutReason is the pull's reason at its PullReach bound: the health floor when it held the agent back, the
// approach when the mob never stood in range and in sight, and reach-timeout when the agent stood in its pull position
// and the wait for the mob to turn ran out. The health rows are read afresh (they are what the bound's last pass holds).
func (p *playRun) agentPullTimeoutReason(u Unit) string {
	if pct, known := p.agentHealth(); !known {
		return "health-unknown"
	} else if pct < PlayAgentPullHP {
		return "low-health"
	}
	if !p.inPullPosition(u) {
		return "approach-timeout"
	}
	return "reach-timeout"
}

// agentReach walks the agent into the position its own pull opens from - the range of the attack it attacks with, in
// line of sight of the skull - attacks it and waits (bounded by PlayLimits.PullReach) for it to turn on the agent. The
// walk is the navmesh's, along the approach's own bounds (agentApproachPoint), and it walks the path the approach
// checked. A target the bounds cannot reach fails the pull with the reason (no-path, no-sight-after-approach), and a
// pull whose own clock runs out fails it with approach-timeout, reach-timeout or the health row that held it back. The
// agent stops advancing and backs off to the party while its health is under PlayAgentPullHP or unknown. A mob that
// turns on the party meanwhile is answered by that (true). A stop of the run's own is the run's.
func (p *playRun) agentReach(ctx context.Context, group int, skull Unit, wait Vec3) (Unit, bool) {
	deadline := p.now().Add(p.lim.PullReach)
	attacking := false
	statsAt := time.Time{}
	for {
		if p.stopReason != "" {
			return Unit{}, false
		}
		p.refreshSelf()
		u, ok := unitByGUID(p.ports.World.Units(), skull.GUID)
		if !ok || u.Friendly {
			p.agentPullFailed(group, "gone")
			return Unit{}, false
		}
		// The character's own swing killed it: the pull is answered by the kill (the bring-back records it).
		if u.Dead {
			return u, true
		}
		if p.partyMember(u.Target) {
			return u, true
		}
		// The pull's own clock is read on every pass, whatever the pass would do next: the wait for a mob that never
		// turns is as bounded as the approach, and the run's budget ends the pull too.
		if p.timeUp() {
			p.stop("time")
			return Unit{}, false
		}
		if !p.now().Before(deadline) {
			p.agentPullFailed(group, p.agentPullTimeoutReason(u))
			return Unit{}, false
		}
		// Low or unknown health: never walk into the mob, keep to the party instead (the pull is bounded and fails
		// there). An unknown row is asked for afresh while the bound lasts, so a stale roster can answer it.
		if !p.agentSafeToPull() {
			if _, known := p.agentHealth(); !known {
				if now := p.now(); !now.Before(statsAt) {
					if lead := p.ports.Group.Leader(); !lead.IsZero() {
						if err := p.ports.Group.RequestStats(ctx, []wire.GUID{lead}); err != nil && errors.Is(err, ErrLinkLost) {
							p.linkLost()
							return Unit{}, false
						}
					}
					statsAt = now.Add(playAgentHealthStatsEvery)
				}
			}
			if dist3(p.self, wait) > PlayPullGatherYd {
				attacking = false
				p.agentWalkTo(ctx, wait, deadline)
				if p.stopReason != "" {
					return Unit{}, false
				}
				continue
			}
			if !p.sleep(ctx, p.lim.Poll) {
				return Unit{}, false
			}
			continue
		}
		if !p.inPullPosition(u) {
			attacking = false
			to, path, detail, blocker, blockerYd, ok := p.agentApproachPoint(group, u.Pos)
			if !ok {
				p.agentPullFailedBlocker(group, "no-path", detail, blocker, blockerYd)
				return Unit{}, false
			}
			if dist3(p.self, to) <= PlayArriveYd {
				// The bounds leave no nearer point: in range without a line is an approach that reached its own end;
				// out of range means the path's own end is not inside the range.
				if dist3(p.self, u.Pos) <= PlayAgentReachYd {
					p.agentPullFailed(group, "no-sight-after-approach")
				} else {
					p.agentPullFailedBlocker(group, "no-path", detail, blocker, blockerYd)
				}
				return Unit{}, false
			}
			// The path walked is the path the approach checked: its own points, never a second query that could answer
			// another way.
			p.agentWalkPath(ctx, path, deadline)
			if p.stopReason != "" {
				return Unit{}, false
			}
			continue
		}
		if !attacking {
			// Attack points the character's own fight at the mob and the tick that follows starts the swing (the
			// adapter's swing starts on a tick, not on the point); one tick is the pull's whole swing, so the mob
			// arrives alive.
			if err := p.ports.Player.Attack(u.GUID); err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
				} else {
					p.stop("attack")
				}
				return Unit{}, false
			}
			if err := p.ports.Player.FightTick(ctx, u.GUID); err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
				} else {
					p.stop("attack")
				}
				return Unit{}, false
			}
			attacking = true
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return Unit{}, false
		}
	}
}

// agentBringBack walks the agent back to where the party waits, the mob following it, and orders the tank onto the mob
// as soon as it stands within PlayTankEngageYd of the tank (its re-order re-sends the mark). It is bounded by
// PlayPullBack and by the run's own clock. A mob the tank took (mobOnTank) or that died on the way is the party's
// already. A refused tank order is not a stop in itself: the order goes again on the next poll while the bound lasts,
// and an accepted one still waits (PlayLimits.TankTake) for the tank to actually take the mob, because a sight refusal
// arrives as a whisper, not as the order's code. Under PlayAgentPullHP of health the agent keeps retreating to the
// party on every poll, never standing and trading blows. A stop of the run's own is the run's.
func (p *playRun) agentBringBack(ctx context.Context, wait Vec3, guid wire.GUID) bool {
	deadline := p.now().Add(p.lim.PullBack)
	again := false
	for {
		if p.stopReason != "" {
			return false
		}
		if p.timeUp() {
			p.stop("time")
			return false
		}
		p.refreshSelf()
		u, ok := unitByGUID(p.ports.World.Units(), guid)
		if !ok {
			return false
		}
		if u.Dead {
			p.rec.Event(p.now(), "agent_pull_back", map[string]any{"target": guid.String(), "dead": true})
			return true
		}
		// The tank already has it: the walk back is not needed.
		if p.mobOnTank(u) {
			p.rec.Event(p.now(), "agent_pull_back", map[string]any{
				"target": guid.String(), "tank_yd": p.tankYdTo(u.Pos), "yd": dist3(p.self, wait),
			})
			return true
		}
		if !p.now().Before(deadline) {
			return false
		}
		// Back to the stand, the mob following: the tank takes it once it stands beside the party (the module's line of
		// sight from a body's reach passes there). The walk goes out again on every poll while the agent stands off the
		// party, so a low agent (whose chase pushes it out and which may not trade blows) keeps retreating instead of
		// standing where it ended up.
		if dist3(p.self, wait) > PlayPullGatherYd {
			p.agentWalkTo(ctx, wait, deadline)
			if p.stopReason != "" {
				return false
			}
			continue
		}
		if p.tankNear(u.Pos, PlayTankEngageYd) {
			if p.orderTank(ctx, guid, deadline) {
				p.rec.Event(p.now(), "agent_pull_back", map[string]any{
					"target": guid.String(), "tank_yd": p.tankYdTo(u.Pos), "yd": dist3(p.self, wait),
				})
				return true
			}
			if p.stopReason != "" {
				return false
			}
		}
		// Beside the party, waiting for the mob (or for its turn to the tank): a healthy agent keeps its own fight on
		// it (the walk interrupted the swing), and one under the health floor keeps off the mob and keeps retreating
		// (never stands and tanks).
		if !again && p.agentSafeToPull() && dist3(p.self, u.Pos) <= PlayAgentReachYd {
			if err := p.ports.Player.Attack(u.GUID); err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
				} else {
					p.stop("attack")
				}
				return false
			}
			if err := p.ports.Player.FightTick(ctx, u.GUID); err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
				} else {
					p.stop("attack")
				}
				return false
			}
			again = true
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return false
		}
	}
}

// orderTank marks the skull and orders the tank onto it, reporting whether the tank TOOK it. The module's own answer is
// no proof: a sight refusal arrives as its whisper ("I dont see my rti attack target"), never as the order's reply
// code, so an accepted order waits up to PlayLimits.TankTake (never past the caller's deadline) for the mob to turn on
// the tank or die. A refusal in that window, or the window's end with the mob still not the tank's, is false: the
// caller's own bound is what re-orders once the mob stands nearer.
func (p *playRun) orderTank(ctx context.Context, guid wire.GUID, until time.Time) bool {
	if !p.mark(ctx, guid, party.MarkSkull) {
		return false
	}
	before := p.sightRefusals()
	if !p.order(ctx, p.cfg.Bots[0], guid) {
		return false
	}
	if p.orderCode != "" {
		return false
	}
	deadline := p.now().Add(p.lim.TankTake)
	if deadline.After(until) {
		deadline = until
	}
	for {
		u, ok := unitByGUID(p.ports.World.Units(), guid)
		if !ok {
			return false
		}
		if u.Dead || p.mobOnTank(u) {
			return true
		}
		if p.sightRefusals() > before {
			return false
		}
		if !p.now().Before(deadline) {
			return false
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return false
		}
	}
}

// tankYdTo is the distance from where the tank stands to at, -1 when the tank's position is unknown.
func (p *playRun) tankYdTo(at Vec3) float64 {
	if pos, ok := p.tankPos(); ok {
		return dist3(pos, at)
	}
	return -1
}

// bossNear is the plan boss within yd of at, with its distance: the boss's live unit where the view has it (a
// patrolling boss is judged where it really stands) and the plan's own point where the view has not sent it yet. A boss
// seen dead is no neighbour, and neither is the boss's own unit when the pull's members hold it: pulling that pack pulls
// the boss on purpose, so its unit is no reason to hand the pull back to the tank. Another live unit of the same entry
// outside the pull is still judged.
func (p *playRun) bossNear(at Vec3, yd float64, members []Unit) (uint32, float64, bool) {
	units := p.ports.World.Units()
	for _, leg := range p.route.Legs {
		if leg.Boss == nil || p.bossKilled[leg.Boss.Entry] {
			continue
		}
		pos, alive, seen := leg.Boss.Pos, true, false
		for _, u := range units {
			if u.Entry != leg.Boss.Entry || pullMemberUnit(members, u.GUID) {
				continue
			}
			seen = true
			if u.Dead || u.Friendly {
				alive = false
				break
			}
			pos = u.Pos
		}
		if !alive {
			continue
		}
		if !seen && pullMemberEntry(members, leg.Boss.Entry) {
			// No unit of the entry outside the pull is in view and the pack lists that entry as its own: the plan's
			// point is that member's spot, not a neighbour.
			continue
		}
		if d := dist3(pos, at); d <= yd {
			return leg.Boss.Entry, d, true
		}
	}
	return 0, 0, false
}

// pullMemberUnit reports whether the pull's live units hold guid: a pooled boss the pack row lists as its own member is
// that pack's unit, so the agent's swing at the pack is the boss's pull by design.
func pullMemberUnit(units []Unit, guid wire.GUID) bool {
	for _, u := range units {
		if u.GUID == guid {
			return true
		}
	}
	return false
}

// pullMemberEntry reports whether the pull's live units name entry, for a boss the view has not sent at all.
func pullMemberEntry(units []Unit, entry uint32) bool {
	for _, u := range units {
		if u.Entry == entry {
			return true
		}
	}
	return false
}

// agentWalkTo walks the retreat to the party or the walk back inside the pull's clock: it asks the navmesh for a path
// and walks it (agentWalkPath). A route the mesh cannot complete and a walk error are the run's own stop here, as they
// were under the old pull walk: these are the pull's own movements, not the approach whose bounds fail only the pull.
func (p *playRun) agentWalkTo(ctx context.Context, to Vec3, deadline time.Time) {
	p.refreshSelf()
	if dist3(p.self, to) <= PlayArriveYd {
		return
	}
	route, err := p.walkGoal(p.self, to)
	if err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
		} else {
			p.stop("walk")
		}
		return
	}
	if route.Kind != navmesh.RouteComplete {
		p.walkPartial(route, to, "pull")
		p.stop("walk:" + string(route.Kind))
		return
	}
	p.agentWalkPath(ctx, route.Points, deadline)
}

// agentWalkPath walks one path of the pull's own movement inside the pull's clock: the points split into the run's
// walk segments, with the pull's deadline on the walk's own context (a blocked mover answers it), and without the leg
// walk's straggler waits - the pull is short and the party waits at the stand. The approach hands it the very points
// agentApproachPoint checked for packs, so the path checked is the path walked. A walk the deadline ended is the
// caller's own bound (its deadline check names the timeout), a map change is the next look's, and a stop of the run's
// own is the run's.
func (p *playRun) agentWalkPath(ctx context.Context, points []Vec3, deadline time.Time) {
	if len(points) < 2 {
		return
	}
	// The pull's clock is the run's own (virtual under the fake), and a context deadline is wall time: the remaining
	// duration, not the deadline instant, is what a blocked walker is given.
	left := deadline.Sub(p.now())
	if left <= 0 {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	for _, seg := range SplitRoute(points, PlaySegmentYd) {
		if !p.now().Before(deadline) {
			return
		}
		if err := p.ports.Walker.Walk(wctx, seg); err != nil {
			switch {
			case errors.Is(err, ErrMapChange):
			case errors.Is(err, ErrLinkLost):
				p.linkLost()
			case errors.Is(err, context.DeadlineExceeded):
			default:
				p.stop("walk")
			}
			return
		}
		p.refreshSelf()
		if _, bad := p.route.InAvoid(p.self); bad {
			p.stop("avoid")
			return
		}
	}
}

// inPullPosition says whether the agent's own pull can land from where it stands: inside the range of the attack the
// pull opens with, and in line of sight of the mob. Sight unknown (no port, no answer) is not a refusal: the module
// judges its own line, and the swing's contact is the fallback's proof.
func (p *playRun) inPullPosition(u Unit) bool {
	if dist3(p.self, u.Pos) > PlayAgentReachYd {
		return false
	}
	in, known := p.sightAt(p.self, u.Pos)
	return !known || in
}

// agentApproachPoint is where the agent's own approach walks to, and the path it walks there: a point on the navmesh
// path to the mob, PlayAgentPullMarginYd inside the range of the attack the pull opens with so the walk's own arrival
// tolerance still lands in range, bounded four ways: PlayAgentApproachPathYd (the path it may walk),
// PlayAgentApproachPastYd (never this far past the plan's pull stand), PlayAgentApproachPackYd (the clearance it keeps
// from live hostiles it is not pulling) and the pull's own time limit, which the caller reads. When the checked path
// cannot keep that clearance, the best path inside the other bounds is the longest prefix of it that ends a walk
// margin short of the first hostile: the approach walks that prefix and plans again from there, never through the
// pack. ok is false when no point inside those bounds exists; detail names the bound that refused it (path,
// path-length, past-stand, pack-near), and blocker is the hostile a pack-near bound stopped short of, with its
// distance from the mob (the zero unit for every other bound). path is the checked polyline, ending exactly on to.
func (p *playRun) agentApproachPoint(group int, at Vec3) (Vec3, []Vec3, string, Unit, float64, bool) {
	p.refreshSelf()
	// The clearance's baseline belongs to the run, across the approach's re-plans: a run that has none yet builds it
	// here. A nil map would let packOnPath keep the start-inside distances in its throwaway one, and the next re-plan
	// would measure the same hostiles from scratch.
	if p.approachBase == nil {
		p.approachBase = map[wire.GUID]float64{}
	}
	stop := PlayAgentReachYd - PlayAgentPullMarginYd
	route, err := p.ports.Walker.Path(p.self, at)
	if err != nil || route.Kind != navmesh.RouteComplete || len(route.Points) < 2 {
		return Vec3{}, nil, "path", Unit{}, 0, false
	}
	walked := pathLength(route.Points) - stop
	if walked > PlayAgentApproachPathYd {
		return Vec3{}, nil, "path-length", Unit{}, 0, false
	}
	to := pathEndPoint(route.Points, stop)
	if dist3(p.pullStand, to) > PlayAgentApproachPastYd {
		return Vec3{}, nil, "past-stand", Unit{}, 0, false
	}
	if enterAt, blocker, blocked := p.packOnPath(group, at, route.Points, stop, p.approachBase); blocked {
		blockerYd := dist3(blocker.Pos, at)
		clear := enterAt - PlayAgentPullMarginYd
		if clear <= PlayArriveYd {
			return Vec3{}, nil, "pack-near", blocker, blockerYd, false
		}
		detour := pathEndPoint(route.Points, pathLength(route.Points)-clear)
		if dist3(p.pullStand, detour) > PlayAgentApproachPastYd {
			return Vec3{}, nil, "pack-near", blocker, blockerYd, false
		}
		return detour, pathPrefix(route.Points, clear), "", Unit{}, 0, true
	}
	return to, pathPrefix(route.Points, walked), "", Unit{}, 0, true
}

// packOnPath reports the first live hostile the path comes within PlayAgentApproachPackYd of, and how far along that
// path the walk first reaches it: the walk would draw that pack into the fight with the pull. base is where each
// hostile's start-inside distance is kept: the agent approach passes its own map (kept across its re-plans), and a
// caller whose path starts somewhere else passes nil for a map of its own, so it cannot move the agent's baseline. The
// path is the navmesh polyline from the agent to the mob, walked from its start to stop yd short of its end. The units
// are the view's: any live hostile the pull is not taking - another pack of the plan, a patrol no plan group claims,
// a stranger - but not one already fighting the party, not one within PlayAssistYd of the skull (that is the pull's own
// social add) and not the pull's own units. The party's own pets, totems and guardians (units a roster member owns)
// and critters are no pack; a unit owned by anyone else (an enemy hunter's pet, a hostile totem) is. Where the agent
// already stands inside a hostile's clearance, the path blocks only where it comes nearer to that hostile than the
// agent stands now (less PlayAgentApproachStartEpsYd); outside it the clearance is the plain radius. A pack the view
// does not carry is unknown and blocks nothing.
func (p *playRun) packOnPath(group int, target Vec3, points []Vec3, stop float64, base map[wire.GUID]float64) (float64, Unit, bool) {
	if base == nil {
		base = map[wire.GUID]float64{}
	}
	limit := pathLength(points) - stop
	if limit <= 0 {
		return 0, Unit{}, false
	}
	units := p.ports.World.Units()
	claim := p.claim(units)
	// The party is read once: a unit already fighting one of its members is in the pull, not in the way.
	roster := p.roster()
	engaged := func(g wire.GUID) bool {
		if g.IsZero() {
			return false
		}
		for _, m := range roster {
			if m.GUID == g {
				return true
			}
		}
		return false
	}
	best := math.Inf(1)
	var blocker Unit
	for i, u := range units {
		if u.Dead || u.Friendly || u.Critter || p.partyOwned(u) {
			continue
		}
		if gid, ok := claim.GroupOf(i); ok && group >= 0 && gid == group {
			continue
		}
		if slices.Contains(p.pullSet, u.GUID) || engaged(u.Target) {
			continue
		}
		if dist3(u.Pos, target) <= PlayAssistYd {
			continue
		}
		// Standing inside the clearance already: only nearer than the first plan that stood inside it counts (a hostile
		// the agent stands on, within the slack, can be walked away from and blocks nothing). That distance is kept per
		// unit while the pass' start is still inside the clearance: each pass' own distance let repeated re-plans creep a
		// little nearer every time (about the slack per pass, until the pull's deadline). A start outside the clearance
		// (an earlier walk took the agent out) drops the kept distance and the plain radius applies again - the recorded
		// distance is not a licence to re-enter nearer than the clearance allows.
		radius := PlayAgentApproachPackYd
		here := dist3(points[0], u.Pos)
		if here < radius {
			if kept, ok := base[u.GUID]; ok {
				here = kept
			} else {
				base[u.GUID] = here
			}
			radius = here - PlayAgentApproachStartEpsYd
		} else {
			delete(base, u.GUID)
		}
		if radius <= 0 {
			continue
		}
		if at, ok := pathEnterYd(points, limit, u.Pos, radius); ok && at < best {
			best, blocker = at, u
		}
	}
	// A hostile the view no longer carries is unknown: its remembered distance goes with it, so a later sighting cannot
	// reuse a baseline taken before the walk left the clearance (the unit dropped out of sight in between, and no pass
	// looked at it to drop the value).
	for g := range base {
		present := false
		for _, u := range units {
			if u.GUID == g {
				present = true
				break
			}
		}
		if !present {
			delete(base, g)
		}
	}
	if math.IsInf(best, 1) {
		return 0, Unit{}, false
	}
	return best, blocker, true
}

// pathEnterYd is how far along the polyline's first limit yd the path first comes within radius of at.
func pathEnterYd(points []Vec3, limit float64, at Vec3, radius float64) (float64, bool) {
	walked := 0.0
	for i := 1; i < len(points) && walked < limit; i++ {
		seg := dist3(points[i-1], points[i])
		if seg <= 0 {
			continue
		}
		end := math.Min(seg, limit-walked)
		if d, ok := segmentEnterYd(points[i-1], points[i], end, at, radius); ok {
			return walked + d, true
		}
		walked += end
	}
	return 0, false
}

// segmentEnterYd is how far along a-b (at most limit yd) the segment first comes within radius of at: the smaller
// root of |a + t*(b-a) - at|^2 = radius^2. A segment that starts inside is entered at its start.
func segmentEnterYd(a, b Vec3, limit float64, at Vec3, radius float64) (float64, bool) {
	dx, dy, dz := float64(b[0]-a[0]), float64(b[1]-a[1]), float64(b[2]-a[2])
	len2 := dx*dx + dy*dy + dz*dz
	if len2 == 0 {
		return 0, false
	}
	fx, fy, fz := float64(a[0]-at[0]), float64(a[1]-at[1]), float64(a[2]-at[2])
	bq := 2 * (fx*dx + fy*dy + fz*dz)
	cq := fx*fx + fy*fy + fz*fz - radius*radius
	if cq <= 0 {
		return 0, true
	}
	disc := bq*bq - 4*len2*cq
	if disc < 0 {
		return 0, false
	}
	seg := math.Sqrt(len2)
	t := (-bq - math.Sqrt(disc)) / (2 * len2)
	if t < 0 || t*seg > limit {
		return 0, false
	}
	return t * seg, true
}

// pathPrefix is the polyline walked from its start to limit yd along it, ending exactly on that point (the start when
// limit is not positive).
func pathPrefix(points []Vec3, limit float64) []Vec3 {
	if len(points) < 2 || limit <= 0 {
		if len(points) == 0 {
			return nil
		}
		return points[:1]
	}
	out := []Vec3{points[0]}
	walked := 0.0
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		seg := dist3(a, b)
		if seg <= 0 {
			continue
		}
		if walked+seg >= limit {
			return append(out, lerpVec(a, b, (limit-walked)/seg))
		}
		out = append(out, b)
		walked += seg
	}
	return out
}

// pathLength is the polyline's length.
func pathLength(points []Vec3) float64 {
	var total float64
	for i := 1; i < len(points); i++ {
		total += dist3(points[i-1], points[i])
	}
	return total
}

// pathEndPoint is the point of the polyline that stands yd short of its end (the start when the path is shorter).
func pathEndPoint(points []Vec3, yd float64) Vec3 {
	left := yd
	for i := len(points) - 1; i > 0; i-- {
		a, b := points[i], points[i-1]
		seg := dist3(a, b)
		if seg <= 0 {
			continue
		}
		if seg >= left {
			return lerpVec(a, b, left/seg)
		}
		left -= seg
	}
	return points[0]
}

// orderDamage orders every damage dealer onto a target: a party's two, or a raid's damage dealers and off-tanks. It
// reports whether every order was sent; the first failure ends the fight.
func (p *playRun) orderDamage(ctx context.Context, target wire.GUID) bool {
	for _, name := range p.damageNames() {
		if !p.order(ctx, name, target) {
			return false
		}
	}
	return true
}

// fight runs one fight: the damage dealers are ordered onto the skull once the pack is on the tank, the agent swings
// himself 1.5 s later, a dead skull moves to the cross and the cross to the next living unit (with both damage dealers
// re-ordered), the tank is ordered back onto a skull that took the pack off it, and the fight ends when no living unit
// has targeted a party member for the quiet window. The fight's cap stops the run.
//
// outside is the walk back from a revive's fight: the party inside the instance may be down while the leader fights on
// the outer map, and that is not the instance's fight or its recovery. Such a fight ends when its attackers are dead
// or gone (a win), when the leader dies (StateDeadWait, the walk's own named stop), or at the fight's cap. A bot down
// inside is ignored, and the fight never hands the run to a wipe.
func (p *playRun) fight(ctx context.Context, outside bool) string {
	p.refreshSelf()
	p.inFight = true
	p.raidBossFought = false
	defer func() { p.inFight = false }()
	start := p.now()
	deadline := start.Add(p.lim.Fight)
	agentAt := start.Add(p.lim.AgentHit)
	swinging := false
	var calm, broke, idle time.Time
	adds := 0
	// A fight resumed after the character's death has lost its selection, and the module's attack takes the requester's
	// selected unit: the skull is selected again before either order.
	if !p.skull.IsZero() {
		if err := p.ports.Player.Select(p.skull); err != nil {
			p.playerErr(err, "select")
			return ""
		}
	}
	if !p.orderDamage(ctx, p.skull) {
		return ""
	}
	for {
		if p.stopReason != "" || p.lost {
			return ""
		}
		if swinging {
			if err := p.ports.Player.FightTick(ctx, p.skull); err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
				} else {
					p.stop("fight")
				}
				return ""
			}
		}
		units := p.ports.World.Units()
		p.sample(units)
		p.noteDeaths()
		p.noteRaidBoss(units)
		p.noteBossSummons(units)
		p.latchDeadBosses(units)
		if outside {
			// The instance's party is not this fight's: a leader killed on the outer map is the walk's own loss (the
			// named revive-walk stop), and bots down inside never send the walk into the party's recovery.
			if p.ports.Player.Phase() != PhaseAlive {
				p.deadFrom = StateFight
				return StateDeadWait
			}
		} else {
			if p.wiped() {
				return p.endFight(ctx, adds, units, false)
			}
			if p.ports.Player.Phase() != PhaseAlive {
				p.deadFrom = StateFight
				return StateDeadWait
			}
		}
		// A boss's cast that asks the leader to leave its circle: the leader stops swinging and walks out, then the
		// loop swings again at once. A skipped move leaves the swing and the view alone. A walk that began but did not
		// complete still moved the leader, so its view is stale too: the loop reads the world again before it judges
		// the fight or orders anything at a unit that may have died or left meanwhile.
		if left, tried := p.moveOut(ctx, units); left || tried {
			swinging = false
			agentAt = p.now()
			continue
		}
		if p.stopReason != "" || p.lost {
			return ""
		}
		now := p.now()
		live, extra := p.engaged(units)
		adds = max(adds, extra)
		if outside {
			p.adoptOutsideAdds(units)
		}
		switch {
		case live > 0:
			calm, idle = time.Time{}, time.Time{}
		case !p.pullAlive(units):
			idle = time.Time{}
			if calm.IsZero() {
				calm = now
			}
			if now.Sub(calm) >= p.lim.FightQuiet {
				return p.endFight(ctx, adds, units, outside)
			}
		default:
			// Nothing of the pull is on the party and one of its units still stands: a member that never aggroed (a
			// pillar between it and the party) or one that evaded would hold the fight open to its cap. A unit gets the
			// pull's own window (counted from the last order that named it) to turn on the party: a boss that waits for
			// the tank to walk to it is not idle. Past it the unit is dropped from the pull, so the fight can end; it is
			// alive, so its pack is not counted fought and the run pulls the pack again.
			calm = time.Time{}
			if idle.IsZero() {
				idle = now
			}
			if now.Sub(idle) >= max(p.lim.FightQuiet, p.lim.Pull) {
				p.dropIdle(units)
				idle = time.Time{}
			}
		}
		if !now.Before(deadline) {
			p.stop("fight-timeout")
			return ""
		}
		if p.skullGone(units) {
			if next, cross := p.nextSkull(units); !next.GUID.IsZero() {
				if !p.setSkull(ctx, next, cross, swinging) {
					return ""
				}
				broke, idle = time.Time{}, time.Time{}
			}
		}
		// A tactics kill_first add that joins the fight after the pull outranks a living boss: the plan's order is
		// first, then those adds, then the boss. Its skull is taken over as soon as it engages the party, and only by a
		// unit the order ranks strictly above the skull in hand: the nearest of several live units of one entry is no
		// takeover, so a pack of one `first` entry never gets its skull re-marked and its orders re-sent each pass.
		if p.bossRun && !p.skullGone(units) {
			if next, cross := p.bossNext(units); !next.GUID.IsZero() && next.GUID != p.skull && p.bossTakeover(next, units) {
				if !p.setSkull(ctx, next, cross, swinging) {
					return ""
				}
				broke, idle = time.Time{}, time.Time{}
			}
		}
		if u, ok := unitByGUID(units, p.skull); ok && !u.Dead && !u.Target.IsZero() && p.partyMember(u.Target) && u.Target != p.tankGUID() {
			if broke.IsZero() {
				broke = now
			}
			if now.Sub(broke) >= p.lim.TankBreak {
				if !p.order(ctx, p.cfg.Bots[0], p.skull) {
					return ""
				}
				broke = time.Time{}
			}
		} else {
			broke = time.Time{}
		}
		if !swinging && !now.Before(agentAt) && !p.skullGone(units) {
			if err := p.ports.Player.Attack(p.skull); err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
				} else {
					p.stop("attack")
				}
				return ""
			}
			swinging = true
		}
		if !p.sleep(ctx, p.lim.FightPoll) {
			return ""
		}
	}
}

// endFight closes a fight: the agent stops swinging, the instance's encounters are read, the pull's record is written
// and every bot is told to follow again. A boss fight whose boss the evidence does not count dead stops the run.
//
// An outside fight (the walk back from a revive) is only the walk's: its attackers are dead or gone, so it is the
// walk's win whatever the instance's party is doing, and it goes on with StateLoot. It never decides a wipe for the
// party inside, never follows the bots and never marks the instance's pack pulled.
func (p *playRun) endFight(ctx context.Context, adds int, units []Unit, outside bool) string {
	_ = p.ports.Player.StopAttack()
	p.drainEncounters()
	// The boss's kill is read before a wipe or a bot's corpse can take the run off the fight: the view is the last
	// one that saw it.
	p.latchBoss()
	p.rec.UpdatePull(func(r *PullRecord) { r.Adds = adds })
	p.rec.PullEnd(p.now(), 0)
	p.noteDeaths()
	boss := p.bossRun
	down := p.pullDown(units)
	if outside {
		// The walk's fight is won: its attackers are dead or gone. The instance's pull state, every field of it, is the
		// caller's to put back; this end must not mark the pack, follow the party or pick a recovery state.
		return StateLoot
	}
	// A raid never walks past a boss, and a boss that aggroed by itself is fought through the joined fight like any
	// hostile on the party: the run stops as soon as that fight ends, not after the walk to the boss's own pull. A
	// party the boss wiped is not a raid that reached it: the wipe goes through the regroup below and is counted.
	raidBoss := p.cfg.Raid != nil && p.raidBossFought && !p.wiped()
	p.bossRun = false
	p.raidBossFought = false
	p.moon = wire.GUID{}
	p.moveOutCast = nil
	p.skull, p.pullSet, p.pullGone = wire.GUID{}, p.pullSet[:0], p.pullGone[:0]
	if raidBoss {
		p.rec.Event(p.now(), "raid_boss_reached", map[string]any{"leg": p.legName(), "after_fight": true})
		p.stop("raid-boss-reached")
		return ""
	}
	// Nobody walks on while a member is down (§3.10): the whole party is the budget's wipe, the character's own death
	// takes the resurrect wait, and a bot's corpse alone is a regroup that costs no wipe.
	switch {
	case p.wiped():
		p.pack = -1
		return StateWipe
	case p.ports.Player.Phase() != PhaseAlive:
		p.deadFrom = ""
		p.pack = -1
		return StateDeadWait
	case len(p.downBots()) > 0:
		p.pack = -1
		return StateWipe
	}
	for _, name := range p.members() {
		if _, err := p.follow(ctx, name); p.fatal(err) {
			return ""
		}
	}
	if boss {
		entry := uint32(0)
		if leg := p.leg(); leg != nil && leg.Boss != nil {
			entry = leg.Boss.Entry
		}
		if !p.bossDone(entry) {
			p.stop("bosses-alive")
			return ""
		}
		return StateLoot
	}
	if down && p.pack >= 0 {
		p.pulled[p.pack] = true
	}
	p.pack = -1
	return StateLoot
}

// rest sits the party down after a fight: the run goes on once every member's health and every mana user's pool are
// back over the spec's bars, or the rest's cap passes (the bots eat and drink on their own; the run does not wait for
// ever, and a party that is still short goes on regardless).
func (p *playRun) rest(ctx context.Context) string {
	started := p.now()
	deadline := started.Add(p.lim.Rest)
	p.rec.Event(started, "rest", map[string]any{"leg": p.legName()})
	if _, err := p.ports.Player.Rest(ctx, p.lim.Rest); err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
		} else {
			p.stop("rest")
		}
		return ""
	}
	for {
		if p.ready() {
			p.rec.Event(p.now(), "rest_end", map[string]any{"seconds": p.now().Sub(started).Seconds()})
			return p.resumed()
		}
		if p.timeUp() {
			p.stop("time")
			return ""
		}
		if !p.now().Before(deadline) {
			p.rec.Event(p.now(), "rest_timeout", map[string]any{"seconds": p.now().Sub(started).Seconds()})
			return p.resumed()
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return ""
		}
	}
}

// restWait waits the rest's cap for the party's bars before a boss pull, the agent sitting as REST does: the run does
// not open a boss fight on a half-empty party. A timeout does not open that gate (the review of 2026-11-24): the party
// is ordered to rest again and given a second window of the same length. After the windows the boss is pulled only when
// the gate holds: the configured tank and healer are both in fresh party state, alive, and show bars at or above the
// gate's floors (the healer at BossHealMana of its mana and the tank at BossTankHP of its health). Anything else is a
// NAMED deficiency and the run stops `boss-not-ready` (2026-11-24: the gate failed open when a row
// was missing, the member was dead or a ghost, a bar had no maximum, or the healer's power was not mana). A downed role
// is no short bar: it goes to the recovery a death before a pull gets (gateRecover), and the gate runs again. A row the
// roster cannot read YET (missing, offline, a bar with no maximum) is no stop either: it keeps the window polling to its
// deadline, so a summon, a zone-in or a re-invite that pushes the row late still passes (the review of 2026-11-24, HIGH).
// It reports false only when the run itself ended or stopped at the gate.
func (p *playRun) restWait(ctx context.Context) bool {
	short := []map[string]any(nil)
	recovered := false
	for attempt := 0; attempt < 2; attempt++ {
		stopResting := false
		for window := 0; window < 2 && !stopResting; window++ {
			started := p.now()
			ev := "boss_rest"
			if window > 0 {
				ev = "boss_rest_again"
			}
			p.rec.Event(started, ev, p.withGateBars(map[string]any{"leg": p.legName()}))
			if _, err := p.ports.Player.Rest(ctx, p.lim.Rest); err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
				} else {
					p.stop("rest")
				}
				return false
			}
			deadline := started.Add(p.lim.Rest)
			statsAt := started
			for {
				// The gate judges fresh state: the roster is only as fresh as the server's last push.
				if now := p.now(); !now.Before(statsAt) {
					if !p.gateStats(ctx) {
						return false
					}
					statsAt = now.Add(gateStatsEvery)
				}
				deficient := p.bossGateShort()
				// Only two deficiencies end the window: a downed role (the recovery's) and a healer whose power is not
				// mana (permanent). A row the gate cannot read YET (missing, offline, a bar with no maximum) keeps the
				// window polling to its deadline: a summon, a zone-in or a re-invite may still push it (the review of
				// 2026-11-24, HIGH: ready() skipped such a row and the gate stopped on its first read).
				if p.gateDown(deficient) {
					stopResting = true // a corpse is no bar rest can mend: the recovery, then the gate again
					break
				}
				if p.gatePermanent(deficient) {
					stopResting = true
					break
				}
				if len(deficient) == 0 && p.ready() {
					p.rec.Event(p.now(), "boss_rest_end", p.withGateBars(map[string]any{
						"seconds": p.now().Sub(started).Seconds(), "window": window + 1,
					}))
					return true
				}
				if p.timeUp() {
					p.stop("time")
					return false
				}
				if !p.now().Before(deadline) {
					break
				}
				if !p.sleep(ctx, p.lim.Poll) {
					return false
				}
			}
			if stopResting {
				break
			}
			short = p.shortBars()
			p.rec.Event(p.now(), "boss_rest_timeout", p.withGateBars(map[string]any{
				"seconds": p.now().Sub(started).Seconds(), "window": window + 1, "short": short,
			}))
		}
		// A downed role is a death, not a short bar: the recovery, once, then the gate runs again on what it brought.
		if !p.gateStats(ctx) {
			return false
		}
		if attempt == 0 && !recovered && p.gateDown(p.bossGateShort()) {
			recovered = true
			if !p.gateRecover(ctx) {
				return false
			}
			continue
		}
		break
	}
	// The windows are spent: the gate's floors, or the run does not pull.
	if !p.gateStats(ctx) {
		return false
	}
	gate := p.withGateBars(map[string]any{"short": short})
	if deficient := p.bossGateShort(); len(deficient) > 0 {
		gate["gate"] = deficient
		p.rec.Event(p.now(), "boss_not_ready", gate)
		p.stop("boss-not-ready")
		return false
	}
	p.rec.Event(p.now(), "boss_pull_min_bars", gate)
	return true
}

// gateRoleNames are the two roles the gate needs: the configured tank and healer, in that order.
func (p *playRun) gateRoleNames() []string {
	out := make([]string, 0, 2)
	for i := 0; i < 2 && i < len(p.cfg.Bots); i++ {
		if p.cfg.Bots[i] != "" {
			out = append(out, p.cfg.Bots[i])
		}
	}
	return out
}

// gateDownNames are the gate's roles that are dead or ghosts: the recovery's, never a rest's.
func (p *playRun) gateDownNames() []string {
	var out []string
	for _, name := range p.gateRoleNames() {
		if m, ok := p.member(name); ok && (m.Dead || m.Ghost) {
			out = append(out, name)
		}
	}
	return out
}

// gateDown says whether the gate's deficiencies include a downed role (dead or a ghost).
func (p *playRun) gateDown(def []map[string]any) bool {
	for _, row := range def {
		switch row["why"] {
		case "dead", "a ghost":
			return true
		}
	}
	return false
}

// gatePermanent says whether the gate's deficiencies include one no rest can mend: the healer's power is not mana, so
// the pool the gate reads will never fill by sitting. A missing row, an offline role and a bar with no maximum are not
// permanent: their state arrives with a later push, and the rest window waits for it.
func (p *playRun) gatePermanent(def []map[string]any) bool {
	for _, row := range def {
		if why, _ := row["why"].(string); strings.HasPrefix(why, "power is not mana") {
			return true
		}
	}
	return false
}

// gateStatsEvery spaces the rest window's member stats requests: the gate judges fresh party state at most once a
// second while it polls, so a row that arrives between polls is read on the next one.
const gateStatsEvery = time.Second

// gateStats asks for the gate's roles' fresh party state: a roster row is only as fresh as the server's last push. A
// failed request is recorded once and the gate judges the roster it holds (a missing or unknown row fails closed); a
// lost link ends the run.
func (p *playRun) gateStats(ctx context.Context) bool {
	var guids []wire.GUID
	for _, name := range p.gateRoleNames() {
		if m, ok := p.member(name); ok && !m.GUID.IsZero() {
			guids = append(guids, m.GUID)
		}
	}
	if len(guids) == 0 {
		return true
	}
	if err := p.ports.Group.RequestStats(ctx, guids); err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
			return false
		}
		if !p.gateStatsErr {
			p.gateStatsErr = true
			p.rec.Event(p.now(), "boss_gate_stats_error", map[string]any{"error": err.Error()})
		}
	}
	return true
}

// gateRecover is the gate's way with a downed tank or healer: the same recovery a death before a pull gets. A standing
// healer raises a downed bot itself (BotRez); then the run sends the wipe's release and corpse-run whispers and reads
// fresh party state until no role is down. The whole wait is bounded by the recovery's Recover limit. It reports false
// only when the run itself ended; a role still down at the bound is left to the gate, whose rows are the stop's
// account (`boss-not-ready`).
func (p *playRun) gateRecover(ctx context.Context) bool {
	started := p.now()
	deadline := started.Add(p.lim.Recover)
	p.rec.Event(started, "boss_gate_recover", map[string]any{"down": p.slots(p.gateDownNames())})
	// The healer's own raise, as the regroup's first wait takes it.
	if p.healerCanRez() {
		botDeadline := p.now().Add(p.lim.BotRez)
		for !p.now().After(botDeadline) && len(p.gateDownNames()) > 0 {
			if !p.gateStats(ctx) {
				return false
			}
			if p.timeUp() {
				p.stop("time")
				return false
			}
			if !p.sleep(ctx, p.lim.Poll) {
				return false
			}
		}
	}
	if !p.gateStats(ctx) {
		return false
	}
	// The wipe's whispers: the dead release, then the ghosts run their corpses back.
	released := false
	for _, name := range p.gateRoleNames() {
		if m, ok := p.member(name); ok && m.Dead {
			if !p.whisper(ctx, name, botcmd.WhisperRelease) {
				return false
			}
			released = true
		}
	}
	if released && !p.sleep(ctx, p.lim.CorpseWord) {
		return false
	}
	for _, name := range p.gateRoleNames() {
		if m, ok := p.member(name); ok && m.Ghost {
			if !p.whisper(ctx, name, botcmd.WhisperCorpseRun) {
				return false
			}
		}
	}
	statsAt := time.Time{}
	for {
		if len(p.gateDownNames()) == 0 {
			p.rec.Event(p.now(), "boss_gate_recovered", map[string]any{
				"seconds": p.now().Sub(started).Seconds(),
				"gate":    p.bossGateShort(),
			})
			return true
		}
		if p.timeUp() {
			p.stop("time")
			return false
		}
		if !p.now().Before(deadline) {
			// The bound passed with a role still down: the gate's own rows are the stop's account, so it does not
			// invent a second stop reason here.
			p.rec.Event(p.now(), "boss_gate_recover_timeout", map[string]any{
				"seconds": p.now().Sub(started).Seconds(),
				"down":    p.slots(p.gateDownNames()),
			})
			return true
		}
		if now := p.now(); !now.Before(statsAt) {
			if !p.gateStats(ctx) {
				return false
			}
			statsAt = now.Add(recoverRefreshEvery)
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return false
		}
	}
}

// shortBars names the party's members under the rest's bars, with their values: the pre-boss gate's own account of a
// party that did not come back to its bars.
func (p *playRun) shortBars() []map[string]any {
	out := []map[string]any{}
	for _, m := range p.roster() {
		if m.Dead || m.Ghost {
			continue // a corpse's bars say nothing about whether the party may go on
		}
		if m.MaxHP > 0 && m.HP*100 < m.MaxHP*PlayRestHP {
			out = append(out, p.barRow(m, "hp", PlayRestHP, m.HP, m.MaxHP))
		}
		if m.PowerType == 0 && m.MaxPower > 0 && m.Power*100 < m.MaxPower*PlayRestMana {
			out = append(out, p.barRow(m, "mana", PlayRestMana, m.Power, m.MaxPower))
		}
	}
	return out
}

// bossGateShort names every gate deficiency: a role the roster lacks, one that is offline, dead or a ghost, a bar it
// cannot read (no maximum) and a bar under its floor. The gate fails CLOSED (2026-11-24): a
// missing, dead or unknown tank or healer is a deficiency, never a row to skip.
func (p *playRun) bossGateShort() []map[string]any {
	var out []map[string]any
	tank, healer := "", ""
	if len(p.cfg.Bots) > 0 {
		tank = p.cfg.Bots[0]
	}
	if len(p.cfg.Bots) > 1 {
		healer = p.cfg.Bots[1]
	}
	out = append(out, p.gateBar(tank, "hp", false)...)
	out = append(out, p.gateBar(healer, "mana", true)...)
	return out
}

// gateBar is one role's gate deficiency, if any: the tank's health (mana false) or the healer's mana pool (mana true).
// Every reason is named, so a stop says which member and what is wrong with it.
func (p *playRun) gateBar(name, bar string, mana bool) []map[string]any {
	who := "tank"
	if mana {
		who = "heal"
	}
	if name == "" {
		return []map[string]any{{"who": who, "bar": bar, "why": "no member is configured"}}
	}
	m, ok := p.member(name)
	switch {
	case !ok:
		return []map[string]any{p.gateWhy(name, bar, "not in the party roster", 0, 0)}
	case !m.Online:
		return []map[string]any{p.gateWhy(name, bar, "offline", 0, 0)}
	case m.Dead:
		return []map[string]any{p.gateWhy(name, bar, "dead", 0, 0)}
	case m.Ghost:
		return []map[string]any{p.gateWhy(name, bar, "a ghost", 0, 0)}
	case mana && m.PowerType != 0:
		return []map[string]any{p.gateWhy(name, bar, fmt.Sprintf("power is not mana (type %d)", m.PowerType), m.Power, m.MaxPower)}
	case mana && m.MaxPower <= 0:
		return []map[string]any{p.gateWhy(name, bar, "unknown bar (no maximum mana)", m.Power, m.MaxPower)}
	case !mana && m.MaxHP <= 0:
		return []map[string]any{p.gateWhy(name, bar, "unknown bar (no maximum health)", m.HP, m.MaxHP)}
	case mana && m.Power*100 < m.MaxPower*p.lim.BossHealMana:
		return []map[string]any{p.barRow(m, bar, p.lim.BossHealMana, m.Power, m.MaxPower)}
	case !mana && m.HP*100 < m.MaxHP*p.lim.BossTankHP:
		return []map[string]any{p.barRow(m, bar, p.lim.BossTankHP, m.HP, m.MaxHP)}
	}
	return nil
}

// gateWhy is one named gate deficiency: who (its slot, never its name), the bar the gate needs, what is wrong, and the
// reading when there was one.
func (p *playRun) gateWhy(name, bar, why string, value, max int) map[string]any {
	row := map[string]any{"who": p.slot(name), "bar": bar, "why": why}
	if value != 0 || max != 0 {
		row["value"], row["max"] = value, max
	}
	return row
}

// barRow is one member's short bar for the gate's events: who (its slot, never its name), the bar, its value and
// maximum, the bar the party needs, and the value per cent.
func (p *playRun) barRow(m PartyMember, bar string, need, value, max int) map[string]any {
	row := map[string]any{"who": p.slot(m.Name), "bar": bar, "value": value, "max": max, "need": need}
	if max > 0 {
		row["pct"] = value * 100 / max
	}
	return row
}

// gatePct is one gate reading in per cent: a bot's mana (mana) or health. A bot with no name, one the roster does not
// hold, a dead one or one without such a bar answers -1.
func (p *playRun) gatePct(name string, mana bool) int {
	m, ok := p.member(name)
	if name == "" || !ok || m.Dead || m.Ghost {
		return -1
	}
	if mana {
		if m.PowerType != 0 || m.MaxPower <= 0 {
			return -1
		}
		return m.Power * 100 / m.MaxPower
	}
	if m.MaxHP <= 0 {
		return -1
	}
	return m.HP * 100 / m.MaxHP
}

// gateRolePct is gatePct of the i-th configured role: -1 when the configuration names none.
func (p *playRun) gateRolePct(i int, mana bool) int {
	if i >= len(p.cfg.Bots) {
		return -1
	}
	return p.gatePct(p.cfg.Bots[i], mana)
}

// withGateBars adds the gate's own two readings to one of its events: the tank's health and the healer's mana in per
// cent (-1 unknown), the numbers the gate decided on.
func (p *playRun) withGateBars(d map[string]any) map[string]any {
	d["tank_hp"] = p.gateRolePct(0, false)
	d["healer_mana"] = p.gateRolePct(1, true)
	return d
}

// boss is the leg's boss: the run walks to it (the plan's approach points first), waits for a patrolling boss that the
// plan says waits, and pulls it. A boss with a Patrol that the wait does not show is swept: the patrol path walked
// point by point, forward and back to its first point, with the boss's unit checked at every point; seen, it is pulled
// there. Still unseen after the sweep, the leg's boss is `boss_missed` and the run goes on (the clear stays false). A
// boss without a Patrol is unchanged: the view never showing it stops the run (bosses-alive).
func (p *playRun) boss(ctx context.Context) string {
	// A player-led raid stops at the boss (SPEC #108 R4b): boss behaviour belongs to the server module's raid watch,
	// never to the player's group. Onyxia's tunnel leg has no boss, so a run whose last leg is the tunnel ends at DONE.
	if p.cfg.Raid != nil {
		p.rec.Event(p.now(), "raid_boss_reached", map[string]any{"leg": p.legName()})
		p.stop("raid-boss-reached")
		return ""
	}
	leg := p.leg()
	if leg == nil || leg.Boss == nil {
		return StateLegWalk
	}
	b := leg.Boss
	p.refreshSelf()
	if p.bossDone(b.Entry) {
		return StateLegWalk
	}
	sweep := p.bossSweepOn && p.bossSweepLeg == leg.Index
	if !sweep {
		for _, wp := range append(append([]Vec3(nil), b.Approach...), b.Pos) {
			// The boss's own points are not a route goal: the walk goes to them exactly, as a unit's position does.
			p.walkToStrict(ctx, wp, false, false)
			if p.stopReason != "" || p.stall != "" {
				// #256: a death on the way to the boss is the regroup's; the boss walk resumes at the same point after it.
				return ""
			}
			if p.pack >= 0 || !p.stranger.IsZero() {
				return StatePull // a pack, or a hostile the plan does not know, in the way to the boss is fought first
			}
		}
		// A plan that says the boss waits 0 s means "it is there": the spawn's update can still trail the walk, so the
		// look is given a pull's window rather than a single check. A roaming boss's own round is the window when its
		// wait is unset: its point is empty for most of the beat.
		wait := time.Duration(b.WaitS) * time.Second
		switch {
		case wait > 0:
		case b.Patrol != nil:
			wait = time.Duration(b.Patrol.PeriodS+30) * time.Second
		default:
			wait = p.lim.Pull
		}
		p.bossWaitFrom = p.now()
		deadline := p.now().Add(wait)
		for {
			if u, ok := p.bossUnit(b.Entry); ok {
				return p.bossPull(u)
			}
			if !p.now().Before(deadline) {
				break
			}
			if p.timeUp() {
				p.stop("time")
				return ""
			}
			if !p.sleep(ctx, p.lim.Poll) {
				return ""
			}
		}
		if b.Patrol == nil {
			p.stop("bosses-alive")
			return ""
		}
		p.bossSweepOn, p.bossSweepLeg, p.bossSweepAt = true, leg.Index, 0
	}
	points := bossSweepPoints(b.Patrol.Path)
	for p.bossSweepAt < len(points) {
		// The patrol path is the boss's own: walked exactly, like the boss's position.
		p.walkToStrict(ctx, points[p.bossSweepAt], false, false)
		if p.stopReason != "" || p.stall != "" {
			return ""
		}
		if p.pack >= 0 || !p.stranger.IsZero() {
			return StatePull // the pack comes first; the sweep resumes at the same point after it
		}
		if u, ok := p.bossUnit(b.Entry); ok {
			return p.bossPull(u)
		}
		// The wait between two points: the boss may walk into view while the run stands on this one.
		if !p.sleep(ctx, p.lim.Poll) {
			return ""
		}
		if u, ok := p.bossUnit(b.Entry); ok {
			return p.bossPull(u)
		}
		p.bossSweepAt++
	}
	p.rec.Event(p.now(), "boss_missed", map[string]any{
		"leg": p.legName(), "entry": b.Entry, "waited_s": p.now().Sub(p.bossWaitFrom).Seconds(), "swept_points": len(points),
	})
	p.bosses[bossKey(b.Entry)] = false
	p.bossMissed[b.Entry] = true
	p.bossSweepOn = false
	return StateLegWalk
}

// bossPull starts the boss fight on the unit the view shows: the encounter starts the fight opens are this boss's
// (drainEncounters), and the run pulls it.
func (p *playRun) bossPull(u Unit) string {
	p.bossRun = true
	p.bossGUID = u.GUID
	p.bossSince = p.now()
	clear(p.bossEnc)
	// The sweep that found him is spent: a boss whose fight resets starts its wait again, and the next pull is a wait
	// at his point as any other, never a resume of the sweep that met him.
	p.bossSweepOn = false
	return StatePull
}

// bossSweepPoints is a patrol path as the sweep walks it: forward to its last point, then back to its first (the
// shared last point is walked once).
func bossSweepPoints(path []Vec3) []Vec3 {
	if len(path) < 2 {
		return append([]Vec3(nil), path...)
	}
	out := make([]Vec3, 0, 2*len(path)-1)
	out = append(out, path...)
	for i := len(path) - 2; i >= 0; i-- {
		out = append(out, path[i])
	}
	return out
}

// --- the fight's small helpers ---

// liveMembers is the pack's living units in view: MatchPacks' claim, plus the group's live patrol members within
// PlayPullYd of the agent on the patrol's path (patrolMember: no unit another pack claims). A patrol walks out of the
// pack's claim (and its spawn leaves the pack's radius), so a group met only by its patrol would otherwise be marked
// pulled without a fight, and a unit of the patrol's entry off its path, or claimed by another pack, is not the
// patrol (an add of the boss's own fight, another pack's Druid on a long loop's path).
func (p *playRun) liveMembers(g Group) []Unit {
	units := p.ports.World.Units()
	claim := p.claim(units)
	var out []Unit
	seen := map[wire.GUID]bool{}
	add := func(u Unit) {
		if u.Dead || u.Friendly || seen[u.GUID] {
			return
		}
		seen[u.GUID] = true
		out = append(out, u)
	}
	for _, ui := range claim.Members(g.ID) {
		add(units[ui])
	}
	if g.Patrol != nil {
		for ui, u := range units {
			if !patrolMember(g, ui, units, claim) {
				continue
			}
			if dist3(u.Pos, p.self) <= PlayPullYd {
				add(u)
			}
		}
	}
	return out
}

// claim matches the view's units to the route's groups.
func (p *playRun) claim(units []Unit) packClaim {
	groups := p.route.AllGroups()
	return MatchPacks(units, groups, len(groups))
}

// nearestOrder is the pack's units nearest the agent first.
func (p *playRun) nearestOrder(members []Unit) []Unit {
	near := append([]Unit(nil), members...)
	self := p.self
	slices.SortStableFunc(near, func(a, b Unit) int {
		da, db := dist3(a.Pos, self), dist3(b.Pos, self)
		switch {
		case da < db:
			return -1
		case da > db:
			return 1
		}
		return 0
	})
	return near
}

// killOrder is the pull's kill order over its live members: the plan's KillFirst entries first, each with its nearest
// unit, then the rest nearest the agent first.
func (p *playRun) killOrder(members []Unit) []Unit {
	near := p.nearestOrder(members)
	var order []Unit
	for _, e := range p.route.KillFirst {
		if i := slices.IndexFunc(near, func(u Unit) bool { return u.Entry == e }); i >= 0 {
			first := near[i]
			if !slices.ContainsFunc(order, func(o Unit) bool { return o.GUID == first.GUID }) {
				order = append(order, first)
			}
		}
	}
	for _, u := range near {
		if !slices.ContainsFunc(order, func(o Unit) bool { return o.GUID == u.GUID }) {
			order = append(order, u)
		}
	}
	return order
}

// skullAndCross is the pull's marks: the skull on the first live unit of the plan's kill order that is in the pack,
// else on the unit nearest the agent; the cross on the nearest other unit. A pack of one unit has no cross. The
// fight's Moon (a pull's retry recomputes these marks after the party moved or a member left) is never the skull or the
// cross while another unit of the pull can take the mark, and a sight pick that names it is dropped: a crowd-control
// target is not turned into the party's kill target by a retry. A Moon that is no longer a live member is cleared.
// When the server's own sight picked a skull for this pull (skullPick) and it still lives, the skull is that one; a
// pick that died is forgotten and the marks fall back to the plan's order.
func (p *playRun) skullAndCross(members []Unit) (Unit, Unit) {
	near := p.nearestOrder(members)
	cand := near
	if !p.moon.IsZero() {
		cand = make([]Unit, 0, len(near))
		for _, u := range near {
			if u.GUID != p.moon {
				cand = append(cand, u)
			}
		}
		if len(cand) == 0 {
			cand = near // the Moon is the pull's last unit: it is the one to kill
		}
	}
	skull := cand[0]
	if !p.skullPick.IsZero() {
		if i := slices.IndexFunc(cand, func(u Unit) bool { return u.GUID == p.skullPick }); i >= 0 {
			skull = cand[i]
		} else {
			p.skullPick = wire.GUID{}
		}
	} else {
		for _, e := range p.route.KillFirst {
			if i := slices.IndexFunc(cand, func(u Unit) bool { return u.Entry == e }); i >= 0 {
				skull = cand[i]
				break
			}
		}
	}
	var cross Unit
	for _, u := range cand {
		if u.GUID != skull.GUID {
			cross = u
			break
		}
	}
	switch {
	case p.moon == skull.GUID || p.moon == cross.GUID:
		// Its icon is being overwritten by the skull or the cross: the pull has no Moon left.
		p.moon = wire.GUID{}
	case !slices.ContainsFunc(near, func(u Unit) bool { return u.GUID == p.moon }):
		// The Moon left the pull: its icon comes off the unit the party is not fighting.
		p.clearMoon()
	}
	return skull, cross
}

// nextSkull is the fight's next target once the skull is down. A boss fight orders the pull the boss's tactics and
// First give (bossNext). Every other fight orders the live units of the pull, minus the skull in hand, with the
// plan's kill order (KillFirst first, then nearest the agent); the Moon unit is skipped while another unit lives, and
// the cross is the next unit that is not the Moon.
func (p *playRun) nextSkull(units []Unit) (Unit, Unit) {
	if p.bossRun {
		if leg := p.leg(); leg != nil && leg.Boss != nil {
			return p.bossNext(units)
		}
	}
	live := make([]Unit, 0, len(p.pullSet))
	for _, u := range units {
		if u.Dead || u.Friendly || !slices.Contains(p.pullSet, u.GUID) || u.GUID == p.skull {
			continue
		}
		live = append(live, u)
	}
	return p.skullAndCrossFrom(p.moonLast(p.killOrder(live)))
}

// bossNext is the boss fight's order over the current view: the live units of the pull in hand, the leg's boss, and a
// tactics kill_first add that is fighting the party (a summon that arrived after the pull). It returns the order's
// first unit as the skull and the next as the cross (bossOrder).
func (p *playRun) bossNext(units []Unit) (Unit, Unit) {
	leg := p.leg()
	if leg == nil || leg.Boss == nil {
		return Unit{}, Unit{}
	}
	var pool []Unit
	for _, u := range units {
		if u.Dead || u.Friendly {
			continue
		}
		summoned := leg.Boss.Tactics != nil && slices.Contains(leg.Boss.Tactics.KillFirst, u.Entry) && p.partyMember(u.Target)
		if slices.Contains(p.pullSet, u.GUID) || u.Entry == leg.Boss.Entry || summoned {
			pool = append(pool, u)
		}
	}
	return p.bossOrder(leg.Boss, pool)
}

// bossRank is a unit's place in the boss fight's order (bossOrder): the leg's First entries in the plan's order, then
// the boss's tactics kill_first entries in theirs, then the boss itself, then the rest of the pull. A lower tier or
// index ranks first, and every unit of one entry shares a rank, so the nearest of several live units of one entry
// never outranks the one in hand.
func bossRank(b *Boss, u Unit) (tier, index int) {
	for i, e := range b.First {
		if u.Entry == e {
			return 0, i
		}
	}
	if b.Tactics != nil {
		for i, e := range b.Tactics.KillFirst {
			if u.Entry == e {
				return 1, i
			}
		}
	}
	if u.Entry == b.Entry {
		return 2, 0
	}
	return 3, 0
}

// bossTakeover says whether the boss fight's order puts next strictly before the skull in hand: a unit of a First or
// kill_first entry listed ahead of the skull's, or a kill_first add before the boss. A tie (another live unit of the
// skull's own entry) is no takeover, so the skull stays on the unit it was pulled with until that unit dies.
func (p *playRun) bossTakeover(next Unit, units []Unit) bool {
	leg := p.leg()
	if leg == nil || leg.Boss == nil {
		return false
	}
	cur, ok := unitByGUID(units, p.skull)
	if !ok {
		return false
	}
	nt, ni := bossRank(leg.Boss, next)
	ct, ci := bossRank(leg.Boss, cur)
	return nt < ct || (nt == ct && ni < ci)
}

// setSkull moves the fight's marks and orders to a new skull with the cross beside it: both icons, the tank (a pack
// member that never came at the party is the one still up, and no TankBreak order will come for a skull nothing
// targets), every damage dealer, and the leader's own swing when it is swinging. It reports false when a mark or an
// order failed and the fight must end.
func (p *playRun) setSkull(ctx context.Context, next, cross Unit, swinging bool) bool {
	p.skull = next.GUID
	if !p.mark(ctx, next.GUID, party.MarkSkull) || !p.mark(ctx, cross.GUID, party.MarkCross) {
		return false
	}
	if !p.order(ctx, p.cfg.Bots[0], p.skull) || !p.orderDamage(ctx, p.skull) {
		return false
	}
	if swinging {
		if err := p.ports.Player.Attack(p.skull); err != nil {
			p.stop("attack")
			return false
		}
	}
	return true
}

// skullGone says whether the fight's skull is down or left the view.
func (p *playRun) skullGone(units []Unit) bool {
	u, ok := unitByGUID(units, p.skull)
	return !ok || u.Dead
}

// noteRaidBoss records a leg's boss among the fight's units: one that targets a party member, or one this fight
// killed. A raid run stops when the fight ends (endFight), so a boss that aggroed by itself never leaves the party
// fighting alone past it.
func (p *playRun) noteRaidBoss(units []Unit) {
	if p.cfg.Raid == nil || p.raidBossFought {
		return
	}
	for _, leg := range p.route.Legs {
		if leg.Boss == nil {
			continue
		}
		for _, u := range units {
			if u.Entry != leg.Boss.Entry {
				continue
			}
			// A corpse counts only when the fight itself pulled it (the joined fight's set, or the boss's own pull):
			// a boss that was dead before this fight is ground the run already passed.
			if u.Dead {
				if slices.Contains(p.pullSet, u.GUID) {
					p.raidBossFought = true
					return
				}
				continue
			}
			if p.partyMember(u.Target) {
				p.raidBossFought = true
				return
			}
		}
	}
}

// noteBossSummons adds a boss's tactics kill_first add that joined the fight after the pull (a summon, not one of the
// pull's own units) to the fight's set while it is on the party: once part of the fight it keeps the fight open when it
// clears its target, and the boss order keeps it until it dies or the pull's idle window drops it as a leftover. A
// kill_first add that never turns on the party is never the fight's and stays out, so a spawned unit that waits does
// not hold the run.
func (p *playRun) noteBossSummons(units []Unit) {
	if !p.bossRun {
		return
	}
	leg := p.leg()
	if leg == nil || leg.Boss == nil || leg.Boss.Tactics == nil {
		return
	}
	for _, u := range units {
		if u.Dead || u.Friendly || !p.partyMember(u.Target) || slices.Contains(p.pullSet, u.GUID) {
			continue
		}
		if slices.Contains(leg.Boss.Tactics.KillFirst, u.Entry) {
			p.pullSet = append(p.pullSet, u.GUID)
		}
	}
}

// adoptOutsideAdds puts every live unit that is on a party member into the walk-back fight's set. The walk's fight
// starts from the one unit the leader met, so the units that join it (the rest of the camp, a neighbour pulled by the
// noise) are not in nextSkull's set and the leader would stand idle once the first one is down. A unit the current
// boss's tactics protect (never_target) is left out, as engaged leaves it out. Only the walk's fights use it: the
// instance's pull counts a unit it did not bring as an add and keeps its own order.
func (p *playRun) adoptOutsideAdds(units []Unit) {
	for _, u := range units {
		if u.Dead || u.Friendly || !p.partyMember(u.Target) || p.neverTarget(u.Entry) ||
			slices.Contains(p.pullSet, u.GUID) {
			continue
		}
		p.pullSet = append(p.pullSet, u.GUID)
	}
}

// engaged counts the fight's living units that target a party member, and how many of them the pull did not bring (the
// adds). A unit the current boss's tactics protect (never_target) is not counted: the leader never marks or orders it,
// so once the boss and the order's other units are down it cannot hold the fight open to its cap.
func (p *playRun) engaged(units []Unit) (int, int) {
	live, extra := 0, 0
	for _, u := range units {
		if u.Dead || u.Friendly || !p.partyMember(u.Target) || p.neverTarget(u.Entry) {
			continue
		}
		live++
		if !slices.Contains(p.pullSet, u.GUID) {
			extra++
		}
	}
	return live, extra
}

// leftAlone says the unit's entry is one the current leg boss's tactics protect (never_target): the leader never marks
// it, orders an attack on it, or joins a fight on it. It is how a protected add that outlived the boss is left behind
// instead of becoming the next pull.
func (p *playRun) leftAlone(entry uint32) bool {
	leg := p.leg()
	return leg != nil && leg.Boss != nil && leg.Boss.Tactics != nil &&
		slices.Contains(leg.Boss.Tactics.NeverTarget, entry)
}

// neverTarget is leftAlone inside the boss fight's own count: there the protected unit's being alive and engaged does
// not keep the fight open once the boss and the order's other units are down.
func (p *playRun) neverTarget(entry uint32) bool { return p.bossRun && p.leftAlone(entry) }

// aggro says whether the pulled pack has turned on the party.
func (p *playRun) aggro() bool {
	for _, u := range p.ports.World.Units() {
		if u.Dead || u.Friendly || !slices.Contains(p.pullSet, u.GUID) {
			continue
		}
		if p.partyMember(u.Target) {
			return true
		}
	}
	return false
}

// partyMember says whether a guid is this character's or one of the party's.
func (p *playRun) partyMember(g wire.GUID) bool {
	if g.IsZero() {
		return false
	}
	for _, m := range p.roster() {
		if m.GUID == g {
			return true
		}
	}
	return false
}

// tankGUID is the tank's guid.
func (p *playRun) tankGUID() wire.GUID {
	if m, ok := p.member(p.cfg.Bots[0]); ok {
		return m.GUID
	}
	return wire.GUID{}
}

// tankPos is the tank's live position: its unit in the view the packet loop keeps (the roster lags a follow order by a
// poll or two, and the close-in judges the line from where the tank really stands), else the roster's row on the run's
// map. ok is false when neither knows it.
func (p *playRun) tankPos() (Vec3, bool) {
	if len(p.cfg.Bots) == 0 {
		return Vec3{}, false
	}
	if g := p.tankGUID(); !g.IsZero() {
		for _, u := range p.ports.World.Units() {
			if u.GUID == g && !u.Dead {
				return u.Pos, true
			}
		}
	}
	if m, ok := p.member(p.cfg.Bots[0]); ok && m.Map == p.selfMap {
		return m.Pos, true
	}
	return Vec3{}, false
}

// ready says whether the party is rested: every member's health at PlayRestHP per cent, and every mana user's pool at
// PlayRestMana (§3.8). A configured tank or healer whose row the roster lacks or cannot read is no rested party: the
// gate judges those same rows, and a rest that ended on a row the roster has not caught up with would leave the gate
// nothing to judge (the review of 2026-11-24, HIGH).
func (p *playRun) ready() bool {
	if !p.gateRowsReadable() {
		return false
	}
	for _, m := range p.roster() {
		if m.Dead || m.Ghost {
			continue // a corpse's bars say nothing about whether the party may go on
		}
		if m.MaxHP > 0 && m.HP*100 < m.MaxHP*PlayRestHP {
			return false
		}
		if m.PowerType == 0 && m.MaxPower > 0 && m.Power*100 < m.MaxPower*PlayRestMana {
			return false
		}
	}
	return true
}

// gateRowsReadable says whether each configured gate role's row is in the roster, online, and carries the bar the gate
// judges (the tank's health, the healer's mana pool). A missing row, an offline role and a bar with no maximum are
// states a rest may outlast, not a rested party: only a downed role and a healer whose power is not mana are permanent.
// A dead or ghost row is readable: whether it ends the rest is the caller's gate (gateDown).
func (p *playRun) gateRowsReadable() bool {
	for i := 0; i < 2 && i < len(p.cfg.Bots); i++ {
		name := p.cfg.Bots[i]
		if name == "" {
			continue // no role configured: the gate names that itself, and no rest can fill it
		}
		m, ok := p.member(name)
		if !ok || !m.Online {
			return false
		}
		if i == 0 && m.MaxHP <= 0 {
			return false
		}
		if i == 1 && m.PowerType == 0 && m.MaxPower <= 0 {
			return false
		}
	}
	return true
}

// bossUnit is the leg boss's living unit in view.
func (p *playRun) bossUnit(entry uint32) (Unit, bool) {
	for _, u := range p.ports.World.Units() {
		if u.Entry == entry && !u.Dead && !u.Friendly {
			return u, true
		}
	}
	return Unit{}, false
}

// drainEncounters reads the instance's encounter events: an end with success and a boss's kill credit both kill the
// leg's boss, so the clear is judged from the fight and not only from the last view (§3.9). A start names the
// encounter the boss fight opened (bossEnc, from the pull's own time on), and a kill's id is compared with those: a
// kill of another encounter (another fight of the instance, an earlier leg's) is not this leg's boss.
func (p *playRun) drainEncounters() {
	for _, ev := range p.ports.World.Encounters() {
		if ev.Kind == "start" {
			if ev.EncounterID != 0 {
				p.encStarted[ev.EncounterID] = true
				if p.bossRun && !ev.At.Before(p.bossSince) {
					p.bossEnc[ev.EncounterID] = true
				}
			}
			continue
		}
		if (ev.Kind != "end" || !ev.Success) && ev.Kind != "boss_kill" {
			continue
		}
		leg := p.leg()
		if leg == nil || leg.Boss == nil {
			continue
		}
		if p.bossKilled[leg.Boss.Entry] {
			continue
		}
		if !p.killIsThisBoss(ev) {
			p.rec.Event(p.now(), "boss_kill_other", map[string]any{"encounter": ev.EncounterID, "kind": ev.Kind})
			continue
		}
		p.bossKilled[leg.Boss.Entry] = true
		p.rec.Event(p.now(), "boss_kill", map[string]any{"entry": leg.Boss.Entry, "encounter": ev.EncounterID, "kind": ev.Kind})
	}
}

// killIsThisBoss says whether an encounter end or kill credit is the current leg's boss fight's: the id it carries is
// one this boss's pull started (bossEnc). An event with no id, or a run that saw no encounter start at all (the
// credit is its only evidence), is this boss's: there is nothing to compare it with.
func (p *playRun) killIsThisBoss(ev EncounterEvent) bool {
	if ev.EncounterID == 0 {
		return true
	}
	if len(p.bossEnc) > 0 {
		return p.bossEnc[ev.EncounterID]
	}
	return len(p.encStarted) == 0
}

// bossDone says whether a plan boss is dead: an encounter's end, a kill credit, or its unit's dead flag. A unit seen
// dead latches the kill: a corpse that despawns (or leaves the view) before the run's verdict, and a bot's death
// during the kill, cannot turn a killed boss back into a live one.
func (p *playRun) bossDone(entry uint32) bool {
	if entry == 0 {
		return false
	}
	if p.bossKilled[entry] {
		return true
	}
	if !bossDead(p.ports.World.Units(), entry) {
		return false
	}
	p.bossKilled[entry] = true
	p.rec.Event(p.now(), "boss_seen_dead", map[string]any{"entry": entry})
	return true
}

// latchDeadBosses latches every plan boss the view shows dead, not only the fight's own: a boss drawn into a pack
// fight as an add dies there, and its corpse can despawn before the run's boss state reads it. A dead boss is no
// neighbour for a later pull's assistance check (bossNear), so the kill must be read from any fight, not only the
// boss's.
func (p *playRun) latchDeadBosses(units []Unit) {
	for _, leg := range p.route.Legs {
		if leg.Boss == nil || p.bossKilled[leg.Boss.Entry] {
			continue
		}
		if bossDead(units, leg.Boss.Entry) {
			p.bossKilled[leg.Boss.Entry] = true
			p.rec.Event(p.now(), "boss_seen_dead", map[string]any{"entry": leg.Boss.Entry})
		}
	}
}

// latchBoss latches the running boss fight's kill the moment its unit is seen dead: the fight's own evidence is read
// before a wipe, a despawn or the next view can lose it.
func (p *playRun) latchBoss() {
	if !p.bossRun {
		return
	}
	leg := p.leg()
	if leg == nil || leg.Boss == nil {
		return
	}
	p.bossDone(leg.Boss.Entry)
}

// mark sets one raid target icon; a group command the server does not confirm stops the run (D-7).
func (p *playRun) mark(ctx context.Context, target wire.GUID, m party.Mark) bool {
	if target.IsZero() {
		return true
	}
	if err := p.ports.Group.Mark(target, m); err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
		} else {
			p.stop("mark")
		}
		return false
	}
	p.rec.Event(p.now(), "raid_mark", map[string]any{"mark": party.MarkName(m), "target": target.String()})
	return true
}

// order selects a unit and orders a bot onto it. The module's attack takes the requester's selection, so the selection
// goes first, always. A refused order is logged and the run goes on: the fight's own evidence says whether it worked.
func (p *playRun) order(ctx context.Context, bot string, target wire.GUID) bool {
	if target.IsZero() {
		return true
	}
	p.orderCode = ""
	if err := p.ports.Player.Select(target); err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
		} else {
			p.stop("select")
		}
		return false
	}
	rep, err := p.attack(ctx, bot)
	if err == nil {
		return true
	}
	if errors.Is(err, botcmd.ErrRefused) {
		p.orderCode = rep.Code
		p.rec.Event(p.now(), "order_refused", map[string]any{"bot": p.slot(bot), "code": rep.Code})
		return true
	}
	return !p.fatal(err)
}

// attack sends `.bot attack` and asks the module.
func (p *playRun) attack(ctx context.Context, bot string) (botcmd.Reply, error) {
	if err := p.sendBot(botcmd.VerbAttack, bot); err != nil {
		return botcmd.Reply{}, err
	}
	return p.ports.Owner.Attack(ctx, bot)
}

// bossKey is a boss' key in the run's record.
func bossKey(entry uint32) string { return strconv.FormatUint(uint64(entry), 10) }

// pullAlive says whether a unit of the pull is still alive in the view: a unit that stopped targeting the party (an
// evade, a reset) is not a dead one, so it keeps the fight open and the skull moves to it. A unit the current boss's
// tactics protect (never_target) does not: it is no target of the leader's, so the fight ends once the boss and every
// unit the order names are down.
func (p *playRun) pullAlive(units []Unit) bool {
	for _, u := range units {
		if !u.Dead && !u.Friendly && !p.neverTarget(u.Entry) && slices.Contains(p.pullSet, u.GUID) {
			return true
		}
	}
	return false
}

// dropIdle drops the pull's living units that are not on the party from the fight's set, and remembers them: they keep
// the fight open (an evade, a member that never aggroed), and after the quiet window they are the fight's leftovers,
// not its mobs. The unit stays alive and unconfirmed, so its pack is not counted fought and the run pulls it again.
func (p *playRun) dropIdle(units []Unit) {
	keep := p.pullSet[:0]
	for _, g := range p.pullSet {
		u, ok := unitByGUID(units, g)
		if !ok || u.Dead || u.Friendly || p.partyMember(u.Target) {
			keep = append(keep, g)
			continue
		}
		p.pullGone = append(p.pullGone, g)
		p.rec.Event(p.now(), "pull_drop", map[string]any{"guid": g.String(), "entry": u.Entry})
	}
	p.pullSet = keep
}

// pullCleared says whether every unit of the pull is confirmed dead: seen dead in a snapshot since this pull's order
// (seen), or, for the leg's boss, latched dead by the kill evidence the run already reads. A pull whose set was killed
// before it turned on the party was answered by that, and a retry would order a corpse. A unit missing from the view
// that was never seen dead is UNKNOWN, not dead: a delayed or incomplete snapshot, a range transition or a unit that
// vanishes for a moment does not clear a pull, and the pull goes on toward it.
func (p *playRun) pullCleared(units []Unit, seen map[wire.GUID]bool) bool {
	for _, g := range p.pullSet {
		if seen[g] {
			continue
		}
		if u, ok := unitByGUID(units, g); ok {
			if !u.Dead {
				return false
			}
			continue
		}
		if !p.bossLatched(g) {
			return false
		}
	}
	return true
}

// bossLatched says whether the guid is the boss this pull sees and the run's kill evidence has latched it dead (an
// encounter's end, a kill credit, its corpse seen): the one absence a boss pull may be cleared by.
func (p *playRun) bossLatched(g wire.GUID) bool {
	if !p.bossRun || g.IsZero() || g != p.bossGUID {
		return false
	}
	leg := p.leg()
	if leg == nil || leg.Boss == nil {
		return false
	}
	return p.bossDone(leg.Boss.Entry)
}

// pullDown says whether every unit of the pull is confirmed dead in the view. A unit that left the view is not
// confirmed: its pack is not marked fought, so the run pulls it again when it shows. A unit the fight dropped as out
// of combat is not confirmed either: it is still alive.
func (p *playRun) pullDown(units []Unit) bool {
	for _, g := range p.pullSet {
		u, ok := unitByGUID(units, g)
		if !ok || !u.Dead {
			return false
		}
	}
	for _, g := range p.pullGone {
		if u, ok := unitByGUID(units, g); !ok || !u.Dead {
			return false
		}
	}
	return true
}
