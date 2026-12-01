---
type: Method Reference
title: Groups, raids and guilds
description: Invite and leave a group, read the party roster, lead a party (promote, ready check, loot method, marks, disband), convert it to a raid, invite a character to a guild, offer a charter, handle guild invites, and check the group code live.
tags: [player-actions, party, raid, guild, group-control]
status: stable
generated: { by: forever-agent docs, at: 2026-12-01T00:00:00Z }
sources:
  - id: serve-session
    resource: internal/forever/world/serve_session.go
  - id: serve-session-methods
    resource: internal/forever/world/serve_session_methods.go
  - id: groupctl
    resource: internal/forever/world/groupctl.go
  - id: raidctl
    resource: internal/forever/world/raidctl.go
  - id: readycheck
    resource: internal/forever/world/readycheck.go
  - id: party-readycheck
    resource: internal/forever/party/model.go
  - id: guild-session
    resource: internal/forever/world/guild_session.go
  - id: guild-offer
    resource: internal/forever/world/guild_offer.go
  - id: guild-packets
    resource: internal/forever/guild/guild.go
  - id: party-check
    resource: cmd/forever-agent/forever_chat.go
---

These methods cover the group a character is in (a party, or a raid converted from it) and the guild: inviting,
joining, leaving, reading the roster, the leader's controls, raid subgroups, and guild invites.

All of them answer once the state they change has been read back from the server, not when the packet went out. A
refused group command in this server is silent, so a command whose readback never comes is an error that says the
readback did not come; it does not prove the command was refused.

# Membership

| Method | Parameters | Returns |
|---|---|---|
| `invite` | `name` | empty object |
| `accept_invite` | none | `{inviter, inviter_guid}` |
| `leave_group` | none | empty object |
| `party` | none | the roster |

`invite` invites one player by name and answers the server's result for that name (an accepted invite, or the
reason it was refused). `accept_invite` answers the held invite and waits for the roster that names the inviter; with
no pending invite it is `no pending group invite`. `leave_group` needs a valid roster and waits for the party to end.

`party` answers:

| Field | Meaning |
|---|---|
| `in_group` | In a group. |
| `raid` | The group is a raid. |
| `assistant`, `subgroup` | This character's raid assistant flag and subgroup (1-8; 0 in a party). |
| `leader` | The leader's GUID. |
| `members` | `[{name, guid, online, dead, leader, assistant, subgroup, health, max_health, power_type, power, max_power, level, zone}]`. |
| `pending_invite` | The name of the player who invited this character, while the invite is open. |
| `loot_method`, `loot_threshold`, `loot_master` | The group's loot settings, from the last roster that carried them. |
| `marks` | The icons the group holds: `[{icon, guid}]`. |

# Party leader controls

| Method | Parameters | Meaning |
|---|---|---|
| `promote` | `name` | Make a member the leader. |
| `assistant` | `name`, `clear` | Set (or with `clear: true` take away) a member's assistant flag. The flag is a raid rank, so this call takes a raid only. |
| `loot_method` | `method`, `master`, `threshold` | Set the loot method. |
| `mark` | `guid` or `name`, `icon` | Put a raid target icon on a unit. |
| `marks` | none | Read the icons back. |
| `ready_check` | none | Start a ready check as the leader. |
| `disband` | none | End the party. |

Only the leader may `promote`, `assistant`, `loot_method`, `ready_check` and `disband`; in a party any member may
`mark`, and in a raid only the leader or an assistant (`mark: needs the group leader or an assistant`, refused before
any packet). Every one of these calls takes a party and a raid: the core reads the group's leader and members
whatever the group's size, and the roster the readback comes from carries a raid's members and flags. `assistant` is
the raid rank alone: the core sets the flag only in a raid and only from the leader, so `assistant` takes a raid and
refuses a party with
`assistant: needs a raid: convert_raid first` (a non-leader reads `assistant: only the leader can (the leader is
NAME)`). `ready_check` is the second: it takes a party or a raid, as long as this character leads it.

`loot_method.method` is one of `free-for-all`, `round-robin`, `master-loot`, `group-loot`, `need-before-greed`,
`personal-loot` (or its number 0-5; the short forms `ffa`, `round`, `master`, `group`, `need`, `personal` are
accepted too). `master` names the master looter for master loot. `threshold` is the item quality 2-6
(uncommon-artifact), default 2. A call whose settings the roster already holds sends no packet, and a real change is
paced below the core's three a second: the core counts `CMSG_SET_LOOT_METHOD` on its own three-a-second limit and
closes the connection on the fourth inside one second, so the fourth change waits a second plus a margin.

The pace reads the roster, and the loot change is re-checked against the group it was planned for before its packet
goes out. The core resolves the packet's group by the party index it carries, so a roster that arrived during the
wait — another group in the same slot, the lead taken, an LFG group, a named master who left, the group destroyed —
is refused with `loot_method: the group changed while the packet was paced`, `... the leader changed while the packet
was paced (the leader is NAME)`, `... the group became LFG while the packet was paced` or
`loot_method: NAME left the roster while the packet was paced` (a destroyed or left group reads
`loot_method: not in a group`), and no packet is sent. The confirmation is the same group's roster: another group's
matching loot block never counts as the change having landed.

`mark.icon` is one of `star`, `circle`, `diamond`, `triangle`, `moon`, `square`, `cross`, `skull`. `mark` names the
unit by `guid` or by a roster member's `name` and sets that icon on it; the method has no way to clear an icon.
`marks` answers every icon the group holds, in slot order.

`disband` uninvites every other member in roster order; the last uninvite leaves this character alone, which is the
group's end.

The older daemon's group-finder methods (`lfg_join`, `lfg_leave`, `lfg_listings`, `lfg_status`, `lfg_auto`, the
proposal answers and `lfg_listing_role`) are refused by `forever serve` with a `-32003` error: the client dungeon
finder is not built on Forever, and the module's own finder fills the party and queues (`forever fb-dungeon`, and
the module's `.bot lfg` and `.bot dungeon` commands).

# Ready check

`ready_check` sends the client's ready check start (`CMSG_DO_READY_CHECK`, the core's `0x43005E`, wire `0x44005E`)
as the playing character and answers once the core's broadcast start arrived. The character must lead the group; a
raid is allowed. (The core also takes the start from an assistant, but this method sends only as the leader.)
Outside a group, without a valid roster, or as a non-leader the call is refused before anything is sent
(`ready_check: not in a group`, `ready_check: no valid party roster (...)`, `ready_check: only the leader can (the
leader is NAME)`). A second call while one `ready_check` is still waiting for its start is refused before anything is
sent (`ready_check: a ready check request is still unresolved`); one request per party is in flight, because the core
answers them in the order they went out. A start the core refuses gets no answer (for example another check is
running), so the call fails with `ready_check: the server did not confirm it within 5s (...)` and only retires the
caller: the request stays in its party's order, because a start that arrives afterwards may still be its.

The members' answers and the finish are packets the core broadcasts; they arrive as `party` events in the session's
event stream (an offline member's answer, or a one-member check's finish, can arrive before the call returns):

| `data.state` | Fields | Meaning |
|---|---|---|
| `ready_check_started` | `index`, `party_guid`, `duration_ms` | The broadcast start; `source_guid` is the member who started it. |
| `ready_check_response` | `ready`, `party_guid` | One member's answer; `source_guid` is that member. |
| `ready_check_completed` | `index`, `party_guid`, `ready`, `not_ready` | The finish, with the answers seen so far; the two counts are absent when the finish arrived before its start. |

The core ends a check itself once every member has answered or its 35 s timer runs out. It broadcasts the offline
members' answers (and a one-member check's finish) before the `ready_check_started` row, so the rows keep that order;
the session applies those early packets to the check this client asked for only when they have that pre-run's shape:
a not-ready answer of an offline member, or the finish while no member other than this one is online. An early answer
from an online member, a ready answer, or a finish while another member is online belongs to a check whose start this
client never saw (it joined or reconnected during it) and never enters the requested check. The protocol names the
start's initiator, not the request, and the core refuses a request with silence, so a start answers a request only
when the party's starts already account for every other request: a request retried after a wait that ended is still
in the party's order, and a start that may answer either one is reported as `ready_check: the server did not confirm
it within 5s (...)` instead of a success. The older request stays a candidate, so a request sent after an ambiguous
start is reported the same way; only when the starts account for every other request is one confirmed, and when two
accepted starts straddle a retry the second start is the retry's. A request the core refused without an answer leaves
such a candidate too: once the party has been quiet for five seconds (no check of it running and no request of it
waiting), the next `ready_check` retires it and is confirmed by its own start. Before a request is armed the session
handles every packet the server already delivered, so a start waiting in its queue settles the request it belongs to
and never confirms the next one. A server whose world tick stalls longer than the caller's wait plus those five
seconds is the known limit: its start can arrive after the boundary and be read as the next request's, although the
check reported is still a real check of the same party. A kick, a leave and a destroyed group end that group's check
in the session and drop its outstanding requests, so a re-invite to the same group starts from none. A request whose
send failed reached no server and leaves no candidate. A finish ends the check it names and never clears a request by
itself: a check asked for right after a running one ended keeps its start even when that earlier check's finish was
still in flight. A finish the character saw for a check it never started stays
an event unless the group's own state explains it: the core only ends a check before its start when no other member
is online, so with another member online that finish never completes the next check. Checks are keyed by party, so a
home check and an instance check reported to the same member at once never replace each other.
The core marks the member who starts the check ready at the start and broadcasts no answer row for them, so a
two-member check with one answer reads one answer.

Read the rows with the `events` method (`forever rpc DIR events '{"since": 0}'`) or the event stream on
[Events and logs](../daemon/events-and-logs.md).

# Raid control

| Method | Parameters | Meaning |
|---|---|---|
| `convert_raid` | none | Turn the leader's party into a raid. |
| `raid_move` | `guid` or `name`, `subgroup`, `swap_with` | Move a member to a raid subgroup 1-8. |

`convert_raid` needs the leader and a group of two or more members. `raid_move` needs a raid and the leader or an
assistant. A subgroup holds five members: moving into a full one is refused, and `swap_with` names the member of the
target subgroup who trades places instead. A swap needs a member of the target subgroup who is in another subgroup
than the one being moved.

The sub-group packets are paced at 8 a second (130 ms apart), and so are `convert_raid` and `assistant`, which the
core counts in the same ten-a-second bucket: the core closes the connection on the 11th of them inside one second,
which a raid layout of nineteen moves would reach in a moment. A layout therefore takes a few seconds, and the
trace's `raid_move` events carry its moves as they go out.

The pace reads the roster while it waits, and `raid_move` re-reads it right before the packet goes out. Another
assistant can move a member meanwhile, and `CMSG_SWAP_SUB_GROUPS` names no expected subgroup: the core trades
whatever the two members hold when it arrives, so a swap planned on a roster that moved would land them in subgroups
the call never asked for. A swap whose two members no longer hold the planned subgroups is refused with
`raid_move: the roster moved while the packet was paced: ... retry the move` and sends nothing; one whose outcome the
roster already holds (the two members in each other's planned subgroups) answers without a packet. Both a swap and a
plain move re-check the group as well: another group's roster reads `raid_move: the group changed while the packet
was paced`, an ended raid reads `raid_move: the group is no longer a raid`, and a rank lost during the wait reads
`raid_move: the rank changed while the packet was paced: needs the group leader or an assistant`; none of them sends
a packet. A plain move also re-checks the member's presence, the target subgroup's room and the move another packet
already made. Both the swap and the plain move confirm only on the planned group's own raid roster: a replacement
raid that already holds the requested subgroups is not taken as the change having landed, and the call ends with
`raid_move: the server did not apply it`.

The same re-read guards `assistant` and `convert_raid`. An `assistant` change goes out only while the roster still
holds the raid it was planned in, still a raid and still led by this character: another raid's roster reads
`assistant: the group changed while the packet was paced`, an ended raid `assistant: the group is no longer a raid`,
and a lead lost during the wait `assistant: the leader changed while the packet was paced (the leader is NAME)`.
`convert_raid` refuses a replaced group the same way and re-checks the lead and the member count before its packet.
Both confirm on their own group's roster: another raid's roster never counts as the change having landed.

# Guild

| Method | Parameters | Meaning |
|---|---|---|
| `accept_guild_invite` | none | Accept the held guild invite and wait for the join. |
| `decline_guild_invite` | none | Decline the held invite (nothing to wait for). |
| `guild_leave` | none | Leave the guild and wait for the guild field to clear. |
| `guild_invite` | `name` | Invite a character to this character's guild and wait for the command result. |
| `offer_charter` | `guid` or `name`, `item` | Offer a guild charter to a player for signing. |

An invite is held from the guild-invite message; the accept consumes it, so a second accept has nothing to take and
a decline after an accept has nothing to decline. `guild_leave` on a character that is not in a guild is refused
with `guild_leave: not in a guild`.

## Invite a character and offer a charter

`guild_invite` sends the client's guild invite (`CMSG_GUILD_INVITE_BY_NAME`, the core's `0x430034`, wire `0x440034`)
as the playing character and answers the core's guild command result for `GUILD_COMMAND_INVITE_PLAYER` and that name:
`ERR_GUILD_COMMAND_SUCCESS` (`0`) is the invite; another result is an error naming the number (`guild_invite: the
server refused it: result 11 for command 1`). The character must be in a guild (`guild_invite: not in a guild`). The
command result is also a `guild` `result` event. An invitee who ignores the inviter gets nothing from the core, so
`guild_invite` times out (`guild_invite: the server did not confirm it within 5s (...): the readback did not come;
the invitee may have ignored the invite (the core sends nothing)`), the same as a lost packet.

`offer_charter` sends `CMSG_OFFER_PETITION` (the core's `0x3D0289`, wire `0x3E028C`) with the charter item's packed
GUID and the target player's packed GUID. `item` names a charter in the inventory; without it the call uses the only
item of entry 5863 (the guild charter) and refuses zero or several. The target is a GUID or a name in view and must
be a player who is not in a guild (`offer_charter: ... is not a player`, `... is already in a guild`; already-guilded
targets are pre-checked by the client before sending). The core sends no success packet for an offer; the refusals it
answers arrive as the same `guild` `result` event the guild window reads, while a missing petition or an offline
target gets no reply at all from the core.

The answers reach the event stream as `guild` rows:

| `text` / `data.state` | Fields | Meaning |
|---|---|---|
| `joined` | `state` (`accepted`), `guild_name` | A member joined: the accepted invite. The row already existed for every join. |
| `declined` | none | `SMSG_GUILD_INVITE_DECLINED`: a server that announces a declined invite. This core's guild handler clears the invite silently and never sends this packet. |
| `expired` | none | `SMSG_GUILD_INVITE_EXPIRED`, likewise. |
| `signed` | `item`, `error` (`0`) | `SMSG_PETITION_SIGN_RESULTS`: the named player signed the charter. |
| `sign_refused` | `item`, `error` (nonzero) | The same packet with a PetitionSigns failure (`1` already signed, `2` already in a guild, ...). |

The signature result goes to the signer and to the charter's owner, so the offering character sees `signed` with the
signer in `source` and `source_guid`. Read the rows with the `events` method (`forever rpc DIR events '{"since": 0}'`),
or the event stream on [Events and logs](../daemon/events-and-logs.md).

# Check a party live: forever party-check

One-shot live check of the group code, with no daemon: it logs in like `forever world-check`, enters the world, does
what you asked (invite, accept or decline an invite, uninvite, promote, set the loot method, mark a creature), prints
what came back and logs out.

```bash
forever-agent forever party-check [--rest host:port] [--rpc host:port] [--ca FILE] --account EMAIL \
    --character NAME [--stay 5s] [--invite NAME | --accept-from NAME | --decline-from NAME] \
    [--uninvite NAME] [--promote NAME [--promote-back DURATION]] [--ready-check [--ready-wait DURATION]] \
    [--loot METHOD[:THRESHOLD]] [--mark ICON] [--wait-join DURATION] [--settle 4s] [--capture-dir DIR]
```

| Flag | Default | Meaning |
|---|---|---|
| `--settle` | `4s` | How long to settle in the world before acting, 0-1m. |
| `--stay` | `5s` | How long to stay in the group before leaving, 0-2m. |
| `--invite NAME` | none | Invite this character name. |
| `--accept-from NAME`, `--decline-from NAME` | none | Wait for an invite from this name and accept or decline it. Choose one side: `--invite` and these are exclusive. |
| `--uninvite NAME` | none | After the group formed, uninvite this member, `--invite` only (only the inviter can). |
| `--promote NAME` | none | Promote this member to leader and wait for the roster that shows it. |
| `--promote-back DURATION` | `0` | With `--promote`: then wait up to this long for the new leader to promote this character back (an agent session on the other side); at most 2m. |
| `--ready-check` | off | Start a ready check as the group leader and log every member's answer; the same packets the `ready_check` method sends. |
| `--ready-wait DURATION` | `40s` | With `--ready-check`: wait up to this long for the members' answers and the finish of the check it started (the core ends the check at 35 s; `0` returns after the start); an earlier or a later check's finish never ends the wait. At most 2m. |
| `--loot METHOD[:THRESHOLD]` | none | Set the loot method and read the roster back: `free-for-all`, `round-robin`, `master-loot`, `group-loot`, `need-before-greed`, `personal-loot`, or `0..5`; threshold 2-6, default 2. |
| `--mark ICON` | none | Set this raid target icon on the nearest attackable creature and read the icon list back: `star`, `circle`, `diamond`, `triangle`, `moon`, `square`, `cross`, `skull`. |
| `--wait-join DURATION` | `0` | With `--invite`: wait up to this long for the group to form (stats, party line, stay); at most 2m. |
| `--capture-dir DIR` | none | Write every packet the combat, chat and party handlers see into a new run directory under this path; keep it outside the repository. |

The summary is the roster the session saw, in the same fields as the `party` method, plus the last ready check:

```text
party-check: in a group, 2 member(s), leader Mychar, loot free-for-all
party-check: ready check finished, 1 answer(s), 1 ready, 0 not ready
  Mychar connected=true subgroup=0 class=1 roles=0 assistant 1500/1500 hp 100/100 power level 12 auras 2
  Otherchar connected=true subgroup=0 class=4 roles=0
```

Exit `0` when the run completes; `5` when the world server refuses the session or a step fails after login; `2` a
usage error (both invite sides given, `--promote-back` without `--promote`, `--ready-wait` without `--ready-check`, a
word that is not a loot method or icon).

# Examples

Invite a player:

```
forever-agent forever rpc ./slots/ACCOUNT invite '{"name": "Otherchar"}'
```

On the invited character's session, accept and read the roster:

```
forever-agent forever rpc ./slots/OTHER accept_invite '{}'
forever-agent forever rpc ./slots/OTHER party '{}'
```

Promote a member, then set need-before-greed from uncommon up:

```
forever-agent forever rpc ./slots/ACCOUNT promote '{"name": "Otherchar"}'
forever-agent forever rpc ./slots/ACCOUNT loot_method '{"method": "need-before-greed", "threshold": 2}'
```

Mark the skull and read the icons:

```
forever-agent forever rpc ./slots/ACCOUNT mark '{"guid": "0x00000000000000A1", "icon": "skull"}'
forever-agent forever rpc ./slots/ACCOUNT marks '{}'
```

Convert to a raid and move a member to subgroup 3:

```
forever-agent forever rpc ./slots/ACCOUNT convert_raid '{}'
forever-agent forever rpc ./slots/ACCOUNT raid_move '{"name": "Otherchar", "subgroup": 3}'
```

Start a ready check and read the answers from the event stream:

```
forever-agent forever rpc ./slots/ACCOUNT ready_check '{}'
forever-agent forever rpc ./slots/ACCOUNT events '{"since": 0}'
```

Or start it from a one-shot live check and log every answer:

```
forever-agent forever party-check --account EMAIL --character Mychar --ready-check
```

Leave the group:

```
forever-agent forever rpc ./slots/ACCOUNT leave_group '{}'
```

# What you see

Membership and control calls answer `{}` on success. `party` answers the roster object, `marks` `{marks: [...]}`,
`mark` the icon and the unit it went on, `accept_invite` the inviter. Failures are JSON-RPC errors whose text names
the reason: `promote: only the leader can (the leader is Otherchar)`, `raid_move: needs a raid: convert_raid first`,
`disband: the group has no other member`, and a readback timeout `X: the server did not confirm it within 5s (a
refused group command gets no answer)`.

# Common problems

- `promote: not in a group`.
- `mark: needs the group leader or an assistant` in a raid this character neither leads nor assists.
- `mark: "skull " is not a raid target icon (star circle diamond triangle moon square cross skull)`.
- `raid_move: subgroup 9: use 1 to 8`; `raid_move: subgroup 3 is full (5 members): pass swap_with to trade places
  with one of them`.
- `raid_move: needs the group leader or an assistant`.
- `convert_raid: the group has 1 member(s): the core converts a group of two or more`.
- `ready_check: only the leader can (the leader is Otherchar)`; `ready_check: a ready check request is still
  unresolved`, refused before anything is sent (wait for the first call's start or its 5s timeout, then call again);
  `ready_check: the server did not confirm it within 5s (...)`, which is what a core that answered with silence
  gives, and also what a start that cannot be tied to this call reports when an earlier request of the party may
  still be the one that started the check; a call sent after the party has been quiet for five seconds (no check
  running, no request waiting) retires that request first.
- `accept_guild_invite: no pending guild invite`.
- `guild_invite: the server did not confirm it within 5s (...): the readback did not come; the invitee may have
  ignored the invite (the core sends nothing)`.
- `leave_group: not in a group`; `no valid party roster (...)` when the roster lost an update.
