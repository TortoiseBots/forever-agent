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
forever-agent scene3d-export --install DIR --db2 DIR [--map ID (--tiles r:c,... | --around x,y [--radius N])] [--with terrain,wmo,m2] [--icons <spellId,...|all-cast>] [--product P] [--out DIR]
```

| Flag | Meaning |
|---|---|
| `--install DIR` | The CASC install folder, holding `.build.info`; read only. |
| `--db2 DIR` | The server's `dbc/<locale>` folder holding `Map.db2` and `SpellMisc.db2`. |
| `--map ID` | The map id. `0` is a real map (Eastern Kingdoms), so the flag is always given when a map is exported. Map 0 is not "unset": only a missing flag is. |
| `--tiles r:c,...` | Tiles by grid row and column, the server's `MMMM_<row>_<col>.mmtile` numbers (0-63). |
| `--around x,y` | Instead of a tile list: the tiles around the world position, in game yards (x north, y west). |
| `--radius N` | With `--around`: whole tiles on each side of the position's tile (default 1; `0` is that tile). |
| `--with PARTS` | What to write, comma separated: `terrain`, `wmo`, `m2` (default all three). |
| `--icons LIST` | Spell icons into `<out>/icons/<spellId>.png`: a comma list of spell ids, or `all-cast` for every `SpellMisc` row with a locally installed icon. May be given without `--map`. |
| `--product P` | The `.build.info` row when several products are installed. |
| `--out DIR` | Base folder; map files go to `<out>/<map>/`, shared models and icons to `<out>/`. Default `~/forever-agent/scene3d`. |

A map with a WDT-level WMO (a dungeon such as Ragefire Chasm) needs no tile selection: with neither `--tiles` nor
`--around` the command exports that one placement list. Any other map without a selection is a usage error.

Exit codes: `0` everything asked for was written or already there, `1` a tile, model or icon failed (each line names
it, and the files that did succeed stay), `2` a usage error before the client is opened.

# Spell icons

`--icons` writes the small spell pictures the 3D view floats over a caster. The client keeps a spell's icon as a BLP
named by `SpellMisc.db2`'s `SpellIconFileDataID`; the command reads the table from `--db2`, decodes the BLP from the
install and writes `icons/<spellId>.png` at 64 px. `all-cast` walks every `SpellMisc` row (the server's table can
hold tens of thousands; only rows whose icon the client holds are written, the rest are counted missing). The export
is idempotent: an existing non-empty PNG is kept. A spell whose icon the partial local install does not hold is
skipped, never fetched from anywhere else, and the viewer draws its neutral fallback plate instead.

The icon table is the same one the daemon queries (`SpellMisc`), and the column is pinned by the client file it
names: on this build field 10 of a row is the icon's FileDataID. A `--db2` folder without `SpellMisc.db2` stops an
icon run with that file name in the error.

# The folder

```
<out>/
  wmo/<fdid>.glb             one WMO root (with --with wmo), shared by every map
  m2/<fdid>.glb              one static model (with --with m2), shared by every map
  minis/<id>.glb             one unit model, shared by every map
  minis/race-<race>-<gender>.glb
  icons/<spellId>.png        one 64 px spell icon (--icons)
  <map>/
    index.json               what the map folder holds
    terrain/<row>_<col>.glb  one grid tile
    placements/<row>_<col>.json
    placements/global.json   only for a map with a WDT-level WMO
```

Models are stored once at the export root because the same file data id is the same model on every map; a viewer
accepts a per-map `wmo/`, `m2/` or `minis/` copy too.

`index.json` is the list the viewer trusts:

```json
{"version":1,"map":389,"build":"1.60.1.71139","tiles":[],"global":true,"wmo":[109483],"m2":[]}
```

* `tiles` names the tiles that have a `terrain/<row>_<col>.glb`, row first; a requested tile the client has no ADT
  for is not listed.
* `global` says the map has a WDT-level WMO.
* `wmo` and `m2` list every model the folder should hold. The terrain exporter writes the lists from the placements;
  the WMO and M2 exporters merge the models their own pass discovered (`AddIndexModels`), so a later terrain-only
  run never drops them.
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

# Limits and re-runs

* One run exports at most 256 tiles: the view streams 49 around its focus, and a whole continent is far too large.
* The export is idempotent. A terrain GLB that exists is kept (delete it to rebuild that tile); a placement file is
  rewritten only when its content changes, so a later `--with wmo` pass can add the doodads it discovers.
* Files are written through a temporary file and renamed, so an interrupted run leaves no half GLB that the next
  run would keep.
* Without `--with wmo` or `--with m2` the placements still list the models, but their GLBs are not written; the
  viewer then has nothing to draw for them until the matching pass runs.
