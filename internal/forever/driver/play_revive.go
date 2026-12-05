package driver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/botcmd"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

// The player's own wipe recovery: `.bot revive <bot> here` raises a down bot with full health and mana at once, and
// brings it over. A raid wipe is recovered with it (the raid slice has no corpse run); a five-bot party keeps its own
// corpse-run recovery. The command is chat, so the lines are paced like any other packet (#284) and a refusal the
// module can answer is waited out, not retried in a burst.

const (
	// revivePerSecond caps how many revive lines one recovery sends: a chat command is a packet to the core, and the
	// core throttles them like any other line.
	revivePerSecond = 4
	// reviveRetry is how long a raise refused in combat, with the caller dead, or mid-teleport waits before it is
	// asked again.
	reviveRetry = 2 * time.Second
	// reviveWatch is how long a raised bot's first 30 s are watched: a bot that dies again inside it is raised again,
	// because a raise next to a live pack is a raise that does not hold (#358).
	reviveWatch = 30 * time.Second
	// reviveExtraRaises is how many more times one bot is raised inside its watch: after the third death the
	// recovery stops instead of raising it into the same pack for ever.
	reviveExtraRaises = 2
	// reviveSafeYd is how clear of every live hostile a revive spot must be: the raise brings the bot next to the
	// leader, so the leader's own ground is the bot's (40 yd).
	reviveSafeYd = 40.0
	// reviveRouteYd is how far a candidate's navmesh route must stay from every live hostile: a walk that passes a
	// live pack drags it along, and the raise that follows is lost (20 yd).
	reviveRouteYd = 20.0
	// reviveLeaveYd is the stretch of a walk that is not checked against a pack: a leader standing inside one has to
	// leave it somehow, and that first stretch is where it stands (10 yd).
	reviveLeaveYd = 10.0
	// reviveSpotYd is how far back the recovery walks for a cleared plan point: further than this is not a spot the
	// wipe recovery walks to (120 yd).
	reviveSpotYd = 120.0
	// reviveSpotWait is how long a recovery waits for the pack to reset or evade before it takes the best spot it
	// has (120 s).
	reviveSpotWait = 120 * time.Second
	// reviveSpotKeep is how many cleared plan points the run remembers for a wipe's raise.
	reviveSpotKeep = 8
	// reviveDownPolls is how many consecutive watch polls must read a raised bot down before it counts as a death: a
	// roster row one push behind the raise is not a bot that fell again.
	reviveDownPolls = 2
)

// reviveTarget is one bot the recovery raises: its next attempt's time, whether that attempt leaves `here` off (the
// raise at the corpse, after the destination refused), when its last raise succeeded (zero before it), how many times
// the watch saw it die again, whether the module said it was up (a stale roster row is then no death), and whether it
// is finished.
type reviveTarget struct {
	name      string
	due       time.Time
	inPlace   bool
	raisedAt  time.Time
	watchEnd  time.Time
	downReads int
	deaths    int
	up        bool
	done      bool
}

// reviveHereCode reports whether a code can come from the `here` destination check, which `.bot revive` shares with
// `.bot summon` (the caller's own side and the summon wait). Such a refusal is asked once more without `here`: the
// raise itself may still work where the bot stands.
func reviveHereCode(code string) bool {
	switch code {
	case botcmd.ReviveRequesterDead, botcmd.ReviveBattleground, botcmd.ReviveTeleporting,
		botcmd.ReviveInFlight, botcmd.ReviveWait:
		return true
	}
	return false
}

// reviveBots raises every name with `.bot revive <bot> here`, at most revivePerSecond lines a second, and follows each
// refusal until it is final or the recovery's deadline passes. Every line re-reads the leader's ground and the pack
// first: a hostile inside reviveSafeYd sends the recovery back to reviveSafeSpot, never a raise. An in-combat,
// requester-dead or teleporting refusal is asked again after reviveRetry; a wait after the seconds it names; off,
// hardcore, the battleground and the rest are left to the deadline, as the recovery did before the module had a raise.
// A raised bot is watched for reviveWatch: a bot that dies again inside it is raised again, at most reviveExtraRaises
// times, and its next death stops the recovery with `revive loop: <bot> died <n> times` (#358). It reports whether the
// run may go on.
func (p *playRun) reviveBots(ctx context.Context, names []string, deadline time.Time) bool {
	waiting := make([]reviveTarget, 0, len(names))
	for _, name := range names {
		waiting = append(waiting, reviveTarget{name: name, due: p.now()})
	}
	window, sent := p.now(), 0
	for {
		pending := waiting[:0]
		for _, t := range waiting {
			if !t.done {
				pending = append(pending, t)
			}
		}
		waiting = pending
		if len(waiting) == 0 {
			return true
		}
		if p.timeUp() {
			p.stop("time")
			return false
		}
		now := p.now()
		if !now.Before(deadline) {
			return true // the recovery's own deadline decides what a final refusal left down
		}
		// A raise's watch is over with nothing to answer for: the bot stood up and stayed up. The window runs from
		// the raise itself, so a re-raise queued inside it does not extend it; a raise still pending is not cut off.
		closed := false
		for i := range waiting {
			if t := &waiting[i]; !t.watchEnd.IsZero() && !t.raisedAt.IsZero() && !now.Before(t.watchEnd) {
				t.done, closed = true, true
			}
		}
		if closed {
			continue
		}
		next := 0
		for i := 1; i < len(waiting); i++ {
			if waiting[i].due.Before(waiting[next].due) {
				next = i
			}
		}
		t := &waiting[next]
		if now.Before(t.due) {
			d := min(t.due.Sub(now), p.lim.Poll)
			if !p.sleep(ctx, d) {
				return false
			}
			continue
		}
		if !t.raisedAt.IsZero() {
			// The bot was raised: a roster row that is still dead may be one push behind, so it is read, not trusted
			// as a death on its first poll; the watch reads it again until the window closes.
			if !p.downNamed(t.name) {
				t.up, t.downReads, t.due = false, 0, now.Add(p.lim.Poll)
				continue
			}
			if t.up {
				// The module answered `not dead` after a dead row: the row is a stale push, not another death.
				t.downReads, t.due = 0, now.Add(p.lim.Poll)
				continue
			}
			t.downReads++
			if t.downReads < reviveDownPolls {
				t.due = now.Add(p.lim.Poll)
				continue
			}
			t.downReads = 0
			t.deaths++
			if t.deaths > reviveExtraRaises {
				p.rec.Event(now, "revive_loop", map[string]any{"bot": p.slot(t.name), "deaths": t.deaths})
				p.stop(fmt.Sprintf("revive loop: %s died %d times", p.slot(t.name), t.deaths))
				return false
			}
			// Raise it again at the same safe spot: the recovery's own here-line, paced with every other.
			t.raisedAt, t.due = time.Time{}, now
			continue
		}
		if now.Sub(window) >= time.Second {
			window, sent = now, 0
		}
		if sent >= revivePerSecond {
			if !p.sleep(ctx, window.Add(time.Second).Sub(now)) {
				return false
			}
			continue
		}
		// The ground was read before the first line, but a pack can walk onto it between the raises, the retries
		// and the watch: every line is sent only from ground that is clear right now, by a leader still alive and
		// standing on the instance's own map (`here` would otherwise raise the bot outside).
		p.refreshSelf()
		if p.ports.Player.Phase() != PhaseAlive {
			p.stop("revive walk: leader died")
			return false
		}
		if p.selfMap != p.route.Map {
			p.stop("recover")
			return false
		}
		if near := p.reviveNearestYd(p.self, p.ports.World.Units()); near <= reviveSafeYd {
			if !p.reviveSafeSpot(ctx, deadline) {
				return false
			}
			continue
		}
		sent++
		here := !t.inPlace
		r, err := p.reviveOne(ctx, t.name, here)
		if errors.Is(err, botcmd.ErrNoReply) {
			// The module's answer never came: the line may or may not have been read, so the next attempt is asked
			// by the driver, behind the ground check and the pacing, not resent inside the port.
			t.due = p.now().Add(reviveRetry)
			continue
		}
		if err != nil && !errors.Is(err, botcmd.ErrRefused) {
			if p.fatal(err) {
				return false
			}
			t.done = true
			continue
		}
		now = p.now()
		if r.OK {
			t.raisedAt, t.watchEnd, t.downReads, t.due = now, now.Add(reviveWatch), 0, now.Add(p.lim.Poll)
			p.rec.Event(now, "bot_revive", map[string]any{"bot": p.slot(t.name), "result": "ok", "code": ""})
			continue
		}
		p.rec.Event(now, "bot_revive", map[string]any{"bot": p.slot(t.name), "result": "refused", "code": r.Code})
		if here && reviveHereCode(r.Code) {
			// The destination's refusal is not the raise's: ask once more at the corpse, and let the recovery's
			// follow/summon ladder bring the bot over.
			t.inPlace, t.due = true, now
			continue
		}
		switch r.Code {
		case botcmd.ReviveInCombat, botcmd.ReviveRequesterDead, botcmd.ReviveTeleporting:
			t.due = now.Add(reviveRetry)
		case botcmd.ReviveWait:
			wait, ok := botcmd.WaitLeft(r.Text)
			if !ok || wait <= 0 {
				wait = reviveRetry
			}
			t.due = now.Add(wait)
		case botcmd.ReviveNotDead:
			// A watch's re-raise that finds the bot up means the roster was a push behind, not that it died: the
			// dead rows are stale, the death count clears, the member is asked for fresh, and the watch runs out from
			// the raise it already had.
			if t.deaths > 0 {
				if m, ok := findMember(p.roster(), t.name); ok && !m.GUID.IsZero() {
					if err := p.ports.Group.RequestStats(ctx, []wire.GUID{m.GUID}); errors.Is(err, ErrLinkLost) {
						p.linkLost()
						return false
					}
				}
				t.raisedAt, t.up, t.downReads, t.deaths, t.due = now, true, 0, 0, now.Add(p.lim.Poll)
				continue
			}
			t.done = true
		default:
			t.done = true
		}
	}
}

// downNamed reports whether one bot stands down: dead, a ghost, or no longer in the roster.
func (p *playRun) downNamed(name string) bool {
	for _, n := range p.downBots() {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

// reviveSafeSpot moves the leader to cleared ground before a raise: a point of the run's own gathered or cleared
// stands, the plan's walked points or the entrance within reviveSpotYd, with no live hostile within reviveSafeYd and
// whose navmesh route does not pass within reviveRouteYd of one (the leader's own first reviveLeaveYd aside). With no
// such point it waits reviveSpotWait for the pack to reset or evade, standing on the farthest cleared point its route
// can reach without passing a pack, even when that point is not yet clear of reviveSafeYd. A raise never goes out with
// a live hostile inside reviveSafeYd: the deadline stops the recovery with `revive: no safe spot (<yd>)` instead. A
// leader that dies while the spot is waited for stops the recovery named `revive walk: leader died`. It records
// `revive_spot` and reports whether the run may go on.
func (p *playRun) reviveSafeSpot(ctx context.Context, deadline time.Time) bool {
	p.refreshSelf()
	waitUntil := p.now().Add(reviveSpotWait)
	if deadline.Before(waitUntil) {
		waitUntil = deadline
	}
	for {
		p.refreshSelf()
		if p.ports.Player.Phase() != PhaseAlive {
			// A raise needs a live requester; a dead leader's lines only reach the corpse's own raise.
			p.stop("revive walk: leader died")
			return false
		}
		units := p.ports.World.Units()
		if near := p.reviveNearestYd(p.self, units); near > reviveSafeYd {
			// Where the leader already stands is the raise's ground: no walk, no wait.
			p.reviveSpot(p.self, near)
			return true
		}
		if p.selfMap == p.route.Map {
			// A cleared point the route reaches without passing a live pack: the newest first.
			for _, g := range p.reviveGrounds(units) {
				if g.near <= reviveSafeYd {
					continue
				}
				reached, routeClear := p.reviveWalk(ctx, g.at, waitUntil)
				if p.stopReason != "" || p.stall != "" {
					return false
				}
				if !routeClear || !reached {
					continue
				}
				// The raise is at the leader's side, not at the planned point: read the ground under it again.
				p.refreshSelf()
				if land := p.reviveNearestYd(p.self, p.ports.World.Units()); land > reviveSafeYd {
					p.reviveSpot(p.self, land)
					return true
				}
				break // the pack followed the walk: wait it out below
			}
			if !p.now().Before(waitUntil) {
				break
			}
			// The pack resets or evades: wait on the farthest ground the route can reach, never inside the pack.
			p.reviveBackOff(ctx, waitUntil)
			if p.stopReason != "" || p.stall != "" {
				return false
			}
		} else if !p.now().Before(waitUntil) {
			// The leader is not on the plan's map: its own ground is the only spot this recovery can raise from.
			break
		}
		if p.timeUp() {
			p.stop("time")
			return false
		}
		if !p.sleep(ctx, p.lim.Poll) {
			return false
		}
	}
	// No spot stayed clear of the pack: never raise into it.
	p.refreshSelf()
	p.stop(fmt.Sprintf("revive: no safe spot (%.0f yd)", p.reviveNearestYd(p.self, p.ports.World.Units())))
	return false
}

// reviveGround is one point a wipe may raise from, with the distance to the nearest live hostile.
type reviveGround struct {
	at   Vec3
	near float64
}

// reviveGrounds is the cleared ground a wipe may raise from, in the order reviveCandidates gives it: within
// reviveSpotYd of the leader and outside the avoid box. The route is checked by the walk, not here.
func (p *playRun) reviveGrounds(units []Unit) []reviveGround {
	out := make([]reviveGround, 0, len(p.safePoints)+len(p.route.Legs)+2)
	for _, at := range p.reviveCandidates() {
		if dist3(p.self, at) > reviveSpotYd {
			continue
		}
		if _, bad := p.route.InAvoid(at); bad {
			continue
		}
		out = append(out, reviveGround{at: at, near: p.reviveNearestYd(at, units)})
	}
	return out
}

// reviveBackOff steps the waiting leader back to the farthest cleared point its route can reach without passing a live
// pack, even while that ground is not yet clear of reviveSafeYd: a wait spent inside the pack is what the raise must
// not do. A point whose route passes a pack, or that the walk does not reach (no route, an avoided one or a stalled
// partial route), is passed over for the next; every walk is bounded by until.
func (p *playRun) reviveBackOff(ctx context.Context, until time.Time) {
	p.refreshSelf()
	units := p.ports.World.Units()
	here := p.reviveNearestYd(p.self, units)
	grounds := p.reviveGrounds(units)
	sort.Slice(grounds, func(i, j int) bool { return grounds[i].near > grounds[j].near })
	for _, g := range grounds {
		if g.near <= here || dist3(p.self, g.at) <= PlayArriveYd {
			continue
		}
		reached, _ := p.reviveWalk(ctx, g.at, until)
		if p.stopReason != "" || p.stall != "" {
			return
		}
		if reached {
			return // the leader stands farther back: the wait goes on from its new ground
		}
	}
}

// reviveCandidates is the cleared ground a wipe may raise from, newest first: the stands the run gathered or cleared at,
// the plan's via points it already walked and the leg's start, the legs before it and the entrance.
func (p *playRun) reviveCandidates() []Vec3 {
	out := make([]Vec3, 0, len(p.safePoints)+len(p.route.Legs)+2)
	for i := len(p.safePoints) - 1; i >= 0; i-- {
		out = append(out, p.safePoints[i])
	}
	if leg := p.leg(); leg != nil {
		for i := min(p.walkAt, len(leg.Via)) - 1; i >= 0; i-- {
			out = append(out, leg.Via[i])
		}
		out = append(out, leg.Start)
	}
	for i := p.legIdx - 1; i >= 0; i-- {
		leg := p.route.Legs[i]
		out = append(out, leg.To, leg.Start)
	}
	out = append(out, p.route.Entrance)
	return reviveDedupe(out)
}

// reviveDedupe drops points that stand within reviveSpotNearYd of an earlier one: the plan repeats a leg's start at the
// previous leg's end.
func reviveDedupe(points []Vec3) []Vec3 {
	out := points[:0]
	for _, at := range points {
		dup := false
		for _, seen := range out {
			if dist3(seen, at) < reviveSpotNearYd {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, at)
		}
	}
	return out
}

// reviveSpotNearYd is how near two cleared points are one point for the walk back.
const reviveSpotNearYd = 5.0

// markSafe remembers ground the party stood on together and no fight was in: a gather's stand, a pull's clear. A wipe
// raises from the newest of them that is still clear of live hostiles.
func (p *playRun) markSafe(at Vec3) {
	if n := len(p.safePoints); n > 0 && dist3(p.safePoints[n-1], at) < reviveSpotNearYd {
		return
	}
	p.safePoints = append(p.safePoints, at)
	if len(p.safePoints) > reviveSpotKeep {
		p.safePoints = p.safePoints[len(p.safePoints)-reviveSpotKeep:]
	}
}

// reviveNearestYd is the distance to the nearest live hostile, and +Inf when the view holds none (clear ground).
func (p *playRun) reviveNearestYd(at Vec3, units []Unit) float64 {
	best := math.Inf(1)
	for _, u := range units {
		if !p.reviveHostile(u) {
			continue
		}
		if d := dist3(u.Pos, at); d < best {
			best = d
		}
	}
	return best
}

// reviveHostile says a unit is a live hostile the raise's ground and route must clear: not friendly, not a party pet
// (a hunter's pet follows its bot and is no pack), not a critter, and hostile by the core's own faction relation where
// the World can say it (notHostile is the pull's test). A unit whose faction the view does not know stays a candidate,
// as it does for a pull: the raise's clearance fails closed.
func (p *playRun) reviveHostile(u Unit) bool {
	if u.Dead || u.Friendly || u.Critter || p.partyOwned(u) {
		return false
	}
	return !p.notHostile(u)
}

// reviveWalk walks the leader to a cleared point on the recovery's own terms: the navmesh route is cut into segments,
// no party polling (the bots are down) and no pull, the remaining route read again against the live pack before every
// stretch (a pack that walks into it replans from where the leader stands), a partial route walked to its end and
// replanned (each try must gain ghostGainYd), and every step stays inside until. A route that passes within
// reviveRouteYd of a live hostile is not walked; a leader that dies on the way stops the recovery named
// `revive walk: leader died`. It reports whether the leader stands at to, and whether the route was clear at all: a
// blocked route is the point's, not the leader's, and the recovery tries the next cleared point.
func (p *playRun) reviveWalk(ctx context.Context, to Vec3, until time.Time) (reached, clear bool) {
	p.refreshSelf()
	if p.ports.Player.Phase() != PhaseAlive {
		p.stop("revive walk: leader died")
		return false, true
	}
	if dist3(p.self, to) <= PlayArriveYd {
		return true, true
	}
	for try := 1; ; try++ {
		if !p.now().Before(until) {
			return false, true
		}
		p.refreshSelf()
		if p.ports.Player.Phase() != PhaseAlive {
			p.stop("revive walk: leader died")
			return false, true
		}
		from, left := p.self, dist3(p.self, to)
		route, err := p.ports.Walker.Path(from, to)
		if err != nil {
			p.playerErr(err, "recover")
			return false, true
		}
		if route.Kind == navmesh.RouteNone {
			return false, true
		}
		if _, bad := p.route.InAvoidPath(route.Points); bad {
			return false, true
		}
		if !p.reviveRouteClear(route.Points, from, p.ports.World.Units()) {
			return false, false
		}
		pieces := SplitRoute(route.Points, PlaySegmentYd)
		blocked := false
		for i, seg := range pieces {
			if !p.now().Before(until) {
				return false, true
			}
			// A pack can walk into the rest of the route while the leader walks it: the remaining route is read
			// again before every stretch, and a route that is no longer clear is replanned from where it stands.
			p.refreshSelf()
			if !p.reviveRouteClear(reviveRemaining(pieces[i:]), from, p.ports.World.Units()) {
				blocked = true
				break
			}
			if err := p.ports.Walker.Walk(ctx, seg); err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
				} else {
					p.stop("walk")
				}
				return false, true
			}
			if p.ports.Player.Phase() != PhaseAlive {
				p.stop("revive walk: leader died")
				return false, true
			}
		}
		if blocked {
			continue // the next try replans from the leader's ground
		}
		p.refreshSelf()
		if route.Kind == navmesh.RouteComplete {
			return true, true
		}
		if left-dist3(p.self, to) < ghostGainYd || try >= ghostTries {
			return false, true
		}
	}
}

// reviveRemaining is the rest of a split route from one stretch on as one polyline: the pieces share their ends, and
// reviveRouteClear skips a zero-length segment.
func reviveRemaining(pieces [][]Vec3) []Vec3 {
	out := make([]Vec3, 0, 2*len(pieces)+2)
	for _, piece := range pieces {
		out = append(out, piece...)
	}
	return out
}

// reviveRouteClear reports whether a route keeps reviveRouteYd away from every live hostile after its own first
// reviveLeaveYd: the leader standing inside a pack still has to walk out of it, and nothing after that may pass one.
// Every stretch of the route is read, not only the navmesh's corners: a straight leg over a pack passes it. The pack
// the leader already stands in (a hostile inside reviveRouteYd of from) is walked out of, not through: every stretch,
// the first leave stretch included, keeps the distance the leader already holds to it (one yard of slack), so a
// route that closes in is not clear. The stretch distances are 3-D: a hostile above or below the route is not on it.
func (p *playRun) reviveRouteClear(points []Vec3, from Vec3, units []Unit) bool {
	if len(points) < 2 {
		// A lone point is a route of no length: its own ground still counts.
		for _, at := range points {
			if dist3(at, from) > reviveLeaveYd && p.reviveNearestYd(at, units) < reviveRouteYd {
				return false
			}
		}
		return true
	}
	walked := dist3(points[0], from)
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		seg := dist3(a, b)
		if seg <= 0 {
			continue
		}
		// The leader's own first reviveLeaveYd is where it stands; only the stretch past it is checked.
		skip := 0.0
		if walked < reviveLeaveYd {
			skip = math.Min(seg, reviveLeaveYd-walked)
		}
		walked += seg
		leave := skip >= seg // the whole segment is inside the leave stretch
		start := a
		if !leave && skip > 0 {
			t := skip / seg
			start = Vec3{
				a[0] + float32(t)*(b[0]-a[0]),
				a[1] + float32(t)*(b[1]-a[1]),
				a[2] + float32(t)*(b[2]-a[2]),
			}
		}
		for _, u := range units {
			if u.Dead || u.Friendly {
				continue
			}
			if held := dist3(from, u.Pos); held < reviveRouteYd {
				// The pack the leader stands in is walked out of, not through: no stretch of the route, the first
				// leave stretch included, comes closer to it than the leader already stands, one yard aside.
				if distToSegment3(u.Pos, a, b) < held-1 {
					return false
				}
				continue
			}
			if leave {
				continue
			}
			if distToSegment3(u.Pos, start, b) < reviveRouteYd {
				return false
			}
		}
	}
	return true
}

// reviveSpot records the ground a raise starts from: `revive_spot` in the trace and the summary's own line, with the
// nearest live hostile's yards (-1 when the view holds none).
func (p *playRun) reviveSpot(at Vec3, nearest float64) {
	near, yd := nearest, "none"
	if math.IsInf(near, 1) {
		near = -1
	} else {
		yd = fmt.Sprintf("%.0f yd", near)
	}
	p.rec.Event(p.now(), "revive_spot", map[string]any{
		"x": at[0], "y": at[1], "z": at[2], "nearest": near,
	})
	p.notes = append(p.notes, fmt.Sprintf("revive spot %.0f %.0f %.0f, nearest hostile %s", at[0], at[1], at[2], yd))
}

// reviveOne sends one raise line through the run's gate and asks the module: `.bot revive <bot>` or, with here,
// `.bot revive <bot> here`.
func (p *playRun) reviveOne(ctx context.Context, bot string, here bool) (botcmd.Reply, error) {
	if err := p.sendRevive(bot, here); err != nil {
		return botcmd.Reply{}, err
	}
	return p.ports.Owner.Revive(ctx, bot, here)
}
