# Escort holds and same-entry trash (the Naralex waves)

Status: **needed module change; the event plan's wave holds are a draft until it lands**. The four unit holds of
`dungeons/wailing_caverns-extra.json` (flag `kPlanFlagEscortNpc` 65536) name the wave entries only, but the module
counts *any* creature of those entries in the hold's radius — including the static trash of the same entry. A static
that respawned between the base route and the event run can therefore start and end a wave hold before the scripted
wave is summoned.

## What the module does today

* `ReadHoldUnits` (`TbRunFactsPure.h`) walks every creature of the step's `entries` within the row's radius: the living
  ones become `f.units` with their `hostile` flag, the dead are counted in `f.eventDown`.
* `CountEvent` (`DungeonRunPolicy.h`) sets `r.eventStarted` as soon as one of those units is hostile, and
  `HoldStep` ends a units hold with `eventStarted` and `f.units` empty ("every unit of it is dead"). The other end
  ("none of its units is alive: they died before the hold") needs a corpse newer than the first read's baseline.
* So a static Ravager (3636) standing in the first hold's 40 yd radius — the same entry as the two scripted summons —
  starts the hold, and killing it ends the hold. The Disciple is still walking; the wave spawns later and finds the
  party already on its way to the next stop. At the second stop the same is true of a respawned Druid of the Fang or
  Ravager, both of which the hold's group lists to pull them.

The statics are killed on the base route (the plan's `anacondra_a` pull groups 2 and 3, one-based, and `cobrahn_a`
group 2), but a dungeon run takes long enough for trash to respawn before the event segment runs, and the segment can
also be run on its own after a reset of the party state. The plan cannot fix this: the wave and the statics share the
entry, a radius that excludes the statics also excludes the wave fighting at the moving Disciple, and no plan field
names a summon.

## The change the module needs

For a `kPlanFlagEscortNpc` units hold, count only the creatures the script summoned:

* `CreatureObs` gains `summoned`, set in `ObserveCreature` from `Unit::IsSummon()` (`Unit.h:766`; the Disciple's waves
  are `SummonCreature` calls in the Wailing Caverns escort script, so they carry the summon unit mask);
* `ReadHoldUnits` skips a creature that is not `summoned` for such a step, both for `f.units` and for `f.eventDown`
  (the static corpses must not become the event's dead either);
* nothing else changes: the rows' entries, radius, timeout and the NPC-dead rule (`kEscortNpcGoneMs`) stay as they are.

If a future event's wave is not a summon, give its hold a plan field naming the ids to count instead of guessing.

## The test the module must carry

`forever/tools/test_run_facts.cpp`'s hold cases gain one escort-npc hold with two creatures of the same entry in its
radius, one summoned and one not:

* the static (not summoned) alive alone: no `eventUp`, `eventStarted` false;
* the static dying before the wave: neither `eventStarted` nor the "all dead before the hold" end;
* the summoned wave arriving and dying: `eventStarted` true, then the hold ends (`f.units` empty, event NPC alive);
* a run-policy test: the step advances only after the summoned wave is dead.

## What forever-agent does meanwhile

The holds stay in `wailing_caverns-extra.json`: they are the rows the module change needs, and with the statics already
dead they already end on the wave. The plan is a draft and needs `--allow-draft`; its notes and the regression test pin
the base pull rows that take the static spawns on the base route, not that they are still dead hours later.
