---
type: Guide
title: Write a rotation
description: Add a priority-list rotation file, check it against the spell data, and load it.
tags: [turtle, combat, rotation]
status: stable
generated: { by: forever-agent docs, at: 2026-12-01T16:32:00Z }
sources:
  - id: rotations-doc
    resource: docs/ROTATIONS.md
  - id: rotation-cmd
    resource: cmd/forever-agent/rotation_cmd.go
---

This page describes the Turtle 1.12 stack: the rotation files play in the Turtle client brain.
`rotation check` reads files only and also checks them against the Forever spell data.

# Write a rotation

> **The brain is Turtle only; the check is not.** A rotation file plays in the Turtle client brain, and no Forever
> brain plays one yet. `rotation check` and `rotation show` read nothing but the files, so they also read the Forever
> spell data: `--forever` is the data this build carries, `--spells DIR` the data in a directory (`spells.tsv` and
> `names.tsv`, or `names.tsv.gz`). A file checked that way also fails when a spell entry names another class's spell
> (`Frostbolt` in a warrior file); the Turtle table has no class for a spell, so that check needs `--forever` or
> `--spells`.

A rotation is a JSON file (version 1): a priority list of one class and spec that the brain plays instead of the Go strategy it replaces.

## 1. Copy the shape

```json
{"version": 1, "name": "my_frost", "class": "mage", "spec": "frost", "replaces": ["mage_frost"],
 "notes": "what it plays and why", "sources": ["where the idea comes from"],
 "priorities": [
  {"id": "fire_blast", "spell": "Fire Blast", "level": 6, "target": "melee_mob", "when": {"melee_mob": true}},
  {"id": "frostbolt", "spell": "Frostbolt", "level": 4, "target": "fight"}]}
```

`replaces` names the Go strategies this file takes the place of. The preset keeps everything else: buffs, drinking, positioning, interrupts, consumables.

## 2. Order the priorities

Entries run top to bottom; an earlier entry beats a later one of the same band (`low`, `normal`, `high`, `move`, `emergency`). The engine casts the most relevant entry that can run now: spell known, off cooldown, enough power, in range, the `when` true. So the list reads "the first that works".

Each entry needs `id` (its name in `brain_decision` events), `spell` (a name; the highest known rank is cast) or `spell_id`, and `level` (the level of the first rank, checked against the Turtle spell data; `talent: true` for a talent). `target` is `fight`, `melee_mob`, `self`, or `heal` (the triage's pick this tick). `when` is a closed set of conditions that must all hold: state (`combat`, `rest`, `any`), mobs and distances, health and power percents, auras, `moving`, `stance`, `combo_points_min`, and more. An unknown `when` field is an error.

## 3. Check it

```sh
turtle-agent rotation check my_frost.json
```

This checks spell and aura names, first-rank levels, ids, bands and conditions against the Turtle spell data. It reads
nothing but the files. Fix what it names; `my_frost.json: ok` is the gate.

A file written for the Forever spell data is checked the same way with `--forever` (the data this build carries) or
`--spells DIR` (the `spells.tsv` and `names.tsv` or `names.tsv.gz` of a directory); the flags go before the file names.
`rotation show --forever --level N my_frost.json` prints the rank the Forever data gives at that level.

## 4. Load it

Put the file in a folder and name the folder `rotations_dir` in the settings. Names must be new: a built-in name is refused. Then name it in `brain_start` (`"rotation": "my_frost"`) or `dungeon_run`. See the current list any time with `turtle-agent rotation list`, and preview one rank choice with `turtle-agent rotation show --level 30 my_frost`.

Special shapes: `rank: N` casts exactly rank N, never falling back; `target: "heal"` entries run through the healer's cast path; `"mode": "add"` with empty `replaces` inserts the file after `role_healer` instead of replacing anything (for a healing class's extra casts; the class must have a heal kit). The full field list is in [Rotation file format](reference-rotation-format.md).
