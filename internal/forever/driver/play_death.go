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
	// reviveAnswerWait bounds the wait for the server's answer to a release: the phase may still read dead for a poll
	// or two after the release, because the revive at an instance's entrance graveyard lands with the map change.
	reviveAnswerWait = 5 * time.Second
	// PlayReviveRestHP and PlayReviveRestMana are the bars the leader waits for before the outside walk back: 90 per
	// cent of its health and, for a mana user, 80 per cent of its pool. It stands still and the client's natural
	// regeneration fills them; the session has no sit, eat or drink call.
	PlayReviveRestHP   = 90
	PlayReviveRestMana = 80
	// PlayReviveRest bounds the wait at the graveyard (120 s).
	PlayReviveRest = 120 * time.Second
	// PlayReviveFights is how many of one outside walk's fights may COUNT before the run ends with its own reason: the
	// open-world road to the portal is not a dungeon, and a walk that keeps meeting mobs cannot get back in. A fight
	// counts only when it went badly (PlayReviveFightHP, PlayReviveFightTime): a clean win the walk could afford does
	// not spend the cap.
	PlayReviveFights = 3
	// PlayReviveFightHP and PlayReviveFightTime are the bars a walk-back fight must stay inside to go uncounted: the
	// leader ended it at or above half health and the fight lasted no longer than 45 s. Either one missed counts it.
	PlayReviveFightHP   = 50
	PlayReviveFightTime = 45 * time.Second
	// PlayReviveFightRearm is how much of the recovery route the leader must walk after a counted fight before the
	// count is forgiven: a walk that made this much ground is not the walk the mobs pinned.
	PlayReviveFightRearm = 60.0
	// PlayReviveFightRestHP is the health below which the walk rests again between its fights, out of combat: the
	// same standing wait and PlayReviveRest cap as the graveyard's rest.
	PlayReviveFightRestHP = 70
	// reviveStatsEvery spaces the rest's member stats requests: the bars and positions are only as fresh as the
	// server's last push.
	reviveStatsEvery = time.Second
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
// goes on (§3.10). The way back is one recovery under the wipe's own total deadline (Recover), so a release answered
// alive outside, a ghost walk and a corpse run all spend one budget, never one per step (#108 R9).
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
				// The way back is one recovery, and it spends the same total the wipe's does (#108 R9): a release
				// whose answer is a living character outside, a ghost walking the outside route or a corpse run all
				// run under one deadline, so no single walk, trigger or map wait can outlive the recovery.
				if !p.ghostRunRetry(ctx, p.now().Add(p.lim.Recover)) {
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

// ghostRunRetry is ghostRun with one more cycle for a leader the alive walk back lost: when the leader dies on the open
// road (the named stop `revive walk: leader died`) and the recovery's deadline has not passed, the stop is cleared, the
// dead leader is released again and the release, the graveyard rest and the walk run once more under the same deadline
// (`revive_retry`). A second death, any other stop and a spent deadline end the run as before. Both ways into the way
// back, the dead wait's release and the wipe's, take it, so the recovery's one budget (the wipe count and the deadline)
// is charged once.
func (p *playRun) ghostRunRetry(ctx context.Context, until time.Time) bool {
	if p.ghostRun(ctx, until) {
		return true
	}
	if p.stopReason != "revive walk: leader died" || p.lost || ctx.Err() != nil || p.timeUp() || p.recoveryOver(until) {
		return false
	}
	phase := p.ports.Player.Phase()
	if phase == PhaseAlive {
		return false
	}
	p.stopReason = ""
	p.rec.Event(p.now(), "revive_retry", map[string]any{"leg": p.legName()})
	if phase == PhaseDead {
		if err := p.ports.Player.Release(); err != nil {
			p.playerErr(err, "release")
			return false
		}
		p.rec.Event(p.now(), "release", nil)
	}
	return p.ghostRun(ctx, until)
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

// ghostRun is the released character's way back. A release is answered one of two ways, and the way back follows the
// answer. A ghost walks the plan's outside route and the portal, and the core raises it on arrival because its corpse
// is in the instance (§3.10); the core's own arrival raise cannot be waited on (the live Zul'Gurub full wipe, #358
// round 6, sent ghost_enter and then never saw the leader alive), so an arrival that leaves the character a ghost is
// finished the way a player finishes it: the ghost runs to its corpse and reclaims it (CMSG_RECLAIM_CORPSE). A release
// the server answered by reviving the character ALIVE outside (an instance's entrance graveyard revives at the teleport,
// #358 round 8) is walked back as any alive character: the plan's outside route and the portal by the run's own walk,
// then the entrance trigger. No ghost walk is made for an alive character, and the bots are not waited for at the
// portal (they are inside or down; the regroup follows the map change). A raise that lands a character outside after
// the ghost entered (a party member's offer teleports it) takes the same living walk back, and only the instance's own
// map is read as inside. until is the run's own deadline for the recovery (zero when the caller has none): no step of
// the corpse run starts past it, and the walks, the entrance trigger and the map wait are bounded by it too.
func (p *playRun) ghostRun(ctx context.Context, until time.Time) bool {
	portal := p.route.Portal
	if portal == nil {
		p.stop("recover")
		return false
	}
	phase, ok := p.awaitRelease(ctx)
	if !ok {
		return false
	}
	p.refreshSelf() // the revive lands with the map change: where the answer puts the character is read after it
	if phase == PhaseAlive {
		if p.selfMap != p.route.Map {
			p.rec.Event(p.now(), "revived_outside", map[string]any{"map": p.selfMap})
		}
		if !p.walkBackAlive(ctx, until) {
			return false
		}
		p.rec.Event(p.now(), "alive_inside", map[string]any{"map": p.selfMap})
		return true // the release already revived it; the dead wait reads the phase and carries on
	}
	if p.selfMap == portal.Map {
		// The plan's step-wise ground is walked only when the portal is not one route away (as walkBackAlive does): a
		// ghost at the cave mouth would otherwise walk the ridge route backwards.
		var points []Vec3
		if len(p.route.OutsideRoute) > 0 && !p.portalInOneRoute(portal.Pos) {
			points = append(points, p.route.OutsideRoute...)
		}
		points = append(points, portal.Pos)
		for _, pt := range points {
			if dist3(p.self, pt) <= p.walkReach(pt) {
				continue
			}
			gctx, cancel := p.deadlineWindow(ctx, until)
			ok := p.ghostWalk(gctx, pt)
			p.deadlineIsRecover(ctx, gctx, ok)
			cancel()
			if !ok {
				return false
			}
		}
	}
	if !p.enterInstance(ctx, until) {
		return false
	}
	if !p.waitAlive(ctx, ghostRaiseGrace) && !p.corpseRun(ctx, until) {
		return false
	}
	p.refreshSelf()
	if p.selfMap != p.route.Map {
		// A raise can put the character back outside (a party member's offer teleports it): only the instance's own
		// map is "inside" for the bots, so the way in is the same living walk the release's alive answer takes.
		if p.ports.Player.Phase() != PhaseAlive {
			p.stop("recover")
			return false
		}
		p.rec.Event(p.now(), "revived_outside", map[string]any{"map": p.selfMap})
		if !p.walkBackAlive(ctx, until) {
			return false
		}
	}
	p.rec.Event(p.now(), "alive_inside", map[string]any{"map": p.selfMap})
	p.rec.Event(p.now(), "revived", nil)
	return true
}

// walkBackAlive walks a character the server revived alive outside back onto the instance's map: the leader rests at
// the graveyard to the walk's bars (reviveRest), then walks the plan's outside route (only when the portal is not one
// route away) and the portal by the run's own living walk, which fights what attacks it (walkAliveOutside), then takes
// the entrance trigger. Both the release's alive answer and a raise that lands the character outside take it; the bots
// are inside or down while it runs, so nothing waits for them at the portal. A leader that dies on the way stops the
// run with its own reason. until is the recovery's own deadline (zero: none), and every walk, the entrance trigger and
// the map wait are bounded by it; the rest has its own PlayReviveRest cap.
func (p *playRun) walkBackAlive(ctx context.Context, until time.Time) bool {
	portal := p.route.Portal
	if portal == nil {
		p.stop("recover")
		return false
	}
	if p.selfMap == portal.Map {
		// The server's revive leaves the leader at half health on the graveyard: it waits there for natural
		// regeneration to the walk's bars before the outside walk. A run already at the portal has nothing to wait for.
		if dist3(p.self, portal.Pos) > p.walkReach(portal.Pos) {
			p.reviveFights, p.reviveFightsCounted = 0, 0
			p.reviveWalkYd, p.reviveRestAttacker = 0, wire.EmptyGUID
			if !p.reviveRest(ctx) {
				return false
			}
			p.rec.Event(p.now(), "revive_walk_start", p.reviveRestRow())
		}
		// The plan's step-wise ground is walked only when the portal is not reachable in one route from where the
		// character stands: a revive at the cave mouth (or a run that starts there) would otherwise walk the ridge
		// route backwards.
		var points []Vec3
		if len(p.route.OutsideRoute) > 0 && !p.portalInOneRoute(portal.Pos) {
			points = append(points, p.route.OutsideRoute...)
		}
		points = append(points, portal.Pos)
		for _, pt := range points {
			if !p.aliveElseStop() {
				return false
			}
			if dist3(p.self, pt) <= p.walkReach(pt) {
				continue
			}
			wctx, cancel := p.walkWindow(ctx, until)
			ok := p.walkAliveOutside(wctx, pt)
			p.deadlineIsRecover(ctx, wctx, ok)
			cancel()
			if !ok {
				return false
			}
		}
		if !p.aliveElseStop() {
			return false // no entrance trigger from a corpse
		}
	}
	return p.enterInstance(ctx, until)
}

// deadlineIsRecover names the stop of a walk the recovery's own deadline cut off. A fight or a rest inside the walk
// reads the cancelled window as the operator's Ctrl-C (`interrupt`) or a failed rest, but the run was not interrupted:
// the recovery ran out of time. It must run before the window's cancel, and only turns those two reasons into
// `recover`; any other reason the walk set stays.
func (p *playRun) deadlineIsRecover(ctx, wctx context.Context, ok bool) {
	if ok || ctx.Err() != nil || !errors.Is(wctx.Err(), context.DeadlineExceeded) {
		return
	}
	if p.stopReason == "interrupt" || p.stopReason == "rest" {
		p.stopReason = ""
		p.stop("recover")
	}
}

// enterInstance takes the plan's entrance trigger and waits for the character's own map to become the instance's. It
// sends nothing once the recovery's deadline has passed, and the map wait is capped to the time that is left, so a
// slow or refused transfer cannot outlive the wipe. until is the recovery's own deadline (zero: none).
func (p *playRun) enterInstance(ctx context.Context, until time.Time) bool {
	p.refreshSelf()
	if p.selfMap == p.route.Map {
		return true
	}
	if p.recoveryOver(until) {
		p.stop("recover")
		return false
	}
	if err := p.ports.World.EnterAreaTrigger(int32(p.route.Trigger)); err != nil {
		p.playerErr(err, "recover")
		return false
	}
	p.rec.Event(p.now(), "ghost_enter", map[string]any{"map": p.route.Map})
	limit := p.lim.Enter
	if left := p.recoveryLeft(until); left > 0 && left < limit {
		limit = left
	}
	if !p.waitMap(ctx, p.route.Map, limit) {
		if p.stopReason == "" {
			p.rec.Event(p.now(), "ghost_enter_failed", map[string]any{"map": p.selfMap, "want": p.route.Map})
			p.stop("recover")
		}
		return false
	}
	return true
}

// awaitRelease waits, up to reviveAnswerWait, for the server's answer to a release: alive when it revived the character
// at an instance's entrance graveyard, a ghost when the release left one. A phase that is already one of the two is the
// answer; a phase still dead is polled, because the revive and the map change can land a poll or two late.
func (p *playRun) awaitRelease(ctx context.Context) (PlayerPhase, bool) {
	deadline := p.now().Add(reviveAnswerWait)
	for {
		switch phase := p.ports.Player.Phase(); phase {
		case PhaseAlive, PhaseGhost:
			return phase, true
		}
		if !p.now().Before(deadline) {
			return p.ports.Player.Phase(), true
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return p.ports.Player.Phase(), false
		}
	}
}

// walkReach is how near a point a walk may stop and still be an arrival: for the portal, how near it a character is still
// inside the entrance trigger (Portal.ReachAt, which is the trigger's radius measured from its own centre when the plan
// gives one and the walkable point stands off it), PlayArriveYd for every other point.
func (p *playRun) walkReach(to Vec3) float64 {
	if p.route.Portal != nil && p.route.Portal.Reach > 0 && to == p.route.Portal.Pos {
		return p.route.Portal.ReachAt()
	}
	return PlayArriveYd
}

// portalInOneRoute says whether the character's own walk reaches the portal from where it stands, without the plan's
// outside_route: a complete navmesh route, or already inside the portal's reach. The outside_route is the step-wise
// ground for when it does not (docs/manual/dungeons/plans.md); the walker's error is the walk that follows' to report.
func (p *playRun) portalInOneRoute(to Vec3) bool {
	if dist3(p.self, to) <= p.walkReach(to) {
		return true
	}
	route, err := p.ports.Walker.Path(p.self, to)
	return err == nil && route.Kind == navmesh.RouteComplete
}

// aliveElseStop re-reads the character's phase during the alive walk back. A leader killed outside the instance must
// not walk on (or send the entrance trigger as a corpse): the run stops with its own reason, not a generic recover.
func (p *playRun) aliveElseStop() bool {
	if p.ports.Player.Phase() == PhaseAlive {
		return true
	}
	p.stop("revive walk: leader died")
	return false
}

// selfMember is the roster's row for the agent's own character: the member that is not one of the run's bots. The
// roster includes the leader, and its row carries the health and, for a mana class, the pool the rest gate reads.
func (p *playRun) selfMember() (PartyMember, bool) {
	for _, m := range p.roster() {
		if !p.isBot(m.Name) {
			return m, true
		}
	}
	return PartyMember{}, false
}

// reviveRest is the wait the leader takes at the graveyard before the outside walk back: the server's revive leaves
// it at half health, and the open-world ground between the graveyard and the portal is no place to start short. The
// session has no sit, eat or drink call, so the wait is natural regeneration while the character stands still: up to
// PlayReviveRest for PlayReviveRestHP health and, for a mana class, PlayReviveRestMana of its pool. A bar still short
// at the bound is no stop: the walk goes on with what regeneration brought. An attacker ends the rest early and the
// walk fights it.
func (p *playRun) reviveRest(ctx context.Context) bool {
	started := p.now()
	deadline := started.Add(PlayReviveRest)
	p.refreshSelf()
	p.rec.Event(started, "revive_rest", p.reviveRestRow())
	attacker, err := p.ports.Player.Rest(ctx, PlayReviveRest)
	if err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
		} else {
			p.stop("rest")
		}
		return false
	}
	if !attacker.IsZero() {
		// The rest ended on an attack the session saw before the unit's target field did: outsideAttacker picks it up
		// by guid, so the walk fights it instead of resting through the hits.
		p.reviveRestAttacker = attacker
	}
	statsAt := started
	for {
		now := p.now()
		if p.ports.Player.Phase() != PhaseAlive {
			// A corpse does not rest: the walk's own named loss, not the rest's cap.
			p.stop("revive walk: leader died")
			return false
		}
		if !now.Before(statsAt) {
			if !p.reviveStats(ctx) {
				return false
			}
			statsAt = now.Add(reviveStatsEvery)
		}
		if p.reviveRested() {
			p.rec.Event(now, "revive_rest_end", p.reviveRestRow())
			return true
		}
		if _, ok := p.outsideAttacker(); ok {
			p.rec.Event(now, "revive_rest_attacked", p.reviveRestRow())
			return true
		}
		if p.timeUp() {
			p.stop("time")
			return false
		}
		if !now.Before(deadline) {
			p.rec.Event(now, "revive_rest_timeout", p.reviveRestRow())
			return true
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return false
		}
	}
}

// reviveRested says whether the leader's bars are the wait's: PlayReviveRestHP of its health, and PlayReviveRestMana
// of its pool for a mana user (a class with no mana pool waits on its health alone). A row the roster cannot read yet
// is not rested: the wait's window may still bring the next push.
func (p *playRun) reviveRested() bool {
	m, ok := p.selfMember()
	if !ok || m.MaxHP <= 0 {
		return false
	}
	if m.HP*100 < m.MaxHP*PlayReviveRestHP {
		return false
	}
	if m.PowerType == 0 && m.MaxPower > 0 && m.Power*100 < m.MaxPower*PlayReviveRestMana {
		return false
	}
	return true
}

// reviveRestRow is the rest's event payload: the leader's bars.
func (p *playRun) reviveRestRow() map[string]any {
	row := map[string]any{"leg": p.legName()}
	if m, ok := p.selfMember(); ok {
		row["hp"], row["max_hp"] = m.HP, m.MaxHP
		if m.PowerType == 0 && m.MaxPower > 0 {
			row["mana"], row["max_mana"] = m.Power, m.MaxPower
		}
	}
	return row
}

// reviveStats asks for the party's fresh state while the leader rests: a roster row is only as fresh as the server's
// last push. A failed request is recorded once; a lost link ends the run.
func (p *playRun) reviveStats(ctx context.Context) bool {
	var guids []wire.GUID
	for _, m := range p.roster() {
		if !m.GUID.IsZero() {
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
		if !p.reviveStatsErr {
			p.reviveStatsErr = true
			p.rec.Event(p.now(), "revive_rest_stats_error", map[string]any{"error": err.Error()})
		}
	}
	return true
}

// outsideAttacker is the nearest live hostile whose current target is a party member: the mob that attacked the walk
// back. The outside map has no plan packs, so any hostile targeting the party is the walk's to fight, unlike the
// instance's patrol hold, which only knows what the plan does. A unit the session's rest saw attack the character is
// one the target field may not name yet, and it is that fight as well; the signal is used once.
func (p *playRun) outsideAttacker() (Unit, bool) {
	units := p.ports.World.Units()
	if g := p.reviveRestAttacker; !g.IsZero() {
		// The rest's unit may have no party target yet, and the rest's own check and the walk's must see it the same
		// way; the fight that takes it spends the hint (outsideFight), so it is never selected twice on stale evidence.
		for _, u := range units {
			if u.GUID != g {
				continue
			}
			if !u.Dead && !u.Friendly && !p.partyOwned(u) && !p.strangerGaveUp[u.GUID] {
				return u, true
			}
			break
		}
		p.reviveRestAttacker = wire.EmptyGUID
	}
	var best Unit
	bestD := math.Inf(1)
	for _, u := range units {
		if u.Dead || u.Friendly || p.partyOwned(u) || u.Target.IsZero() || !p.partyMember(u.Target) {
			continue
		}
		if p.strangerGaveUp[u.GUID] {
			continue
		}
		if d := dist3(u.Pos, p.self); d < bestD {
			best, bestD = u, d
		}
	}
	return best, bestD < math.Inf(1)
}

// outsideClear holds the outside walk while a hostile is on the party: the walk pauses, the party fights it as any
// pull, and the walk resumes from the hop it stopped at. It reports false only when the run stopped (the leader's
// death, the fight cap, a fight the run could not finish).
func (p *playRun) outsideClear(ctx context.Context) bool {
	for {
		u, ok := p.outsideAttacker()
		if !ok {
			return true
		}
		if !p.aliveElseStop() {
			return false
		}
		if !p.outsideFight(ctx, u) {
			return false
		}
		if !p.aliveElseStop() {
			return false
		}
		if !p.reviveRestBetweenFights(ctx) {
			return false
		}
	}
}

// reviveRestBetweenFights rests the leader again between the walk's fights: below PlayReviveFightRestHP of its health
// and out of combat it takes the graveyard's own wait (standing still, natural regeneration, PlayReviveRest's cap)
// before the walk goes on. An attacker ends the wait early, and the walk fights it as any other.
func (p *playRun) reviveRestBetweenFights(ctx context.Context) bool {
	p.refreshSelf()
	if m, ok := p.selfMember(); !ok || m.MaxHP <= 0 || m.HP*100 >= m.MaxHP*PlayReviveFightRestHP {
		return true
	}
	if _, ok := p.outsideAttacker(); ok {
		return true
	}
	p.rec.Event(p.now(), "revive_walk_rest", p.reviveRestRow())
	return p.reviveRest(ctx)
}

// outsidePullState is the instance's pull state as the death left it. The outside fight runs the same fight machine,
// whose loop and end clear the skull and the pull's set, clear the Moon and the move-out casts and mark the pack; the
// walk's fight is not the instance's, so every field it writes is put back when the fight is over. An unfought pack
// stays unpulled and afterDeath still finds the fight inside.
type outsidePullState struct {
	pack           int
	skull          wire.GUID
	pullSet        []wire.GUID
	pullGone       []wire.GUID
	bossRun        bool
	skullPick      wire.GUID
	moon           wire.GUID
	moveOutCast    map[wire.GUID]uint32
	raidBossFought bool
}

// saveOutsidePull copies the instance's pull fields, the two slices included: the fight's own setup reuses their
// backing arrays.
func (p *playRun) saveOutsidePull() outsidePullState {
	return outsidePullState{
		pack: p.pack, skull: p.skull,
		pullSet:  append([]wire.GUID(nil), p.pullSet...),
		pullGone: append([]wire.GUID(nil), p.pullGone...),
		bossRun:  p.bossRun, skullPick: p.skullPick, moon: p.moon,
		moveOutCast: p.moveOutCast, raidBossFought: p.raidBossFought,
	}
}

// restoreOutsidePull puts the instance's pull fields back exactly as saveOutsidePull found them.
func (p *playRun) restoreOutsidePull(s outsidePullState) {
	p.pack, p.skull, p.pullSet, p.pullGone = s.pack, s.skull, s.pullSet, s.pullGone
	p.bossRun, p.skullPick, p.moon = s.bossRun, s.skullPick, s.moon
	p.moveOutCast, p.raidBossFought = s.moveOutCast, s.raidBossFought
}

// outsideFight fights one hostile the outside walk met: the tank and the damage dealers are ordered onto it and the
// run fights it as a pull, then the walk goes on. It is the walk's own fight, never the instance's: it ends when its
// attackers are dead or gone (a win, and the walk goes on), when the leader dies (the named revive walk: leader died
// stop), or at PlayReviveFights counted fights (countOutsideFight; a quick clean win does not count, and 60 yd of
// progress re-arms the count). A bot down inside is not its business, and the party's wipe is never entered from
// here. The instance's pull fields are saved before it and put back after it, so the pack the leader died at is still
// the pull afterDeath reads.
func (p *playRun) outsideFight(ctx context.Context, u Unit) bool {
	p.reviveWalkRearm()
	if p.reviveFightsCounted >= PlayReviveFights {
		p.rec.Event(p.now(), "revive_fight_cap", map[string]any{
			"fights": p.reviveFights, "counted": p.reviveFightsCounted, "guid": u.GUID.String(), "entry": u.Entry,
		})
		p.stop(fmt.Sprintf("revive walk: fights spent: %d counted of %d", p.reviveFightsCounted, p.reviveFights))
		return false
	}
	if u.GUID == p.reviveRestAttacker {
		// The rest's signal picks the walk's next fight once: a unit this fight does not finish is selected again only
		// by fresh evidence (its target naming a party member), never by the rest's hint.
		p.reviveRestAttacker = wire.EmptyGUID
	}
	p.reviveFights++
	p.rec.Event(p.now(), "revive_fight", map[string]any{
		"guid": u.GUID.String(), "entry": u.Entry, "yd": dist3(u.Pos, p.self),
		"x": u.Pos[0], "y": u.Pos[1], "z": u.Pos[2], "fight": p.reviveFights,
	})
	saved := p.saveOutsidePull()
	p.pullSet = append(p.pullSet[:0], u.GUID)
	p.pullGone = p.pullGone[:0]
	p.skull = u.GUID
	// The open-world mob is no instance boss: a pull the death interrupted must not judge this fight by its boss.
	p.bossRun = false
	// The instance's group is not this fight's: no end of it may count that pack fought.
	p.pack = -1
	p.rec.PullStart(p.now(), PullRecord{Leg: p.legName(), Group: -1, Entries: []uint32{u.Entry}, Mobs: 1})
	if len(p.cfg.Bots) > 0 {
		if !p.order(ctx, p.cfg.Bots[0], u.GUID) {
			p.restoreOutsidePull(saved)
			return false
		}
	}
	started := p.now()
	next := p.fight(ctx, true)
	took := p.now().Sub(started)
	p.restoreOutsidePull(saved)
	switch next {
	case "":
		return false
	case StateDeadWait:
		p.stop("revive walk: leader died")
		return false
	}
	if !p.aliveElseStop() {
		return false
	}
	p.countOutsideFight(took)
	return true
}

// countOutsideFight counts one walk-back fight against PlayReviveFights when it went badly: the leader ended it below
// PlayReviveFightHP of its health, or it lasted past PlayReviveFightTime. A quick win above both bars does not count,
// and neither does a bar the roster cannot read (the fight's length alone decides then). The bars are sampled here, as
// the fight's end, not after a stats round trip (regeneration would move them); selfMember prefers the model's own
// health for the leader. A counted fight restarts the walked-route odometer.
func (p *playRun) countOutsideFight(took time.Duration) {
	bad := took > PlayReviveFightTime
	row := map[string]any{"fight": p.reviveFights, "took_ms": took.Milliseconds()}
	if m, ok := p.selfMember(); ok && m.MaxHP > 0 {
		row["hp"], row["max_hp"] = m.HP, m.MaxHP
		if m.HP*100 < m.MaxHP*PlayReviveFightHP {
			bad = true
		}
	}
	if !bad {
		return
	}
	p.reviveFightsCounted++
	p.reviveWalkYd = 0
	row["counted"] = p.reviveFightsCounted
	p.rec.Event(p.now(), "revive_fight_counted", row)
}

// reviveWalkRearm forgives the walk's counted fights once the leader has walked PlayReviveFightRearm yards of its
// recovery route since the last counted fight: a walk that made that much ground is not the walk the mobs pinned, so
// the cap re-arms and the next bad fight is the first of a new count. The odometer counts the route the walk covers
// (the plan's points, the navmesh legs between them, and the hop a fight's resume adds), not a straight line to the
// portal: a route that curves away before it comes back still earns its progress.
func (p *playRun) reviveWalkRearm() {
	if p.reviveWalkYd < PlayReviveFightRearm {
		return
	}
	p.reviveFightsCounted, p.reviveWalkYd = 0, 0
}

// walkWindow narrows a walk's context to the recovery's own deadline (and this step's five minutes when the caller has
// none), so a blocked walker is cancelled there and never waited out. The returned cancel is always the caller's to
// call.
func (p *playRun) walkWindow(ctx context.Context, until time.Time) (context.Context, context.CancelFunc) {
	if until.IsZero() {
		until = p.now().Add(ghostReclaimWait)
	}
	return p.deadlineWindow(ctx, until)
}

// deadlineWindow narrows a walk's context to the recovery's deadline; a zero deadline leaves the walk's own limits in
// charge. The returned cancel is always the caller's to call.
func (p *playRun) deadlineWindow(ctx context.Context, until time.Time) (context.Context, context.CancelFunc) {
	if until.IsZero() {
		return context.WithCancel(ctx)
	}
	left := until.Sub(p.now())
	if left <= 0 {
		left = time.Millisecond
	}
	return context.WithTimeout(ctx, left)
}

// recoveryLeft is the time left to the recovery's deadline: zero when the caller has no deadline of its own.
func (p *playRun) recoveryLeft(until time.Time) time.Duration {
	if until.IsZero() {
		return 0
	}
	return until.Sub(p.now())
}

// recoveryOver reports whether the recovery's deadline has passed; a zero deadline never has.
func (p *playRun) recoveryOver(until time.Time) bool {
	return !until.IsZero() && !p.now().Before(until)
}

const (
	// ghostRaiseGrace is how long the run lets the server's own arrival resurrection land once the worldport is done:
	// the raise follows the add-to-map, so a character that is alive one poll later owes nothing to the corpse run.
	ghostRaiseGrace = 3 * time.Second
	// ghostReclaimWait bounds the corpse walk and the reclaim once the ghost stands inside the instance: the server's
	// reclaim delay is at most 120 s (SMSG_CORPSE_RECLAIM_DELAY's table) and a delay it announces again restarts after
	// it, so an early or refused reclaim is asked again on the next poll instead of ending the run. Only this budget
	// ends the wait — the live full wipe stood a ghost for its whole revive wait with no reclaim line at all.
	ghostReclaimWait = 5 * time.Minute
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
// partial route is walked to its end and the walk replanned from where it stopped; a partial route whose end stands in
// the portal's reach is an arrival (the entrance trigger does the rest); each other try must gain ghostGainYd on the
// portal, or the run stops recover:path.
func (p *playRun) ghostWalk(ctx context.Context, to Vec3) bool {
	p.refreshSelf()
	failed := func(kind string, points int) bool {
		return p.ghostPathFailed(to, kind, false, points)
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
			return failed(string(route.Kind), len(route.Points))
		}
		for _, seg := range SplitRoute(route.Points, PlaySegmentYd) {
			if err := p.ports.Walker.Walk(ctx, seg); err != nil {
				p.playerErr(err, "recover")
				return false
			}
		}
		p.refreshSelf()
		if route.Kind == navmesh.RouteComplete || dist3(p.self, to) <= p.walkReach(to) {
			return true
		}
		if left-dist3(p.self, to) < ghostGainYd || try >= ghostTries {
			return failed(string(route.Kind), len(route.Points))
		}
	}
}

// walkAliveOutside walks an alive character to one point of the portal map after a release: the navmesh route cut into
// segments, with no party polling, no avoid box and no pull, as ghostWalk does. The navmesh only routes to the mesh's
// edge, so a partial route is walked to its end and the walk replanned from where it stopped, with the same bound and
// gain rule as the ghost walk; an end in the portal's reach is an arrival, and any other end stops the run recover:path,
// for an alive character cannot take the entrance from where the mesh stopped.
func (p *playRun) walkAliveOutside(ctx context.Context, to Vec3) bool {
	p.refreshSelf()
	failed := func(kind string, points int) bool {
		return p.ghostPathFailed(to, kind, true, points)
	}
	for try := 1; ; try++ {
		if !p.aliveElseStop() {
			return false
		}
		from := p.self
		left := dist3(from, to)
		route, err := p.ports.Walker.Path(from, to)
		if err != nil {
			p.playerErr(err, "recover")
			return false
		}
		if route.Kind == navmesh.RouteNone {
			return failed(string(route.Kind), len(route.Points))
		}
		for _, seg := range SplitRoute(route.Points, PlaySegmentYd) {
			// A hostile on the party stops the walk for a fight: the open-world road is never walked through.
			if !p.outsideClear(ctx) {
				return false
			}
			// The fight can move the leader off the segment's line: the walk resumes from the hop nearest where it now
			// stands, not from the segment's old start.
			p.refreshSelf()
			seg = resumeSegment(seg, p.self)
			from := p.self
			err := p.ports.Walker.Walk(ctx, seg)
			if !p.aliveElseStop() {
				return false // a leader killed on the walk back stops before the walk's own error is read
			}
			if err != nil {
				p.playerErr(err, "recover")
				return false
			}
			// The ground the character covered is the cap's progress: a route that curves away from the portal still
			// earned it, and a hop the walker skipped earns nothing.
			p.refreshSelf()
			p.reviveWalkYd += dist3(from, p.self)
			if !p.outsideClear(ctx) {
				return false
			}
		}
		p.refreshSelf()
		if route.Kind == navmesh.RouteComplete || dist3(p.self, to) <= p.walkReach(to) {
			return true
		}
		if left-dist3(p.self, to) < ghostGainYd || try >= ghostTries {
			return failed(string(route.Kind), len(route.Points))
		}
	}
}

// resumeSegment trims a walk segment's leading hops to the one nearest the leader after a fight (or any other move
// off the segment's line): the segment is walked from where the leader now stands, to the nearest hop, and on from
// there, instead of walking back to the segment's old start. A leader still at the segment's first hop walks it
// unchanged.
func resumeSegment(seg [][3]float32, at Vec3) [][3]float32 {
	if len(seg) == 0 || dist3(at, Vec3(seg[0])) <= PlayArriveYd {
		return seg
	}
	near := 0
	for i := 1; i < len(seg); i++ {
		// Ties take the later hop: a leader that stands between two hops walks on, not back.
		if dist3(Vec3(seg[i]), at) <= dist3(Vec3(seg[near]), at) {
			near = i
		}
	}
	out := make([][3]float32, 0, len(seg)-near+1)
	out = append(out, [3]float32{float32(at[0]), float32(at[1]), float32(at[2])})
	return append(out, seg[near:]...)
}

// ghostPathFailed writes the recovery's failure and stops the run: where it stood, where it was going, how far it came
// up short, whether the character was alive, and how many points the route carried.
func (p *playRun) ghostPathFailed(to Vec3, kind string, alive bool, points int) bool {
	p.rec.Event(p.now(), "ghost_path_failed", map[string]any{
		"from": p.self, "to": to, "left_yd": dist3(p.self, to), "kind": kind, "alive": alive, "route_points": points,
	})
	p.stop("recover:path")
	return false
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
// regroup; then the character's ghost walk, the module's raise for every dead bot (retried while its refusal can pass;
// the release and corpse-run whispers are the fallback), and the wait until all five stand together alive within
// 40 yd, at most 10 min. A recovery that cannot finish ends the run (§3.10).
func (p *playRun) wipe(ctx context.Context) string {
	started := p.now()
	deadline := started.Add(p.lim.Recover)
	p.recoverUntil = deadline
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
		if !p.ghostRunRetry(ctx, deadline) {
			return ""
		}
	}
	// A bot down with the healer alive is the module's own raise, not a rescue: the run waits BotRez, while the
	// party is out of combat, for the down bots to stand up. Whatever is still down is the raise ladder's below.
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
	// A dead bot whose leader is alive in the instance is raised by the module's own command and brought to the
	// leader: a commanded bot inside a dungeon waits at its body, so the release whispers would leave it a ghost that
	// cannot run back there (2026-12-06, try 2). The raise is tried in the wait loop below and retried while a
	// refusal can still pass (the party in combat, the raise stamp's cooldown): a single refusal is not the member's
	// end. The release and corpse-run whispers are the fallback for a raise the module will not take at all.
	raise := newRaiseWait()
	followed := map[string]bool{}
	followedAt := map[string]time.Time{}
	summoner := newSummonWaiter()
	lastWait := started
	statsAt := time.Time{}
	statsErr := false
	dumped := false
	for {
		waiting := p.recoverPending()
		if len(waiting) == 0 && !p.raidWatching(&raise) {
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
		// A dead member is raised here, and a refusal that can pass is tried again on the summons' own spacing: the
		// party in combat is waited out, the raise stamp's cooldown is waited for, and a `here` the summon stamp
		// refuses is retried without it (the bot is then fetched by the live-bot follow/summon path below).
		if now := p.now(); !p.raiseDownBots(ctx, &raise, now) {
			return ""
		}
		// The whispers are the raise's fallback, and only for what it refused: a member whose raise came through
		// must never be whispered down from a roster that has not caught up yet.
		if !p.whisperSpentRaises(ctx, &raise) {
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
		// A live member still outside is fetched while the dead ones are still being raised: the recovery must not
		// leave a live bot on another map for ten minutes because a dead member's raise never came.
		if live := p.liveFarBots(PlayRecoverYd); len(live) > 0 {
			now := p.now()
			for _, name := range live {
				if !followed[name] {
					if _, err := p.follow(ctx, name); p.fatal(err) {
						return ""
					}
					followed[name] = true
					followedAt[name] = now
					continue
				}
				// A live member on the leader's own map can walk to it: the follow gets the regroup path's own
				// window (the summon's SummonAt, 90 s) before the recovery summons it. A member on another map
				// cannot walk across and is summoned at once.
				if now.Sub(followedAt[name]) < p.lim.SummonAt && p.walksHome(name) {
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

// reviveBot raises one dead member of the party with the module's own `.bot revive <bot> [here]`, the command for a
// commanded bot whose body waits inside an instance. The line goes through the run's send gate like every other line
// (D-3); the Owner call is the channel that carries it. A refusal is the module's answer — the raise ladder decides
// whether it is tried again — and any other error ends the run.
func (p *playRun) reviveBot(ctx context.Context, name string, here bool) (botcmd.Reply, error) {
	arg := ""
	if here {
		arg = "here"
	}
	line, err := botcmd.Line(botcmd.VerbRevive, name, arg)
	if err != nil {
		p.stop("revive")
		return botcmd.Reply{}, err
	}
	if err := p.sendLine(line); err != nil {
		p.stop("revive")
		return botcmd.Reply{}, err
	}
	rep, err := p.ports.Owner.Revive(ctx, name, here)
	switch {
	case err == nil:
		p.rec.Event(p.now(), "bot_revive", map[string]any{"bot": p.slot(name), "here": here})
	case errors.Is(err, botcmd.ErrRefused):
		p.rec.Event(p.now(), "bot_revive_refused", map[string]any{"bot": p.slot(name), "code": rep.Code})
	case errors.Is(err, botcmd.ErrNoReply):
		// The module's answer never came: the line may or may not have been read, so the raise ladder asks again on
		// its own spacing, behind the send gate, instead of resending inside the port.
		p.rec.Event(p.now(), "bot_revive_noreply", map[string]any{"bot": p.slot(name), "here": here})
	default:
		// Not a refusal and not a lost link: say why before the run stops, so a `revive` stop carries its cause.
		p.rec.Event(p.now(), "bot_revive_error", map[string]any{"bot": p.slot(name), "here": here, "error": err.Error()})
		p.playerErr(err, "revive")
	}
	return rep, err
}

// raiseTries is how many times a raise the module refuses as teleporting or requester-dead is attempted before it is
// spent (the summons' spacing between them).
const raiseTries = 3

// raiseWait tracks the recovery's raise retries: one dead member's ladder from its first `refused` answer to the
// raise that takes or the refusal it cannot pass, and the whisper fallback's progress when it cannot.
type raiseWait struct {
	// stage is the member's raise: 0 untried, 1 retrying, 2 raised or spent. raised is a raise the module took;
	// refused whether it refused one (the whisper fallback's set); noHere whether `here` was dropped.
	stage   map[string]int
	raised  map[string]bool
	refused map[string]bool
	noHere  map[string]bool
	// retryAt is when the next attempt may go, combatUntil the window an in-combat refusal is waited out in, and tries
	// counts the refusals of a raise the module may pass in a moment (teleporting, requester-dead).
	retryAt     map[string]time.Time
	combatUntil map[string]time.Time
	tries       map[string]int
	// A raid's raise is watched (raisedAt, deaths, downReads: play_revive.go): a bot that stands down again inside its
	// watch has its ladder armed once more.
	raisedAt  map[string]time.Time
	deaths    map[string]int
	downReads map[string]int
	up        map[string]bool
	confirmed map[string]bool
	// released and corpsed are the whisper fallback's two words, releasedAt when the first went out.
	released   map[string]bool
	releasedAt map[string]time.Time
	corpsed    map[string]bool
	// askedAt is when a member's fresh stats were asked for the whisper check that waits on them; cleared is a member
	// a fresh read showed up, which no whisper is ever sent to.
	askedAt map[string]time.Time
	cleared map[string]bool
}

func newRaiseWait() raiseWait {
	return raiseWait{
		stage: map[string]int{}, raised: map[string]bool{}, refused: map[string]bool{}, noHere: map[string]bool{},
		retryAt: map[string]time.Time{}, combatUntil: map[string]time.Time{}, tries: map[string]int{},
		raisedAt: map[string]time.Time{}, deaths: map[string]int{}, downReads: map[string]int{}, up: map[string]bool{}, confirmed: map[string]bool{},
		released: map[string]bool{}, releasedAt: map[string]time.Time{}, corpsed: map[string]bool{},
		askedAt: map[string]time.Time{}, cleared: map[string]bool{},
	}
}

// spent reports a raise the module will not take: the member is left to the whisper fallback.
func (w *raiseWait) spent(name string) bool { return w.stage[name] >= 2 && !w.raised[name] }

// step attempts or advances one raise retry for name. A refusal that can pass is retried on the summons' own spacing
// (summonRetryEvery), an in-combat one only after the fight (or the fight's window), an on-cooldown `here` is retried
// WITHOUT `here` at once — the summon stamp refuses the destination, not the raise — and a raise stamp's own cooldown
// is waited out like a summon's. teleporting and requester-dead get raiseTries attempts in all, then the raise is
// spent; every other refusal, in-run included (a permission verdict no retry passes), spends it at once. It reports
// false only when the run stopped.
func (w *raiseWait) step(p *playRun, ctx context.Context, name string, now time.Time) bool {
	if w.stage[name] >= 2 {
		return true
	}
	if until := w.retryAt[name]; !until.IsZero() {
		if now.Before(until) {
			return true
		}
		w.retryAt[name] = time.Time{}
	}
	if until := w.combatUntil[name]; !until.IsZero() && p.inCombat() {
		if !now.Before(until) {
			w.stage[name] = 2
			return true
		}
		// The party is still fighting: the raise can only be refused, so spare the command channel.
		w.retryAt[name] = now.Add(summonRetryEvery)
		return true
	}
	here := !w.noHere[name]
	if p.cfg.Raid != nil {
		// A raid's line goes out paced, and the ground is the last thing read before it (play_revive.go): a pack that
		// walked in during the pace, a leader that died or a recovery whose deadline passed sends nothing.
		send, ok := p.raidLineReady(ctx, w, name, here)
		if !ok {
			return false
		}
		if !send {
			return true
		}
	}
	rep, err := p.reviveBot(ctx, name, here)
	now = p.now() // the wait for the reply, the pace and a ground wait are part of this raise's own time
	if err != nil && !errors.Is(err, botcmd.ErrRefused) && !errors.Is(err, botcmd.ErrNoReply) {
		return false
	}
	switch {
	case errors.Is(err, botcmd.ErrNoReply):
		w.tries[name]++
		if w.tries[name] >= raiseTries {
			w.stage[name] = 2
			if p.cfg.Raid == nil {
				w.refused[name] = true // the party's whisper fallback takes a raise the module never answered
			}
			return true
		}
		w.stage[name] = 1
		w.retryAt[name] = now.Add(summonRetryEvery)
	case err == nil:
		w.stage[name] = 2
		w.raised[name] = true
		if at := w.raisedAt[name]; at.IsZero() || !now.Before(at.Add(reviveWatch)) {
			w.raisedAt[name] = now // a re-raise inside the watch does not extend it
		}
	case errors.Is(err, botcmd.ErrRefused):
		w.refused[name] = true
		switch rep.Code {
		case "in-combat":
			if w.combatUntil[name].IsZero() {
				w.combatUntil[name] = now.Add(p.lim.Fight)
				p.rec.Event(now, "bot_revive_combat", map[string]any{"bot": p.slot(name), "wait_seconds": p.lim.Fight.Seconds()})
			}
			if !now.Before(w.combatUntil[name]) {
				w.stage[name] = 2
				return true
			}
			w.stage[name] = 1
			w.retryAt[name] = now.Add(summonRetryEvery)
		case "on-cooldown":
			if !here {
				w.stage[name] = 1
				w.retryAt[name] = now.Add(p.lim.SummonWait)
				p.rec.Event(now, "bot_revive_cooldown", map[string]any{"bot": p.slot(name), "wait_seconds": p.lim.SummonWait.Seconds()})
				return true
			}
			// The summon stamp refused `here` (the bot was brought or raised here moments ago): the raise itself
			// may still stand, so the retry drops it and the live-bot follow/summon path fetches the bot it left.
			w.noHere[name] = true
			w.stage[name] = 1
			w.retryAt[name] = now
			p.rec.Event(now, "bot_revive_no_here", map[string]any{"bot": p.slot(name), "reply": rep.Text})
		case botcmd.ReviveInFlight, botcmd.ReviveBattleground:
			// The destination's own refusal (the leader rides a taxi or stands in a battleground): the raise itself
			// may still stand, so it is asked once more without `here`, as the summon stamp's refusal is.
			if !here {
				w.stage[name] = 2
				return true
			}
			w.noHere[name] = true
			w.stage[name] = 1
			w.retryAt[name] = now
			p.rec.Event(now, "bot_revive_no_here", map[string]any{"bot": p.slot(name), "reply": rep.Text})
		case botcmd.ReviveNotDead:
			if p.cfg.Raid != nil && w.deaths[name] > 0 && p.raidStaleRow(ctx, w, name, now) {
				return true
			}
			w.stage[name] = 2
		case "teleporting", "requester-dead":
			w.tries[name]++
			if w.tries[name] >= raiseTries {
				w.stage[name] = 2
				return true
			}
			w.stage[name] = 1
			w.retryAt[name] = now.Add(summonRetryEvery)
		default:
			// in-run is the module's permission verdict on a bot a .tb run drives: no retry passes it.
			w.stage[name] = 2
		}
	}
	return true
}

// raiseDownBots attempts or advances one raise for every bot the roster still shows down.
func (p *playRun) raiseDownBots(ctx context.Context, w *raiseWait, now time.Time) bool {
	if p.cfg.Raid != nil && !p.rearmRaised(ctx, w, now) {
		return false // a raid's watch: a bot that fell again is armed once more, or the loop stops the run
	}
	for _, name := range p.downBots() {
		if !w.step(p, ctx, name, now) {
			return false
		}
	}
	return true
}

// whisperSpentRaises is the raise's fallback: a member whose raise the module refused, whose raise is spent, and that
// a fresh roster read still shows down gets the two whisper words of the module's chat grammar, `release` then
// `corpse run` CorpseWord apart. A raise that came through is never whispered: a lagging roster must not make a
// raised bot a ghost.
func (p *playRun) whisperSpentRaises(ctx context.Context, w *raiseWait) bool {
	if p.cfg.Raid != nil {
		return true // a raid has no corpse-run whispers: a raise the module will not take is left to the deadline
	}
	now := p.now()
	for _, name := range p.members() {
		if !w.spent(name) || !w.refused[name] || w.cleared[name] {
			continue
		}
		switch {
		case !w.released[name]:
			down, ready, ok := p.freshDown(ctx, w, name, now)
			if !ok {
				return false
			}
			if !ready {
				continue
			}
			if !down {
				w.cleared[name] = true
				continue
			}
			if !p.whisper(ctx, name, botcmd.WhisperRelease) {
				return false
			}
			w.released[name] = true
			w.releasedAt[name] = now
		case !w.corpsed[name] && !now.Before(w.releasedAt[name].Add(p.lim.CorpseWord)):
			down, ready, ok := p.freshDown(ctx, w, name, now)
			if !ok {
				return false
			}
			if !ready {
				continue
			}
			w.corpsed[name] = true
			if !down {
				continue
			}
			if !p.whisper(ctx, name, botcmd.WhisperCorpseRun) {
				return false
			}
		}
	}
	return true
}

// freshDown is the whisper check's roster read for one member: the member's stats are asked for first, and the read
// is taken once the answer has had recoverRefreshEvery to arrive (ready false while that wait runs). ok is false only
// when the run stopped on a lost link.
func (p *playRun) freshDown(ctx context.Context, w *raiseWait, name string, now time.Time) (down, ready, ok bool) {
	asked, pending := w.askedAt[name]
	if !pending {
		if m, found := findMember(p.roster(), name); found && !m.GUID.IsZero() {
			if err := p.ports.Group.RequestStats(ctx, []wire.GUID{m.GUID}); err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
					return false, false, false
				}
				p.rec.Event(now, "revive_stats_error", map[string]any{"bot": p.slot(name), "error": err.Error()})
			}
		}
		w.askedAt[name] = now
		return false, false, true
	}
	if now.Sub(asked) < recoverRefreshEvery {
		return false, false, true
	}
	delete(w.askedAt, name)
	m, found := findMember(p.roster(), name)
	return !found || m.Dead || m.Ghost, true, true
}

// walksHome says whether a live member stands on the leader's map and can walk to it: the recovery's follow gets the
// regroup path's window for such a member before it summons it.
func (p *playRun) walksHome(name string) bool {
	m, ok := findMember(p.roster(), name)
	return ok && m.Online && !m.Dead && !m.Ghost && m.Map == p.selfMap
}

// liveFarBots are the bots of the recovery's far set that are not down: the recovery fetches those while the dead
// members are still the raise's business.
func (p *playRun) liveFarBots(yd float64) []string {
	down := map[string]bool{}
	for _, name := range p.downBots() {
		down[strings.ToLower(name)] = true
	}
	var out []string
	for _, name := range p.farBots(yd) {
		if !down[strings.ToLower(name)] {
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
