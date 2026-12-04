---
type: Guide
title: Navmesh and maps
description: The mmap files every check and walk plans on, how the two generations differ, and the commands that draw maps, extract minimaps and read client data.
tags: [dungeons, navmesh, maps, minimaps]
status: stable
generated: { by: forever-agent docs, at: 2026-12-04T03:10:00Z }
sources:
  - id: planner
    resource: internal/navmesh/planner.go
  - id: format
    resource: internal/navmesh/format.go
  - id: path-check
    resource: cmd/forever-agent/path_check_cmd.go
  - id: forever-path
    resource: cmd/forever-agent/forever_path.go
  - id: foreverpath
    resource: internal/navmesh/foreverpath.go
  - id: path-parity-cmd
    resource: cmd/forever-agent/forever_path_parity.go
  - id: path-parity-answer
    resource: cmd/forever-agent/path_parity_answer.go
  - id: minimap-cmd
    resource: cmd/forever-agent/minimap_cmd.go
  - id: minimap-meta
    resource: internal/minimap/tiles.go
  - id: minimap-slots
    resource: internal/dashboard/minimap.go
  - id: casc-cat
    resource: cmd/forever-agent/casc_cmd.go
  - id: mapart-bake-cmd
    resource: cmd/forever-agent/mapart_bake_cmd.go
  - id: mapart-bake
    resource: internal/mapart/bake.go
  - id: mapart-maps
    resource: internal/mapart/maps.go
  - id: mapart-fill
    resource: internal/mapart/atlasfill.go
  - id: map-cmd
    resource: cmd/forever-agent/map_cmd.go
  - id: run-map
    resource: cmd/forever-agent/forever_runmap.go
  - id: run-map-adapter
    resource: internal/forever/runmap/runmap.go
---

# The mesh is the server's own

Every walk the agent plans and every offline check in this area runs on the server's own navmesh, the `mmaps`
folder its `PathFinder` reads, through the core's own Detour sources. The agent does not keep a second model of the
world: if a point is walkable in the mesh, it is walkable for the server's bots, and the plan checks and the live
walker agree because they read the same tiles.

Copy the folder the server uses (its `data/mmaps`, roughly 0.5 GB for the instance maps) and pass it as `--mmaps`
(or `mmaps_dir` in the agent's settings). The planner reads tiles on demand and keeps at most 64 loaded, so a full
folder costs nothing until a map is asked for.

# Two generations

| | 1.12 ancestor (`MaNGOS`) | ForeverCore (`Forever`) |
|---|---|---|
| Map file | `NNN.mmap`: a raw 28-byte `dtNavMeshParams` | `MMMM.mmap`: 40-byte header (magic `MMAP`, generator version 16, `dtNavMeshParams`, off-mesh count) |
| Tiles | `NNNYYXX.mmtile`, generator version 6 | `MMMM_XX_YY.mmtile`, generator version 16 |
| Tile payload | Detour version 7, 64-bit polygon refs | the same |
| Selected by | `navmesh.NewPlanner` | `navmesh.NewForeverPlanner` (the commands' `--forever`) |

The format is never guessed from the folder. A 16-format folder named as a 1.12 one fails on the map header and
the other way round, rather than being half read. The two generations also spend the polygon flag bits differently
(the 1.12 filter for a player on foot is ground and water in, lava, slime and steep out; the Forever pair differs,
where 0x02 is steep and 0x10 is road), which is why the planner applies each generation's own walk filter and why a
Forever mesh must never be queried with the 1.12 constants.

Errors you will see: `navmesh: this forever-agent was built without cgo, so it has no Detour engine` (rebuild with
`CGO_ENABLED=1` and a C++ compiler) and, when a map has no files, the check saying that the mesh cannot answer.

# Paths, floors and line of sight

- A planned path has a status: `complete`, `partial` (it ends at the reachable point nearest the goal) or
  `no_path`, with a reason.
- Its points are Detour's straight-path corners, the first the start and the last the goal; ground samples every
  4 yd between corners let a walk keep to the floor.
- For an instance map that has no tile of its own for a grid, a Forever planner reads the parent map's tile
  instead: the server's own parent-map rule, given as `--parent MAP=PARENT` (repeatable) or by the command's
  default.
- `Raycast` is a walkability ray, not true line of sight: the agent has no vmaps. The plan check uses it for
  physics-like gaps and says so.
- The server's own path query can be replayed: `ServerPath` plus `ServerMoveVerdict` answer from the same tiles the
  way the core's `PathGenerator` does. A hop the offline planner accepts and the server refuses shows up as
  `server unreachable`.
- On a ForeverCore mesh the replay is ForeverCore's own query: `ForeverServerPath` fills the same answer from a fresh
  `PathGenerator` (smoothed 4-yd points, the bot player's or a real player's budgets). `plan-check --forever` and the
  dashboard's plan check ask it per hop and report `server partial`, `server nopath` and `server end off` with the
  point and the distance; they are warnings unless `plan-check --server-strict` asks for failures, and a replay that
  cannot run at all is the warning `server query failed`. A single hop's raw answer is `forever path-check --server`.

# Avoid boxes

Some ground kills although the mesh calls it plain ground: Ragefire Chasm's lava basin is under a yard deep, and
the mesh generator flags a liquid only where it is at least the agent's height deep. A plan's `avoid` boxes mark
those regions: a polygon at least a quarter of whose area lies inside a box gets the magma flag, so every query
keeps out of it, and no point of the plan may stand in one. The plan check reports `in an avoid box` and `cut by an
avoid box`; the drivers neither summon a bot onto nor raise a body in one.

# path-check

Replays one hop with both queries, which is how a live refusal is reproduced offline from the logged position:

```bash
forever-agent path-check --mmaps DIR --map N [--json] [--ray] -- X1 Y1 Z1 X2 Y2 Z2
```

It prints the offline path (status, length, reason) and the server's answer (type, verdict, actual end, how short it
came, start and end distance); `--ray` adds the walkability ray (`known`, `clear`, hit distance). Exit `0` on a
replayed hop, `1` when a query itself fails (no tiles, no engine), `2` on a usage error. Note that `path-check` reads
the 1.12 format only; for a ForeverCore mesh use `plan-check --forever` or `forever route-walk`. `forever-agent help`
marks it `[Turtle only; Forever: forever path-check]`; it reads files only, so it refuses no server.

# forever path-check

Replays one hop on a ForeverCore mmaps folder: the client's corner route the walker uses and, with
`--server`, the query the server itself answers for a bot.

```bash
forever-agent forever path-check --navmesh DIR --map N --from X,Y,Z --to X,Y,Z \
    [--parent MAP=PARENT[,..]] [--server-filter] [--server [--slope-coefficient F] [--real-player]]
```

Without `--server` the output is the corner route: `complete`, `partial` or `none`, its corner count,
its length, the nav flags it crosses and its points. `--server-filter` moves that route from the safe
walk filter to `PathGenerator`'s player filter (ground, steep, water, lava and road; nothing excluded).
Exit `0` on a route, `5` when the hop is `none` or a query fails (the world-refused code), `2` on
a usage error.

With `--server` those lines come first, then ForeverCore's own answer:

```text
path-check: server path: type 0x01 (normal), 19 point(s), 19 poly(s), 68.2 yd
path-check: server end 48.00 48.00 0.00 (0.0 yd from the goal)
path-check: server point 0/19: 12.00 12.00 0.00
```

- `type` is the core's raw `PATHFIND_*` bit set, with the names it holds joined by `|`:

  | Bit | Name | Meaning |
  |---|---|---|
  | `0x01` | `normal` | the corridor reaches the goal |
  | `0x02` | `shortcut` | the 2-point straight line; a failed smooth path sets it with `nopath` (`0x0A`) |
  | `0x04` | `incomplete` | the path ends short of the goal |
  | `0x08` | `nopath` | no corridor; the 2-point shortcut is returned |
  | `0x10` | `not_using_path` | a map tile is missing for an end |
  | `0x20` | `short` | the path is as long as its limit |
  | `0x40` | `far_from_poly_start` | the start is over 7 yd from its polygon |
  | `0x80` | `far_from_poly_end` | the goal is over 7 yd from its polygon |

- `poly(s)` is the polygon corridor's length; a shortcut has none.
- `server end` is the last smooth point, which is what the server would walk to (the goal when the
  type is `normal`), and its distance from the asked goal. Each point follows as
  `server point i/n: x y z`.

`--server` exits `5` when the type has `nopath`, else `0`. `--slope-coefficient` and `--real-player`
need `--server`.

- `--slope-coefficient` is the server's `Pathfinding.SlopeCoefficient` (default `0`, off): with `1.0`
  a 30-degree segment costs 1.3 times its length and a 60-degree one 1.6, capped at 2.0, so the query
  prefers a longer flat route over a short steep one. Values outside `0..10` are refused.
- `--real-player` asks with a real player's (or a creature's) budgets: 74 polygons and 74 points
  instead of a bot player's 512 and 512.

The server's answer is a SMOOTH path: 4-yd steps with a 0.3-yd steering slop, a corridor from its own
polygon search, and its budgets and partial-keep rules. It can therefore be shorter than the goal, or
`incomplete`, where the corner route is complete; the two ends and the type say where it stopped.
Start and goal more than 7 yd from the mesh are clamped to their polygon's surface and flagged
`far_from_poly_start`/`far_from_poly_end`.

Known differences from the live server:

- No terrain height normalization: Z is the mesh Z, while the server drops a path point up to 6 yd onto
  the terrain.
- No dive or straight swim for a destination under water: the server builds that leg from terrain and
  liquid samples (`BuildPointPath`), so its path reaches a point below the water polygons; the replay
  ends on the surface polygon.
- No liquid-route avoidance: for a bot whose liquid policy says so, the module has `CalculatePath`
  search a land-only route and keep it when it is dry (`PlayerbotV2Scripts.cpp`'s
  `PathGenerator::SetLiquidRouteCheck`); the replay keeps the first route, liquid polygons included.
- No closed-door avoidance: the module installs `PathGenerator::SetClosedDoorCheck`, so a bot's path
  leaves out the polygon under a closed door and searches again (and answers `nopath` when the goal is
  only behind one); the navmesh has no door state, so the replay's corridor crosses the door.
- No swim-depth adjustment: the module installs `PathGenerator::SetWaterRouteAdjust`, which lowers a
  bot's deep-water points to its swim z instead of the water polygon's surface; the replay keeps the
  surface Z.
- No previous corridor: each replay is the module's fresh `PathGenerator` for one hop.

# forever path-parity

The live counterpart of `forever path-check --server`: on a running server, the GM's own `.mmap path` answer is
the same fresh `PathGenerator` query, asked from the GM's selected unit to the GM's position. The command drives
one serve slot hop by hop and compares that answer with the offline `ForeverServerPath` replay of the same hop;
the flags, the per-hop order and the record are on [plan tools](plan-tools.md#forever-path-parity).

The command's answer is the one the core prints, with the target and the player named:

```text
mmap path:
<target>'s path to <player>:
Building: SmoothPath
Result: true - Length: 19 - Type: 1
StartPosition     (12.000, 34.000, 5.000)
EndPosition       (56.000, 78.000, 5.000)
ActualEndPosition (55.900, 77.900, 5.100)
```

`Length` is the smoothed point count (`pointPath.size()`), `Type` is the decimal `PATHFIND_*` bit set, and the three
positions are the start the query used, the destination it was asked for and the path's actual end. The answer names
the target because the core falls back to the player itself when the selected unit cannot be resolved; the parity
command refuses such a hop instead of comparing it. `NavMesh not loaded for current map.` is the refusal a map
without a loaded mesh gives.

# minimap-extract

Extracts the in-game minimaps of maps from the client, for the dashboard's map layer and for the route pictures of
`plan-diff`.

```bash
forever-agent minimap-extract --client <Data dir> --out <dir> [--maps 70,209|all-instances] [--mmaps DIR] \
    [--prefer minimap,worldmap,navmesh] [--list] [--verbose]
forever-agent minimap-extract --forever (--client <extract dir> | --casc <install> [--product P] --wmo-block-yards YD) \
    --db2 <dbc dir> --out <dir> [--maps ...] [--mmaps DIR]
forever-agent minimap-extract --forever --casc <install> --db2 <dbc dir> --maps <id> --wmo-probe
```

- `--client` is the 1.12 client's `Data` folder (its MPQ archives, read only); with `--forever` it is an outside
  CASC extractor's listfile-named folder.
- `--forever` needs `--db2`, the server's extracted `dbc/<locale>` folder holding `Map.db2`; `--casc` reads the
  install directly and replaces `--client`.
- `--maps` takes ids or `all-instances` (every dungeon and raid of `Map.dbc`). `--out` gets `<map>.png` and
  `<map>.json` per map; each layer also keeps `<map>.<kind>.png` and, for another floor, `<map>.<kind>-<n>f.png`
  with its `.json`.
- `--prefer` is the order of sources for the main picture: `minimap` (the terrain tiles, and the client's indoor WMO
  tiles), `worldmap` (the map picture of the area) and `navmesh` (a height-shaded render of the server's floor).
  Default: `worldmap,minimap,navmesh`, and with `--forever` `minimap,navmesh`.
- `--list` reports what each map would get and writes nothing.
- `--wmo-probe` (with `--forever --casc`) prints the map's root WMO, its groups' boxes and the WMO minimap texture
  blocks with the block size they imply; it writes nothing. Measure that size once per client and pass it as
  `--wmo-block-yards` for an indoor map.

The `.json` beside each picture says where the pixels lie in world coordinates: `map`, `name`, `source`, `width`,
`height`, `px_per_yard`, the world edges `north`, `south`, `west`, `east`, the tile count, `from` (`terrain`, `wmo`
or `terrain+wmo`) and an optional one-line `note` about a known gap in the picture.

# Dashboard picture slots

`forever-agent dashboard --minimap-dir DIR` gives the page three picture slots for each map, in this order: the world
map, the minimap and the navmesh. A world map with several floors adds one slot per floor directly after the main
world-map slot. `GET /api/minimap/<map id>` answers the list as JSON; each slot carries `name` (what the picker
shows: `World map`, `World map 2f`, `Minimap`, `Navmesh`), `source`, `kind`, `floor`, `label`, `available`, `reason`
(only when it is unavailable), and when a picture is there `url`, `x`, `y`, `w` and `h`, the picture's rectangle in
the drawing plane.

A slot the folder has no picture for stays in the list with `available: false` and a one-line `reason`, so
"Minimap (none)" says why instead of disappearing. The reason is the one in `<map id>.status.json` beside the pictures
when that file names the kind, else the agent's built-in line for it:

| Slot | Built-in reason when the folder has no picture |
|---|---|
| World map | `No world map picture: the client has no WorldMapArea row for this map` |
| Minimap | `No minimap picture: indoor dungeon (the client draws it from WMO tiles, which minimap-extract does not compose yet)` |
| Navmesh | `No navmesh picture: minimap-extract ran without --mmaps, or the server has no mmaps for this map` |

`<map id>.status.json` maps a kind to its line: `{"minimap": {"reason": "..."}, "navmesh": {"reason": "..."}}`. Only
`worldmap`, `minimap` and `navmesh` are read, and an empty reason is ignored, so the built-in line stands. The file is
folder-local and never served as a file; it must be a regular file whose resolved path stays inside the folder, at
most 64 KiB. A malformed or oversized file gives no reasons at all. Control characters in a reason become spaces and
the text is cut at 160 characters. A reason is not private: it is returned by `GET /api/minimap/<map id>` and shown
in the page's picker, so write text that every viewer of the dashboard may read.

An empty folder still answers the three unavailable slots. The agent checks `--minimap-dir` once at startup: a path
that is not a folder then is dropped with a stderr note, and every `GET /api/minimap/<map id>` in that run answers
404, just as it does for an id in the path that is not an unsigned 32-bit decimal integer. A folder that is removed
after startup is not checked again: the route still answers 200 with the three unavailable slots. A picture is
served from `/minimap/<map id>[.<kind>[-<n>f]].png`; `<map id>.status.json` is never served.

# Map art

`forever-agent dashboard --map-art DIR` adds a second, optional backdrop under the plan: pictures baked at more
than one zoom, so a zoomed-in view keeps detail past the world map's own resolution (an atlas of tiles, capital
floor plans). The folder is shared by every map and holds one `<map id>.json` manifest per map plus the PNGs it
names, each path relative to the folder:

```json
{"map": 0, "name": "Eastern Kingdoms", "layers": [
  {"id": "atlas", "label": "Drawn world map (atlas)", "max_ypp": 12,
   "tiles": [{"file": "atlas/20_4.png", "x": -16000, "y": -7466.6, "w": 1421.6, "h": 1421.7}]}]}
```

`x` and `y` are the picture's top-left corner and `w` and `h` its size, in the drawing plane's yards — the same
rectangle `OverlayRect` gives a minimap picture, so a tile sits exactly where the world map under it sits.
`max_ypp` is the coarsest view the layer is drawn at, in yards per pixel (12 draws it only when zoomed in past
12 yd/px); a layer without it draws at every zoom. Layers draw in the order they are listed, the first furthest
back: the art grows over the picture slot the picker chose and stays under the plan, the grid and the markers. A
base layer is drawn first, then every layer the zoom allows, the coarsest first, so detail lands on its base and a
capital's floor plan lands on the atlas tiles.

`style` is optional: `"terrain"` for the client's own terrain tiles, `"atlas"` for the hand-drawn world map. A
layer without it is drawn in both styles. The map bar's `Terrain | Atlas` buttons pick one style for every map and
the choice is kept in the browser's local storage; Terrain is the default.

## The world frame

`<DIR>/world.json` puts both continents on one canvas: the size of the client's world map in pixels and, for each
continent, its own `UiMapAssignment` frame — the numbers the game uses to stand the player's arrow on its world
map — and a terrain picture cropped to its land:

```json
{"w": 1002, "h": 668, "atlas": "world_atlas.png", "continents": [
  {"map": 0, "name": "Eastern Kingdoms", "terrain": "world_crop_0.png",
   "frame": [-16000, -7466.7, 6933.3, 8000, 0.5505, 0.0994, 0.8966, 0.8691]}]}
```

The page draws the world frame while the view is further out than 12 yards per pixel: `world_atlas.png` (the
client's parchment, both continents and the Maelstrom) in Atlas style, or each continent's terrain crop placed on
its own frame in Terrain style. The plan goes through its continent's frame, so it lands on the right landmass.
Zooming in past 12 yd/px hands the frame to the continent under the cursor at the same scale; zooming out past it
returns to the two-continent view, fitted, as the map opens. Without `world.json` a map is drawn at every zoom, as
before.

## Zone names and the zone under the cursor

`<DIR>/zones.json` holds one box per zone (name, depth, and the `Region` rectangle in yards).
`<DIR>/zone_shapes.json` holds the add-on's own 33.3-yard cell raster — one UiMap per cell — and the rings of every
zone. Both are served as they are: `GET /api/mapdata/zones` and `GET /api/mapdata/zone-shapes`;
`GET /api/mapdata/world` serves `world.json`. Each answers 404 with a one-line `reason` when the folder has no such
file, reads through an `os.Root` anchored at the folder like every other served file, and refuses a file over 8 MB.

A zone's name sits at the zone's own centre, never on the visible slice of it, and is dropped rather than moved
when it would overlap a name already placed: the smallest box places first, a container (`depth` below 2) is never
named, and a zone needs 52x20 px of itself on screen to earn a name. The zone under the cursor comes from the cell
raster, never from the box, and is filled and stroked as its own rings. The character's own zone is in the card's
header (`· in Elwynn Forest`): at a close zoom the zone under it fills the map and its centre is off screen.

`GET /api/mapart` answers the index the page offers: `{maps: [{map, name}]}` for the lowest 64 valid manifest
ids the folder holds, each read from its `<map id>.json` alone (a broken low id does not fill a slot, and the scan
itself is bounded). `GET /api/mapart/<map id>` answers the manifest as `{map, name, layers: [{id, label, style, max_ypp, tiles: [{url, x, y, w, h}]}]}`.
`GET /mapart/<map id>/<file>.png` serves one picture: only a `.png` inside the folder that the map's own manifest
or `world.json` names (the world frame's atlas and each continent's land crop are listed in `world.json` alone,
cached by that file's size and time). Every read and every served picture opens through an `os.Root` anchored at
the folder, so the name is resolved and the file opened in one step — a link swapped in after a check cannot point
outside it. A dashboard started without the flag, a map the folder has no manifest for, and a picture neither file
names all answer 404 with a one-line `reason`, and the page draws nothing: the folder is optional throughout, and
the manifest is read on each request, so a re-extract needs no restart.

## Building the folder

`tools/mapart/export_mapart.py` bakes the folder from a client extract: the minimap tile set (`maps.json`,
`atlas.json`, `city.json`, `minimap/`, `atlas/`, `city/`, `world_<map id>.png`, `atlas_fill_<map id>.png`,
`zone/947_full.png`) together with the add-on's `zones.json` and `zone_shapes.json`. It writes one `<map id>.json`
per map with the PNGs it names, `world.json` with each continent's frame and land crop, and copies the two zone files;
a `.mapart-stamp` marker records that the folder came from this tool.

```
python tools/mapart/export_mapart.py --map-dir <extract> --out <folder>
python tools/mapart/export_mapart.py --map-dir <extract> --out <folder> --check
```

`--maps` narrows the export; maps with a world frame are always included. A rebuild is built and verified in a
unique staging folder beside `--out`, carrying the export stamp and a staging marker that names that exact `--out`
from the moment it is made, and swapped in only when it passes, so a failed run leaves the previous export in
place. `--out` must be empty or carry the stamp this tool wrote: the stamp holds the tool's own name, so a file of
that name from somewhere else is refused. Neither `--map-dir` nor `--out` may name a path the tool reserves for
itself (`…mapart-old`, `…mapart-lock`, `…mapart-build-…`), so no command can publish an export into a folder the
next rebuild manages. The destination is checked again just before the swap, and a folder that appeared or changed
while the build ran is kept, never deleted. One export runs per `--out` at a time; a lock file beside the folder
enforces it. The next run removes a killed run's staging folder only when its marker names this `--out` (a finished
export published under a similar name is left alone), puts a parked previous export back only when that folder
carries the stamp, and refuses a `--map-dir` that sits inside any path it manages. `--check` runs the verification
alone: every manifest is held to the dashboard's own rules, so a layer with no tiles (a map with no capital art,
say) fails here instead of becoming a map the page silently drops.

The pictures come from the game client and are never committed: the folder is produced locally and passed to
`forever-agent dashboard --map-art DIR` at run time.

## Baking the map folder (client only)

`forever-agent mapart-bake` produces that source folder from the game client and the server's DB2 alone: no
add-on export, no extracted client files. It reads `Map.db2` for each map's `WdtFileDataID`, the WDT's MAID chunk
for the minimap FileDataIDs, the ADT area raster behind `zone_shapes.json`, and the map-art tables
(`UiMapAssignment`, `UiMapXMapArt`, `UiMapArtTile`, `WorldMapOverlay`) through the native CASC reader.

```bash
forever-agent mapart-bake --casc <install dir> --product wowf --db2 <dbc dir> --out <folder> --maps 0,1
forever-agent mapart-bake --out <folder> --maps 0,1 --check
```

`--casc` is the CASC install folder holding `.build.info`, `--product` picks its build row, `--db2` is the
server's `dbc/<locale>` folder holding `Map.db2`, and `--maps` is a comma separated list of Map.db2 ids.
`--out` must not exist or be empty; `--verbose` logs every phase and every skipped tile; `--check` reads a
finished folder and writes nothing. A wrong `--casc` or `--db2` is a usage error before anything is read.

The folder carries `maps.json` with `minimap/<FileDataID>.png` and `world_<map id>.png`, `atlas.json` with
`atlas/<ui map>_0.png`, `city.json` with `city/<ui map>.png`, `zone/947_full.png`, `zones.json`,
`zone_shapes.json` and `atlas_fill_<map id>.png` — the inputs the exporter above reads.

Maps 0 and 1 keep the frames the dashboard's markers and atlas art were calibrated to (map 0 the known
WorldMapArea bounds, map 1 UiMapAssignment 947's Kalimdor rectangle, the client's own parchment); every other
map's frame is the union of its tiles, so nothing is stretched. Each map's `world.frame` is that map's UiMap 947
assignment and `world.crop` is the land box of the base picture at the 0.5/99.5 percentile of brightness.

`atlas_fill_<id>.png` is the layer under the atlas tiles: every atlas tile is drawn into the map's frame, and a
hole that the painted art encloses is repainted from `world_<id>.png`, feathered at the edge; open sea stays
transparent. A client atlas that is fully opaque leaves the file fully transparent, which is valid.

The bake writes into a private staging folder beside `--out`, named after the destination
(`<folder base>.mapart-bake-XXXX`, created with `os.MkdirTemp`, so the name is exclusive and another run's folder
is never reused or removed), and `<folder>` itself stays absent or empty until the end. `--out` must be a real
folder name: a symlink is refused, and only a real, empty folder is removed to make room for the rename. Before publishing it holds the staged tree to the same check `--check` runs (base pictures at their `art`
size, every `maps.json` tile file, every atlas and city picture, `zone/947_full.png`, and `zone_shapes.json`'s
maps 0 and 1 when either was baked), makes it readable as a plain folder (0755 directories, 0644 files — the
staging folder is private to the bake), then moves it into place with one directory rename, after checking the
destination once more. A bake that fails before publishing leaves `--out` exactly as it was; one that fails while
publishing keeps its finished tree and names that folder, so the same command can simply be run again. A bake that
exits 0 has everything the exporter reads.

`--maps` is meant for the continents. A map that is not on the world map (an instance) has no atlas art, so the
bake refuses it with `map <id> has no atlas tiles` and leaves `--out` empty. Sea trim in `zone_shapes.json` stays
off unless a `mobs*.json` dump is present: the shapes then carry the raw raster, with no coastal trim.

The pictures come from the game client and stay local: nothing from the install or the DB2 is written to the
repository.

# casc-cat

Writes one file out of a CASC install by FileDataID — the live check for the native reader of the encoding and root
tables:

```bash
forever-agent casc-cat --install <install dir> [--product P] --fdid N --out FILE
```

`--install` is the folder holding `.build.info`; `--product` picks its row when several are active; `--out` must not
exist yet. On success it prints `casc-cat: FileDataID N, B bytes`. A read or open failure exits `1` and leaves no
file behind.

# Drawing a run: map

Draws a run as a top-down map: one SVG per floor, and with `--html` a single-file replay with a time slider. The
positions come from a capture, botwatch samples or both; the navmesh can be the background; a plan can be drawn over
it.

`map` is Turtle-only: `forever-agent help` marks it `[Turtle only; Forever: forever run-map]`. It reads files only,
so it refuses no server; a Forever run's map is `forever run-map` (below).

```bash
forever-agent map [--capture FILE] [--events FILE] [--report FILE] [--botwatch FILE [--members a,b]] \
    [--plan dungeons/x.json] [--out run.svg] [--html] [--force] [--config FILE | --mmaps DIR] \
    [--map N] [--box x0,y0,x1,y1] [--from RFC3339] [--to RFC3339] [--pad YD] \
    [--floors auto|off|z1,z2] [--background=false] [--width PX]
```

| Flag | Default | Meaning |
|---|---|---|
| `--out` | `map.svg` | The SVG; a map of several floors writes `NAME-f1.svg`, `NAME-f2.svg`, … |
| `--html` | off | Also write the replay next to the SVG with `.html` for its extension. |
| `--mmaps` | from `mmaps_dir` | The mesh for the background. |
| `--map` | busiest map | The map to draw. |
| `--box` | whole run | Draw this area only, in game coordinates. |
| `--pad` | 25 yd | Yards of margin round what the run covers. |
| `--floors` | `auto` | Split floors from the mesh, `off`, or explicit heights such as `-30,-10`. |
| `--background=false` | on | Leave the floor render out (smaller, quicker). |
| `--width` | 960 | The longest side in pixels. |

`--from`/`--to` (RFC 3339) draw one stretch of a long run.

# Drawing a watch: forever run-map

Draws a finished (or cut-off) `dungeon-watch` folder — its trace, summary and optional combat log — with no login
and no server, or a serve record (`forever serve --record`, see [the serve](../daemon/serve.md#recording-a-session))
for an open-world session. The same writer runs after a watch with `dungeon-watch --map`.

```bash
forever-agent forever run-map DIR [--plan FILE] [--navmesh DIR [--parent MAP=PARENT[,..]]] [--out NAME.svg] \
    [--html] [--names] [--floors auto|off|z1,z2] [--width PX] [--from-s S] [--to-s S] [--force]
```

- `--plan` defaults to the summary's plan name under `dungeons/`. A serve record has no summary, so it has no
  plan to read; the flag is still accepted for a one-map record and refused for a multi-map one.
- `--out` is one file name written into `DIR` (no path separator, no `..`); the default is `<run id>.svg`.
- `--names` labels the routes with the characters' names; the default labels the party slots, so a report shares
  no character name.
- `--navmesh` adds the floor background; without it the map has none and says so.
- `--from-s`/`--to-s` keep one stretch of the trace.

A watch's frames carry no map, so its plan names the map. A serve record's frames carry the character's own map: the
map id comes from them, no flag is needed, and a record that changes map is drawn one map per output, named
`NAME-map<ID>.svg` (and `NAME-map<ID>.html` with `--html`). Without a plan there is no overlay (no plan legs or
packs), and the note says `no plan: route and units only`; the route and the units seen are drawn.
