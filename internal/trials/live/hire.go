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

// bringHires puts every hire of the repeat in the arena and proves each within 10 yards. Each hire is teleported by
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
	if a != nil {
		for _, h := range targets {
			if _, err := tb.Tele(ctx, h.name, uint32(a.Map), a.X, a.Y, a.Z); err != nil {
				refused[h.name] = err
				sit.logf("hire teleport of %s refused (%v); asking it to come", h.name, err)
				_, _ = tb.Come(ctx, h.name)
			}
		}
	}
	arrived := map[string]bool{}
	lastDist := map[string]float64{}
	seenDist := map[string]bool{}
	// stateDist is the hire's own `.tb state` distance to the arena, read once
	// a second while it is awaited: a hire that never enters the unit list (or
	// leaves it at the 100-yard read limit) still leaves a track of where it
	// is, and the INVALID reason can name the distance instead of guessing.
	stateDist := map[string]float64{}
	seenState := map[string]bool{}
	start := sit.now()
	deadline := start.Add(45 * time.Second)
	for {
		units, err := r.Client.Units(ctx, 100)
		for _, h := range targets {
			if arrived[h.name] || err != nil {
				continue
			}
			if u, ok := findHire(units, h); ok {
				lastDist[h.name] = u.Distance
				seenDist[h.name] = true
				if u.Distance <= 10 {
					arrived[h.name] = true
					r.Marks.Add(map[string]any{"kind": "hire_brought", "bot": h.name, "distance": u.Distance})
				}
			}
		}
		if len(arrived) == len(targets) {
			return ""
		}
		if a != nil {
			trackHirePositions(ctx, tb, r, targets, arrived, a, stateDist, seenState)
		}
		now := sit.now()
		if now.After(deadline) || ctx.Err() != nil {
			for _, h := range targets {
				if arrived[h.name] {
					continue
				}
				why := fmt.Sprintf("hire %s is not within 10 yd of the arena", h.name)
				if e := refused[h.name]; e != nil {
					why += fmt.Sprintf(" (the teleport was refused: %v)", e)
				} else if seenDist[h.name] {
					why += fmt.Sprintf(" (last seen at %.1f yd)", lastDist[h.name])
				} else if seenState[h.name] {
					why += fmt.Sprintf(" (last seen at %.1f yd by its own state read)", stateDist[h.name])
				} else {
					why += " (not in view within 100 yd and its own state read named no position)"
				}
				sit.logf("%s", why)
				return why
			}
		}
		// If the position teleport did not bring the hire within 10 yd after
		// hireRetriedAfter, retry once with the form that lands it next to the
		// player: the position form only answers status=started, and the bot's
		// own AI is free to walk or run it off again. The INVALID reason then
		// names the distance the hire was last seen at.
		if a != nil && now.Sub(start) >= hireRetriedAfter {
			for _, h := range targets {
				if arrived[h.name] || retried[h.name] || refused[h.name] != nil {
					continue
				}
				retried[h.name] = true
				if r.Player == "" {
					sit.logf("hire %s not within 10 yd after %s; no player name to teleport it to, retrying the position form", h.name, hireRetriedAfter)
					if _, terr := tb.Tele(ctx, h.name, uint32(a.Map), a.X, a.Y, a.Z); terr != nil {
						refused[h.name] = terr
						_, _ = tb.Come(ctx, h.name)
					}
					continue
				}
				sit.logf("hire %s not within 10 yd after %s; retrying with a teleport to %s", h.name, hireRetriedAfter, r.Player)
				_, terr := tb.TeleTo(ctx, h.name, r.Player)
				r.Marks.Add(map[string]any{"kind": "hire_retry", "bot": h.name, "form": "to_player", "error": errText(terr)})
				if terr != nil {
					refused[h.name] = terr
					_, _ = tb.Come(ctx, h.name)
				}
			}
		}
		sleepCtx(ctx, time.Second)
	}
}

// trackHirePositions logs each awaited hire's own position once a second
// (`.tb state <hire>`: x, y, z, map and the straight-line distance to the
// arena). A hire that leaves the server's 100-yard unit read still leaves this
// track, and the last distance is what an INVALID reason may name. A state
// read that fails or names no position leaves the previous track in place.
func trackHirePositions(ctx context.Context, tb *tbcmd.Client, r *Repeat, targets []hireTarget, arrived map[string]bool, a *Arena, stateDist map[string]float64, seenState map[string]bool) {
	for _, h := range targets {
		if arrived[h.name] {
			continue
		}
		states, err := tb.State(ctx, h.name)
		if err != nil {
			continue
		}
		for _, b := range states {
			if !strings.EqualFold(b.Name, h.name) {
				continue
			}
			sameMap := a == nil || b.Map == uint32(a.Map)
			dist, hasDist := 0.0, false
			if a != nil && sameMap {
				dist = math.Sqrt(sq(b.X-a.X) + sq(b.Y-a.Y) + sq(b.Z-a.Z))
				hasDist = true
				stateDist[h.name] = dist
				seenState[h.name] = true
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
