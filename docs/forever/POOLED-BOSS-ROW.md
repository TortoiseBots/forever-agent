# A pooled boss row (Wailing Caverns' Lady Anacondra)

Status: **needed module change; not in the run engine yet**. Forever-agent's plan keeps Lady Anacondra (3671) as a member
of the pack at each of her four spawn spots and exports no boss row for her. This page is the exact engine gap, so the
next module round can close it and the plan can then add the row the issue asks for.

## What the plan has today

`dungeons/wailing_caverns.json` lists her as the last entry of four pull groups (one per pool spot: group 9 of
`anacondra_a`, groups 4 and 9 of `anacondra_b`, group 2 of `cobrahn_a`). The pack whose spot is up pulls and kills her,
`kill_first` focuses her, and her smart_script sets instance encounter 0 to DONE. The run's boss list never names her,
because only a passed `boss` step records a kill (`forever/src/host/run/TbRun.cpp`, `Observe` -> `NoteBossKilled`).

## Why a boss row at one of her four spots does not work today

A boss row stands at one point. The module's facts for it come from two places:

* the grid search around the row's point (`TbRunFactsPure.h`, `ReadStepCreatures`: a corpse within `radius + kSeeYd` of
  the point, or within `kSeeYd` of the lead bot, is `bossDeadNearSpot`/`bossDeadNearLead`);
* after the away-wait, one instance-wide search (`TbRunFacts.cpp`, `CoreStepWorld::BossSpawns` +
  `TbRunFactsPure.h ReadBossSearch`). It observes every spawn of the entry that the plan's unit rows matched
  (`TbRunFacts.cpp`, `SpawnsOfStep`): the step's *own* spawn is its `role=boss` unit row, and every other row is a
  "non-own" spawn.

`ReadBossSearch` treats a dead spawn differently by kind:

| spawn state | own spawn | non-own spawn |
|---|---|---|
| loaded, dead (corpse still there) | `bossSearchOwnDead` | `bossSearchDead` (a corpse *is* accepted) |
| not loaded, `respawnPending` (dead, body gone) | `bossSearchOwnDead` | **ignored** |
| not loaded, no respawn time (a never-spawned pool member) | ignored | ignored |
| loaded, alive | `bossSearchAlive` | `bossSearchAlive` |

Her pool (`pool_template` 10004, `max_limit` 1) spawns exactly one of the four rows per instance. On the three resets the
pool puts her at another spot, the row's own spawn is a never-spawned pool member, and the spot where her pack killed
her is either a fresh corpse (seconds after the fight: accepted) or a dead-and-gone spawn (minutes later: ignored). The
run then reaches `DungeonRunPolicy.h`, boss step, "not found" and **pauses** - even with `skip_unreachable`, which only
covers "alive elsewhere" and "out of reach", not "no evidence". A 60 s (or `wait_s`) pause per row on three resets of
four is exactly what #307 removed the row for.

## The change the module needs (smallest that makes the plan work)

Count a dead-and-gone spawn of the boss's entry as the boss down, own or not, in `ReadBossSearch`:

```cpp
if (!s.loaded)
{
    // Dead and gone: the corpse has despawned. Any of the boss's spawns
    // proves the kill; the step's own spawn still supplies the place.
    if (s.isOwn)
        f.bossSearchOwnDead = true;
    else if (s.respawnPending)
        f.bossSearchDead = true;   // no corpse place: the corpse fields stay 0
    continue;
}
```

With that, a plan row `boss 3671` at **any one** of her four spots records the kill: the pack at the up-spot kills her
during the route, and the row's away-wait (set `wait_s` low, e.g. 5 s, since she is already dead) is followed by the
instance search that finds the dead spawn. On the reset where she is up at that row's spot, the grid search finds the
fresh corpse at once. If her pack was skipped and she is alive elsewhere, the row pauses as it should ("boss 3671 is
alive at ... , bring the party to him").

A richer alternative (a real "one of these" boss row) is a new step flag, e.g. `kPlanFlagBossPool` (262144 is free),
with the four `ai_dungeon_step_unit` rows of `role = 'pool'`: the boss step would then wait on none of them and pause
only when no pool spawn is dead and none alive. That is more plan data for the same result; the one-line search rule
above is enough for Wailing Caverns.

## What forever-agent does meanwhile

* No boss row for 3671 is exported: a row today either spends its wait on an empty spot or pauses "not found" after she
  died in another pack. `TestForeverWailingCavernsPooledBossKeepsNoBossRow` pins that from the exported rows.
* The event side of the issue is done: `dungeons/wailing_caverns-extra.json` now exports its gate hold, gossip and
  escort holds (see `docs/manual/dungeons/plan-tools.md`).
* Once the module change lands, add to `wailing_caverns.json`, in the leg whose last pack can hold her (the route's
  last of her spots, `cobrahn_a`, already ends at spot 4), `"boss": {"entry": 3671, "position": <that spot>,
  "wait_s": 5, "radius": 30}` and a test over the exported rows; no other plan change is needed.
