package driver

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/party"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/tactics"
)

// The player-led run's in-fight rules (SPEC #312 phase 1): the plan's crowd control as one Moon mark per pull, the
// whole-fight order the kill order and a boss's tactics give, and the leader's own step out of a boss's cast.

const (
	// PlayCCBigPack is the pack size from which a cc_priority entry gets the Moon: a pull of this many live members
	// (or more) is worth crowd-controlling one, a smaller one is not.
	PlayCCBigPack = 5
	// PlayMoveOutMarginYd is how far past a boss cast's radius the leader walks: the plan's yards plus this margin.
	PlayMoveOutMarginYd = 3.0
	// PlayMoveOutWalk is how long the leader may spend walking out of one cast.
	PlayMoveOutWalk = 4 * time.Second
	// PlayMoveOutHold is how long the leader waits for a cast to end before it swings again.
	PlayMoveOutHold = 4 * time.Second
)

// markMoon marks this pull's ONE Moon unit, after the skull and cross were chosen and before the tank is ordered. boss
// is the pull's boss (nil for a pack or a stranger): its First entries are never Moon. It reports false when the
// mark failed, which stops the run the way a failed skull mark does.
func (p *playRun) markMoon(ctx context.Context, members []Unit, skull, cross Unit, boss *Boss) bool {
	// A Moon that died or left the pull is cleared first: a later attempt or pull marks a new one instead of leaving
	// the party's crowd-control icon on a unit that is no longer here.
	if !p.moon.IsZero() {
		if u, ok := unitByGUID(members, p.moon); !ok || u.Dead || u.Friendly {
			if !p.clearMoon() {
				return false
			}
		}
	}
	if !p.hasCCClass() {
		// The module's own crowd control is its mage's and rogue's kits: with neither in the party no Moon is marked,
		// and the run says so once, not once per pull.
		if !p.ccNoClass {
			p.ccNoClass = true
			p.rec.Event(p.now(), "cc_no_class", nil)
		}
		return true
	}
	u, why, ok := p.pickMoon(members, skull, cross, boss)
	if !ok || u.GUID == p.moon {
		return true
	}
	if !p.mark(ctx, u.GUID, party.MarkMoon) {
		return false
	}
	p.moon = u.GUID
	p.rec.Event(p.now(), "cc_mark", map[string]any{"entry": u.Entry, "pack_size": len(members), "why": why})
	return true
}

// clearMoon takes the party's Moon icon off and forgets it: a Moon that died or left the pull is no crowd-control
// target for the module's mage and rogue, so no mark is left behind for the next pull or for a unit the party is not
// fighting. A clear that fails stops the run like any other mark. It reports false when the run must stop.
func (p *playRun) clearMoon() bool {
	if p.moon.IsZero() {
		return true
	}
	target := p.moon
	if err := p.ports.Group.Mark(wire.EmptyGUID, party.MarkMoon); err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
		} else {
			p.stop("mark")
		}
		return false
	}
	p.moon = wire.GUID{}
	p.rec.Event(p.now(), "cc_clear", map[string]any{"target": target.String()})
	return true
}

// hasCCClass says a party bot is a mage or a rogue: only those two kits crowd-control in the module.
func (p *playRun) hasCCClass() bool {
	for _, m := range p.who {
		if strings.EqualFold(m.class, "Mage") || strings.EqualFold(m.class, "Rogue") {
			return true
		}
	}
	return false
}

// pickMoon chooses the pull's Moon unit: a cc_always member at any pack size, else a cc_priority member when the pull
// holds at least PlayCCBigPack live units. A unit that is the skull or cross, owned by someone, a leg's boss entry,
// the current boss's First entry, a no_cc entry, or a kill_first entry not also in cc_always is never picked. Among a
// list's candidates the lowest index wins; an index tie goes to the unit farther from the skull.
func (p *playRun) pickMoon(members []Unit, skull, cross Unit, boss *Boss) (Unit, string, bool) {
	live := make([]Unit, 0, len(members))
	for _, u := range members {
		if !u.Dead && !u.Friendly {
			live = append(live, u)
		}
	}
	var first []uint32
	if boss != nil {
		first = boss.First
	}
	eligible := func(u Unit) bool {
		if u.GUID == skull.GUID || u.GUID == cross.GUID {
			return false
		}
		if !u.Owner.IsZero() {
			return false
		}
		if p.route.BossEntries[u.Entry] {
			return false
		}
		if slices.Contains(first, u.Entry) || slices.Contains(p.route.NoCC, u.Entry) {
			return false
		}
		return !slices.Contains(p.route.KillFirst, u.Entry) || slices.Contains(p.route.CCAlways, u.Entry)
	}
	pick := func(list []uint32) (Unit, bool) {
		var best Unit
		bestIdx, bestYd := -1, -1.0
		for _, u := range live {
			if !eligible(u) {
				continue
			}
			i := slices.Index(list, u.Entry)
			if i < 0 {
				continue
			}
			yd := dist3(u.Pos, skull.Pos)
			if bestIdx < 0 || i < bestIdx || (i == bestIdx && yd > bestYd) {
				best, bestIdx, bestYd = u, i, yd
			}
		}
		return best, bestIdx >= 0
	}
	if u, ok := pick(p.route.CCAlways); ok {
		return u, "always", true
	}
	if len(live) < PlayCCBigPack {
		return Unit{}, "", false
	}
	if u, ok := pick(p.route.CCPriority); ok {
		return u, "priority", true
	}
	return Unit{}, "", false
}

// moonLast moves the Moon unit to the end of a kill order: it is killed after every other unit, so it is never the
// skull while another unit stands.
func (p *playRun) moonLast(order []Unit) []Unit {
	if p.moon.IsZero() {
		return order
	}
	i := slices.IndexFunc(order, func(u Unit) bool { return u.GUID == p.moon })
	if i < 0 || len(order) < 2 {
		return order
	}
	out := append([]Unit(nil), order[:i]...)
	out = append(out, order[i+1:]...)
	return append(out, order[i])
}

// skullAndCrossFrom is a kill order's two marks: the first unit is the skull and the first unit after it that is not
// the Moon is the cross (none when no other unit stands). The Moon is never the cross while another unit lives.
func (p *playRun) skullAndCrossFrom(order []Unit) (Unit, Unit) {
	if len(order) == 0 {
		return Unit{}, Unit{}
	}
	var cross Unit
	for _, u := range order[1:] {
		if !p.moon.IsZero() && u.GUID == p.moon {
			continue
		}
		cross = u
		break
	}
	return order[0], cross
}

// bossMoveOuts are the leg boss's move_out rules that name a cast: those are the leader's own to answer. A rule with
// only a ground effect has no driver form here (the route notes it once).
func (p *playRun) bossMoveOuts() []tactics.MoveOut {
	if !p.bossRun {
		return nil
	}
	leg := p.leg()
	if leg == nil || leg.Boss == nil || leg.Boss.Tactics == nil {
		return nil
	}
	var out []tactics.MoveOut
	for _, mo := range leg.Boss.Tactics.MoveOut {
		if mo.Cast != nil {
			out = append(out, mo)
		}
	}
	return out
}

// moveOut answers one poll of a boss fight: when a live hostile within the rule's yards is casting its spell, the
// leader stops swinging and walks out to the plan's yards plus PlayMoveOutMarginYd (a complete navmesh route, its whole
// polyline clear of the avoid boxes), then waits out the cast for PlayMoveOutHold at most. It reports true when it left
// the cast's circle, so the fight swings again at once; a skipped move reports false, and one whose walk failed or
// ended short starts the swing again before it returns. One move answers one cast: the same caster is left alone until
// its cast changed.
func (p *playRun) moveOut(ctx context.Context, units []Unit) bool {
	rules := p.bossMoveOuts()
	if len(rules) == 0 {
		return false
	}
	if p.moveOutCast == nil {
		p.moveOutCast = map[wire.GUID]uint32{}
	}
	for _, u := range units {
		if u.Dead || u.Friendly {
			continue
		}
		if last, ok := p.moveOutCast[u.GUID]; ok && last != u.Cast {
			delete(p.moveOutCast, u.GUID)
		}
		if u.Cast == 0 || p.moveOutCast[u.GUID] == u.Cast {
			continue
		}
		for _, mo := range rules {
			if !mo.Cast.Matches(u.Cast, p.spellName) {
				continue
			}
			p.refreshSelf()
			yd := dist3(p.self, u.Pos)
			if yd > float64(mo.YardsOf()) {
				continue
			}
			p.moveOutCast[u.GUID] = u.Cast
			return p.leaveCast(ctx, u, mo, yd)
		}
	}
	return false
}

// leaveCast walks the leader out of one cast. Every skip is a move_out_skipped and never stops the run: a direction
// that cannot be found, a route the navmesh cannot complete, a point or a segment of the route in an avoid box (the
// whole polyline is checked before the swing stops, so the leader never walks into one), and a walk a knockback
// (ErrAirborne), a map change or the move's own clock ended. The leader's distance to the caster is read again after
// the walk: a move that did not leave the rule's circle is no move, its swing is started again, and it is skipped.
func (p *playRun) leaveCast(ctx context.Context, caster Unit, mo tactics.MoveOut, yd float64) bool {
	spell := mo.Cast.String()
	to, ok := p.moveOutPoint(caster, mo)
	if !ok {
		p.skipMoveOut(caster, spell, "direction")
		return false
	}
	route, err := p.ports.Walker.Path(p.self, to)
	if err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
		} else {
			p.skipMoveOut(caster, spell, "path")
		}
		return false
	}
	if route.Kind != navmesh.RouteComplete || len(route.Points) < 2 {
		p.skipMoveOut(caster, spell, "path")
		return false
	}
	if _, bad := p.route.InAvoidPath(route.Points); bad {
		p.skipMoveOut(caster, spell, "avoid")
		return false
	}
	_ = p.ports.Player.StopAttack()
	walked, ok := p.moveOutWalk(ctx, route.Points, p.now().Add(PlayMoveOutWalk))
	if !ok {
		return false // the run is stopping (link loss, cancellation) or the fight's own stop
	}
	if !walked {
		p.skipMoveOut(caster, spell, "walk")
		p.returnToSwing()
		return false
	}
	after := dist3(p.self, caster.Pos)
	if u, ok := unitByGUID(p.ports.World.Units(), caster.GUID); ok {
		after = dist3(p.self, u.Pos)
	}
	if after <= float64(mo.YardsOf()) {
		p.skipMoveOut(caster, spell, "not-out")
		p.returnToSwing()
		return false
	}
	p.rec.Event(p.now(), "move_out", map[string]any{
		"entry": caster.Entry, "spell": spell, "yd_before": yd, "yd_after": after,
	})
	deadline := p.now().Add(PlayMoveOutHold)
	for p.now().Before(deadline) {
		u, ok := unitByGUID(p.ports.World.Units(), caster.GUID)
		if !ok || u.Cast == 0 || !mo.Cast.Matches(u.Cast, p.spellName) {
			break
		}
		if !p.sleep(ctx, p.lim.FightPoll) {
			return false
		}
	}
	return true
}

// moveOutWalk walks one path out of a cast inside the move's clock: the run's own walk segments, and every ending read
// as the move's, never the run's. walked is false for a walk that ended before the path did (a knockback's ErrAirborne,
// a map change, a slow walker's deadline); ok is false when the run itself is stopping (a lost link or a cancelled
// run), so the caller emits no skip for a move the run never made.
func (p *playRun) moveOutWalk(ctx context.Context, points []Vec3, deadline time.Time) (walked, ok bool) {
	left := deadline.Sub(p.now())
	if left <= 0 {
		return false, true
	}
	wctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	for _, seg := range SplitRoute(points, PlaySegmentYd) {
		if !p.now().Before(deadline) {
			return false, true
		}
		if err := p.ports.Walker.Walk(wctx, seg); err != nil {
			switch {
			case errors.Is(err, ErrLinkLost):
				p.linkLost()
				return false, false
			case errors.Is(err, context.Canceled) && ctx.Err() != nil:
				return false, false
			default:
				return false, true
			}
		}
		p.refreshSelf()
		if _, bad := p.route.InAvoid(p.self); bad {
			// The polyline was checked box by box: a mover that still ends in one is not walked on.
			return false, true
		}
	}
	return true, true
}

// skipMoveOut records one move the leader did not make. Every reason is a skip: no skip stops the run.
func (p *playRun) skipMoveOut(caster Unit, spell, why string) {
	p.rec.Event(p.now(), "move_out_skipped", map[string]any{"entry": caster.Entry, "spell": spell, "why": why})
}

// returnToSwing starts the leader's swing again after a move-out stopped it and did not leave the cast's circle: a dodge
// the leader never completed leaves the fight exactly as it was.
func (p *playRun) returnToSwing() {
	if p.skull.IsZero() {
		return
	}
	if err := p.ports.Player.Attack(p.skull); err != nil {
		if errors.Is(err, ErrLinkLost) {
			p.linkLost()
		} else {
			p.stop("attack")
		}
	}
}

// moveOutPoint is the point the leader walks to: the caster plus the unit vector toward the leader, times the rule's
// yards plus PlayMoveOutMarginYd. When the leader stands on the caster, the direction is the one from the caster
// toward the leg's start.
func (p *playRun) moveOutPoint(caster Unit, mo tactics.MoveOut) (Vec3, bool) {
	p.refreshSelf()
	dir := Vec3{p.self[0] - caster.Pos[0], p.self[1] - caster.Pos[1], p.self[2] - caster.Pos[2]}
	d := dist3(p.self, caster.Pos)
	if d < 1e-6 {
		leg := p.leg()
		if leg == nil {
			return Vec3{}, false
		}
		dir = Vec3{leg.Start[0] - caster.Pos[0], leg.Start[1] - caster.Pos[1], leg.Start[2] - caster.Pos[2]}
		d = dist3(leg.Start, caster.Pos)
		if d < 1e-6 {
			return Vec3{}, false
		}
	}
	k := (float64(mo.YardsOf()) + PlayMoveOutMarginYd) / d
	return Vec3{
		caster.Pos[0] + float32(float64(dir[0])*k),
		caster.Pos[1] + float32(float64(dir[1])*k),
		caster.Pos[2] + float32(float64(dir[2])*k),
	}, true
}
