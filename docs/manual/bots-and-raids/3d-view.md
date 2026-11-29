---
type: Guide
title: Watch the agent in 3D
description: Open the dashboard's 3D view, follow a running serve or replay a recorded run, understand the markers and the camera, and know what stage 1 does not draw yet.
tags: [bots-and-raids, dashboard, 3d, replay]
status: draft
generated: { by: forever-agent docs, at: 2026-11-25T04:30:00Z }
sources:
  - id: view3d-go
    resource: internal/dashboard/view3d.go
  - id: view3d-core
    resource: internal/dashboard/static/view3d/core.js
  - id: view3d-page
    resource: internal/dashboard/static/view3d/view3d.js
  - id: dashboard-cmd
    resource: cmd/forever-agent/dashboard_cmd.go
---

# Watch the agent in 3D

The dashboard's 3D view draws the ground the agent can walk on as a shaded surface, with the party and the hostile
creatures on it as markers, and follows the agent as it moves. When
[`forever-agent scene3d-export`](../developers/view3d-data-format.md) has written the map's art from your own game
client, it draws that instead: terrain with its textures, the buildings and the dungeon's walls, with the creatures
standing in them. It works in a dungeon and in the open world, because its fallback is built from the same
walkable-map tiles (the server's `mmaps`) the agent already uses for pathfinding.

Open it from the dashboard's header (**3D view**), or go to `/view3d/` on the dashboard's address. The page is a
self-contained component under `internal/dashboard/static/view3d/`; another dashboard can serve the same folder and
feed it the same data (the format is in [the 3D view data format](../developers/view3d-data-format.md)).

## 1. Start the dashboard with the navmesh

The scene needs the navmesh folder of the server the runs use, the same one the plan view takes, and the folder of
run records a replay reads:

```sh
forever-agent dashboard --mmaps-dir <walk-dir>/mmaps --mmaps-format forever --records-dir <run-records>
```

`--mmaps-format` is `forever` for ForeverCore's v16 files and `turtle` for the 1.12 ancestor's v6 files; it is never
guessed from the folder. Without `--mmaps-dir` the page still opens but says
`no navmesh: start the dashboard with --mmaps-dir ...` instead of a scene. `--records-dir` defaults to
`~/forever-agent/tests`; the replay reads only folders inside it.

The generated art, when you exported it, is the folder `--scene3d-dir` names (default `~/forever-agent/scene3d`);
the page reads `index.json` first and, for a map with no export, keeps the walkable mesh and says nothing. A
dashboard started without the flag still serves the page: the 3D view then only has the navmesh.

## 2. Generated terrain, buildings, dungeon walls and unit minis

`forever-agent scene3d-export` (see [the data format](../developers/view3d-data-format.md)) reads your own game
client and writes a folder per map: one GLB per terrain tile, the placement lists, one GLB per WMO and M2, and the
unit models under `minis/`. The 3D view loads the tiles around the focus, the way it streams the navmesh, and adds:

* **Terrain**: the textured ADT tiles, at the game's own world positions, so they line up with the navmesh and the
  tokens. A tile the exporter did not write keeps the walkable mesh, so a half-exported map still has ground.
* **Buildings and dungeon walls**: the WMO placements. A dungeon map (a WDT-level WMO) has one
  `placements/global.json`; its interior is drawn in its own frame, and the walkable mesh under it is the fallback.
* **Doodads and props**: the M2 placements, including the ones inside a WMO. They are cached by file data id, so a
  forest of the same tree model is one download.
* **Unit minis**: a skinned model per unit, from `minis/race-<race>-<gender>.glb` for a player or bot and
  `minis/<display_id>.glb` for a creature, drawn at its real size where the token would stand, with the token's ring
  and shadow as its chip. A player is never drawn with a creature display, and a missing race file leaves the token.
  The clip follows the frame: dead → Death (then Dead), casting → SpellCast, an action naming an attack → Attack,
  movement over 4 yd/s → Run, slower → Walk, still → Stand. The model is cloned per unit (a shared skeleton would
  move the whole raid together) and the file is cached by name. A unit with no model keeps its token.
* **Spell icons**: `scene3d-export --icons` writes `icons/<spellId>.png` from the client's own BLP, and a casting
  unit floats that picture over its health bar with a white progress sweep. A spell whose icon is not installed gets
  a neutral grey plate, never a letter.
* **Dungeon cut-away**: the WMO exporter tags each group and ceiling triangle; the page hides the ceilings and the
  floors above the focus, so the elevated camera looks into the rooms instead of at a roof.

The lighting is the raid-replay look: warm ambient, a directional sun with soft shadows on the dungeon geometry, a
warm hemisphere bounce and a slight distance fog; the background is `#11100d`. Every unit stands on a flat coin
token whose ring is its class colour (players), rose red (creatures that fight the party) or cyan (anything else), the
class initial on the face, a soft shadow and a facing notch. The face never turns, so the initial stays readable at
any heading. A dead unit greys and shows a skull. The chosen unit gets a white halo, its target an orange one.

The header toggles follow the art:

* **Walkable overlay**: draws the navmesh over the terrain, transparent, so you can see whether a point is on the
  walkable mesh (green) or not.
* **Models**: hides the M2 props (trees, crates, doodads) and keeps the WMOs (walls, buildings). Off is for a slow
  machine; a dungeon's geometry stays either way.

If your client has not been exported for the map, or the export is from another build, the page still opens on the
navmesh and the tokens — nothing in the repository carries game art.

## 3. Live: follow a running serve

Pick **Live** and the serve slot with the **Agent** list (the list is the dashboard's Forever slots). The page reads
`/api/view3d/live`, which answers from the dashboard's own poll of the slot's `units` (the party and the creatures
around it) every 1.5 s; the page asks for it at most every 2 s, so opening the view adds no load to the agent. Every
marker carries the unit's position, facing, health and current target; the agent's current target is joined to it by a
line.

The status line says **Live** while answers arrive. When the serve stops answering, the markers go and the line says
**No serve: <reason>**; it never shows a scene pinned under a stopped run. The default Overlook camera frames the
party (the chosen unit in third person) across tile borders without a reload, and a map change (an instance portal, a
teleport) reloads the scene for the new map in the same page.

## 4. Replay: watch a recorded run

Pick **Replay** and a record from the **Record** list. A record is one run's folder under `--records-dir` with its
trace (a `.jsonl` file of the `bt-trace` schema, the file `forever dungeon-watch --out` and a run write); a folder
with exactly one trace in it is a record, and so is a folder named after its trace. The timeline below the bar plays,
pauses, seeks and runs at 0.5x, 1x, 2x, 4x or 8x; markers interpolate between the frames, so a 1 s record still moves
smoothly.

The replay opens on `?replay=<record>`, so a link can point at one run. A record with no positions says so in the
status line instead of showing an empty scene.

## 5. What the markers mean

| Marker | What it is |
|---|---|
| Flat coin with a class-coloured ring, the class initial, a name and a health/power plate | The agent's own character (the camera follows it) |
| Same coin in each bot's class colour | Its party members |
| Rose-red ring, dark face | Hostile creatures (the creatures the serve's `units` answer holds within 100 yards, whose faction is hostile to the character; a creature whose faction the server could not name is drawn hostile) |
| Cyan ring | Anything else: a friendly creature, a critter, a player outside the party |
| Unit model instead of the coin face | A unit whose mini (display id or race/gender) is in the folder; the ring and shadow stay as its chip |
| Neutral capsule inside the ring | A unit with no mini model at all: a simple body at a small creature's height, so it still reads as a figure |
| White halo | The chosen unit (click one or press <kbd>Tab</kbd>) |
| Orange halo | The chosen unit's current target |
| Square spell icon with a white sweep, just over the health bar | The unit is casting; the sweep fills with the cast when the frame carries the time, otherwise it pulses |
| Grey square icon | It is casting a spell whose icon was not exported |
| Grey coin with a skull | A corpse |
| Line from the agent | The agent's current target |
| Green line on the ground | The planned path of the leg the run is on, in a replay of a record whose header names a plan the dashboard can read (the plan's own points: the leg's approach point, its waypoints, its target) |

The health plate is a thin bar, red at 0 %, amber at half and green at full, with a strip under it in the power's
colour (mana blue, rage red, energy yellow, focus orange, runic power cyan). The ring is drawn 1.3× its token radius
with a dark outline plus a soft coloured glow and a drop shadow, so units read from the Overlook. The plate, the
cast icon and a shown name keep a bounded on-screen size whatever the zoom: roughly 40-70 px for the plate,
24-40 px for the icon and 60-130 px for a name, while the ring and the unit stay world-sized. The token ring, its
outline, the facing notch, the halo and the plate draw over the geometry, so a unit behind a wall still shows where
it stands and what its numbers are; the mini (or the fallback capsule) is depth-tested and is hidden by a wall. A
name is shown only over the chosen unit, its target and the unit under the pointer; the rest of the raid stays
uncluttered.

A replay frame also carries each bot's facing as the record sampled it, so the notches turn with the characters; a
record written before the orientation was sampled shows no facing, and neither does a unit whose facing was not in
view. The record list names each record's map, map 0 included.

The HTML panels in the corners show the agent's and the target's health and power bars, a cast bar when the frames
carry a cast, the last party chat lines and the agent's last events. Every name is shown as text: a name that holds
markup is displayed exactly as it came.

## 6. Controls

The **Camera** list picks one of four cameras over the same scene:

* **Overlook** (default): an elevated oblique view (about 50° above the horizon) framed on the party and the
  creatures fighting it. The distance follows the group so a five-man pull fills about a third of the frame; drag to
  orbit and wheel to zoom (15-250 yd, a zoom pauses the auto-fit for a moment); **Follow** keeps the frame on the
  group as it moves. Interior dungeon geometry is clipped six yards above the party's floor and any wall between the
  camera and the party is faded to 15 %, so the cave roof and a near wall never hide the fight.
* **Third person**: the camera sits behind the chosen unit, slightly above it, and turns with its facing. Drag left
  to orbit around it, wheel to zoom (3-120 yd), drag right to pan the focus away; **Follow** pulls the focus back to
  the unit. Click a unit, or press <kbd>Tab</kbd> / <kbd>Shift</kbd>+<kbd>Tab</kbd>, to choose another; a wall between
  the unit and the camera pulls the camera in.
* **Free fly**: drag to look, <kbd>W</kbd><kbd>A</kbd><kbd>S</kbd><kbd>D</kbd> to move, <kbd>Q</kbd>/<kbd>E</kbd>
  down/up, <kbd>Shift</kbd> four times faster, wheel for speed. The scene streams around the camera.
* **Top-down**: looks straight down on the chosen unit; drag to turn, wheel to zoom (12-1500 yd).

The header also has:

* **Follow** (on by default): keep the chosen unit in the middle as it walks, across tile borders.
* **Walkable overlay**: draws the navmesh over the generated terrain (transparent) so the walkable surface can be
  read through buildings and walls.
* **Models**: draws the M2 props; unticked, they go and the WMOs stay.
* Replay only: the timeline slider, **Pause**/**Play** and the speed list.

## 7. The limits

* Without an export, the surface is the walkable mesh only: no walls, no floors of buildings, no textures. Stage 2
  reads those from your own local game client with `forever-agent scene3d-export` at run time; nothing from the
  client is in the repository.
* Unit models are drawn for a unit whose frame names its display id or race/gender **and** whose mini was exported.
  The live feed carries them from the daemon's `units` answer. A replay shows minis only when the trace carries the
  same fields; a frame without them draws the token. A model clip plays from the frame, so a still unit stands and a
  moving one walks or runs; there is no attack timing beyond the `action` word.
* There is no combat log: no spell bolts, slashes, combat text or spell-school colours. A cast's icon is the
  client's own picture when `scene3d-export --icons` wrote it, else a neutral plate; the progress sweep is real only
  when the frame carries the cast time (the live feed does not, so it pulses).
* Dungeon textures and unit skins appear once the client files are installed and exported. A partial install falls
  back to the model's own vertex colours or flat colour, as the WMO and mini exporters wrote them; nothing is
  fetched from the network.
* Terrain is loaded around the focus, 49 tiles at a time (about 3.4 km a side), and dropped as the agent moves; the
  open world is far too big to load whole. The WMO, M2 and mini GLBs are loaded once per file data id and reused by
  every placement of that model.
* A tile with no generated GLB keeps the walkable mesh; the two meet at the tile edge, so a partly exported map has
  ground everywhere.
* The live view shows the units the serve's `units` answer holds (within 100 yards of the character, asked with
  `reaction` so each creature is drawn hostile or neutral by its faction); a unit farther away appears when it comes
  in range.
* The planned path is the plan's own polyline, not the navmesh route the run walked: it shows where the leg is meant to
  go, never where the party actually went.
* One scene request carries at most 240,000 triangles; a very busy area is cut to that and the page says the mesh was
  cut.
