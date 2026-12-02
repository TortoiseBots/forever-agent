---
type: Reference
title: Combat CLI
description: rotation, pulltest and fight-score with every flag, default and exit code.
tags: [turtle, combat, cli, reference]
status: stable
generated: { by: forever-agent docs, at: 2026-12-01T16:32:00Z }
sources:
  - id: rotation-cmd
    resource: cmd/forever-agent/rotation_cmd.go
  - id: pulltest-cmd
    resource: cmd/forever-agent/pulltest_cmd.go
  - id: fight-score
    resource: cmd/forever-agent/fight_score_cmd.go
---

This page describes the Turtle 1.12 stack. `pulltest` refuses a ForeverCore server; `rotation` reads files only.

# Combat CLI

> **Turtle commands.** `pulltest` on this page runs against the Turtle stack only; against a Forever server use the
> replacement `forever-agent help` prints (some have none yet). `rotation` reads no server at all, and `rotation check`
> and `rotation show` also read the Forever spell data with `--forever` or `--spells DIR`. `fight-score` also scores a
> Forever run's fight record with `--set spell_oracle=forever`, and warns in the reading that the record names no core.

Three offline commands. None logs in; `rotation` and `pulltest` read files only. Exit 0 on success, 2 on bad flags, arguments or files.

## rotation

```
usage: forever-agent rotation list
       forever-agent rotation show [--level N] [--forever | --spells DIR] <name|file.json>
       forever-agent rotation check [--forever | --spells DIR] <file.json>...
```

| Subcommand | Flags | Defaults | Example |
|---|---|---|---|
| `list` | None | — | `forever-agent rotation list` prints `name class spec replaces ...` per line |
| `show` | `--level N` (number), `--forever`, `--spells DIR` | `0`: no rank choice shown; the Turtle spell data | `forever-agent rotation show --level 30 frost_mage` |
| `check` | `--forever`, `--spells DIR` | The Turtle spell data | `forever-agent rotation check my_frost.json` prints `my_frost.json: ok` |

`show` takes a built-in name, or a file when the argument ends in `.json` (read, not registered). `check` prints `<file>: ok` per good file on stdout and `<file>: <reason>` per bad file on stderr; any bad file exits 2. Both use plain flag parsing: put the flags before the file names, and end the flags with `--` when a file name starts with a dash (`forever-agent rotation check -- -my_frost.json`).

`--forever` checks against the Forever spell data this build carries; `--spells DIR` against that directory's `spells.tsv` and `names.tsv` (or `names.tsv.gz`). Both read the Forever data, which names each spell's class, so a file whose entry names another class's spell is refused (`Heroic Strike: a warrior spell, and the file is for a mage`). A name two classes share keeps the file's own class's ranks and first-rank level (`Cure Poison` is level 14 for a druid, level 16 for a shaman, and an explicit `spell_id` is checked on its own row). Without either flag the Turtle table is checked, which has no class for a spell.

## pulltest

```
usage: turtle-agent pulltest [--json] <result.json>
       turtle-agent pulltest --compare <a.json> <b.json>
```

| Flag | What it does | Default | Example |
|---|---|---|---|
| `--compare` | Print the change from the first result to the second | Off: print one result as a table | `turtle-agent pulltest --compare a.json b.json` |
| `--json` | Print the result (or, with `--compare`, the two summaries) as JSON | Off: human table | `turtle-agent pulltest --json a.json` |

A result is the `<trace without .jsonl>.pulltest.json` file beside the trace, or a `dungeon_status` answer saved as JSON. `pulltest`, `rotation show` and `rotation check` use plain flag parsing: put flags before the file names (`turtle-agent pulltest --json a.json`, `turtle-agent rotation show --level 30 frost_mage`, `forever-agent rotation check --forever my_frost.json`). On/off flags take `=` (`--json=true`); a space-separated value is read as the next file instead.

## fight-score

```
usage: turtle-agent fight-score [--json] [--mt NAME] [--ot A,B] [--set check=value] <combat-fight.json>...
```

| Flag | What it does | Default | Example |
|---|---|---|---|
| `--json` | Print the reading as JSON | Off: human table | `turtle-agent fight-score --json combat-fight-1.json` |
| `--mt NAME` | Main tank name | The first tank in the fight | `turtle-agent fight-score --mt <name> f.json` |
| `--ot A,B` | Off-tank names, comma separated | The other tanks | `turtle-agent fight-score --ot <a>,<b> f.json` |
| `--set check=value` | Change a threshold; `spell_oracle=forever` selects the Forever spell data | `spell_oracle=20` | `turtle-agent fight-score --set spell_oracle=20 f.json` |

`--set` takes any known trace-score threshold (`rest_share`, `stale_party`, `walk_stops`, `threat_off_tank`, `order_refusals`, `feed_stalls`, `stuck`, `facing`, `idle_share`, `interrupt_cover`, `taunt_latency`, `cc_hold`, `pet_threat`, `spell_oracle`, `oom_in_fight`); only the oracle threshold changes a fight score, and an unknown id is refused (`--set: no threshold for check "x" (have ...)`). A numeric `spell_oracle` is the active-seconds threshold; the word `forever` selects the Forever spell data instead. No fight record names its core (both bot module builds write the same fight JSON), so the selected oracle is used as asked: an explicit `forever` adds a warning to the reading (a `warnings` array in the JSON, a `warning:` line in the text) that the record could not confirm its origin, and nothing is refused. Every reading names the oracle that produced it (`spell oracle <name>` in the header, `spell_oracle` in the JSON). Warnings never fail: exit 0 with findings, 2 on usage.

Fight-score, like `trace-score`, `scenario`, and `pulltest`, uses plain flag parsing: put flags before the file names. On/off flags take `=` (`--json=true`); a space-separated value is read as the next file instead.
