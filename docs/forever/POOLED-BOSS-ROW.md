# A pooled boss row (Wailing Caverns' Lady Anacondra)

Status: **module change in review** (TortoiseBotsForever PR #732, the module side of #725); the plan side adds the row
here. Forever-agent's plan keeps Lady Anacondra (3671) as a member of the pack at each of her four spawn spots; the boss
row on `cobrahn_a` records her kill once the module's search reads every spawn of her entry.

## What the plan has today

`dungeons/wailing_caverns.json` lists her as the last entry of four pull groups (one per pool spot: pull group 10 of
`anacondra_a`, groups 4 and 9 of `anacondra_b`, group 2 of `cobrahn_a`, one-based). The pack whose spot is up pulls and
kills her, `kill_first` focuses her, and her smart_script sets instance encounter 0 to DONE. The run's boss list never
names her, because only a passed `boss` step records a kill (`forever/src/host/run/TbRun.cpp`, `Observe` ->
`NoteBossKilled`).

## Why a boss row at one of her four spots does not work today

A boss row stands at one point. The module's facts for it come from two places:

* the grid search around the row's point (`TbRunFactsPure.h`, `ReadStepCreatures`: a corpse within `radius + kSeeYd` of
  the point, or within `kSeeYd` of the lead bot, is `bossDeadNearSpot`/`bossDeadNearLead`);
* after the away-wait, one instance-wide search (`TbRunFacts.cpp`, `CoreStepWorld::BossSpawns` +
  `TbRunFactsPure.h ReadBossSearch`). The list it searches is `SpawnsOfStep`'s: the unit checks whose `leg` and `seq`
  are **the current step's own** (`SpawnsOfStep`: `u.leg != step.leg || u.seq != step.seq`). The step's own spawn is
  its `role=boss` unit row; every other row it sees belongs to the same step.

`ReadBossSearch` treats a dead spawn differently by kind:

| spawn state | own spawn | non-own spawn |
|---|---|---|
| loaded, dead (corpse still there) | `bossSearchOwnDead` | `bossSearchDead` (a corpse *is* accepted) |
| not loaded, `respawnPending` (dead, body gone) | `bossSearchOwnDead` | **ignored** |
| not loaded, no respawn time (a never-spawned pool member) | ignored | ignored |
| loaded, alive | `bossSearchAlive` | `bossSearchAlive` |

Her pool (`pool_template` 10004, `max_limit` 1) spawns exactly one of the four rows per instance. On the three resets the
pool puts her at another spot, the row's own spawn is a never-spawned pool member, and the spot where her pack killed
her is either a fresh corpse (seconds after the fight: accepted) or a dead-and-gone spawn (minutes later: ignored, and
it is not the step's own spawn either — her other spots are unit rows of other pull steps, which this step's search never
sees). The run then reaches `DungeonRunPolicy.h`, boss step, "not found" and **pauses** - even with `skip_unreachable`,
which only covers "alive elsewhere" and "out of reach", not "no evidence". A 60 s (or `wait_s`) pause per row on three
resets of four is exactly what #307 removed the row for.

The same loose candidate list is why `plan-export --forever` refuses a boss with `no_spawn` and `first` adds on one step:
the step's candidates are its unit rows' spawns, and a dead static add matches "any corpse" whether it is the boss or not.
The refusal lifts when the boss search takes the boss entry's own spawn rows as its candidates (edit 1 below) and matches
a non-own corpse by that entry through its spawn data, so a first add's spawn is never a candidate.

## The change the module needs (two edits in the boss search; no plan data)

### 1. The search reads every spawn of the entry on the map, not the step's rows

`CoreStepWorld::BossSpawns` (`forever/src/host/run/TbRunFacts.cpp`) takes its list from `SpawnsOfStep(step).all`. Change
the source of the list to every creature spawn row of the step's boss entry on the run's map and difficulty:

* the rows are the ones the plan match's spawn index already builds (`TbPlanUnits.cpp`, `BuildSpawnIndex`: one pass over
  `sObjectMgr->GetAllCreatureData()`, filtered to `map->GetId()` and the difficulty `CheckPlanOnMap` reads for). Add
  every step row's `entry` to the index's wanted set next to the unit rows' entries: then a boss step is covered even
  when no unit row names its boss;
* `BossSpawns` looks `step.entry` up in that index for the run's map and difficulty and calls
  `ObserveSpawn(spawnId, spawnId == own)` for each row. It still returns false for an empty list, so a boss with no spawn
  row at all keeps the policy's `bossSearchNoSpawn` note;
* `own` stays what it is: the spawn of the step's `role=boss` unit row (`SpawnsOfStep`), i.e. the row nearest the step's
  point. Every other row is a non-own spawn of the same entry — the pool's other spots.

The interface already promises this (`StepWorld::BossSpawns`, `TbRunFactsPure.h`: "The matched spawns of the boss entry
on the map"); only the implementation is narrower. A spawn row on another map or another difficulty is not in the list.

### 2. A dead-and-gone spawn proves the kill, own or not

`ReadBossSearch` (`TbRunFactsPure.h`) ignores a spawn that is not loaded and has a future respawn time unless it is
`isOwn`. Now that the three other pool spots arrive as non-own spawns, count them:

```cpp
if (!s.loaded && !s.respawnPending)
{
    if (!s.gridLoaded)
        f.bossSearchUnloaded = true;
    continue;
}
if (!s.loaded)
{
    // Dead and gone: the body has despawned. The step's own spawn still supplies the place; any other spawn
    // of the entry proves the kill alone (the corpse fields stay 0).
    if (s.isOwn)
        f.bossSearchOwnDead = true;
    else
        f.bossSearchDead = true;
    continue;
}
```

The rest of the function stands: a loaded corpse is `bossSearchOwnDead` (own, and then the nearest corpse) or
`bossSearchDead` (the nearest non-own corpse), a loaded living spawn is `bossSearchAlive`, and a never-spawned pool
member (no respawn time) stays ignored.

`DungeonRunPolicy.h`'s boss branch already reads `bossSearchDead` after `bossSearchAlive` and ends the step "boss down".
With this branch the corpse guid and point are 0: the boss-down note must say the body is gone instead of printing
`0 0 0` as its place, and the branch must not store a corpse mark (the loot step uses a mark's guid). The same is true of
today's own-spawn dead-and-gone case.

With those two edits a plan row `boss 3671` at **any one** of her four spots records the kill: the pack at the up-spot
kills her during the route, and the row's away-wait (set `wait_s` low, e.g. 5 s, since she is already dead) is followed
by the instance search that finds the dead-and-gone spawn at whichever spot she died, or the fresh corpse if it is near
the row. If her pack was skipped and she is alive elsewhere, the same search reports `bossSearchAlive` and the row pauses
as it should ("boss 3671 is alive at ... , bring the party to him").

### 3. The test the module must carry

`forever/tools/test_run_facts.cpp`'s boss-search loop (`// boss search: alive, dead, own dead, not loaded grid`) gains
the pool cases:

* a `BossSpawns` stub that returns **four** spawns of the step's entry, one `isOwn`, each not loaded, its grid not loaded
  and `respawnPending` true (the corpse already despawned): `f.bossSearchDead` (and `bossSearchOwnDead` with the own
  spawn among them);
* a run-policy test, not only the facts: exactly **one** non-own spawn dead and gone (`respawnPending`), the own spawn a
  never-spawned pool member (not loaded, no respawn time) and the other two the same. `DungeonRunPolicy.h` handles
  `bossSearchOwnDead` before `bossSearchDead`, so a facts-only case with every spawn dead can pass while the policy
  still ignores the non-own one: assert the step advances (the run records the boss as killed), with no corpse mark
  stored (`bossSearchCorpseGuid` 0) and a note that says the body is gone;
* the same four with no respawn time (never-spawned pool members): neither `bossSearchDead` nor `bossSearchAlive`, and
  `bossSearchUnloaded` only for a row whose grid is not loaded;
* the same four with the pool's up spawn loaded and alive: `bossSearchAlive` at its point;
* the world's `BossSpawns` receives the four rows for a step whose own unit row matches one of them (the map-wide list,
  not the step's rows only).

## The plan-side alternative (more plan data, no new engine rule)

The plan could carry all four spawns on its boss row as four extra `ai_dungeon_step_unit` rows of `role=pack` at the four
points (the loader knows the roles pack, boss, first and patrol, and a unit row does not make a step wait — it only feeds
the plan check and this search). Then `SpawnsOfStep` already returns all four and only the dead-and-gone rule above is
needed. It costs a new plan field (today the plan has no way to put extra unit rows on its boss step) and the same four
points repeated per boss, for the same result; the map-wide search above needs no plan data and also reports "alive
elsewhere" for the other spots, which is the pause the plan's `skip_unreachable` reasoning already assumes.

## What forever-agent does

* `dungeons/wailing_caverns.json` carries her boss row on `cobrahn_a` (the route's last of her spots): entry 3671 at
  spot 4, `wait_s` 5 (her pack has killed her by then) and `radius` 30. Her four pack rows are unchanged; the boss step
  writes no unit row of its own, because the pack row at that spot is the row of that spawn (the module's plan match
  gives one spawn per row, and the boss search reads the step's entry).
* `TestForeverWailingCavernsPooledBossRow` pins the boss step, the rank row, the four pack rows and the missing
  duplicate row from the exported rows.
* The event side of the issue is done: `dungeons/wailing_caverns-extra.json` exports its gate hold, gossip and escort
  holds (see `docs/manual/dungeons/plan-tools.md`).
