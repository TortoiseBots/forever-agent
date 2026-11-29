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
  unit floats that picture beside its head while the cast runs; the cast's progress is the gold dot travelling the
  unit's ring. A spell whose icon is not installed gets a neutral gold diamond, never a letter.
* **Dungeon cut-away**: the WMO exporter tags each group and ceiling triangle; the page hides the ceilings and the
  floors above the focus, so the elevated camera looks into the rooms instead of at a roof.

The look is the dashboard v2's navy + gold: the background is `#070913`, panels and the HUD use `#0b0c16` with
`#e8c46a` gold hairlines, and headings use the Cinzel display face. Lighting is a warm sun with soft shadows, a
warm hemisphere bounce and a slight distance fog. Every unit stands in a **ground decal** ring — a flat unit frame
lying on the floor at its feet, turned to the floor's slope and carrying its health and resource arcs, role pip,
facing notch and cast marker (see section 5) — with its mini or a neutral capsule standing inside it. There is no
coin face and no class initial. A dead unit's arcs and notch go grey; the chosen unit gets a thin gold-light outer
circle. The decal is depth-tested, so the model's legs and walls cover it; a unit that is fully hidden leaves only a
faint see-through ring.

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

## 5. What the unit rings mean

The unit marker is **our** ring, not a game coin: one **ground decal** per unit in the dashboard's navy + gold
language. It lies flat on the floor at the unit's feet, in perspective, and belongs to the world: a downward ray
finds the floor under the unit and the decal turns to that floor's normal (a slope tilts it), sits a few
centimetres above the surface to avoid z-fighting, is sized to the model's footprint (slightly wider than the body)
and is depth-tested, so the model's legs and walls cover it. There is no class-coloured disc and no stack of plates
over every unit.

| Part of the ring | What it says |
|---|---|
| Outer arc | Health, filling clockwise from world north: green at full, amber at half, red at low, on a soft navy track with a thin gold rim and a gentle glow; no hard dark outline |
| Inner thin arc | Resource: mana blue, rage red, energy yellow, focus deep gold, runic power pale cyan |
| Pip at north (12 o'clock) | The party role: a shield for a tank, a cross for a healer, a sword for damage. It is drawn for players and bots only; a creature has no role |
| Notch on the rim | Facing, in the unit's **class colour** (enemy red, neutral dim gold), projected on the floor plane |
| Gold dot travelling the rim | Cast progress; a cast with no timing pulses |
| Rounded gold-framed square beside the head | The spell being cast, from the client's own icon (a gold diamond when the icon was not exported), floating in world space on the unit's right |
| Neutral capsule inside the ring | A unit with no mini model at all: a simple body at a small creature's height |
| Name above the head | On hover only; the selected unit and its target are named in the corner frames |

The marker is the only colour-coded class element; the ring itself is navy and gold. Because the decal is
depth-tested, a wall or the model's legs hide it the way they hide the body. When **both** the body centre and the
head are behind geometry (a faded cut-away wall does not count), the decal switches to a faint see-through copy so
the unit can still be found; its cast icon and hover name are hidden for as long as it is fully hidden. The icon and
the hover name keep a bounded on-screen size whatever the zoom (24-40 px for the icon and 60-130 px for a name); the
ring itself is world-sized from the model's footprint, not clamped in pixels, so it shrinks with distance like the
floor it lies on. Because a floor decal foreshortens, the ring's stroke weights, gold halo and additive floor glow
grow with camera distance, so the arcs keep reading from the Overlook camera without becoming screen-space stickers.

The chosen unit's target line is dashed: **gold** when the chosen unit is on our side, **red** when it is an enemy.
The planned path stays a solid green line.

The page uses the dashboard v2 palette (`#070913`/`#0b0c16` navy, `#e8c46a`/`#fff3cc` gold, `#ede6d6` text) and the
Cinzel display face (SIL OFL, vendored beside the page) for headings and labels; the UI text is the system sans.
A replay frame also carries each bot's facing as the record sampled it, so the notches turn with the characters; a
record written before the orientation was sampled shows no facing, and neither does a unit whose facing was not in
view. The record list names each record's map, map 0 included.

The HTML panels in the corners show **only the selected unit and its target**: one health bar, one resource bar and
the numeric values each. They are the only health bars on screen; no other unit carries a floating bar, a plate or a
separate cast panel, because the selected and target numbers live in these two frames and every other unit's health,
resource and cast progress live on its ring. The name above a head appears on hover only. The panels also keep the
last party chat lines and the selected unit's last events. Every name is shown as text: a name that holds markup is
displayed exactly as it came.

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
  client's own picture when `scene3d-export --icons` wrote it, else a neutral gold diamond; the ring's gold dot
  gives the progress when the frame carries the cast time (the live feed does not, so it pulses).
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
