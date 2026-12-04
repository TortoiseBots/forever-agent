package driver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/botcmd"
	"github.com/pjerra/forever-agent/internal/navmesh"
)

// The player's own wipe recovery: `.bot revive <bot> here` raises a down bot with full health and mana at once, and
// brings it over. A raid wipe is recovered with it (the raid slice has no corpse run), and a five-bot party falls back
// to it when the corpse-run whispers leave a bot down. The command is chat, so the lines are paced like any other
// packet (#284) and a refusal the module can answer is waited out, not retried in a burst.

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
// the watch saw it die again, and whether it is finished.
type reviveTarget struct {
	name      string
	due       time.Time
	inPlace   bool
	raisedAt  time.Time
	downReads int
	deaths    int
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
// refusal until it is final or the recovery's deadline passes. An in-combat, requester-dead or teleporting refusal is
// asked again after reviveRetry; a wait after the seconds it names; off, hardcore, the battleground and the rest are
// left to the deadline, as the recovery did before the module had a raise. A raised bot is watched for reviveWatch: a
// bot that dies again inside it is raised again, at most reviveExtraRaises times, and its next death stops the
// recovery with `revive loop: <bot> died <n> times` (#358). It reports whether the run may go on.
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
		// A raise's watch is over with nothing to answer for: the bot stood up and stayed up.
		closed := false
		for i := range waiting {
			if t := &waiting[i]; !t.raisedAt.IsZero() && now.Sub(t.raisedAt) >= reviveWatch {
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
		sent++
		here := !t.inPlace
		r, err := p.reviveOne(ctx, t.name, here)
		if err != nil && !errors.Is(err, botcmd.ErrRefused) {
			if p.fatal(err) {
				return false
			}
			t.done = true
			continue
		}
		now = p.now()
		if r.OK {
			t.raisedAt, t.downReads, t.due = now, 0, now.Add(p.lim.Poll)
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
			// watch goes on from the raise it already had.
			if t.deaths > 0 {
				// The bot is up: the watch goes on from this reading, not from a raise that never happened.
				t.raisedAt, t.downReads, t.due = now, 0, now.Add(p.lim.Poll)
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

// reviveSafeSpot moves the leader to cleared ground before a raise: the last cleared plan point (the run's own gathered
// or cleared stands, the plan's walked points, the entrance), or where it already stands, with no live hostile within
// reviveSafeYd and at most reviveSpotYd away. With no such spot it waits reviveSpotWait for the pack to reset or evade
// and looks again; after the wait it takes the spot farthest from every live hostile. It records `revive_spot` and
// reports whether the run may go on.
func (p *playRun) reviveSafeSpot(ctx context.Context, deadline time.Time) bool {
	p.refreshSelf()
	waitUntil := p.now().Add(reviveSpotWait)
	if deadline.Before(waitUntil) {
		waitUntil = deadline
	}
	best, bestNear := p.self, reviveNearestYd(p.self, p.ports.World.Units())
	for {
		p.refreshSelf()
		units := p.ports.World.Units()
		if p.selfMap != p.route.Map {
			// The leader is not on the plan's map: its own ground is the only spot this recovery can raise from.
			p.reviveSpot(p.self, reviveNearestYd(p.self, units))
			return true
		}
		// Where the leader already stands comes first: a leader clear of every pack needs no walk.
		if near := reviveNearestYd(p.self, units); near > reviveSafeYd {
			p.reviveSpot(p.self, near)
			return true
		}
		for _, at := range p.reviveCandidates() {
			if dist3(p.self, at) > reviveSpotYd {
				continue
			}
			if _, bad := p.route.InAvoid(at); bad {
				continue
			}
			near := reviveNearestYd(at, units)
			if near > bestNear {
				best, bestNear = at, near
			}
			if near <= reviveSafeYd {
				continue
			}
			if dist3(p.self, at) > PlayArriveYd && !p.reviveWalk(ctx, at) {
				if p.stopReason != "" || p.stall != "" {
					return false
				}
				p.refreshSelf()
				continue
			}
			// The raise is at the leader's side, not at the planned point: read the ground under it again.
			p.refreshSelf()
			if land := reviveNearestYd(p.self, p.ports.World.Units()); land > reviveSafeYd {
				p.reviveSpot(p.self, land)
				return true
			}
			units = p.ports.World.Units()
		}
		if !p.now().Before(waitUntil) {
			break
		}
		if p.timeUp() {
			p.stop("time")
			return false
		}
		// The pack resets or evades: look again at the same cleared points.
		if !p.sleep(ctx, p.lim.Poll) {
			return false
		}
	}
	// No cleared point stayed clear: the one farthest from a live hostile is what the recovery raises from.
	if dist3(p.self, best) > PlayArriveYd {
		if !p.reviveWalk(ctx, best) && (p.stopReason != "" || p.stall != "") {
			return false
		}
	}
	p.refreshSelf()
	p.reviveSpot(p.self, reviveNearestYd(p.self, p.ports.World.Units()))
	return p.stopReason == "" && p.stall == ""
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
func reviveNearestYd(at Vec3, units []Unit) float64 {
	best := math.Inf(1)
	for _, u := range units {
		if u.Dead || u.Friendly {
			continue
		}
		if d := dist3(u.Pos, at); d < best {
			best = d
		}
	}
	return best
}

// reviveWalk walks the leader to a cleared point on the recovery's own terms: the navmesh route cut into segments, no
// party polling (the bots are down) and no pull, a partial route walked to its end and replanned (each try must gain
// ghostGainYd). false is a walk that could not get there; a stop of the run's or the link's is set then.
func (p *playRun) reviveWalk(ctx context.Context, to Vec3) bool {
	p.refreshSelf()
	if dist3(p.self, to) <= PlayArriveYd {
		return true
	}
	for try := 1; ; try++ {
		p.refreshSelf()
		from, left := p.self, dist3(p.self, to)
		route, err := p.ports.Walker.Path(from, to)
		if err != nil {
			p.playerErr(err, "recover")
			return false
		}
		if route.Kind == navmesh.RouteNone {
			return false
		}
		if _, bad := p.route.InAvoidPath(route.Points); bad {
			return false
		}
		for _, seg := range SplitRoute(route.Points, PlaySegmentYd) {
			if err := p.ports.Walker.Walk(ctx, seg); err != nil {
				if errors.Is(err, ErrLinkLost) {
					p.linkLost()
				} else {
					p.stop("walk")
				}
				return false
			}
		}
		p.refreshSelf()
		if route.Kind == navmesh.RouteComplete {
			return true
		}
		if left-dist3(p.self, to) < ghostGainYd || try >= ghostTries {
			return false
		}
	}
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
