---
type: Guide
title: Boss tactics
description: Add kill-first, never-target, interrupt, dispel, no-dispel and move-out rules to a plan boss, and know which run mode plays them.
tags: [dungeons, plans, tactics, combat]
status: stable
generated: { by: forever-agent docs, at: 2026-12-02T13:00:00Z }
sources:
  - id: tactics-go
    resource: internal/tactics/tactics.go
  - id: encounter
    resource: internal/brain/encounter.go
  - id: heal-dispel
    resource: internal/brain/heal.go
  - id: interrupt
    resource: internal/brain/interrupt.go
  - id: plan-loader
    resource: internal/dungeon/plan.go
  - id: dungeon-methods
    resource: cmd/forever-agent/dungeon_methods.go
  - id: dungeon-modes
    resource: cmd/forever-agent/dungeon_modes.go
  - id: play-brain
    resource: internal/forever/world/play_brain.go
---

# What a tactics block is

A tactics block sits on a leg's boss (`legs[].boss.tactics`) in a dungeon plan. It writes down what the agent's
character does on that fight beyond its class rotation: kill an add first, leave a unit alone, interrupt a cast,
dispel or leave an aura, and walk out of a cast circle or a ground effect. It is plan data only. The Turtle agent's
brain reads all of it in leader mode, and `forever dungeon-play` runs the kill order, `never_target` and a
`move_out` `cast` rule (see [What acts on it](#what-acts-on-it)).

The block is optional. A boss without one, or with an empty block, is fought by the class rotation alone.

# The six keys

```json
"tactics": {
  "kill_first": [7209, 7210],
  "never_target": [9001],
  "interrupt": [16006, "Lightning Bolt"],
  "dispel": [8600, "Fevered Plague"],
  "no_dispel": ["Mutating Injection"],
  "move_out": [
    {"cast": "Fire Nova", "yards": 12},
    {"ground": 10132}
  ]
}
```

The ids and names above show the shapes; they are not a ForeverCore spell list. Take the creature entries and spell
ids from your own server.

| Key | Holds | Meaning |
|---|---|---|
| `kill_first` | creature entries | Units the character attacks before anything else while the encounter is on, nearest first. |
| `never_target` | creature entries | Units the character never picks as its target. |
| `interrupt` | spell references | Enemy casts to interrupt before any other cast. |
| `dispel` | spell references | Party auras the healer dispels before any other aura. |
| `no_dispel` | spell references | Party auras the healer leaves alone, because dispelling them hurts more than the aura does. |
| `move_out` | move-out rules | Places to leave: a circle round a caster, or a ground effect. |

Rules the plan loader enforces:

- Each of the six lists holds at most 32 entries.
- Every `kill_first` and `never_target` entry must be a positive creature entry, and one entry may not sit in both
  lists (`entry 9001 is in both kill_first and never_target`).
- A spell reference in `interrupt`, `dispel`, `no_dispel` or `move_out` is either a positive spell id or a non-empty
  name. A name is matched without case and covers every rank and any other spell called the same.
- A name must exist in the agent's bundled spell table when the plan loads; a typo fails there instead of becoming a
  rule that never fires: `legs[0].boss.tactics: interrupt: no spell is named "Chain Lightening"`. An id is not
  checked at load, so an id the table does not hold still loads.
- `dispel` and `no_dispel` match an aura by the aura's own name as the unit shows it, or by its spell's name.
- A `move_out` entry names exactly one of `cast` and `ground`. `yards` goes with `cast` only: omit it or write `0` for
  the default 10, or give 1-60. A `ground` rule uses the ground effect's own radius and refuses `yards`.

The loader reports the offending list by its plan path, for example
`legs[2].boss.tactics: move_out[0]: exactly one of cast and ground` or
`legs[0].boss.tactics: kill_first: 33 entries, at most 32`.

# What acts on it

The Turtle agent's `dungeon_run` in leader mode plays the whole block: mode `leader` (or its older name `group`, or
an empty mode) with a brain, where the agent's own character is in the party and fights. The bosses with a non-empty
block are handed to the brain for that run; the Turtle pages cover that run
([Turtle dungeon guide](../turtle/agent/dungeon-guide.md)). `forever dungeon-play` plays a part of it, below.

Nothing else acts on it:

- `forever dungeon-run` (commander mode) refuses a plan whose boss carries a non-empty block before login:
  `legs[0].boss: tactics: the party's fight tactics are not run by this round`. `forever dungeon-watch` loads the
  block without playing it, and so do the Turtle agent's commander and observe modes.
- `forever dungeon-play` runs the block's kill order, `never_target` and a `move_out` `cast` rule, and refuses
  none of it: the boss's `first` entries, then the tactics `kill_first` entries, then the boss; a `never_target`
  entry is never the skull or the cross; and when a unit casts a `move_out` `cast` spell the leader stops swinging
  and walks out of the plan's `yards` plus 3 yd, then waits out the cast. With `--brain` the run's own class brain
  also reads the block as its encounter, so `interrupt`, `dispel` and `no_dispel` are the leader's; without the flag
  those three stay the server module's own bots' work. A `ground` rule is not run by a player run. The run notes
  the first once (`interrupt and dispel are the bots' own unless the run plays with --brain (its brain runs the
  plan's rows); the leader runs kill order, never_target and move_out`) and, when a boss carries a `ground` rule,
  `move_out ground is not run by player runs`. Its own page says what each rule does there
  ([the fight's plan rules](dungeon-play.md#the-fights-plan-rules),
  [the leader's class brain](dungeon-play.md#the-leaders-class-brain---brain)).
- `forever serve`'s `dungeon_run` method (`plan`, `lead_bot`) starts a module-led run by the plan's name on the
  server module: its bots fight by the module's own boss-tactics rows (`ai_boss_tactic`), and this block is not
  read. `plan-export` does not carry tactics into the run-leader rows either.

These are the brain's rules. The Turtle daemon's leader mode runs all of them for the agent's own character.
`forever dungeon-play --brain` hands the brain the same block: the target and interrupt/dispel rows apply, while the
run's own driver keeps the `move_out` walk (the player run's brain never moves). The encounter switches on when the
boss or one of the boss's `first` adds is in the units the character can see, is hostile and is in combat; it switches
off when none of them is. The brain logs the change as `brain_state encounter <plan>/<leg>` and
`brain_state encounter_end <plan>/<leg>`.

| Key | What the brain does |
|---|---|
| `kill_first` | The nearest matching hostile unit within 40 yd in combat becomes the fight's target, ahead of the tank's target and the selected target. Outside 40 yd the rule does not reach. |
| `never_target` | The unit is skipped when the brain picks a target from a tank or the selected unit. A unit that attacks the character is still fought. |
| `interrupt` | A cast on the list gets the highest interrupt priority, above a heal or crowd control. The class's own interrupt spell is used; a cast the spell data marks uninterruptible, or one that is nearly finished, is still left. |
| `dispel` | A listed aura is dispelled whenever the healer has 20% mana or more and ranks at the top dispel priority. An unlisted crowd-control aura on the tank ties with it (the tank adds a rank), and that tie goes to the target with the lower health share. The class must have a dispel for the aura's type, and the aura must be in its dispel range. |
| `no_dispel` | The healer never dispels the listed aura. If a spell also appears in `dispel`, `no_dispel` wins. |
| `move_out` with `cast` | While an enemy casts the spell, a circle of `yards` round that caster is a hazard. A tanking character holds its ground; every other role leaves it if it can (see [Escape reach](#escape-reach)). |
| `move_out` with `ground` | The ground effect (dynamic object) of the spell is a hazard whoever cast it, with its own radius; every role, a tank included, leaves it if it can (see [Escape reach](#escape-reach)). |

# Escape reach

A `move_out` rule marks a hazard; leaving it is a conditional attempt, not a promise. The brain takes the hazard the
character stands in and looks for a standing point 5, 8, 11 or 14 yd from the character that is 2 yd clear of every
hazard it sees, snaps onto the navmesh and needs a clear line to it. With no such point — a circle the character
cannot leave within 14 yd of its own position, or a reachable mesh spot that stays inside another hazard — the
character stays where it is. A cast circle never marks a tank, so a tank only makes the attempt for a ground effect.

# Authoring limits

- `move_out` decides where the character tries to walk, not that it can: keep a `cast` circle's `yards` and a ground
  effect's radius inside what a 14 yd walk from the character can clear, or it stays in the hazard.
- The rules bend the character's existing behaviour; they do not add a spell the class does not have. A warrior
  without a dispel cannot dispel, and a damage preset without an interrupt cannot interrupt.
- The block is read once from the plan for the run; editing the plan file does not change a run already under way.
- No plan tool checks a tactics creature entry or spell against ForeverCore's world database. The loader checks only
  that a name exists in the agent's bundled spell table, and it does not check ids at all. The tactics blocks in the
  eight shipped plans came from earlier plan data and have not been verified against ForeverCore's creatures and
  spells, so check each entry and spell against the server before relying on one.
