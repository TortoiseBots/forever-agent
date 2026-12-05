package driver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/botcmd"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

// The player run's deaths, wipes and loot (round P3, §3.7, §3.10): a character that dies waits for a party member's
// resurrect offer and only then releases; a wipe is every member dead or ghost, and its recovery is the ghost walk, the
// two whispers per dead bot and the regroup; a fight is followed by the corpses the character may loot. The numbers are
// the spec's, the lines are the contract's, and the wipe budget is D-14's.

// StateLoot is the state after a fight: the corpses the agent may loot, within 30 yd and 10 s.
const StateLoot = "LOOT"

const (
	// PlayLootYd is how near a corpse the character walks before it loots it (§3.7, 30 yd) and the whole loot of one
	// fight may take (10 s).
	PlayLootYd = 30.0
	// PlayRecoverYd is how near the agent a recovered party must stand (§3.10, 40 yd).
	PlayRecoverYd = 40.0
	// recoverLogEvery is how often the recovery's wait says what it is still waiting on: a silent ten minutes is not a
	// diagnosis, and the wait may run to its ten-minute deadline.
	recoverLogEvery = 30 * time.Second
	// recoverRefreshEvery spaces the member stats requests of the wait: the roster is only as fresh as the server's
	// last push, and a bot raised and summoned after a wipe may get none (Run B, 2026-11-24).
	recoverRefreshEvery = 3 * time.Second
	// recoverDumpAfter is when the wait writes every member's roster row and unit-view reading once: the Run B stall
	// left no roster in the log, so its cause stays a guess; the next stall shows both sources.
	recoverDumpAfter = 60 * time.Second
)

// playMaxWipes is the wipe budget's reading of the config (D-14): 0 is the milestone's 2, a negative value is no
// budget at all, and anything else is taken as given.
func playMaxWipes(n int) int {
	switch {
	case n < 0:
		return -1
	case n == 0:
		return 2
	}
	return n
}

// deadWait is the character's own death: it waits for a resurrect offer, answers a party member's and declines anyone
// else's, and releases when the wait is up. With the party's healer alive the hold lasts past the party's fight: the
// Rez clock starts once no roster member is in combat, and RezHold caps the whole wait from the death. A released
// ghost walks back through the portal, where the core raises it because its corpse is in the instance, and the run
// goes on (§3.10).
func (p *playRun) deadWait(ctx context.Context) string {
	p.rec.Event(p.now(), "dead_wait", map[string]any{"from": p.deadFrom})
	released := false
	deadAt := p.now()
	clockFrom := deadAt.Add(p.lim.Rez) // no healer to wait for: today's plain clock
	holdAt := deadAt.Add(p.lim.RezHold)
	holding := p.healerCanRez()
	var rezAt time.Time // the Rez clock with a healer: set once the party is out of combat
	for {
		p.latchWipe()
		if p.ports.Player.Phase() == PhaseAlive {
			p.rec.Event(p.now(), "alive", nil)
			return p.afterDeath()
		}
		if done, ok := p.answerRez(); !ok {
			return ""
		} else if done {
			continue
		}
		if !released {
			now := p.now()
			due := !now.Before(clockFrom)
			if holding {
				if rezAt.IsZero() && !p.aggro() {
					rezAt = now.Add(p.lim.Rez)
				}
				due = (!rezAt.IsZero() && !now.Before(rezAt)) || !now.Before(holdAt)
			}
			if due {
				if err := p.ports.Player.Release(); err != nil {
					p.playerErr(err, "release")
					return ""
				}
				released = true
				p.rec.Event(p.now(), "release", nil)
				if !p.ghostRun(ctx, time.Time{}) {
					return ""
				}
				p.latchWipe()
				continue
			}
		}
		if p.timeUp() {
			p.stop("time")
			return ""
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return ""
		}
	}
}

// answerRez answers the resurrect offer that is up, the way a dead character does: a party member's is accepted and
// anyone else's declined, and the pass ends there so the phase is read again. It reports whether an offer was answered
// (done) and whether the run may go on (ok: a refused answer is the link's or the state's). The corpse run asks it on
// every pass too, so an offer that arrives while it waits a pack out is not left unanswered (#358 round 7).
func (p *playRun) answerRez() (done, ok bool) {
	offer, has := p.ports.Player.RezOffer()
	if !has {
		return false, true
	}
	if _, mine := p.member(offer.By); mine {
		if err := p.ports.Player.AcceptRez(); err != nil {
			p.playerErr(err, "rez")
			return true, false
		}
		p.rec.Event(p.now(), "rez", map[string]any{"by": offer.By})
		return true, true
	}
	// Only a party member's offer is answered: a stranger's is refused so the healer's may come.
	if err := p.ports.Player.DeclineRez(); err != nil {
		p.playerErr(err, "rez")
		return true, false
	}
	p.rec.Event(p.now(), "rez_declined", map[string]any{"by": offer.By})
	return true, true
}

// healerCanRez says whether a healer stands alive and no ghost: the member a dead character and a regroup wait for. A
// five-bot party's healer is its second bot; a raid's is any of its healers.
func (p *playRun) healerCanRez() bool {
	for _, name := range p.healerNames() {
		if m, ok := p.member(name); ok && m.Online && !m.Dead && !m.Ghost {
			return true
		}
	}
	return false
}

// afterDeath is where the run goes once the character is up: back into the fight it died in while that fight is still
// on, else to the corpses of the fight it was in (the loot pass that follows it).
func (p *playRun) afterDeath() string {
	from := p.deadFrom
	p.deadFrom = ""
	if from == StateFight && p.aggro() {
		return StateFight
	}
	if len(p.downBots()) > 0 {
		return StateWipe // a bot's corpse is still down: the party is regrouped before the walk goes on
	}
	return StateLoot
}

// ghostRun is the released character's way back. A release is answered one of two ways: a ghost at the graveyard, or —
// on a core that revives a released character at an instance's entrance graveyard (ForeverCore, #358 round 8) — the
// character alive where the release put it. A ghost walks to the plan's portal and takes the entrance; the core raises
// a ghost that arrives on the map its corpse lies on (MovementHandler.cpp:381-388), but that raise is a side effect of
// the worldport and not an answer the client can wait on: the live Zul'Gurub full wipe (#358 round 6) sent ghost_enter
// and then never saw the leader alive. So an arrival that leaves the character a ghost is finished the way a player
// finishes it: the ghost runs to its corpse and reclaims it (CMSG_RECLAIM_CORPSE), and only then does the run read the
// leader as alive inside. A living character is no ghost: it walks back to the portal alive and re-enters (graveyardRun),
// and the run reads it alive inside as before. until is the run's own deadline for the recovery (zero when the caller
// has none): no step of the corpse run starts past it.
func (p *playRun) ghostRun(ctx context.Context, until time.Time) bool {
	portal := p.route.Portal
	if portal == nil {
		p.stop("recover")
		return false
	}
	p.refreshSelf()
	// The release itself says which way back it gave: the port answers once the release is done, and a core that
	// revives at the graveyard has the character alive outside the instance by then. That is its own phase, never a
	// ghost's walk.
	if p.ports.Player.Phase() == PhaseAlive && p.selfMap != p.route.Map {
		return p.graveyardRun(ctx, until)
	}
	if p.selfMap == portal.Map && dist3(p.self, portal.Pos) > PlayArriveYd {
		if !p.ghostWalk(ctx, portal.Pos) {
			return false
		}
	}
	if p.selfMap != p.route.Map {
		if err := p.ports.World.EnterAreaTrigger(int32(p.route.Trigger)); err != nil {
			p.playerErr(err, "recover")
			return false
		}
		p.rec.Event(p.now(), "ghost_enter", map[string]any{"map": p.route.Map})
		if !p.waitMap(ctx, p.route.Map, p.lim.Enter) {
			if p.stopReason == "" {
				p.rec.Event(p.now(), "ghost_enter_failed", map[string]any{"map": p.selfMap, "want": p.route.Map})
				p.stop("recover")
			}
			return false
		}
	}
	if p.ports.Player.Phase() != PhaseAlive {
		if !p.waitAlive(ctx, ghostRaiseGrace) && !p.corpseRun(ctx, until) {
			return false
		}
	}
	p.rec.Event(p.now(), "alive_inside", map[string]any{"map": p.selfMap})
	p.rec.Event(p.now(), "revived", nil)
	return true
}

// graveyardRun is the way back for a release this core answers by reviving the character alive at the instance's
// entrance graveyard (ForeverCore, #358 round 8): the character is no ghost, so it walks the plan's portal alive on the
// shortest route (graveyardWalk) and takes the entrance, and the run reads it alive inside as any raise. The bots are
// the caller's next step, as they are for a leader that never died. Every phase is in the trace (graveyard_revive,
// graveyard_walk, graveyard_enter, alive_inside), and the whole way back is bounded by until (zero: none) and this
// step's own five minutes.
func (p *playRun) graveyardRun(ctx context.Context, until time.Time) bool {
	portal := p.route.Portal
	deadline := p.now().Add(ghostReclaimWait)
	if !until.IsZero() && until.Before(deadline) {
		deadline = until
	}
	p.rec.Event(p.now(), "graveyard_revive", map[string]any{"map": p.selfMap, "pos": p.self})
	if p.selfMap != portal.Map {
		// A release that revived the character on a map that is not the portal's own cannot be walked back: no route
		// crosses a map.
		p.rec.Event(p.now(), "graveyard_off_map", map[string]any{"map": p.selfMap, "want": portal.Map})
		p.stop("recover")
		return false
	}
	if !p.graveyardWalk(ctx, portal.Pos, deadline) {
		if p.stopReason == "" {
			p.stop("recover")
		}
		return false
	}
	if err := p.ports.World.EnterAreaTrigger(int32(p.route.Trigger)); err != nil {
		p.playerErr(err, "recover")
		return false
	}
	p.rec.Event(p.now(), "graveyard_enter", map[string]any{"map": p.route.Map})
	if !p.waitMap(ctx, p.route.Map, p.lim.Enter) {
		if p.stopReason == "" {
			p.rec.Event(p.now(), "graveyard_enter_failed", map[string]any{"map": p.selfMap, "want": p.route.Map})
			p.stop("recover")
		}
		return false
	}
	p.rec.Event(p.now(), "alive_inside", map[string]any{"map": p.selfMap})
	p.rec.Event(p.now(), "revived", nil)
	return true
}

// graveyardWalk walks the revived leader from the graveyard to the plan's portal alive: the navmesh route cut into
// segments, read again from the leader's own ground after every try, and one step aside (graveyardDetour) when the
// shortest route runs into a live pack. It never fights and never stops for one: a leader attacked on the way keeps
// moving to the portal, and only a leader that dies there ends the walk, named `graveyard:leader-died`. Every step is
// inside until (zero: none) and the run's own budget; a route the navmesh cannot plan, or one that gains no ground, is
// `graveyard:path`. The open world is not the plan's ground, so the plan's avoid boxes are not read here.
func (p *playRun) graveyardWalk(ctx context.Context, to Vec3, until time.Time) bool {
	p.refreshSelf()
	if p.ports.Player.Phase() != PhaseAlive {
		p.stop("graveyard:leader-died")
		return false
	}
	if dist3(p.self, to) <= PlayArriveYd {
		return true
	}
	p.rec.Event(p.now(), "graveyard_walk", map[string]any{"from": p.self, "to": to, "left_yd": dist3(p.self, to)})
	for try := 1; ; try++ {
		from, left := p.self, dist3(p.self, to)
		if left <= PlayArriveYd {
			return true
		}
		if p.timeUp() {
			p.stop("time")
			return false
		}
		if !p.now().Before(until) {
			return false
		}
		route, err := p.ports.Walker.Path(from, to)
		if err != nil {
			p.playerErr(err, "recover")
			return false
		}
		if route.Kind == navmesh.RouteNone || len(route.Points) < 2 {
			p.rec.Event(p.now(), "graveyard_path_failed", map[string]any{
				"from": from, "to": to, "left_yd": left, "kind": string(route.Kind),
			})
			p.stop("graveyard:path")
			return false
		}
		points := route.Points
		if units := p.ports.World.Units(); !p.reviveRouteClear(points, from, units) {
			if detour, ok := p.graveyardDetour(points, from, units); ok {
				points = detour
				p.rec.Event(p.now(), "graveyard_detour", map[string]any{"from": from, "at": detour[len(detour)-1]})
			}
		}
		if !p.walkAliveSegments(ctx, points, until) {
			p.refreshSelf()
			if p.stopReason != "" {
				return false
			}
			if p.ports.Player.Phase() != PhaseAlive {
				p.rec.Event(p.now(), "graveyard_died", map[string]any{"map": p.selfMap, "pos": p.self})
				p.stop("graveyard:leader-died")
			}
			return false
		}
		p.refreshSelf()
		if p.ports.Player.Phase() != PhaseAlive {
			p.rec.Event(p.now(), "graveyard_died", map[string]any{"map": p.selfMap, "pos": p.self})
			p.stop("graveyard:leader-died")
			return false
		}
		if p.selfMap == p.route.Map || dist3(p.self, to) <= PlayArriveYd {
			return true
		}
		if dist3(from, p.self) < graveyardStepYd || try >= graveyardTries {
			p.rec.Event(p.now(), "graveyard_path_failed", map[string]any{
				"from": p.self, "to": to, "left_yd": dist3(p.self, to), "kind": "no-gain",
			})
			p.stop("graveyard:path")
			return false
		}
	}
}

// walkAliveSegments walks one planned route alive, a segment at a time, each segment's own window the time left to
// until, and reads the phase after every segment: a leader that died on the way ends the walk at once. It reports
// whether the whole route was walked (false at the deadline, a lost link, a stopped run or a death).
func (p *playRun) walkAliveSegments(ctx context.Context, points []Vec3, until time.Time) bool {
	for _, seg := range SplitRoute(points, PlaySegmentYd) {
		if p.timeUp() {
			p.stop("time")
			return false
		}
		if !p.now().Before(until) {
			return false
		}
		opCtx, cancel := context.WithTimeout(ctx, until.Sub(p.now()))
		err := p.ports.Walker.Walk(opCtx, seg)
		expired := opCtx.Err() != nil
		cancel()
		if err != nil {
			switch {
			case errors.Is(err, ErrLinkLost):
				p.linkLost()
			case expired || errors.Is(err, context.DeadlineExceeded):
				p.stop("recover")
			default:
				p.playerErr(err, "recover")
			}
			return false
		}
		p.refreshSelf()
		if p.selfMap == p.route.Map {
			return true // the walk crossed the entrance: nothing left to walk
		}
		if p.ports.Player.Phase() != PhaseAlive {
			return false
		}
	}
	return true
}

// graveyardDetour plans one step aside from the first live hostile the walk's route runs into: graveyardDetourYd to
// either side of the route's own direction there, the first side whose own route from the leader stays clear of every
// live hostile (reviveRouteClear). It answers the route to that point; ok is false when no hostile is that near or
// neither side is clear, and the walk then keeps to its own route — an attacked leader keeps moving (#358 round 8).
func (p *playRun) graveyardDetour(points []Vec3, from Vec3, units []Unit) ([]Vec3, bool) {
	idx, best := -1, math.Inf(1)
	var hostile Unit
	for i := 1; i < len(points); i++ {
		for _, u := range units {
			if !p.reviveHostile(u) {
				continue
			}
			if d := distToSegment3(u.Pos, points[i-1], points[i]); d < best && d < reviveRouteYd {
				idx, hostile, best = i, u, d
			}
		}
	}
	if idx < 0 {
		return nil, false
	}
	a, b := points[idx-1], points[idx]
	dx, dy := float64(b[0]-a[0]), float64(b[1]-a[1])
	n := math.Hypot(dx, dy)
	if n < 0.01 {
		return nil, false
	}
	aside := func(sign float64) Vec3 {
		return Vec3{
			hostile.Pos[0] - float32(sign*dy/n*graveyardDetourYd),
			hostile.Pos[1] + float32(sign*dx/n*graveyardDetourYd),
			hostile.Pos[2],
		}
	}
	for _, via := range []Vec3{aside(1), aside(-1)} {
		route, err := p.ports.Walker.Path(from, via)
		if err != nil || route.Kind == navmesh.RouteNone || len(route.Points) < 2 {
			continue
		}
		if !p.reviveRouteClear(route.Points, from, units) {
			continue
		}
		return route.Points, true
	}
	return nil, false
}

const (
	// ghostRaiseGrace is how long the run lets the server's own arrival resurrection land once the worldport is done:
	// the raise follows the add-to-map, so a character that is alive one poll later owes nothing to the corpse run.
	ghostRaiseGrace = 3 * time.Second
	// ghostReclaimWait bounds the corpse walk and the reclaim once the ghost stands inside the instance: the server's
	// reclaim delay is at most 120 s (SMSG_CORPSE_RECLAIM_DELAY's table) and a delay it announces again restarts after
	// it, so an early or refused reclaim is asked again on the next poll instead of ending the run. Only this budget
	// ends the wait — the live full wipe stood a ghost for its whole revive wait with no reclaim line at all. The
	// graveyard walk back is bounded by it too.
	ghostReclaimWait = 5 * time.Minute
	// graveyardDetourYd is how far aside from a live pack the graveyard walk steps when the shortest route runs into
	// it: reviveRouteYd plus a step, so the detour's own route can stay clear.
	graveyardDetourYd = reviveRouteYd + 10
	// graveyardTries bounds the graveyard walk's replans: a partial route is walked to its end, and each step aside
	// from a pack is one more plan. A walk that gains no ground in one try is the open world's own end.
	graveyardTries = 8
	// graveyardStepYd is the least ground one graveyard try must take for the walk to go on: a walker that moved
	// nowhere is a walker that cannot.
	graveyardStepYd = 0.5
	// playCorpseReach is how close the ghost stands to its corpse before the reclaim: the server accepts 39 yd
	// (CORPSE_RECLAIM_RADIUS, Corpse.h:38), and the walk stops a few yards short of that so a position error cannot
	// make the packet ignored.
	playCorpseReach = 34.0
	// playCorpseStandYd is where the walk aims: a yard inside the reclaim radius, so a route point rounded onto it
	// still leaves the ghost within the server's own reach.
	playCorpseStandYd = playCorpseReach - 1
)

// corpseExpired reports whether the corpse run's budget is spent, and stops the run when it is. Every step of the
// corpse run asks first: the walk, the delay and the reclaim, so no one of them outlives the deadline that governs it.
func (p *playRun) corpseExpired(deadline time.Time) bool {
	if p.timeUp() {
		p.stop("time")
		return true
	}
	if !p.now().Before(deadline) {
		// A call the deadline ended answers the context's error, not the link's, so the port's error cannot say the
		// link died in the same instant: the link's own state decides between the two reasons (#358 round 7).
		if p.ports.Player.LinkDead() {
			p.linkLost()
			return true
		}
		p.stop("recover")
		return true
	}
	return false
}

// corpsePointStale says whether a corpse call's refusal means the remembered point is no longer the server's corpse:
// the client's point is the show map's entrance, the client holds no point at all, or the server measures the reclaim
// from somewhere else. The run asks where the corpse lies again instead of walking or reclaiming from that point.
func corpsePointStale(err error) bool {
	return errors.Is(err, ErrCorpseRefresh) || errors.Is(err, ErrCorpseUnknown) || errors.Is(err, ErrCorpseTooFar)
}

// corpseRun is the released leader's last step inside the instance: ask the server where the corpse lies, walk the
// ghost into reach of it and reclaim it. Every step is in the trace (corpse_query, corpse_reach, reclaim_wait,
// reclaim_sent, alive_inside), so a run that fails again names the step that never happened. The ground is read again
// before every reclaim (a patrol can walk onto the stand while the delay runs), and a reclaim the server ignores,
// refuses as too early or answers from outside its radius is asked again on the next poll; a point the server calls
// stale or unknown is asked for again from a new corpse query, never retried. A resurrect offer that arrives while the
// run waits is answered as the dead wait answers one, and an accepted offer ends the run revived. until is the
// recovery's own deadline (zero: none); with neither it nor this step's five minutes left, the run stops.
func (p *playRun) corpseRun(ctx context.Context, until time.Time) bool {
	deadline := p.now().Add(ghostReclaimWait)
	if !until.IsZero() && until.Before(deadline) {
		deadline = until
	}
	var corpse PlayCorpse
	have, reached := false, false
	lastRefusal, lastQueryErr, lastPack := "", "", math.Inf(1)
	for {
		p.refreshSelf()
		if p.ports.Player.Phase() == PhaseAlive {
			return true
		}
		if p.corpseExpired(deadline) {
			return false
		}
		// A raise can be offered while the run waits a pack out: the offer is answered here, on every pass, exactly as
		// the dead character answers it before the release. An accepted offer ends the corpse run as revived (#358
		// round 7).
		if done, ok := p.answerRez(); !ok {
			return false
		} else if done {
			continue
		}
		if !have {
			c, err := p.corpseQuery(ctx, deadline)
			if err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
					return false
				}
				if corpsePointStale(err) {
					have, reached = false, false // no point is kept from a stale answer: ask where it lies again
				}
				if text := err.Error(); text != lastQueryErr {
					p.rec.Event(p.now(), "corpse_query_failed", map[string]any{"error": text})
					lastQueryErr = text
				}
			} else {
				p.rec.Event(p.now(), "corpse_query", map[string]any{"map": c.Map, "pos": c.Pos})
				switch {
				case c.Map != p.selfMap:
					// The corpse is on another map: no walk from here reaches it (the entry above is what puts the
					// ghost on the corpse's own map).
					p.rec.Event(p.now(), "corpse_off_map", map[string]any{
						"map": c.Map, "show": c.ShowMap, "self": p.selfMap,
					})
					p.stop("recover")
					return false
				case c.ShowMap != c.Map:
					// The point is a dungeon's entrance, not the corpse (the answer crossed the worldport): ask again
					// on the next pass rather than walk to the entrance the ghost already stands on.
					p.rec.Event(p.now(), "corpse_stale", map[string]any{"map": c.Map, "show": c.ShowMap})
				default:
					corpse, have, reached = c, true, false
				}
			}
		}
		if have {
			if left := dist3(p.self, corpse.Pos); left > playCorpseReach {
				p.rec.Event(p.now(), "corpse_walk", map[string]any{"left_yd": left})
				if !p.corpseWalk(ctx, corpse.Pos, deadline) {
					return false
				}
				p.refreshSelf()
				if p.ports.Player.Phase() == PhaseAlive {
					return true
				}
				reached = false
			}
			// A raid's raise is the recovery's own, so its ground is the rule the raise lives by: the pack that wiped
			// the raid can be standing on the only reachable ground, and a reclaim there comes back down at once. A
			// five-bot party keeps its release and corpse-run whispers, and its ghost reclaims on the way in as
			// before (the party's own raise flow is the module's).
			near := p.reviveNearestYd(p.self, p.ports.World.Units())
			if p.cfg.Raid != nil && near <= reviveSafeYd {
				if near != lastPack {
					p.rec.Event(p.now(), "corpse_pack", map[string]any{"near_yd": near})
					lastPack = near
				}
				// A clear point on the way in (the route's own points, which a ring can miss in a narrow room), then a
				// stand behind the ghost on the ring around the corpse; when neither finds one, the pack is waited
				// out.
				if !p.standOnRoute(ctx, corpse.Pos, deadline) {
					return false
				}
				p.refreshSelf()
				if p.ports.Player.Phase() == PhaseAlive {
					return true
				}
				if near = p.reviveNearestYd(p.self, p.ports.World.Units()); near <= reviveSafeYd {
					if !p.clearStandAround(ctx, corpse.Pos, deadline) {
						return false
					}
				}
				p.refreshSelf()
				if p.ports.Player.Phase() == PhaseAlive {
					return true
				}
				if near = p.reviveNearestYd(p.self, p.ports.World.Units()); near <= reviveSafeYd {
					// No point in reach is clear: stand and wait the pack out, then read the ground again.
					reached = false
					if !p.sleepWithin(ctx, p.lim.Poll, deadline) {
						return false
					}
					continue
				}
			}
			if !reached {
				reach := map[string]any{"left_yd": dist3(p.self, corpse.Pos)}
				if !math.IsInf(near, 1) {
					reach["near_yd"] = near // no hostile in view is left out: +Inf is no JSON number
				}
				p.rec.Event(p.now(), "corpse_reach", reach)
				reached = true
			}
			if left := p.ports.Player.ReclaimDelay(); left > 0 {
				p.rec.Event(p.now(), "reclaim_wait", map[string]any{"ms": left.Milliseconds()})
				if !p.sleepWithin(ctx, min(left+p.lim.Poll, 5*time.Second), deadline) {
					return false
				}
			} else {
				if p.corpseExpired(deadline) {
					return false
				}
				opCtx, cancel := context.WithTimeout(ctx, deadline.Sub(p.now()))
				err := p.ports.Player.ReclaimCorpse(opCtx, func() {
					p.rec.Event(p.now(), "reclaim_sent", nil)
				})
				cancel()
				switch {
				case err == nil:
				case errors.Is(err, ErrLinkLost):
					p.linkLost()
					return false
				default:
					if corpsePointStale(err) {
						have, reached = false, false // the server's corpse is not where it was: ask where it lies again
					}
					// Nothing was sent (a local refusal: the delay came back, the ghost is out of the radius) or the
					// server answered nothing: re-read the ground and ask again. One event per distinct answer, so a
					// server that refuses the same way for minutes does not fill the trace.
					if text := err.Error(); text != lastRefusal {
						p.rec.Event(p.now(), "reclaim_refused", map[string]any{"error": text})
						lastRefusal = text
					}
				}
			}
		}
		if p.corpseExpired(deadline) {
			return false
		}
		if !p.sleepWithin(ctx, p.lim.Poll, deadline) {
			return false
		}
	}
}

const (
	// playGhostPace is the released ghost's own run speed (the release announces 8.75 yd/s, the capture's value): a
	// segment needs at least its yards over this speed.
	playGhostPace = 8.75
	// playWalkReserve is kept free inside the deadline for the stop packet a walker sends when its walk ends or is cut
	// off, so the last segment does not spend the whole budget on movement.
	playWalkReserve = 100 * time.Millisecond
)

// walkSegment walks one segment of a corpse-run route under the recovery deadline: a segment the budget cannot finish
// is the budget's end (the run stops `recover`), and the walk's own waits are bounded by the time left. The movement
// packets a walk sends go through the mover's Sender, whose Send has no context of its own (the session's write
// deadline bounds those), so the deadline is enforced here at every segment, not inside a write; a lost link the walk
// reports is the link's, never the budget's, even when the segment's own window ended first.
func (p *playRun) walkSegment(ctx context.Context, seg [][3]float32, deadline time.Time) bool {
	left := deadline.Sub(p.now())
	if left <= 0 {
		p.stop("recover")
		return false
	}
	var yd float64
	for i := 1; i < len(seg); i++ {
		yd += dist3(Vec3(seg[i-1]), Vec3(seg[i]))
	}
	if time.Duration(yd/playGhostPace*float64(time.Second))+playWalkReserve >= left {
		p.stop("recover")
		return false
	}
	opCtx, cancel := context.WithTimeout(ctx, left)
	err := p.ports.Walker.Walk(opCtx, seg)
	expired := opCtx.Err() != nil
	cancel()
	if err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
			return false
		}
		if expired || errors.Is(err, context.DeadlineExceeded) {
			p.stop("recover")
			return false
		}
		p.playerErr(err, "recover")
		return false
	}
	return true
}

// standOnRoute moves the ghost to a clear point within the corpse's reclaim radius that lies on the route toward the
// corpse (the walk's own points): a narrow room or a bent corridor can hide those from a ring drawn around the corpse.
// It reports true when it reached such a point or the route offers none (the ring's turn); false only on a lost link or
// a spent budget.
func (p *playRun) standOnRoute(ctx context.Context, corpse Vec3, deadline time.Time) bool {
	route, err := p.ports.Walker.Path(p.self, corpse)
	if err != nil {
		p.playerErr(err, "recover")
		return false
	}
	if route.Kind == navmesh.RouteNone || len(route.Points) == 0 {
		return true
	}
	units := p.ports.World.Units()
	idx := -1
	for i, pt := range route.Points {
		if dist3(pt, corpse) <= playCorpseStandYd && p.reviveNearestYd(pt, units) > reviveSafeYd {
			idx = i
			break
		}
	}
	if idx < 0 || dist3(p.self, route.Points[idx]) <= 0.5 {
		return true
	}
	for _, seg := range SplitRoute(route.Points[:idx+1], PlaySegmentYd) {
		if p.ports.Player.Phase() == PhaseAlive {
			return true
		}
		if p.corpseExpired(deadline) {
			return false
		}
		if !p.walkSegment(ctx, seg, deadline) {
			return false
		}
	}
	p.refreshSelf()
	return true
}

// clearStandAround moves the ghost to a clear stand within the reclaim radius of its corpse when the ground it holds
// has a live pack on it: eight points just inside the radius around the corpse, each clear of live hostiles and
// reachable on the navmesh from where the ghost stands, nearest first — a stand behind the ghost counts as one. It
// reports true when a clear stand was reached or none exists (the caller waits the pack out); false only on a lost
// link or a spent budget.
func (p *playRun) clearStandAround(ctx context.Context, corpse Vec3, deadline time.Time) bool {
	p.refreshSelf()
	units := p.ports.World.Units()
	bestD := math.Inf(1)
	var best navmesh.Route
	for i := range 8 {
		angle := float64(i) * math.Pi / 4
		at := Vec3{
			corpse[0] + float32(math.Cos(angle)*(playCorpseReach-2)),
			corpse[1] + float32(math.Sin(angle)*(playCorpseReach-2)),
			corpse[2],
		}
		if d := dist3(p.self, at); d >= bestD {
			continue
		}
		route, err := p.ports.Walker.Path(p.self, at)
		if err != nil {
			p.playerErr(err, "recover")
			return false
		}
		if route.Kind == navmesh.RouteNone || len(route.Points) == 0 {
			continue
		}
		end := route.Points[len(route.Points)-1]
		if dist3(end, corpse) > playCorpseReach || p.reviveNearestYd(end, units) <= reviveSafeYd {
			continue
		}
		bestD, best = dist3(p.self, end), route
	}
	if math.IsInf(bestD, 1) {
		return true // no clear stand is reachable: the caller waits the pack out
	}
	for _, seg := range SplitRoute(best.Points, PlaySegmentYd) {
		if p.ports.Player.Phase() == PhaseAlive {
			return true
		}
		if p.corpseExpired(deadline) {
			return false
		}
		if !p.walkSegment(ctx, seg, deadline) {
			return false
		}
	}
	p.refreshSelf()
	return true
}

// corpseQuery asks where the corpse lies, bounded by the corpse run's deadline so the answer cannot outlive it.
func (p *playRun) corpseQuery(ctx context.Context, deadline time.Time) (PlayCorpse, error) {
	left := deadline.Sub(p.now())
	if left <= 0 {
		return PlayCorpse{}, context.DeadlineExceeded
	}
	opCtx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	return p.ports.Player.CorpseLocation(opCtx)
}

// sleepWithin waits d, but never past the corpse run's deadline: the last wait of a spent budget is no wait at all.
func (p *playRun) sleepWithin(ctx context.Context, d time.Duration, deadline time.Time) bool {
	if remaining := deadline.Sub(p.now()); remaining < d {
		d = remaining
	}
	if d <= 0 {
		return !p.corpseExpired(deadline)
	}
	return p.sleep(ctx, d)
}

// corpseWalk walks the ghost toward its corpse and stops at the first route point within the reclaim radius that no
// live hostile stands within reviveSafeYd of: a raise inside the pack that wiped the raid comes back down at once, so
// the corpse itself is walked to only when nothing on the route is clear. A live pack on the way is no reason to stop
// (a ghost walks through mobs unmolested): only the ground the raise lands on matters. The walk ends at once when the
// character comes back alive on the way (a delayed arrival raise), and never starts a segment past until.
func (p *playRun) corpseWalk(ctx context.Context, corpse Vec3, until time.Time) bool {
	failed := func(kind string) bool {
		p.rec.Event(p.now(), "corpse_path_failed", map[string]any{
			"from": p.self, "to": corpse, "left_yd": dist3(p.self, corpse), "kind": kind,
		})
		p.stop("recover:path")
		return false
	}
	for try := 1; ; try++ {
		p.refreshSelf()
		if p.ports.Player.Phase() == PhaseAlive {
			return true
		}
		from := p.self
		left := dist3(from, corpse)
		route, err := p.ports.Walker.Path(from, corpse)
		if err != nil {
			p.playerErr(err, "recover")
			return false
		}
		if route.Kind == navmesh.RouteNone {
			return failed(string(route.Kind))
		}
		if stand, ok := p.corpseStand(route.Points, corpse); ok {
			for _, seg := range SplitRoute(route.Points[:stand+1], PlaySegmentYd) {
				if p.ports.Player.Phase() == PhaseAlive {
					return true // a delayed arrival raise brought the character back: nothing left to walk to
				}
				if p.corpseExpired(until) {
					return false
				}
				if !p.walkSegment(ctx, seg, until) {
					return false
				}
			}
		}
		p.refreshSelf()
		if p.ports.Player.Phase() == PhaseAlive {
			return true
		}
		if dist3(p.self, corpse) <= playCorpseReach {
			return true
		}
		if route.Kind == navmesh.RouteComplete || left-dist3(p.self, corpse) < ghostGainYd || try >= ghostTries {
			return failed(string(route.Kind))
		}
	}
}

// corpseStand picks the route point the ghost walks to: the first point within the reclaim radius of the corpse that
// no live hostile is within reviveSafeYd of, else the point within reach that holds the most distance to a hostile,
// and when no point is within reach yet the route's end (a partial route is replanned from it).
func (p *playRun) corpseStand(points []Vec3, corpse Vec3) (int, bool) {
	if len(points) == 0 {
		return 0, false
	}
	units := p.ports.World.Units()
	best, bestClear := -1, math.Inf(-1)
	for i, pt := range points {
		if dist3(pt, corpse) > playCorpseStandYd {
			continue
		}
		clear := p.reviveNearestYd(pt, units)
		if clear > reviveSafeYd {
			return i, true
		}
		if clear > bestClear {
			best, bestClear = i, clear
		}
	}
	if best >= 0 {
		return best, true
	}
	return len(points) - 1, true
}

// ghostTries is how many routes a released ghost walks for the portal: a partial route is walked to its end and the
// walk replanned from there, at most this many times.
const ghostTries = 4

// ghostGainYd is what each ghost route must take off the distance left to the portal: a partial route that ends no
// nearer is a route that cannot get there.
const ghostGainYd = 5.0

// ghostWalk walks a released ghost to the plan's portal on the portal map: the navmesh route, cut into segments like
// any other walk, but with no party polling (the bots are dead or still inside, and a ghost cannot summon them), no
// avoid box and no pull — the outer map's ground is not the plan's. The navmesh only routes to the mesh's edge, so a
// partial route is walked to its end and the walk replanned from where it stopped; each try must gain ghostGainYd on
// the portal, or the run stops recover:path.
func (p *playRun) ghostWalk(ctx context.Context, to Vec3) bool {
	p.refreshSelf()
	failed := func(kind string) bool {
		p.rec.Event(p.now(), "ghost_path_failed", map[string]any{
			"from": p.self, "to": to, "left_yd": dist3(p.self, to), "kind": kind,
		})
		p.stop("recover:path")
		return false
	}
	for try := 1; ; try++ {
		from := p.self
		left := dist3(from, to)
		route, err := p.ports.Walker.Path(from, to)
		if err != nil {
			p.playerErr(err, "recover")
			return false
		}
		if route.Kind == navmesh.RouteNone {
			return failed(string(route.Kind))
		}
		for _, seg := range SplitRoute(route.Points, PlaySegmentYd) {
			if err := p.ports.Walker.Walk(ctx, seg); err != nil {
				p.playerErr(err, "recover")
				return false
			}
		}
		p.refreshSelf()
		if route.Kind == navmesh.RouteComplete {
			return true
		}
		if left-dist3(p.self, to) < ghostGainYd || try >= ghostTries {
			return failed(string(route.Kind))
		}
	}
}

// waitAlive waits until the character stands up again, up to limit.
func (p *playRun) waitAlive(ctx context.Context, limit time.Duration) bool {
	deadline := p.now().Add(limit)
	for {
		if p.ports.Player.Phase() == PhaseAlive {
			return true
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

// wipe is the party's recovery: a wipe (every member down) spends one of the budget's wipes, a partial loss is only a
// regroup; then the character's ghost walk, the two whispers for every dead bot ten seconds apart, and the wait until
// all five stand together alive within 40 yd, at most 10 min. A recovery that cannot finish ends the run (§3.10).
func (p *playRun) wipe(ctx context.Context) string {
	started := p.now()
	deadline := started.Add(p.lim.Recover)
	p.noteDeaths()
	p.latchWipe()
	if p.wipeLatched {
		p.wipeLatched = false
		p.wipes++
		p.rec.Event(started, "wipe", map[string]any{"leg": p.legName(), "group": p.pack, "wipe": p.wipes})
		if p.maxWipes >= 0 && p.wipes > p.maxWipes {
			p.stop("wipe-budget")
			return ""
		}
	} else {
		p.rec.Event(started, "regroup", map[string]any{"down": p.slots(p.downBots())})
	}
	if p.ports.Player.Phase() != PhaseAlive {
		if p.ports.Player.Phase() == PhaseDead {
			if err := p.ports.Player.Release(); err != nil {
				p.playerErr(err, "release")
				return ""
			}
			p.rec.Event(p.now(), "release", nil)
		}
		if !p.ghostRun(ctx, deadline) {
			return ""
		}
	}
	// A bot down with the healer alive is the module's own raise, not a rescue: the run waits BotRez, while the
	// party is out of combat, for the down bots to stand up, and only those still down get the whispers.
	if p.healerCanRez() && len(p.downBots()) > 0 {
		botDeadline := p.now().Add(p.lim.BotRez)
		for len(p.downBots()) > 0 && !p.aggro() && p.now().Before(botDeadline) {
			if !p.sleep(ctx, p.lim.Poll) {
				return ""
			}
			if p.timeUp() {
				p.stop("time")
				return ""
			}
		}
	}
	if p.cfg.Raid != nil {
		// The raid slice has no corpse run: the player's own raise is the recovery, one `.bot revive <bot> here` per
		// down bot, paced, until each is up or the deadline passes. The leader first walks to cleared ground, because
		// a raise next to the live pack comes back down at once (#358).
		if down := p.downBots(); len(down) > 0 {
			if !p.reviveSafeSpot(ctx, deadline) {
				return ""
			}
			if !p.reviveBots(ctx, down, deadline) {
				return ""
			}
		}
	} else {
		for _, name := range p.downBots() {
			if !p.whisper(ctx, name, botcmd.WhisperRelease) {
				return ""
			}
		}
		if len(p.downBots()) > 0 && !p.sleep(ctx, p.lim.CorpseWord) {
			return ""
		}
		for _, name := range p.downBots() {
			if !p.whisper(ctx, name, botcmd.WhisperCorpseRun) {
				return ""
			}
		}
	}
	followed := map[string]bool{}
	summoner := newSummonWaiter()
	lastWait := started
	statsAt := time.Time{}
	statsErr := false
	dumped := false
	for {
		waiting := p.recoverPending()
		if len(waiting) == 0 {
			p.rec.Event(p.now(), "recovered", map[string]any{"seconds": p.now().Sub(started).Seconds()})
			return StateRest
		}
		if p.timeUp() {
			p.stop("time")
			return ""
		}
		if !p.now().Before(deadline) {
			p.stop("wipe-unrecovered")
			return ""
		}
		// The check's numbers must be fresh: the roster is only as fresh as the server's last push, and a bot raised,
		// resurrected and summoned after a wipe may get no push at all (Run B, 2026-11-24: the roster was silent for
		// ten minutes while the trace frames showed every bot alive within 7 yd of the agent; no roster row was
		// written, so the stale roster is the likely, not the proven, cause). The members the check is waiting on have
		// their own member states asked for, at most every few seconds.
		if now := p.now(); !now.Before(statsAt) {
			if guids := recoverGUIDs(waiting); len(guids) > 0 {
				if err := p.ports.Group.RequestStats(ctx, guids); err != nil {
					if errors.Is(err, ErrLinkLost) {
						p.linkLost()
						return ""
					}
					if !statsErr {
						p.rec.Event(now, "recover_stats_error", map[string]any{"error": err.Error()})
						statsErr = true
					}
				}
			}
			statsAt = now.Add(recoverRefreshEvery)
		}
		// And the wait says what it is waiting on, every half minute, so no ten minutes pass without a reason in the
		// record (§3.10).
		if p.now().Sub(lastWait) >= recoverLogEvery {
			p.rec.Event(p.now(), "recover_wait", map[string]any{
				"seconds": p.now().Sub(started).Seconds(),
				"waiting": p.recoverRows(waiting),
			})
			lastWait = p.now()
		}
		// A minute of waiting is not a reason: write every member's two readings once, so the next stall names its
		// cause instead of leaving it to the frames.
		if !dumped && p.now().Sub(started) >= recoverDumpAfter {
			p.rec.Event(p.now(), "recover_dump", map[string]any{
				"seconds": p.now().Sub(started).Seconds(),
				"waiting": p.recoverRows(waiting),
				"members": p.memberFactRows(),
			})
			dumped = true
		}
		if len(p.downBots()) == 0 {
			now := p.now()
			for _, name := range p.farBots(PlayRecoverYd) {
				if !followed[name] {
					if _, err := p.follow(ctx, name); p.fatal(err) {
						return ""
					}
					followed[name] = true
					continue
				}
				if !summoner.step(p, ctx, name, now, p.lim.SummonArrive, nil) {
					return ""
				}
			}
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return ""
		}
	}
}

// loot is the fight's corpses: every dead unit within 30 yd the character may loot, opened once, at most 10 s in all
// (§3.7). A corpse the dynamic flag refuses is tried once and skipped; the loot method's rolls are watered with greed
// by the character's own loot action (D-9).
func (p *playRun) loot(ctx context.Context) string {
	started := p.now()
	deadline := started.Add(p.lim.Loot)
	p.refreshSelf()
	for _, u := range p.ports.World.Units() {
		if !u.Dead || u.Friendly || p.looted[u.GUID] || dist3(u.Pos, p.self) > PlayLootYd {
			continue
		}
		if !p.now().Before(deadline) {
			p.rec.Event(p.now(), "loot_timeout", map[string]any{"seconds": p.now().Sub(started).Seconds()})
			break
		}
		p.looted[u.GUID] = true
		var err error
		for attempt := range 2 {
			err = p.ports.Player.Loot(ctx, u.GUID)
			if err == nil || errors.Is(err, ErrCannotLoot) || errors.Is(err, ErrLinkLost) {
				break
			}
			p.rec.Event(p.now(), "loot_error", map[string]any{"entry": u.Entry, "attempt": attempt + 1, "error": err.Error()})
		}
		switch {
		case err == nil:
			p.rec.Event(p.now(), "loot", map[string]any{"entry": u.Entry})
		case errors.Is(err, ErrCannotLoot):
			p.rec.Event(p.now(), "loot_refused", map[string]any{"entry": u.Entry})
		case errors.Is(err, ErrLinkLost):
			p.linkLost()
			return ""
		}
	}
	return StateRest
}

// whisper says one word of the module's chat grammar to one bot. The word goes through the run's send gate like every
// other line (D-3), and the module's channel, not a reply, is what can fail it.
func (p *playRun) whisper(ctx context.Context, bot, word string) bool {
	name, err := botcmd.Whisper(bot, word)
	if err != nil {
		p.stop("whisper")
		return false
	}
	if err := p.sendLine(word); err != nil {
		p.stop("whisper")
		return false
	}
	if err := p.ports.Owner.Whisper(ctx, name, word); err != nil {
		p.playerErr(err, "whisper")
		return false
	}
	p.rec.Event(p.now(), "whisper", map[string]any{"bot": p.slot(name), "word": word})
	return true
}

// playerErr ends the run for one of the character's own calls: a lost link is the link's, anything else the state's.
func (p *playRun) playerErr(err error, reason string) {
	if errors.Is(err, ErrLinkLost) {
		p.linkLost()
		return
	}
	p.stop(reason)
}

// --- the party's state, as the roster gives it ---

// latchWipe remembers that the whole party was down at once. The character's own death comes first in a wipe the bots
// finish while it waits for a rez, and it may stand up again before wipe() reads the roster, so the observation is kept
// until wipe() spends it (D-14's budget must not miss it).
func (p *playRun) latchWipe() {
	if p.wiped() || (p.ports.Player.Phase() != PhaseAlive && len(p.downBots()) == len(p.members())) {
		p.wipeLatched = true
	}
}

// wiped says whether every member of the party is dead or a ghost.
func (p *playRun) wiped() bool {
	roster := p.roster()
	if len(roster) == 0 {
		return false
	}
	for _, m := range roster {
		if !m.Dead && !m.Ghost {
			return false
		}
	}
	return true
}

// downBots are the run's bots that are dead, ghosts, or not in the roster at all.
func (p *playRun) downBots() []string {
	roster := p.roster()
	var out []string
	for _, name := range p.members() {
		if m, ok := findMember(roster, name); !ok || m.Dead || m.Ghost {
			out = append(out, name)
		}
	}
	return out
}

// recoverWait is one member the recovery is still waiting on: the bot's name (empty for the agent itself), its guid
// when the roster lists it, and what the run thinks its state is.
type recoverWait struct {
	name string
	guid wire.GUID
	why  string
}

// recoverPending is the recovery's check: what still stands between the run and the spec's "all five alive within
// 40 yd" (§3.10). The agent's own position and map are re-read first (the wait may run ten minutes), then every bot
// is read from the roster the way the group port keeps it — fresh for a member in view, as the server last said for
// one out of view. An empty result is the recovery.
func (p *playRun) recoverPending() []recoverWait {
	p.refreshSelf()
	var out []recoverWait
	if phase := p.ports.Player.Phase(); phase != PhaseAlive {
		out = append(out, recoverWait{why: "the agent is " + string(phase)})
	}
	roster := p.roster()
	for _, name := range p.members() {
		m, ok := findMember(roster, name)
		switch {
		case !ok:
			out = append(out, recoverWait{name: name, why: "not in the party roster"})
		case !m.Online:
			out = append(out, recoverWait{name: name, guid: m.GUID, why: "offline"})
		case m.Dead:
			out = append(out, recoverWait{name: name, guid: m.GUID, why: "dead"})
		case m.Ghost:
			out = append(out, recoverWait{name: name, guid: m.GUID, why: "a ghost"})
		case m.Map != p.selfMap:
			out = append(out, recoverWait{name: name, guid: m.GUID,
				why: fmt.Sprintf("on a map the agent is not on (member %d, agent %d)", m.Map, p.selfMap)})
		case dist3(m.Pos, p.self) > PlayRecoverYd:
			out = append(out, recoverWait{name: name, guid: m.GUID,
				why: fmt.Sprintf("%.0f yd from the agent (the recovery needs %.0f)", dist3(m.Pos, p.self), PlayRecoverYd)})
		}
	}
	return out
}

// recoverGUIDs are the guids of the members the wait may ask the server for: a member the roster lacks has no guid a
// stats request could name.
func recoverGUIDs(waiting []recoverWait) []wire.GUID {
	out := make([]wire.GUID, 0, len(waiting))
	for _, w := range waiting {
		if !w.guid.IsZero() {
			out = append(out, w.guid)
		}
	}
	return out
}

// recoverRows is the waiting list as the trace carries it: the slot, never a character name.
func (p *playRun) recoverRows(waiting []recoverWait) []map[string]any {
	out := make([]map[string]any, 0, len(waiting))
	for _, w := range waiting {
		bot := "agent"
		if w.name != "" {
			bot = p.slot(w.name)
		}
		out = append(out, map[string]any{"bot": bot, "why": w.why})
	}
	return out
}

// memberFactRows is every member as the one-time dump carries it: the slot, never a character name, the roster's last
// push, and the unit view when the client sees the member.
func (p *playRun) memberFactRows() []map[string]any {
	facts := p.ports.Group.MemberFacts()
	out := make([]map[string]any, 0, len(facts))
	for _, f := range facts {
		row := map[string]any{
			"bot": p.slot(f.Name),
			"roster": map[string]any{
				"online": f.RosterOnline, "dead": f.RosterDead, "ghost": f.RosterGhost,
				"hp": f.RosterHP, "max_hp": f.RosterMaxHP, "zone": f.RosterZone,
				"x": f.RosterPos[0], "y": f.RosterPos[1], "z": f.RosterPos[2],
			},
			"in_view": f.InView,
		}
		if f.InView {
			row["view"] = map[string]any{
				"unit": f.ViewHasUnit, "dead": f.ViewDead, "ghost": f.ViewGhost,
				"hp": f.ViewHP, "max_hp": f.ViewMaxHP,
				"x": f.ViewPos[0], "y": f.ViewPos[1], "z": f.ViewPos[2],
			}
		}
		out = append(out, row)
	}
	return out
}

// noteDeaths counts the members that are down, once each until they stand up again: the summary's deaths, never the
// wipes (a wipe is the whole party at once).
func (p *playRun) noteDeaths() {
	seen := make(map[string]bool, len(p.deathSeen)+1)
	for _, m := range p.roster() {
		name := strings.ToLower(m.Name)
		if !m.Dead && !m.Ghost {
			continue
		}
		seen[name] = true
		if p.deathSeen[name] {
			continue
		}
		p.deaths++
		p.rec.Event(p.now(), "death", map[string]any{"who": p.slot(m.Name)})
	}
	p.deathSeen = seen
}
