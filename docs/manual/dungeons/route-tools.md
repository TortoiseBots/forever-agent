---
type: Guide
title: Route tools
description: Score a plan's route against the navmesh, walk it on a live server, edit and promote routes, rebuild a leg's waypoints, record patrol loops and record a GM's walk as world data.
tags: [dungeons, routes, navmesh, tools]
status: stable
generated: { by: forever-agent docs, at: 2026-12-02T12:35:00Z }
sources:
  - id: route-oracle-cmd
    resource: cmd/forever-agent/route_oracle_cmd.go
  - id: route-walk-cmd
    resource: cmd/forever-agent/forever_route_walk.go
  - id: route-walk-core
    resource: internal/forever/world/route_walk.go
  - id: route-edits-cmd
    resource: cmd/forever-agent/route_edits_cmd.go
  - id: routeedit-store
    resource: internal/routeedit/store.go
  - id: route-regen
    resource: tools/dungeongen/route_regen.go
  - id: route-aggro
    resource: tools/dungeongen/route_aggro_cmd.go
  - id: patrol-record
    resource: cmd/forever-agent/patrol_record_cmd.go
  - id: gm-walk
    resource: cmd/forever-agent/forever_gmwalk.go
  - id: gm-walk-core
    resource: internal/forever/world/gm_walk.go
  - id: gm-convert
    resource: cmd/forever-agent/forever_gmconvert.go
  - id: gmwalk-convert
    resource: internal/forever/gmwalk/io.go
  - id: karrzimport
    resource: tools/karrzimport/main.go
  - id: karrzimport-routes
    resource: tools/karrzimport/routes.go
  - id: karrzimport-legs
    resource: tools/karrzimport/legs.go
  - id: karrzimport-tactics
    resource: tools/karrzimport/tactics.go
  - id: karrzimport-spawns
    resource: tools/karrzimport/spawns.go
---

# What these tools answer

A plan's waypoints can be wrong in three different ways: the route is longer or clumsier than the mesh needs, the
character cannot actually stand where the plan says, or a pack wakes before the plan pulls it. The tools here
answer those questions in that order: `route-oracle` scores the stored route offline, `route-walk` proves it on a
live server with no fighting, and `patrol-record` supplies the patrol data the other checks use. The edit side
(`route-edits` and `dungeongen route-regen`) writes a corrected route back.

# route-oracle

Compares each plan's stored route with what the navmesh would plan for its objective chain, and writes a table and
a JSON report per plan.

```bash
forever-agent route-oracle --plans DIR --mmaps DIR --out DIR [--mode walk|bosses] \
    [--objectives plan|bosses] [--plan NAME]... [--forever [--parent MAP=PARENT]...]
```

| Flag | Default | Meaning |
|---|---|---|
| `--plans` | `dungeons` | The folder with the plan files. |
| `--mmaps` | required | The mesh folder (the 16-format files with `--forever`). |
| `--out` | required | Folder for `<plan>.txt` and `<plan>.json`. |
| `--mode` | `walk` | `walk`: plan the plan's own stored sequence hop by hop and score the stored hops on the mesh. `bosses`: plan entrance → each leg's objective live, with no hand points. |
| `--objectives` | `plan` | `bosses` mode only: `plan` takes each leg's own objective (its boss, else its `to`); `bosses` takes only the chain entrance → boss 1 → boss 2 … and folds legs without a boss into the next boss. |
| `--plan` | five plans | A plan name; repeatable. The default is `wailing_caverns`, `ragefire_chasm`, `uldaman`, `zulfarrak`, `deadmines`. |
| `--forever` | off | Plan on a ForeverCore 16-format mesh instead of the 1.12 one. |
| `--parent` | none | `MAP=PARENT`, repeatable; an instance map whose missing tile comes from the parent map. Needs `--forever`. |

Every leg is planned twice: plainly, and on a scratch planner with the plan's `avoid` boxes; the report's numbers
are the avoid-aware path, the one a run plans with. File names follow the mode: `<plan>.txt`/`.json` in `walk`,
`<plan>-bosses.*` in `bosses` mode, `<plan>-bosses-only.*` with `--objectives bosses`.

Output per plan is the report table, its one-line summary and the mesh tile files it read, with their sha256 and
size, so two reports can be proven to rest on the same mesh. Exit code `12` when a plan could not be reported; `0`
otherwise. A plan whose route fails is a report, not a failure.

# route-walk

Walks a whole plan in an instance with the agent's real session, checking every planned point against the server's
own confirmed position, and stops before any fighting happens. This is the "mapping walk" the plan statuses talk
about.

```bash
forever-agent forever route-walk --plan FILE [--legs a-b|NAME,...] [--gm] --navmesh DIR \
    [--parent MAP=PARENT[,..]] [--db2 DIR] [--enter tele|none] [--leave tele|none] [--confirm gps|client] \
    [--out DIR] [--json] [--max-deviation YD] [--stuck-after DURATION] [--stuck-step YD] \
    [--fall-drop YD] [--sample DURATION] [--liquid-above YD] [--liquid-below YD] \
    [--settle DURATION] [--timeout DURATION] --rest host:port --rpc host:port --ca FILE --account EMAIL --character NAME
```

| Flag | Default | Meaning |
|---|---|---|
| `--plan` | required | The plan file. `entrance_tele`, `outside_tele`, `avoid` and the legs are used. |
| `--legs` | every leg | 1-based numbers and ranges (`1-3`) or plan leg names, comma separated. |
| `--gm` | off | Turns GM mode on for the walk and off at the end; also lets the entry teleport skip the instance's entrance checks. |
| `--navmesh` | required | The ForeverCore mmaps folder (`MMMM.mmap`, `MMMM_XX_YY.mmtile`). |
| `--parent` | none | `MAP=PARENT` pairs, comma separated. |
| `--db2` | none | The server's `dbc/<locale>` folder: places elevators, the tram, boats and zeppelins on their paths (the rows say `position_source`). |
| `--enter` | `tele` | `tele`: the plan's `entrance_tele` row; `none`: the character is already placed. |
| `--leave` | `tele` | After the last leg: the plan's `outside_tele` row, or `none`. |
| `--confirm` | `gps` | `gps` reads the server's own position with `.gps`; `client` takes the last movement packet and shows a server correction as a deviation (no stall test). |
| `--max-deviation` | 2 yd | Distance above which a leg is DEVIATED. |
| `--stuck-after` / `--stuck-step` | 6 s / 0.5 yd | Stillness that makes a leg STUCK. |
| `--fall-drop` | 2 yd | How far the confirmed Z may end below the planned point before the leg is FELL. |
| `--sample` | 3 s | Longest uninterrupted walk before the position is confirmed again. |
| `--liquid-above` / `--liquid-below` | 2 / 0.5 yd | Band round a planned point in which a magma or slime floor fails the leg. |
| `--settle` | 4 s | Time to settle in the world before the first command. |
| `--timeout` | 30 m | The whole run's budget. |
| `--out` | none | Writes `route-walk.json` there. |

Leg verdicts, worst first: `FAIL`, `INCOMPLETE` (the deadline or a cancel ended the leg), `UNCONFIRMED` (the
server did not confirm the position), `STUCK`, `FELL`, `LIQUID`, `NOPATH`, `DEVIATED`, `PASS`. A leg is `PASS` when
every planned point was confirmed within the deviation threshold, no walk crossed a fall, damaging liquid or a
stall, and nothing went wrong. The run's verdict is the worst leg's, so `PASS` means every leg passed. The walk
ends at the first `UNCONFIRMED` leg: without a confirmed position there is no honest origin for the next leg.

What you see is one line per leg and a final line:

```text
route-walk: leg 0 entrance           PASS        110.2 of  110.2 yd, 8 point(s), max deviation 0.41 yd, max snap 0.00 yd
route-walk: 1 leg(s), verdict PASS, 110.2 yd planned, 110.4 yd confirmed, 2m1s
```

Exit codes: `0` PASS; `12` the walk ran but a leg did not pass; `5` the world rejected the session or the character;
the login errors of every Forever command (3, 4, 6) and `2` for a plan or a flag this build refuses before login.

# route-edits

The dashboard's route editor keeps every edit as a numbered version (`v0007`) with its plan check, its operations
and its warning that the check ran against one server's mesh. `route-edits` lists those versions, exports a checked
one into a plan folder, and promotes one into the repository for a PR.

```bash
forever-agent route-edits list [--edit-dir DIR] [--json] [<plan>]
forever-agent route-edits export [--edit-dir DIR] [--config-dir DIR] --to DIR <plan> [vN|latest]
forever-agent route-edits promote [--edit-dir DIR] [--message-file FILE] --worktree PATH <plan> vN
```

- `--edit-dir` defaults to `~/forever-agent-route-edits`; the versions are `vNNNN.json` with `vNNNN.meta.json`
  beside them, numbers from `v0001` to `v9999`.
- A version's status is `checked` (the plan check found no issue at all — the only kind a run may use),
  `unchecked` (the edit made no new issue but the plan has issues of its own), `refused` (the check failed or could
  not run; a record only) or `accepted` (a run walked it and passed).
- `list` prints one line per version: plan, version, status, time, who, operations, the check's numbers and the
  base's sha256.
- `export` copies the newest checked version (or the one named, `vN`, `N` or `latest`) into a fresh folder as
  `<plan>.json`, for a stopped slot's plan folder, and prints a `route_edit=<tag>` line to pass as the run's
  `trace_meta`. It refuses a folder a running agent reads, and warns when the target slot's `mmaps_dir` is not the
  mesh the version was checked on.
- `promote` writes the version over `dungeons/<plan>.json` of the given worktree and prints the commit message
  (`--message-file` also writes it to a file).

# dungeongen route-regen

Rewrites one leg's route from the navmesh: it keeps the leg's anchors (its `to`, its `gm_cross` vias, every pull
group's stand or last approach point, the boss and its approach), moves an anchor that fails the placement rules to
the cheapest passing point within 25 yd, orders the pulls by path length (flagging one-way pairs), plans each
anchor pair round the packs not pulled yet, the patrol lanes and water, string-pulls the path with clearance, pushes
each kept corner 3 yd inward, re-checks the points and spaces them 8-45 yd apart, and writes them as authored
approach or via points. The pull set does not change: only the order and the route do.

```bash
go run ./tools/dungeongen route-regen --mmaps DIR --leg N [--leg N...] [--dry-run] [--dir dungeons] \
    [--spawns DIR] [--out FILE] [--force] [--forever [--parent MAP=PARENT...]] <plan>
```

`--dry-run` prints the diff and writes nothing. Exit `0` when done (even with a note for the lead), `2` when the
command cannot run.

# dungeongen route-aggro

Lists the route segments of a plan that walk within aggro of a pack a later row pulls — the mistake that makes a
run pull two packs at once.

```bash
go run ./tools/dungeongen route-aggro [--dir dungeons] [--spawns DIR] [--forever] [--ignore-factions 35] <plan>
```

Exit `0` no segment enters a later pack's aggro, `1` findings, `2` the command cannot run. `--ignore-factions` is a
comma-separated list of factions that are not hostile (35, friendly to all, by default).

# dungeongen: drafts, snaps and the table

The same tool generates the draft plans and keeps the generated tables honest:

```bash
go run ./tools/dungeongen -spec tools/dungeongen/plans.json -out-dir dungeons -table docs/PLANS.md
go run ./tools/dungeongen -spec tools/dungeongen/plans.json -snap-update ~/tb-ci
go run ./tools/dungeongen -spec tools/dungeongen/plans.json -forever -snap-update FOREVER_MMAPS
go run ./tools/dungeongen route-regen --forever --mmaps FOREVER_MMAPS --spawns EXPORT --leg N <plan>
```

- The first rebuilds every draft and `docs/PLANS.md`; a test fails when the file is out of date.
- The second snaps spawn positions that have no floor within 5 yd sideways and 3 yd up or down to the nearest
  walkable floor and writes `tools/dungeongen/snaps.json`; a point with no such floor keeps its spawn position and
  carries `needs_walk`. With `--forever` it writes `snaps-forever.json` from the ForeverCore mesh and leaves
  `snaps.json` alone.
- A ForeverCore world export is read with `--forever` from the folder `tools/dungeongen/export-forever.sh` writes.

# patrol-record

Records patrol loops of creatures around an already logged-in instance slot and writes them in the `tb-patrols`
format, which `trash-check --patrols`, `plan-scout` and the raid walks read.

```bash
forever-agent patrol-record <slot-dir> --map M --area x,y,r [--z Z] --minutes N [--sample-ms 1000] \
    [--out FILE] [--spawns DIR] [--mmaps DIR] [--entries e1,e2] [--forever]
```

The area radius is 10-200 yd, the recording 1-60 minutes, the sample 500-5000 ms. The command is a bystander: it
leases nothing, logs in nothing and sends only its allow-list of GM lines (`.gm on`, `.gm visible off`, one
`.go xyz` into the area, `.gm visible on` at the end); it never attacks, casts, targets or moves the character. Exit
`22` means the recording stopped for safety (combat, death, lost world) — the file is still written.

# forever gm-walk and forever gm-convert

Records a game master walking a route in game, then turns that recording into the world data the server module reads.
`gm-walk` logs in as a real client, follows the GM named by `--follow`, samples the GM's own position, and treats the
GM's whisper (or a nearby say) as the marks that make points, danger zones and road splits; the agent only follows and
prints, it never moves the GM. `gm-convert` takes no login at all: it validates a recording and rewrites it.

```bash
forever-agent forever gm-walk --follow NAME [--marks-from gm|any] [--sample 2s] [--tolerance 1.0] \
    [--follow-yd 6] [--out FILE] [--module-out FILE] [--force] [--dry FILE] [--settle 4s] \
    [--timeout 60m] --rest host:port --rpc host:port --ca FILE --account EMAIL --character NAME

forever-agent forever gm-convert --in FILE --out FILE [--module-out FILE] [--force]
```

| Flag | Default | Meaning |
|---|---|---|
| `--follow` | required (or `--dry`) | The GM character to follow; its whisper or nearby say carries the marks. |
| `--marks-from` | `gm` | Whose lines may mark: `gm` (only `--follow`) or `any` (any sender's whisper or nearby say). |
| `--sample` | `2s` | Position sample interval, at most `1m`. |
| `--tolerance` | `1.0` | Road-thinning tolerance in yards, 0-100. |
| `--follow-yd` | `6` | How close the agent stays to the GM, above 0 up to 100 yards. |
| `--out` | `gm-walk-<map>-<utc-timestamp>.json` | The world-data file; never overwritten unless `--force`. File names never carry a character name. |
| `--module-out` | none | The module-shape file beside it: `handcrafted_road` rows plus zone and point proposals; never overwritten unless `--force`. |
| `--dry` | none | Replay a hand-made recording instead of the network (test data, never a capture). |
| `--settle` | `4s` | How long to settle in the world before the follow starts, 0-2m. |
| `--timeout` | `60m` | The whole run's budget (login, follow, logout), 1m-6h. |

`gm-convert --in` reads a recording and writes two files: `--out` is the same shape, validated and normalised, and
`--module-out` is the converter's `handcrafted_road` rows with the zone and point proposals (a one-point road has no
hop to render and is reported as dropped). Both are refused when the file exists, unless `--force`.

Exit codes: `0` done; `2` a usage or recording error (`--in`/`--out` missing, an unreadable file, a flag out of its
range); `5` a file could not be written (or, for `gm-walk`, the world server refused the session).

# karrzimport

Converts the dungeon data of a compatible bot module into one of our plans, through one tool. Two kinds of source
data are read from outside this repository (GPL-2.0, used with the author's permission; the files are never
committed): the route rows of a `playerbot_dungeon_routes` migration, and a `DungeonTacticsData_<dungeon>.cpp` table
of per-mob flags and summons. The tool writes the plan's leg walk points where our own route does not walk, and the
plan's `cc_priority`, `kill_first`, `fleers` and per-boss `tactics.kill_first` lists.

```bash
go run ./tools/karrzimport --plan dungeons/NAME.json --routes FILE [--routes FILE ...] [--map N] [--seq A-B] \
    [--tactics FILE] [--spawns DIR|FILE] [--mmaps DIR [--parent MAP=PARENT]...] \
    [--out FILE] [--report FILE] [--dry-run] [--source-commit SHA]
```

| Flag | Default | Meaning |
|---|---|---|
| `--plan` | required | The plan JSON to update. |
| `--routes` | required | A route SQL file; repeat it in migration order. Rows of the plan's map and difficulty 0 are collected across the files: a `DELETE` for the map clears what came before, an `UPDATE ... WHERE map_id AND seq` patches one row's position (a `SET` on a key such as `seq`, `map_id` or `difficulty` is refused: the reader cannot replay a renumbering), and `INSERT` adds rows, with or without `INTO` (an `ON DUPLICATE KEY UPDATE` clause is refused: an upsert is not replayed). A dump's `LOCK`/`UNLOCK TABLES` wrapper is skipped; a statement whose target is another table (a backup, a log) is not read, and any other statement on the route table (`REPLACE`, `TRUNCATE`, ...) is refused, never skipped. |
| `--map` | the plan's | The map id whose rows are read. It must be the plan's own map: the spawn audit and the walk are the plan's map, so another value is refused. |
| `--seq` | the chain nearest the entrance | The row `seq` range to use, inclusive (`A-B`). Without it the rows split at jumps over 60 yd and the component nearest the plan's `entrance` is taken. |
| `--tactics` | none | The `DungeonTacticsData_<dungeon>.cpp` file whose `kMobs_*` rows are read. |
| `--spawns` | none | The map's ForeverCore world export folder (as `tools/dungeongen/export-forever.sh` writes it) or a TSV spawn list. Without it the spawn audit is skipped. |
| `--mmaps` | none | The ForeverCore v16 tiles. Without it no walk is judged or written; the lists and the spawn audit still run. |
| `--parent` | none | `MAP=PARENT`, repeatable, for the tiles' parent-map rule. |
| `--out` | the plan's path | Where the converted plan is written. |
| `--report` | none | A markdown report path; the same data is written as JSON beside it. |
| `--dry-run` | off | Write the report but not the plan. |
| `--source-commit` | the data's commit | The source commit named in the plan's provenance note. |

The walk check walks every crumb hop with the client's own route (`plan-check --forever`'s walk): a hop that does not
complete splits the crumb component, and a crumb more than 2 yd above its floor is dropped. For each leg, its start
is the previous leg's boss position (else its `to`; leg 0 is the entrance) and its end is its `to`. A candidate is
the nearest crumb within 60 yd of the start and the nearest within 80 yd of the end in one component, in chain order
(a source chain may run a leg backwards); a candidate whose walked path is more than 3 x the straight line + 80 yd is
refused. Our leg is walked first and kept untouched when it walks. Only when it fails and the candidate walks
completely do the crumbs replace the leg's plain `via`; a `direct`, `exact` or `check_skip` waypoint of ours and its
special hop are kept, and so is the ordinary waypoint a direct step launches from (moving it would move the step's
straight line). A point the spawn audit folded in from a removed leg (see below) is kept through a replacement too. "Completely" includes the connectors: the walk from the leg's start into its first crumb and
from its last crumb to the leg's `to`, and the final via with the special hops in place. Otherwise our leg stays and
is flagged. The hop into an `exact` waypoint is walked, since the lead bot must stand on it before the direct step is
sent, even when the point also carries `check_skip`, and the route must reach it within the driver's 1.5 yd; a
`direct`, `gm_cross` or plain `check_skip` point's own hop is not. A leg whose own walk the tiles cannot answer (a
missing or broken map, not a failed hop) is not called ours: it is noted `walk: unchecked` and listed in the report,
and a chain whose floor or hop lookup fails stops the run with an error before anything is written.

The spawn audit removes what the map does not have: a pull-group entry with no spawn of its own on the map (and not a
boss summon) leaves the group, and a boss with no spawn loses his boss (a boss with `no_spawn` is kept). A leg that
would be left with nothing keeps its last pull group or boss instead, since the plan format needs one. A leg that loses
everything but its `to` moves that `to` into the next leg's start and goes, when the next leg is neither optional nor
skipped by export and the leg carries no other behavior (a rest gate, a loot switch, `needs_walk`, the Forever check);
a run of such legs folds together, in order, into the first leg that keeps content, and otherwise the content stays. A
last leg keeps its content. A pull group's `alt_entries["forever"]`
is read as plan-export and the driver read it: the entry that mapping names is the one looked up in the map's spawns,
so a Turtle entry already mapped to a spawned Forever entry is kept rather than dropped as Turtle-only, and a dropped
entry's mapping goes with it. A pull group or boss that carries a hold is a scripted event: its units are the event's
own and need not stand on the map, so the tool keeps it exactly as written instead of pruning or emptying it. A row
whose entry has spawns but none within the module's 15 yd plan match is never moved: it is listed in the report for a
hand re-anchor. A `boss.first` add carries no point of its own (its row stands at the boss's point) and the reader
searches wider there, so a first add is listed only past the boss's radius plus 5 yd (35), not the plan match's 15.

The tactics merge writes `cc_priority`, `kill_first` and `fleers` only (and each boss's `tactics.kill_first`); it
never writes `cc_always`. It appends, after the plan's own entries and without duplicates, `cc_priority` from the
non-boss entries flagged as crowd-control priority, `kill_first` from the non-boss entries with priority 4 or more
(highest first), `fleers` from the entries that flee, and each boss's `tactics.kill_first` from his summons, minus the
summons that never join his fight (that list is reused from TortoiseBots' converter, with credit). The plan format
refuses an entry in both `kill_first` and `cc_priority` unless `cc_always` names it too, so an entry the source flags
both ways goes into `kill_first` and not into `cc_priority`. Where the source's crowd-control entry is already the
plan's own `kill_first` (or its kill entry is already the plan's own `cc_priority`), the plan's list wins: nothing is
added and the report lists the entry with `conflict: kept ours`; the rule does not look at `cc_always`, so a second
run on the same output adds nothing. A summon the boss's own `tactics.never_target` names is not added to his
`kill_first` (the loader refuses the overlap) and is listed as a conflict. A plan note's census that says an entry
does not flee (the entries before "does not flee"/"do not flee") keeps that entry out of `fleers`, listed as a
conflict: the census is the plan's own count and wins over the source's flag. An entry with no spawn on the map is
skipped, except a summon. Interrupts, dispels and move-out rules are not written: those are the bot module's boss-tactic rows.

The tool never changes a pull group's or a boss's position, an approach point, a step, a hold, a gossip, a door, a
patrol or an event. It writes one plan-level note naming the source files and the commit (replaced, never
duplicated, on a re-run), and it names only what the run derived: route points when this run wrote a crumb, the tactics
lists with `--tactics`, and a route the plan already carries keeps its earlier import's files and commit (a retained
set is never relabelled to this run's input). A route that was judged with every leg kept says so instead; a run
without `--mmaps` never claims route points, and a run that derived neither writes no note at all. The plan is written through a temporary file in its own directory and renamed into place, so a failed or
interrupted write leaves the previous plan as it was (it is rewritten in place by default). It writes exactly one
`walk:` note per leg (`walk: ours`, `walk: Karrz <file> seq A-B`,
`walk: ours (Karrz crumbs do not walk)`, or `walk: unchecked`). A second run on its own output changes nothing; the
report lists each leg's walk source, the crumbs used and dropped, the hop results, the units dropped, the rows for a
hand re-anchor, the tactics entries added, the entries skipped and why, and the plan-export, plan-check and
plan-scout commands to run next.
