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
	"time"
)

// worldKillRange is how far (yd) a world creature may stand from a start spot
// and still be killed as a fight cause.
const worldKillRange = 60.0

// maxWorldKills bounds the world creatures one guard (one trial repeat) may
// kill.
const maxWorldKills = 3

// startSpot is one point a world kill is measured from, on one map.
type startSpot struct {
	mapID   int
	x, y, z float64
}

// AddStartSpot names a point the trial starts from on map mapID: the session's
// character at the start of the repeat, or the arena the situation took. A
// world creature is only killed within worldKillRange of one of these, and only
// while the session is on that same map (unit rows carry no map, so the
// session's own map stands for the creature's). An all-zero point is a position
// that was never read, and a negative map is one the row did not name; both are
// ignored.
func (g *Guard) AddStartSpot(mapID int, x, y, z float64) {
	if g == nil || mapID < 0 || (x == 0 && y == 0 && z == 0) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.spots = append(g.spots, startSpot{mapID, x, y, z})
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

// anyMap, as worldKillWhy's curMap, skips the map match: the cheap first look
// that spares a status read for a creature a map-free rule already refuses. The
// kill itself is always decided on the session's real map.
const anyMap = -2

// worldKillWhy decides whether the unit row u may be killed as a world fight
// cause. "" means every rule holds; otherwise it names the first that does not.
// bench is the run's roster (normalised guids); curMap is the map the session is
// on now (negative: not read, so no start spot can be near).
func (g *Guard) worldKillWhy(u Unit, bench map[string]bool, curMap int) string {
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
		if curMap == -1 || (curMap != anyMap && s.mapID != curMap) {
			continue
		}
		dx, dy, dz := float64(u.X)-s.x, float64(u.Y)-s.y, float64(u.Z)-s.z
		if d := math.Sqrt(dx*dx + dy*dy + dz*dz); d < near {
			near = d
		}
	}
	if near == math.MaxFloat64 {
		return "no start spot of the trial is on the map the session is on (or its map was not read)"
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
// the reaction carried over from the snapshot) and the session's map is read
// for the start-spot match. Nothing is sent unless every rule of worldKillWhy
// holds; the kill spends one of the guard's maxWorldKills.
//
// A *GmRefused is a refusal before anything was sent. Any other error means the
// outcome is not known (the daemon may have sent `.die` before the reply was
// lost): the caller reads the unit back and records what it finds.
//
// The creature joins the serve's unit allowlist (trial_units) only for the
// kill: once the hand returns, the guard drops it from its scope and registers
// the scope again, so no later hand finds the guid on the list.
func (g *Guard) KillWorldCause(ctx context.Context, snap, fresh Unit, bench map[string]bool) error {
	v := normGUIDOf(snap.GUID)
	if v == "" || normGUIDOf(fresh.GUID) != v {
		return &GmRefused{Text: "gm_kill " + v + " (the fresh read is another unit)"}
	}
	if fresh.Entry != snap.Entry {
		return &GmRefused{Text: fmt.Sprintf("gm_kill %s (the unit now at that guid is entry %d, the proven cause is entry %d)", v, fresh.Entry, snap.Entry)}
	}
	if c := g.where(v); c != "" {
		return &GmRefused{Text: "gm_kill " + v + " (a roster unit or a summon is not a world creature)"}
	}
	curMap := -1
	if g.client != nil {
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		st, serr := g.client.StatusOf(sctx)
		cancel()
		if serr == nil && st.HasMap {
			curMap = st.Map
		}
	}
	fresh.Hostile = snap.Hostile
	if why := g.worldKillWhy(fresh, bench, curMap); why != "" {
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
	defer g.withdrawWorldKill(v)
	called := false
	err := g.hand(ctx, "gm_kill", v, TargetWorldCause, func() error {
		called = true
		return g.client.GMKill(ctx, v)
	})
	if err != nil && called {
		return &worldKillUncertain{err: err}
	}
	return err
}

// worldKillUncertain is the error of a kill whose gm_kill call went out and
// came back with an error: the serve may have sent `.die` before the reply was
// lost, so the caller reads the unit back instead of claiming nothing was sent.
// An error before the call (the allowlist write, the abort check) is returned
// as it is: nothing was sent.
type worldKillUncertain struct{ err error }

func (e *worldKillUncertain) Error() string { return e.err.Error() }
func (e *worldKillUncertain) Unwrap() error { return e.err }

// withdrawWorldKill takes a world creature out of the guard's scope and tells
// the serve the smaller scope at once (a failed re-registration is logged, and
// the next hand registers the scope again anyway because its key differs).
func (g *Guard) withdrawWorldKill(v string) {
	g.mu.Lock()
	delete(g.worldKillOK, v)
	// Forget what the serve was last told: the registration that added the
	// creature may have been applied with its reply lost, so the cached key is
	// not proof of the serve's list. The smaller scope is always written.
	g.lastUnit = ""
	g.mu.Unlock()
	if g.dryRun || g.client == nil {
		return
	}
	wctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := g.ensureUnits(wctx); err != nil {
		g.Logf("world kill: the unit allowlist could not be reset after the kill: %v", err)
	}
}
