package live

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// hireTarget is one of the repeat's own hires: its name, its guid when the hire reply gave one, and the
// master this run logged it in with (the session's own binding, see sessions.go).
type hireTarget struct {
	name, guid, master string
}

// noteHire records a character the repeat acquired, keyed by name, the moment
// its login succeeded; a later call fills its character GUID. It writes the
// trial-scoped registry too (TrialHires), because a hire outlives its repeat:
// a later repeat that never provisions still has to release it. It never
// removes an entry: a hire whose party identity check failed is still in the
// teardown list.
func (rep *Repeat) noteHire(name, guid string) {
	rep.noteHireBy(name, guid, "")
}

// noteHireBy is noteHire with the master the login named: the teardown proves the live session's binding
// against it, so a hire this run logged in can still be ended when its session record is not on disk.
func (rep *Repeat) noteHireBy(name, guid, master string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	g := canonGUID(guid)
	noteHireIn(&rep.Hires, hireTarget{name: name, guid: g, master: master})
	if rep.TrialHires != nil {
		noteHireIn(rep.TrialHires, hireTarget{name: name, guid: g, master: master})
	}
}

// noteHireIn adds or updates one name in a hire registry; a field the new record leaves empty keeps the
// stored one.
func noteHireIn(list *[]hireTarget, rec hireTarget) {
	for i := range *list {
		if strings.EqualFold((*list)[i].name, rec.name) {
			if rec.guid != "" {
				(*list)[i].guid = rec.guid
			}
			if rec.master != "" {
				(*list)[i].master = rec.master
			}
			return
		}
	}
	*list = append(*list, rec)
}

// acquiredHires is the teardown list: every character the trial acquired, in
// acquisition order, from every repeat (the trial registry first, the
// repeat's own names after it). A repeat that fails before provisioning has
// an empty Hires, and the hires of the earlier repeats are still released.
// The setup document's filtered names are never used for it.
func acquiredHires(rep *Repeat) []hireTarget {
	var out []hireTarget
	if rep.TrialHires != nil {
		out = append(out, (*rep.TrialHires)...)
	}
	for _, h := range rep.Hires {
		noteHireIn(&out, h)
	}
	if len(out) > 0 {
		return out
	}
	// A repeat whose provisioner had no callbacks (older tests, a dry run)
	// still releases the hires the setup named.
	if rep.BotName != "" {
		out = append(out, hireTarget{name: rep.BotName, guid: canonGUID(rep.Guids.Bot)})
	}
	for _, name := range rep.ExtraNames {
		out = append(out, hireTarget{name: name})
	}
	return out
}

// resolveHireGUID finds a hire's guid at teardown: the registry's own record
// first, then the party roster (a hire that failed the setup's identity
// check is usually still in it), by name. It returns "" when neither read
// proves one.
func (r *Runner) resolveHireGUID(ctx context.Context, rep *Repeat, h hireTarget) string {
	if h.guid != "" {
		return h.guid
	}
	if strings.EqualFold(h.name, rep.BotName) && canonGUID(rep.Guids.Bot) != "" {
		return canonGUID(rep.Guids.Bot)
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, err := rep.Client.Party(tctx)
	if err != nil {
		return ""
	}
	for _, m := range info.Members {
		if strings.EqualFold(m.Name, h.name) {
			return normGUIDOf(m.GUID)
		}
	}
	return ""
}

// hireTargets lists the hire and the extras of a repeat, each with the guid the setup read from the setup's guid
// table (the extras' guids are in the setup's order): the situation's list, not the teardown's registry.
func hireTargets(r *Repeat) []hireTarget {
	var out []hireTarget
	if strings.TrimSpace(r.BotName) != "" {
		out = append(out, hireTarget{name: r.BotName, guid: canonGUID(r.Guids.Bot)})
	}
	for i, name := range r.ExtraNames {
		if strings.TrimSpace(name) == "" {
			continue
		}
		g := ""
		if i < len(r.Guids.Extras) {
			g = canonGUID(r.Guids.Extras[i])
		}
		out = append(out, hireTarget{name: name, guid: g})
	}
	return out
}

const hireRetriedAfter = 15 * time.Second

// hireArenaRadius is how near the arena point a hire's arrival is proved, in
// yards. The teleport lands the character a little off the point it names:
// smoke 5 (2026-12-03) found the druid hire at 10.9-11.3 yd on rows
// tank-bear-growl-maul and tank-bear-hold-single, so the old 10 yd proof
// called a hire that stood in the arena INVALID. 12 yd keeps the trial's
// geometry: a hire this near still follows the party and walks into the
// mobs' melee on the player.
const hireArenaRadius = 12.0

// hireCombatWait bounds the wait for a hire to leave combat before its arena
// teleport, and hireCombatPoll is one read interval of it. Smoke 7 (2026-12-05)
// row 1: the hire was in combat when its teleport was sent, the module refused
// it (`in-combat (tele)`), and the hire stayed fighting far from the arena,
// where every gear step was then refused as in combat.
var (
	hireCombatWait = 20 * time.Second
	hireCombatPoll = time.Second
)

// hireSeenState is one hire's own readable position from a `.tb state` read:
// the pre-teleport combat check keeps it so a stop reason still names the last
// map and position when the arrival polls cannot read the state.
type hireSeenState struct {
	Map     uint32
	X, Y, Z float64
}

// hireStateRow reads one hire's own `.tb state` row. Unlike the client's unit
// list (100 yd), the state answers wherever the hire stands.
func hireStateRow(ctx context.Context, tb *tbcmd.Client, name string) (tbcmd.BotState, bool) {
	states, err := tb.State(ctx, name)
	if err != nil {
		return tbcmd.BotState{}, false
	}
	for _, b := range states {
		if strings.EqualFold(b.Name, name) {
			return b, true
		}
	}
	return tbcmd.BotState{}, false
}

// hireStateFight reads one hire's own `.tb state` row: whether it fights and
// whether a row for it was read at all.
func hireStateFight(ctx context.Context, tb *tbcmd.Client, name string) (fighting, readable bool) {
	b, ok := hireStateRow(ctx, tb, name)
	if !ok {
		return false, false
	}
	return b.InCombat, true
}

// stopHireOrders drops the hire's orders (`.tb order <hire> free`: no attack,
// no follow), so a fight it picked up does not outlive the setup. The answer is
// recorded, never read as a proof: the state read decides.
func stopHireOrders(ctx context.Context, tb *tbcmd.Client, r *Repeat, sit *LiveSituation, name string) {
	rep, err := tb.Free(ctx, name)
	r.Marks.Add(map[string]any{"kind": "hire_combat_stop", "bot": name,
		"queued": rep.Queued, "refused": rep.Refused, "error": errText(err)})
	if err != nil {
		sit.logf("stop order to %s refused (%v); its own state decides", name, err)
	}
}

// clearHireSetupCombat waits a hire's fight out before its arena teleport: a
// hire whose own state reads in combat is told to drop its orders and polled
// out of combat for hireCombatWait, then teleported. It returns "" when the
// hire reads out of combat or cannot be read (no proof of a fight: the
// teleport's own answer decides), else the row's INVALID reason "hire <name>
// in combat at setup" — the trial is not run, its teardown still restores the
// kit. The last readable state comes back with it (the arrival polls may not
// read one), so a stop reason never loses a position this check saw.
func clearHireSetupCombat(ctx context.Context, tb *tbcmd.Client, r *Repeat, sit *LiveSituation, name string) (string, *hireSeenState) {
	b, readable := hireStateRow(ctx, tb, name)
	if !readable {
		return "", nil
	}
	seen := &hireSeenState{Map: b.Map, X: b.X, Y: b.Y, Z: b.Z}
	if !b.InCombat {
		return "", seen
	}
	sit.logf("hire %s starts the row in combat; dropping its orders and waiting up to %s", name, hireCombatWait)
	stopHireOrders(ctx, tb, r, sit, name)
	deadline := time.Now().Add(hireCombatWait)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		sleepCtx(ctx, hireCombatPoll)
		if ctx.Err() != nil {
			break
		}
		b, readable = hireStateRow(ctx, tb, name)
		if readable {
			seen = &hireSeenState{Map: b.Map, X: b.X, Y: b.Y, Z: b.Z}
		}
		switch {
		case !readable:
			r.Marks.Add(map[string]any{"kind": "hire_combat", "bot": name, "ok": true,
				"evidence": "the state read failed, so the teleport's own answer decides"})
			return "", seen
		case !b.InCombat:
			r.Marks.Add(map[string]any{"kind": "hire_combat", "bot": name, "ok": true,
				"evidence": fmt.Sprintf("out of combat before the teleport (waited up to %s)", hireCombatWait)})
			return "", seen
		}
	}
	if ctx.Err() != nil {
		return "", seen
	}
	why := fmt.Sprintf("hire %s in combat at setup", name)
	r.Marks.Add(map[string]any{"kind": "hire_combat", "bot": name, "ok": false,
		"evidence": fmt.Sprintf("%s: its own state still reads combat after a %s wait", why, hireCombatWait)})
	sit.logf("%s", why)
	return why, seen
}

// bringHires puts every hire of the repeat in the arena and proves each within hireArenaRadius yards. Each hire is teleported by
// name: `.tb tele party` with no leader is refused ambiguous-party as soon as the sender's character leads or
// commands more than one party (live dummy bench), and a name-less party teleport would also move bots that are not
// this trial's. A hire whose teleport was refused is asked to come. Arrival is read by the hire's guid first (a
// player row carries no name on this core), by name second. It returns "" when every hire stands in the arena, or the
// reason the repeat cannot be scored: a hire that is not there is an INVALID repeat, never a fight with a missing
// healer or tank.
func bringHires(ctx context.Context, tb *tbcmd.Client, r *Repeat, sit *LiveSituation, a *Arena) string {
	targets := hireTargets(r)
	refused := map[string]error{}
	retried := map[string]bool{}
	arrived := map[string]bool{} // ever proven (the hire_brought marks and the retry cap)
	held := map[string]bool{}    // the module accepted the stay order after that teleport
	// preSeen keeps each hire's own readable state from the pre-teleport fight
	// check: the arrival polls can fail to read it, and the stop reason must
	// still be able to name the map and position that check saw.
	preSeen := map[string]hireSeenState{}
	if a != nil {
		for _, h := range targets {
			why, seen := clearHireSetupCombat(ctx, tb, r, sit, h.name)
			if seen != nil {
				preSeen[h.name] = *seen
			}
			if why != "" {
				return why
			}
			if _, err := tb.Tele(ctx, h.name, uint32(a.Map), a.X, a.Y, a.Z); err != nil {
				refused[h.name] = err
				sit.logf("hire teleport of %s refused (%v); asking it to come", h.name, err)
				_, _ = tb.Come(ctx, h.name)
				continue
			}
			// Hold the hire where the teleport put it. The module's teleport
			// only starts the move; the bot's own AI is otherwise free to
			// follow its master or walk back to its own spot, and the units
			// read then never sees it within hireArenaRadius (AFTER-13 trials 1, 20, 21:
			// the hire's own state stood 0.06 yd from the arena while the
			// client's unit model still named 86 yd).
			held[h.name] = holdHire(ctx, tb, r, sit, h.name)
		}
	}
	lastDist := map[string]float64{}
	seenDist := map[string]bool{}
	// stateDist is the hire's own `.tb state` distance to the arena, read once
	// a second while it is awaited: a hire that never enters the unit list (or
	// leaves it at the 100-yard read limit) still leaves a track of where it
	// is, and the INVALID reason can name the distance instead of guessing.
	stateDist := map[string]float64{}
	seenState := map[string]bool{}
	// lastStateMap is each hire's newest readable state map, kept across a
	// failed poll for the stop reason. The arrival veto itself is per pass:
	// only a readable state in THIS pass may remove a hire.
	lastStateMap := map[string]uint32{}
	lastStateSeen := map[string]bool{}
	// The pre-teleport state read counts as a readable position: when every
	// arrival poll fails, the stop reason still names what it saw (smoke 7's
	// far hire read once before its teleport and not at all after).
	for name, seen := range preSeen {
		lastStateMap[name] = seen.Map
		lastStateSeen[name] = true
		if a != nil && seen.Map == uint32(a.Map) {
			stateDist[name] = math.Sqrt(sq(seen.X-a.X) + sq(seen.Y-a.Y) + sq(seen.Z-a.Z))
			seenState[name] = true
		}
	}
	start := sit.now()
	deadline := start.Add(45 * time.Second)
	for {
		units, err := r.Client.Units(ctx, 100)
		// inArena is this pass's proof, never a record of an earlier one: a
		// hire that was in the arena when a slower extra was still coming and
		// walked off since is not in the arena now.
		inArena := map[string]bool{}
		unitsIn := map[string]float64{}
		for _, h := range targets {
			if err != nil {
				continue
			}
			if u, ok := findHire(units, h); ok {
				lastDist[h.name] = u.Distance
				seenDist[h.name] = true
				if u.Distance <= hireArenaRadius {
					inArena[h.name] = true
					unitsIn[h.name] = u.Distance
				}
			}
		}
		// curDist survives the block: the arrival mark falls back to it when
		// the units row is missing. curSeen is this pass's readable state
		// rows; curWrong (this pass's other-map reads) is kept for the stop
		// reason as well.
		curDist := map[string]float64{}
		// curWrong is THIS pass's readable state that named another map,
		// hire -> the map it named (the timeout reason says both maps).
		curWrong := map[string]uint32{}
		if a != nil {
			var curSeen map[string]bool
			curDist, curSeen, curWrong = trackHirePositions(ctx, tb, r, targets, a,
				stateDist, seenState, lastStateMap, lastStateSeen)
			// The hire's own `.tb state` position is the server's record of
			// where it stands; the units read is the client's model and can
			// lag a teleport of another unit (it kept naming 86 yd while the
			// server held the hire 0.06 yd from the arena). THIS pass's state
			// distance inside the arena radius is the arrival proof, and only
			// when the module accepted the stay order: a bot told to stay and
			// refusing it is free to follow its master away the moment it is
			// measured. A state read that failed or named another map proves
			// nothing about now.
			for _, h := range targets {
				if inArena[h.name] || !curSeen[h.name] || !held[h.name] {
					continue
				}
				if d, ok := curDist[h.name]; ok && d <= hireArenaRadius {
					inArena[h.name] = true
				}
			}
			// A cached unit row never overrules this pass's own state read:
			// the client's model is exactly what lags a teleport (it kept
			// naming 86 yd while the server held the hire 0.06 yd away), and
			// the reverse — a near row that outlives the hire — would start
			// the trial without it. A hire whose own state is readable this
			// pass and contradicts the arena (farther than hireArenaRadius, or another
			// map) is not in the arena for this pass, whether or not another
			// hire needed the state proof. An unreadable state proves no
			// contradiction, so the unit row still stands for that hire.
			for _, h := range targets {
				if _, bad := curWrong[h.name]; bad {
					delete(inArena, h.name)
					continue
				}
				if d, ok := curDist[h.name]; curSeen[h.name] && ok && d > hireArenaRadius {
					delete(inArena, h.name)
				}
			}
		}
		if len(inArena) == len(targets) {
			for _, h := range targets {
				if arrived[h.name] {
					continue
				}
				arrived[h.name] = true
				d, source := lastDist[h.name], "units"
				if ud, ok := unitsIn[h.name]; ok {
					d = ud
				} else if cd, ok := curDist[h.name]; ok {
					d, source = cd, "state"
				}
				r.Marks.Add(map[string]any{"kind": "hire_brought", "bot": h.name, "distance": d, "source": source})
			}
			return ""
		}
		now := sit.now()
		if now.After(deadline) || ctx.Err() != nil {
			for _, h := range targets {
				if inArena[h.name] {
					continue
				}
				why := fmt.Sprintf("hire %s is not within %.0f yd of the arena", h.name, hireArenaRadius)
				wrongTo, freshMap := curWrong[h.name]
				lastTo, lastReadable := lastStateMap[h.name], lastStateSeen[h.name]
				switch {
				case refused[h.name] != nil:
					why += fmt.Sprintf(" (the teleport was refused: %v)", refused[h.name])
				case freshMap && a != nil:
					why += fmt.Sprintf(" (its own state places it on map %d, not the arena's map %d)",
						wrongTo, a.Map)
				case lastReadable && a != nil && lastTo != uint32(a.Map):
					// This pass's read failed: label the map as the last
					// readable one and keep the units distance, so a retry
					// that may have moved the hire is not called a fresh map.
					why += fmt.Sprintf(" (the last readable state placed it on map %d, not the arena's map %d",
						lastTo, a.Map)
					if seenDist[h.name] {
						why += fmt.Sprintf("; the units read last saw it at %.1f yd", lastDist[h.name])
					}
					why += "; the final state read was unavailable)"
				case seenDist[h.name] && seenState[h.name]:
					why += fmt.Sprintf(" (last seen at %.1f yd; its own state read says %.1f yd)",
						lastDist[h.name], stateDist[h.name])
				case seenDist[h.name]:
					why += fmt.Sprintf(" (last seen at %.1f yd)", lastDist[h.name])
				case seenState[h.name]:
					why += fmt.Sprintf(" (last seen at %.1f yd by its own state read)", stateDist[h.name])
				default:
					why += " (not in view within 100 yd and its own state read named no position)"
				}
				sit.logf("%s", why)
				return why
			}
		}
		// If the position teleport did not bring the hire within hireArenaRadius after
		// hireRetriedAfter, retry once with the form that lands it next to the
		// player: the position form only answers status=started, and the bot's
		// own AI is free to walk or run it off again. The INVALID reason then
		// names the distance the hire was last seen at.
		if a != nil && now.Sub(start) >= hireRetriedAfter {
			for _, h := range targets {
				if inArena[h.name] || retried[h.name] || refused[h.name] != nil {
					continue
				}
				retried[h.name] = true
				if r.Player == "" {
					sit.logf("hire %s not within %.0f yd after %s; no player name to teleport it to, retrying the position form", h.name, hireArenaRadius, hireRetriedAfter)
					if _, terr := tb.Tele(ctx, h.name, uint32(a.Map), a.X, a.Y, a.Z); terr != nil {
						refused[h.name] = terr
						_, _ = tb.Come(ctx, h.name)
						held[h.name] = false
					} else {
						held[h.name] = holdHire(ctx, tb, r, sit, h.name)
					}
					continue
				}
				sit.logf("hire %s not within %.0f yd after %s; retrying with a teleport to %s", h.name, hireArenaRadius, hireRetriedAfter, r.Player)
				_, terr := tb.TeleTo(ctx, h.name, r.Player)
				r.Marks.Add(map[string]any{"kind": "hire_retry", "bot": h.name, "form": "to_player", "error": errText(terr)})
				if terr != nil {
					refused[h.name] = terr
					_, _ = tb.Come(ctx, h.name)
					held[h.name] = false
				} else {
					held[h.name] = holdHire(ctx, tb, r, sit, h.name)
				}
			}
		}
		sleepCtx(ctx, time.Second)
	}
}

// holdHire orders a hire to stay where its teleport put it and reports
// whether the module accepted the order. The module's own order is the only
// way to stop the bot's AI: without it the bot follows its master or walks
// back to its own spot, and the client's unit model then never has it within
// hireArenaRadius of the arena. The order's answer is not a position proof (the reads
// below are); a refused order is logged and marked, and the hire's arrival is
// then only provable from the unit list, never from a single state sample it
// is free to leave.
func holdHire(ctx context.Context, tb *tbcmd.Client, r *Repeat, sit *LiveSituation, name string) bool {
	rep, err := tb.Stay(ctx, name)
	ok := err == nil && rep.Refused == 0
	queued := false
	if err != nil {
		sit.logf("stay order to %s refused (%v); its position decides", name, err)
	}
	for _, res := range rep.Results {
		if !strings.EqualFold(res.Bot, name) {
			continue
		}
		switch res.Status {
		case "queued":
			queued = true
		case "refused":
			ok = false
			sit.logf("stay order to %s refused (%s); only the unit list can prove its arrival", name, res.Code)
		}
	}
	// An answer that queued no order for THIS hire proves no hold, even with
	// no refusal row: an empty report is not an acceptance.
	ok = ok && queued
	if !ok && err == nil && rep.Refused == 0 {
		sit.logf("stay order to %s queued no order for it; only the unit list can prove its arrival", name)
	}
	r.Marks.Add(map[string]any{"kind": "hire_hold", "bot": name, "ok": ok,
		"queued": rep.Queued, "refused": rep.Refused, "error": errText(err)})
	return ok
}

// trackHirePositions logs each awaited hire's own position once a second
// (`.tb state <hire>`: x, y, z, map and the straight-line distance to the
// arena). A hire that leaves the server's 100-yard unit read still leaves this
// track, and the last distance is what an INVALID reason may name. A state
// read that fails or names no position leaves the previous track in place. It
// also returns THIS pass's own same-map observations: the arrival proof must
// never use a distance a read from an earlier pass left behind. wrongMap
// names the hires this pass's state read places on another map, while
// lastMap/lastSeen keep each hire's newest readable map across a failed poll
// for the stop reason only (never for the arrival veto).
func trackHirePositions(ctx context.Context, tb *tbcmd.Client, r *Repeat, targets []hireTarget, a *Arena, stateDist map[string]float64, seenState map[string]bool, lastMap map[string]uint32, lastSeen map[string]bool) (map[string]float64, map[string]bool, map[string]uint32) {
	curDist := map[string]float64{}
	curSeen := map[string]bool{}
	wrongMap := map[string]uint32{}
	for _, h := range targets {
		states, err := tb.State(ctx, h.name)
		if err != nil {
			continue
		}
		for _, b := range states {
			if !strings.EqualFold(b.Name, h.name) {
				continue
			}
			sameMap := a == nil || b.Map == uint32(a.Map)
			lastMap[h.name] = b.Map
			lastSeen[h.name] = true
			dist, hasDist := 0.0, false
			if a != nil && sameMap {
				dist = math.Sqrt(sq(b.X-a.X) + sq(b.Y-a.Y) + sq(b.Z-a.Z))
				hasDist = true
				stateDist[h.name] = dist
				seenState[h.name] = true
				curDist[h.name] = dist
				curSeen[h.name] = true
			}
			if a != nil && !sameMap {
				wrongMap[h.name] = b.Map
			}
			row := map[string]any{"kind": "hire_position", "bot": h.name,
				"x": round2(b.X), "y": round2(b.Y), "z": round2(b.Z), "map": b.Map, "same_map": sameMap}
			if hasDist {
				row["distance"] = round2(dist)
			}
			if b.DistMaster.Has {
				row["distance_master"] = b.DistMaster.Yards
			}
			r.Marks.Add(row)
			break
		}
	}
	return curDist, curSeen, wrongMap
}

// sq squares a float for the 3-D distance.
func sq(v float64) float64 { return v * v }

// hireEngineWait is how long a hire has to show engine=yes after the bench set it on in the arena. The module builds
// the bot's engine on its own tick once the bot stands in the world next to its master, so a bot that was just
// teleported needs a few ticks.
const hireEngineWait = 20 * time.Second

// proveHireEngines is the check every situation runs after its hires are in the arena; the tests of the situations that
// have no `.tb` channel replace it.
var proveHireEngines = ensureHireEngines

// ensureHireEngines proves every hire runs the bot engine before the fight: `.tb engine <bot> on` (which also clears a
// failed attempt and makes the module build the engine again, TbBotMgr.cpp SetEngine) and then the bot's own `.tb state`
// engine=yes. A hire with no engine never attacks (the attack order is refused no-engine), so the repeat is INVALID
// with the state the module reported, never a fight nobody fights. It returns "" when every hire runs it.
func ensureHireEngines(ctx context.Context, tb *tbcmd.Client, r *Repeat, sit *LiveSituation) string {
	for _, h := range hireTargets(r) {
		if _, err := tb.FreeTextEngine(ctx, h.name, true); err != nil {
			why := fmt.Sprintf("SKIPPED needs=bot_engine: .tb engine %s on: %v", h.name, err)
			sit.logf("%s", why)
			return why
		}
		deadline := sit.now().Add(hireEngineWait)
		last := "its state was never read"
		for {
			states, err := tb.State(ctx, h.name)
			if err != nil {
				last = "the state read failed: " + err.Error()
			}
			up := false
			for _, b := range states {
				if !strings.EqualFold(b.Name, h.name) {
					continue
				}
				if b.Engine {
					up = true
					break
				}
				last = "engine=no"
				if b.NoEngine {
					last = "engine=no, stuck=noengine"
				}
			}
			if up {
				r.Marks.Add(map[string]any{"kind": "hire_engine", "bot": h.name, "engine": true})
				break
			}
			if sit.now().After(deadline) || ctx.Err() != nil {
				why := fmt.Sprintf("SKIPPED needs=bot_engine: %s in the arena after .tb engine on: the state stays %s (the engine starts only while the bot stands next to its master on the master's map, and the master is alive)", h.name, last)
				r.Marks.Add(map[string]any{"kind": "hire_engine", "bot": h.name, "engine": false, "state": last})
				sit.logf("%s", why)
				return why
			}
			sleepCtx(ctx, time.Second)
		}
	}
	return ""
}

// findHire finds one hire in a unit list: by guid when it has one, by name otherwise.
func findHire(units []Unit, h hireTarget) (Unit, bool) {
	for _, u := range units {
		if h.guid != "" && canonGUID(u.GUID) == h.guid {
			return u, true
		}
	}
	if h.guid == "" {
		for _, u := range units {
			if equalFold(u.Name, h.name) {
				return u, true
			}
		}
	}
	return Unit{}, false
}

// hireNotBrought is the outcome of a repeat whose hire never stood in the arena.
func hireNotBrought(why string) map[string]any {
	return map[string]any{"ok": false, "ended": "hire_not_brought", "invalid_reason": why}
}
