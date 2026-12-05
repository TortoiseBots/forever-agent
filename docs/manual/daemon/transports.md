---
type: Guide
title: Transports
description: Board a stopped lift, tram or ship, ride it with the transport block on every movement packet, and step off at a stop.
tags: [daemon, transports, lifts, ships, boarding]
status: stable
generated: { by: forever-agent docs, at: 2026-12-05T01:14:00Z }
sources:
  - id: serve-transport
    resource: internal/forever/world/serve_transport_methods.go
  - id: mover-ride
    resource: internal/forever/objects/ride.go
  - id: world-transport
    resource: internal/forever/objects/transport_anim.go
  - id: world-transport-pose
    resource: internal/forever/objects/world.go
---

# What this is

Lifts, the tram, boats and zeppelins are transports: the server moves them, and a character that stands on one is
carried with it. Two daemon methods ride them:

- `board` walks onto a stopped transport's deck and sends the packet that boards the character.
- `leave` steps off a stopped transport and sends the movement packet that ends the ride.

The client carries the transport block (`MovementInfo.transport`: the transport's GUID and the character's offset
in its frame) on every movement packet while the character is aboard, and derives the world position each packet
carries from the transport's current placed position. Riding still needs no packets of its own: the server carries
the passenger, and every read follows the transport.

A transport is placed on its animation path or rebuilt ship path, which needs the client's data on the daemon:
`--db2 DIR` (the server's `dbc/<locale>` folder). Without it a lift keeps its create block's stationary position,
and a boat's position is unknown, so `board` refuses it. A lift's position comes from `TransportAnimation.db2`;
`TransportRotation.db2` is optional there (a missing file is no error), and the Forever client ships it as a valid
table with no records, which is normal and means no extra rotation keys: the transport keeps its spawn orientation
(`ParentRotation`) and its position still animates. [Status and world reads](status-and-world-reads.md#gameobjects)
lists a placed transport's `transport_kind`, `period_ms`, `path_ms`, `stopped` and `position_source`; read the row
before boarding, because both methods refuse a moving transport and a transport whose position is unknown.

Both methods hold the session goroutine while they walk (and `board` while it waits for its confirmation), so give a
call a `--timeout` that covers the walk.

# board

| Parameter | Type | Meaning |
|---|---|---|
| `guid` | GUID | The transport's game object GUID, as `gameobjects` reports it. Required. |
| `x`, `y`, `z` | float | World point on the deck to walk to. The three go together; omitted, the character walks to the transport's own placed position. |
| `o` | float | Facing to keep on the deck, in the transport's frame (0 faces the way the transport faces). |

`board` checks the transport before it moves: it must be a type-11 (lift, tram) or type-15 (boat, zeppelin) game
object, be on the character's map, stand still, and have a known position. It then walks the straight line to the
deck point (like `walk_to`; no navmesh), re-checks that the transport has not started moving, and sends one
`CMSG_MOVE_HEARTBEAT` whose transport block names the transport and the offset in its frame. The offset is the
walked point in the transport's frame, and the packet's world position is the transport's position plus that offset
rotated by the transport's facing.

The server never echoes the character's own movement (`SendMessageToSet` skips the mover), so the boarding packet is
not answered by a relay. `board` waits up to three seconds for an update that names the character (an own create or
values block) and reads the transport it states: that is the only confirmation the client can get before the next
own create or teleport.

The answer:

| Field | Meaning |
|---|---|
| `transport.guid`, `transport.x`, `transport.y`, `transport.z`, `transport.o` | The ride that was sent: the transport and the character's offset in its frame. |
| `x`, `y`, `z`, `o` | The world position the client believes after the boarding packet. |
| `kind` | `elevator` (a lift or the tram) or `map_transport` (a boat or zeppelin). |
| `stopped` | `true`: the transport held its position when the character stepped on. |
| `confirmed` | `true`: an update naming the character stated this transport. `false`: no such statement arrived within three seconds, or the update named no transport (the normal answer after boarding from the ground). |
| `note` | `boarding unconfirmed` when `confirmed` is `false`: the ride is held locally (status reports it and `leave` steps off it), but the server never confirmed it. |

Refusals (no packet goes out):

- `board: guid is required`
- `board: no transport <guid> in the world model`
- `board: the transport is moving`
- `board: the transport's position is unknown` (an unplaced boat, a path leg on another map, no animation data)
- `board: the character is already on transport <guid> (leave it first)`
- `board: x, y and z go together`
- `board: the transport started moving before the character reached the deck`
- `board: the transport moved away from the deck point during the walk` (a lift that stopped at another floor while
  the character approached is not boarded: the deck-relative offset would be inside the 75-yard bound without the
  character standing on the deck)
- `board: the deck point is <x> <y> <z> yd from the transport, over the server's 75-yard limit` (the server drops
  an offset over 75 yards on any axis without an answer)

The confirmation wait can end with
`board: the server stated the character on the ground, not on transport <guid>: the boarding packet was refused`
when the update that names the character carries no transport block: the server did not hold the ride, and the
session has already ended it.

```json
{"jsonrpc":"2.0","id":1,"method":"board","params":{"guid":"F110000000000051"}}
```

From the command line:

```
forever-agent forever rpc DIR board '{"guid":"F110000000000051"}'
```

# leave

| Parameter | Type | Meaning |
|---|---|---|
| `x`, `y`, `z` | float | Point to step off onto. The three go together; omitted, the character only sends the step-off packet and stays where it stands. |
| `force` | bool | Send the step-off packet even when the transport's position is unknown or it is moving, at the last world position the server stated. Use it to escape a ride a teleport seated on a transport the world cannot place. |

`leave` refuses a moving transport and a transport whose position is unknown, then sends one
`CMSG_MOVE_HEARTBEAT` without a transport block at the character's world position: the server reads the empty block
as `RemovePassenger`. With `x`/`y`/`z`, it then walks there like `walk_to`. With `force`, the stopped-and-placed
checks are skipped: the packet carries the last world position the server stated (a transport the client cannot
place has no newer one), and the character is no longer trapped on it.

The answer:

| Field | Meaning |
|---|---|
| `transport` | The ride that ended (its `guid` and the offset the character had in its frame). |
| `x`, `y`, `z`, `o` | Where the character stands after the step off, and after the walk when one was asked. |
| `walked` | `true` when the character walked to the requested point. |

Refusals:

- `leave: the character is not on a transport`
- `leave: the transport is moving (step off at a stop, or use force)`
- `leave: the transport's position is unknown (use force to step off at the last known world position)`
- `leave: x, y and z go together`

```json
{"jsonrpc":"2.0","id":2,"method":"leave","params":{"x":-8975.0,"y":-120.0,"z":83.5}}
```

# Riding

While the character is aboard, every movement packet carries the transport block, and the world position is
recomputed from the transport's placed position at the packet's own time: the offset stays the deck offset, so it
never grows past the server's 75-yard bound, and the character does not stay behind as the transport moves.
`status`' `x/y/z` and its `transport` object follow the transport too (`status.transport` is the client's ride even
before the server states one, because a normal boarding is never echoed back).

Ordinary walking is refused while the character is aboard: `walk_to` and `walk_path` answer
`objects: the character is on a transport`. `face` is allowed: the turn goes out with the transport block, its `o`
is the character's orientation in the transport's frame, and a fight on a deck can turn. Leave first for a walk.

A server teleport onto a transport (`SMSG_MOVE_TELEPORT` with a transport GUID and a deck offset, the same-map ship
jump) sets the ride from the packet's offset, and the character acks the teleport as usual. A walk in progress when
that teleport arrives ends there with `objects: the character is on a transport`: its ground line is over and no stop
packet goes out. An own create that names a transport (a login on a deck, a cross-map ship leg) sets the ride the
same way. A transport the client cannot place (an unplaced boat, a path leg on another map) is still adopted, but the
character keeps its last world position until the transport can be placed, and walking is refused meanwhile.

The server does not echo the character's own movement (`SendMessageToSet` skips the mover), so no statement of the
boarding follows it: the client cannot observe the server accept the packet from its own traffic. The ride is
confirmed only by an own create or a teleport that names the transport, which is why `board` answers
`confirmed: false`, `note: boarding unconfirmed` when the next update naming the character states no transport or
none arrives in its three-second window. A boarding packet the server drops without an answer — an offset over 75
yards, or a world position over 533 yards from the server's own — is reported only if such a statement does arrive
and carries no transport block: the session logs
`world: the server stated the character on the ground, not on transport <guid>: the boarding packet was refused`
and ends the ride. Nothing else about the packet is sent twice.
