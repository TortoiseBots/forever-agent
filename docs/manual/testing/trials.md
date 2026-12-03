---
type: Guide
title: Trials
description: "Run the behaviour test bench: hire a bot into a scripted fight, score each specified behaviour, and read the card."
tags: [testing, trials, behaviour, verdicts]
status: stable
generated: { by: forever-agent docs, at: 2026-12-03T03:30:00Z }
sources:
  - id: trials-cmd
    resource: cmd/forever-agent/trials_cmd.go
  - id: trials-run
    resource: cmd/forever-agent/trials_run_cmd.go
  - id: trials-sweep
    resource: cmd/forever-agent/trials_sweep_cmd.go
  - id: trials-cleanup
    resource: cmd/forever-agent/trials_cleanup_cmd.go
  - id: trials-leftovers
    resource: cmd/forever-agent/trials_leftovers_cmd.go
  - id: trials-datacheck
    resource: cmd/forever-agent/trials_datacheck_cmd.go
  - id: score
    resource: internal/trials/score/score.go
  - id: playdata
    resource: internal/trials/playdata/playdata.go
  - id: classrules
    resource: internal/trials/classrules/classrules.go
  - id: classrules-heal
    resource: internal/trials/classrules/heal.go
  - id: rules-engine
    resource: internal/trials/rules/rules.go
  - id: trial-innervate
    resource: internal/trials/trialdefs/edge/priest-holy-low-mana-innervate-ally.json
  - id: trial-dispel-worth
    resource: internal/trials/trialdefs/edge/priest-holy-low-mana-dispel.json
  - id: trial-sub-tank
    resource: internal/trials/trialdefs/edge/paladin-sub-tank-no-warrior.json
  - id: playdata-gear
    resource: internal/trials/playdata/gear.go
  - id: aotc
    resource: data/aotc/aotc.go
  - id: realism
    resource: internal/trials/realism/snapshot.go
  - id: scenario-schema
    resource: internal/trials/scenario/scenario.go
  - id: live-run
    resource: internal/trials/live/run.go
  - id: live-items
    resource: internal/trials/live/items.go
  - id: live-setup
    resource: internal/trials/live/setup.go
  - id: live-bots
    resource: internal/trials/live/bots.go
  - id: live-teardown
    resource: internal/trials/live/teardown.go
  - id: live-playergear
    resource: internal/trials/live/playergear.go
  - id: live-guard
    resource: internal/trials/live/guard.go
  - id: trial-sample
    resource: internal/trials/trialdefs/healers/paladin-holy-heal-latency.json
---

The trials bench is the behaviour test: it leases a server slot, hires one bot of a chosen class and spec, puts it in a scripted fight (a tank that takes damage, a caster mob, a pack, a debuff, a crowd-control target) and checks a named behaviour against the fight's event stream. Each rule gets a `PASS`, `FAIL` or `INCONCLUSIVE`, and a run folder keeps every raw row so the same run can be re-scored later without a server.

The bench lives in `forever-agent trials` and is a Go port of the Python trials tool: the run folder layout, the scoring rules and the exit codes are the same, and a differential test keeps the two scorers equal on a hand-made table.

# Subcommands

| Command | What it does |
|---|---|
| `trials run` | lease a slot, run each trial `--repeats` times, then score the run |
| `trials score` | score an already finished run folder |
| `trials report` | re-render `card.md` and `card.json` from a run's `trial.json` files and print the card |
| `trials compare` | before/after table of two run folders with Fisher's exact p |
| `trials validate` | schema-check trial files (default: the embedded set) |
| `trials sweep` | class sweep: tanks first, one run folder and card per trial, plus `sweep.md` |
| `trials cleanup` | replay a run's ledger: kill its summons, clear auras, free bots, release leases |
| `trials leftovers` | read-only: list the bench items a bench character still holds, by item id and instance GUID |
| `trials forever-data-check` | ask the live server every spell, item and mob entry the trials name |
| `trials realism` | judge a bot snapshot against the player data, per bot and per spec and level band, with a baseline's before/after |

# A trial file

A trial is one JSON object. Unknown keys at any level are a validation error, so a typo is caught before a server is touched.

| Field | Meaning |
|---|---|
| `id` | file stem; lower-case letters, digits and dashes |
| `title` | one sentence for the card |
| `group` | `healers`, `tanks-melee`, `ranged` or `raid` |
| `class`, `spec` | the hired bot's class and spec |
| `player` | the human-side character: class, level, talents, stance, forced role, auras, items, gear, mana |
| `bot` | the hire: class, spec, role (`tank`, `healer`, `dps`, or `none` for no forced role), level, gear, items, mana |
| `situation` | the fight script; `kind` defaults to `tank_damage` when absent |
| `setup_checks` | the provisioning steps that must succeed before the fight counts |
| `duration_s` | the fight's length |
| `repeats` | how many times to run it (at most 100) |
| `min_valid_s` | a repeat shorter than this is `INVALID` (`cut short`) |
| `rules` | the behaviours judged, each with its own id, check, `pass_if` and `expect_today` |
| `extra_bots` | up to three extra hires (each needs `class`, `spec`, `role` and `level`) |
| `variants` | up to six named overrides of one rule's `pass_if`, `min_n`, `min_reps` or `min_opportunity_s` |

Situation kinds the live runner drives: `tank_damage`, `caster_mob`, `pack`, `cc_target`, `debuff`, `ooc_buffs`, `ooc_hurt`. The dummy spell/damage bench is the separate `dummy` kind.

A rule has `id`, `desc`, `source`, `expect_today` (`PASS`, `FAIL` or `?`), `why_expect`, `check`, and `pass_if`. The check says what is measured (`metric`: `count`, `ratio`, `latency`, `uptime`, `first`, `rate`, `walk_metric`), which trigger and response events it pairs, and `within_s` for a latency. `pass_if` is a comparison such as `>= 0.8`; `min_n` and `min_reps` say when there is too little evidence to judge. `pool: true` scores one verdict from the summed k/n over every valid repeat instead of a majority vote.

A count check may carry `where_fallback` beside `where`: when the recording has no aura rows at all (an agent whose combat log never writes aura events cannot answer an aura check), the fallback filter is read instead and the result's evidence says which form was read. `min_opportunity_s` then applies to the trial's `opportunity` block, turning a `PASS` or `FAIL` into `INCONCLUSIVE` when the chance never lasted that long.

```json
{
  "id": "paladin-holy-heal-latency",
  "group": "healers",
  "class": "paladin",
  "bot": {"class": "paladin", "spec": "holy", "role": "healer", "level": 40, "gear": "blue"},
  "situation": {"kind": "tank_damage", "mobs": {"role": "melee", "count": 1, "level_delta": -4, "refill": true}},
  "duration_s": 180,
  "repeats": 4,
  "min_valid_s": 120,
  "rules": [
    {
      "id": "PAL-HOLY-HEAL-LATENCY",
      "expect_today": "PASS",
      "check": {"metric": "latency", "trigger": {"kind": "cross", "unit": "$player", "below": 50},
                "response": {"kind": "cast", "src": "$bot", "dst": "$player", "spell": ["Holy Light", "Flash of Light"]},
                "within_s": 4},
      "pass_if": ">= 0.8",
      "min_n": 5,
      "min_reps": 3
    }
  ]
}
```

# Running the bench

```sh
forever-agent trials run --slots ~/forever-agent/slots.json --server example.invalid \
    --any --repeats 2 --out ./runs/2026-11-24-paladin \
    healers/paladin-holy-heal-latency
```

A trial argument is any of: the embedded path (`healers/paladin-holy-heal-latency`, with or without `.json`), a bare embedded id, a path to a `.json` trial file, or `<trial>@<variant>` to run one variant.

| Flag | Default | Meaning |
|---|---|---|
| `--slots` | the slots file's default path | settings file with the per-server `forever` block |
| `--server` | required | the server to run on |
| `--slot` | any free slot | the slot id to lease |
| `--any` | false | lease any free slot |
| `--repeats` | `0` | repeats per trial; `0` uses each trial's own count |
| `--out` | required | run folder |
| `--dry` | empty | run the scripted setup and situation instead of the live ones |
| `--holder` | `trials` | lease holder name |

The command leases the slot, renews the lease while it runs, provisions the player and bot with read-backs, drives the situation, then scores the folder. A lease renewal failure aborts the run and still tears down. Exit codes: `0` done with every trial's teardown proven, `1` run or score error or a teardown that could not be proven (a finished trial keeps its verdict, prints `done (teardown not proven: <reason>)`, and its dirty characters skip their next trial), `2` usage, `5` the server disconnected, `15` the slot was refused or is already held by this holder.

A serve started from a `slot setup --forever` dir holds that slot's lease for its whole run, so `trials run` on
the same slot is refused `held by <holder>` (exit `15`) while the serve runs. Run the bench against a bare
`forever serve --dir` (a `slot.json` with no lease), or a slot no serve leases.

**Pool setup rule:** every character in a server's `bot_pool` must live on its own game account, and the tester slot's character needs its own as well. Two characters of one account cannot be logged in at the same time — a second `.tb login` either fails or boots the first one off, breaking trials that hire `bot` and `extra_bots` together.

# Setup read-backs and server gaps

Every setup row is a read-back of the server, and a missing server capability is never turned into a `PASS`. Where the server's own answer names a gap the trial cannot cross, the row is `SKIPPED needs=<check>` and the trial ends `SKIPPED`:

- **`needs=bot_spec`**: the spec kit's ids come from `specs.json` and the Forever overlay, and the overlay replaces a Turtle-only marker with the core's own equivalent, so every ForeverCore kit asks for spells this core can learn (paladin protection: Holy Shield `20925` instead of Righteous Defense `51328`; rogue combat: Blade Flurry `13877` instead of Blade Rush `52507`). When the server's own `.tb learn` still answers `unknown` for an id, the row is `SKIPPED needs=bot_spec: module/core gap — ...` naming the missing spell id(s), with the spell name when the copied spell table holds it, as a module/core gap (without altering the spec's spell lists), instead of an `INVALID` from a learn this server cannot hold.
- **`needs=bot_items`**: the Forever gear overlay (`internal/trials/data/forever/gear_kits.json`) carries the `blue` bot kit for every class a trial asks for: `priest` (level 40 and 60, the live-proven level-40 set), `mage` (40 and 50, the same cloth set), `druid` and `rogue` (40, 50 and 60, leather), and `paladin` and `warrior` (40 and 50, the tier plate set and a shield; a paladin's shield kits name the one-handed main hand they are paired with). Every entry is either from the core's own item data (the agent's tier kits and the item rows of its custom SQL) or from the live-proven level-40 priest set; no id is invented. Before the pieces are given, setup learns the kit's armor and shield proficiencies on the hire through `.tb learn` (a hire levelled with `.tb level` is not guaranteed to have plate or shields). A trial whose class or level has no kit still skips with `SKIPPED needs=bot_items` before scanning or giving anything, and that is the only `bot_items` SKIP that leaves an extra present: before it, a bench character's run start still proves what an earlier run left, so a missing kit cannot hide an unprovable baseline; any other `bot_items` refusal (an unproven run baseline, a pending grant, a blocked character) fails the extra's `extra_bots_present` too, so the trial ends `SKIPPED` instead of scoring with a hire whose bags the bench cannot account for. A kit piece whose slot was taken is worn by the give's OWN bag instance with `.tb equip <character> guid <guid>` (never `.tb equip ... replace`, which would create a second copy no grant names): the module's answer names the piece it displaced, the hire's own, and both instances are recorded for the teardown. A module without the instance form, a refusal, or an instance the answer did not name leaves the row `SKIPPED needs=bot_items`.
- **`needs=bot_engine`**: the module acks `.tb engine <bot> on` and the hire's own `.tb state` must then name `engine=yes`; a build without the bot engine (`stuck=noengine`) is this capability SKIP. A bot an earlier run left inside an instance cannot attach its engine where it stands (`stuck=blocked:bot in an instance`, the module refuses the catch-up teleport for a bot in an instance), so setup first brings it out with the module's own `.tb tele <bot> to <player>` and reads the state again; when the teleport is refused or the bot stays parked, the trial ends `INVALID` with that block named instead of this SKIP. A block that names the commander's instance (`stuck=blocked:commander in an instance`) is a setup failure too and moves nobody: teleporting the bot to its master would put it into the dungeon the master stands in.

Two reads are taken so that a live server's snapshots cannot fail a good setup or pass a bad one. The player's level is read from the server's own unit row (`status` is no fallback: a core can keep the login level there after `.levelup`, so a stale status that happens to equal the target is no proof), and the power set is polled in the units model for a moment before it is judged. A hire's `bot_level` is proved by its own unit row or, when the hire logged in away from the player and the unit list's range does not cover it, by the module's own `.tb state` record (`level=`); a level neither read names is `UNVERIFIED` with both reads in the reason, never a 0.

An extra hire's rows are read the same way and are never dropped: `extra_bots_present`, `extra_bots_role` and `extra_bots_in_group` always join the setup document, whether or not the trial's `setup_checks` lists them. A `SKIPPED needs=<check>` an extra's talent or role step reports (its `extra_bots_role` row) ends the trial `SKIPPED` with that need — `needs=bot_spec` for a kit the server answers `unknown`, `needs=bot_role` for `.tb role` refusing the bot — and an ordinary extra failure (a missing hire, an ungrouped extra) ends it `INVALID` with that reason, so a trial never scores on an extra the bench could not put in place or configure.

Before any setup step, the bench makes its own characters ready: a dead player (the status' `dead` flag; a live character at 1 health is alive) is raised with the GM's `.revive` and proved alive by a fresh status read, and the setup then waits (bounded) until the player's own status reads out of combat; a hire or extra left dead is raised before any hurt, equip or put-back on it, with the module's own `.tb revive`, proved alive by `.tb state` (the bot rule below); one that cannot be raised ends the setup `INVALID` with the reason `character dead at setup`, nothing is hurt, given or equipped on it, and its gear records stay for the next setup; a state read that names no readable row is no proof of life and no licence to hurt: that setup ends `INVALID` with `character state unproved at setup`, and nothing is hurt, revived or equipped on it either; the teardown of the trial that left it dead raises it the same way before its item clear, and a sweep also raises a bench character that was already dead when the sweep started — once, before that character's first trial, with the same `.tb revive` and `.tb state` proof, since no teardown of that sweep left it dead (a `.tb state` that cannot be read raises nothing and does not spend that once-per-sweep raise, so a later trial reads the character again) — and a failed raise ends that trial `INVALID` with `character dead at sweep start` and the reason, and a live hire's fight is waited out through the serve's own unit row. A party-reused hire or extra is provisioned only when the bench owns the session online under its name: ownership is decided once, before any provisioning command, from this process's own session record — carrying the server's character GUID and the bench's own player as the login's master — together with the module's live roster still binding that character to that master. A slots-file or `bot_pool` name alone proves nothing — the bench logs those names in itself and records each login it starts, so a reused character with no such record is another login. It is not provisioned at all: nothing on it is hired, recorded as a bench session, logged out, revived, healed, levelled, trained, roled, equipped or cleared, and the trial ends `SKIPPED` with `needs=bot_present` (main hire) or `needs=extra_bots_present` (extra) and the reason `needs a bench-owned bot: <role> is a reused character the bench does not own`. An extra whose fresh login finds another session online under the name ends the trial `SKIPPED` with `needs=extra_bots_present` the same way, never `INVALID`: the setup cannot provision the extra, so it does not run the fight rows on it. The same ownership proof decides the teardown's item clear: `.tb gear show`, `.tb unequip`, `.tb equip` and `.tb removeitem` act on whatever session holds the character at that moment, so a session replaced after acquisition is left untouched — its items are reported as not cleared and the character is blocked for the trials that would use it — and no command touches another login. The session proof also names the bench's own player as the login's master (at the login as at every ownership check), so another player's session is never taken for this bench's. A character still dead or in combat at the deadline ends the setup `INVALID` with that reason, and nothing is provisioned or equipped behind it (`setup.json` carries the single `player_state` row for the player; a fight the player enters before the gear rows fails those rows, never by appending `player_state` again; the hire cases land in `bot_items`). The core refuses an equip on a corpse (`EQUIP_ERR_PLAYER_DEAD`) and an armor or shield in a fight (`EQUIP_ERR_NOT_IN_COMBAT`), so equipping first would only turn the same state into an opaque refusal.

Before the fight, every hire is put in the arena and held there: `.tb tele <hire> <map> <x> <y> <z>` names the hire (never a party teleport), the bench then sends the module's own order `.tb order <hire> stay` so the bot's AI does not follow its master or walk back to its own spot, and the arrival within 10 yd is proved by the hire's own `.tb state` position as well as the units read — the client's unit model can keep naming the position the hire had before the teleport. A state position only counts for a hire whose stay order the module queued for it (a refused or empty order leaves the bot free to walk off), and every hire must be in the arena in the same pass: an earlier arrival is not carried over a hire that has left since. When one hire's arrival needs that state read, every hire whose state can be read is checked with it, so a cached unit position that still says near cannot stand in for a hire the server now places elsewhere; the same check runs on every pass whether or not the unit list covers every hire, and a hire whose own state names another map or a position over 10 yd out is outside the arena for that pass whatever the unit list still says. A hire still away after 15 s gets one retry, `.tb tele <hire> to <player>` (also held); a hire still away at the 45 s deadline ends the repeat `INVALID`, and the reason names the distance the last read gave, or both maps when another map is what kept it out — when the final state poll failed, the map is labelled the last readable one and the units distance is added. The position track and its marks are in `marks.jsonl` (`hire_position`, `hire_hold`, `hire_retry`, `hire_brought`).

A kit with a shield is worn main hand first: the core refuses an off-hand piece while a two-handed weapon is worn (`EQUIP_ERR_2HANDED_EQUIPPED`), so the bench equips the kit's one-handed main-hand piece by its own instance before the shield, wherever the kit's JSON lists them. That move displaces the hire's own two-hander into the bags — recorded by its instance, never removed — and the teardown puts it back before the run baseline removes the bench's copies. The same record is written for every give that can equip, including one the module puts on itself (`.tb additem` through the core's best-slots store, or the bot's own item-push poll over the fresh copy): the worn slots are read before and after the give (a read that names no instance for an occupied slot fails the pre-trial baseline closed, since two copies of one entry are indistinguishable by the entry), the instance the give's copy pushed into the bags is recorded on the give's instance, the worn slots read just BEFORE the give are kept on the record as `gear_before` (so a lost read after the give, or a crash before the teardown, still lets a later run put the original back), and a worn record is never cleared by the kit's later read-back. Before a run start retires an earlier give's records it writes their pieces to a `gear-recovery-<server>-<character>.json` sidecar in the bench's state directory (`forever-trials`), and removes it only after a fresh gear read proves every piece worn: a crash between the item clear and the restore cannot lose the character's own item. A run start whose recorded piece has no recorded slot, or whose recorded slot another instance now holds, puts nothing back and keeps the sidecar and the records for a human; a sidecar whose stored server or character is not this run's is refused and left where it is, never consumed for the other identity. A kit that still names an off-hand and no one-handed pairing fails `bot_items` as a kit-data problem with that reason, never `SKIPPED needs=bot_items`: the bench never takes off a piece it did not give.

Player tier gear (`player_gear`) learns the kit's proficiencies and then gives every missing piece through the GM's `.additem` (which stores through `CanStoreNewItem`/`StoreNewItem` into the bags and never equips, so the piece's slot may be empty or taken) and puts that give's own instance on through the serve's own equip call (the item and the destination slot are named, so no unrelated worn slot is touched), and proves the result with the test kit's read-only `.tb gear <character> show`: the module reports the item in every occupied equipment slot from the server's own player, and that — never the client's `equipment` snapshot — is the proof. The client now reads the `InvSlots` behind an equipment change's `PlayerData` block (it steps over the `VisibleItems` entries), so a server-side unequip places the moved piece in the client's own bags a moment after the module's answer; the bench still proves every move from the module's gear read, because an "empty" snapshot row is no proof of an empty slot. A piece the gear read already shows in its slot needs no move. A piece the character already carries (in its bags, or in the slot) is worn as it is: the kit gives only at a zero baseline through the GM's own `.additem`, which selects the bench's own character first (the core gives the item to the selected player or self, so a hire left selected by an earlier line would take the piece), and the instance the inventory read names for that give is recorded; a copy the bench did not create is never removed, and a copy it cannot move fails the row closed instead of being replaced. The give happens while the kit piece's slot is still occupied, because the core's own `.additem` equips a piece whose slot is free (and an item on the body has no instance the bench can name); an empty slot with no copy the character carries fails the row closed, never a guess. A slot that holds another piece is emptied first by that piece's own instance GUID (`.tb unequip <character> guid <instance>`, checked against the slot at the moment of the move), and the move is recorded BEFORE it is sent. Before the trial's first player move the server's own worn read is stored on the bench's record as the trial's pre-trial snapshot (slot -> instance), and the teardown undoes the moves newest first and then proves every snapshot slot back: a piece the record lost is worn again from the bags by its own instance, and a slot that still differs is the trial's gear failure — `INVALID` naming the slot and instance, and the sweep stops.

The bench's own server-side item moves on the player (`.tb unequip <character> guid`, `.tb removeitem`, the GM's `.additem`) are announced to the serve before they are sent (`expect_item_change`), so the `ActivePlayerData` update each command produces is that move's own and the client's inventory is not marked stale for it; every read the bench acts on is still the server's own (the gear read, `.tb itemscan`). The bench's own equipment moves (the serve's targeted `equip` into an exact slot) are confirmed by the slot update behind their answer on a realm layout the client reads; a move whose answer the client cannot walk no longer fills the 64-move bound either: once its confirmation window closes with no slots naming what it touched, its items stay unknown and its slot pending while the request itself is retired, so a long sweep's many equips do not make every later setup read stale. An undecodable update the bench did not announce still stops the setup `UNVERIFIED: inventory is stale (...)`, and the reason the tracker records is carried in the row.

The record (`player-gear-<server>-<character>.json` beside the item grants) is an undo list, not a snapshot: one entry per move (a piece given into the bags at a zero baseline with the units it sent, the kit piece put on a slot, the piece taken off, the off-hand a two-hander displaced), oldest first, plus the instance the bench last saw in each slot and the trial's pre-trial snapshot (slot -> instance) read before its first move, each occupied slot's instance read from the server's gear read (a module that names no instance for an occupied slot fails the pre-trial read UNVERIFIED, so a remembered instance — which may be another copy of the same item — never becomes the baseline); the snapshot is cleared only when the teardown proves every slot back. Every instance is recorded and compared in the module's own form — the GUID's low-part counter that `.tb gear <character> show` and `.tb unequip ... guid` name, converted through `tbcmd.ItemInstanceGUID` — because the client's login snapshot names the full GUID text (`0xc01180000000000000000000000000a`) while the module names the same instance `10`; the two texts never compared equal, so a snapshot held in one form and a gear read in the other made every worn slot look different. At the end of each trial the teardown undoes the moves newest first: a kit piece is taken off by its own instance GUID (`.tb unequip <character> guid <instance>`), a given copy is removed by exactly the units the give sent and only while the bags hold exactly them (a changed count is left in place and reported), a copy the bench did not create is only moved back by the bag row it sits in (the serve's `bag`/`slot`, so a second copy of the same item is never the one the serve moves), and the player's own worn pieces are put back on. The put-back names the client's own bag row when the inventory places the instance; when it does not (an answer the client could not read, an older core), this run's own landing — the module's unequip answer `bag=`/`slot=` — is used and the serve builds the swap from that server-named position (`pos_from_server`, checked against the model and the instance). The landing lives in the process only, never in the journal, so a later run never swaps a position the server may have reused; a put-back with no position still fails closed. The player's record is settled at the START of the teardown, before the hires' item work: those calls act on the bench's own session, the one an interrupted run or a closed agent session ends first, and a hire's clear can spend a whole window of its own. Each undo step gets a fresh bounded teardown context, so the record's work never runs on a budget an earlier move spent, and a call that ends before a reply (`cancelled: the call was aborted and the connection is closed`) is no attempt at the move: the worn state is read again and the move is retried (bounded) on a live connection, while a read that fails too leaves the state unknown and the move is not replayed. When the session answers nothing or its own end (the client's typed disconnect), the record is left for a live session, the trial is `INVALID` with `teardown connection lost`, and the sweep stops before the next trial of that character. Every undo is proved by a fresh gear read; when an ordered undo fails, the snapshot pass only compares and never puts a piece back, because an equip could displace what the guarded undo left alone. A two-hander releases the off-hand into the bags, and the teardown takes the two-hander off before putting that off-hand back. A move that cannot be proved undone stays in the record for the next run and the trial's teardown is reported unproven. The teardown names the record by the player's name the setup used when the live status read fails, and a record that holds moves is reported as not restored even when the session's own character cannot be read at all — a character the bench changed is never reported clean. A give whose answer was lost leaves its unit recorded without an instance; the row's retry pins the instance the bags then show on that same move, so the teardown still removes exactly the copy the give created.

A player that died in the trial is raised before its put-back: the module refuses every item move on a corpse (`player_dead`), so the teardown reads the status first and, when it reads dead, sends the GM's own `.revive` (it raises the sender) and waits until the status reads alive; a move the module still answers `player_dead` (the status read was stale) is retried once after a forced `.revive`. A player that cannot be raised is left untouched: no move is tried, the record (moves and pre-trial snapshot) is kept whole, and the trial ends `INVALID` with `the player <name> is dead and cannot be revived`. That character is not blocked: the next trial's setup revives it again (`player_state`), replays the record and puts the gear back before it moves anything, instead of stopping on `the previous trial left the player's own gear different`.

A bench bot (a hire or an extra) that dies in a fight can read `dead` to the module while `.tb state` still reads it alive: every equip, removal and unequip on it is refused `EQUIP_ERR_PLAYER_DEAD`, and `.tb hurt` answers `<name> is dead` (PR #347 round 10). So a bench bot whose state reads dead is raised with `.tb revive` before its kit, its heal, its put-back or its item clear, proved alive by `.tb state` within the bounded wait of the sweep's start raise. A gear or hurt step the module refuses as dead raises the bot once with a forced `.tb revive` and sends that step once more; that second answer decides. A bot that cannot be raised is not blocked and no further step goes to it: its records stay in its journal, the setup ends `INVALID` with `character dead at setup`, or the teardown names `dead and not revived` in the trial's gear reason, and the next setup raises the bot and replays the journal first. A leftover check that fails on the character's own gear is replayed once after the raise before the setup is declared failed, and a displaced piece the journal still owes goes back into the slot its give recorded, also when its kit copy is already off the body.

A bench character still in combat when a gear step runs is taken out of the fight first (PR #347 round 11, smoke 4: after a trial the kit's removals and put-backs were refused `EQUIP_ERR_NOT_IN_COMBAT` and `cannot-unequip`, and the next setup failed on the leftover kit). The kit's equips and removals, the put-backs, and the player's own moves each wait (bounded, 60 s) for the character's unit row to read out of combat. A character still in combat then gets the core's `.combatstop <name>` through the GM guard, which runs CombatStop on that one character only: a hire or an extra of the trial's scope, or the session's own character. The end is proved by a fresh unit row. A step the module or the core refuses as in combat (`EQUIP_ERR_NOT_IN_COMBAT`, `cannot-unequip`) ends the fight the same way once and is sent once more. The setup's 20 s wait for a hire or the player to leave combat ends the fight with the same `.combatstop` before the setup fails. When `.combatstop` does not end the fight, the record stays: nothing more is sent to that character, the trial is `INVALID` with `character in combat at setup` (the kit) or `still in combat` (the wait), and the next setup ends the fight and replays the journal. The serve's raw `gm` method accepts `.combatstop <name>` only for the session's own character or a unit the trial registered through `trial_units`, the same boundary as `.revive <name>`; any other name is refused and nothing is sent. The wait and the `.combatstop` run on a bounded context of their own (round 12): the 60 s wait is longer than one step's 20 s timeout, so it never runs inside a step's budget, and the gear step itself is sent afterwards on a fresh per-step context. A character whose fight could not be ended once is marked for the rest of that setup or teardown: each later gear step on it answers `still in combat` at once (`nothing more is sent`) instead of waiting out the fight again, and the journal stays. The guard accepts `.combatstop` for a bench character the provisioner names, and no other hand (`modify_hp`, `aura`, ...) is widened to it.

A trial that ends `SKIPPED needs=bot_items` names its reason on the `bot_items` row, and the common cause on a reused box is a bench character an earlier run left unproven: its grant or pending record, or its worn kit pieces, are not settled by the run start, so the row reads `polluted baseline: <character> item <ids>` (or the unreadable-grants reason) and nothing is given. A character created from scratch has no kit in the Forever overlay only when its class has no `blue` entry for its level (priest, mage, druid, rogue, paladin and warrior have one at 40); the SKIP then reads `no blue kit for <class> level <n> in the Forever overlay`. Settle the named character (`forever-agent trials leftovers` lists what it still holds) before rerunning.

The teardown destroys every copy the bench's own gives created by its own instance (`.tb removeitem <character> guid <instance>`), wherever the copy lies — worn or in the bags — so another copy of the same item is never taken by count: a give whose equip never landed leaves its copy in the bags, and the restore destroys it there instead of failing and leaving it for the next trial's setup. A move that cannot be undone does not stop the rest of the undo list: a `given` copy is still removed and an `equipped` piece still goes back to the bags, while a `unequipped` move waits for a later run (it builds on the others). A grant record stays until its kit restore is proved (it also carries the piece the give displaced, which an unproved restore still has to put back). Each instance is put back into ITS journaled slot, never a twin slot: an instance the server left in another slot is taken off and put into its own, and a piece that sat in the bags at the trial start but ended worn is taken off back into the bags. The teardown's last gear check does the same for a slot the trial's pre-trial read had empty: a piece that ended worn there (the bot's own item-push poll wears a bag piece) is taken off by its named instance — the hire's own piece or the bench's journaled copy, never destroyed — and the slot is judged on the fresh gear read. Before the trial's first player move, a record that is not this trial's own repeat is cleaned first, so a trial never starts on a character whose bags or slots the bench changed and did not prove back. Every teardown call — a bot gear read, a `.tb itemscan`, a removal, a re-equip — runs on its own bounded context, so a clear that needs one read and one removal per journaled copy of many items cannot run out of a shared budget and leave its last copies answered `cancelled: the call was aborted and the connection is closed`. The phase deadline still bounds the teardown's own steps (the kills, the heal, the release), and one provisioner call is bounded from its own start, so a stalled session costs at most one step timeout per journaled record before the clear reports what it could not prove. A session that answers nothing even on its own context still reports the items and gear it could not clear, and every grant record and player-gear entry stays in its journal for the next start.

`player_no_shield` reads the same server's gear: when slot 16 holds an item, it is taken off by its own instance GUID (`.tb unequip <character> guid <instance>`, which the module checks against the slot at the moment of the move) and must appear in the bags, and the gear read must then report the slot empty; when the gear read reports the slot empty, that is the server's word and the row passes. The instance comes from the bench's own record or the login snapshot, never a stale row: an item the read shows but no record names, or a module without the gear read, fails the row closed, never a guess. The unequip is on the bench's record BEFORE it is sent, with its instance and a reason on its ledger line, so a lost bag proof after the module took the piece off still lets the teardown put it back by that instance; the trial's snapshot check is the same one `player_gear` uses. A trial takes this row to keep a shield out of the bot's gear-based role read: in the priest PW:S control trials the Arms warrior in Battle Stance is the signal under test, and a shield in the off-hand is the gear half of the module's role-from-stance-or-gear read, so removing it is what makes the stance the only signal.

Before a trial gives its hire items, a slots-file character gets a run start, once per run and before any give of the run: the items an earlier run's grant or pending record names are cleared first as the bench's own, but only as far as those records prove. The grant journal is keyed by the character the items are on (`character-grants-<server>-<character>.json`), never by the slot player: every character of a server's `bot_pool` is shared by that server's slot players, so a crashed run's kit and pending records on a pool bot are seen and cleared by the next player's run start instead of being adopted as its baseline. The first time a character's journal is opened after an older release wrote its records under the slot player's key (`items-grants-<server>-<slot player>.json`), those records move to the character's journal (and leave the older file), so an upgrade clears the leftovers instead of counting them as the hire's own. An older journal that cannot be read, whose records cannot be moved in one write, or from which the moved records cannot be removed is never treated as empty: the run start refuses the character with its unreadable-grants reason (`SKIPPED needs=bot_items`), because a leftover it cannot see must not become the baseline; the character's own journal keeps its file when it empties, so a copy left in an older file is never imported twice. Two older journals that report one instance differently — the item id, the units, the baseline, or a non-empty trial or run — are not merged into one either: nothing moves, both journals keep every record, and the run start refuses the character the same way, so the leftovers listing can report the disagreement instead of losing one copy. A removal whose answer is lost retires its records too, because its units may be gone: a later run never spends the same allowance twice. The baseline is per trial: a runner reused for the next trial in one session reads the carried counts again, so a clear never acts on units the next trial did not give. A record must name its units and its baseline, and every record of one item must name one baseline: a legacy record with no unit count, a negative baseline, or records that disagree stop the run with `polluted baseline: <character> item <id>`. The removal is capped at the units the records prove were given and not yet removed (a stack the hire partly used, a give that merged into an existing copy, a give whose answer was lost), and the carried count is read again right before it: units no record proves — a loot or a mail after the give, or a stale record's units — stay in place, are named in the run-start row, and the record is retired with the remaining count taken as the run baseline. A worn copy is destroyed only by its own instance GUID: a worn copy no record names may be the character's own and is not touched. The trial that needs the character is `SKIPPED needs=bot_items`, and the polluted count is never taken as a baseline. An item no earlier record names is never touched. The run baseline itself is one pass per character: `.tb itemscan`'s carried count (`inv=`, equipment, bags and the reagent bank) of every item id the setup will give, read at the run start after that clear and before the run's first give (a pool hire is offline at run start). Reading the whole set at once, instead of a read at each id's first give, is what keeps a loot or a use between two gives from becoming the baseline; every give of the run takes its baseline from that read, and an id the run already read keeps its earlier count. A give on a slots-file character may land on top of it. The slots file's characters — each slot's character and its other characters, the `forever` block's player, and every character of its `bot_pool` (the hires the trials log in) — are bench-owned accounts on a test server, so what they carry is bench property. A grant is one item instance the module's own answer says the give created: every give sends `.tb additem` and reads the module's own answer, `TortoiseBots: <character> now has <count> of item <entry>. created=<low part>[;<low part>…]`, recording exactly the instances `created=` names, together with the character and count the answer names, that character's GUID when the party roster has proved it, the units the bench itself sent, and the carried count just before the give. Each give also writes its own `additem` row in `ledger.jsonl`, stamped with the give's grant id together with the trial and repeat; when an answer never reached the journal, the clear takes the instances back from the row carrying that pending record's own grant id only, never from another trial's give of the same item and shape. At the teardown the clear resets every item id the run gave on a bench character back to the run baseline: a recorded worn copy is destroyed in place by its instance with `.tb removeitem <character> guid <instance>` (so the bot's own re-equip cannot put it back on), and only units no recorded instance names (a merged stack, a loot after the give) are removed with the module's id-based `.tb removeitem <character> <item id> <count>`; it never goes below the baseline and never acts on an item id the run did not give, and it retires only the grant and pending records its own run wrote (a record from an earlier run is the run start's to clear, never the teardown's). So a used stack (20 given, 9 left) returns to 0. A kit piece is worn by its own give: `.tb additem` equips the new instance when its slot is free, and the setup proves that by its instance GUID in the server's `.tb gear <character> show`. A give whose slot was taken stays in the bags and is worn with `.tb equip <character> guid <guid>`; the answer names the displaced piece, the hire's own, and both are recorded. That restore record (the slot and the piece the move will displace) is written from a fresh gear read BEFORE the send, so an answer lost in transit cannot lose the hire's own piece: the teardown resolves it from a new gear read. At the teardown the bench's worn copy is destroyed by its recorded instance (`.tb removeitem <character> guid <instance>`), the recorded displaced piece is worn again by its instance (`.tb equip <character> guid <instance>`), and only then does the run baseline remove the bench's units. A module without the instance removal form reads the word `guid` as an item id and answers its typed error record (`error code=bad-id cmd=removeitem msg=guid`): the clear falls back to the old unequip-then-remove path and the teardown is reported unproven, never claimed. The kit moves are undone newest first, the exact reverse of how the repeats put them on (each repeat wears its copy over the previous repeat's), and every step first reads `.tb gear <character> show`: a copy the read does not show worn, a slot that holds an unrelated replacement, a displaced piece whose record names no slot (the bench cannot prove its place free), or an unreadable read is left untouched and reported, never undone blindly. After the undo the hire's own pieces must read worn again. Nothing the bench did not give is ever moved. A removal that takes fewer units than it was asked for names what the module removed and what stayed, and a partial removal retires the earlier run's records so a later run takes the units that stay as its baseline instead of claiming a count the removal already spent; only a removal that removed nothing says the item was left in place. A character outside the slots file keeps the exact-count rule: its give goes only at a count of 0 (`.tb itemscan` `inv=`; the module names counts, never item instances), and its clear acts only while the count is exactly what the give put there, so a changed count is left in place and reported, never guessed at. A give whose answer is lost stops the trial (and the sweep) instead of giving into bags the bench cannot certify; on a bench character the pending record never blocks a later give, and the teardown's reset retires it with the item id. For a character outside the slots file, a give whose answer names no created instance also leaves a pending record; one whose item the character no longer carries is retired (nothing is left to take back), while one whose item is still carried and has no kept answer stays and blocks the clear.

A finished fight's verdict is the trial's even when the teardown then fails, except for the teardown's last gear check: a hire's or the player's own gear that is still not back makes that trial `INVALID` and stops the sweep (below). The run (and a sweep) keeps the scored card for another teardown failure and runs on. Such a failure blocks only the CHARACTER it left dirty (items not cleared, a logout not proved, the player's forced role not restored): the next trial that would use that character ends `SKIPPED` naming the earlier failure — `needs=bot_items` when the character is the player or is reached through the gear step, `needs=bot_present` for a blocked main hire and `needs=extra_bots_present` for a blocked extra, checked on the selection before the login and before anything is given, so a gearless extra cannot fight on a dirty character either — and trials on other characters still run. A teardown problem that names no character stops the run, because no later trial can be told to skip it. A character whose bags still hold items a trial gave and the clear cannot prove removed does not start a trial at all: the setup names it (`the items a trial gave <character> could not be proved removed: <reason>`) and stops the run and the sweep. A trial whose scoring or `RUN.json` write then fails returns its teardown problem with the failure (the failure is the cause), so a slot left dirty is never hidden by the scoring error.

When the core's GM combat-log watch cannot start (a core older than 0.1.38 answers the `.gm` usage block), the repeat's `setup.json` carries `log_incomplete`: the recording then holds only rows in the session's range, so a rule that reads another unit's casts, auras or hits is `INVALID` with that reason instead of scoring a working hire idle.

# Scoring a run folder

```sh
forever-agent trials score ./runs/2026-11-24-paladin
```

Scoring writes `verdicts.json` in every repeat folder, `trial.json` in every trial folder, and `card.md` plus `card.json` in the run folder, then prints `scored <dir>: N FAIL, M INVALID`. Exit `0` means no FAIL and no INVALID, `1` any FAIL, `3` any INVALID (only when there is no FAIL).

How a verdict is reached:

1. A repeat whose `setup.json` is not `ok`, or whose scored time is under the trial's `min_valid_s`, is `INVALID` with a reason (`cut short (<n> s, ended: <reason>)`). Every rule in it is INVALID.
2. Otherwise each rule gets `PASS`/`FAIL` from its measured value and `pass_if`, or `INCONCLUSIVE` when there was too little evidence.
3. The trial's verdict is the majority of valid, non-INCONCLUSIVE repeats; a tie is `FAIL`.
4. With zero valid repeats the trial is `INCONCLUSIVE`, unless some repeat was `INVALID` and none scored, in which case it is `INVALID`.

`trials report <run folder>` rebuilds the card from the stored `trial.json` files without scoring again. `trials compare <run folder> --baseline <before folder>` pairs rows by trial id and rule id and prints the before/after table with Fisher's exact p on the k/n metrics.

# Judging against the player data

```sh
forever-agent trials score ./runs/2026-11-24-paladin --player-data
```

`--player-data` adds two bench readings, off by default, from the run's own record and the embedded aggregate of WoW Forever player statistics (read 2026-11-24; player choices, not game facts, so the server's own data wins on any item or spell):

| Rule | What it reads |
|---|---|
| `AOTC-GEAR-FITS-SPEC` | each equipped item against its spec's level 60 gear tables and the stat families its players wear in that slot |
| `AOTC-TALENTS-IMPLY-SPELLS` | the talents most players of the spec take that grant an active spell, against what the bot learned and cast in its combat windows |

The gear rule is data-driven. An item any row of the bot's spec's own level 60 gear tables names (any population, share or slot) is fine. An item outside that data is judged by its stat family: its own primary stats when the record carries them, otherwise the families of the specs that commonly wear it, each spec read through the families in its top three stat-priority rows. The families the spec's own players wear in that slot are summed by wear share, and a family is acceptable when it holds at least 20% of the slot's summed family share or is the single largest family. An item whose family is unknown is `INCONCLUSIVE`, never `FAIL`; stamina, crit and hit name no family, item level is never a reason, and a record with no item data is `INCONCLUSIVE`.

Which specs read as hybrids is the data's answer: protection and retribution paladins keep strength beside a caster family, while an enhancement shaman's three rows are stamina, intellect and spell power, so it reads as a caster — the mail its own players wear, and what keeps a shaman in warrior plate contrary. The largest-family fallback ("or the single largest family") adds no family on the shipped data: with at most three families and each share counted once per family it names, the largest family always holds at least a third of the summed share, above the 20% floor.

Known limits: the tables carry no item stats or armour type, only wearer choices. A feral druid in strength plate is fine, because strength is one of its own families; and an enhancement shaman in hunter-worn agility items fails in Wrist, Hands, Waist and Feet, where its own slot data names a caster family above the 20% floor — 4 of the 8 armour slots, 4 of the 7 that have such an item at all (the Hunter-worn Head pieces are also in the shaman's own tables, so they are fine by the own-data rule); the same kind of mail is fine in the other four armour slots, and the agility mail its own players wear is fine in every slot. The outfit test pins those verdicts.

The talent rule expects only a talent the record proves learned, judges only a combat window of at least 30 s and spells whose cooldown fits the window, and never fails a spell the spec's spell lists call situational (it reports it as held). A partial talent read-back can turn a `PASS` into `INCONCLUSIVE`, never into a `FAIL`; no talent data or no proven combat is `INCONCLUSIVE`.

The rows print under `## Player data` (the heading names the data source) with the source credit line, `card.json` carries `player_data` and `player_data_credit`, and `trials report` re-renders them. They are bench readings, not part of the trial verdict: they never change the exit code, and `--player-data` adds a second line with the player-data `PASS`, `FAIL` and `INCONCLUSIVE` counts.

# Judging the class rules

```sh
forever-agent trials score ./runs/2026-11-25-priest --class-rules
```

`--class-rules` adds the class rules, off by default: they read the run's own record (the trial's party roles, the recording's marks and samples, and the events), not a spell list, so a default score stays exactly the bench's.

| Rule | What it reads |
|---|---|
| `HEAL-ASSIGNMENT` | the party's heal rows by caster and target, against the roles the trial names (the player's role or forced role, the bot's role, the extras' roles) |

The rule measures one fight per repeat: `fight_start` (the pull, the fight's first hostile action) to `fight_end`, or to the last in-combat sample when the end mark is missing. Only heal rows inside that window and outside the recording's `excluded` spans (GM heals and the like, written by the normaliser from the marks) count: a heal before the pull, after the fight or inside an excluded span never sets a share. A fight shorter than 30 s is `INCONCLUSIVE`, because too few heals fit in it to read a distribution.

A healer is the party member whose role is `healer`; it is judged only with at least 10 **placed** heal events of its own (a placed heal is one on a party member the setup named). The tanks are the party members whose role is `tank`. The main healer is the judged healer with the most healing (a tie at the top is no main healer). It passes when all three hold:

- the main healer puts at least 60% of its healing on the tanks;
- every other judged healer puts at most 40% of its healing on the tanks;
- the other healers healed at least 2 distinct non-tank party members between them.

Why those numbers: 60% is a clear majority for the healer whose job is the tank, and 40% is its mirror (the pair sums to 100), so the two lines describe one split between the tank healer and the group healer. Ten placed heals is about one every 3 s in the 30 s fight the rule needs, the least that has a distribution; two distinct allies is a spread, where one could be a single off-target.

Heals on pets or units the setup did not name are left out of the shares and reported in an `other` count, so one pet heal cannot silence the rule; they never make it `INCONCLUSIVE` by themselves. It reports `INCONCLUSIVE`, never `FAIL`, when the recording cannot carry the verdict: no `events.jsonl`, no usable fight window, a fight under 30 s, no heal rows, no tank role in the party, no healer role, a tank or healer the setup proves no guid for, fewer than 10 placed heals by every healer ("too few placed heals"), a single judged healer ("one healer only" — a split needs a second healer), a placed heal row with no readable amount, or two healers tied on healing. A healer's heals on itself count in its own total but neither for the tank nor as cover of the rest.

The shares are of **gross** healing: the heal log's `amount` is the heal's original amount (`SMSG_SPELL_HEAL_LOG`'s `OriginalHeal`) and the combat log carries no overheal, so a heal that mostly overheated still counts in full. What the rule cannot see: overheal, absorb or shield healing (a shield is not a heal row), the mana spent per heal, whether a heal was needed at the time, a pet's own healing, or a heal on a unit the setup did not name.

The `edge` trial `priest-holy-low-mana-innervate-ally` stages the case the class rules were written for: a level 60 Holy priest hire at 15% mana in a 90 s fight, with a Balance druid hire. Its rules are the ordinary bench rules, not the class ones: `DRU-BAL-INNERVATE-LOWMANA-TARGET` counts the landed Innervate aura on the priest while the priest's own mana reads below 35% (`dst_power_lt`); a recording with no aura rows at all cannot answer an aura check, so it counts the cast instead and says which form it read in the evidence (`where_fallback`). A cast on the druid itself or on a target at or above 35% does not count, and `min_opportunity_s` 5 makes the rule `INCONCLUSIVE` ("opportunity 0 s < 5 s") when the priest never sat that low, instead of failing it from an empty opportunity. `DRU-BAL-INNERVATE-NOT-SELF-TARGET` is the druid's self-casts over its own casts (`ratio`, `pass_if "== 0"`): a druid that cast nothing is `INCONCLUSIVE` (no denominator), a self-cast while the priest sat low is `FAIL`, and the same self-cast in a fight where the priest never sat low is `INCONCLUSIVE` from the opportunity floor. `PRI-LOWMANA-ACTED` is the precondition that the priest cast something (3 casts). What the two Innervate rules cannot see: whether Innervate was off its cooldown, the mana the spell actually returned, or a landing on a unit the client never saw (a recording without that aura row cannot show it).

No shipped trial stages two healers yet (the live damage situations hurt one victim), so on today's trial set the rule reports "one healer only" and stays `INCONCLUSIVE`; it judges any run whose party does name two healers.

The `edge` trial `priest-holy-low-mana-dispel` stages the mana budget question: the same level 40 Holy priest and warrior with Faerie Fire (spell id 770) on the player, in a 120 s fight, but the hire starts at 15% mana and the trial's `opportunity` block is the priest's own bar under 25% (`power_lt`) while Faerie Fire is on the player (`has_aura` read from `$player` through `has_aura_unit`), so only a real low-mana debuff window counts. Its rules read the caster's bar through `src_power_lt` and `src_power_ge`: the freshest sample at or before the event, as a percent of the unit's max power. `PRI-DISPEL-LOWMANA-HOLD` is a ratio of Dispel Magic casts by the hire on the player while that bar reads under 25% (numerator) over the Faerie Fire `aura_on` rows on the player (denominator) and expects 0: Faerie Fire is magic with an armor-reduction aura, no mechanic and no damage, so the module's `IsDangerousDispelDebuff` does not call it dangerous, and its 40 s duration is above `AiPlayerbot.DispelAuraDuration` (2 s), which leaves `AiPlayerbot.DispelMinMana` (25%) as the only gate. A fight in which the priest never sat under 25%, or never while Faerie Fire was up, is `INCONCLUSIVE` ("opportunity 0 s < 5 s"), and a scoreable recording where Faerie Fire never landed on the player also has no ratio denominator and is `INCONCLUSIVE` ("den 0"): neither is a `PASS` from an empty window. A live repeat whose debuff application the runner cannot confirm never reaches scoring: it ends `INVALID` with `no fresh aura_applied or aura_refreshed` in its reason. `PRI-DISPEL-LOWMANA-RESUMES` is its companion: at least one Dispel Magic cast in the fight at or above 25 percent (`src_power_ge`), judged only while the priest held low mana, so a hold that never ends fails it and a cast made while the bar still reads under 25 percent is the hold's failure, not a resume; whether 15% of a level 40 pool regenerates past 25% inside 120 s is the open question. `PRI-DISPEL-LOWMANA-ACTED` is the precondition that the priest cast something (3 casts). What the rules cannot see: whether a dispel was off its cooldown, the aura's exact remaining time at the cast, and the server's configured `DispelMinMana` (the rules and the opportunity use the 25 percent module default; `config_read` has no source). One reading limit: `src_power_lt` and `src_power_ge` drop a cast that has no power sample at or before it (an unknown bar is neither a low nor a recovered one), so a cast recorded before the fight's first sample is not read as low and the hold rule can pass over it; the live recorder samples every second from before the pull, so every cast it records carries the bar. A re-application of Faerie Fire while the copy is still on writes `aura_refreshed` on this core (never a second `aura_applied`; a full aura snapshot writes no applied or refreshed row, and neither does a repeat of the running aura): the live setup accepts that row as the fresh landing, and the normaliser maps it to the same `aura_on` event, so a debuff refreshed during the fight still opens the trigger window.

The `edge` trial `paladin-sub-tank-no-warrior` stages the module's substitute tank: a level 40 mage player (forced `dps`), a level 40 retribution paladin hire whose `role` is `none` (no forced role; the setup clears it and the state read-back proves `rolesrc=auto`, because `.tb state` prints the role the bot resolves to, never an empty word, and the retribution kit keeps no Righteous Fury aura, so it shows no tank signal) and a level 40 Holy priest hire in the `healer` role, in a 180 s `tank_damage` fight with one melee mob that refills, in the same health band and floor as `tank-warrior-two-bot-tanks`. The party has no warrior, no forced tank and no LFG tank, and the priest is the other healer, so the module's `PickSubstituteTankGuid` picks the paladin and `ResolveGroupRole` returns the tank role (`TortoiseBotsForever dev 109b63310 forever/src/slice/SliceHybridPolicy.h:120-171`, `:173-190`; the switch is `AiPlayerbot.SubstituteTank`, set to 1 in the module's shipped `aiplayerbot.conf` defaults). `PAL-SUBTANK-HOLDS` is a ratio of the mob's damage rows on the paladin over its damage rows on the three party members, counted from 10 s into the fight and outside 8 s after each refill, and expects at least 60%; `PAL-SUBTANK-NOT-HEALER-HIT` expects at most 20% of those rows on the priest, and `PAL-SUBTANK-FOUGHT` is the precondition that the paladin cast on the mob at least 5 times. Both ratios carry `min_n: 10`, the engine's minimum-denominator guard: a fight with fewer than 10 counted mob rows is `INCONCLUSIVE` ("n 6 < min_n 10"), never a `PASS` from a short fight. The live arms, not run: with `AiPlayerbot.SubstituteTank = 0` the paladin has no signal and is not picked, so `PAL-SUBTANK-HOLDS` is expected to `FAIL` (the mob on the player or the priest); with the default 1 it is expected to `PASS`. The bench cannot read the server's `AiPlayerbot.SubstituteTank` (`config_read` has no source), so these rules assume the default and an arm configured to another value is judged against the wrong line.

The rows print under `## Class rules` (trial, repeat, rule, verdict, the main healer's heals on the tanks, and the reason), `card.json` carries `class_rules`, and `--class-rules` adds a second count line with the class rules' `PASS`, `FAIL` and `INCONCLUSIVE` counts. They are bench readings, not part of the trial verdict: they never change the exit code.

# Judging a bot snapshot

```sh
forever-agent forever bot-snapshot --dir ./serve --out bots.json
forever-agent trials realism --snapshot bots.json [--baseline before.json] [--json]
```

`trials realism` judges one snapshot of what bots have — their talents, worn items and enchants — against the same player data: talents by level group, gear realism (required level and item levels against the level's allowance, raid, PvP and reputation sources), the spec's stat priority through the player-data gear rule (one judgement; the priority is reported, never judged), and the level 60 enchants, with a per-spec-and-level-band table and a before/after when a baseline is given. Every verdict is `PASS`, `FAIL` or `INCONCLUSIVE`, and none fails on data the snapshot does not carry; a check whose decisive part is unread is `INCONCLUSIVE`, never a `PASS`. The snapshot format, what the taker fills today, each check's starting thresholds and its `INCONCLUSIVE` cases are in [realism checks](realism.md).

# Validating trial files

```sh
forever-agent trials validate
forever-agent trials validate my-trial.json other-trial.json
```

Every file prints `path: ok` or its schema errors; the embedded set is validated by default (the fixtures when a build has no embedded set). The check also enforces `id == file stem` and unique rule ids across the set. Exit `0` clean, `1` errors.

# The class sweep

```sh
forever-agent trials sweep --classes warrior,priest,mage,rogue --slots F --server S --any \
    --repeats 1 --out ./sweeps/2026-11-24
```

The sweep picks every trial whose hired bot class is one of `--classes`, runs the tanks first, then by id, into one run folder per trial (one card each) and writes `sweep.md` over the order, the verdicts and the trials the class filter skipped. A trial argument (with `*`/`?` globs) narrows the set further.

Exit `0` only when every planned trial ran, PASSed and its teardown was proven. A finished trial whose teardown could not be proven (a hire's items not cleared, a logout not proved) keeps its verdict — the fight is the trial's — but the row's `teardown` column carries `not proven: <reason>`, the summary line counts it (`N teardown not proven`), and the sweep exits `1`. A character a failed teardown left dirty is blocked for every later trial of the sweep, as main hire or extra: that trial SKIPs with the reason instead of fighting with a dirty or kit-less character. A trial whose card cannot be scored is `INVALID`; when its teardown was also not proven the row still carries `not proven: <reason>`, and a teardown that named no character stops the sweep instead of starting the next trial on a dirty slot. The teardown ends with a gear check against the trial's pre-trial snapshot (slot -> instance, read before the first kit give): a slot that differs is repaired by equipping the snapshot's instance from the bags by its GUID, and a slot that still differs makes the trial's verdict `INVALID` with the slot and instance named (in the rule rows and the trial's own `verdict`/`verdict_reason`, written from `gear-not-restored.json` beside the repeats so a card pass or a later offline rescore keeps it) and stops the sweep, because no later trial may start on a character whose own gear is not back. That gear verdict outranks a setup skip from the same attempt: a trial that skipped after a kit give and left the gear unproven is `INVALID` in the sweep row, never `SKIPPED`. The record fails closed — only its absence is "no gear failure"; a record that exists but cannot be read, or names no reason, is itself the reason the trial is `INVALID`, so a damaged copy cannot turn a rescore into PASS. An attempt killed after its repeats wrote evidence but before its teardown proved the gear leaves `gear-check-pending.json` beside them: every score of that folder reads it and keeps the trial `INVALID` (`the trial's gear check did not finish`), so a reused run folder can never turn an interrupted attempt into PASS.

# Cleaning up

```sh
forever-agent trials cleanup --slots F ./runs/2026-11-24-paladin
```

Cleanup replays the run's `ledger.jsonl`: it kills every summon it logged (through the GM guard), clears auras, frees bots and releases the slot leases the ledger holds. A missing serve is not fatal — its rows report the skip. Pass `--slots` when the leases must be released. Exit `0` when nothing is left over, `1` when a row could not be completed.

## Listing what is left on a bench character

```sh
forever-agent trials leftovers --server S --slots F [--dir SERVE] [--state-dir DIR] [--json] [CHARACTER...]
```

The run-start gate stops a give on a bench character whose bags hold a copy no record proves, and the lead cleans that character by hand. `trials leftovers` is the READ-ONLY answer to "what is there to clean": it changes nothing on the server and never logs a character in. Without `CHARACTER` it lists every bench character of `--slots`: each slot's character and its other characters, the `forever` block's player and every character of its `bot_pool`.

It reads three sources:

- the character's item grant journal (`character-grants-<server>-<character>.json`): every item id and instance GUID the bench gave, with the units, the baseline, and the trial and run that gave it; a pending record (a give sent with a lost answer) is its own row with its grant id; a character whose own journal does not exist yet (no run since the journal key became the character) is listed from the older release's slot-keyed journal (`items-grants-<server>-<key>.json`) where its records still are, with a note naming that file — the listing never reads a missing journal as a clean character, and an older journal that cannot be read exits `1`;
- the player gear record (`player-gear-<server>-<character>.json`): every equipment move the bench made on the player, with the slot, item id, instance GUID and move kind;
- with `--dir`, the serve's own `inv` dump of the character it runs (every held item: item id, instance GUID, container and slot, count), the module's read-only `.tb gear <character> show` for every named character (each worn slot with its item id and instance GUID), and `.tb itemscan <character> <ids>` for the carried counts of the journal's item ids.

Each row is one line: `leftover character=<name> source=<journal|pending|player_gear|inventory|worn|carried|note> ...`, keys from the row's own source (`guid=`, `slot=`, `container=`, `count=`, `units=`, `baseline=`, `grant=`, `inv=`, `trial=`, `run=`, `live=`), plus `note` rows naming a read that failed or cannot be made. Free text is percent-encoded like the module's reply grammar. A journal instance the live reads prove is marked `live=worn` (the row then carries its `slot=`, slot 0 included; a complete worn-slot read is the authority on worn slots), `live=bag` (the serve's dump places it outside the equipment slots), `live=unknown` (the serve's dump holds it but cannot prove its place — an unplaced row, an own move still awaiting the server's confirmation whose predicted slot is not a server fact, or an instance the dump still places in an equipment slot under a complete worn-slot read that does not name it: the dump keeps its old row after a server-side move, so the two reads disagree and a note says so), or `live=absent` (the worn-slot read names every worn instance and does not name it, and, for the character the serve runs, its dump does not hold it; a module whose worn-slot record names no instance GUID cannot prove an instance absent, so such a row stays unmarked and a note says why). `--json` writes the rows and notes as one JSON object instead; a row without a slot has no `slot` field.

A bot's bags have no read-out on this tree: `inv` answers for the character the serve runs, and the module's gear read names worn slots only. A bag copy on a bot that no journal record names therefore cannot be listed; the row says so instead of guessing. An unreadable journal exits `1` (a listing never reads a failed read as "nothing left"); a failed live read is a `note` row.

A serve given with `--dir` must serve the same server as `--server`: its `slot.json` server is compared before any read, and a mismatch is refused, because live reads from another realm would mark this realm's records worn, bagged or absent from the wrong world.

A run start's adoption moves a character's records from an older journal into its own, and each file is named by the spelling its writer used, so the listing re-resolves the character's journal and reads both journals on every pass — every copy of the journal whose name differs only in case is read, and more than one is reported in a note — lists a record the adoption copied into both once, and accepts a result only when two consecutive passes see the same records (at most three). Each pass reads a journal once: its confirmed grants and its unresolved pending records come from the same snapshot, so a give answered between two reads can never leave the journal looking empty. An older journal is read once too: the note that names it and the records it contributes come from that same read, so an adoption that moves a record out of it after that read cannot lose both copies.

Confirmed records are merged by the instance identity the live reads use, not by the GUID text: a decimal GUID and its full hexadecimal spelling are one instance and list one row. If two records of one instance disagree on the item id, the units, the baseline, the restoration state the teardown reads (worn, equip slot, equip pending, the displaced pieces, the pre-give gear, the undo order, and the grant and pending link), or a non-empty trial or run attribution, no row can say what a cleanup would delete, which run left it or how to undo it, so the listing is incomplete; a missing (legacy) trial or run takes the present one.

An incomplete listing — a journal still changing after three reads, or two records of one instance that disagree — is never a clean-up list. The command exits `1`, writes `INCOMPLETE: do not clean up from this listing` and one `leftovers: INCOMPLETE: <character>: <reason>` line on stdout, prints no rows and no normal `characters, rows` summary for the failed characters (the other characters' rows still print), and keeps its stderr line; the JSON object carries `"incomplete": true`.

# Checking the server's data

```sh
forever-agent trials forever-data-check --slots F --server S --any --out forever-data-report.json
```

This logs in the server's scratch bot and asks the live server every spell, item and mob entry the trials and kits name, writing `forever-data-report.json` with `ok`, `unknown` and `differs` rows for each. The scratch bot is never a `bot_pool` trial bot (the check persists on it) and is logged out again afterwards. Rows come back `ok`, `unknown` (the server or an unreadable answer did not name it) or `differs` (the server's data disagrees with what the trial expects). Exit `0` all `ok`, `1` any `differs` or leftover unit, or any `unknown` unless `--allow-unknown` is passed.

# What a run folder holds

| Path | Contents |
|---|---|
| `RUN.json` | the run record: label, server, trial ids, repeats run, start and end |
| `ledger.jsonl` | every summon, login, aura and GM line the run added, for `trials cleanup` |
| `<trial>/trial.json` | the trial's aggregated verdicts |
| `<trial>/repN/setup.json` | the provisioning result and its checks |
| `<trial>/repN/raw-ta.jsonl` | raw agent event rows |
| `<trial>/repN/samples.jsonl` | 1 Hz status and unit samples |
| `<trial>/repN/marks.jsonl` | the run's monotonic clock marks |
| `<trial>/repN/events.jsonl` | normalised event rows the scorer reads |
| `<trial>/repN/verdicts.json` | every rule's verdict for this repeat |
| `card.md`, `card.json` | the run card; see [report cards](report-cards.md) |

# Common problems

- **`trials run: no free slot` / exit 15** — every slot of the server is leased. Wait, pass `--slot`, or run `trials cleanup` on a crashed run still holding one.
- **`INVALID (cut short ...)`** — the fight ended early (a death, a wipe, the server dropped). Check `setup.json` and the repeat's `events.jsonl`.
- **Every rule `INCONCLUSIVE`** — the trial's `min_n` was not reached; the situation produced too few opportunities. Run more repeats or lengthen `duration_s`.
- **`unknown --dry script`** — `--dry` takes `script`, `scripted` or a script file path.

# Further reading

- [Report cards](report-cards.md): reading the card the bench writes.
- [Bug hunter](bug-hunter.md): the same repeats can be hunted for behaviour findings.
- [Settings and slots](../getting-started/settings-and-slots.md): the slots file and leases the bench uses.
- [The daemon](../daemon/serve.md): the per-slot serve the runner talks to.
