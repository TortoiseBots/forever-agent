---
type: Guide
title: Plan tools
description: Check, lint, probe, stage, export, scout and compare a dungeon plan offline, before it costs a run.
tags: [dungeons, tools, checks, export]
status: stable
generated: { by: forever-agent docs, at: 2026-12-05T04:45:00Z }
sources:
  - id: plan-check
    resource: cmd/forever-agent/plan_check_cmd.go
  - id: plancheck
    resource: internal/dungeon/plancheck.go
  - id: plan-export-walkpoints
    resource: internal/planexport/walkpoints.go
  - id: plan-probe-cmd
    resource: cmd/forever-agent/plan_probe_cmd.go
  - id: plan-probe-forever
    resource: cmd/forever-agent/plan_probe_forever.go
  - id: trash-check-cmd
    resource: cmd/forever-agent/trash_check_cmd.go
  - id: stage-check-cmd
    resource: cmd/forever-agent/stage_check_cmd.go
  - id: plan-scout-cmd
    resource: cmd/forever-agent/plan_scout_cmd.go
  - id: path-parity-cmd
    resource: cmd/forever-agent/forever_path_parity.go
  - id: path-parity-answer
    resource: cmd/forever-agent/path_parity_answer.go
  - id: plan-export-cmd
    resource: cmd/forever-agent/plan_export_cmd.go
  - id: plan-diff-cmd
    resource: cmd/forever-agent/plan_diff_cmd.go
  - id: plan-list-cmd
    resource: cmd/forever-agent/plan_list_cmd.go
---

# What these tools are for

A plan is checked offline, on the same navmesh the server walks on, before a run spends a session: every command
here reads the plan file (or the rows exported from it), the mmaps folder and, for some checks, the map's world
export, and writes a report. None of them logs in, sends a packet or changes the plan; only `plan-scout
--apply-fixes` writes a corrected copy, never in place.

The mmaps folder is the server's own `data/mmaps` copy: `<map>.mmap` plus `<map>*.mmtile` for the 1.12-format mesh,
or `MMMM.mmap` plus `MMMM_XX_YY.mmtile` for a ForeverCore mesh (`--forever`). See
[navmesh-and-maps](navmesh-and-maps.md) for what those files are.

# plan-list

One row per plan file of a folder: name, map, kind, the first word of `status`, and the whole `forever_status`.

```bash
forever-agent plan-list [--dir dungeons] [--json]
```

Output is a tab-separated table headed `NAME MAP KIND STATUS FOREVER`, sorted by name. With `--json` it prints an
array of `{name, map, kind, status, forever_status}`. Files whose name is not a plan name are skipped; a plan that
does not load stops the command with the loader's error (exit 2).

# plan-check

Walks every point of a plan on the navmesh, in the order a driver goes: from the previous leg's end through each
`via` point to the leg's `to`, then every pull group, the steps' stand points and the boss. It reports the points the
mesh cannot take, the packs the party cannot see from where it pulls, the objects and items nothing provides, and the
lints below.

```bash
forever-agent plan-check [--dir dungeons] --mmaps DIR [--from-leg N [--from-pull-group N]] \
    [--spawns DIR] [--floor-aware] [--approach-hops] \
    [--forever [--spawns DIR|FILE] [--parent MAP=PARENT]... [--server-strict]] [--strict] [--json] <plan>...
```

| Flag | Default | Meaning |
|---|---|---|
| `--dir` | `dungeons` | The folder with the plan files. |
| `--mmaps` | required | The mesh folder. With `--forever` its 16-format files. |
| `--from-leg` | `0` | Check from this leg on; the legs before it only place the party. |
| `--from-pull-group` | all | With `--from-leg`: start at this 0-based pull group of that leg. |
| `--spawns` | `<dir>/../tools/dungeongen/testdata/mapN` | The map's world export, for the aggro, patrol, joiner and object lints. |
| `--floor-aware` | off | Build the rows for the lints with the floor-aware cutter (`plan-export --floor-aware`). |
| `--approach-hops` | off | Build them with the approach hops (`plan-export --approach-hops`). |
| `--forever` | off | Read `--mmaps` as the 16-format files and `--spawns` as a ForeverCore world export (a map folder or a root of `map<N>` folders) or a TSV spawn list. |
| `--parent` | none | With `--forever`: the server's parent-map rule, `MAP=PARENT` (repeatable), the rule the live player-led run plans with. Refused without `--forever`. |
| `--server-strict` | off | With `--forever`: a hop the server's own `PathGenerator` query cannot walk whole fails the check (the `server partial`, `server nopath` and `server end off` findings below). By default they are warnings. Refused without `--forever`, and with `--sql` (there are no hops to query). |
| `--strict` | off | Any lint finding fails the check, not only an error-severity one. |
| `--json` | off | Print the report as JSON. |

Exit codes: `0` every point is fine and no lint error; `11` a point fails or a lint error exists; `2` a usage error,
a plan the loader refuses, or a mesh that cannot answer (no cgo build, or no files for the map).

What you see, per plan (the counts below are an abbreviation of one run):

```text
<plan>: ok, <N> points on the map <M> navmesh
<plan>: <k> of <N> points fail (<r> root, <s> re-anchored after an earlier failure)
leg 5 (tunnel) to 12.0 -300.5 -44.0: unreachable (...)
<plan>: 3 hops exempted by the plan (check_skip)
<plan>: lints: water 1, short hop 2, aggro 4 -- ...
```

Each failing line names the leg, its name, the part (`via 2`, `direct via 1`, `to`, `pull group 9 of 12
(from_pull_group 8)`, `boss look`, or a step path such as `steps[0]`), the point and the reason. Reasons are
`unreachable`, `no line of sight`, `too far`, `off the mesh`, `detour` (a warning only), `outside the zone` (an area
trigger's stand outside it), `needs a mapping walk` (the point is marked `needs_walk`), `in an avoid box`, `cut by an
avoid box`, `server unreachable` (the server's own query refuses the hop), `hop inside the arrival radius` (the
point is within 3 yd of the one before, so the run never sends the move) and `key` (a keyed object without its
item, or an item nothing provides). Warnings are `needless direct`, `estimated patrol period`, `server partial`,
`server nopath`, `server end off` and `server query failed` (the ForeverCore findings below) and `pack spread` (a
pull group whose members stand more than 20 yd apart, `PackSpreadYd`, on spawns the world data does not link as one
pack: a `creature_groups` group that aggros together, or a `creature_linking` edge with an aggro flag, is what links a
real pack — a formation-only group and a plain link are not one — and no stand is in the sight of both, so the tank may
refuse the far member. Split the group, or keep it on purpose and read the warning as the price of one planned pull). `pack spread`
reads the world export like the aggro lints, so a map without one is not judged. None of the three fails the plan. Hops the plan
exempts with `check_skip` are listed with the plan's reason.

A `water` finding is an error on a gather anchor or a stand (the run leader refuses a fight from water) and on a walk row (`move` or `hold`) whose point floats in a hole of the mesh over a water surface: the server's route to that point is a swim, with no floor to wade on. A walk onto the water's own floor is a warning - the module wades the shallows in an instance - and a pull or boss row's point (the pack a stand-pull matches, not a spot the party walks to) keeps the warning too. With `--forever` a row the export marked as a swim point (flag 524288: the map probe found its point in deep water) keeps its `water` finding as information: the module swims it at the surface with `AiPlayerbot.DungeonRunSwim = 1`, and a `swim` finding names the point and the setting. A `swim` finding never fails the check. A point that floats in a hole of the mesh is wet when a water floor within 4 yd (one client liquid cell, a 533.3-yd map tile over 128 cells) stands at its own level, the 0.6-yd jump height the client's liquid probe adds to a surface included.

The lints are counted by name: `water`, `swim`, `off-floor`, `edge`, `ledge`, `short hop`, `aggro`, `boss_aggro`, `patrol`,
`reach`, `hop_len`, `arrival`, `climb_anchor`, `joiners`, `objects`. `joiners` is the pull-size estimate: bodies
outside the target pack (three or more is an error) and a body count over the row's ceiling (8 for a raid, 6 for a
party, or the plan's `pull_ceiling`). `objects` needs a world export with game objects: a spawn list that holds none
says so instead of approving a plan whose doors were never checked. `aggro` on a stand leaves out only what the next
pull or boss row takes: its entries within the row's reach, a boss row's own entry with the module's 30 yd default
radius, and their linked groups. A spawn of the same entry outside that reach is another pack of the entry, so its
aggro still counts at the stand; a pull row that lists a boss entry leaves that boss out wherever it stands, because
the pull takes it from its script aggro.

With `--forever` the check also walks the plan the way the live player-led run does: from the plan's `entrance` (where
the run enters) to each walk point in order, one route per hop with the call the live walker makes (`PathTo`: the
client's polygon lookup in a 3 yd round and 5 yd high box, then a 3 yd round and 50 yd high one, and its
`complete`/`partial`/`none` verdict), starting each hop where the one before ended. The points are the `via` and `to`
points, every approach point, the steps' stand points, the stand the run computes itself for a pull group the plan gives
no `approach` point (`DefaultLookPoint`: the 21 yd look standoff on the line from where the party stands, recomputed
from the end of the hop before it), and the boss's own `position`, which the run walks to after its approach points. A
hop whose route is not `complete` fails the check with `walk points the run's own walk cannot complete`: the run stops
there with `walk:none` (no polygon in either box) or `walk:partial` (the point more than 7 yd from the mesh, the
client's `FAR_FROM_POLY` rule, or no corridor to it), and the line names the route's own reason. Give such a pull group
an `approach` point on the floor instead: the run then stands where the plan says. A walk point an exported move, pull or boss
row marks as a swim point is exempt: with `AiPlayerbot.DungeonRunSwim = 1` the run swims it at the surface, so the hop is
not planned and is listed under the walk exemptions with the swim reason; a wet point no exported row carries (a hold or
a computed stand) is still walked and judged.

The check also replays ForeverCore's own path query on every hop it walks as a run-leader move: a via, a leg's `to`, a
step's stand, a pull group's or boss's approach point, and a hold's spot. That is the same `PathGenerator` query,
with a fresh corridor and a bot player's budgets, that the bot module's lead-move judge makes, and the module's
`CheckMove` verdict on its answer. (A pull group's or boss's look hop is the driver's own look walk, not a
run-leader move, so it is not queried.) Three findings come from it, each naming the point and the distance:

- `server partial`: the path is `incomplete` and ends short of the row (a polygon or point budget runs out, the
  corridor stops at the goal's polygon, or the goal stands more than 7 yd from its polygon).
- `server nopath`: the query finds no corridor at all, or no mmap tile holds an end, and it walks the 2-point
  shortcut instead.
- `server end off`: the path is complete but its end stands more than 5 yd (`MaxMoveEndOffset`) from the row, which
  the module answers `off-mesh`.

They are warnings: a plan with only these findings still exits `0`. `--server-strict` makes them failures (exit
`11`), for a run that must be able to walk the core's own answer. The offline walk judges first, so a hop the offline
planner already fails is not queried again, and a server finding does not move the party: the hops after it are
checked from the row the plan gives. The replay reads one tile further than the offline walk may need; a tile only it
reads that cannot be read leaves the offline answer standing as the warning `server query failed`, or fails the hop
under `--server-strict` (its server answer is then unproven).

When `--from-leg` (and with it `--from-pull-group`) starts the check inside the plan, the walk and the lints start there
too: the party is placed at that leg's start (or at the pull group's gather spot), the first checked row is measured from
that point rather than from the row before it, and the legs, or the groups and the leg's own walk before it, are neither
walked nor linted, exactly as the driver starts a run there. A start element the export leaves out (an optional or
`skip_export` leg, a group with no rows) resumes the lints at the first exported row after it, and the `lints:` note names
the resume.

The check does not path the hops the run does not path, and says so: an `exact`/plain hop the plan marks `check_skip`
(the plan's reason is printed), a `direct` waypoint (the run walks a straight line), a `gm_cross` (a GM move, nothing is
walked), and a point inside the run's 2 yd arrival radius (`walkToWithin` sends no path and the party stays). The first
three re-anchor the chain at the plan's point and the arrival radius leaves it where the party stands, so the hops after
any of them are still checked. The output names both numbers:

```text
<plan>: ok, <N> points on the map <M> navmesh
<plan>: <k> walk hops planned with the run's route, <e> exempt (<c> direct, <s> check_skip, <g> gm_cross, <a> within the arrival radius)
```

`--sql FILE` lints a deployed world migration instead: `plan-check --mmaps DIR --sql FILE [--plan NAME]` walks the
rows the server actually runs and prints only the lints.

# plan-probe

Replays every hop of a plan's exported run-leader rows on the navmesh with both queries (the server's own path
query and the offline planner), looks up each row's floor, and samples the walk's surface: where a row sits under or
over the floor, where the server refuses a hop, where the walk crosses water, lava or a cliff.

```bash
forever-agent plan-probe [--dir dungeons] [--sql FILE [--plan NAME]] --mmaps DIR [--json] [--out DIR] [--from-step N] [<plan>|<path.json>]
forever-agent plan-probe --forever --sql FILE [--plan NAME] --mmaps DIR --spawns FILE [--server-strict] [--json] [--out DIR] [--from-step N]
```

- A plan name reads `<dir>/<name>.json` and rebuilds its rows as `plan-export --mmaps` cuts them; a `.json` path does
  the same for that file.
- `--sql FILE` probes a deployed migration instead — the exact rows the server runs — and `--plan` picks one when the
  file holds several.
- `--out DIR` writes `probe-<plan>.json` and `probe-<plan>.txt`.
- `--from-step N` keeps only the segments that end at run-leader step N or later.
- `--server-strict` (with `--forever`) makes ForeverCore's own query's findings fail the segment; by default they are
  warnings. Refused without `--forever`.

With `--forever` the server query is the Forever walker's own (`PathTo` with the Forever walk filter, which keeps out
of lava and slime) and its answer is the segment's verdict, in the probe's own words: `server NOPATH`,
`server unreachable`, `server partial` (the Forever walk stops short of the row) and `server off-mesh` (the end stands
away from the row).

ForeverCore's own `PathGenerator` query (the module's lead-move query: smoothed 4-yd points, a fresh corridor, a bot
player's budgets) is replayed on every hop too, as an added finding with the module's `CheckMove` verdict: `server
nopath` (no corridor, or no mmap tile for an end), `server partial` (the path ends short of the row) and `server end
off` (a complete path whose end stands more than 5 yd from the row); each names the point and the distance. A pull or
boss row's complete path may end at its stand, within the row's radius plus that 5-yd offset, without a `server end
off`. These findings are warnings and never replace the walker's verdict; `--server-strict` makes them fail the
segment (exit `20`). A replay that cannot run at all is the warning `server query failed` (`bad` under
`--server-strict`, because the hop's server answer is unproven); the rest of the report is still written.

Exit codes: `0` no bad segment, `20` at least one bad segment, `1` the navmesh could not answer, `2` a usage error.
The report is `tb-plan-probe` version 1 with a verdict per segment (`ok`, `warn`, `bad`) and its counts.

# trash-check

Estimates what one walk of a plan wakes besides its own pulls: the packs whose aggro radius, family assist hop,
aggro link or creature group brings them along, and the patrol windows in which a loop crosses the route. A pack the
plan's own pull or boss row clears before the segment is dead and ignored.

```bash
forever-agent trash-check [--dir dungeons] [--sql FILE [--plan NAME]] [--spawns DIR] [--patrols FILE]... \
    [--mmaps DIR] [--level N] [--spread YD] [--aggro-rate R] [--assist-yd 10] [--json] [--out DIR] \
    [--dash-out FILE] [--fail-on danger|patrol|any] [<plan>|<path.json>]
```

| Flag | Default | Meaning |
|---|---|---|
| `--sql` | none | Report on a deployed migration's rows (recommended); `--plan` picks one of several. |
| `--spawns` | `<dir>/../tools/dungeongen/testdata/mapN` | The map's world export. |
| `--patrols` | none | A patrol recording (`patrol-record` output); repeatable. It replaces the DB patrol it matches and is otherwise added. |
| `--mmaps` | none | The mesh: the route is then the server's own path; without it the route is straight lines. |
| `--level` | plan's `level_band[0]` | The party's lowest level. |
| `--spread` | 10 raid / 3 party | How far the party spreads from the route, yd. |
| `--aggro-rate` | `1` | Scales every aggro radius. |
| `--assist-yd` | 10 (20 with `--forever`) | The family assist hop's radius. |
| `--out` | none | Write `trash-<plan>.json` and `trash-<plan>.txt`. |
| `--dash-out` | none | Write the patrols as the dashboard's `patrols.json` data file. |
| `--fail-on` | none | Exit 21 when a finding of this class exists: `danger`, `patrol` or `any`. |

The report is `tb-trash-check` version 1. Every segment carries one of four verdicts, worst first: `danger` (wakes a
pack no row pulls there), `patrol` (a loop crosses the route or a stand), `own` (the plan's own pull here) and
`clear`. The text ends with `<plan>: N steps, M segments: a clear, b own, c patrol, d danger` and the model's own
caveats: positions are static, patrol phase is unknown without a recording, and there is no line of sight, so aggro
through a wall is over-counted.

# stage-check

Answers where a server-side run leader would stage the party for one leg, offline: the leg's first row (or, without
rows, its first plan point), whether the server's path query can walk from that point to the leg's next point, the
dangers a fresh instance still holds, and where a safe point before the leg sits when the first point cannot be
staged. It runs the same `dungeon.StageLeg` checks the driver's staging uses, so a leg that would refuse to stage is
refused here first.

```bash
forever-agent stage-check [--dir dungeons] --mmaps DIR [--cleared-through LEG] [--server-steps N] [--json] <plan> <leg>
forever-agent stage-check --forever --mmaps DIR --sql FILE [--plan NAME] [--cleared-through LEG] [--json] <plan> <leg>
```

| Flag | Default | Meaning |
|---|---|---|
| `--dir` | `dungeons` | The folder with the plan files. |
| `--mmaps` | required | The mesh folder: `<map>.mmap` and tiles, or with `--forever` the 16-format `MMMM.mmap` files. |
| `--forever` | off | Stage on the Forever side's inputs: the run leader's exported migration (`--sql`) for the first row, on v16 tiles. With `--forever`, `--sql` is required. |
| `--sql` | none | With `--forever`: the migration the leg's first row is read from (`plan-export --forever` output). |
| `--plan` | the `<plan>` argument | With `--forever --sql`: the plan in the file when it holds several. |
| `--cleared-through` | none | Legs `0..this one` count as cleared, so their packs are dead when this leg stages. |
| `--server-steps` | `0` | The step count `.bot run list` shows for the plan; it picks the exporter option set the first row comes from. Old-server runs only. |
| `--json` | off | Print the result as JSON with the same fields the RPC's `staged: false, dry_run: true` result carries. |

The leg may be a number (0-based) or a name. Exit codes: `0` the leg stages; `13` it refuses (the reason, the back-off
point and the earlier-leg proposal are printed); `2` a usage error, an unknown plan or leg, or a mesh that cannot
answer. The text form is one line per finding:

```text
<plan> leg 3 <name>: stage at 12.0 -300.5 -44.0 (leg_first; first point from rows)
proposal: before_leg leg 2 <name> at 10.0 -295.0 -44.0 (12 yd back)
```

`first point from rows` means the migration's first move row for that leg was used; `first point from plan` means
the leg is in the migration without any move row, so the leg's first plan point was used. An optional or
`skip_export` leg omitted from `--sql` is refused instead: `the migration's first row cannot stage it; stage from
the plan file instead`, exit 2.

# plan-export

Writes a plan as one idempotent world migration for the bot module's run leader: the rows of `ai_dungeon_plan`,
`ai_dungeon_leg` and `ai_dungeon_step`.

```bash
forever-agent plan-export [--dir dungeons] [--allow-draft] [--drop-companions-loot [--carrier-chests]] \
    [--gm-cross-direct] [--approach-hops] [--floor-aware] [--skip-legs NAME,...] [--with-optional NAME,...] \
    [--with-legs NAME,...] [--mmaps DIR] [--rev SHA] [--stamp YYYYMMDDHHMMSS] [--force] --out FILE|DIR (<plan>... | --all-live)
forever-agent plan-export --forever ... --out DIR|FILE (<plan>... | --all-live)
forever-agent plan-export --forever --last-leg NAME ... --out DIR|FILE <plan>...
forever-agent plan-export --forever --report [--dir dungeons] [--last-leg NAME] [<plan>...]
```

| Flag | Default | Meaning |
|---|---|---|
| `--out` | required | The migration file, or a folder: the file is then named `<stamp>_world.sql`. |
| `--all-live` | off | Export every plan whose `status` starts with `live-checked`. |
| `--allow-draft` | off | Export a named `draft` plan (refused without). |
| `--mmaps` | none | Cut a hop over 60 yd between two moves into via points along the mesh, and mark every move, pull and boss row whose point is in deep water with the swim flag (524288); a wet `move_direct` is written as a plain `move` at the same point (no direct hop is flagged) and a wet `move_hop_exact` fails the export; without it the long hops are only listed and no swim flag is written. In the `--forever` export a cut point in or under water is kept, so a crossing is a chain of swim rows at most 50 yd apart (the module swims each at the water's surface; a wet span is split this way even with `--floor-aware`), and a pull, boss or hold whose point is in deep water gets its hop cut even without `--approach-hops`; the run-leader export drops those points and leaves one hop between the dry sides. |
| `--floor-aware` | off | Cut hops the floor-aware way: up to 110 yd stays whole, tight corners and shallow turns get no row, kept corners are pushed 3 yd off walls, and split points take their z from the floor. |
| `--approach-hops` | off | Also cut the hop to a pull, boss or hold that is over 50 yd from the anchor before it into move rows. |
| `--skip-legs` / `--with-optional` / `--with-legs` | none | Leave leg names out / write optional leg names in anyway / write `skip_export` leg names in anyway; each with a warning, an unknown name refused. |
| `--drop-companions-loot` | off | Export a plan with a `companions_loot: false` leg anyway (the rows cannot carry it); `--carrier-chests` adds that leg's chests as carrier rows. |
| `--gm-cross-direct` | off | Export a `gm_cross` waypoint as a straight walk instead of refusing the plan. |
| `--rev` | the plan folder's `git rev-parse` | The forever-agent commit named in `ai_dungeon_plan.source`. |
| `--stamp` | now, UTC | The migration's timestamp. |
| `--force` | off | Replace an existing file; never edit a migration that is applied. |
| `--forever` | off | Write the rows a ForeverCore server module reads (its own object entries from `alt_entries`, one unit row per pack member and per boss), and refuse a plan field the format cannot carry. A boss whose point is a pull member's spot (a pooled boss at the spot its row names) keeps that member's row instead of a second one: the module's plan match gives one spawn per row, and the boss step reads its own entry. Only a pack row the export writes counts: a pull group in a leg `--last-leg` or `--skip-legs` leaves out is no row, so the boss keeps its own unit row there. The row kinds are the module's: `move`, `move_direct`, `move_hop_exact`, `pull`, `boss`, `loot`, `open`, `open_proof`, `use_on`, `use_item`, `wait_object`, `wait_clear`, `rest`, `ritual`, `gossip` and `hold`. A step's `hold`, a pull group's `hold` and a boss's `hold` become the `hold` row (with `escort_npc` as the module's escort flag 65536), a boss's `no_spawn` leaves out his own unit row (the script summons him) and refuses `first` adds on the same step (the module's boss search accepts any corpse on the step), and a unit `wait_for` is left out with a note only when the plan gives an `agent_only` reason; a unit wait with neither is refused. |
| `--last-leg` | none | With `--forever`: write that leg and the ones before it and leave the rest out; a name the plan does not hold is refused. A raid plan needs it, and every leg the selection writes must carry `forever_checked`: a leg a Forever check has not remapped may name spawns the server does not have. |
| `--report` | off | With `--forever`: print one record per plan file (exported, or refused and why) and write nothing; it cannot be combined with `--out`. |

A file whose base name is not `YYYYMMDDHHMMSS_world.sql` gets a note: the server's updater will not take it. The
written migration is read back and compared with the built rows before it is left on disk.

# plan-scout

Checks a plan's exported rows offline and writes a report plus a fix file of proposed corrections; with `--live` it
adds a live pass on a test server (a GM account on a leased slot) and merges what it saw.

```bash
forever-agent plan-scout <plan> [--dir dungeons] [--sql FILE] [--mmaps DIR] [--spawns DIR] [--from LEG] \
    [--until LEG] [--party-level N] [--out DIR] [--json] [--fix-out FILE] [--fix-in FILE] [--apply-fixes DIR] \
    [--fail-on fail|warn] [--live <server> [--slot N] [--holder NAME] [--slots FILE] [--binary PATH] \
    | --forever [--parent MAP=PARENT] [--live --slot DIR]] [--walk-budget 5m] [--max-minutes 20]
```

- `--mmaps` defaults to `~/forever-agent-mmaps`; `--spawns` to the map's export under `tools/dungeongen/testdata`.
- `--out` defaults to a new `./plan-scout-<plan>-<stamp>` folder; it always holds `scout-<plan>.json` and
  `scout-<plan>.txt`. The text lists every non-ok step, then `N steps: a ok, b warn, c fail, d skip (s)`.
- `--fix-out FILE` writes the fix file (`tb-scout-fix` version 1) even when there are no fixes.
- `--fix-in FILE` uses the fixes of a recorded fix file (`tb-scout-fix` version 1: an earlier `--fix-out`, or the list a
  live pass wrote) instead of this pass's own proposals, so a walk's fix list can be re-run or applied later. It proves
  the file was made for this plan's own exported rows (format and version, plan and map, the rows' sha256) and refuses
  one that was not. A replay then checks each applicable fix before applying it: its kind and payload must be ones
  `--apply-fixes` applies (a `snap_point` carries a point; vias fit an `insert_via` or `dry_detour`), its target must be
  the plan element its step's row names in this export (the target is taken from the export, not from the file), and
  every destination must be a point the file records whole and the map's mesh holds by the walk rule — the nearest floor
  within 2.5 yd sideways and 3 yd up or down of the recorded point, not any floor a wider lookup window finds — and a
  missing coordinate is never read as zero. A fix that fails
  is dropped with the reason in the report notes, `dropped.json` and stderr, and the rest still land; a list the replay
  refuses whole writes no copy and exits 27 when it is applied. It cannot be combined with `--live`: a live pass merges
  the fixes it finds.
- `--apply-fixes DIR` writes a patched plan copy and `<plan>.diff` into a new or empty folder; it refuses a folder
  inside a `dungeons/` folder, and with `--sql` it first proves the migration's rows equal the plan's export. Each
  applicable fix is applied on the plan the fixes before it left and then checked: one the plan loader refuses, or that
  adds a plan-check issue against the plan as it was, is undone and recorded in `dropped.json` beside the copy with its
  reason (for a plan-check issue, the issues it makes), and the rest of the list still lands. Point moves run before
  insertions, and insertions of one list back to front, so an insertion never shifts the element a point move names; an
  insertion into a stand-pull row's approach list lands before the stand, so it never becomes the stand a `move_stand`
  repaired. A stand move runs before the other point moves; a later point move that would write the same plan point —
  a `snap_point` of the approach point a pull row's `move_stand` repaired, for one — is dropped with the conflict named,
  and the accepted stand stays. A `move_stand` fix moves the plan element its row names (a leg's `to` point, a via, an
  approach point or a step's stand); a pull row's stand is the last approach point, and a boss row's stand is the last
  approach point before the boss (both created when there is none) — never the boss's position. A boss hold row sits at
  the hold's spot, which the hold's own walk takes the party to, so its stand move (and any point move) moves that spot
  instead. If every applicable fix is dropped, no copy is written and the command exits 27.
- `--fail-on fail` (the default) exits 27 on a failed step; `--fail-on warn` also on a warning. The live pass that
  stopped part-way exits 28; a refused or failed live phase exits 18; a mesh that cannot answer exits 1.

The checks are the plan-check lints plus the scout's own rules: `reach` (a hop the server refuses), `hop_len` (a
step the walk never takes, from the plan row and from where a fight leaves the lead), `arrival` (a path that ends
short), `climb_anchor` (too much climb at a gather point), and `joiners` (bodies a pull wakes that it does not own).

On a Forever server the live pass also asks the server's own sight query (`los`, see
[movement](../daemon/movement.md#los)) from each pull row's stand to every unit of its target pack that the live
read saw. The server's answer is recorded beside the navmesh ray under the same unit: the pull row's `live_los`
check carries `server_answered`, `server_in_sight` and `disagree` next to the ray's `answered` and `in_sight`, and
its reason gives the server's verdict and how many units the two disagree about. One report note adds the pass's
totals (`live sight: the server and the navmesh ray disagree on N of M sight answers`). The server decides: one unit
in its sight settles the check even where the ray says otherwise, and its "none in sight" counts only when it answered
for every unit of the pack — a partial answer that saw nothing leaves the ray's verdict standing, with the reason
saying how many the server answered.

The queries are paced at 250 ms, which keeps them inside the server's five-at-once bucket and its 200 ms refill, and
the whole query pass has a one-minute bound. A `rate` refusal is waited out and the same query asked once more. A unit
the server no longer has (`unknown-unit`, `not-in-world`, `different-maps`: it despawned, died or changed map between
the read and the query) is skipped alone, with one note naming how many pack units stayed unanswered; the rest of the
pack is still asked. `no-access` is skipped for that one unit too, with its own note: below GameMaster it is what a
unit that did not resolve answers, and the same code a query without a unit of the caller's own gets, so the note
carries the count without naming a cause. An answer for one unit that is not understood (it is not the module's
record, or not the call's) is recorded for that unit as `answer not understood` in one note with the count, and the
pass goes on with the rest of the pack. A server whose module build has no query, that answers `bad-argument` (the
sides would be read the same way for every unit), or that answers `rate` twice is said once in the notes and the pass
goes on with the ray alone. When the query pass's bound or such a stop leaves stands unasked, one note says how many
were not asked.

On a Forever serve every live unit is first named by its **export spawn**, because a Forever guid is 128 bits (`0x`
and 32 hex digits) whose low part is the instance's counter, not the database spawn id. A live creature is the spawn
of its own entry that stands nearest it, within 10 yd (`scoutSpawnMatchYd`; 3D) plus the spawn's `wander` radius, and
a patrol spawn also matches a unit within 10 yd of that patrol's loop; one live unit is one spawn at most, nearest
pairs first, and a player, a dead unit and an entry 0 never match. The navmesh ray and the sight query both key the
unit by that spawn id, and a unit that matched no spawn is not read. A target pack unit with no live unit near its
spawn stays unanswered, and one note counts them (`live sight: N target pack unit(s) had no live unit of their entry
near their spawn; those stay unanswered`): a pass that asked nothing says so instead of reporting 0 of N in silence.

A hop whose `walk_path` answers `no full route` is not walked, for either status the serve gives it (`partial`, a route
that reaches partway, and `none`, no route at all): the step's `live_walk` check is a skip naming the server's answer,
its `reached_yd` says how far the session stood from the hop's origin when the answer came, and the pass goes on to the
next stand instead of stopping. One note (`live walks: N stand(s) without a full route`) counts them. Any other walk
error still stops the pass part-way with its own row.

# forever path-parity

Replays a plan's hops on a running ForeverCore server and compares the server's own `.mmap path` answer with the
offline replay of the same query, one hop at a time. It automates the live row of issue #313: the server's smooth
path and the offline `ForeverServerPath` answer are compared per hop, and the record says for each hop whether the
type bits, the point count and the actual end match.

```bash
forever-agent forever path-parity --slot DIR --navmesh DIR --out FILE \
    (--plan FILE | --hop 'X,Y,Z>X,Y,Z' [--map N]...) [--parent MAP=PARENT[,..]] [--bot NAME] \
    [--slope-coefficient F] [--arrive YD] [--move-timeout DURATION] [--max-minutes N]
```

- `--slot` is the slot dir of a running `forever serve` session. The session's character must be on the plan's map
  (in its instance) and must hold the GM permission: the first line, `.gm on`, goes through the daemon's GM guard,
  so a non-GM account is refused there and nothing else is sent. Exactly one bound bot party must exist; the
  command reads the module's commander cards and refuses when none or several leads are bound, because the module's
  `cmd move` acts on its own binding and a move could otherwise go to another party.
- `--plan` samples the plan's walk hops in the run's order (`planexport.ForeverWalkPoints`): each leg's via points
  and `to`, the pull groups' approach points or their computed stand, the steps' stand points and the boss. A hop
  the run does not path is recorded as skipped, never queried: a `direct` waypoint, a `check_skip` hop, a `gm_cross`
  hop, and a hop inside the walker's 2 yd arrival radius (`PlayArriveYd`; the TortoiseBots run leader's 3 yd rule is
  not the Forever walker's). A `direct`, `check_skip` or `gm_cross` hop is still placed live, so the hops after it
  are sampled from the far side: a straight `direct` move, the module's walked move, or `.bot summon` respectively.
- `--hop` samples explicit hops instead, on `--map`; `--plan` and `--hop` are exclusive.
- `--parent` gives the v16 tile set's parent-map rule (`MAP=PARENT`, repeatable), the same rule the server loads an
  instance's parent tiles with.
- `--bot` names the party bot that stands at each hop's start; without it the bound card's lead is used. It must be
  a member of the bound party.
- `--slope-coefficient` is the server's `Pathfinding.SlopeCoefficient` used by the offline replay (default `0`).
- `--arrive` is how near the bot must stand to a hop's start (default `2` yd XY, the walker's arrival radius).
- `--move-timeout` bounds one bot move (default `1m`); `--max-minutes` bounds the whole pass.

One hop runs in this order: the GM stands at the hop's start (`.go xyz`), the module's own party order moves the bot
there (`.tb cmd move`), the bot is selected and the selection is confirmed from the server's own target field, the GM
stands at the hop's end, `.mmap path` is sent, and its answer is parsed. A bot the module refuses to move (an
unreachable start, a module without the `cmd move` package) leaves the hop not run with the module's own answer, and
the pass goes on to the next hop; a crossing that cannot be placed stops the pass, and the hops behind it are recorded
not run with the crossing named. The answer prints the endpoints the server queried with (`StartPosition`,
`EndPosition`), so the offline query is asked exactly those two points, not a re-read of them; the record also
carries how far the live endpoints drifted from the plan's points.

The answer's `Length` is the smoothed point count (the core prints `pointPath.size()`), and `Type` is the core's
decimal `PATHFIND_*` bit set. A hop passes when all three hold: the type bits are equal, the point count is within 2,
and the server's actual end is within 1 yd of the offline one in XY and 3 yd in Z (the offline replay has no terrain
height normalization, so its Z is the mesh Z). Before the comparison, each live endpoint must stand within 3 yd of
the plan's point in XY and Z: a sample on another floor at the same XY, or one that fell off its point, is recorded
not run with the drift named, never compared. A hop the answer cannot give (a map without a loaded navmesh, a
selection that fell back to the GM character, another building than the smooth path, an offline replay error) is
recorded as not run with the reason.

`--out` gets one JSON record: `map`, the plan's name, the slope coefficient, the source budgets (`bot`: the
offline replay's bot-player 512/512 budgets, which a module bot player uses on the server; a real player or a
creature would answer with 74, so `--bot` must name a bot), one row per hop
(`server` and `offline` type, type names, point count and actual end; `delta` with `type_equal`, `points`,
`end_xy_yd` and `end_z_yd`; the plan's points and the endpoint drift in XY and Z; `verdict` and `reasons`), and a `summary`
with the counts, the thresholds and `pass` — true when at least one hop was queried, none failed and none was left
unrun. The command exits `0` when the summary passes, `1` when it does not, `2` on a usage error and `5` when the
session or its account cannot be used.

# plan-diff

Compares two exports of one plan — two migrations, two plan files, or one of each — and prints what changed, with
an optional picture of the two routes.

```bash
forever-agent plan-diff <old> <new> [--plan NAME] [--json] [--out DIR] [--svg FILE] \
    [--minimaps DIR] [--picture worldmap|minimap|navmesh|none] [--fail-on-change]
```

Both inputs must be on the same map. `--plan` picks the plan when a migration holds several. `--out DIR` writes
`diff-<plan>.txt`, `diff-<plan>.json` and `diff-<plan>.svg` (refused when a file exists); `--svg FILE` also writes
the SVG elsewhere. `--minimaps` defaults to `~/forever-agent-minimaps`, holding `<map>.json`/`<map>.png` (worldmap),
`<map>.minimap.*` and `<map>.navmesh.*`; `--picture` chooses the one under the route (default `worldmap`).
`--fail-on-change` exits 25 when anything other than a comment changed.
