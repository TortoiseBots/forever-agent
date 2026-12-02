---
type: Method Reference
title: The client brain
description: Run the client brain on the serving character, cast through its cast port, and read its decisions, holds and spell data.
tags: [daemon, brain, rotation, spells]
status: stable
generated: { by: forever-agent docs, at: 2026-12-02T20:00:00Z }
sources:
  - id: serve-brain
    resource: internal/forever/world/serve_brain.go
  - id: cast-port
    resource: internal/forever/world/cast_port.go
  - id: spellfeed
    resource: internal/forever/world/spellfeed.go
  - id: spell-data
    resource: internal/foreverspells/foreverspells.go
  - id: brain-engine
    resource: internal/brain/brain.go
  - id: brain-controller
    resource: internal/brain/controller.go
  - id: play-brain
    resource: internal/forever/world/play_brain.go
  - id: forever-rotations
    resource: internal/brain/rotation_forever_test.go
---

The client brain (`internal/brain`) plays the character the daemon is logged in as: it reads the model, ranks
what its strategies ask for, and acts (cast, attack, face, target) on the same session every other method uses.
`brain_start` turns it on, `brain_status` reports it and `brain_stop` turns it off. Its rules read the server's
own spell data, injected as the brain's spell source, so no rule reads the Turtle spell table.

The same engine plays a player-led run's own character: `forever dungeon-play --brain PRESET|ROTATION` ticks it once
per fight tick, after the run's auto-attack swing, on the run's own goroutine. There is no controller thread in that
run, the run's walker owns movement, and the plan's boss tactics are the brain's encounters. See [forever
dungeon-play](../dungeons/dungeon-play.md#the-leaders-class-brain---brain).

# Methods

| Method | Params | Returns |
|---|---|---|
| `brain_start` | `strategies` (required), `role`, `tank`, `no_move`, `rotation`, `run_id` | the brain's status after the start |
| `brain_status` | `{}` | the running brain's status, or the last one's |
| `brain_stop` | `{}` | the status after the stop |

`brain_start` needs the character's own create block: without one it refuses with `-32001`. A `run_id` that is
longer than 64 characters or outside letters, digits, dot, underscore and dash is refused with `-32602`. Starting a
second brain while one runs answers `-32003` (a game refusal, never a second ticker); a start while the link is down
is refused with the session's own connection code (`-32002` offline, `-32005` reconnecting). A start beside another
action that already drives the character is refused with `-32003` and names it: a running module run on the
character (`dungeon_run`: "dungeon_stop it first") or the follow loop (`follow_start`: "follow_stop it first"). A
module whose status read fails while the caller is still waiting refuses the start too: the runs it could not list
may still drive the character, and only a character the module does not hold at all reads as a bare session. The
exclusion holds the other way too: `follow_start`, `dungeon_run`, `dungeon_resume` and the commander's `run start`
and `run resume` refuse with `-32003` while the brain runs ("brain_stop it first"), and `dungeon_run` checks once
more on the session thread after its preflight, so a brain started during the preflight still blocks the run. The
raw doors refuse the same commands: `gm`, `bot` and `chat` with a `.tb run start` or `.tb run resume` line (a
leading `!` and abbreviated command words included) and the commander's `cmd run start`/`resume` answer `-32003`
and send nothing. `brain_start` also refuses while a `brain_stop` is still ending the brain's spell, which the
driver guard covers too.
`brain_status` and `brain_stop` are answered on the RPC thread whether or not a session is live, so a brain can be
stopped during a reconnect and does not resume when the replacement session comes online. A brain that was not
stopped outlives a reconnect on purpose: its controller belongs to the daemon, not the link, so a cast sent while
the link is down fails and the brain holds that spell for `ErrorHold` instead of replaying it on the new session.

The status carries `running`, `strategies`, `role`, `tank`, `rest_ok`, `ticks`, `actions`, `idle` (why the newest
tick did nothing), `run_id`, `last_decisions` (newest first: `trigger`, `action`, `relevance`, `result`, `why`,
`via`, `spell_id`, `target`, `error`, `ago_ms`) and `holds` (a spell held off and why).
`rest_gate`, `no_move` and `move_held` belong to a dungeon run's control of the brain and stay false here. A
decision's `target` is the brain's internal unit id, not the 128-bit GUID the `units` and `unit` methods print: the
event log's `brain_decision` row carries the server GUID as its target.

The brain's events are rows of the session event log: `brain_decision` (with `trigger`, `action`, `result` and
`run_id` in the data), `brain_idle`, `brain_state`, and the spell rows its casts produce.

# The cast port

Every cast the brain sends goes through the cast port: one spell by id at a target, with the spell's own
implicit targets deciding the target block, by the reference type the core's target table gives them.

- A caster reference (`TARGET_UNIT_CASTER`, the `TARGET_DEST_CASTER*` family, `TARGET_DEST_CASTER_SUMMON`) sends
  no target block, also when the brain names the player as the target: the server resolves the caster and its own
  point.
- A unit reference sends that unit's GUID, the player's own included, so a friendly spell cast at the player names
  the player instead of leaving the server to pick the selection.
- A destination reference that is referenced to the unit (`TARGET_UNIT_DEST_AREA_*`) or to the destination itself
  (`TARGET_DEST_DEST*`) sends a point: the target unit's position, or the character's own when the brain gives no
  target. A target-referenced destination (`TARGET_DEST_TARGET_*`, e.g. a Living Bomb-style spell) sends the unit's
  GUID and no point; the server derives the destination from that unit.
- A spell whose effect targets a game object is refused: the brain holds no game-object GUID to name.
- A resurrection may name a dead unit; every other cast at a unit needs a live one. A resurrection whose effects
  carry no implicit target (Resurrection, Redemption, Ancestral Spirit) still names the dead player: the block
  carries the corpse's GUID under `TARGET_FLAG_CORPSE_ALLY`, the mask the core adds for those effects.

The point's placement follows the server, not the client: a point the caster provides (`TARGET_DEST_CASTER_FRONT`
and its neighbours) is the server's own to compute from the effect's direction and distance, so the client sends
none.

The port refuses before any packet goes out when:

- the spell is not in the Forever spell data (`unknown spell`);
- the spell is not in the spellbook (`not learned`);
- the spell state says a cast or channel runs (a channel counts: `SMSG_SPELL_CHANNEL_START` and
  `SMSG_SPELL_CHANNEL_UPDATE` feed the same state, and the channel rows `channel_start`/`channel_end` are in the
  event log);
- the spell's own global cooldown group is still running (an off-GCD spell, an interrupt outside the
  running group, is not held by another spell's global cooldown).

A cast the brain addresses at a unit id the session never showed is refused before it reaches the port: an
unmapped target is never turned into a cast at the player or the current selection.

A refusal the server names is the cast's outcome (the state records it, and the brain holds the spell by reason).

A cast that went out and is then abandoned (a stop, a timeout, a dead link) is cancelled on the core with
`CMSG_CANCEL_CAST` before the call returns, and its late answers are dropped, so a spell the brain stopped does not
land afterwards. A request the core queued but has not begun (a cast sent in the tail of a cooldown) answers no
cancel-cast, so the queued-spell cancel (`CMSG_CANCEL_QUEUED_SPELL`) goes first and the active cancel after it: a
request that activated before the first packet is the current spell when the second arrives, and one that would
activate after it has no request left.
`brain_stop` also ends a cast's wait at once when the brain's three-second action budget already ran out under it,
and cancels whatever spell the character still has in flight on the loop — a channel included, which outlives the
cast that started it. The driver guard stays held until that loop call returns, at most two seconds; a call the
loop does not reach in that window answers an ended context, so it sends nothing when it runs later and cannot
touch the next driver's spell. A stop of a brain that is not running sends nothing at all, so a stop retry after
another driver took over cannot interrupt that driver's spell.

# Spell data and rotations

The Forever spell table (`foreverspells`) supplies the brain's metadata: cooldown and GCD numbers, cast time,
range, power cost, duration, school, mechanic, dispel, effects and the derived flags. Rotations are still
rotation files, but their spell names and ranks must be Forever ones: `forever rotation check --forever` checks a
file against the Forever data.

The nine class damage presets have a Forever rotation built in, written for the Forever spell data and checked
against it by the test suite: `forever_arms_warrior`, `forever_retribution_paladin`,
`forever_marksmanship_hunter`, `forever_combat_rogue`, `forever_shadow_priest`, `forever_enhancement_shaman`,
`forever_frost_mage`, `forever_affliction_warlock` and `forever_feral_cat_druid`. In a player-led run,
`forever dungeon-play --brain <class default preset>` (for example `frost_mage` or `arms_warrior`) applies the
matching file (the run reports `rot:forever_<spec>_<class>`) in place of the preset's Go class list;
`--brain rot:<name>` still forces a file by name, including another preset's. A preset that is not a class default
(`fire_mage`, `tank_warrior`) plays as it is, and the serve daemon's `brain_start` plays exactly the strategies and
`rotation` its caller names.

# Limits

`use_item` is not available to the brain on this path: `CMSG_USE_ITEM` carries the item's on-use spell, and the
client holds no item data that names it. The brain's item actions (conjured food and water, potions, healthstones)
pass such an item over instead of failing the tick: the first refusal is remembered for the brain's run, so the entry is
not tried again and the action moves on to the next usable item (a restarted brain meets it once more). The skip is a
`skipped` decision with `why: no_item_data` (it says which entry and why), not a success or an error, and it is not
counted as an action.
`tune_list` and `tune_set` stay refused: the brain's tuning knobs are the Turtle daemon's.

# Related

- [Method index](method-index.md)
- [Spells and combat](../player-actions/spells-and-combat.md)
- [Turtle brain concept](../turtle/agent/brain-concept.md): the engine and the strategy set it shares
