---
type: Method Reference
title: Items and inventory
description: Read the character's inventory and equipment, move items between slots and bags, use an item, and mount or dismount.
tags: [player-actions, items, inventory, equipment, mounts]
status: stable
generated: { by: forever-agent docs, at: 2026-12-03T03:30:00Z }
sources:
  - id: inventory
    resource: internal/forever/world/inventory.go
  - id: item-methods
    resource: internal/forever/world/serve_item_methods.go
  - id: inventory-act
    resource: internal/forever/world/inventory_act.go
  - id: mount
    resource: internal/forever/world/mount.go
  - id: mount-item
    resource: internal/forever/world/mount_item.go
  - id: items
    resource: internal/forever/items/inventory.go
  - id: player-update
    resource: internal/forever/objects/player_update.go
---

These methods read and change what the character carries: the inventory snapshot, the worn equipment, moving an
item between slots, using an item, and mounting. They work on the world model the session keeps from the items the
server sent, so a call never wakes the server for a read.

Slot numbers are the client's own: equipment 0-18, the four bag slots 30-33, the backpack 35-62 (a character
really has 35-50), the bank 63+ and the buyback 72-83, and the key ring 112-143 (the 144-slot layout of core
0.1.40; an earlier 0.1.39 realm leaves those slots empty). A position is either a bare backpack slot (`45`) or
`container:slot` for an item inside a bag (`30:3` means the fourth slot of the bag in bag slot 30).

# The methods

| Method | Parameters | Returns |
|---|---|---|
| `inv` | none | the full inventory snapshot (read-only) |
| `inventory` | `bags`, `names` | array of item rows |
| `equipment` | `names` | the worn slots, the slots an unconfirmed move touched, and whether an own equipment move can be confirmed |
| `equip` | `item_entry` or `bag` + `slot`, optional `dst`, `bag`/`slot` with `pos_from_server` | the item's row after the move |
| `use_item` | `item_entry` or `bag` + `slot`, `spell_id`, `target` | the item's row |
| `mount` | `spell` or `entry` (+ `spell`) | mount state |
| `dismount` | none | mount state |
| `bank_list` | `guid`, `wait_ms` | the bank's contents |
| `bank_deposit`, `bank_withdraw` | `guid`, `item_entry` or `bag` + `slot`, `wait_ms` | the moved item's bank row |
| `bank_buy_slot` | `guid` | always refused |

# inv

`inv` is the raw snapshot: `known`, `coinage`, `items`, `keyring`, `quest_log`, `free_slot`, `stale`,
`stale_reason`. Each item row is `guid`, `container`, `slot`, `entry`, `count`, `durability`, `max_durability`,
`placed`, `location`, `unconfirmed`. `free_slot` is the first empty backpack slot (0 when the backpack is full or
not known yet).

`keyring` lists the key ring (slots 112-143) as rows of the same shape; those items are not in `items` and never
count as backpack rows. A key-ring row's `location` is `keyring`, an `items` row's is `carried` (or `none` for an
item with no known position), so a reader need not guess from slot ranges whether a row is a key. A key a push
result names in the key ring stays a `keyring` row with `placed: false` until the next snapshot names its slot,
even after the push's short placement window: a key ring slot update the client cannot decode never turns a key
into a backpack row. When the item's own block says it moved into a bag or a backpack slot, that word ends the
key-ring row and the item is listed as carried again.

`stale` means the client lost an inventory change it could not decode: positions may be wrong until the next login
or map change, and `stale_reason` says what was lost. Destructive steps refuse to run on a stale inventory rather
than act on a guessed position. An equipment change is written as a `PlayerData` update naming the `VisibleItems`
entries of the slots it touched, then an `ActivePlayerData` update naming the moved `InvSlots`; the client steps
over those visible-item entries and reads the slots, so an unequip or equip done on the server (a `.tb unequip`,
another player's swap) places the moved item on the client too. On ForeverCore 0.1.40 an equipment change also
carries what its stat recompute writes into the same block: the character sheet's two +hit totals (`UiHitModifier`,
`UiSpellHitModifier`), the melee expertise, the healing-done and spell-power modifiers, the seven-element per-school
damage-done arrays, the weapon multipliers, the combat ratings and `NoReagentCostMask`. Every one of them is a 32-bit
value, so the client steps over each and still reads the slots. Any other field the client does not decode still marks
the slots lost, and so does a block whose values end before the fields its own mask named.

`placed: false` marks an item that arrived after the login snapshot (a purchase, a loot): the item's own block names
no slot, so its position is unknown until the push result that follows the gain, or the next login. `unconfirmed`
marks an item a move just touched whose new position the server has not confirmed yet; the position shown is the
client's guess, and after about two seconds without confirmation the guess expires and the position goes unknown.

# inventory

`inventory` answers the placed backpack rows in slot order, then the bag contents (bag, index) when `bags` is true,
then the items with no known position. `names: true` also fills `name` and `quality` from the item database (one
batch query; a failed lookup leaves the names off rather than failing the call).

| Row field | Meaning |
|---|---|
| `bag` | The container: 255 for the player's own slots, 30-33 for a bag. |
| `slot` | The slot inside that container (255 when unknown). |
| `guid` | The item's GUID. |
| `item_entry` | The item id. |
| `count` | Stack count. |
| `durability`, `max_durability` | Durability, when the item has any. |
| `placed`, `unconfirmed` | See `inv` above. |
| `name`, `quality` | Only with `names: true`. |

The call is refused with `inventory: the character's own create has not arrived yet` until the session is in the
world.

# equipment

`equipment` lists the occupied equipment slots, lowest slot first, and the slots whose view an unconfirmed own move
touched:

| Slot | Name | Slot | Name |
|---|---|---|---|
| 0 | head | 10 | finger1 |
| 1 | neck | 11 | finger2 |
| 2 | shoulders | 12 | trinket1 |
| 3 | body | 13 | trinket2 |
| 4 | chest | 14 | back |
| 5 | waist | 15 | main_hand |
| 6 | legs | 16 | off_hand |
| 7 | feet | 17 | ranged |
| 8 | wrists | 18 | tabard |
| 9 | hands | | |

The answer is an object: `slots` holds one row per occupied slot — `slot`, `slot_name`, `guid`, `item_entry`,
`unconfirmed`, and with `names: true` also `name` and `quality` — and `pending` lists the slots an unconfirmed own move
touched, where an empty slot may still hold an item on the server. `unconfirmed` on a row means the slot's item is a
move this client made that the server has not confirmed: the row is the client's guess, not the server's word. A
reader that needs the server's word for a slot must refuse both an unconfirmed row and a pending slot. The answer's
`equip_moves_confirmed` says whether these rows can confirm an equipment move at all: it is `true` on a realm whose
update layout the client reads (the `InvSlots` behind the equipment answer's `PlayerData` block are decoded), and a
confirmed move leaves neither an unconfirmed row nor a pending slot. A realm whose layout the client does not know
reports `false`, and a slot an own move touched stays pending. A reader that needs the server's word for a slot
still refuses an unconfirmed row and a pending slot; the trials bench's `player_gear`, for one, keeps proving worn
slots from the test kit's own `.tb gear <character> show` (the server's player) and its own undo record of the moves.

The call is refused with `equipment: the character's own create has not arrived yet` until the session is in the
world.

# equip

`equip` moves one item to a worn slot. The item is named by `item_entry` (the first stack whose position the server
confirmed) or by `bag` (default 255, the player's own slots) with `slot`. Passing an optional equipment slot `dst`
(`0-18`) swaps directly into that slot without touching unrelated worn items; without `dst` the step uses the server's
auto-equip so the server chooses the slot (touching existing equipped slots). The server's answer confirms the move
(the slot updates behind it are decoded), so the moved item and any displaced item stop reading `unconfirmed` and no
slot stays `pending`; a layout the client does not know leaves the move unconfirmed as before.

`pos_from_server` (optional, default `false`) names `bag` and `slot` as the position the server's own answer gave
for `item_entry` (for example the `bag=`/`slot=` of a `.tb unequip`), for a piece this client's inventory cannot
place yet. The call sends the swap from that position without resolving a row from the snapshot, and still refuses
a destination that holds another piece when `dst_empty` is set; `expect_guid` is required so the instance is checked
where the model can see it. A position the model shows holding another instance is refused.

One protocol limit is worth knowing: equipping a two-handed weapon can send the off-hand item to a free slot the
client cannot name.

# use_item

`use_item` uses an item's on-use effect. The on-use spell must be given: `spell_id` is required, because the item's
effect row is not a record the client can look up. `target` is an optional unit GUID for a targeted use (a hearth
stone needs none); a unit target must be in the world model.

The call fails with the cast failure's name when the server refuses the use, and answers the item's row otherwise.

# The bank

The bank methods read and move items in the character's bank. `bank_list` opens the banker (`CMSG_BANKER_ACTIVATE`)
and answers the tab bags in the player's slots 63-71 and what is inside them. A deposit or a withdraw needs that
open — the core drops a bank packet whose interaction is not the banker's — and any later NPC window (a vendor's
list, a trainer's, a gossip menu) closes it, so call `bank_list` again before the next move. The banker is a unit in
the world model, within reach, with the banker flag; the methods never walk to one.

| Method | Parameters | Answer |
|---|---|---|
| `bank_list` | `guid` (the banker), `wait_ms` | `{since, ok, event, banker, items[]}`; a row is `guid`, `bag`, `slot`, `item_entry`, `count`, `unconfirmed` |
| `bank_deposit` | `guid`, the carried item by `item_entry` or `bag` + `slot`, `wait_ms` | the same shape, with `item` for the moved row |
| `bank_withdraw` | `guid`, the bank item by `item_entry` or `bag` + `slot` (bank positions), `wait_ms` | the same shape, with `item` |
| `bank_buy_slot` | `guid` | always refused: the client does not read the tab count the core prices a tab from, so it cannot check the price or prove the purchase; buy the tab in the bank window |

A deposit names a carried position (player slots 0-62, or a bag 30-33 and its slot) and refuses an item that is
equipped, a worn bag, or not confirmed in a slot yet. A withdraw names a bank position (player slots 63-71, or a
bank bag 63-71 and its slot); an `item_entry` that sits in the bank more than once is refused, because only `bag`
and `slot` name the stack.

# mount and dismount

`mount` mounts the character. Give `spell` (a mount spell the character knows) or `entry` plus `spell` (a mount item
and its on-use spell). A mount item is a learn item: the use teaches the mount spell and the agent then casts it, so
the result's `learned_spell` names what the item taught. `attempts` is 1 when one use or cast was spent, 0 when the
character was already mounted.

`dismount` cancels the mount aura and answers once the mount display is gone. A character already on foot is
answered without sending anything.

Both are refused on a taxi flight (the display belongs to the flight) and `mount entry=N` alone is refused: the
item's own spell is not guessed.

# Examples

Read the money and every item:

```
forever-agent forever rpc ./slots/ACCOUNT inv '{}'
```

Backpack rows with names, bag contents included:

```
forever-agent forever rpc ./slots/ACCOUNT inventory '{"bags": true, "names": true}'
```

Equip the item in the first backpack slot:

```
forever-agent forever rpc ./slots/ACCOUNT equip '{"slot": 35}'
```

Use a potion whose on-use spell is 4390 (the item is in backpack slot 40):

```
forever-agent forever rpc ./slots/ACCOUNT use_item '{"slot": 40, "spell_id": 4390}'
```

Mount with a spell the character knows:

```
forever-agent forever rpc ./slots/ACCOUNT mount '{"spell": 458}'
```

Dismount:

```
forever-agent forever rpc ./slots/ACCOUNT dismount '{}'
```

# What you see

`inv` answers the snapshot object, `inventory` and `equipment` arrays, and `equip`/`use_item` one item row. `mount`
answers `{mounted, display_id, spell, entry, attempts, learned_spell}`; `dismount` the same shape with only the
mount state filled. Errors are JSON-RPC errors; a server refusal arrives as the message the server gave.

# Common problems

- `equip needs item_entry=<item id> or bag=<container> with slot=<slot>` — the item selector was empty.
- `bag 34 is neither 255 nor a bag slot 30-33` — the container byte is outside the four bag slots.
- `entry 1234 is in 2 stacks; name the one to act on with slot=<position>` — an entry alone is ambiguous.
- `use_item needs spell_id on this server (the item's on-use spell)`.
- `mount: an item mount needs spell= as well (the item's on-use spell)` — see `mount` above.
- `mount: spell N is not one this character knows` — the spell must be in the character's spellbook.
- `entry N is already equipped at slot S` — an item on the character is not equipped again; unequip it first
  (mail, auction and trade also refuse worn items and worn bags).
