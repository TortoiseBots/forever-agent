---
type: Reference
title: Rotation file format
description: Every field of a version-1 rotation file, what it does, and an example.
tags: [turtle, combat, rotation, reference]
status: stable
generated: { by: forever-agent docs, at: 2026-12-03T02:35:00Z }
sources:
  - id: rotations-doc
    resource: docs/ROTATIONS.md
  - id: rotation-go
    resource: internal/brain/rotation.go
---

This page describes the Turtle 1.12 stack: the rotation files play in the Turtle client brain.
`rotation check` reads files only and also checks them against the Forever spell data.

# Rotation file format

> **The brain is Turtle only; the check is not.** A rotation file plays in the Turtle client brain, and no Forever
> brain plays one yet. `rotation check` and `rotation show` read the files only, so they also read the Forever spell
> data with `--forever` or `--spells DIR`; against that data a spell entry of another class is refused too.

Version 1. `rotation check` enforces all of this against the spell data. Unknown `when` fields are an error.

## Top level

| Field | What it does | Default | Example |
|---|---|---|---|
| `version` | Format version; always `1` | Required | `1` |
| `name` | Rotation name (`rotation show`, `brain_start`) | Required | `"my_frost"` |
| `class` | Class it plays | Required | `"mage"` |
| `spec` | Spec it plays | Optional | `"frost"` |
| `mode` | `"add"`: replace nothing; entries play right after `role_healer` (a healing class's extra casts; the class must have a heal kit and the preset must have `role_healer`) | Replace mode | `"add"` |
| `replaces` | Go strategies this file takes the place of | Required (empty with `"mode": "add"`) | `["mage_frost"]` |
| `notes` | What it plays and why | Optional | `"..."` |
| `sources` | Where the idea comes from | Optional | `["..."]` |
| `priorities` | The entries, first to last | Required | See below |
| `kb` | Where a generated file came from: guide `file`, its `sha256`, the `preset` it plays in, the `recipe`, and `unexpressed` rows (`row`, `text`, `why`) | Optional | See [Write a rotation](guide-write-rotation.md) |

## One priority

| Field | What it does | Default | Example |
|---|---|---|---|
| `id` | Entry name in `brain_decision` events | Required | `"fire_blast"` |
| `kind` | `cast`, `attack`, `next_swing`, `auto` or `stance` | `cast` | `"attack"` |
| `spell` | Spell name; the highest known rank is cast | One of `spell` / `spell_id` | `"Fire Blast"` |
| `spell_id` | Spell id instead of a name | One of `spell` / `spell_id` | `10199` |
| `level` | Level of the first rank, checked against the spell data | Optional | `6` |
| `talent` | `true`: the spell is a talent | `false` | `true` |
| `rank` | Cast exactly rank N; never falls back (a missing rank means the entry cannot run) | Highest rank | `1` |
| `target` | `fight`, `melee_mob`, `self`, or `heal` (the triage's pick this tick) | `fight` | `"melee_mob"` |
| `band` | `low`, `normal`, `high`, `move`, `emergency` | `normal` | `"high"` |
| `threat` | Threat note (e.g. `aoe`) | Optional | `"aoe"` |
| `harmful` | Override the spell's harmful flag | From spell data | `false` |
| `alt` | Alternate spells | Optional | `["..."]` |
| `stances` | Stances this entry plays in | All | `["Battle Stance"]` |
| `note` | Human note | Optional | `"..."` |
| `when` | Conditions, all of which must hold | Empty: state default only | See below |

`kind: "auto"` is a ranged auto-repeat (Auto Shot, a wand's Shoot): the spell is sent once at the fight's mob, and the
engine takes it as running while its shots are seen, so the entry is not re-sent on every tick; a refusal ends that run
at once. It names a `spell` or `spell_id` and always targets the fight's mob.

## Conditions (`when`)

State: `state` (`combat`, `rest`, `any`; default `combat` for an enemy target, `any` for self). Mobs: `melee_mob`, `mob_in_reach`, `mobs_in_reach_min`, `mobs_in_cone_min`, `mob_distance_min`, `mob_distance_max`, `mob_on_me`, `tank_holds`, `mob_fleeing`, `mobs_near_mob_min` (hostiles in combat within 8 yd of the fight's mob, the ranged "3+ targets"), `loose_mobs_near_mob_max` (hostiles within 12 yd of the fight's mob that fight neither the player nor the tank, at most this many: a ranged AoE row's target-area veto). Self: `moving`, `in_combat`, `feared`, `after` (`dodge` or `avoided`), `combo_points_min`, `stance`, `self_hp_below` / `self_hp_above`, `power_below` / `power_above` (percent), `mob_hp_below` / `mob_hp_above` (percent). `moving` is the unit's **server-side** movement, the spline the core sends for it: a mob's walk it reads, while the agent's own client-driven walk is not echoed to it as a spline, so its own row reads as standing and a `when.moving` on a `self` row does not see the agent's walk. Auras: `self_aura`, `no_self_aura`, `self_aura_missing` (or under a minute left), `mob_aura`, `no_mob_aura`, `mob_stacks_below`, `mobs_lacking_aura`. Levels: `level_min`, `level_max` (1–60, min at most max). Heal target only: `heal_hp_below`, `heal_is_tank`, `heal_no_aura`; any target: `members_hurt_min`.

## Built-ins, digests, KB files, load rules

Seven rotations ship in the binary: `frost_mage`, `fire_mage`, `arcane_mage`, `shadow_priest`, `arms_warrior`, `fury_warrior`, `tank_warrior`. `fire_mage` and `arcane_mage` are file-only presets with data rotations inside; the rest are data twins of the Go strategies with the same name. Thirty-one `kb_*` rotations ship beside them (38 files in `internal/brain/rotations/`), one per PvE spec of the Turtle knowledge base, generated by `tools/kbrotgen` (`mode: add` files replace nothing).

Two arms of a test name the same rotation only when the file is the same: each rotation carries a short digest of its file bytes (`SHA`, 12 hex chars), printed as `brain:"my_frost@<digest>"` in the report and `rotation show` output. `rotation show kb:<name>` prints the `kb:` line (`file`, count of `unexpressed` rows) so a silent drop is impossible.

Names must be new: registering a file under a taken name (built-in or loaded) is refused (`rotation "frost_mage" exists already: give the file another name`). A file that replaces none of the preset's strategies is refused (`rotation "x" replaces ..., and the strategies [...] have none of them: it is for another class or spec`); an unknown rotation name at start answers `rotation "x" is unknown (known: ...)`. Duplicate priority ids fail `rotation check` the same way unknown `when` fields do. A spell entry of another class fails it too (`Heroic Strike: a warrior spell, and the file is for a mage`), which needs a data source that names a spell's class: `rotation check --forever`, `--spells DIR`, or `rotation show` with either flag.
