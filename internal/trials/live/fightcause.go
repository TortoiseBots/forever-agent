package live

// Ending a bench fight by removing its cause (PR #347, smoke 9, 2026-12-05;
// smoke 10, 2026-12-06).
//
// A bench character still in combat is never cured by waiting for the server or
// by `.combatstop` alone: a mob that is still attacking restarts the fight the
// moment it is stopped, and the module refuses every gear move on a fighting
// character. So before any gear move (the setup's and the teardown's) the bench
// removes what keeps the fight on, but ONLY what it summoned itself and, since
// round 16, a world creature it can prove is the cause:
//
//  1. every creature the trial itself spawned (a `summon` row in this run's
//     ledger) that is still fighting is killed through Guard.Kill;
//  2. every other creature that is in combat, within 40 yd, and whose OWN
//     current target is a bench character's guid (a bench selection of the
//     creature is never enough, and a pet, guardian or any owned or charmed
//     unit is skipped) is a WORLD creature. Smoke 10 killed two world creatures
//     on a fight-cause proof that was not one, so it is killed only under every
//     rule of worldkill.go (a hostile, alive, unowned creature within 60 yd of
//     a start spot of the trial, at most 3 per trial), as one `fight_cause`
//     row with action "world_kill". Any other world creature is named in one
//     log line and one `fight_cause` row with action "world_creature", and the
//     fight is waited out. A fight that is still on after the wait leaves the
//     step unproved with the reason "world creature in the fight: entry N", so
//     the row is INVALID and the sweep stops;
//  3. then `.combatstop` on the bench character, and a wait of up to 20 s
//     polling the character's own combat state (unit row and `.tb state`).
//
// The proof rule is unchanged: a gear move still needs the character out of
// combat.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// causeRange is how close a creature must be (yd) to count as a cause.
const causeRange = 40.0

// maxCauseKills bounds the kills of one fight end.
const maxCauseKills = 8

// fightEndWait is the wait after `.combatstop` for the character's own combat
// state to clear.
const fightEndWait = 20 * time.Second

// causeSettle is how long a kill is given to show on the unit row.
var causeSettle = 3 * time.Second

// causePoll is the poll step of that wait.
var causePoll = 500 * time.Millisecond

// fightPoll is the poll step of waitFightOver: short enough to return as soon
// as the character reads calm, and never a fixed sleep.
var fightPoll = 250 * time.Millisecond

// fightCauseNeeded is the cheap combat read every fight-cause pass runs first:
// the character's own unit row, not a module call. Only a row that reads out of
// combat rules the fight out, and then the pass costs one row read and nothing
// else; a row that cannot be read does not rule it out (the caller's own read
// proved the fight), so the pass still runs.
func fightCauseNeeded(ctx context.Context, cl *Client, guid string) bool {
	v := normGUIDOf(guid)
	if cl == nil || v == "" {
		return false
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	u, err := cl.Unit(tctx, v)
	cancel()
	return err != nil || u.InCombat
}

// fightCause is one creature that keeps a bench fight alive.
type fightCause struct {
	GUID   string
	Name   string
	Entry  int
	Target string
	// Unit is the row the pass read: the world-kill rules (worldkill.go) decide
	// on its type, owner, reaction and position.
	Unit Unit
}

// label is the creature as every line and reason names it.
func (c fightCause) label() string {
	name := strings.TrimSpace(c.Name)
	if name == "" {
		name = "unnamed creature"
	}
	return fmt.Sprintf("%s (entry %d, guid %s)", name, c.Entry, c.GUID)
}

// causeLabels joins the labels of cs.
func causeLabels(cs []fightCause) string {
	parts := make([]string, 0, len(cs))
	for _, c := range cs {
		parts = append(parts, c.label())
	}
	return strings.Join(parts, ", ")
}

// fightCauseResult is one pass of removeFightCauses.
type fightCauseResult struct {
	Killed    []fightCause // gone or dead on a read after the kill
	Remaining []fightCause // still alive (or unreadable) after the kill, or refused, or a world creature
	World     []fightCause // world creatures (no ledger summon row) fighting the bench: never killed
	ReadErr   string       // the unit read that names the attackers failed
}

func isPlayerType(t string) bool {
	return strings.EqualFold(t, "player") || strings.EqualFold(t, "activeplayer")
}

// findFightCauses reads the unit rows and returns the living creatures that
// are in combat within causeRange and whose own current target is a bench
// character. The bench is the guard's own scope (player, hire, extras and the
// characters named through AddBench); the player's row comes from the status
// read, which `units` never lists. A selection alone proves nothing (a bench
// character may select a creature that fights someone else), and a pet,
// guardian or any unit with an owner or charmer is its owner's fight, never a
// world creature the bench may kill.
func findFightCauses(ctx context.Context, cl *Client, g *Guard) ([]fightCause, error) {
	return findFightCausesWith(ctx, cl, g, nil)
}

// findFightCausesWith is findFightCauses with the session's own status row
// supplied by the caller that already read it: the pass then never reads
// `status` a second time for one fight end, so a status port that blocks
// cannot hold the fight end (endOwnFight's own cheap read is the status).
// own nil reads it when the player's row is missing from `units`.
func findFightCausesWith(ctx context.Context, cl *Client, g *Guard, own *Status) ([]fightCause, error) {
	if cl == nil || g == nil {
		return nil, nil
	}
	rows, err := cl.UnitsWithReaction(ctx, 60)
	if err != nil {
		return nil, err
	}
	bench := map[string]bool{}
	for _, b := range g.BenchGUIDs() {
		bench[normGUIDOf(b)] = true
	}
	// By guid, for the player's own row and for the bench's positions. The
	// attack list is read from each creature's own target, never widened by a
	// bench character's selection.
	byGUID := map[string]Unit{}
	for _, u := range rows {
		if v := normGUIDOf(u.GUID); v != "" {
			byGUID[v] = u
		}
	}
	if pg := normGUIDOf(g.PlayerGUID()); pg != "" {
		if _, ok := byGUID[pg]; !ok {
			switch {
			case own != nil && normGUIDOf(own.GUID) == pg:
				byGUID[pg] = Unit{GUID: own.GUID, Type: "player", InCombat: own.InCombat, Target: own.Target}
			default:
				if st, serr := cl.StatusOf(ctx); serr == nil && normGUIDOf(st.GUID) == pg {
					byGUID[pg] = Unit{GUID: st.GUID, Type: "player", InCombat: st.InCombat, Target: st.Target}
				}
			}
		}
	}
	near := func(u Unit) bool {
		if u.Distance <= causeRange {
			return true
		}
		for v := range bench {
			b, ok := byGUID[v]
			if !ok || (b.X == 0 && b.Y == 0 && b.Z == 0) {
				continue
			}
			dx, dy, dz := float64(u.X-b.X), float64(u.Y-b.Y), float64(u.Z-b.Z)
			if dx*dx+dy*dy+dz*dz <= causeRange*causeRange {
				return true
			}
		}
		return false
	}
	var out []fightCause
	for _, u := range rows {
		v := normGUIDOf(u.GUID)
		if v == "" || bench[v] || isPlayerType(u.Type) || u.Dead || !u.InCombat {
			continue
		}
		if u.Owner != "" {
			// A pet, guardian or charmed unit is its owner's fight; killing
			// it would hit a real player's hand, not the world.
			continue
		}
		if !bench[normGUIDOf(u.Target)] {
			continue
		}
		if !near(u) {
			continue
		}
		out = append(out, fightCause{GUID: v, Name: u.Name, Entry: u.Entry, Target: normGUIDOf(u.Target), Unit: u})
	}
	return out, nil
}

// removeFightCauses kills every ledgered summon findFightCauses names, through
// Guard.Kill, and reads each one again to see it dead or gone. Each kill is
// one named log line and one `fight_cause` ledger row with entry and guid. A
// creature with no `summon` row in the ledger is a world creature: it is named
// (log line, ledger row, res.World and res.Remaining) and never killed.
// Nothing is claimed on a read that fails: the result carries ReadErr and
// kills nothing.
func removeFightCauses(ctx context.Context, cl *Client, g *Guard) fightCauseResult {
	return removeFightCausesWith(ctx, cl, g, nil)
}

// removeFightCausesWith is removeFightCauses with the session's own status row
// (the cheap read the caller already made), so the pass never reads `status`
// twice for one fight end.
func removeFightCausesWith(ctx context.Context, cl *Client, g *Guard, own *Status) fightCauseResult {
	var res fightCauseResult
	if cl == nil || g == nil {
		return res
	}
	causes, err := findFightCausesWith(ctx, cl, g, own)
	if err != nil {
		res.ReadErr = trimReason(err.Error())
		return res
	}
	if len(causes) == 0 {
		return res
	}
	bench := map[string]bool{}
	for _, b := range g.BenchGUIDs() {
		bench[normGUIDOf(b)] = true
	}
	var sent []fightCause
	worldSent := map[string]bool{} // guids of sent that are world creatures (action world_kill)
	uncertain := map[string]bool{} // world kills whose call returned an error: the outcome is read back
	tried := 0                     // ledger-summon kills attempted: world kills have their own bound (worldkill.go)
	for _, c := range causes {
		if g.where(c.GUID) != TargetSummon {
			// A world creature: killed only as a proven fight cause (worldkill.go),
			// every rule decided on the row read now. A creature the rules refuse is
			// named once per guard and the fight is waited out.
			why := g.worldKillWhy(c.Unit, bench, anyMap)
			if why == "" {
				tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				fresh, ferr := cl.Unit(tctx, c.GUID)
				cancel()
				switch {
				case ferr != nil && notInView(ferr):
					continue
				case ferr != nil:
					why = "the read before the kill failed: " + trimReason(ferr.Error())
				default:
					kctx, kcancel := context.WithTimeout(ctx, 30*time.Second)
					kerr := g.KillWorldCause(kctx, c.Unit, fresh, bench)
					kcancel()
					var unsure *worldKillUncertain
					switch {
					case kerr == nil:
					case errors.As(kerr, &unsure):
						// The gm_kill call went out and its reply came back as an
						// error (a lost reply may follow a sent `.die`): never claim
						// nothing was sent. The unit is read back below and the row
						// says what it shows.
						g.Logf("world kill call returned an error, the unit is read back: %s: %s", c.label(), trimReason(kerr.Error()))
						uncertain[c.GUID] = true
					default:
						// Refused, or failed before anything was sent.
						why = trimReason(kerr.Error())
					}
				}
			}
			if why == "" {
				g.Logf("fight cause killed (world creature, proven cause): %s was fighting a bench character (target %s)", c.label(), c.Target)
				sent = append(sent, c)
				worldSent[c.GUID] = true
				continue
			}
			res.World = append(res.World, c)
			res.Remaining = append(res.Remaining, c)
			if g.noteWorldCreature(c.GUID) {
				g.ledgerRow(map[string]any{"kind": "fight_cause", "action": "world_creature", "guid": c.GUID,
					"entry": c.Entry, "ok": false, "target": c.Target, "evidence": worldCreatureReason + ": " + c.label() +
						" is fighting a bench character (target " + c.Target + "); not killed (" + why + "), nothing was sent"})
				g.Logf("%s: %s is fighting a bench character (target %s); not killed: %s",
					worldCreatureReason, c.label(), c.Target, why)
			}
			continue
		}
		if tried >= maxCauseKills || ctx.Err() != nil {
			res.Remaining = append(res.Remaining, c)
			continue
		}
		tried++
		// The snapshot is not enough for an irreversible hand: the creature is
		// read again and the kill goes out only when that read succeeds and
		// still proves it alive, in combat, unowned and targeting a bench
		// character. A read that fails (a timeout included) is never a proof:
		// nothing is sent, and the creature is named in the reason.
		tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		fresh, ferr := cl.Unit(tctx, c.GUID)
		cancel()
		switch {
		case ferr != nil && notInView(ferr):
			continue
		case ferr != nil:
			why := "the read before the kill failed: " + trimReason(ferr.Error())
			g.ledgerRow(map[string]any{"kind": "fight_cause", "action": "skip", "guid": c.GUID, "entry": c.Entry,
				"ok": false, "evidence": c.label() + " " + why + "; nothing was sent"})
			g.Logf("fight cause NOT killed: %s: %s", c.label(), why)
			res.Remaining = append(res.Remaining, c)
			continue
		}
		if fresh.Dead || !fresh.InCombat || fresh.Owner != "" || !bench[normGUIDOf(fresh.Target)] {
			g.ledgerRow(map[string]any{"kind": "fight_cause", "action": "skip", "guid": c.GUID, "entry": c.Entry,
				"ok": true, "evidence": c.label() + " no longer reads alive, unowned, in combat and targeting the bench; nothing was sent"})
			continue
		}
		kctx, kcancel := context.WithTimeout(ctx, 30*time.Second)
		kerr := g.Kill(kctx, c.GUID)
		kcancel()
		if kerr != nil {
			g.ledgerRow(map[string]any{"kind": "fight_cause", "action": "kill", "guid": c.GUID, "entry": c.Entry,
				"ok": false, "evidence": c.label() + ": the kill failed: " + trimReason(kerr.Error())})
			g.Logf("fight cause NOT killed: %s: %s", c.label(), trimReason(kerr.Error()))
			res.Remaining = append(res.Remaining, c)
			continue
		}
		g.Logf("fight cause killed: %s was fighting a bench character (target %s)", c.label(), c.Target)
		sent = append(sent, c)
	}
	// Each kill is proved by a read, never by the call's return.
	killRow := func(c fightCause, ok bool, evidence string) {
		row := map[string]any{"kind": "fight_cause", "action": "kill", "guid": c.GUID, "entry": c.Entry, "ok": ok, "evidence": evidence}
		if worldSent[c.GUID] {
			// A kill of a unit the bench did not summon is its own action, so an
			// audit reads every one of them in one place.
			row["action"] = "world_kill"
			row["target"] = c.Target
			row["evidence"] = "world creature, proven fight cause: " + evidence
		}
		g.ledgerRow(row)
	}
	deadline := time.Now().Add(causeSettle)
	pending := sent
	for len(pending) > 0 {
		var still []fightCause
		for _, c := range pending {
			tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			u, uerr := cl.Unit(tctx, c.GUID)
			cancel()
			switch {
			case uerr != nil && notInView(uerr):
				res.Killed = append(res.Killed, c)
				if uncertain[c.GUID] {
					// The creature left view after a kill call that returned an error:
					// the fight cause is gone, but the kill is not proven.
					killRow(c, false, c.label()+" left view after a gm_kill whose reply was an error: the kill is not proven")
				} else {
					killRow(c, true, c.label()+" killed (despawned on the read after)")
				}
			case uerr != nil:
				still = append(still, c)
			case u.Dead:
				res.Killed = append(res.Killed, c)
				killRow(c, true, c.label()+" killed (reads dead)")
			default:
				still = append(still, c)
			}
		}
		pending = still
		if len(pending) == 0 || !time.Now().Before(deadline) || ctx.Err() != nil {
			break
		}
		sleepCtx(ctx, causePoll)
	}
	for _, c := range pending {
		killRow(c, false, c.label()+" still reads alive (or unreadable) after the kill")
		g.Logf("fight cause still alive after the kill: %s", c.label())
		res.Remaining = append(res.Remaining, c)
	}
	return res
}

// worldCreatureReason is the reason prefix of a fight a world creature keeps on.
const worldCreatureReason = "world creature in the fight"

// noteWorldCreature reports true the first time guid is named as a world
// creature in the fight, so a poll loop writes one ledger row per creature.
func (g *Guard) noteWorldCreature(guid string) bool {
	v := normGUIDOf(guid)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.worldSeen == nil {
		g.worldSeen = map[string]bool{}
	}
	if g.worldSeen[v] {
		return false
	}
	g.worldSeen[v] = true
	return true
}

// mentionsAttackers reports whether a fight-end reason already names the
// creatures that keep the fight on.
func mentionsAttackers(why string) bool {
	return strings.Contains(why, "still attacking") || strings.Contains(why, worldCreatureReason)
}

// stillAttacking names the creatures that still attack the bench: the ones a
// removal pass could not kill plus whatever a fresh read finds fighting now.
// "" when none can be named.
func stillAttacking(ctx context.Context, cl *Client, g *Guard, res fightCauseResult) string {
	return stillAttackingWith(ctx, cl, g, res, nil)
}

// stillAttackingWith is stillAttacking with the session's own status row, so a
// reason names the creatures without another `status` read.
func stillAttackingWith(ctx context.Context, cl *Client, g *Guard, res fightCauseResult, own *Status) string {
	seen := map[string]bool{}
	var all []fightCause
	for _, c := range res.Remaining {
		if !seen[c.GUID] {
			seen[c.GUID] = true
			all = append(all, c)
		}
	}
	if now, err := findFightCausesWith(ctx, cl, g, own); err == nil {
		for _, c := range now {
			if !seen[c.GUID] {
				seen[c.GUID] = true
				all = append(all, c)
			}
		}
	}
	if len(all) == 0 {
		return ""
	}
	var world, mine []fightCause
	for _, c := range all {
		if g != nil && g.where(c.GUID) == TargetSummon {
			mine = append(mine, c)
		} else {
			world = append(world, c)
		}
	}
	out := ""
	if len(world) > 0 {
		entries := make([]string, 0, len(world))
		for _, c := range world {
			entries = append(entries, fmt.Sprintf("entry %d", c.Entry))
		}
		out += "; " + worldCreatureReason + ": " + strings.Join(entries, ", ") + " (" + causeLabels(world) +
			"; the bench kills only its own summons and proven fight causes)"
	}
	if len(mine) > 0 {
		out += "; still attacking: " + causeLabels(mine)
	}
	return out
}

// ledgerRow adds one row to the guard's ledger, when it has one.
func (g *Guard) ledgerRow(row map[string]any) {
	if g != nil && g.ledger != nil {
		g.ledger.Add(row)
	}
}
