---
type: Guide
title: Safety and GM guards
description: The rules for testing on a server, the game-master hands and the boundaries that keep them off other players, and the console and capture limits.
tags: [getting-started, safety, gm, guards, testing]
status: stable
generated: { by: forever-agent docs, at: 2026-12-03T18:00:00Z }
sources:
  - id: gm-silent
    resource: internal/forever/world/gm_silent.go
  - id: agents
    resource: AGENTS.md
  - id: serve
    resource: internal/forever/world/serve.go
  - id: serve-methods
    resource: internal/forever/world/serve_session_methods.go
  - id: gm-gaps
    resource: internal/forever/world/serve_gm_gaps.go
  - id: command-session
    resource: internal/forever/world/command_session.go
  - id: rpc-server
    resource: internal/rpc/server.go
  - id: soap
    resource: internal/forever/soap/soap.go
  - id: capture
    resource: internal/forever/world/capture_run.go
  - id: config
    resource: internal/config/config.go
---

forever-agent acts through one ordinary game account. Everything it does reaches the server as the packets a real
client sends or as a chat command the account is allowed to type. The danger is not the agent itself; it is a test
hand acting on the wrong character or a test account acting on a live population.

# The rules of the house

* Use it **only on servers you run or are explicitly allowed to test on**.
* Test on test accounts and test characters. Never test on a real player's account or character, and never put a
  real account name or password into a report, a capture, a fixture or a pull request.
* Your own game-master commands are test tooling, never bot behaviour. Do not send commands that change the
  world for everyone: `.npc set/add/delete/move`, `.gobject add/delete`, `.reload`, `.server`, `.account`, `.ban`,
  config edits, restarts. Do not change server configuration to make a test pass.
* Report only what you observed: event lines, numbers, log lines with times. Mark anything inferred.
* Clean up with `forever-agent teardown <dir>`, which stops the run, unbinds the bots, ends the character's own
  bots, sends `.gm off`, logs out, ends the agent by its pid file and releases the lease. Never `pkill` the agent
  or kill it by name.

# The GM hands are off by default

The hands that can damage, kill or buff a **unit** are disabled unless the daemon was started with
`--allow-gm-units`, and then act only on registered units:

| Method | What it does |
|---|---|
| `gm_kill` | kills one unit (`.die`); a player is refused; only a `trial_units` guid is killed (the serve has no hand on any other creature) |
| `gm_set_hp` | sets one unit's health (`.modify hp`; `current_only` sends `.modify currenthp`) |
| `gm_aura` | puts an aura on one unit, or removes it with `remove: true` |
| `gm_revive` | sends `.revive <name>`; its own player rule is below |
| `trial_units` | registers the guids the hands above may act on; also refused without the flag |
| `gm_evade` | `.npc evade` on one creature (test setup) |
| `gm_respawn` | `.respawn` on one dead creature (test setup) |

Without the flag each of these refuses with the typed `-32006` error and sends nothing:

```json
{"code": -32006, "message": "gm_kill: serve was started without --allow-gm-units"}
```

Two methods are not gated by the flag:

* `teleport` sends `.go xyz` for this session's own character only, so it needs neither the flag nor an
  allowlist;
* `gm_combatlog` is a read-only watch (`mode` `unit`, `group` or `off`) and needs only the account's GM
  permission.

The raw `gm` method sends ordinary lines untouched and holds a unit line to the typed hands' boundary before it
is sent:

```json
{"code": -32006, "message": "gm: 0x00000000000000000000000000000007 is not registered for the trial"}
```

Some core commands print nothing when they work and a line only when they refuse: the teleports (`.go ...`,
`.tele <place>`), `.aura`, `.unaura`, `.revive`, `.respawn`, `.die`, `.damage`, `.cast`, `.levelup`, `.learn`,
`.npc add temp`, `.npc evade`, and `.guild create`, `.guild delete`, `.guild invite`, `.guild uninvite`. For these the
`gm` method waits a short window (3 s) for a refusal; silence is the success (an answer with no lines), and any line
the server sends is the error. A teleport also waits for the character's arrival.

# The unit allowlist

Even with the flag on, a hand acts only on a guid the test runner registered through `trial_units`:

```json
{"guids": ["0x00000000000000000000000000000001"]}
```

`trial_units` *replaces* the list and answers `{guids}` in registration order (duplicates are dropped; an empty
list clears the allowlist). It refuses a zero guid and is itself refused without `--allow-gm-units`:

```text
trial_units: serve was started without --allow-gm-units
```

Two extra rules apply to players:

* a player target must be **this session's own character**. Another player is refused even when registered:
  `<guid> is a player other than this session's character`;
* a unit that is not registered is refused: `<guid> is not registered for the trial`.

The allowlist outlives a reconnect: a dropped link does not widen or lose it.

## No hand on a world creature

The daemon has no `fight_units` method and no list of fight creatures any more (PR #347 round 13): `gm_kill` accepts
only a guid the runner registered through `trial_units` (the bench's own units and its summons; a player is refused),
and a creature that is in combat with a bench character but not registered is refused with `<guid> is not registered
for the trial` before anything is selected or sent. The serve cannot tell a summon from another registered creature,
so the proof that a guid may be killed lives in the bench (see below): the bench registers a world creature only for
the one kill it has proved (see "A proven fight cause" below), and drops it from the allowlist when the kill is done.

## What the bench kills

The trials bench kills two kinds of unit and nothing else: a unit it summoned in this run, and (PR #347 round 16) a
world creature that is the proven cause of a bench fight, under the rules below. Every ledger row carries a **run id** (new for each
process run, also when a run is repeated into a non-empty out directory: the old rows stay as history). A `gm_kill` or
`.die` needs a `summon` row of the **current run id** for the guid, and the live unit's entry must equal the ledgered
entry (a guid is only unique within one server uptime and the core reuses guids, so a row alone does not prove the
unit now at that guid is the summon). A summon row is written only when exactly **one** new unit of the spawned entry appears in the whole unit scan and it
stands within 3 yd of the spawn point (the caster). With two or more new units of the entry (a same-entry world creature
came into reach beside the spawn) nothing is claimed: every new unit is named as a `candidate` row and never killed, and
the step is `INVALID` (`summon not identified`). When the unit list cannot be read before a spawn, nothing is spawned and
the step is `INVALID` with the reason.

**A proven fight cause** (smoke 11: world creatures at the start spot attacked bench characters at login, and
`.combatstop` cannot end a fight a live mob restarts, so every setup and gear move failed on `still in combat`). The
fight end may `gm_kill` a creature with no summon row only when **all** of these hold, each read from the unit rows
(the row is read again just before the kill and every rule is decided again on it):

* it is a proven fight cause: it is in combat and its own current target is a character of this run's roster (a bench
  character merely selecting it proves nothing);
* it is a creature: not a player, and its row names no owner, summoner, creator or charmer (a pet, guardian or charmed
  unit is its owner's fight);
* it is alive, in combat and hostile to the session's character (the unit row's own `hostile` reaction; a row that does
  not carry it proves nothing and nothing is sent);
* it stands within **60 yd** of one of the trial's start spots: where the session's character stood when the repeat
  began, and the arena point the situation took, on the map the session is on now (a creature that wandered in from
  elsewhere, or a map that was not read, is never touched);
* the repeat has spent fewer than **3** such kills. The next one is refused and the setup or teardown fails with
  `world creature in the fight: entry <id> (...)` and the named reason, as before the rule.

Every such kill is its own ledger kind, `fight_cause` with action `world_kill` (`entry`, `guid`, `target`, `ok` set by
the unit read after the kill: dead or gone), and a named log line, so an audit finds every kill of a non-summon in one
place. The creature is on the serve's unit allowlist only for the kill: the bench registers the smaller list again as
soon as the kill returns. A kill whose reply is lost is read back, never recorded as unsent. A creature the rules refuse is the `fight_cause` row with action `world_creature`, `ok: false` and the rule that
failed. `trials cleanup` never kills a non-summon.

Every summon row also carries the **realm start time** (unix seconds, `.server info` uptime subtracted from the time of
the read; read once per run, before the first `.npc add temp`) and the serve dir. A run that cannot read it (the reply
has no `Server uptime` line) writes unstamped rows and says so in its log.

`trials cleanup` lists an earlier run's summon rows (guid, entry, last seen) and reads each unit once. It kills one
(through the same guard hand, `gm_kill`) **only** when all of these hold: the row carries a realm start time, the realm's
start time now is the same one (within 10 s: the core does not reuse creature guids within one uptime), the live unit's
entry is the ledgered entry, and the unit is alive. It then reads the unit again to prove it dead or gone. A normal run
still trusts only its own run id; the earlier-run path exists only inside cleanup. A row with no stamp (an old ledger), a
restarted realm, an entry mismatch or no serve is only listed: the exit is non-zero while one is still alive, and the
row names the manual steps. By hand, as a GM: run `.server info`; if the uptime is shorter than the time since that run,
the realm restarted, the summon is gone with it and the unit at that guid is a world creature, so leave it. Otherwise
target the creature, run `.npc info`, check its entry and guid against the row, and only then run `.die`.

## Which raw lines are guarded

The core's own command table decides. Matching is case-insensitive and a typed token matches a command whose name
starts with it, so `.mod`, `.dam` and `.revi` are the same commands as `.modify`, `.damage` and `.revive`. Only
one command per line is classified.

| Line | Guard |
|---|---|
| `.die`, `.kill` | unit command: the flag and a registered target |
| `.damage`, `.modify hp/mana/rage/energy` (and the core's `power`, `runicpower`, `currenthp`) | unit command |
| `.aura`, `.unaura` (including the `self` form) | unit command |
| `.revive <name>` | its own boundary: the session's own character or a registered player |
| `.revive` with no name | the selected player, if any; the character itself when nothing is selected |
| `.combatstop <name>` | its own boundary: the session's own character or a registered player (a player only) |
| `.combatstop` with no name | the selected player, if any; the character itself when nothing is selected |

The trial bench's own `.combatstop <name>` goes through the GM guard, which names a bench character for that line only: the character joins the units the serve is told about (`trial_units`) and is accepted as the target of `combatstop`, and every other GM hand still needs the hire or an extra the run named. A prefix of the command (`.c`, `.co`) that could also be another command is classified as the named combat stop and held to the same boundary, so such a short form is refused for a name outside the scope even when the core would read it as a different command.
| anything else (`.tb ...`, `.gps`, `.server info`, chat) | not a unit command; passes untouched |

`.revive` is a resurrection, so it cannot damage a guarded unit; it is still restricted so a session cannot raise
a player it has nothing to do with. With the flag on, the character's own player passes without being registered
(a bench whose character died must be able to raise it before anything is registered), a registered player passes
(a trial's own bot), and any other player is refused. Every GM line goes out through the same command channel, so
the core's own GM log carries the audit line.

Selected-target lines check **both** selections in play — the one this session last sent and the one the server
last echoed — so a selection still in flight cannot open the gate for the unit it is replacing. With neither set,
the lines act on the character itself.

# The command permission probe

Chat commands only work for an account that holds the core's command permission (`RBAC_PERM_COMMAND_GM` for the
game-master table). `forever cmd-check` sends one harmless probe, `.gm` with no argument — the core's non-mutating
form, which changes nothing — and sends nothing else unless the reply contains the specific `gm on` entry of the
gm help block. A notification, MOTD, announcement or "command does not exist" is not an acknowledgement; a line
that comes back as the character's own say chat proves the account lacks the permission and the run stops:

```text
world: the account is not a GM: the server said ".gm" as ordinary say chat, so it did not run and this run sends nothing else
```

The guard stays active for the whole run: a say echo at any later point resets it. On the serve channel, `.bot`
owner commands are the one family a normal player account may send without the GM confirmation; every other
command text still needs it.

A `gm` call (and `gm_revive`, `gm_kill`, `gm_set_hp`, `gm_aura`, `gm_evade`, `gm_respawn`, and `trial_units`) that
arrives while a `dungeon_run` start is in its preflight answers `-32003` `busy: a run preflight holds the command
channel, retry` without sending the line; the hand sent nothing and the guard is untouched. Retry after the
preflight ([RPC basics](../daemon/rpc-basics.md#one-call-at-a-time)).

## The command

```bash
forever-agent forever cmd-check [--rest host:port] [--rpc host:port] [--ca FILE] --account EMAIL \
    --character NAME [--stay 4s] [--line TEXT]... [--tb-state TARGET] [--quiet 1.5s] [--timeout 15s] \
    [--capture-dir DIR]
```

| Flag | Default | Meaning |
|---|---|---|
| `--stay` | `4s` | How long to settle in the world before the probe, 0-1m. |
| `--line TEXT` | none | A command line to send after the probe; repeatable, sent in order (`--line ".server info"`). |
| `--tb-state TARGET` | none | Read the module's typed state table after the lines: a bot's name, `party`, or `party <leader>`. |
| `--quiet DURATION` | `1.5s` | A reply with no token ends after this long without a line, 0-30s. |
| `--timeout DURATION` | `15s` | Hard deadline of one command, 0-2m. |
| `--capture-dir DIR` | none | Write every packet the combat, chat and party handlers see into a new run directory under this path. Keep it outside the repository. |

Give at least one `--line` or `--tb-state`. Output is one line per command (its reply count and what ended it)
plus the chat totals and packet counts. Exit `0` when the run completes; `2` a usage error; `5` the world server
refused the session or the character. A command whose reply arrived incomplete is reported, not retried, because
a retry could run the command twice.

# SOAP: setup with no client

`forever soap` runs one console command over the core's SOAP endpoint. The endpoint is plain HTTP, so:

* the host must be loopback (`127.0.0.1`, `::1` or `localhost`); a non-loopback host is refused, and a name that
  resolves off-loopback is refused after resolution;
* the account must be a server administrator;
* the password comes from a private file (mode 0600) or an environment variable, never a flag value, stdout,
  stderr or an error message;
* redirects are not followed;
* only commands on the setup allow-list are sent — `.saveall`, `.pinfo`, `.instance setbossstate` — and the text
  must be one line: a line break or NUL is refused, so a second command cannot ride behind an allowed one.

```sh
bin/forever-agent forever soap --user ADMIN --password-file ./soap.pass ".saveall"
```

Flags: `--host` (default `127.0.0.1`), `--port` (default `7878`), `--user`, `--password-file`,
`--password-env` (default `FOREVER_SOAP_PASSWORD`), `--timeout` (default 15 s, at most 2 m). The preflight's
SOAP check and a scenario's `soap` step use the same backend and the same loopback rule.

# Captures are raw bytes

`--capture-dir DIR` writes the run's server packets, so a capture can contain names, coordinates, chat and
addresses:

* a capture is refused inside a git work tree (`capture: <dir> is inside the git work tree <root>; a capture is
  written outside a repository`);
* keep it outside the repository and out of any artefact you share;
* check it before sharing with `forever scrub-check`, which looks for account names, passwords, session keys,
  auth tokens and IPv4 addresses; `--redact DIR` writes a cleaned copy and never touches the original. See
  [Privacy and captures](../developers/privacy-and-captures.md).

# Accounts, fingerprints and anticheat

The old stack's settings file has a `shared_fingerprint` switch that makes every account present one addon
fingerprint, as one real PC would. It is off by default on purpose: the core's anticheat bans by a hash of
fingerprint and IP, so a shared print marked on one account reaches all of them. Leave it off unless you know
your server's anticheat policy for test accounts.

# What the RPC socket exposes

The session's RPC socket is loopback only (`--listen` must be a loopback address; the default is
`127.0.0.1:8765`) and, unless `serve --no-auth` was used, every call needs the bearer token from the slot's
`rpc-<port>.token` file. The token file is mode 0600 and belongs to the agent: drive the agent with
`forever-agent rpc <dir> <method>`, never read the token file yourself. `--no-auth` is for a throwaway local
bench only; it leaves the socket open to every local process.
