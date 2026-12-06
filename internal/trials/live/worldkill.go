package live

// The one case in which the bench kills a unit it did not summon (PR #347 round
// 16, smoke 11, 2026-12-06): a WORLD creature that is the proven cause of a
// bench character's fight. World mobs near the start spot attack a bench
// character at login, `.combatstop` cannot end a fight a live mob restarts, and
// refusing the kill left the character in combat for good, so every gear move
// and every setup was refused.
//
// The kill is allowed only when ALL of these hold, read from the unit rows:
//
//	(a) the creature is a proven fight cause: it is in combat and its own
//	    current target is a character of this run's roster (the selection of a
//	    bench character is never enough);
//	(b) it is a creature: not a player, and no owner, summoner, creator or
//	    charmer guid (a pet, guardian or charmed unit is its owner's fight);
//	(c) it is alive, in combat and hostile to the session's character (the unit
//	    row's own `hostile` reaction; a row that does not carry it proves
//	    nothing and no kill is sent);
//	(d) it stands within worldKillRange of one of the trial's start spots (where
//	    the session's character stood when the repeat began, and the arena point
//	    the situation took), so a creature that wandered in from elsewhere in the
//	    world is never touched;
//	(e) the guard has spent fewer than maxWorldKills such kills in this repeat.
//
// Each kill is its own ledger kind, `fight_cause` with action `world_kill`
// (entry, guid, target), so an audit finds every kill of a non-summon at one
// place. A kill the rules refuse is the `world_creature` row of old and the
// setup or teardown fails with the named reason. Everything else is as before:
// summons are the only other kill target, and cleanup never kills a non-summon.

import (
	"context"
	"fmt"
	"math"
	"strings"
)

// worldKillRange is how far (yd) a world creature may stand from a start spot
// and still be killed as a fight cause.
const worldKillRange = 60.0

// maxWorldKills bounds the world creatures one guard (one trial repeat) may
// kill.
const maxWorldKills = 3

// startSpot is one point a world kill is measured from.
type startSpot struct{ x, y, z float64 }

// AddStartSpot names a point the trial starts from: the session's character at
// the start of the repeat, or the arena the situation took. A world creature is
// only killed within worldKillRange of one of these. An all-zero point is a
// position that was never read and is ignored.
func (g *Guard) AddStartSpot(x, y, z float64) {
	if g == nil || (x == 0 && y == 0 && z == 0) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.spots = append(g.spots, startSpot{x, y, z})
}

// WorldKills is the number of world creatures this guard has spent kills on.
func (g *Guard) WorldKills() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.worldKills
}

// isCreatureType reports whether a unit row's type is a creature's (the serve
// names every creature and pet "unit"; a player is never one).
func isCreatureType(t string) bool {
	return strings.EqualFold(t, "unit") || strings.EqualFold(t, "creature")
}

// worldKillWhy decides whether the unit row u may be killed as a world fight
// cause. "" means every rule holds; otherwise it names the first that does not.
// bench is the run's roster (normalised guids).
func (g *Guard) worldKillWhy(u Unit, bench map[string]bool) string {
	// (b) a creature, and nobody's pet.
	if isPlayerType(u.Type) || strings.EqualFold(u.Type, "active player") || !isCreatureType(u.Type) {
		return fmt.Sprintf("it is not a creature (type %q)", u.Type)
	}
	if u.Owner != "" {
		return "it is owned (" + u.OwnerKind + " " + u.Owner + "), so the fight is its owner's"
	}
	// (a) the proven cause of a roster character's fight.
	if !u.InCombat {
		return "it is not in combat"
	}
	if t := normGUIDOf(u.Target); t == "" || !bench[t] {
		return "its own target is not a character of this run"
	}
	// (c) alive and hostile.
	if u.Dead {
		return "it is dead"
	}
	if u.Hostile == nil {
		return "its reaction to the character was not read, so it is not proven hostile"
	}
	if !*u.Hostile {
		return "it is not hostile"
	}
	// (d) near the start of the trial.
	g.mu.Lock()
	spots := append([]startSpot(nil), g.spots...)
	used := g.worldKills
	g.mu.Unlock()
	if len(spots) == 0 {
		return "the trial has no start spot to measure from"
	}
	near := math.MaxFloat64
	for _, s := range spots {
		dx, dy, dz := float64(u.X)-s.x, float64(u.Y)-s.y, float64(u.Z)-s.z
		if d := math.Sqrt(dx*dx + dy*dy + dz*dz); d < near {
			near = d
		}
	}
	if near > worldKillRange {
		return fmt.Sprintf("it stands %.0f yd from the trial's start spot (limit %.0f yd)", near, worldKillRange)
	}
	// (e) the bound.
	if used >= maxWorldKills {
		return fmt.Sprintf("the bound of %d world kills for this trial is spent", maxWorldKills)
	}
	return ""
}

// KillWorldCause kills one world creature the fight-cause pass proved to be the
// cause of a bench fight. snap is the row the pass read, fresh the row read
// again just before the kill (a guid is reused by the core, so the entry and
// the guid must match and every rule is decided again on the fresh row, with
// the reaction carried over from the snapshot). Nothing is sent unless every
// rule of worldKillWhy holds; the kill spends one of the guard's maxWorldKills.
// It returns a GmRefused naming the rule that failed.
func (g *Guard) KillWorldCause(ctx context.Context, snap, fresh Unit, bench map[string]bool) error {
	v := normGUIDOf(snap.GUID)
	if v == "" || normGUIDOf(fresh.GUID) != v {
		return &GmRefused{Text: "gm_kill " + v + " (the fresh read is another unit)"}
	}
	if fresh.Entry != snap.Entry {
		return &GmRefused{Text: fmt.Sprintf("gm_kill %s (the unit now at that guid is entry %d, the proven cause is entry %d)", v, fresh.Entry, snap.Entry)}
	}
	if g.where(v) == TargetSelf || g.where(v) == TargetHire || g.where(v) == TargetSummon {
		return &GmRefused{Text: "gm_kill " + v + " (a roster unit or a summon is not a world creature)"}
	}
	fresh.Hostile = snap.Hostile
	if why := g.worldKillWhy(fresh, bench); why != "" {
		return &GmRefused{Text: "gm_kill " + v + " (" + why + ")"}
	}
	g.mu.Lock()
	if g.worldKills >= maxWorldKills {
		g.mu.Unlock()
		return &GmRefused{Text: fmt.Sprintf("gm_kill %s (the bound of %d world kills for this trial is spent)", v, maxWorldKills)}
	}
	g.worldKills++
	if g.worldKillOK == nil {
		g.worldKillOK = map[string]bool{}
	}
	g.worldKillOK[v] = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.worldKillOK, v)
		g.mu.Unlock()
	}()
	return g.hand(ctx, "gm_kill", v, TargetWorldCause, func() error {
		return g.client.GMKill(ctx, v)
	})
}
