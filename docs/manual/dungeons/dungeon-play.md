---
type: Command
title: forever dungeon-play
description: Play one dungeon plan as a real character leading four bots, and read the run's record and its pass or fail verdict.
tags: [dungeons, play, player, command]
status: stable
generated: { by: forever-agent docs, at: 2026-12-05T18:15:00Z }
sources:
  - id: play-cmd
    resource: cmd/forever-agent/forever_play.go
  - id: play-core
    resource: internal/forever/driver/play.go
  - id: play-death
    resource: internal/forever/driver/play_death.go
  - id: play-revive
    resource: internal/forever/driver/play_revive.go
  - id: play-botcmd
    resource: internal/forever/command/botcmd/botcmd.go
  - id: play-regroup
    resource: internal/forever/driver/play_regroup.go
  - id: play-fight
    resource: internal/forever/driver/play_fight.go
  - id: play-tactics
    resource: internal/forever/driver/play_tactics.go
  - id: play-record
    resource: internal/forever/driver/record.go
  - id: play-brain
    resource: internal/forever/world/play_brain.go
  - id: cast-port
    resource: internal/forever/world/cast_port.go
  - id: fight
    resource: internal/forever/world/fight.go
  - id: brain-presets
    resource: internal/brain/presets.go
---

> **Not yet proven on a live server.** The run machine, its walker and its fight logic are exercised against the scripted (fake) world; no live dungeon run of `forever dungeon-play` has been made yet, so its verdict covers the client side only. See [what has been proven](../getting-started/what-is-forever-agent.md#what-has-been-proven-and-what-has-not).

# Synopsis

```bash
forever-agent forever dungeon-play --plan FILE --bots TANK,HEALER,DPS,DPS \
    [--rest host:port --rpc host:port --ca FILE --account EMAIL] --character NAME \
    [--max-minutes N] [--max-wipes N] [--last-leg NAME] [--disband] [--brain PRESET|ROTATION] \
    [--out DIR] [--map] [--min-active SEC] [--navmesh DIR] [--db2 DIR] [--dry] \
    [--no-preflight | --preflight-only] \
    [--serve-dir DIR] [--export FILE] [--soap-user NAME --soap-password-file FILE]

forever-agent forever dungeon-play --plan FILE --tanks NAMES --healers NAMES --dps NAMES \
    [--layout FILE] [--rest host:port --rpc host:port --ca FILE --account EMAIL] --character NAME \
    [--max-minutes N] [--max-wipes N] [--last-leg NAME] [--disband] [--brain PRESET|ROTATION] \
    [--out DIR] [--map] [--min-active SEC] [--navmesh DIR] [--db2 DIR] [--dry] \
    [--no-preflight | --preflight-only] \
    [--serve-dir DIR] [--export FILE] [--soap-user NAME --soap-password-file FILE]
```

`dungeon-play` is the player mode: the agent's own character is party leader and fights as one of the group, and
the owner's four bots follow it (tank, healer and two damage dealers, in that order). Every line it sends is a bot
module line or one of the two whisper words; it never travels by GM, and the run's record proves that (a line
starting with `.` that is not a `.bot` line fails the milestone).

With `--tanks`, `--healers` and `--dps` (and optionally `--layout`) the same run leads a **raid** instead of a
five-member party, from a raid plan; see [a player-led raid](#a-player-led-raid).

The run is also judged: a spell judge reads the run's recording and checks that each bot cast what its class and
role should, and the milestone's rule turns the run and the judge's findings into a single PASS or FAIL.

The run holds the login link the way `forever serve` does, and its waits keep the realm socket alive with the serve
loop's own ping schedule (every 30 s): the server sends nothing on that socket after the login burst, so without the
pings a long sit (a patrol hold, a rest, a boss phase) ended a live run at the socket's 60 s read deadline with
`link-lost`.

# What it does

| State | Work |
|---|---|
| `PREPARE` | Reads its own character: alive, on the outer map and within 300 yd of the plan's portal, not already inside the instance. If a group is already formed, this character must lead it and be its only member that is not one of the named bots. |
| `FORM` | Adds the four bots in order and waits for each to come online, then sets the loot method (group loot, uncommon threshold) and reads the tank's max health. A module refusal stops the run by its code. A raid group is converted after its first bot is online and laid out after its last add ([below](#a-player-led-raid)); a raid bot already online in the group — the raid was formed before the run — is not added again. |
| `TRAVEL` | Walks the plan's `outside_route` points in order (when the plan carries them and the portal is not reachable in one route from where it stands), then to the plan's portal — when the plan gives the trigger's `radius`, a character already inside it is not walked, one outside it is — and waits until every bot stands within 30 yd (a straggler gets a follow order at 20 s; the run stops at 60 s). |
| `ENTER` | Takes the entrance trigger, waits for the group on the plan's map, and summons any bot still outside (a summon on cooldown is waited out once). A player-led raid then gathers at the entrance, every living member within `PlayRaidEntryYd` (35 yd) of the leader, before its first walk ([below](#a-player-led-raid)). |
| `LEG_WALK` | Walks each leg in segments of at most 15 yd, staying out of the plan's avoid boxes, holding for a live patrol on the way (20 yd, 120 s, with a stillness test so a static hostile is not waited for forever). Before it leaves the stand a fight ended on, and between every segment, it checks the party ([below](#the-party-gate)). A live unit of a group's patrol counts as that group only when it stands on the patrol's path (10 yd, `PatrolPathYd`; the path is the loop the plan lists, its closing leg included): the same entry 100 yd off the path is another fight's add, not this patrol. A patrol the plan gives no path keeps the entry-only rule. |
| `PULL` / `FIGHT` | Marks the skull, orders the attack, attacks itself 1.5 s after the tank has the skull, re-orders the tank if the skull breaks to a non-tank, and ends the fight when no living unit on a party member remains. |
| `REST` / `LOOT` / `STEPS` | Rests between packs, loots the kills, and runs the plan's steps between the packs and the leg's boss. |
| `DEAD_WAIT` / `WIPE` | A dead character waits for a resurrect offer or a healer's raise; a wipe is recovered within 10 minutes: the release, then the way back the core's answer gives — a ghost's walk to the portal and the corpse run inside, or, for a release the server answers by reviving the character ALIVE (an instance's entrance graveyard), the living walk back (`revived_outside`): the plan's `outside_route` and the portal by the run's own walk, then the entrance trigger, with no ghost walk and no wait for the bots at the portal. A dead character's own release spends the same single recovery budget as a wipe: one ten-minute deadline covers the walk back, the entrance trigger and the map wait, so no outside point is walked on its own five-minute clock after a release. A player-led raid's recovery raises its bots with the module's player command instead of the release and corpse-run whispers ([below](#a-player-led-raid)); a five-bot party keeps the release and corpse-run whispers. |
| `BOSS` | Gathers the party within the pull distance, rests to the bars, marks the boss, kills its `first` entries and then the boss. A boss the plan gives a `patrol` is waited for at his point (`wait_s`, or `period_s + 30 s` when unset), then swept: the path walked point by point forward and back to its first point, with the boss looked for at every point, and pulled where he is met ([below](#a-roaming-boss)). A player-led raid stops here instead (`raid-boss-reached`). |
| `DONE` / `LEAVE` | Checks that every boss up to `--last-leg` is dead, disbands if asked, logs the bots out. |

## The fight's plan rules

A player run follows the plan inside the fight:

- **Kill order.** The skull and the cross come from `kill_first`, best first, then the nearest unit. When the skull
  dies the next skull is the next entry of that order, not the nearest unit. The Moon unit is skipped while another
  unit lives; when it is the only one left it becomes the skull, so the Moon unit dies last.
- **Crowd control by the Moon mark.** A `cc_always` entry gets the Moon in any pack; a `cc_priority` entry, best
  first, only when the pull holds at least **5** live members (`PlayCCBigPack`). The Moon is never the skull, the
  cross, a unit owned by someone, a leg's boss entry, the current boss's `first` entry, a `kill_first` entry that is
  not also `cc_always`, or a `no_cc` entry. Only a party bot whose class is Mage or Rogue crowd-controls in the
  module: with neither in the party no Moon is marked, and one `cc_no_class` event says so for the whole run. A mark
  is a `cc_mark` event (`entry`, `pack_size`, `why`: `always` or `priority`). A pull's retry recomputes the skull and
  cross with the Moon excluded (a sight pick that names it is dropped), so a party that moved or a member that left
  never turns the crowd-control target into the skull or the cross; a Moon that dies or leaves the pull is cleared,
  and its icon is taken off the server (`cc_clear`, `target`).
- **Boss tactics.** The boss's `first` entries are killed first, then its tactics `kill_first` entries, then the boss;
  a `kill_first` add that joins the fight after the pull while the boss still lives takes the skull over, so the order
  holds for a summon too, but only a unit the order ranks strictly above the skull in hand takes it over: several live
  units of one `first` or `kill_first` entry never move the skull, which stays on its unit — and the tank's and the
  damage dealers' orders with it — until that unit dies; a summon that turned on the party stays part of the fight
  when it clears its target, so the fight does not end at the boss's death and leave it standing: it keeps the fight
  open until it dies or the pull's idle window drops it as a leftover; a `never_target` entry is never the skull or
  the cross, and once the boss and every unit of that order are down an engaged `never_target` add no longer keeps the
  fight open (the run does not wait for a target it may not attack). A unit of that entry is never a stranger pull on
  the leg and no new fight is joined on it: an add that outlived the boss is left alone instead of becoming the next
  pull. `interrupt`, `dispel` and `no_dispel` stay the server module's own bots' work unless the run plays with
  `--brain` ([below](#the-leaders-class-brain---brain)), whose encounters run them for the leader.
- **The leader's move out.** In a boss fight, when a live unit casts a `move_out` spell (by id, or by name through the
  Forever spell table) and the leader stands within its `yards`, it stops swinging and walks to `yards + 3 yd`
  (`PlayMoveOutMarginYd`) from the caster along a complete navmesh route, every segment of the route checked against
  the plan's avoid boxes before the swing stops, spending at most **4 s** (`PlayMoveOutWalk`). It then waits for the
  cast to end, at most **4 s** (`PlayMoveOutHold`), and swings again. A direction that cannot be found, a route the
  navmesh cannot complete, a route that crosses an avoid box, a walk a knockback (`ErrAirborne`), a map change or the
  move's clock ended, and a walk that ended inside the rule's circle are all `move_out_skipped` (`why`: `direction`,
  `path`, `avoid`, `walk` or `not-out`) and never stop the run. A skip before the walk leaves the swing alone; a walk
  that failed after the swing stopped is the fight's own move, so the fight reads the world again before it swings or
  orders again, and a unit that died during the walk is not attacked. A done move is a `move_out` event (`entry`,
  `spell`, `yd_before`, `yd_after`), recorded only when the leader really stands outside the rule's circle. One move
  answers one cast. A `ground` rule is not run, and the route notes it once (`move_out ground is not run by player
  runs`).

A plan boss killed as an add in another fight is recorded killed when a fight's view shows it dead, so the run neither
pulls it again nor fails `bosses-alive` on it.

## The walk's goal

A walk to a **route goal** is planned on the navmesh to that goal: a leg's `to`, a via point, a pull group's
`approach` or the stand the run computes, a step's stand, the move-out point, or a walk back. A goal the server's own
polygon lookup cannot place (no walkable polygon within 3 yd round and 50 yd up or down, the boxes
`PathGenerator::GetPolyByLocation` tries) is first moved to the nearest walkable point within **4 yd** round and
**6 yd** up or down, the goal's own floor (within 1 yd) tried before the whole height: a stand a little off the floor
is walked to instead of ending the run. A candidate inside a plan avoid box is refused and the next nearest tried, and so
is one the walker cannot reach (a polygon across a gap or a wall). The trace records the move as a `goal_snapped`
event — `text` `goal snapped <d> yd`, `yd`, `to_x/y/z` (the asked point), `at_x/y/z` (the point walked to) and `leg`.
A goal with no walkable floor inside that box, or none the walker can reach or stand on outside an avoid box, keeps the
old answer, and the run stops `walk`/`walk:<kind>` ([stop reasons](stop-reasons.md)).

A **unit, boss, door, portal or quest object is not a route goal**: its position is asked exactly. A mob or a portal a
little off the mesh therefore stays unreachable (a unit's reachability and the sight/approach stands are never widened
by a snap), and a portal walk keeps the old `walk:none` instead of walking to a stand near the trigger.

## A roaming boss

A boss whose plan block carries a `patrol` walks a beat (Wailing Caverns' Kresh walks the river and back): the run
walks to the boss's point as any other boss, and waits up to `wait_s` (or `period_s + 30 s` when the plan gives no
wait). A boss the wait never shows is swept: the patrol path is walked point by point with the run's normal walk
(a pack in the way is fought first, the party gate and stalls apply as to any walk), forward to its last point and
back to its first, and the boss's unit is looked for at every point and during the short wait after each one. The
sweep is a pull like any other: seen anywhere, the boss is pulled there with its `first` entries and tactics. A sweep
interrupted by a pack resumes at the point it stopped on, not at the start.

Still unseen after the whole sweep, the leg writes `boss_missed` (`leg`, `entry`, `waited_s` — the wait and the
sweep's time — and `swept_points`) and goes on to the next leg: the boss counts not killed, the record's
`bosses` map says so, and `clear` stays false. The run's own end still finds him alive, so the run stops
`bosses-alive` there unless another stop comes first. A boss without a `patrol` is unchanged: a boss the view never
shows stops the run `bosses-alive` at its leg.

## The recovery after a release

A release usually leaves a ghost, and the ghost walks back to the portal (a partial navmesh route is walked to its
end and replanned, and each try must gain on the portal). An alive character's walk back replans the same way. Two
cases end differently:

- **The walk's end is within the portal's reach**: the run sends the entrance trigger anyway, for a ghost or a living
  character, before it gives up. The reach is the plan's `portal.radius` when it gives one (the area trigger's own
  radius), measured from `portal.center` when the plan gives the trigger's centre and the walkable point stands off it,
  else `PlayArriveYd` (2 yd).
- **The server revived the character ALIVE at the entrance graveyard** (an instance's entrance graveyard revives at
  the teleport): the run waits up to 5 s for the server's answer before choosing alive over ghost (the revive lands
  with the map change), then records `revived_outside` (`map`) when the character is outside the instance's map. Before
  it walks it waits at the graveyard for natural regeneration while standing still — the session has no sit, eat or
  drink call: for up to 120 s, to 90 per cent health and, for a mana class, 80 per cent mana. A bar still short at the
  cap does not stop the walk. It walks back alone by design: the released party is inside or down and is not waited
  for. It then walks the plan's `outside_route` points (only when its own route to the portal is not complete) and the
  portal with its normal walk, takes the entrance trigger, and carries on into the wipe/regroup flow. A hostile that
  attacks the party on the way is not walked through: the walk pauses, the party fights it where it stands, and the
  walk resumes from the hop nearest where the fight left the leader. A fight counts against the walk only when it went
  badly — the leader ended it below 50 per cent health or it lasted longer than 45 s (the `revive_fight_counted` event
  carries `hp`, `max_hp` and `took_ms`) — and three counted fights spend the walk's cap, so the next hostile that
  attacks the party stops it (`revive walk: fights spent: <n> counted of <N>`). A quick win above both bars is free,
  and the count re-arms once the walk has covered 60 yd of its route since the last counted fight (the route it is
  actually walking, a detour away from the portal included). A fight that
  leaves the leader below 70 per cent health with nothing on the party is followed by the same rest as the graveyard's
  (standing still, natural regeneration, up to 120 s; the `revive_walk_rest` event names it) before the walk goes on.
  Every unit that joins the walk-back fight and attacks the party is added to it, so once the first one is down the
  leader marks and attacks the next instead of standing idle.
  That fight is the walk's, not the instance's: a bot down inside does not send it into the party's recovery, it never
  marks the instance's pack pulled, and the pull the leader died in is still the pull after the map change. It
  re-reads the character's phase after every point and leg: a leader killed on the way back never sends the
  entrance trigger as a corpse. The run then makes the cycle once more (`revive_retry`: release, graveyard rest, walk;
  `revive_walk_start` records the health and mana the walk starts with), under the recovery's own deadline and without a
  second wipe charge, and stops `revive walk: leader died` only when
  the leader dies on that second walk too. It never makes a ghost walk for an
  alive character and never waits for the bots at the portal (they are inside or down); after the map change it goes
  back to the fight it died in or to the party's recovery, as after any death.

A resurrect offer accepted while the ghost waits inside can teleport the character as well: a raise that lands it
outside the instance takes the same living walk back, because only the instance's own map counts as inside and the
bots are raised from its ground, never from outside. In a wipe the walk back (ghost or living), the entrance trigger
and the wait for the map are bounded by the recovery's own deadline: a walk that spends the budget sends no trigger
and no raise.

A recovery that cannot reach the portal stops `recover:path` and writes `ghost_path_failed` (`from`, `to`, `left_yd`,
`kind`, `alive` — whether the character was alive rather than a ghost — and `route_points`, the route's point count).
`recover:path` is a stop, not a wipe: the run has nowhere to walk back from.

## The leader's class brain (`--brain`)

`--brain` hands the leader's own casts to the client class brain (`internal/brain`) instead of the fight-check's fixed
one-hostile/one-self plan. The value is a preset the brain holds (`frost_mage`, `arms_warrior`, `holy_priest`, ...) or
a rotation file name. A rotation plays the preset that already carries it, else the one preset whose class list it
replaces (a rotation that fits no preset, or more than one, is refused and the preset name must be given instead). A
name that is both a preset and a rotation uses the preset; `rot:` names the rotation file explicitly
(`--brain rot:frost_mage`). The brain reads the server's own spell data, so its rules never read the Turtle spell
table. A **class default preset** (`frost_mage`, `arms_warrior`, `ret_paladin`, `marksman_hunter`, `combat_rogue`,
`shadow_priest`, `enhancement_shaman`, `affliction_warlock`, `feral_cat_druid`) plays the Forever rotation written for
it (`rot:forever_<spec>_<class>`, for example `forever_frost_mage`) in place of the preset's Go class list; a preset that
is not a class default (`fire_mage`, `tank_warrior`) plays as it is, and `rot:` still forces a file by name.

- The run's fight tick keeps the **auto-attack swing**: it asks the brain for one action (a cast, a heal, a buff, an
  interrupt) *before* it closes in, then faces and swings exactly as without the brain. A caster therefore casts at
  the target from where it stands — the mage's Frostbolt opens at range instead of after walking into melee — and a
  melee class's own abilities are held to their reach by the spell's range. Once the run's REST has sat the party
  down, the brain gets one out-of-combat tick too, when the character is alive, out of combat and the rest's budget
  still has time: that is where its pet calls (Call Pet, Revive Pet) and upkeep run, and a cast there keeps the
  rest's remaining deadline. The brain has no thread of its own, and its movement is off: the run's walker owns where
  the leader stands.
- The brain's fight target is the run's **skull**: the driver's target comes before the tank's pick, the player's
  selection or a mob on the player, and an empty target (outside the run's fight) is no fight at all, so the REST tick
  starts nothing. The run's own target is the fight even when the model cannot prove it hostile or in combat (a server
  whose faction data answers nothing for the mob's template, a combat flag no packet has set yet), from the moment the
  run names it, before the walk into the swing. A player, an interactive NPC (an escort, a questgiver, a vendor) or a
  unit the server's own faction data calls friendly or neutral is never forced into that fight, even if the driver's
  target named it. An action that names its own unit keeps it — an interrupt names the
  caster, a heal its ally, and a rotation row written for `melee_mob` names the mob on the leader. A rotation row's
  spell must be in the character's spellbook, at any rank it has learned: a spell the character never trained is
  simply an entry that cannot run.
- The plan's boss tactics become the brain's **encounters**. While the boss (or an add the plan names with it) is in
  view and in combat, the tactics' `kill_first`, `never_target`, `interrupt`, `dispel` and `no_dispel` rows bend the
  brain's rules, so the leader interrupts the cast the plan names and dispels the aura it names with its own class
  spells. Without `--brain`, `interrupt` and `dispel` stay the server module's bots' work, as before.
- A hunter's or warlock's pet is the brain's: **Call Pet**, **Revive Pet** and **Mend Pet** (and the warlock's summon)
  are cast when the brain's pet strategy asks, and the pet's attack, follow and reaction orders go through the
  session's own pet action. A character without the class spells simply has no such rule to run.
- A spell the server refuses the same way **five times in a row** is held for **30 s**: the sixth attempt sends no
  packet, and the hold ends by itself. This is the run's own guard under the brain's shorter per-refusal holds, so one
  bad spell cannot become a packet loop. A refusal the server names `bad targets` for a unit the run still sees alive
  also passes that unit over for 5 s; when the run's own model already has the unit dead (the group killed it inside a
  long cast), only the unit is passed over, and the spell is free for the fight's next live mob at once.
- A running cast's **target is watched**: the core judges a spell's target when the spell resolves, so a unit that
  dies, leaves the model or turns unattackable inside a long cast used to be answered `bad targets` only after the
  whole cast (a live run lost half its two-second Frostbolts to mobs the group killed in that window), and one that
  walked around a standing caster was answered `unit not in front` the same way. The run now ends such a cast at
  once — it cancels it on the core and drains the answer, and the brain passes that unit over as `target gone`, not
  the spell — and turns the character back to a living target that has drifted out of the front arc (at most one
  turn per 300 ms, so a mob circling the caster does not draw a packet per tick), so the cast still lands. The watch
  reads the model every 100 ms, and every 10 ms inside the spell's last 200 ms before its resolve, so a death in
  that last window is still cancelled before the core judges the target. A target the run can no longer take ends
  the cast, never a whole cast's wait.
- One limit of this phase. The run's swing is the **melee** auto-attack it has always sent, and the brain does not
  move the character: the brain's cast goes out from where the leader stands *before* the tick's walk, but the walk
  into melee still follows it, so a shot with a minimum range (a hunter's 8 yd) is refused once the leader has closed
  in, and a ranged engagement band that keeps it there is later work. A cast is waited for on the fight tick, as the
  fixed plan's casts were, so the fight reads the world again when the server answers; the plan's boss `move_out`
  casts are the exception, and end the leader's cast the moment one starts, so the leader still walks out of a
  hazard that begins inside its own cast. One boss cast ends one leader cast: while that same cast still runs the
  leader's later casts go, so one hazard does not cancel every attempt.
- The value is checked before a login: an unknown preset or rotation is a usage error. `--dry` is refused with
  `--brain`, because the dry world has no cast port. With `--serve-dir`, a `brain_start` that is already driving the
  character in that daemon is refused (`brain_stop it first`): one driver at a time, the same rule the daemon applies
  between `brain_start` and a dungeon run.
- Without `--brain` the run keeps the fight-check's fixed plan for the character's class: a caster casts the bolt the
  spellbook holds first (Fireball, Frostbolt, Shadow Bolt, Smite, Lightning Bolt or Wrath) and a warrior its rage
  ability, exactly as `forever fight-check` does.

## The party gate

The leader does not walk on without its party. Before it leaves the stand a fight ended on, between every 15 yd
segment of a walk, **and at a pull's gather** (the stand it orders a pull from), it checks the party:

| What it sees | What it does |
|---|---|
| A living bot further than **60 yd** (`PlayRegroupYd`) | Stands and waits **20 s** (`PlayRegroupWait`); then sends that bot one `.bot follow`; waits **20 s** more (`PlayRegroupFollowWait`); then walks **15 yd** (`PlayRegroupBackYd`) toward the party, up to **2** times (`PlayRegroupTries`) and **60 s** in all (`PlayRegroupBackTime`). Every step is a `regroup_hold`, `regroup_follow` or `regroup_back` event in the trace. |
| The walk back | The walk's own rules: a navmesh route cut into 15 yd segments, out of the plan's avoid boxes (`regroup_refused` ends the gate, because that ground kills), clear of every uncleared pack's radius and of every hostile within the patrol's 20 yd that the plan does not name (a point nearer to it than the leader already stands, less `PlayRegroupClearYd` 0.5 yd, refuses the step: `regroup_blocked`, and the ladder below carries the party). The step runs under the **earlier** of the gate's 60 s and the run's own remaining time (`--max-minutes`), so a blocked movement is cancelled at that bound and never waits the run out. |
| The party is fighting | The leader joins the fight (`FIGHT`) at once instead of standing beside it: the hostiles on the party become the fight's set (the one on the tank, else the nearest, its skull) and the normal fight runs (`fight_join`, which names the plan `group` that owns the skull's unit, `-1` for none). The gate's waits and walk backs are not taken while the group fights. A combat flag with no hostile on the party is no fight to join: nothing is entered with an empty set, and the ladder carries the gate. |
| The party fights another pack than the one being pulled | Only the pack that was fought is marked pulled: the joined fight's pack is the plan group that owns the skull's unit (none when no group owns it), so the pull in hand is not marked fought and the run pulls it after the fight. The fight writes its own pull record for that group (`pull_start` with `joined: true`, and the summary's pull row carries `joined`); a fight no plan group owns writes none. The record of the pull it replaces is closed (`pull_end` with `aborted: joined`). |
| The party came back | Walks on (`regroup_join`); the next split starts a fresh gate. |
| Still behind after those attempts | The walk's own straggler ladder is the last arm: a follow at 30 s, a summon at 90 s, and the `straggler` stop at 150 s, which names every bot still behind and its distance. `regroup_timeout` records a gate whose walk back ran out of time, `regroup_blocked` the step a pack or a patrol refused or that the navmesh has no complete route for (the ladder carries it, the run does not stop on a walk error), and `regroup_giveup` the one whose attempts were spent. |
| The character dead | The gate's waits stop the run `not-alive`: no wait or walk can put the leader back. This applies everywhere `waitNear` waits, the pull's and the boss's gathers included. |
| A member dead, ghost or missing | Read on **2** consecutive polls (`PlayRegroupDownPolls`, at different instants; the gate waits one poll to read it again), so a roster row that drops out for one poll is no member down and costs no regroup. Then the run's own regroup (`WIPE`) before any travel: out of combat the healer raises the member (waited `BotRez`, 120 s); one still down is raised by the module's own `.bot revive <bot> here` and brought to the leader (`bot_revive`). A refusal that can pass is retried on the summon retries' 5 s spacing until the recovery's deadline: `in-combat` after the fight (or its 10-minute window), and `on-cooldown` for a `here` without it (`bot_revive_no_here`; the raise leaves the bot where it stands and the live-bot follow takes it) or, for the raise stamp itself, after the 300 s wait (`bot_revive_cooldown`). `teleporting` and `requester-dead` get three tries in all on that spacing, then the raise is spent; `in-run` is the module's permission verdict on a bot a `.tb` run drives, so it is spent at once. Every refusal is logged `bot_revive_refused`, the retried ones too. A raise that fails with anything but a refusal or a lost link stops the run `revive` and writes `bot_revive_error` (`bot`, `here`, `error`) first, so the stop says why. A spent raise has no event of its own: the release and corpse-run whispers are its fallback, they go only to that member, only while a fresh roster still shows it down, and `CorpseWord` (10 s) apart; the release whisper's `whisper` event (word `release`) is the mark that follows it. A live member far away on the leader's own map is followed and given the regroup path's 90 s (`SummonAt`) to walk back before it is summoned; one on another map is summoned at once, and the party is then waited for. The death is counted in the summary and written as a `death` event, wherever it happened: the walks and the waits count deaths too, not only a fight. After the regroup's rest the run goes back to what the death interrupted: the portal wait (`TRAVEL`) while it is still outside the instance, the leg walk inside it (which re-enters the pull or the boss it was gathering for). The walk's own place never moves: a leg resumes at the same via point. |
| A member down while the pull already has the party | The fight is never overridden: the damage dealers keep their orders, the pack is fought, the pull's record is closed (`pull_end`), and only then does the regroup run (`regroup` after it). A member down after the pull's orders with nothing on the party yet is the regroup's instead, and the pull's record is closed first (`pull_end` with `aborted: regroup`, no row in the summary); the pull re-enters with its own record. The abort also takes the pull's orders back before the recovery: every bot gets one `.bot follow` and the skull and cross marks are cleared (`raid_mark_clear`), so a tank still on its attack order cannot drag the pack into the recovery. A run that stops inside a pull closes the record the same way (`aborted: stop`). |
| The same place costing regroups | `PlayRegroupLimit` (**2**) regroups of one place, then the run stops `regroup-limit:<key>`, naming it: `group-<id>` for a pack, `boss-<entry>` for a leg's boss, `stranger-<entry>` for a patrol candidate, and outside a pull `walk-<leg>-<via>` (the leg's index and the via point the walk is at, the leg's end counted as the last), `step-<leg>-<step>` for a leg's step, `travel` outside the instance. Every `regroup_down` event carries the same `key`. A stand that keeps killing the party is ground the plan does not mark, and re-entering that pull forever is not a run that can finish. |

A pull's row in the record is opened once, when the party is gathered and the marks go out: a gather a regroup
interrupts leaves no `pull_start` behind it, and every `pull_start` has exactly one `pull_end` (a pull a regroup or a
stop took the run out of before a fight ends with `aborted` and has no row in the summary). After the gate walked the
leader back inside the gather, it returns to the pull's stand before it marks and orders.

An early exit after the `pull_start` closes the record where it happens, so the next pull does not close it later
with the wrong end time: a pack the bots finish during the refusals is a pull that happened (`pull_end` with no
`aborted`, and its row in the summary's `pulls`), while a boss gone from the view and a patrol candidate given up or
left evading end with `aborted: boss-gone`, `aborted: stranger`, `aborted: stranger-gone` or `aborted: evade`. A
record still open when the next pull starts (a path that could not close it) is closed as `aborted: superseded`.

The order and its time are in the trace as an `order` event (`{"bot":"dps2","verb":"follow"}`), and every frame
carries the leader's own position (`self`) beside the bots', so a party that splits can be read from the record
afterwards. A bot's `cb` in a frame is the run's own fight **or** a living hostile in view with that bot as its
target — a party left behind and fighting reads as in combat — so a bug-hunt's "idle in combat" rule may see a
regroup's or a wait's idling bots as fighting; read those hits beside the `regroup_*` events.


# A player-led raid

`--tanks`, `--healers` and `--dps` name a raid group (comma lists) and make the same player run lead a raid instead of
the four bots; `--layout FILE` puts the members in their subgroups before the run starts. They exclude `--bots`, and a
plan loaded this way must be a raid plan (kind `raid` with its `raid` block): `--bots` keeps refusing a raid plan, so
the five-member path is unchanged. In raid mode, pull-group `stand_pull` and `clear_yd` are read as a plain pull
(no patrol-clear wait, noted once), `max_bodies` is noted without enforcement, and when `--last-leg` is set, boss
fields on legs after `--last-leg` are not refused while keeping those legs in the route for stranger counting.

| Flag | Default | Meaning |
|---|---|---|
| `--tanks` | required for a raid | The bots that tank, comma separated. The **first** one is the pull tank: every order that names the party's tank goes to it, and the off-tanks fight with the damage dealers. |
| `--healers` | required for a raid | The bots that heal. Any living one may raise a dead member; the first one is the rest gate's healer (it must use mana). |
| `--dps` | required for a raid | The damage dealers, at least 2. Every one of them (and every off-tank) is ordered onto the skull. |
| `--layout` | none | A layout file: one bot per line, its name and the subgroup 1-8 it is moved to with a raid move ([raid-suite](../turtle/raids/raid-suite-reference.md) reads the same format). A move into a subgroup that already holds five trades places with a member it holds (the first in roster order the layout does not place there); a failed or unsatisfiable layout stops the run `raid-move`. The moves are paced at 8 a second (the core closes the connection on the 11th sub-group packet inside one second), so a twenty-member layout takes a few seconds. |

A group is refused before anything is sent when it has no tank, no healer, fewer than 2 damage dealers, the same name
twice, or a size outside **5** to **39** bots (`PlayRaidMinBots`, `PlayRaidMaxBots` = the core's raid of 40 less this
character); a plan whose `raid.size` is known caps it there (`size - 1`). It is refused with a usage error. The plan's
own `raid` role split (`tanks`, `healers`, `dps`) is a placeholder for the raid it was written for, so a split that
differs from it is not refused: it is recorded once as a note (a `note` event in the trace and a line in the summary's
`notes`). A layout is refused before anything is sent when it names a bot the group does not hold, names one member for
two subgroups, or names more than five members into one subgroup.

A raid is formed **before** the run, not by it. The module's `.bot add` is the five-man login path and refuses to join
a bot to a raid-leading master (`login-refused`) unless the server's own cap allows it, so the raid has to exist when
`dungeon-play` starts:

- a GM forms it with one `.tb login <bot> <master>` per bot (the bot joins the player's group, which becomes a raid),
  or
- the module settings `Raid.Enable = 1` and `Player.MaxBots` above 4 let `.bot add` fill a raid, which is what the
  run's own add then relies on.

A bot the run finds already online in the group gets no `.bot add` line at all: the run converts the party once (the
conversion is harmless on a raid), applies the layout and goes on. A bot the run has to add, and the module answering
`login-refused`, stops the run `raid-login-refused`; its summary notes and its `raid_form_refused` trace event say the
same thing: how the raid is formed. The run never sends a `.tb` line, so it cannot form the raid itself.

`FORM` for a raid converts the group first and adds what is missing after:

1. The first bot that is not already in the group (the first tank) is added and comes online; a bot already in it is
   counted without a line.
2. The group is converted to a raid (`raid_convert` in the trace). The core refuses a sixth member of a party, so this
   comes before the second add; a failed convert stops the run `raid-convert`, and a group port with no raid support
   stops it `raid-group-unsupported`.
3. The rest of the raid is added, in role order: the tanks, then the healers, then the damage dealers.
4. The `--layout` is applied (a `raid_move` event per move, with the member's slot and its subgroup). A move into a
   subgroup with room is sent first, so a member leaving a full subgroup frees its slot; a move whose target subgroup
   already holds five is a swap with a member of it that the layout does not place there (`CMSG_SWAP_SUB_GROUPS`, the
   event carries `swap_with`). Only the members the layout names count against a subgroup's five: a member the layout
   does not name may be swapped into the mover's old subgroup (the first such member of the target, in roster order),
   so a layout of one line into a full subgroup is carried out. At most one move or swap is sent per named member. A
   layout that cannot be satisfied — more than five members named into one subgroup, a member that is not in the
   party, one member named for two subgroups — is refused by `dungeon-play` before anything is sent, and by the run
   (which sends nothing and stops it `raid-move`, with the reason in a `raid_layout_refused` event) by the same rule.

Before its first walk the raid gathers on the entrance's safe ground: every living member within `PlayRaidEntryYd`
(**35 yd**, the walk's own follow distance), on the same straggler ladder a leg's walk uses — one follow order after
`FollowAt` (30 s), one summon after `SummonAt` (90 s), and the named `straggler:...` stop at `StopAt` (150 s). The
leader does not walk during the gather, and a dead member is handed to the regroup like any other wait; once the
recovery is done the run returns to `ENTER` and finishes the gather before its first walk. `raid_gather`
records how many bots were far at the start and the farthest whole yards, `raid_gathered` the seconds the gather took;
a raid already together at the entrance records neither. The gather also starts the first leg with a fresh party-gate
episode, so the first pull's gather runs its own hold (`regroup_hold` with `why: "gather"`) instead of skipping it.

A wipe leaves the leader dead too, and the leader is the agent's own character: the recovery releases it and takes the
way back the release's answer gives ([above](#the-recovery-after-a-release)) — a ghost's walk to the portal, or the
living walk back for a character the server revived alive outside. That walk starts with the graveyard's rest to 90 per
cent of health (`revive_rest`), fights what attacks it and stops `revive walk: leader died` if the leader dies on the
road twice (the first death repeats the release, rest and walk once), so a leader the server stood up at half health on the outer map never walks the open world to the portal at that
health; the revive alone is not a recovered wipe, which ends only after the bots are raised inside. Because the core's own raise when a ghost arrives
where its corpse lies cannot be waited on, a ghost that reaches the instance still a ghost finishes the walk the
player's way: it asks the server where the corpse lies and runs to it inside the instance, past the server's reclaim
delay, and reclaims it (`CMSG_RECLAIM_CORPSE`). The ghost's walk stops at the first point within the reclaim radius that
no live hostile stands within 40 yd of — a raise inside the pack that wiped the raid comes back down at once — and only
walks on to the corpse itself when no point of the route is clear. The ground under the stand is read again before every
reclaim, so a patrol that walks onto it during the delay sends the ghost to another clear point in reach — a stand
behind the ghost counts, not only the corridor toward the corpse — or makes it wait the pack out (`corpse_pack`), and no
reclaim goes out with a live hostile within 40 yd. A resurrect offer that arrives during that wait is answered as the
dead wait answers one, on every poll: a party member's is accepted and the leader stands up with the recovery going on
(`rez`), with no reclaim sent, and anyone else's is declined (`rez_declined`). Each step is a trace event:
`corpse_query`, `corpse_walk` and `corpse_reach` with the yards left, `reclaim_wait` with the announced delay, one
`reclaim_sent` per packet, and `alive_inside` once the leader stands alive on the instance's map. A reclaim the server
ignores, answers too early or refuses from outside its radius is retried on the next poll — the walk is redone when the
ground says the ghost left the corpse's reach — for up to five minutes; a corpse the server calls stale or unknown is
asked for again from a new corpse query instead of the point the ghost remembers. A corpse on another map stops the run
`recover`. The bots are raised with the module's player raise, not with the party's corpse-run whispers, so once the
leader is alive inside it first moves to cleared ground — the newest cleared plan point
(a gather's stand, a pull's clear), regroup point or the entrance within 120 yd that holds no live hostile within 40 yd,
or where it already stands when that is clear. A point is only walked to when every stretch of its navmesh route stays
20 yd clear of every live hostile after the walk's own first 10 yd (a route through a pack drags it along, so the next
point is tried; the pack the leader already stands in is walked out of, not through: no stretch comes closer to it than
the leader already stands, one yard aside), and a point the walk does not reach — no route, an avoided one or a stalled
partial route — is passed over for the next; the remaining route is read again against the live pack before every
stretch, so a pack that walks onto it stops the walk and the point is replanned or passed over. A leader that dies on
the way, or while the wait runs, stops the recovery named `revive walk: leader died`. With no clear point it waits up to
120 s for the pack to reset or evade, standing on the farthest point its route can reach without passing a pack — even
when that point is not yet clear of the 40 yd — and every walk inside the wait is bounded by the same 120 s. A raise
never goes out with a live hostile within 40 yd of the leader — every line re-reads the leader's ground first, and a
pack that moved in sends the recovery back to the spot search and wait — so a wait that ends with no clear point stops
the run `revive: no safe spot (<yd>)` instead. The spot is a `revive_spot` event (`x`, `y`, `z` and the nearest
hostile's yards) and a summary note `revive spot <x> <y> <z>, nearest hostile <yd>`.

Every down bot then goes through the same raise ladder a five-bot party's recovery uses ([the party gate](#the-party-gate)):
`.bot revive <bot> here` at that spot, one `bot_revive` event per raise that took (the member's slot and `here`) and one
`bot_revive_refused` (slot and code) per refusal, with the ladder's retries — an in-combat refusal after the fight, a
cooldown after its wait, a destination refusal (`on-cooldown`, `in-flight`, a battleground) asked once more without
`here`, `teleporting` and `requester-dead` three tries, a lost reply three tries on the same spacing — and the same
bounds. What a raid adds to it is the ground and the watch. A raid's lines go out at most four a second, a chat command
counting like any packet, and each line re-reads the leader's ground first: the leader must be alive on the raid's own
map and clear of the pack, or the recovery goes back to the spot search; the ground is read after the pace's wait, right before the line, and a raise without `here` also reads the ground at the bot's own corpse (its last roster position on the raid's map), waiting for a pack standing there to leave. The port sends a raise once: a lost reply is the ladder's to ask again, behind these checks. A raid has no release and corpse-run whispers:
a raise the module will not take (revive off, a hardcore realm, a battleground) leaves the bot to the recovery's
10-minute deadline, which stops the run `wipe-unrecovered`. A raised bot is watched for 30 s, and the recovery does not
end before the watch does: one that dies again inside it is raised again where it fell, at most two extra times per
wipe, and a third death, confirmed by one more read after a fresh stats request, stops the recovery named `revive loop: <bot> died 3 times`; a roster row that still says dead
after the module answered `not dead` is a stale push, not another death — the recovery asks for that member's fresh
state and its original 30 s window keeps running, so a real death inside it is still raised. `gm_lines` stays 0: the
raise is a player command.

Everything else is the player run it already was, over the raid's roster: the party gate reads every member, the
straggler ladder and regroups follow one bot at a time, rest reads the whole group's bars, and the trace names each
member by its role and number instead of a character (`tank1`, `tank2`, `heal1`, `dps12`).

The run stops **at a boss**: the boss fight belongs to the module's raid walk, not to the player's group, so reaching a
leg's living boss records `raid_boss_reached` and stops the run `raid-boss-reached`. A boss that aggroes on the party by
itself is fought through the joined fight like any hostile on it, and the run stops `raid-boss-reached` as soon as that
fight ends (its `raid_boss_reached` event carries `after_fight: true`); it never walks on to the boss's own pull. A
run whose last leg has no boss (Onyxia's tunnel) ends at `DONE` as a clear. A player-led raid's verdict is PASS when the run stopped at a boss
(`raid-boss-reached`) or cleared, made at most **2** wipes, and left no GM line. The spell judge still prints its
findings, but a raid's verdict does not read them (its size is not the judge's four slots).

The dry run needs no network and no server:

```bash
forever-agent forever dungeon-play --plan dungeons/onyxias_lair.json \
    --tanks TANK1,TANK2,TANK3,TANK4 --healers HEAL1,HEAL2 --dps DPS1,DPS2,DPS3 \
    --character PLAYER --dry --out ./runs/raid-dry
```

# The leading player's own pull

The pull is the tank's first: the agent puts the skull on the pack's kill-order entry and the cross on the next unit,
selects the skull and orders the tank onto it. The tank's answer is the module's own: it refuses a mark its own
line-of-sight test cannot see **from the bot's position**, which the character's navmesh ray is not (live 2026-11-24:
the ray clear at 30.5 yd, the refusal right after). So the run asks the server's own sight before it orders, through
the module's read-only `.tb los` query — the one line of the player run's command channel that is not a `.bot` verb:

- The **skull** goes on the first member of the kill order the TANK sees. Two queries are never sent closer than
  250 ms (`PlayLosQueryEvery`), under the module's five a second; a rate refusal is waited out once and that one query
  retried.
- The answer is the module's own words: a unit it found is echoed by its **name** (spaces and apostrophes
  percent-encoded), even when the query named it by guid; a ground spot comes back with **two decimals**, so the echo
  is matched within a hundredth of a yard per axis (`sightcmd.SpotToleranceYd`); a refusal carries `los=0` and no
  distance. A unit the module cannot find (it left the view) is a NO the pick **skips**: the next member is asked.
  A malformed line, another query's answer and an access refusal are unknown and keep the older flow.
- A tank that **sees none** is walked into sight of the first: the navmesh path from the tank toward the unit is
  sampled every 2 yd (`PlaySrvSightStepYd`), never nearer than 5 yd to the unit, never more than 30 yd past the pull's
  stand (`PlaySightPastStandYd` — the plan's for a pack, where the party gathered for a boss and a stranger), and cut
  where the path first enters **another pack's clearance** (`PlayAgentApproachPackYd`, the fallback approach's own
  rule: the pull's own units, the party's pets and critters are not counted; the blocker is recorded, see below). Each
  sample is asked as a spot on the ground with the eye at 2 yd above it (`PlayLosEyeYd`); the agent walks to the first
  sample **ahead of its own stand** (the sample nearest it, never one behind it toward the tank) that the server
  clears, and then steps forward along the path (`PlayAgentLeadYd` a step, the path's last sample ahead when less is
  left) until the tank itself sees the unit — neither step ever goes back toward the tank, which is what run 4 did for
  every try. After every step the search **waits for the tank to close up** (`PlayTankWait`, 15 s at most) before it
  reads the sight again, because a live follow reaches its spot a poll or two behind the leader; the step that reaches
  the path's end is waited for and looked at like every other, and a search with no step left does not wait twice on
  the same ground.
- **One sight budget a pull**: at most 24 queries (`PlayTankSightSpots`) and 60 s (`PlayTankSightTime`) from the
  first look cover the skull pick, the stand walk and the search after **every** tank refusal together, and the
  refusal path's own 90 s (`PlayRefuseTime` from the first refusal) caps what is left; the waits for the tank spend
  that same time. Spent, the answer is **unknown** and the pull keeps the older flow below (the module is the judge),
  never "the server sees from no point". The lead steps are bounded by 8 tries (`PlayTankSightTries`).
- The search is recorded as `pull_tank_sight` (`group`, `target`, `seen`, `yd`) for the pick, `pull_sight_stand`
  (`group`, `target`, `seen`, `known`, `tries`, `x`, `y`, `z`) for the walk, and `pull_sight_cut` (`group`, `target`,
  `blocker` with its `guid`, `entry` and `yd` from the unit) when another pack's clearance ended it.

When it whispers that it cannot see the marked skull anyway, the same search runs again from the refusal (never the
older step, which was measured from the tank and so never moved it: run 4's tank stood at one point for the whole 60 s),
spending the same one budget. The refusal's own bounds stay 4 steps (`PlayRefuseTries`) and 90 s from the first
refusal (`PlayRefuseTime`); a skull the server sees from no point of the path takes the fallback pull at once. An
answer the module cannot give — a rate refusal, an error, or a module without the command — keeps the older flow
exactly: the navmesh close-in before the order, and after a refusal a 5 yd step along the path from the tank toward the
skull with a 15 s wait for the tank beside it. A module that answers once that it has no sight command is asked no more
for the rest of the run. The same holds for an account the module does not answer sight for: a query the core says
aloud as this character's own chat is read as that answer, not as a command falling through, so it trips no say-echo
guard and the next order still goes out. Either way the one `pull_sight_unsupported` event carries the `reason`
(`no-command` or `said-aloud`), and every later pull reads the unknown answer at once.

When those retries are spent — or the skull already stands inside the character's own 5 yd reach, where another step
would add no sight — the leading player pulls the mob itself:

1. `agent_pull` records the fallback: `group`, `why` (`sight` for the spent retries, `reach` for the in-reach
   shortcut), `refusals` (the tank's whispers so far), the distance to the mob (`yd`) and to the party's stand
   (`stand_yd`), and the stand itself (`x`, `y`, `z`).
2. The agent walks along the navmesh into the position its own pull opens from and attacks it: within the range of
   the attack it attacks with (the character's own auto attack, whose client chases into melee reach: `PlayAgentReachYd`
   less `PlayAgentPullMarginYd`, so the walk's arrival tolerance still lands in range) and in line of sight of the mob.
   The approach is bounded four ways: by `PlayLimits.PullReach` (the time), `PlayAgentApproachPathYd` (the path it may
   walk), `PlayAgentApproachPastYd` (how far past the party's stand it may end) and `PlayAgentApproachPackYd` (the
   clearance it keeps from every live hostile it is not pulling, 22 yd: proximity aggro at equal level is about 20 yd,
   larger for a lower-level agent). That clearance is measured against another pack of the plan, a patrol no plan group
   claims and a stranger alike, but not against the pull's own units, a unit already fighting the party, or one within
   `PlayAssistYd` (10 yd) of the skull, which is the pull's own social add and comes with it. The party's own pets,
   totems and guardians (units a party member owns, or that a party member has charmed) and critters are not counted;
   an enemy hunter's pet or a hostile totem is, and so is a party pet an enemy has charmed (the charm is the
   controlling ownership while it is on). The same ownership decides the stranger and gone answers: a unit that turns
   friendly or hostile because a charm came on or off is read again on the next plan, so it can appear as `gone`, as
   a new blocker in the clearance, or as a pull's own unit without moving. Where the agent already stands inside a
   hostile's clearance, only a point of
   the path nearer to that hostile than the agent stood at the pull's first plan (less `PlayAgentApproachStartEpsYd`,
   0.5 yd) blocks, so a path that walks away is clear and repeated re-plans cannot creep nearer a little at a time. A hostile the view does not carry (a pack out of view) is unknown and is not counted: the check fails open there. When the path cannot keep
   the clearance, the approach walks the longest prefix of it that ends short of the first hostile, inside the other
   bounds, and plans again from there; a prefix that does not move the agent is no path. It never walks through a pack.
   The path it walks is the path it checked for those bounds, not a second query.
   It never walks in under 40 per cent of its own health or with that health unknown (the row is re-read every 3 s
   while it is missing); under the floor it keeps to the party and never trades blows. An approach that cannot be made
   fails the fallback with `no-path` (the walker's path bound; its `detail` says which bound: `path`, `path-length`,
   `past-stand` or `pack-near`), `no-sight-after-approach` (in range, the line never cleared) or `approach-timeout`
   (the time ran out before the mob was in range and in sight). A navmesh route the approach cannot complete is
   `no-path` with `detail: path`; only the retreat to the party keeps the run's own `walk`/`walk:<kind>`
   stops on a route or walk error (the party gate's walk back hands a missing route to the ladder).
3. `agent_pull_engaged` records the mob that turned on the agent (`target`, `entry`, `yd`).
4. The agent walks back to where the party waits, the mob following. The tank is ordered onto it once the mob stands
   within 10 yd of the tank (a body beside the tank is inside the module's own line of sight), and an accepted order is
   given 3 s to show the mob on the tank or dead: the module's sight refusal arrives as a whisper, not as the order's
   code, so the reply alone is no proof of the take. A refusal, or the window's end, re-orders while the walk back
   lasts. A mob on the healer or a damage dealer is the party's fight, but it is not the tank's take: the hand-off is
   not done until the tank has it.
5. `agent_pull_back` records the end: `target` and `dead: true` when the mob died on the way, or `target`, `tank_yd`
   and `yd` (the agent's distance to the stand) when the tank took it. The normal fight follows.

The fallback is bounded and it never becomes a second tank:

| Limit | Default | Meaning |
|---|---|---|
| `PlayLimits.PullReach` | 20 s | The approach's time bound: the walk into the pull's range and the wait for the mob to turn on the agent. |
| `PlayLimits.PullBack` | 20 s | The walk back to the party and the tank's take. |
| `PlayLimits.TankTake` | 3 s | How long an accepted tank order may take to show the mob on the tank or dead. |
| `PlayAgentReachYd` | 5 yd | The agent's own melee reach: the range its own pull opens from; a skull already inside it skips the remaining step-closer retries. |
| `PlayAgentPullMarginYd` | 2 yd | The approach stops this far inside the pull's range, so the walk's arrival tolerance lands in range. |
| `PlayAgentApproachPathYd` | 40 yd | The longest navmesh path the approach may walk to the mob. |
| `PlayAgentApproachPastYd` | 30 yd | How far past the party's pull stand the approach may end. |
| `PlayAgentApproachStartEpsYd` | 0.5 yd | The slack of the clearance's start-inside rule: from a start already inside a hostile's clearance, a path point blocks only when it is nearer to that hostile than the distance the pull's first approach planned from, by more than this. The distance is kept per hostile for the whole pull, so repeated re-plans cannot creep nearer. |
| `PlayAgentApproachPackYd` | 22 yd | The clearance the approach keeps from every live hostile it is not pulling: another pack, an unclaimed patrol or a stranger (proximity aggro is about 20 yd; the plan carries no aggro margin of its own). A pack out of view is unknown and is not counted. |
| `PlayTankEngageYd` | 10 yd | How near the tank the brought-back mob must stand before the tank is ordered again. |
| `PlayAgentPullHP` | 40 % | The character's health floor for pulling; unknown health fails closed. |
| `PlayAssistYd` | 10 yd | The core's assistance radius: a plan boss inside it of the mob makes the pull the boss's. |

The bounds on what may be pulled:

- **One agent pull per group.** The same group's fallback is never taken twice; the second attempt records
  `agent_pull_failed` with reason `already-pulled`.
- **Never a boss pull.** The leg's boss keeps its own pull flow. A plan boss within 10 yd of the mob would join on the
  agent's own hit, which is the boss's pull and not a leading player's: the agent records `agent_pull_skipped` with
  `reason: boss-near` (`group`, `target`, `entry`, `boss`, `boss_yd`) and does not pull, and the pull ends as it would
  have without a fallback. The boss's own unit, when the pull's members hold it (a pooled boss standing at its pack's
  spot), is that pack's unit: pulling the pack pulls it on purpose and the fallback still fires.
- **A moving patrol is checked only on a planned path.** The clearance check walks the fallback's own navmesh path and
  counts the hostiles the path comes near; when no complete route to the mob exists (`no-path` with `detail: path`),
  the agent pulls it from where it stands and that check does not run, so a patrol crossing that spot is not seen. It
  is a known limit of a fallback taken only after the tank refused the order, not a promise the plan's own stand
  replaces.

A failed fallback records `agent_pull_failed` with its reason:

| Reason | Meaning |
|---|---|
| `gone` | The mob left the view or turned friendly before or during the approach. A charm changing hands counts as turning: a party pet charmed by an enemy is a pack, and an enemy pet charmed by the party is the party's. |
| `already-pulled` | This group (or this unknown unit) already had its one agent pull. |
| `no-path` | No walk to the mob inside the approach's bounds; `detail` says which: `path` (no complete navmesh route), `path-length` (past 40 yd), `past-stand` (past 30 yd from the stand) or `pack-near` (another pack, an unclaimed patrol or a stranger is inside the 22 yd clearance, and the longest clear prefix was no path either). A `pack-near` event also carries `blocker` (`guid`, `entry`, `yd`: the hostile that stood in the way and how far it stood from the mob). |
| `no-sight-after-approach` | The approach reached the pull's range but the line to the mob never cleared. |
| `approach-timeout` | `PlayLimits.PullReach` ran out before the agent stood in range and in sight. |
| `reach-timeout` | The agent stood in its pull position and the wait for the mob to turn on it ran out (`PlayLimits.PullReach`); the mob evaded in place, held a non-party target, or the single swing did not land. |
| `health-unknown` | The character's health row could not be read: it never walks in. |
| `low-health` | The character stood under its 40 per cent floor. |
| `bring-back` | The mob never came to the tank inside the 20 s walk back. |

A pack's failed agent pull does not stop the run at once: the tank gets one more normal order (a `pull_retry` event
with `after: agent-pull`) for the pull's own window, because the fallback's approach may have moved the pack into the
tank's sight; only when that order fails too does the run stop `pull-failed`. A hostile the plan does not know (a
patrol candidate) is given up with `patrol_unpullable` (reason `agent-pull`) and the leg walks on. A pack the bots
finish during the refusals is no failed pull at all: nothing is left to pull, the pack counts as fought, and the leg
walks on.

# Flags

| Flag | Default | Meaning |
|---|---|---|
| `--plan` | required | The plan file. Its name picks the time budget: Ragefire Chasm 90 minutes, Wailing Caverns 150, anything else 120. |
| `--bots` | required without the raid flags | The four bots: tank, healer and two damage dealers, in that order, no repeats. The healer must use mana: the pre-boss rest gate reads its mana pool, and a healer whose power is not mana stops the run `boss-not-ready`. |
| `--tanks` | required for a raid | A raid's tanks, comma separated; the first is the pull tank (see [a player-led raid](#a-player-led-raid)). Excludes `--bots`. |
| `--healers` | required for a raid | A raid's healers, comma separated; any living one may raise. Excludes `--bots`. |
| `--dps` | required for a raid | A raid's damage dealers, at least 2. Excludes `--bots`. |
| `--layout` | none | A raid layout file (one bot and its subgroup 1-8 per line), applied before the run starts. Excludes `--bots`. |
| `--character` | required | The player's character: the agent's own, the party leader. |
| `--max-minutes` | 0 | The run's budget; `0` takes the plan's, 0-1440 otherwise. |
| `--max-wipes` | 2 | The run's wipe budget: the (n+1)th wipe ends it; `-1` is no budget, 1-20 otherwise. |
| `--last-leg` | every leg | End the run after that leg's boss. The rest of the route is still walked; a pack of a later leg met on the way is fought there. |
| `--disband` | off | Disband the group before the bots are logged out. |
| `--brain` | none | Play the leader's own fights with the class brain: a preset or rotation file name. See [the leader's class brain](#the-leaders-class-brain---brain). |
| `--out` | none | Folder for the run's trace, summary and combat log; the spell judge reads it, so a live verdict needs it. |
| `--map` | off | After the run, write its map (SVG and HTML replay) into `--out`. Needs `--out`. |
| `--min-active` | 30 | Seconds a bot must be alive and in combat to be judged. |
| `--navmesh` | none | mmaps folder for the live walker (the dry walker walks straight lines). |
| `--db2` | none | The server's `dbc/<locale>` folder: places elevators, the tram, boats and zeppelins on their paths (the rows say `position_source`). |
| `--dry` | off | Run the whole machine against the scripted world; no network. With `--out` the dry run is judged too. |
| `--no-preflight`, `--preflight-only`, `--serve-dir`, `--export`, `--soap-*` | | As on [dungeon-run](dungeon-run.md); the preflight mode is `dungeon-play` and checks the four bots are owned by the account. |

# Examples

The dry run first (it forms the group, walks and fights against the scripted world and leaves a trace):

```bash
forever-agent forever dungeon-play --plan dungeons/ragefire_chasm.json \
    --bots TANK,HEALER,DPS1,DPS2 --character PLAYER --dry --out ./runs/play-dry
```

The live run, written and judged:

```bash
forever-agent forever dungeon-play --plan dungeons/ragefire_chasm.json \
    --bots TANK,HEALER,DPS1,DPS2 --character PLAYER \
    --rest example.invalid:8080 --rpc example.invalid:8081 --ca ca.pem --account ACCOUNT \
    --navmesh ~/mmaps-forever --out ./runs/play-rfc --last-leg tunnel --map
```

# What you see

The run's counters, the lines it sent by their first words, its states, the judge's lines and the verdict:

```text
play: stop clear, 9 pulls, 0 wipes, 0 deaths, 47.3 min, gm_lines=0, clear=true
lines: .bot add=4, .bot attack=9, .bot follow=1, whisper release=1
states: PREPARE FORM TRAVEL ENTER LEG_WALK PULL FIGHT ...
summary: runs/play-rfc/r-20261124T190000-ef56.forever-run.json
trace: runs/play-rfc/r-20261124T190000-ef56.jsonl
judge: tank (warrior tank) warn: spec protection (role tank); missing core: Shield Slam
verdict: PASS
```

With `--out` the run writes `<run_id>.jsonl` (the trace), `<run_id>.forever-run.json` (the summary) and
`<run_id>.combatlog.jsonl` (the combat log). A player-led run has no decision capture to read, so `dungeon-play` does
not pull the module's rows; [dungeon-watch](dungeon-watch.md) does, while its run lives. The summary's `play` block
holds the run's minutes, its budgets,
`gm_lines`, the lines by prefix, the frame count and the combat-log counters (`combat_rows`, `combat_dropped`,
`combat_truncated`, `combat_error`). Its `notes` array holds the run's notes — the plan fields it does not act on and a
raid group's split when it differs from the plan's — the same lines the trace writes as `note` events.

The verdict is PASS only when all of these hold (a player-led raid's verdict is its own rule, three bullets, written
in [a player-led raid](#a-player-led-raid)):

- the run cleared (its stop reason is `clear`);
- it made at most **2** wipes, whatever `--max-wipes` allowed;
- `gm_lines` is 0;
- its minutes are within the plan's cap;
- the combat log has no dropped row, no truncation, no write error and at least one row;
- the spell judge judged all four bots and none failed or came out `na` (no class, or too little fighting to
  judge).

Every reason a FAIL needs is printed after `verdict: FAIL:` separated by `;`.

# Exit codes

| Code | Meaning |
|---|---|
| `0` | The verdict is PASS. |
| `2` | A usage error or a plan this build refuses. |
| `5` | The verdict is FAIL. |
| `7` | The link to the server was lost (the verdict still prints). |
| `13` | The preflight failed; nothing was started. |
| `3`, `4`, `6` | Login errors. |

# Common problems

- `not-alive` — the character was dead or a ghost when the run started, or it fell during one of the gate's waits.
- `not-near-portal` / `inside-instance` — the character is over 300 yd from the plan's portal, or already inside
  the instance, where there is no approach leg to start from. Move it outside first.
- `not-leader` — a group exists and this character does not lead it with exactly the four named bots.
- `form-refused:<code>` — the module refused `.bot add`; the run stops by the code. `bot-busy` means the bot is
  already in the world in another party.
- `tank-too-weak` / `tank-hp-unknown` — the tank's max health is below the plan's `tank_min_hp` (autogear again or
  hire another tank), or its health could not be read at all.
- `straggler:<slot>@<n>yd` — a bot fell behind a walk for 150 s even after the party gate's follow, the walk's own
  follow and a summon. The reason names every bot still behind and how far (`straggler:tank@97yd,dps2@103yd`); the
  trace's `regroup_hold`, `regroup_back` and `order` events say what was tried.
- `wipe-unrecovered` — a wipe was not recovered within 10 minutes; the party did not come back to a standing state.
- `raid-boss-reached` — a player-led raid reached a leg's living boss and stopped there (this is a PASS with the
  raid's verdict, and `clear` stays false). A boss that aggroed by itself stops the run the same way when its joined
  fight ends. The boss is the module's raid walk's.
- `raid-convert` / `raid-move` — the group would not become a raid, or the layout could not be applied (a failed move,
  six members into one subgroup, a name the party does not hold); nothing is walked.
- `raid-group-unsupported` — the session's group layer cannot convert or move a raid member (a build without the raid
  calls); the run stops before the sixth add.
- `judge: <bot> failed` — the spell judge saw casts its class and role should not make (or too few of the right
  ones); the judge's lines name what it saw.
