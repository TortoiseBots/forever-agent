package driver

import (
	"context"
	"math"
	"time"
)

// The raid's entrance gather (forever-agent #108, R5 live run 3): the map change leaves the bots strung out, and a
// leader that walks on leaves the first pull's gather to a party gate whose episode an earlier gate already spent, so
// the pull starts with most of the raid still on the ladder. A player-led raid therefore gathers on the entrance's
// safe ground, before its first leg walk, on the walk's own straggler ladder; only then does it enter LEG_WALK.

// raidEntryGather waits at the entrance until every living member of the raid stands within PlayRaidEntryYd, on the
// ladder the walk uses (follow at FollowAt, summon at SummonAt, the named straggler stop at StopAt). It records
// raid_gather when it starts with anyone far (the count and the farthest whole yards) and raid_gathered when it ends
// with everyone in; a raid already together records neither. It reports whether the run may walk on: false when the
// wait stopped the run or handed it to the regroup.
func (p *playRun) raidEntryGather(ctx context.Context) bool {
	p.refreshSelf()
	far := p.farBots(PlayRaidEntryYd)
	if len(far) > 0 {
		p.rec.Event(p.now(), "raid_gather", map[string]any{"bots": len(far), "yd": p.farthestYd(far)})
	}
	start := p.now()
	// No party gate: the entrance is not a pull, so the ladder is the whole wait, and a member down is the regroup's
	// (waitNear counts the deaths and hands them over).
	if !p.waitNear(ctx, PlayRaidEntryYd, p.lim.FollowAt, p.lim.SummonAt, p.lim.StopAt, "") {
		if p.stall != "" {
			// The recovery comes back to ENTER, not to the leg walk: the raid gathers before its first walk, never
			// after a recovery that skipped the rest of the wait.
			p.resume = StateEnter
		}
		return false
	}
	if len(far) > 0 {
		p.rec.Event(p.now(), "raid_gathered", map[string]any{"s": p.now().Sub(start).Seconds()})
	}
	// The gather is the raid's start of the leg: an episode a gate spent before it must not make the first pull's
	// gather skip its hold (part B of #108). A five-bot party keeps its episode exactly as before.
	p.regroupSince = time.Time{}
	// The entrance's safe ground is the raid's first regroup point: a wipe before the first pull raises from here.
	p.markSafe(p.self)
	return true
}

// farthestYd is the greatest distance of names from the leader, in whole yards; a name the roster lacks counts zero.
func (p *playRun) farthestYd(names []string) int {
	roster := p.roster()
	best := 0
	for _, name := range names {
		m, ok := findMember(roster, name)
		if !ok {
			continue
		}
		if d := int(math.Round(dist3(m.Pos, p.self))); d > best {
			best = d
		}
	}
	return best
}
