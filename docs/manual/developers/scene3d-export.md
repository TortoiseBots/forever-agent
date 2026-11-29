---
type: Command
title: The 3D scene export
description: How `scene3d-export` turns the user's own game client into the 3D view's scene folder: the flags, the files it writes, the scene frame and the limits.
tags: [command, dashboard, 3d, client, terrain]
status: draft
generated: { by: forever-agent docs, at: 2026-11-29T13:30:00Z }
sources:
  - id: cmd
    resource: cmd/forever-agent/scene3d_cmd.go
  - id: export
    resource: internal/scene3d/export.go
  - id: terrain
    resource: internal/scene3d/terrain.go
  - id: api
    resource: internal/scene3d/api.go
  - id: minis
    resource: internal/scene3d/mini.go
  - id: characters
    resource: internal/scene3d/character.go
  - id: worlddb
    resource: internal/worlddb/display.go
  - id: cdn
    resource: internal/casc/cdn.go
---

# What it is

`scene3d-export` reads the game client the operator owns and writes the files the 3D view draws: the terrain of a
map's grid tiles as GLB, textured with the map's own minimap picture, and the placement of every building, prop and
wall shell on them. No client file is copied, committed or distributed; the output folder is local, generated once,
and the [3D view data format](view3d-data-format.md) describes how a viewer reads it.

The command needs two folders: the CASC install (`.build.info` and `Data/`) and the server's extracted `dbc/<locale>`
folder, whose `Map.db2` names each map's WDT. The install alone does not know a map's WDT: its files are addressed
by FileDataID, and a modern install carries no listfile to turn a map name into one.

# Usage

```
forever-agent scene3d-export --install DIR --db2 DIR (--map ID (--tiles r:c,... | --around x,y [--radius N]) | --instances all|dungeons|raids|ID,... | --character FILE)
    [--with terrain,wmo,m2] [--minis ID,...|all-on-map] [--all-tiles] [--world-dsn DSN] [--cdn-cache DIR] [--no-cdn] [--product P] [--out DIR]
```

| Flag | Meaning |
|---|---|
| `--install DIR` | The CASC install folder, holding `.build.info`; read only. |
| `--db2 DIR` | The server's `dbc/<locale>` folder holding `Map.db2`. |
| `--map ID` | The map id. `0` is a real map (Eastern Kingdoms), so the flag is always given. |
| `--instances WHAT` | Instead of `--map`: every party map (`dungeons`), every raid map (`raids`), both (`all`), or a comma separated list of ids. Each instance exports all the ADT tiles its WDT names and its WDT-level WMO. |
| `--character FILE` | Instead of a map: build one dressed character from a JSON spec (see [Dressed characters](#dressed-characters)) into `<out>/characters/<hash>.glb` and print the path. |
| `--tiles r:c,...` | Tiles by grid row and column, the server's `MMMM_<row>_<col>.mmtile` numbers (0-63). |
| `--around x,y` | Instead of a tile list: the tiles around the world position, in game yards (x north, y west). |
| `--radius N` | With `--around`: whole tiles on each side of the position's tile (default 1; `0` is that tile). |
| `--all-tiles` | Export every tile the WDT names, for an instance with an outdoor part. `--instances` sets it. |
| `--with PARTS` | What to write, comma separated: `terrain`, `wmo`, `m2` (default all three). |
| `--minis ID,...` | Miniatures by `CreatureDisplayInfo` id. `all-on-map` asks the world database for the creatures that spawn on the map. |
| `--race-minis` | Also write the playable races' base models as `minis/race-<race>-<gender>.glb`. |
| `--world-dsn DSN` | MySQL connection string of the ForeverCore world database, read only; default from `FOREVER_WORLD_DSN`. Without it `--minis all-on-map` writes nothing; a failed query is a warning and the scene still exports. |
| `--cdn-cache DIR` | Where a streamed install's missing files (textures) are fetched and cached; default `~/forever-agent/cdn-cache`. |
| `--no-cdn` | Read only the install's local files; a file the streamed install lacks then stays untextured. |
| `--product P` | The `.build.info` row when several products are installed. |
| `--out DIR` | Base folder; the files go to `<out>/<map>/`. Default `~/forever-agent/scene3d`. |

A map with a WDT-level WMO (a dungeon such as Ragefire Chasm) needs no tile selection: with neither `--tiles` nor
`--around` the command exports that one placement list. Any other map without a selection is a usage error.

Exit codes: `0` everything asked for was written or already there, `1` a tile or model failed (each line names it, and
the files that did succeed stay), `2` a usage error before the client is opened.

# The folder

```
<out>/<map>/
  index.json                 what the folder holds
  terrain/<row>_<col>.glb    one grid tile
  placements/<row>_<col>.json
  placements/global.json     only for a map with a WDT-level WMO
  wmo/<fdid>.glb             one WMO root (with --with wmo)
  m2/<fdid>.glb              one static model (with --with m2)
  minis/<displayId>.glb      one animated creature (with --minis)
  minis/race-<race>-<gender>.glb
characters/<hash>.glb        one dressed character (with --character), outside the map folders
```

`index.json` is the list the viewer trusts:

```json
{"version":1,"map":389,"build":"1.60.1.71139","tiles":[],"global":true,"wmo":[109483],"m2":[],"minis":[2007,11609]}
```

* `tiles` names the tiles that have a `terrain/<row>_<col>.glb`, row first; a requested tile the client has no ADT
  for is not listed.
* `global` says the map has a WDT-level WMO.
* `wmo`, `m2` and `minis` list every model the folder should hold. The terrain exporter writes the lists from the
  placements; the WMO and M2 exporters merge the models their own pass discovered (`AddIndexModels`), so a later
  terrain-only run never drops them, and the minis pass merges the displays it wrote.
* `build` is the client's `.build.info` version.

A placement file is a list, `[]` when the tile has none, so the viewer never has to tell "no placements" from "no
file":

```json
[{"kind":"wmo","fdid":109483,"pos":[0,0,0],"rot":[0,0,0,1],"scale":1},
 {"kind":"m2","fdid":201774,"pos":[1144.2467,46.738,4657.2397],"rot":[-0.029,0.391,0.163,-0.905],"scale":1.3994}]
```

`kind` is `wmo` or `m2`; `fdid` is the file the view loads; `pos` and `rot` (a unit quaternion, x y z w) place it in
the scene frame; `scale` is uniform. A WMO's default doodad set is included as its own `m2` placements, already
composed with the WMO instance, so the viewer only applies the fields it is given.

# The scene frame

Everything is in the frame the existing 3D view uses (see the [data format](view3d-data-format.md)): the game's
x north, y west, z up turned to `(x, z, -y)`, so up is `+y`, north is `+x`, west is `-z`, and one unit is a yard. A
heading of 0 points north and grows toward the west. Terrain vertices and model vertices carry absolute world
coordinates; no node transform moves them.

# The terrain tile

One ADT tile is 16 x 16 chunks of 33.3 yards; each chunk is the client's 145-vertex grid (9 x 9 corners plus the 8 x 8
cell centres). The client fans four triangles from each cell centre to its corners, and the export does the same, so
the surface has the client's shape rather than a coarser corner-only mesh. Chunk heights are the header's base height
plus the MCVT delta; normals are derived from the height field; the client's hole mask (both the old 4 x 4 form and
the high-resolution 8 x 8 one) cuts the holes' cells. A tile is one material, textured by the tile's own minimap BLP
(512 px, downscaled if a client ever ships a larger one), mapped from the tile's north-west corner. A tile whose
minimap is not installed is written untextured with a flat colour instead of failing.

The reader is defensive about the tile it was handed: every chunk's own header position must fall inside the
requested tile, and duplicate chunk indices are refused. Both mistakes would otherwise draw a neighbour's ground or
double geometry, and both are silent in a rendered scene.

An instance map's WDT can name placeholder ADT tiles whose whole height field is empty (base height 0, no terrain
heights): the world terrain left behind when the instance was cut out. Those tiles are not written; drawing them
would put a sea-level plane under a dungeon that stands hundreds of yards above it. A terrain GLB from an older run
is removed when the tile turns out to be a placeholder.

# The models

`--with wmo` writes one GLB per placed WMO root: every render group merged, one primitive per used material and
ceiling/non-ceiling face, the textures embedded as PNG. Each group is its own node with `{group, interior, flags,
min, max}` extras, and each primitive carries `{group, material, ceiling}`, so a viewer hides the roofs of a dungeon
without any client data. A material whose texture the install lacks keeps the WMO's own diffuse colour.

`--with m2` writes one static GLB per placed model, skin 0 only, textures embedded; a particle-only model is logged
and skipped.

`--minis` writes one skinned GLB per `CreatureDisplayInfo`: the model's bones and the clips it has (`Stand`, `Walk`,
`Run`, `Attack`, `SpellCast`, `Death`, `Dead`), one identity inverse bind matrix per joint, and the display's replaceable
textures. A miniature above 15,000 triangles or one whose bones live in a `.skel` file is refused and listed; the rest
of the map still exports. A character model carries every customization patch as its own skin section; the export keeps
a naked character's set (all body parts, the first hair/facial variant of each group, and the "none" variant `xx01` of
each clothing group) instead of drawing every robe and tabard at once.

`--race-minis` adds the playable races' classic base models, with the default skin and hair texture. A race whose
modern model is a `.skel` skeleton uses that classic model; it is the same one the character creation screen's oldest
preset shows.

# Dressed characters

`--character FILE` reads a JSON spec and writes `<out>/characters/<hash>.glb`, where the hash is the first 16 bytes of
the SHA-256 of the spec, so the same character is built once. The spec is the one the 3D view's dashboard sends:

```json
{"race":2,"gender":0,"class":1,
 "customizations":[{"optionId":19,"choiceId":353},{"optionId":22,"choiceId":415}],
 "items":[{"slot":"head","displayId":31260},{"slot":"chest","displayId":31021},{"slot":"mainhand","displayId":23904}]}
```

`race` is 1-12 and `gender` 0 (male) or 1 (female). A customisation is a `ChrCustomizationChoice`: the option it is
under and the choice id. An item names its `slot` (`head`, `shoulder`, `chest`, `shirt`, `waist`, `legs`, `feet`,
`wrist`, `hands`, `back`, `tabard`, `mainhand`, `offhand`, `shield` or `ranged`) and either an `ItemDisplayInfo` id as
`displayId` or an `ItemAppearance` id as `itemAppearanceId`. A slot name the export does not know is a usage error, and
so is an item with neither id.

The body is the race's classic base model (the one `--race-minis` uses), because the modern playable models keep their
skeleton in a `.skel` file this exporter does not read. The item region textures (arm, hand, torso, leg and foot
sections of `ItemDisplayInfoMaterialRes`) are composited into a 512 x 512 skin atlas over the race's classic skin; the
gear's geoset groups switch the gloves, boots, sleeves, legs, robe, tabard, cloak and belt patches; and the helm,
shoulders and held weapon models are placed at the M2 attachment points (helm, shoulder left/right, hand left/right,
shield) of the stand pose. The skin and hair colours are taken from the choice swatches relative to the option's
default, because the classic atlas is a baked texture: modern face and hair-style art does not fit its UV layout, so
those choices only switch the classic geoset variants they name. A character above 30,000 triangles is refused.

# Limits and re-runs

* One run exports at most 256 tiles: the view streams 49 around its focus, and a whole continent is far too large.
* The export is idempotent. A terrain GLB that exists is kept (delete it to rebuild that tile); a placement file is
  rewritten only when its content changes, so a later `--with wmo` pass can add the doodads it discovers.
* Files are written through a temporary file and renamed, so an interrupted run leaves no half GLB that the next
  run would keep.
* Without `--with wmo` or `--with m2` the placements still list the models, but their GLBs are not written; the
  viewer then has nothing to draw for them until the matching pass runs.
