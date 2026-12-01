---
type: Method Reference
title: The client brain
description: Run the client brain on the serving character, cast through its cast port, and read its decisions, holds and spell data.
tags: [daemon, brain, rotation, spells]
status: stable
generated: { by: forever-agent docs, at: 2026-12-01T20:00:00Z }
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
---

The client brain (`internal/brain`) plays the character the daemon is logged in as: it reads the model, ranks
what its strategies ask for, and acts (cast, attack, face, target) on the same session every other method uses.
`brain_start` turns it on, `brain_status` reports it and `brain_stop` turns it off. Its rules read the server's
own spell data, injected as the brain's spell source, so no rule reads the Turtle spell table.

# Methods

| Method | Params | Returns |
|---|---|---|
| `brain_start` | `strategies` (required), `role`, `tank`, `no_move`, `rotation`, `run_id` | the brain's status after the start |
| `brain_status` | `{}` | the running brain's status, or the last one's |
| `brain_stop` | `{}` | the status after the stop |

`brain_start` needs the character's own create block: without one it refuses with `-32001`. A `run_id` that is
longer than 64 characters or outside letters, digits, dot, underscore and dash is refused with `-32602`. Starting a
second brain while one runs answers `-32003` (a game refusal, never a second ticker); a start while the link is down
is refused with the session's own connection code (`-32002` offline, `-32005` reconnecting). `brain_status` and
`brain_stop` are answered on the RPC thread whether or not a session is live, so a brain can be stopped during a
reconnect and does not resume when the replacement session comes online.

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
implicit targets deciding the target block.

- A self spell (`TARGET_UNIT_CASTER`) sends no target block, also when the brain names the player as the target.
- A spell that names a unit sends that unit's GUID.
- A ground spell (a `TARGET_DEST_*` effect) sends a destination: the target unit's position, or the character's
  own position when the brain gives no target.
- A resurrection may name a dead unit; every other cast at a unit needs a live one.

The port refuses before any packet goes out when:

- the spell is not in the Forever spell data (`unknown spell`);
- the spell is not in the spellbook (`not learned`);
- the spell state says a cast or channel runs (a channel counts: `SMSG_SPELL_CHANNEL_START` and
  `SMSG_SPELL_CHANNEL_UPDATE` feed the same state, and the channel rows `channel_start`/`channel_end` are in the
  event log);
- the spell's own global cooldown group is still running (an off-GCD spell, an interrupt outside the
  running group, is not held by another spell's global cooldown).

A refusal the server names is the cast's outcome (the state records it, and the brain holds the spell by reason).

# Spell data and rotations

The Forever spell table (`foreverspells`) supplies the brain's metadata: cooldown and GCD numbers, cast time,
range, power cost, duration, school, mechanic, dispel, effects and the derived flags. Rotations are still
rotation files, but their spell names and ranks must be Forever ones: `forever rotation check --forever` checks a
file against the Forever data.

# Limits

`use_item` is not available to the brain on this path: `CMSG_USE_ITEM` carries the item's on-use spell, and the
client holds no item data that names it, so the brain's item actions (conjured food and water, potions, healthstones)
report that refusal and are skipped. `tune_list` and `tune_set` stay refused: the brain's tuning knobs are the
Turtle daemon's.

# Related

- [Method index](method-index.md)
- [Spells and combat](../player-actions/spells-and-combat.md)
- [Turtle brain concept](../turtle/agent/brain-concept.md): the engine and the strategy set it shares
