package driver

import (
	"context"
	"errors"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/botcmd"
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
)

// reviveTarget is one bot the recovery raises: its next attempt's time, whether that attempt leaves `here` off (the
// raise at the corpse, after the destination refused), and whether it is finished.
type reviveTarget struct {
	name    string
	due     time.Time
	inPlace bool
	done    bool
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
// left to the deadline, as the recovery did before the module had a raise. It reports whether the run may go on.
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
			t.done = true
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
		default:
			t.done = true
		}
	}
}

// reviveOne sends one raise line through the run's gate and asks the module: `.bot revive <bot>` or, with here,
// `.bot revive <bot> here`.
func (p *playRun) reviveOne(ctx context.Context, bot string, here bool) (botcmd.Reply, error) {
	if err := p.sendRevive(bot, here); err != nil {
		return botcmd.Reply{}, err
	}
	return p.ports.Owner.Revive(ctx, bot, here)
}
