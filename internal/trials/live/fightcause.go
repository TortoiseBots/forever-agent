package live

// Ending a bench fight by removing its cause (PR #347, smoke 9, 2026-12-05).
//
// A bench character still in combat is never cured by waiting for the server or
// by `.combatstop` alone: a mob that is still attacking restarts the fight the
// moment it is stopped, and the module refuses every gear move on a fighting
// character. So before any gear move (the setup's and the teardown's) the bench
// removes what keeps the fight on:
//
//  1. every creature the trial itself spawned is killed (the ledgered summons,
//     the guard's trial_units hand);
//  2. every other world creature that is in combat, within 40 yd, and whose
//     OWN current target is a bench character's guid (a bench selection of the
//     creature is never enough, and a pet, guardian or any owned or charmed
//     unit is skipped) is killed through the guard's fight hand
//     (fight_units + gm_kill), one named log line and one ledger row per kill
//     with its entry and guid, and only after a fresh read still proves it
//     alive, in combat and targeting the bench;
//  3. then `.combatstop` on the bench character, and a wait of up to 20 s
//     polling the character's own combat state (unit row and `.tb state`).
//
// The proof rule is unchanged: a gear move still needs the character out of
// combat. A creature that cannot be killed leaves the row INVALID and is named
// in the reason.

import (
	"context"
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
	Remaining []fightCause // still alive (or unreadable) after the kill, or refused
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
	rows, err := cl.Units(ctx, 60)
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
		out = append(out, fightCause{GUID: v, Name: u.Name, Entry: u.Entry, Target: normGUIDOf(u.Target)})
	}
	return out, nil
}

// removeFightCauses kills every creature findFightCauses names, through the
// guard (a ledgered summon by the trial's own hand, any other creature by the
// fight hand), and reads each one again to see it dead or gone. Each kill is
// one named log line and one `fight_cause` ledger row with entry and guid. The
// fight allowlist is emptied when the pass is done. Nothing is claimed on a
// read that fails: the result carries ReadErr and kills nothing.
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
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if cerr := g.ClearFightCreatures(cctx); cerr != nil {
			g.Logf("fight_units clear: %v", cerr)
		}
		cancel()
	}()
	bench := map[string]bool{}
	for _, b := range g.BenchGUIDs() {
		bench[normGUIDOf(b)] = true
	}
	var sent []fightCause
	for i, c := range causes {
		if i >= maxCauseKills || ctx.Err() != nil {
			res.Remaining = append(res.Remaining, c)
			continue
		}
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
		if g.where(c.GUID) != TargetSummon {
			// The trial's own summons are killed by the trial's own hand; any
			// other creature is named to the fight allowlist first.
			g.AddFightCreature(c.GUID)
		}
		kctx, kcancel := context.WithTimeout(ctx, 30*time.Second)
		kerr := g.KillFightCreature(kctx, c.GUID)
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
				g.ledgerRow(map[string]any{"kind": "fight_cause", "action": "kill", "guid": c.GUID, "entry": c.Entry,
					"ok": true, "evidence": c.label() + " killed (despawned on the read after)"})
			case uerr != nil:
				still = append(still, c)
			case u.Dead:
				res.Killed = append(res.Killed, c)
				g.ledgerRow(map[string]any{"kind": "fight_cause", "action": "kill", "guid": c.GUID, "entry": c.Entry,
					"ok": true, "evidence": c.label() + " killed (reads dead)"})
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
		g.ledgerRow(map[string]any{"kind": "fight_cause", "action": "kill", "guid": c.GUID, "entry": c.Entry,
			"ok": false, "evidence": c.label() + " still reads alive (or unreadable) after the kill"})
		g.Logf("fight cause still alive after the kill: %s", c.label())
		res.Remaining = append(res.Remaining, c)
	}
	return res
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
	return "; still attacking: " + causeLabels(all)
}

// ledgerRow adds one row to the guard's ledger, when it has one.
func (g *Guard) ledgerRow(row map[string]any) {
	if g != nil && g.ledger != nil {
		g.ledger.Add(row)
	}
}
