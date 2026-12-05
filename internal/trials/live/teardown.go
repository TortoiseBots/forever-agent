package live

// teardown.go: the repeat and trial teardown (a port of
// trl/live/teardown.py for the Forever serve).
//
// Per repeat: clear the forced role, kill every alive ledger summon and
// prove each state with a unit read, `.unaura all` on the player, leave the
// hire alone where the serve refuses hands on another player (recorded, never
// claimed), wait out of combat, and heal the player and the hire full.
// Per trial: the hire and the extras stand still (stay), drop their orders
// (free) and log out.
//
// A summon whose status cannot be read is UNKNOWN, never "none alive": the
// row fails and says why. Teardown rows live in the marks file; they never
// gate a repeat's verdict (Python's do not either).

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// noFightEnd reports the situation ends that mean no scored fight happened.
func noFightEnd(ended string) bool {
	switch ended {
	case "no arena", "no mobs", "no dummy", "no_fight", "dummy_down",
		"prepull", "meal", "debuff", "unsupported":
		return true
	}
	return false
}

// tbOf is the `.tb` client of a teardown: the runner's override (tests) or
// the serve-backed runner over the repeat's client.
func (r *Runner) tbOf(rep *Repeat) *tbcmd.Client {
	tbr := r.tbRunner
	if tbr == nil {
		tbr = NewTBRunner(rep.Client)
	}
	return tbcmd.NewClient(tbr)
}

// teardownCtx is a teardown's own context: it does not inherit the run's
// cancellation (Ctrl-C must not cancel the kills) and has its own deadline.
func (r *Runner) teardownCtx(parent context.Context) (context.Context, context.CancelFunc) {
	d := r.TeardownTimeout
	if d <= 0 {
		d = 2 * time.Minute
	}
	return context.WithTimeout(context.WithoutCancel(parent), d)
}

func (r *Runner) healWait() time.Duration {
	if r.TeardownWait > 0 {
		return r.TeardownWait
	}
	return 6 * time.Second
}

func (r *Runner) healPoll() time.Duration {
	if r.TeardownPoll > 0 {
		return r.TeardownPoll
	}
	return 500 * time.Millisecond
}

// repeatMobs is every guid the repeat must clean up: its own Guids.Mobs plus
// every ledgered summon not already torn down by an earlier repeat (the
// ledger is the kill list, an unclaimed spawn is in it too).
func (r *Runner) repeatMobs(rep *Repeat) []string {
	seen := map[string]bool{}
	var out []string
	add := func(g string) {
		v := normGUIDOf(g)
		if v == "" || seen[v] || r.reaped[v] {
			return
		}
		seen[v] = true
		out = append(out, g)
	}
	for _, g := range rep.Guids.Mobs {
		add(g)
	}
	for _, g := range rep.Ledger.SummonGUIDs() {
		add(g)
	}
	return out
}

// repeatTeardown cleans one repeat and returns its rows.
func (r *Runner) repeatTeardown(ctx context.Context, rep *Repeat) []map[string]any {
	rows := []map[string]any{}
	tb := r.tbOf(rep)
	// Only the lease decides whether teardown may touch the server: a Ctrl-C
	// is exactly when the kills must still go out.
	if rep.Guard != nil {
		rep.Guard.SetAbort(r.TeardownAbort)
	}
	if r.dry() {
		for _, guid := range rep.Ledger.SummonGUIDs() {
			if guid == "" {
				continue
			}
			rows = append(rows, map[string]any{"id": "mobs_dead", "ok": true, "value": []any{guid},
				"evidence": "dry run: summon " + guid + " not sent"})
		}
		if rep.Guids.Bot != "" {
			rows = append(rows, map[string]any{"id": "hire_removed", "ok": true,
				"value": rep.Guids.Bot, "evidence": "dry run: bot released"})
		}
		return rows
	}
	// The core's GM combat-log watch ends with the repeat: left running it would keep the session receiving the
	// party's combat packets into the next trial. off needs no unit; a core without the command refuses it and the
	// teardown goes on.
	if rep.Guard != nil {
		if err := rep.Guard.CombatLogWatch(ctx, "", "off"); err != nil && !IsDisconnected(err) {
			r.logf("%s rep%d: combat-log watch off: %v", rep.TrialID, rep.Index, err)
		}
	}
	// The forced role is cleared before anything else: a stale role would
	// drive the bot's next fight.
	if _, err := tb.RoleSelf(ctx, "clear"); err != nil && !IsDisconnected(err) {
		r.logf("%s rep%d: role self clear: %v", rep.TrialID, rep.Index, err)
	}
	_ = rep.Client.StopAttack(ctx)

	// Every ledgered summon of this repeat (Guids.Mobs and the ledger, the
	// unclaimed and out-of-window ones included); earlier repeats' mobs that
	// teardown already proved gone are not read again.
	only := r.repeatMobs(rep)
	states, stateErr := r.summonStates(ctx, rep.Client, only)
	killed := []any{}
	if stateErr != nil {
		rows = append(rows, map[string]any{"id": "mobs_dead", "ok": false, "value": nil,
			"evidence": "summons status UNKNOWN (rpc error): " + trimReason(stateErr.Error())})
		rep.Ledger.Add(map[string]any{"kind": "mob_leftover", "guids": only,
			"reason": "unknown: " + trimReason(stateErr.Error())})
	} else {
		for attempt := 0; attempt < 4; attempt++ {
			if rep.Guard.AbortReason() != "" {
				break
			}
			var pending []string
			for _, g := range only {
				if states[normGUIDOf(g)] == "alive" {
					pending = append(pending, normGUIDOf(g))
				}
			}
			if len(pending) == 0 {
				break
			}
			for _, g := range pending {
				if err := rep.Guard.Kill(ctx, g); err != nil {
					r.logf("%s rep%d: gm_kill %s: %v", rep.TrialID, rep.Index, g, err)
					continue
				}
				killed = append(killed, g)
			}
			sleepCtx(ctx, 1500*time.Millisecond)
			if states, stateErr = r.summonStates(ctx, rep.Client, only); stateErr != nil {
				break
			}
		}
		still, unknown := []string{}, []string{}
		verified := []any{}
		for _, g := range only {
			switch states[normGUIDOf(g)] {
			case "alive":
				still = append(still, normGUIDOf(g))
			case "unknown", "":
				unknown = append(unknown, normGUIDOf(g))
			default:
				verified = append(verified, normGUIDOf(g))
			}
		}
		evidence := fmt.Sprintf("killed %d, still alive: %s", len(killed), listOrNone(still))
		if len(unknown) > 0 {
			evidence += "; UNKNOWN (not in view, not proved dead): " + strings.Join(unknown, ", ")
		}
		if stateErr != nil {
			evidence += "; last status read: " + trimReason(stateErr.Error())
		}
		unidentified := rep.Unidentified > 0
		if unidentified {
			evidence += fmt.Sprintf("; UNIDENTIFIED: %d spawned unit(s) could not be claimed and cannot be killed", rep.Unidentified)
		}
		rows = append(rows, map[string]any{"id": "mobs_dead", "ok": len(still) == 0 && len(unknown) == 0 && stateErr == nil && !unidentified,
			"value": killed, "evidence": evidence, "verified": verified})
		for _, g := range verified {
			if v, _ := g.(string); v != "" {
				if r.reaped == nil {
					r.reaped = map[string]bool{}
				}
				r.reaped[v] = true
			}
		}
		for _, g := range still {
			rep.Ledger.Add(map[string]any{"kind": "mob_leftover", "guids": []any{g}, "reason": "still alive"})
		}
		for _, g := range unknown {
			rep.Ledger.Add(map[string]any{"kind": "mob_leftover", "guids": []any{g}, "reason": "unknown: not in view"})
		}
	}

	// The player's own auras go through the raw `.unaura all` (the core reads
	// it off the selection; the player is the session's own character).
	if rep.Guids.Player != "" {
		if err := rep.Guard.Send(ctx, "unaura", TargetSelf, rep.Guids.Player, "all"); err != nil {
			rows = append(rows, map[string]any{"id": "player_unaura", "ok": false, "value": nil,
				"evidence": trimReason(err.Error())})
		} else {
			rows = append(rows, map[string]any{"id": "player_unaura", "ok": true, "value": "all",
				"evidence": ".unaura all on self"})
		}
	}
	// The hire's auras: the serve's GM hands act on this session's own
	// character only, so a hire's aura cannot be stripped. The row records
	// the server's own refusal; it is never claimed as done.
	if hire := rep.Guids.Bot; hire != "" {
		row := map[string]any{"id": "hire_unaura", "ok": false, "value": nil,
			"evidence": "not attempted: no aura read of the hire"}
		if u, err := rep.Client.Unit(ctx, hire); err == nil {
			if auras := sortedSpellIDs(u.Raw["auras"]); len(auras) > 0 {
				spell := int(intOf(auras[0]))
				if rerr := rep.Guard.RemoveAura(ctx, hire, spell); rerr != nil {
					row["evidence"] = "the serve refused gm_aura on the hire: " + trimReason(rerr.Error())
				} else {
					row["ok"], row["evidence"] = true, "gm_aura removed the hire's aura"
				}
			} else {
				row["evidence"] = "the hire holds no aura (unit read)"
			}
		}
		rows = append(rows, row)
	}

	// Out of combat before the refill: a heal in combat is a fight action.
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if !anyInCombat(ctx, rep.Client) {
			break
		}
		sleepCtx(ctx, time.Second)
	}
	rows = append(rows, r.healFull(ctx, rep, tb))
	return rows
}

// killTeardownSummons kills every ledgered summon of the trial a repeat
// teardown did not prove gone, through the guard's gm_kill hand (the command
// the repeat teardown uses). It runs before the trial teardown touches a bench
// character's kit: a summon left alive keeps its target fighting, and the
// module refuses a removal on a character in combat (smoke 5, 2026-12-03). It
// never claims a kill it did not verify: a summon still alive or unreadable
// after the attempts is left to the character's own fight wait.
func (r *Runner) killTeardownSummons(ctx context.Context, rep *Repeat) {
	if rep == nil || rep.Client == nil || rep.Guard == nil || r.dry() {
		return
	}
	only := r.repeatMobs(rep)
	if len(only) == 0 {
		return
	}
	states, err := r.summonStates(ctx, rep.Client, only)
	if err != nil {
		return
	}
	for range 2 {
		var pending []string
		for _, g := range only {
			if states[normGUIDOf(g)] == "alive" {
				pending = append(pending, normGUIDOf(g))
			}
		}
		if len(pending) == 0 {
			return
		}
		sent := false
		for _, g := range pending {
			if err := rep.Guard.Kill(ctx, g); err != nil {
				r.logf("%s: gm_kill %s at the trial teardown: %v", rep.TrialID, g, err)
				continue
			}
			sent = true
		}
		if !sent {
			return
		}
		sleepCtx(ctx, 1500*time.Millisecond)
		if states, err = r.summonStates(ctx, rep.Client, only); err != nil {
			return
		}
	}
}

// summonStates maps guid -> alive|dead|gone|unknown. A read failure is the
// caller's UNKNOWN, never "gone".
func (r *Runner) summonStates(ctx context.Context, client *Client, guids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(guids) == 0 {
		return out, nil
	}
	rows, err := client.Units(ctx, 60)
	if err != nil {
		return out, err
	}
	byGUID := map[string]Unit{}
	for _, u := range rows {
		byGUID[normGUIDOf(u.GUID)] = u
	}
	for _, g := range guids {
		v := normGUIDOf(g)
		if v == "" {
			continue
		}
		if u, ok := byGUID[v]; ok {
			if u.Dead {
				out[v] = "dead"
			} else {
				out[v] = "alive"
			}
			continue
		}
		u, err := client.Unit(ctx, v)
		if err != nil {
			if notInView(err) {
				out[v] = "gone"
				continue
			}
			return out, err
		}
		if u.Dead {
			out[v] = "dead"
		} else {
			out[v] = "alive"
		}
	}
	return out, nil
}

func anyInCombat(ctx context.Context, client *Client) bool {
	rows, err := client.Units(ctx, 40)
	if err != nil {
		return true // an unreadable list is not "nobody fights"
	}
	for _, u := range rows {
		if u.InCombat {
			return true
		}
	}
	return false
}

// endTeardownFight ends every fight a bench character is still in once the
// trial's own summons are dead. The units that keep such a fight alive are the
// ones the bench never summoned: a world mob that wandered into the arena and
// was attacked (or attacked the bench). Smoke 6 (2026-12-04, zero-rage
// opening) left Bnwar in combat for minutes on a Shadowmaw Panther that
// wandered in, and `.combatstop` cannot end a fight a live mob restarts the
// moment the character leaves it.
//
// The attackers are read from the unit rows, never assumed: a creature whose
// target is a bench character, and the creature a fighting bench character
// targets. Each is named to the guard as a fight creature (never as a trial
// unit the other hands may touch) and made to evade/leash with gm_evade. Only
// that hand is allowed at a creature the bench did not summon: a world
// creature is NEVER killed (its guid is in no journal, so the guard refuses a
// gm_kill at it). When the evade cannot be proved and the bench character is
// still in combat, that character is marked (Provisioner.markStuck), its
// journal is kept, and the returned map stops the sweep with a line naming the
// creature (entry, guid). Nothing is claimed on a read that fails: the gear
// steps' own fight rule still decides, exactly as before.
func (r *Runner) endTeardownFight(ctx context.Context, rep *Repeat, prov *Provisioner, hires []hireTarget) map[string]string {
	blocked := map[string]string{}
	if rep == nil || rep.Client == nil || rep.Guard == nil || r.dry() {
		return blocked
	}
	// Whatever happens below, the fight allowlist is emptied when the step is
	// done: a creature named for this fight end is reachable by gm_evade only
	// while it runs.
	defer func() {
		clearCtx, cancel := r.teardownCtx(ctx)
		if err := rep.Guard.ClearFightCreatures(clearCtx); err != nil {
			r.logf("%s: fight_units clear: %v", rep.TrialID, err)
		}
		cancel()
	}()
	units, err := rep.Client.Units(ctx, 60)
	if err != nil {
		rep.Ledger.Add(map[string]any{"kind": "fight_end", "ok": false,
			"evidence": "the unit read failed, so no attacker can be named: " + trimReason(err.Error())})
		return blocked
	}
	byGUID := map[string]Unit{}
	for _, u := range units {
		if g := normGUIDOf(u.GUID); g != "" {
			byGUID[g] = u
		}
	}
	// `units` never lists the session's own character: its row comes from the
	// status read, and its target can be the creature it fights.
	playerName := ""
	if st, serr := rep.Client.StatusOf(ctx); serr == nil {
		playerName = st.Character
		if g := normGUIDOf(st.GUID); g != "" {
			if _, ok := byGUID[g]; !ok {
				byGUID[g] = Unit{GUID: st.GUID, Type: "player", InCombat: st.InCombat, Target: st.Target}
			}
		}
	}
	if playerName == "" {
		playerName = rep.Player
	}
	bench := map[string]bool{}
	benchName := map[string]string{}
	addBench := func(g, name string) string {
		v := normGUIDOf(g)
		if v == "" {
			return ""
		}
		bench[v] = true
		if strings.TrimSpace(name) != "" {
			benchName[v] = name
		}
		return v
	}
	addBench(rep.Guids.Player, playerName)
	addBench(rep.Guids.Bot, rep.BotName)
	addBench(rep.Guids.Pet, "")
	for i, e := range rep.Guids.Extras {
		name := ""
		if i < len(rep.ExtraNames) {
			name = rep.ExtraNames[i]
		}
		addBench(e, name)
	}
	for _, h := range hires {
		if addBench(h.guid, h.name) == "" && prov != nil {
			addBench(prov.benchGUIDOf(ctx, h.name), h.name)
		}
	}
	// A creature still fighting the bench: it must be in combat ITSELF and its
	// own target must be a bench character. A selection alone proves nothing (a
	// player can select a passing critter mid-fight), and a creature that is
	// not in combat is not what keeps a character in the fight.
	attackers := []string{}
	seen := map[string]bool{}
	add := func(g string) {
		v := normGUIDOf(g)
		if v == "" || bench[v] || seen[v] {
			return
		}
		// A player row never fights the bench on its own: a real player near
		// the arena is the stranger check's business, never a fight end's.
		if u, ok := byGUID[v]; ok && (strings.EqualFold(u.Type, "player") || strings.EqualFold(u.Type, "activeplayer")) {
			return
		}
		seen[v] = true
		attackers = append(attackers, v)
	}
	for _, u := range units {
		if !u.InCombat || u.Dead || bench[normGUIDOf(u.GUID)] {
			continue
		}
		if strings.EqualFold(u.Type, "player") || strings.EqualFold(u.Type, "activeplayer") {
			continue
		}
		if bench[normGUIDOf(u.Target)] {
			add(u.GUID)
		}
	}
	if len(attackers) == 0 {
		return blocked
	}
	// Each evade waits the serve's own settle; keep the whole step bounded so
	// the teardown's gear work still has its window.
	const maxFights = 4
	done := 0
	for _, g := range attackers {
		if done >= maxFights || ctx.Err() != nil {
			break
		}
		done++
		u := byGUID[g]
		what := fmt.Sprintf("%s (entry %d, guid %s)", u.Name, u.Entry, g)
		// The snapshot is not evidence enough for an irreversible hand: read
		// the creature again and require it still in combat and still fighting
		// a bench character. A relationship that cannot be proved now sends
		// nothing.
		fresh, ferr := r.unitNow(ctx, rep.Client, g)
		if ferr != nil || fresh.Dead || !fresh.InCombat || !bench[normGUIDOf(fresh.Target)] {
			ev := what + ": the fight is no longer proved by a fresh unit read; nothing was sent"
			if ferr != nil {
				ev = what + ": the unit read failed (" + trimReason(ferr.Error()) + "); nothing was sent"
			}
			rep.Ledger.Add(map[string]any{"kind": "fight_end", "guid": g, "entry": u.Entry,
				"action": "", "ok": false, "evidence": ev})
			continue
		}
		rep.Guard.AddFightCreature(g)
		action := "evade"
		ok := true
		ev := what + " made to evade"
		if eerr := rep.Guard.EvadeFightCreature(ctx, g); eerr != nil {
			// A failed evade can still have ended the fight, and a creature can
			// stop fighting on its own: only a fresh read says whether it did.
			// There is no kill fallback: a world creature is not the bench's.
			after, aerr := r.unitNow(ctx, rep.Client, g)
			switch {
			case aerr != nil:
				ok = false
				ev = what + ": the evade failed and the unit read that would prove the end failed (" + trimReason(aerr.Error()) + "); nothing was killed (" + trimReason(eerr.Error()) + ")"
			case after.Dead || !after.InCombat || !bench[normGUIDOf(after.Target)]:
				ev = what + ": the evade answered an error but a fresh read shows it no longer fights a bench character; nothing was killed"
			default:
				ok = false
				ev = what + ": the evade failed (" + trimReason(eerr.Error()) + ") and it still fights a bench character; it is not killed (a world creature is not the bench's)"
			}
		}
		rep.Ledger.Add(map[string]any{"kind": "fight_end", "guid": g, "entry": u.Entry,
			"action": action, "ok": ok, "evidence": ev})
	}
	// A read taken after the evades proves the end, never the call's return.
	// The creatures still fighting are read again: that row is what the stop
	// line names when the fight outlasts the evade.
	stillAttackers := map[string]string{} // creature guid -> bench guid it fights
	if rows, rerr := rep.Client.Units(ctx, 60); rerr == nil {
		for _, u := range rows {
			g, t := normGUIDOf(u.GUID), normGUIDOf(u.Target)
			if g == "" || bench[g] || !u.InCombat || u.Dead || !bench[t] {
				continue
			}
			if strings.EqualFold(u.Type, "player") || strings.EqualFold(u.Type, "activeplayer") {
				continue
			}
			byGUID[g] = u
			stillAttackers[t] = g
		}
	} else {
		for _, g := range attackers {
			if u := byGUID[g]; u.InCombat && !u.Dead && bench[normGUIDOf(u.Target)] {
				stillAttackers[normGUIDOf(u.Target)] = g
			}
		}
	}
	for b := range bench {
		u, ok := byGUID[b]
		if !ok || !u.InCombat {
			continue
		}
		ended, readable := r.waitOutOfCombat(ctx, rep.Client, b, 12*time.Second)
		ev := "out of combat after the attackers left"
		rowOK := readable && ended
		if !readable {
			ev = "the unit row cannot be read after the fight end, so the end is not proved"
		} else if !ended {
			name := benchName[b]
			if name == "" {
				name = b
			}
			attacker := stillAttackers[b]
			if a, ok := byGUID[attacker]; attacker != "" && ok && (a.Name != "" || a.Entry != 0) {
				why := fmt.Sprintf("%s is still in combat with %s (entry %d, guid %s): the evade/leash did not end it, the creature is not killed (a world creature is not the bench's), its journal is kept and no later trial starts",
					name, a.Name, a.Entry, attacker)
				ev = why
				blocked[name] = why
				if prov != nil {
					prov.markStuck(name, why, nil)
				}
			} else {
				why := fmt.Sprintf("%s is still in combat after the evade/leash and no attacker can be named; its journal is kept and no later trial starts", name)
				ev = why
				blocked[name] = why
				if prov != nil {
					prov.markStuck(name, why, nil)
				}
			}
		}
		rep.Ledger.Add(map[string]any{"kind": "fight_settle", "guid": b, "ok": rowOK, "evidence": ev})
	}
	return blocked
}

// unitNow is one fresh unit read, bounded on its own.
func (r *Runner) unitNow(ctx context.Context, client *Client, guid string) (Unit, error) {
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return client.Unit(tctx, guid)
}

// waitOutOfCombat polls one unit row until it reads out of combat or wait is
// spent. (true, true) means it read out of combat, (false, true) that it still
// fights, (false, false) that no row could be read.
func (r *Runner) waitOutOfCombat(ctx context.Context, client *Client, guid string, wait time.Duration) (bool, bool) {
	deadline := time.Now().Add(wait)
	for {
		tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		u, err := client.Unit(tctx, guid)
		cancel()
		if err != nil {
			return false, false
		}
		if !u.InCombat {
			return true, true
		}
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			return false, true
		}
		sleepCtx(ctx, 500*time.Millisecond)
	}
}

// healFull refills the player (gm_set_hp with the character's own maximum,
// the only value that leaves the maximum alone), the hire and the extras (the
// module's hurt command at 100 percent, by name). Every unit is then read
// back by its recorded guid and must be at full health: an acknowledged but
// unapplied refill, or an unreadable unit, fails the row.
func (r *Runner) healFull(ctx context.Context, rep *Repeat, tb *tbcmd.Client) map[string]any {
	ok := true
	var evidence []string
	fail := func(format string, args ...any) {
		ok = false
		evidence = append(evidence, fmt.Sprintf(format, args...))
	}
	self := rep.Guids.Player
	st, err := rep.Client.StatusOf(ctx)
	if err != nil {
		return map[string]any{"id": "healed_full", "ok": false, "value": nil,
			"evidence": "status unreadable: " + trimReason(err.Error())}
	}
	if self != "" && st.MaxHealth > 0 {
		if err := rep.Guard.SetHP(ctx, self, int(st.MaxHealth)); err != nil {
			return map[string]any{"id": "healed_full", "ok": false, "value": nil,
				"evidence": "gm_set_hp self: " + trimReason(err.Error())}
		}
	}
	type target struct{ label, name, guid string }
	var targets []target
	if self != "" {
		targets = append(targets, target{"self", "", self})
	}
	if rep.Guids.Bot != "" {
		targets = append(targets, target{"hire", rep.BotName, rep.Guids.Bot})
	}
	for i, g := range rep.Guids.Extras {
		name := ""
		if i < len(rep.ExtraNames) {
			name = rep.ExtraNames[i]
		}
		targets = append(targets, target{fmt.Sprintf("extra%d", i+1), name, g})
	}
	for _, tg := range targets {
		if tg.name == "" {
			continue
		}
		if _, err := hurtRaised(ctx, tb, r.Ledger, tg.name, 100, r.healWait(), r.healPoll()); err != nil {
			fail(".tb hurt %s 100: %s", tg.name, trimReason(err.Error()))
		}
	}
	for _, tg := range targets {
		if tg.name == "" && tg.label != "self" {
			fail("%s has no name to refill: not proved full", tg.label)
			continue
		}
		hp, max, rerr := r.waitFull(ctx, rep.Client, tg.guid)
		switch {
		case rerr != nil:
			fail("%s %s unreadable after the refill: %s", tg.label, tg.guid, trimReason(rerr.Error()))
		case hp < max:
			fail("%s %s at %d/%d after the refill", tg.label, tg.guid, hp, max)
		}
	}
	if ok {
		evidence = append(evidence, fmt.Sprintf("%d unit(s) read back at full health after the refill", len(targets)))
	}
	return map[string]any{"id": "healed_full", "ok": ok, "value": int(st.MaxHealth),
		"evidence": strings.Join(evidence, "; ")}
}

// reviveHireIfDead is the teardown's revive: a hire the trial left dead (or
// whose corpse the fight produced) is raised with the module's own `.tb
// revive` and proved alive by a fresh `.tb state` before the item clear
// touches it. An unreadable state is no proof of death: nothing is raised
// then, and the release loop's own reads decide. A failed or unproved revive
// says so; the caller blocks the character, so no later trial starts on a
// corpse.
func (r *Runner) reviveHireIfDead(ctx context.Context, tb *tbcmd.Client, name string) (bool, string) {
	return reviveDeadHire(ctx, tb, r.Ledger, name, r.healWait(), r.healPoll())
}

// reviveDeadHire raises a character a fresh `.tb state` proves dead with the
// module's own `.tb revive` (a name the module resolves inside the party) and
// proves it alive by another `.tb state`, bounded by wait and poll. An
// unreadable state is no proof of death: nothing is raised then. It is the one
// revive routine: the teardown's (reviveHireIfDead, before the item clear) and
// the sweep start's (bots.go startRevive, before a character's first trial).
func reviveDeadHire(ctx context.Context, tb *tbcmd.Client, ledger *Ledger, name string, wait, poll time.Duration) (bool, string) {
	if tb == nil {
		return true, ""
	}
	bots, err := tb.State(ctx, name)
	if err != nil {
		return true, ""
	}
	dead := false
	for _, b := range bots {
		if strings.EqualFold(b.Name, name) {
			dead = b.State == "dead"
			break
		}
	}
	if !dead {
		return true, ""
	}
	return reviveProvenDead(ctx, tb, ledger, name, wait, poll)
}

// reviveProvenDead is the revive itself: the caller's fresh `.tb state` proved
// the character dead, so the module's `.tb revive` is sent at once (no second
// death read between the proof and the command) and an alive answer is proved
// by another `.tb state`, bounded by wait and poll. It is shared by the
// teardown's revive and the sweep's start raise so neither can lose a proved
// death to a dropped read.
func reviveProvenDead(ctx context.Context, tb *tbcmd.Client, ledger *Ledger, name string, wait, poll time.Duration) (bool, string) {
	rep, rerr := tb.Revive(ctx, name)
	if ledger != nil {
		ledger.Add(map[string]any{"kind": "revived", "bot": name, "reply": fmt.Sprint(rep), "error": errText(rerr)})
	}
	if rerr != nil {
		return false, ".tb revive " + name + ": " + tbErrText(rerr, nil)
	}
	return awaitAlive(ctx, tb, ledger, name, wait, poll)
}

// raiseForced is the raise of a bot the module itself refused as dead
// (botDeadRefusal): a state read may still say alive and the refusal outranks
// it, so `.tb revive` is sent at once and proved by awaitAlive. A revive the
// module refuses for a character that a fresh state read shows alive needs no
// raise: the caller sends its step again and that answer decides.
func raiseForced(ctx context.Context, tb *tbcmd.Client, ledger *Ledger, name string, wait, poll time.Duration) (bool, string) {
	rep, rerr := tb.Revive(ctx, name)
	if ledger != nil {
		ledger.Add(map[string]any{"kind": "revived", "bot": name, "forced": true, "reply": fmt.Sprint(rep), "error": errText(rerr)})
	}
	if rerr != nil {
		if bots, serr := tb.State(ctx, name); serr == nil && botAlive(bots, name) {
			return true, ""
		}
		return false, ".tb revive " + name + ": " + tbErrText(rerr, nil)
	}
	return awaitAlive(ctx, tb, ledger, name, wait, poll)
}

// awaitAlive proves a revive: a fresh `.tb state` must show the character
// alive, read again every poll until wait is spent.
func awaitAlive(ctx context.Context, tb *tbcmd.Client, ledger *Ledger, name string, wait, poll time.Duration) (bool, string) {
	deadline := time.Now().Add(wait)
	for {
		if cerr := ctx.Err(); cerr != nil {
			return false, "the revive of " + name + " cannot be proved alive: " + cerr.Error()
		}
		if bots, serr := tb.State(ctx, name); serr == nil && botAlive(bots, name) {
			if ledger != nil {
				ledger.Add(map[string]any{"kind": "revived", "bot": name, "ok": true,
					"evidence": name + " is alive after .tb revive"})
			}
			return true, ""
		}
		if !time.Now().Before(deadline) {
			return false, name + " is still dead after .tb revive"
		}
		time.Sleep(poll)
	}
}

// botAlive reports that the state rows name the character and do not read dead.
func botAlive(bots []tbcmd.BotState, name string) bool {
	for _, b := range bots {
		if strings.EqualFold(b.Name, name) {
			return b.State != "dead"
		}
	}
	return false
}

// botDeadRefusal reports the module's refusal of a step because the character
// is dead: an equip or unequip answer names EQUIP_ERR_PLAYER_DEAD (player_dead),
// a hurt answer says "<name> is dead". The error and the answer lines are read
// together.
func botDeadRefusal(err error, texts ...string) bool {
	parts := append([]string{}, texts...)
	if err != nil {
		parts = append(parts, err.Error())
	}
	low := strings.ToLower(strings.Join(parts, " "))
	return strings.Contains(low, "player_dead") || strings.Contains(low, "player dead") || strings.Contains(low, "is dead")
}

// botNotRaised is a bench character a gear or hurt step could not raise. The
// step is not sent again, nothing is put back or removed on the character, and
// the caller keeps its journal records for the next setup, which raises the
// character and replays them.
type botNotRaised struct {
	Name  string
	Why   string
	Cause error
}

func (e *botNotRaised) Error() string {
	msg := e.Name + " is dead and cannot be revived (" + e.Why + ")"
	if e.Cause != nil {
		msg += ": " + e.Cause.Error()
	}
	return msg
}

func (e *botNotRaised) Unwrap() error { return e.Cause }

// asBotNotRaised reports whether err is, or wraps, a botNotRaised.
func asBotNotRaised(err error) (*botNotRaised, bool) {
	var nr *botNotRaised
	if errors.As(err, &nr) {
		return nr, true
	}
	return nil, false
}

// hurtRaised is FreeTextHurt for a bench bot: a refusal the module gives
// because the bot is dead raises it once (raiseForced) and sends the hurt
// again. A bot that cannot be raised answers with a botNotRaised error.
func hurtRaised(ctx context.Context, tb *tbcmd.Client, ledger *Ledger, name string, pct uint8, wait, poll time.Duration) ([]string, error) {
	lines, err := tb.FreeTextHurt(ctx, name, pct)
	if !botDeadRefusal(err, lines...) {
		return lines, err
	}
	if ok, why := raiseForced(ctx, tb, ledger, name, wait, poll); !ok {
		return lines, &botNotRaised{Name: name, Why: why, Cause: err}
	}
	return tb.FreeTextHurt(ctx, name, pct)
}

// noteGearUnproved records that a gate before the clear kept the teardown
// from checking the character's gear at all. It is not a difference (the worn
// read was never taken), so it does not stop the sweep the way a failed check
// does; the character is blocked, so no later trial fights on gear the bench
// could not prove, and the problem names the missing proof instead of hiding
// it. The ownership gate is kept: a foreign session is never read or touched.
func (r *Runner) noteGearUnproved(rep *Repeat, name, why string, problems *[]string, blocked map[string]string) {
	if _, ok := rep.GearBefore[strings.ToLower(strings.TrimSpace(name))]; !ok {
		return
	}
	ev := "the gear check could not run: " + why
	if r.gearUnproved == nil {
		r.gearUnproved = map[string]string{}
	}
	r.gearUnproved[name] = ev
	*problems = append(*problems, "gear of "+name+" not proved: "+trimReason(ev))
	if prev := blocked[name]; prev != "" {
		blocked[name] = prev + "; gear not proved"
	} else {
		blocked[name] = "gear not proved: " + trimReason(ev)
	}
	rep.Ledger.Add(map[string]any{"kind": "gear_restored", "bot": name, "ok": false, "evidence": ev})
}

// noteBotKept records a hire the teardown could not raise: the trial is INVALID
// with the reason, and the character's gear records stay in its journal. The
// character is not blocked, so the next setup raises it and replays them.
func (r *Runner) noteBotKept(name, why string) {
	if r.gearUnproved == nil {
		r.gearUnproved = map[string]string{}
	}
	r.gearUnproved[name] = "dead and not revived, so its gear was not checked and its records are kept for the next setup (" + trimReason(why) + ")"
}

// noteGearNotRestored records a character whose own gear the teardown could
// not prove back; RunTrial turns the trial INVALID and the sweep stops.
func (r *Runner) noteGearNotRestored(name, why string) {
	if r.gearNotRestored == nil {
		r.gearNotRestored = map[string]string{}
	}
	r.gearNotRestored[name] = why
}

// waitFull reads one unit by guid until it is at full health or the wait is
// over; it returns the last health read (an error when no read worked).
func (r *Runner) waitFull(ctx context.Context, client *Client, guid string) (hp, max uint32, err error) {
	deadline := time.Now().Add(r.healWait())
	for {
		u, uerr := client.Unit(ctx, guid)
		if uerr != nil {
			err = uerr
		} else if u.MaxHealth > 0 {
			hp, max, err = u.Health, u.MaxHealth, nil
			if hp >= max {
				return hp, max, nil
			}
		} else {
			err = fmt.Errorf("no max health on the unit row")
		}
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			return hp, max, err
		}
		time.Sleep(r.healPoll())
	}
}

// trialTeardown releases the trial's hires at trial end: stay, free, logout
// for every character the trial acquired, with the module's own answers
// ledgered. It returns what it could not prove (items not cleared, a logout
// the module refused, a session it could not tie to this run, the player's
// gear not restored, the forced role not cleared). It never changes a verdict.
// trialTeardownWith also names the CHARACTER each failure left dirty, so the
// next trial on that character is blocked (blocked.go) while the others run.
// A hire's session is logged out only when the bench's record and the
// module's live binding still agree it is the session this run logged in
// (sessions.go): between acquisition and teardown it may have ended and the
// character logged in again, and that session is not the bench's.
func (r *Runner) trialTeardown(ctx context.Context, rep *Repeat, trialID string) []string {
	problems, _ := r.trialTeardownWith(ctx, rep, trialID)
	return problems
}

// trialTeardownWith is trialTeardown plus the per-character block reasons.
func (r *Runner) trialTeardownWith(ctx context.Context, rep *Repeat, trialID string) ([]string, map[string]string) {
	if r.dry() {
		return nil, nil
	}
	if rep.Guard != nil {
		rep.Guard.SetAbort(r.TeardownAbort)
	}
	var problems []string
	blocked := map[string]string{}
	tb := r.tbOf(rep)
	// The list is the acquired-character registry (filled at login), never a
	// filtered setup document: a hire that logged in and then failed its
	// party identity check is still logged out and cleared here.
	hires := acquiredHires(rep)
	prov := &Provisioner{Client: rep.Client, TB: tb, Ledger: rep.Ledger, Server: r.Server,
		GrantPath: rep.GrantPath, GrantPerCharacter: rep.GrantPerCharacter, Player: rep.Player,
		Guard: rep.Guard, Account: rep.Account, SessionPath: rep.SessionPath, Trial: rep.TrialID,
		Repeat: rep.Index, Baseline: rep.RunBaseline, OnBench: rep.OnBench, Run: rep.Run,
		Blocked: rep.Blocked,
		// Every teardown call gets its own bounded context: a clear with one
		// recorded copy per item costs a read and a removal per copy, and a
		// budget shared by the whole phase expired mid-clear in the live
		// 2026-12-03 smoke, leaving the last removes (and every call after
		// them) answered "cancelled: the call was aborted and the connection is
		// closed". The factory carries no parent deadline on purpose: the
		// phase deadline bounds the teardown as a whole, never one call that
		// has already started.
		Step: func() (context.Context, context.CancelFunc) {
			return context.WithCancel(context.WithoutCancel(ctx))
		},
		Timeout: r.TeardownStep,
	}
	if prov.Server == "" {
		prov.Server = rep.Server
	}
	if prov.Account == "" {
		prov.Account = r.Account
	}
	// The bench's own fight ends before ANY gear move, the player's included:
	// every summon a repeat teardown did not prove gone is killed (the trial's
	// summons are the bench's units), then every creature still fighting a
	// bench character is made to leave the fight with an evade/leash. The
	// module refuses every removal on a character in combat, and a world mob
	// that wandered into the arena (smoke 6, 2026-12-04) is not in the ledger:
	// killing only the summons left Bnwar in combat for minutes, and
	// `.combatstop` cannot end a fight a live mob restarts. A world creature is
	// never killed; a fight the evade cannot end marks the character (its
	// journal is kept) and stops the sweep, naming the creature.
	summonsCtx, cancelSummons := r.teardownCtx(ctx)
	r.killTeardownSummons(summonsCtx, rep)
	cancelSummons()
	fightCtx, cancelFight := r.teardownCtx(ctx)
	fightBlocked := r.endTeardownFight(fightCtx, rep, prov, hires)
	cancelFight()
	for name, why := range fightBlocked {
		problems = append(problems, "fight of "+name+" not ended: "+why)
	}
	// The player's own gear goes back, and the kit copies the bench gave are
	// removed, FIRST: the undo list is the trial's own record (playergear.go),
	// and the session that answers `.tb gear <player> show` is the bench's own
	// connection, the one an interrupted run or a closed agent session ends
	// first. The hires' item work below needs the same session and may take a
	// whole teardown window per hire, so the player's record is settled before
	// anything that could outlive the connection. A copy the bench did not
	// create is never removed; a move that cannot be undone stays in the
	// record for the next run.
	//
	// Each step gets a fresh bounded teardown context of its own, and an
	// aborted call is retried on a live one instead of counting as an attempt:
	// a teardown that spent its single budget left the last moves answering
	// "cancelled: the call was aborted and the connection is closed". When
	// nothing answers, the record is not settled, the trial is INVALID and the
	// sweep stops before the next trial of this character.
	player := ""
	if st, serr := rep.Client.StatusOf(ctx); serr == nil {
		player = st.Character
	}
	if player == "" {
		// The live status read can fail after the setup already moved the
		// player's gear (a transient read, not a proof nothing moved): the
		// record names the character the setup used, and the module's own
		// gear read is proved by that name.
		player = rep.Player
	}
	if player != "" {
		path := rep.PlayerGearPath
		if strings.TrimSpace(path) == "" {
			path = playerGearPath(prov.Server, player)
		}
		res := restorePlayerGear(ctx, rep, tb, path, player, r.teardownCtx)
		rep.Ledger.Add(map[string]any{"kind": "player_gear_restored", "player": player,
			"ok": res.OK && res.Diff == "", "evidence": res.Evidence})
		switch {
		case res.Lost != nil:
			// The session is gone: the record was not settled and only a live
			// session can finish it. The trial is INVALID and no later trial
			// starts on the kit copies this one left.
			why := "teardown connection lost: " + res.Lost.Error()
			r.logf("%s: player gear not restored: %s", trialID, res.Evidence)
			problems = append(problems, "player gear not restored: "+trimReason(why))
			blocked[player] = "player gear not restored: " + trimReason(why)
			r.noteGearNotRestored(player, why)
		case res.Dead:
			// The player is dead and the revive failed: no move was tried and
			// the record (moves and snapshot) is kept as it was. The trial is
			// INVALID with the reason; the character is NOT blocked, because
			// the next trial's setup revives it and replays the record (the
			// gear is put back there) instead of refusing to start.
			r.logf("%s: player gear not restored: %s", trialID, res.Evidence)
			problems = append(problems, "player gear not restored: "+trimReason(res.Evidence))
			if r.gearUnproved == nil {
				r.gearUnproved = map[string]string{}
			}
			r.gearUnproved[player] = res.Evidence
		case res.Diff != "":
			// A worn slot still differs from the pre-trial snapshot: the
			// trial is INVALID and the sweep stops (a later trial must not
			// start on a character whose own gear is not back).
			r.logf("%s: player gear not restored: %s", trialID, res.Evidence)
			problems = append(problems, "player gear not restored: "+trimReason(res.Evidence))
			blocked[player] = "player gear not restored: " + trimReason(res.Evidence)
			r.noteGearNotRestored(player, res.Diff)
		case !res.OK:
			r.logf("%s: player gear not restored: %s", trialID, res.Evidence)
			problems = append(problems, "player gear not restored: "+trimReason(res.Evidence))
			blocked[player] = "player gear not restored: " + trimReason(res.Evidence)
			// The check could not run (a failed read): the trial is INVALID,
			// the other trials are not stopped for an unread state.
			if r.gearUnproved == nil {
				r.gearUnproved = map[string]string{}
			}
			r.gearUnproved[player] = "the gear check could not run: " + res.Evidence
		}
	} else if rep.Guids.Player != "" || playerGearRecorded(rep.PlayerGearPath) {
		// A record with moves is a character left changed: the verdict must
		// say so even when the session's own character cannot be read.
		problems = append(problems, "player gear not restored: the session's own character cannot be read")
	}
	// Items then, on the teardown context. Only the item instances a grant
	// recorded are deleted, each by its own GUID on the exact character the
	// grant names; a copy no record names (the hire's own, a merged stack) is
	// never touched. A clear that cannot be proved is ledgered, its grants
	// stay for the next run, and the teardown reports it. No count is read or
	// used: the server's instance list is the only evidence.
	//
	// The clear runs only on a session the bench still owns: `.tb gear show`,
	// `.tb unequip`, `.tb equip` and `.tb removeitem` all act on whatever
	// session holds the character now, so a replacement login that appeared
	// after acquisition would be mutated before the release loop's own check
	// (sessions.go; the same gate decides both).
	//
	// The bench's own fight already ended above, before the player's record;
	// each character is polled out of combat again here (bounded) because the
	// player's gear work gave a leftover attacker time to resume. A fight that
	// outlasts the wait is only reported here: the gear step's own rule on it
	// (its 60 s wait, one `.combatstop`, then the mark and the kept journal)
	// still decides.
	for _, h := range hires {
		clearCtx, cancelClear := r.teardownCtx(ctx)
		if owned, why := prov.benchOwned(clearCtx, h.name); !owned {
			cancelClear()
			ev := "left alone: " + why
			r.logf("%s: items of %s not cleared: %s", trialID, h.name, ev)
			problems = append(problems, "items of "+h.name+" not cleared: "+ev)
			blocked[h.name] = "items not cleared: " + ev
			rep.Ledger.Add(map[string]any{"kind": "items_cleared", "bot": h.name, "ok": false, "evidence": ev})
			r.noteGearUnproved(rep, h.name, "the session is not the bench's, so its gear was not read", &problems, blocked)
			continue
		}
		cancelClear()
		// A hire the trial left dead is raised before the clear touches it: a
		// corpse refuses the equips that put its own gear back. Only a session
		// the bench still owns is touched (the gate above).
		reviveCtx, cancelRevive := r.teardownCtx(ctx)
		if revived, why := r.reviveHireIfDead(reviveCtx, tb, h.name); !revived {
			cancelRevive()
			r.logf("%s: revive of %s: %s", trialID, h.name, why)
			problems = append(problems, "revive of "+h.name+" not proved: "+trimReason(why))
			rep.Ledger.Add(map[string]any{"kind": "revived", "bot": h.name, "ok": false, "evidence": why})
			// Not blocked, and no item or gear step went out on it: the records
			// stay in its journal, the trial is INVALID with this reason, and
			// the next setup raises the character and replays them.
			r.noteBotKept(h.name, why)
			continue
		}
		cancelRevive()
		// The trial's summons are dead; wait (bounded, teardownCombatWait) for
		// the character's own unit row to read out of combat before its kit is
		// touched. A fight that outlasts the wait is only reported here: the
		// gear step's own rule on it (its 60 s wait, one `.combatstop`, then
		// the mark and the kept journal) still decides.
		settleCtx, cancelSettle := r.teardownCtx(ctx)
		settleWhy := prov.settleBenchCombat(settleCtx, h.name)
		cancelSettle()
		settleEv := "out of combat before the kit"
		if settleWhy != "" {
			settleEv = settleWhy
		}
		rep.Ledger.Add(map[string]any{"kind": "combat_settle", "bot": h.name,
			"ok": settleWhy == "", "evidence": settleEv})
		clearCtx, cancelClear = r.teardownCtx(ctx)
		clearEv, cleared := prov.ClearGiven(clearCtx, h.name)
		cancelClear()
		rep.Ledger.Add(map[string]any{"kind": "items_cleared", "bot": h.name, "ok": cleared, "evidence": clearEv})
		if !cleared {
			r.logf("%s: items of %s not cleared: %s", trialID, h.name, clearEv)
			problems = append(problems, "items of "+h.name+" not cleared: "+trimReason(clearEv))
			blocked[h.name] = "items not cleared: " + trimReason(clearEv)
		}
		// The teardown ends the trial's item work with the gear check: every
		// slot of the pre-trial snapshot must wear the same instance again,
		// and a piece the journals missed (a give the module equipped over it,
		// a lost record) is put back here by its own instance. A slot that
		// still differs leaves the character unusable for later trials: the
		// trial is INVALID and the sweep stops.
		if before, ok := rep.GearBefore[strings.ToLower(strings.TrimSpace(h.name))]; ok {
			gearCtx, cancelGear := r.teardownCtx(ctx)
			checked, gearEv := prov.restoreTrialGear(gearCtx, h.name, before, cleared)
			cancelGear()
			rep.Ledger.Add(map[string]any{"kind": "gear_restored", "bot": h.name, "ok": checked == gearRestored, "evidence": gearEv})
			switch checked {
			case gearMismatch:
				// A slot is still different: the sweep stops.
				r.logf("%s: gear of %s not restored: %s", trialID, h.name, gearEv)
				problems = append(problems, "gear of "+h.name+" not restored: "+trimReason(gearEv))
				blocked[h.name] = "gear not restored: " + trimReason(gearEv)
				r.noteGearNotRestored(h.name, gearEv)
			case gearUnproved:
				// The check could not run: the trial is INVALID but the other
				// trials are not stopped for an unread state.
				r.logf("%s: gear of %s not proved: %s", trialID, h.name, gearEv)
				r.noteGearUnproved(rep, h.name, gearEv, &problems, blocked)
			}
		}
	}
	// The release steps then run on a fresh teardown context of their own,
	// one per hire: the clear may use its whole window, and one hire whose
	// logout waits its window out must not spend the next hire's. Starting
	// the release budget beside the clear left stay, free and logout on an
	// expired context, so the pool hire stayed online.
	for _, h := range hires {
		releaseCtx, cancelRelease := r.teardownCtx(ctx)
		// The session may have ended and the same character logged in again
		// since this run acquired it. `.tb logout` acts on whatever session
		// holds the character now, so the bench ends only the session its own
		// record and the module's live binding still name (sessions.go): a
		// replacement session is left alone and reported, never logged out.
		if owned, why := prov.ownsSession(releaseCtx, h.name, h.master); !owned {
			cancelRelease()
			ev := "left alone: " + why
			r.logf("%s: .tb logout %s: %s", trialID, h.name, ev)
			problems = append(problems, "logout of "+h.name+" not sent: "+ev)
			blocked[h.name] = "logout not sent: " + ev
			rep.Ledger.Add(map[string]any{"kind": "logged_out", "bot": h.name, "guid": "", "reply": []any{},
				"error": ev})
			continue
		}
		if _, err := tb.Stay(releaseCtx, h.name); err != nil {
			r.logf("%s: .tb order %s stay: %v", trialID, h.name, err)
		}
		if _, err := tb.Free(releaseCtx, h.name); err != nil {
			r.logf("%s: .tb order %s free: %v", trialID, h.name, err)
		}
		// The module answers `.tb logout` before the character is gone: a
		// teardown that returned on the answer left the hire online and the
		// next trial's login found it "already logged in" (2026-11-25). A
		// roster drop alone is no proof (a kick or a disband drops it too), so
		// the hire's own unit row must stop answering as well. The guid is
		// resolved now, from the registry or the party roster.
		guid := r.resolveHireGUID(releaseCtx, rep, h)
		// Every send re-reads the proof immediately before it: the session
		// may have been replaced between the check above and the send (or
		// between the first send and its retry), and `.tb logout` acts on
		// whatever session holds the character at that moment.
		verify := func(vctx context.Context) (bool, string) {
			return prov.ownsSession(vctx, h.name, h.master)
		}
		out := r.logoutProved(releaseCtx, rep.Client, tb, h.name, guid, verify)
		cancelRelease()
		lines, ev, proved := out.lines, out.evidence, out.proved
		if !out.sent {
			r.logf("%s: .tb logout %s: %s", trialID, h.name, ev)
			problems = append(problems, "logout of "+h.name+" not sent: "+ev)
			blocked[h.name] = "logout not sent: " + ev
			rep.Ledger.Add(map[string]any{"kind": "logged_out", "bot": h.name, "guid": guid, "reply": firstLines(lines),
				"error": ev})
			continue
		}
		if !proved {
			r.logf("%s: .tb logout %s: %s", trialID, h.name, ev)
			problems = append(problems, "logout of "+h.name+" not confirmed: "+ev)
			blocked[h.name] = "logout not confirmed: " + ev
		} else {
			// The session is gone: its bench record is settled. A logout that
			// could not be proved keeps the record, so the next run may end
			// the leftover it names.
			prov.forgetSession(h.name)
		}
		rep.Ledger.Add(map[string]any{"kind": "logged_out", "bot": h.name, "guid": guid, "reply": firstLines(lines),
			"error": ev})
	}
	roleCtx, cancelRole := r.teardownCtx(ctx)
	_, roleErr := tb.RoleSelf(roleCtx, "clear")
	cancelRole()
	if roleErr != nil {
		r.logf("%s: role self clear: %v", trialID, roleErr)
		problems = append(problems, "forced role not cleared: "+trimReason(roleErr.Error()))
		if player != "" {
			blocked[player] = "forced role not cleared: " + trimReason(roleErr.Error())
		}
	}
	// The fight-end reason is the root cause of a dirty character and names
	// the creature (entry, guid) the sweep must carry: it goes last, over the
	// shorter reason a later step added for the same character.
	for name, why := range fightBlocked {
		blocked[name] = why
	}
	// One trial is one run for the item baseline: the next trial on this
	// runner reads its own counts and marks its own gives, never this
	// trial's Given set or a count read before its gives (baseline.go).
	rep.RunBaseline.Reset()
	return problems, blocked
}

// logoutResult is one attempt series of `.tb logout`: the last send's lines,
// the evidence line, whether the logout was proved, and whether any send went
// out at all.
type logoutResult struct {
	lines    []string
	evidence string
	proved   bool
	sent     bool
}

// logoutProved sends `.tb logout` and waits for the hire to leave both the
// party roster and the server's unit list. The module answers before the
// character is logged out, and a party roster drop alone is no proof (a kick
// or a party disband drops the name while the bot stays online), so the unit
// row of the setup's recorded guid must stop answering too. A refusal is
// returned at once; a hire still online after the wait gets one more send,
// then the caller records the problem.
//
// verify re-reads the bench's proof of the login IMMEDIATELY before every
// send, the retry included: the session can be replaced between the caller's
// own check and the send, and `.tb logout` ends whatever session holds the
// character at that moment. When the proof cannot be shown again, no send
// goes out (sent is false) and the evidence names the reason.
func (r *Runner) logoutProved(ctx context.Context, client *Client, tb *tbcmd.Client, name, guid string, verify func(context.Context) (bool, string)) logoutResult {
	var out logoutResult
	last := ""
	var lastErr error
	for send := 1; send <= 2; send++ {
		if verify != nil {
			if owned, why := verify(ctx); !owned {
				if out.sent {
					out.evidence = "left alone: the bench's proof of the login cannot be shown again immediately before the retry (" +
						why + "); no further logout sent"
				} else {
					out.evidence = "left alone: the bench's proof of the login cannot be shown again immediately before the logout (" +
						why + "); no logout sent"
				}
				return out
			}
		}
		l, err := tb.FreeTextLogout(ctx, name)
		out.sent = true
		out.lines = l
		if err != nil {
			lastErr = err
			// A module refusal is its answer and is reported; a transport
			// failure (an aborted call, a closed connection) is no answer at
			// all, so the first one gets a second send on a fresh call. A
			// second send can also race the character's own logout, so the
			// roster and the unit row still decide.
			if send == 1 && !tbcmd.IsRefusal(err) && ctx.Err() == nil {
				continue
			}
			if ok, why := logoutSettledNow(ctx, client, name, guid); ok {
				out.evidence = "logout sent; " + why
				out.proved = true
				return out
			}
			out.evidence = trimReason(tbErrText(err, l))
			out.proved = false
			return out
		}
		lastErr = nil
		if guid == "" {
			// Without the hire's guid there is no second read to prove the
			// logout; one send and the problem, never a long wait.
			out.evidence = "logout sent; the hire has no recorded guid, so a roster drop alone cannot prove it"
			out.proved = false
			return out
		}
		deadline := time.Now().Add(r.logoutWait())
		for {
			ok, why := logoutSettledNow(ctx, client, name, guid)
			last = why
			if ok {
				out.evidence = "logout sent; " + why
				out.proved = true
				return out
			}
			if !time.Now().Before(deadline) {
				break
			}
			select {
			case <-ctx.Done():
				out.evidence = "logout sent; the wait ended with " + last
				out.proved = false
				return out
			case <-time.After(r.logoutPoll()):
			}
		}
	}
	if lastErr != nil {
		out.evidence = trimReason(tbErrText(lastErr, out.lines))
		out.proved = false
		return out
	}
	out.evidence = "still online after two logout sends: " + last
	out.proved = false
	return out
}

// logoutSettledNow reports whether the hire is proved gone: off the party
// roster AND the server no longer answers its unit row. A missing guid, an
// unreadable roster or a unit row that still answers keep it unproved.
func logoutSettledNow(ctx context.Context, client *Client, name, guid string) (bool, string) {
	if guid == "" {
		return false, "the hire has no recorded guid"
	}
	online, err := rosterHasNow(ctx, client, name)
	if err != nil {
		return false, "the party roster is unreadable: " + trimReason(err.Error())
	}
	if online {
		return false, "still in the party roster"
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, uerr := client.Unit(tctx, guid)
	cancel()
	if uerr == nil {
		return false, "the roster dropped it but the server still answers its unit"
	}
	if !isNotInView(uerr) {
		return false, "the unit read failed: " + trimReason(uerr.Error())
	}
	return true, "the party roster dropped it and the server no longer answers its unit"
}

// isNotInView is the serve's exact answer for a guid the world no longer
// holds: an RPC error -32003 whose message says the unit is not in view.
// Anything else (a method-not-found from a skewed daemon, a transport error)
// is not evidence the character left.
func isNotInView(err error) bool {
	var rpc *RPCError
	if errors.As(err, &rpc) {
		return rpc.Code == -32003 && strings.Contains(strings.ToLower(rpc.Message), "not in view")
	}
	return false
}

// rosterHasNow reads the party roster and reports whether name is still on
// it; the read is bounded here so a caller without a Runner can use it.
func rosterHasNow(ctx context.Context, client *Client, name string) (bool, error) {
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, err := client.Party(tctx)
	if err != nil {
		return false, err
	}
	for _, m := range info.Members {
		if strings.EqualFold(m.Name, name) {
			return true, nil
		}
	}
	return false, nil
}

// logoutWait bounds the roster wait after `.tb logout` (0 is 20 s).
func (r *Runner) logoutWait() time.Duration {
	if r.LogoutWait > 0 {
		return r.LogoutWait
	}
	return 20 * time.Second
}

// logoutPoll is the pause between roster reads during that wait.
func (r *Runner) logoutPoll() time.Duration {
	if r.TeardownPoll > 0 {
		return r.TeardownPoll
	}
	return 500 * time.Millisecond
}

func listOrNone(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	return strings.Join(list, ", ")
}
