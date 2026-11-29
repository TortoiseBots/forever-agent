// The 3D view: the walkable mesh around the agent as a shaded surface and, when the folder
// `forever-agent scene3d-export` wrote exists for the map, the terrain, buildings and dungeon walls generated from
// the user's own game client on top of it. Every unit stands in a ground ring decal with a mini or a capsule on it;
// an orbit camera follows the agent. Two modes feed it: live (the dashboard's own poll of a serve slot) and replay (a
// recorded run, with a timeline). The data contract is in docs/manual/developers/view3d-data-format.md; core.js
// holds the pure model, overlay.js the HTML overlay.
import * as THREE from "./three.module.min.js";
import { GLTFLoader } from "./GLTFLoader.js";
import { clone as cloneSkeleton } from "./SkeletonUtils.js";

const Core = window.View3DCore;
const Overlay = window.View3DOverlay;
const $ = (id) => document.getElementById(id);
const POLL_MS = 2000; // the live poll: the dashboard answers from its own cache, this is its read rate
const FOLLOW_RADIUS = 9, FOLLOW_PHI = 0.95, OVERLOOK_RADIUS = 45, OVERLOOK_PHI = 0.7, TOP_PHI = 0.06;

const state = {
  mode: "live", agent: "", record: "", answer: null, scene: null, map: null, sceneKey: "",
  timeline: Core.newTimeline(0), replayFrames: [], lastPoll: 0, focus: new THREE.Vector3(), focusSet: false,
  agentUnit: null, polling: false, ctrl: null,
  index: null, indexMap: null, navTiles: new Map(), terrain: new Map(), terrainLoading: new Set(), terrainMissing: new Set(),
  placements: new Map(), placementLoading: new Set(), placementMissing: new Set(), placed: new Map(), models: new Map(),
  cutGroups: [],
  keys: new Set(), navmeshGone: false, faded: new Map(), lastZoom: 0,
};

// ---------------------------------------------------------------- renderer, camera, lights

const canvas = $("view");
const renderer = new THREE.WebGLRenderer({ canvas, antialias: true });
renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));
renderer.outputColorSpace = THREE.SRGBColorSpace;
renderer.toneMapping = THREE.NoToneMapping;
renderer.shadowMap.enabled = true;
renderer.shadowMap.type = THREE.PCFSoftShadowMap;
renderer.localClippingEnabled = true;

const scene = new THREE.Scene();
scene.background = new THREE.Color(0x070913);
// A slight distance fade only: the cave stays readable, but its far walls sit back.
scene.fog = new THREE.Fog(0x070913, 260, 1000);

const camera = new THREE.PerspectiveCamera(45, 1, 0.5, 4000);
const cam = { radius: OVERLOOK_RADIUS, theta: Math.PI * 0.25, phi: OVERLOOK_PHI, yawOffset: 0, target: new THREE.Vector3() };

// Warm, flat light: ambient, one angled sun with soft shadows, and a cream/brown hemisphere for the cave albedo.
scene.add(new THREE.AmbientLight(0xffffff, 1.6));
const sun = new THREE.DirectionalLight(0xffffff, 1.4);
sun.position.set(-30, 80, 40);
sun.castShadow = true;
sun.shadow.mapSize.set(2048, 2048);
sun.shadow.camera.left = -70;
sun.shadow.camera.right = 70;
sun.shadow.camera.top = 70;
sun.shadow.camera.bottom = -70;
sun.shadow.camera.near = 1;
sun.shadow.camera.far = 300;
sun.shadow.bias = -0.0006;
sun.shadow.normalBias = 0.04;
scene.add(sun, sun.target);
scene.add(new THREE.HemisphereLight(0xfff4e0, 0x6b5a48, 1.2));

const tileGroup = new THREE.Group();    // the navmesh fallback (stage 1) and the walkable overlay
const terrainGroup = new THREE.Group(); // the terrain GLBs of the generated scene
const propGroup = new THREE.Group();    // the WMO and M2 placements on them
const markerGroup = new THREE.Group();
const lineGroup = new THREE.Group();
scene.add(tileGroup, terrainGroup, propGroup, markerGroup, lineGroup);

// Interior WMO geometry is clipped a few yards above the focus floor, so the cave roof and the upper rooms never
// stand between the camera and the party. The constant is the focus's y + 6 and moves with the focus.
const wmoClip = new THREE.Plane(new THREE.Vector3(0, -1, 0), 60);

const targetLine = makeDashedLine("#e8c46a");
const pathLine = makeLine("#55d078", 0.9);
lineGroup.add(targetLine, pathLine);

function makeLine(color, width) {
  const g = new THREE.BufferGeometry();
  g.setAttribute("position", new THREE.BufferAttribute(new Float32Array(6), 3));
  const m = new THREE.LineBasicMaterial({ color, transparent: true, opacity: 0.85, linewidth: width });
  const l = new THREE.Line(g, m);
  l.visible = false;
  return l;
}

function makeDashedLine(color) {
  const g = new THREE.BufferGeometry();
  g.setAttribute("position", new THREE.BufferAttribute(new Float32Array(6), 3));
  const m = new THREE.LineDashedMaterial({ color, dashSize: 1.4, gapSize: 0.9, transparent: true, opacity: 0.9 });
  const l = new THREE.Line(g, m);
  l.visible = false;
  return l;
}

function resize() {
  const w = canvas.clientWidth || 640, h = canvas.clientHeight || 400;
  renderer.setSize(w, h, false);
  camera.aspect = w / Math.max(1, h);
  camera.updateProjectionMatrix();
}
window.addEventListener("resize", resize);

// ---------------------------------------------------------------- orbit controls (mouse and touch)

let drag = null;
canvas.addEventListener("pointerdown", (e) => {
  drag = { x: e.clientX, y: e.clientY, button: e.button, moved: 0, pointer: e.pointerId };
  canvas.setPointerCapture(e.pointerId);
});
canvas.addEventListener("pointerup", (e) => {
  const click = drag && drag.button === 0 && drag.moved < 5;
  drag = null;
  try { canvas.releasePointerCapture(e.pointerId); } catch (_) { /* already released */ }
  if (click) pickUnit(e);
});
canvas.addEventListener("pointermove", (e) => {
  if (!drag) return;
  const dx = e.clientX - drag.x, dy = e.clientY - drag.y;
  drag.x = e.clientX;
  drag.y = e.clientY;
  drag.moved += Math.abs(dx) + Math.abs(dy);
  if (drag.button === 0) {
    if (state.camera === "free") {
      state.freeYaw -= dx * 0.005;
      state.freePitch = Math.max(-1.45, Math.min(1.45, state.freePitch - dy * 0.005));
    } else if (state.camera === "third") {
      cam.yawOffset -= dx * 0.006;
      cam.phi = Math.max(0.2, Math.min(1.45, cam.phi - dy * 0.005));
    } else {
      cam.theta -= dx * 0.006;
      cam.phi = Math.max(0.12, Math.min(1.52, cam.phi - dy * 0.005));
    }
  } else if (state.camera !== "free") {
    // The right button pans the focus over the ground. With Follow on the selected unit pulls it back; with Follow
    // off the camera stays where it was put.
    const k = cam.radius * 0.0016;
    state.focus.x -= Math.cos(cam.theta) * dx * k + Math.sin(cam.theta) * dy * k;
    state.focus.z += Math.sin(cam.theta) * dx * k - Math.cos(cam.theta) * dy * k;
    state.focusSet = true;
  }
});
canvas.addEventListener("wheel", (e) => {
  e.preventDefault();
  const step = Math.sign(e.deltaY);
  if (state.camera === "free") {
    state.flySpeed = Math.max(6, Math.min(320, state.flySpeed * (1 + step * 0.15)));
  } else {
    const lo = state.camera === "overlook" ? 15 : state.camera === "third" ? 3 : 12;
    const hi = state.camera === "overlook" ? 250 : state.camera === "third" ? 120 : 1500;
    cam.radius = Math.max(lo, Math.min(hi, cam.radius * (1 + step * 0.12)));
    state.lastZoom = performance.now();
  }
}, { passive: false });
canvas.addEventListener("contextmenu", (e) => e.preventDefault());

// Keyboard: WASD/QE fly in free mode, Shift is faster, Tab (or Shift-Tab) changes the selected unit.
window.addEventListener("keydown", (e) => {
  const tag = e.target && e.target.tagName;
  if (tag === "INPUT" || tag === "SELECT" || tag === "TEXTAREA") return;
  if (e.key === "Tab") {
    e.preventDefault();
    const n = Core.nextUnit([...state.unitsById.values()], state.selected, e.shiftKey ? -1 : 1);
    if (n) selectUnit(n.id);
    return;
  }
  const k = e.key.toLowerCase();
  if (k === "shift" || "wasdqe".includes(k)) {
    state.keys.add(k === "shift" ? "shift" : k);
    if (state.camera === "free") e.preventDefault();
  }
});
window.addEventListener("keyup", (e) => state.keys.delete(e.key.toLowerCase()));
window.addEventListener("blur", () => state.keys.clear());

// ---------------------------------------------------------------- tiles

const heightLow = new THREE.Color(0x2f4a3c), heightHigh = new THREE.Color(0xd8c79a);

function clearNavTiles() {
  for (const mesh of state.navTiles.values()) {
    tileGroup.remove(mesh);
    mesh.geometry.dispose();
    mesh.material.dispose();
  }
  state.navTiles.clear();
}

function buildTiles(json, url) {
  clearNavTiles();
  const sc = Core.normalizeScene(json);
  state.scene = sc;
  const span = Math.max(1, sc.high - sc.low);
  for (const t of sc.tiles) {
    if (t.missing || !t.vertices.length || !t.indices.length) continue;
    const n = t.vertices.length / 3;
    const pos = new Float32Array(n * 3), col = new Float32Array(n * 3);
    for (let i = 0; i < n; i++) {
      const p = Core.worldPos(t.vertices[i * 3], t.vertices[i * 3 + 1], t.vertices[i * 3 + 2]);
      pos[i * 3] = p.x; pos[i * 3 + 1] = p.y; pos[i * 3 + 2] = p.z;
      const k = Math.max(0, Math.min(1, (t.vertices[i * 3 + 2] - sc.low) / span));
      const c = heightLow.clone().lerp(heightHigh, k);
      col[i * 3] = c.r; col[i * 3 + 1] = c.g; col[i * 3 + 2] = c.b;
    }
    const geo = new THREE.BufferGeometry();
    geo.setAttribute("position", new THREE.BufferAttribute(pos, 3));
    geo.setAttribute("color", new THREE.BufferAttribute(col, 3));
    geo.setIndex(t.indices);
    geo.computeVertexNormals();
    const key = Core.tileKey(t);
    const mesh = new THREE.Mesh(geo, new THREE.MeshLambertMaterial({ vertexColors: true, side: THREE.DoubleSide }));
    mesh.name = "tile " + key;
    mesh.userData.key = key;
    state.navTiles.set(key, mesh);
    tileGroup.add(mesh);
  }
  state.sceneKey = url;
  applyTileVisibility();
  if (sc.note || sc.truncated) setStatus(sc.note || "The mesh was cut to its tile or triangle budget around you.", true);
}

// A navmesh tile is the ground where the generated scene has no terrain GLB for that cell; the overlay turns it on
// everywhere, transparent, so the walkable surface can be read through the art.
function applyTileVisibility() {
  const overlay = $("walk").checked;
  for (const [key, mesh] of state.navTiles) {
    mesh.visible = overlay || !state.terrain.has(key);
    if (mesh.material.transparent !== overlay) {
      mesh.material.transparent = overlay;
      mesh.material.depthWrite = !overlay;
      mesh.material.needsUpdate = true;
    }
    mesh.material.opacity = overlay ? 0.36 : 1;
    mesh.material.color.set(overlay ? 0x63e6be : 0xffffff);
  }
}

async function loadScene(focus) {
  if (state.map == null || state.navmeshGone) return;
  const tiles = Core.selectTiles(focus.x, -focus.z, Core.MAX_TILES);
  const url = Core.sceneURL(state.map, tiles);
  if (url === state.sceneKey) return;
  state.sceneKey = url;
  try {
    const json = await getJSON(url);
    if (state.sceneKey !== url) return; // a newer scene was asked for while this one was in flight
    state.navmeshGone = false;
    buildTiles(json, url);
  } catch (err) {
    if (state.sceneKey !== url) return; // a newer scene was asked for while this one was in flight
    state.sceneKey = "";
    state.navmeshGone = true; // no walkable mesh here: the generated art is the ground
    if (!state.index) setStatus(String(err.message || err), true);
  }
}

// ---------------------------------------------------------------- the generated scene (`forever-agent scene3d-export`)

const gltfLoader = new GLTFLoader(); // one manager for every file: the loader is stateless and safe to share

function loadGLTF(url) {
  return new Promise((resolve, reject) => {
    gltfLoader.load(url, resolve, undefined, reject);
  });
}

function loadGLB(url) {
  return loadGLTF(url).then((g) => g.scene);
}

function disposeTree(obj) {
  obj.traverse((o) => {
    if (!o.isMesh) return;
    o.geometry.dispose();
    for (const m of Array.isArray(o.material) ? o.material : [o.material]) {
      if (!m) continue;
      for (const k of ["map", "normalMap", "emissiveMap", "roughnessMap", "metalnessMap", "aoMap"]) if (m[k]) m[k].dispose();
      m.dispose();
    }
  });
}

// clearScene3D drops one map's art: the terrain tiles, the placed WMOs/M2s and the parsed files. Called on a map
// change only; a changed tile set keeps what is still around the focus.
function clearScene3D() {
  for (const key of [...state.terrain.keys()]) removeTerrain(key);
  for (const key of [...state.placed.keys()]) removePlaced(key);
  for (const p of state.models.values()) p.then((o) => { if (o) disposeTree(o); }, () => {});
  state.models.clear();
  state.placements.clear();
  state.placementLoading.clear();
  state.placementMissing.clear();
  state.terrainLoading.clear();
  state.terrainMissing.clear();
  restoreAllFades();
  state.cutGroups = [];
  state.navmeshGone = false;
  state.index = null;
  state.indexMap = null;
}

// loadScene3D asks for the map's index.json once. A map with no export (404) simply keeps the navmesh; a dashboard
// started without --scene3d-dir (503) keeps it too and says why once.
async function loadScene3D(map) {
  if (map == null || state.indexMap === map) return;
  clearScene3D();
  state.indexMap = map;
  try {
    const json = await getJSON(Core.indexURL(map));
    if (state.indexMap !== map) return;
    state.index = Core.normalizeIndex(json);
    refreshScene3D();
  } catch (err) {
    if (state.indexMap !== map) return;
    if (err && err.status !== 404) setStatus("Scene art: " + String(err.message || err), true);
  }
}

function refreshScene3D() {
  const index = state.index;
  if (!index || state.indexMap !== state.map) return;
  const selected = Core.selectTiles(state.focus.x, -state.focus.z, Core.MAX_TILES);
  const exported = Core.availableTiles(index, selected);
  const keep = new Set(exported.map(Core.tileKey));
  for (const key of [...state.terrain.keys()]) if (!keep.has(key)) removeTerrain(key);
  for (const t of exported) {
    loadTerrain(t);
    loadPlacements(Core.tileKey(t));
  }
  if (index.global) loadPlacements("global");
  for (const key of [...state.placed.keys()]) {
    if (key !== "global" && !keep.has(key)) removePlaced(key);
  }
  applyTileVisibility();
  applyModelToggle();
}

function loadTerrain(t) {
  const key = Core.tileKey(t);
  if (state.terrain.has(key) || state.terrainLoading.has(key) || state.terrainMissing.has(key)) return;
  const map = state.map;
  state.terrainLoading.add(key);
  loadGLB(Core.terrainURL(map, t)).then((obj) => {
    state.terrainLoading.delete(key);
    if (state.indexMap !== map) return;
    obj.name = "terrain " + key;
    obj.traverse((o) => {
      if (!o.isMesh) return;
      o.frustumCulled = true;
      o.receiveShadow = true;
      o.castShadow = false;
      // A terrain tile is a ground sheet: drawn from both sides so an exporter's winding can never hide the ground
      // the page is standing on.
      for (const m of Array.isArray(o.material) ? o.material : [o.material]) if (m) m.side = THREE.DoubleSide;
    });
    terrainGroup.add(obj);
    state.terrain.set(key, obj);
    applyTileVisibility();
  }).catch(() => {
    state.terrainLoading.delete(key);
    if (state.indexMap === map) state.terrainMissing.add(key); // the navmesh stays for this cell
  });
}

function removeTerrain(key) {
  const obj = state.terrain.get(key);
  if (!obj) return;
  terrainGroup.remove(obj);
  disposeTree(obj);
  state.terrain.delete(key);
}

function loadPlacements(key) {
  if (state.placed.has(key) || state.placementLoading.has(key) || state.placementMissing.has(key)) return;
  if (state.placements.has(key)) {
    placeAll(key);
    return;
  }
  const map = state.map;
  const url = key === "global" ? Core.globalPlacementsURL(map) : Core.placementsURL(map, Core.tileOfKey(key));
  state.placementLoading.add(key);
  getJSON(url).then((json) => {
    state.placementLoading.delete(key);
    if (state.indexMap !== map) return;
    state.placements.set(key, Core.normalizePlacements(json));
    placeAll(key);
  }).catch((err) => {
    state.placementLoading.delete(key);
    if (state.indexMap === map && err && err.status === 404) state.placementMissing.add(key);
  });
}

// modelFor caches one decoded GLB per file data id: every placement of that WMO or M2 is a clone of it, so the
// geometry and textures live once. A failed load stays cached as null (the file will not appear again mid-session).
function modelFor(kind, fdid) {
  const key = kind + ":" + fdid;
  let p = state.models.get(key);
  if (!p) {
    const map = state.map;
    p = loadGLB(Core.modelURL(map, kind, fdid)).catch(() => null);
    state.models.set(key, p);
  }
  return p;
}

async function placeAll(key) {
  const list = state.placements.get(key) || [];
  const group = new THREE.Group();
  group.name = "placements " + key;
  state.placed.set(key, group);
  propGroup.add(group);
  for (const p of list) {
    const model = await modelFor(p.kind, p.fdid);
    if (!model) continue;
    if (state.placed.get(key) !== group) return; // the tile left the focus while its models loaded
    const obj = model.clone(true); // the clone shares the cached geometry and materials
    obj.position.set(p.pos[0], p.pos[1], p.pos[2]);
    obj.quaternion.set(p.rot[0], p.rot[1], p.rot[2], p.rot[3]);
    obj.scale.setScalar(p.scale);
    obj.userData.kind = p.kind;
    if (p.kind === "wmo") {
      // The exporter tags each group node with its bounds and each primitive with whether it is a ceiling. Hide the
      // ceilings always, and an upper floor while the focus is below it, so the top-down camera sees into the room.
      const groups = [];
      obj.traverse((o) => {
        if (o.isMesh) {
          o.userData.wmo = true;
          o.castShadow = true;
          o.receiveShadow = true;
          if (o.geometry && o.geometry.userData && o.geometry.userData.ceiling) o.visible = false;
        }
        if (Array.isArray(o.userData.min) && Array.isArray(o.userData.max)) groups.push(o);
      });
      // Interior groups get the horizontal clip, so the roof above the focus never blocks the view; exterior
      // groups (a building's outside shell) are left whole.
      for (const g of groups) {
        state.cutGroups.push({ obj: g, baseY: p.pos[1], minY: Number(g.userData.min[1]) || 0, interior: !!g.userData.interior });
        if (g.userData.interior === false) continue;
        g.traverse((m) => {
          if (!m.isMesh || m.userData.clipped) return;
          m.userData.clipped = true;
          const mats = (Array.isArray(m.material) ? m.material : [m.material]).map((mat) => {
            const c = mat.clone();
            c.clippingPlanes = [wmoClip];
            c.clipShadows = true;
            c.needsUpdate = true;
            return c;
          });
          m.material = Array.isArray(m.material) ? mats : mats[0];
        });
      }
    } else {
      obj.traverse((o) => { if (o.isMesh) { o.castShadow = true; o.receiveShadow = true; } });
    }
    group.add(obj);
  }
  applyModelToggle();
  applyCutaway();
}

// applyCutaway hides the dungeon groups whose lowest point is above the focus plus a margin: the party's floor and
// everything below stay, an upper floor or a roof slab goes, so the elevated camera looks into the room.
function applyCutaway() {
  if (!state.cutGroups.length) return;
  const y = state.focus.y + 3;
  for (const g of state.cutGroups) g.obj.visible = g.baseY + g.minY <= y;
}

// fadeOccluders makes any WMO primitive between the camera and the focus almost transparent (0.15), so a wall that
// survives the clip plane cannot hide the party. Meshes that leave the segment get their material back.
const occluderRay = new THREE.Raycaster();
let nextOcclusion = 0;

function fadeMesh(mesh) {
  if (state.faded.has(mesh)) return;
  const arr = Array.isArray(mesh.material);
  const orig = arr ? mesh.material.slice() : [mesh.material];
  const faded = orig.map((m) => {
    const c = m.clone();
    c.transparent = true;
    c.opacity = 0.15;
    c.depthWrite = false;
    c.needsUpdate = true;
    return c;
  });
  state.faded.set(mesh, { orig, arr });
  mesh.material = arr ? faded : faded[0];
}

function restoreFade(mesh) {
  const saved = state.faded.get(mesh);
  if (!saved) return;
  const now = Array.isArray(mesh.material) ? mesh.material : [mesh.material];
  for (const m of now) m.dispose();
  mesh.material = saved.arr ? saved.orig : saved.orig[0];
  state.faded.delete(mesh);
}

function restoreAllFades() {
  for (const mesh of [...state.faded.keys()]) restoreFade(mesh);
}

function fadeOccluders(now) {
  if (now < nextOcclusion) return;
  nextOcclusion = now + 150;
  if (state.camera === "free") return;
  const from = camera.position, to = cam.target;
  const dir = to.clone().sub(from);
  const dist = dir.length();
  if (dist < 1) return;
  occluderRay.set(from, dir.normalize());
  occluderRay.far = dist;
  const hit = new Set();
  for (const h of occluderRay.intersectObjects(propGroup.children, true)) {
    if (h.object.isMesh && h.object.userData.wmo && h.object.visible) hit.add(h.object);
  }
  for (const mesh of [...state.faded.keys()]) if (!hit.has(mesh)) restoreFade(mesh);
  for (const mesh of hit) fadeMesh(mesh);
}

function removePlaced(key) {
  const group = state.placed.get(key);
  if (!group) return;
  restoreAllFades();
  propGroup.remove(group);
  state.placed.delete(key);
}

// The M2 toggle hides the small models (doodads, props) and keeps the WMOs: a dungeon's walls stay, its clutter can
// go when the machine is slow.
function applyModelToggle() {
  const show = $("models").checked;
  for (const group of state.placed.values()) {
    for (const obj of group.children) obj.visible = show || obj.userData.kind !== "m2";
  }
}

// ---------------------------------------------------------------- markers

const labels = new Map(); // "<kind>|<name>" -> SpriteMaterial
const markers = new Map(); // guid -> marker
const minis = new Map(); // model URL -> Promise<{scene, animations}|null>
const miniMissing = new Set(); // a URL the folder does not hold: not asked again this session

// Our unit ring, in the dashboard's navy + gold language: one ground decal lies flat on the floor at the unit's
// feet (turned to the floor normal), sized to the model's footprint. It carries health (outer arc, clockwise from
// world north), resource (inner arc), the role pip at 12, the facing notch in the class colour and the cast marker.
// The decal is depth-tested, so the model's legs and walls cover it; a faint depth-test-off copy appears only while
// the unit is fully hidden.
const TOKEN = { radius: 0.85, top: 2.2 };
const ICON_PX = [24, 40], BAR_PX = [40, 70], NAME_PX = [60, 130];
const NAVY = "#0b0c16", NAVY_SOFT = "rgba(7,9,19,0.88)", GOLD = "#e8c46a", GOLD_LIGHT = "#fff3cc", GOLD_INK = "#2a1a06";
// The body every token gets when its unit has no mini: a neutral capsule at a small creature's height. It is
// depth-tested like a unit, so a wall hides the body while the faint hidden ring still marks it.
const bodyGeo = new THREE.CapsuleGeometry(0.48, 1.35, 4, 12);

let shadowTexture = null;

function shadowMap() {
  if (shadowTexture) return shadowTexture;
  const c = document.createElement("canvas");
  c.width = c.height = 128;
  const g = c.getContext("2d");
  const grad = g.createRadialGradient(64, 64, 4, 64, 64, 62);
  grad.addColorStop(0, "rgba(0,0,0,0.55)");
  grad.addColorStop(0.65, "rgba(0,0,0,0.28)");
  grad.addColorStop(1, "rgba(0,0,0,0)");
  g.fillStyle = grad;
  g.fillRect(0, 0, 128, 128);
  shadowTexture = new THREE.CanvasTexture(c);
  return shadowTexture;
}

// The soft additive blob under a ring: it lifts the floor a little instead of drawing a painted circle.
let glowTexture = null;
function glowMap() {
  if (glowTexture) return glowTexture;
  const c = document.createElement("canvas");
  c.width = c.height = 128;
  const g = c.getContext("2d");
  const grad = g.createRadialGradient(64, 64, 2, 64, 64, 62);
  grad.addColorStop(0, "rgba(255,243,204,0.55)");
  grad.addColorStop(0.45, "rgba(232,196,106,0.22)");
  grad.addColorStop(1, "rgba(232,196,106,0)");
  g.fillStyle = grad;
  g.fillRect(0, 0, 128, 128);
  glowTexture = new THREE.CanvasTexture(c);
  return glowTexture;
}

function labelMaterial(name, color) {
  const key = color + "|" + name;
  let m = labels.get(key);
  if (m) return m;
  const c = document.createElement("canvas");
  c.width = 512; c.height = 72;
  const g = c.getContext("2d");
  g.font = "600 30px " + getComputedStyle(document.body).fontFamily;
  g.textAlign = "center";
  g.textBaseline = "middle";
  const text = name.length > 32 ? name.slice(0, 31) + "…" : name;
  g.lineWidth = 6;
  g.strokeStyle = "rgba(7,9,19,0.92)";
  g.strokeText(text, 256, 38);
  g.fillStyle = color;
  g.fillText(text, 256, 38);
  const tex = new THREE.CanvasTexture(c);
  tex.colorSpace = THREE.SRGBColorSpace;
  m = new THREE.SpriteMaterial({ map: tex, depthTest: false, transparent: true });
  labels.set(key, m);
  if (labels.size > 400) labels.delete(labels.keys().next().value); // bounded: names are untrusted
  return m;
}

// The ground decal: one 256 px canvas per unit, redrawn only when a value, the role, the selection, the cast or the
// floor-tangent facing moves. It is a plane in the floor, so the arcs foreshorten with the view.
function makeRingDecal() {
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = 256;
  const tex = new THREE.CanvasTexture(canvas);
  tex.colorSpace = THREE.SRGBColorSpace;
  tex.generateMipmaps = false; // the thin arcs must stay crisp at a distance, not average into the floor
  tex.minFilter = THREE.LinearFilter;
  const geom = new THREE.PlaneGeometry(1, 1);
  const mat = new THREE.MeshBasicMaterial({
    map: tex, transparent: true, depthWrite: false, depthTest: true, side: THREE.DoubleSide,
    polygonOffset: true, polygonOffsetFactor: -4, polygonOffsetUnits: -4,
  });
  const mesh = new THREE.Mesh(geom, mat);
  mesh.renderOrder = 2;
  const ghostMat = mat.clone();
  ghostMat.depthTest = false;
  ghostMat.opacity = 0.24;
  const ghost = new THREE.Mesh(geom, ghostMat);
  ghost.renderOrder = 9;
  ghost.visible = false;
  const glow = new THREE.Mesh(new THREE.PlaneGeometry(1, 1), new THREE.MeshBasicMaterial({
    map: glowMap(), color: GOLD, transparent: true, opacity: 0.18, depthWrite: false,
    blending: THREE.AdditiveBlending, side: THREE.DoubleSide,
  }));
  glow.position.z = -0.008;
  glow.renderOrder = 1;
  // The soft contact shadow belongs to the floor too; it is depth-tested so a body or a wall covers it.
  const shadow = new THREE.Mesh(new THREE.PlaneGeometry(1, 1), new THREE.MeshBasicMaterial({
    map: shadowMap(), transparent: true, opacity: 0.5, depthWrite: false, depthTest: true,
    side: THREE.DoubleSide, polygonOffset: true, polygonOffsetFactor: -1, polygonOffsetUnits: -1,
  }));
  shadow.position.z = -0.012;
  shadow.renderOrder = 0;
  const group = new THREE.Group();
  group.add(shadow, glow, mesh, ghost);
  return {
    group, mesh, ghost, glow, shadow, geom, canvas, ctx: canvas.getContext("2d"), tex, radius: 0.62,
    normal: new THREE.Vector3(0, 1, 0), floor: null,
    hp: -1, pw: -1, cast: -1, role: "", sel: false, dead: false, notch: 99, color: "",
  };
}

function roleGlyph(g, role) {
  g.strokeStyle = GOLD;
  g.fillStyle = GOLD;
  g.lineWidth = 4;
  if (role === "tank") {
    g.beginPath();
    g.moveTo(0, -11);
    g.lineTo(10, -6);
    g.lineTo(10, 3);
    g.lineTo(0, 11);
    g.lineTo(-10, 3);
    g.lineTo(-10, -6);
    g.closePath();
    g.fill();
  } else if (role === "heal") {
    g.fillRect(-4, -11, 8, 22);
    g.fillRect(-11, -4, 22, 8);
  } else {
    g.beginPath();
    g.moveTo(-9, 9);
    g.lineTo(9, -9);
    g.lineTo(3, -9);
    g.lineTo(9, -9);
    g.lineTo(9, -3);
    g.stroke();
    g.beginPath();
    g.arc(0, 0, 3, 0, Math.PI * 2);
    g.fill();
  }
}

function drawRingDecal(rec, m, now) {
  const p = rec.ring;
  const hp = Core.fraction(m.hp, m.max_hp);
  const pw = Core.fraction(m.power, m.max_power);
  const cast = m.cast ? Core.castProgress(m.cast, now) : 0;
  const sel = m.id === state.selected;
  const role = m.role_kind || "dps";
  const color = m.dead ? "#6f6857" : Core.unitClassColor(m.kind, m.class);
  // The notch points where the unit faces on the floor: the facing direction projected on the floor plane, measured
  // from the north tangent. Canvas up is north, canvas right is east.
  const north = new THREE.Vector3(1, 0, 0).projectOnPlane(p.normal);
  if (north.lengthSq() < 1e-6) north.set(0, 0, 1); else north.normalize();
  const east = new THREE.Vector3().crossVectors(north, p.normal).normalize();
  const dir = new THREE.Vector3(m.dirX, 0, m.dirZ).projectOnPlane(p.normal);
  const notch = dir.lengthSq() > 1e-6 ? Math.atan2(dir.dot(east), dir.dot(north)) : 0;
  if (p.hp >= 0 && Math.abs(p.hp - hp) < 0.01 && Math.abs(p.pw - pw) < 0.02 && Math.abs(p.cast - cast) < 0.01 &&
      p.role === role && p.sel === sel && p.dead === !!m.dead && Math.abs(p.notch - notch) < 0.04 && p.color === color) {
    return;
  }
  p.hp = hp; p.pw = pw; p.cast = cast; p.role = role; p.sel = sel; p.dead = !!m.dead; p.notch = notch; p.color = color;
  const g = p.ctx, S = 256, c = 128, R = 100;
  g.clearRect(0, 0, S, S);
  // A soft navy track and a thin gold rim, no dark outline.
  g.beginPath(); g.arc(c, c, R, 0, Math.PI * 2);
  g.strokeStyle = "rgba(11,12,22,0.55)"; g.lineWidth = 13; g.stroke();
  g.beginPath(); g.arc(c, c, R + 8, 0, Math.PI * 2);
  g.strokeStyle = "rgba(232,196,106,0.85)"; g.lineWidth = 1.5; g.stroke();
  // Health, clockwise from north; the soft shadow makes the arc glow on the floor.
  if (hp > 0.002) {
    const hc = m.dead ? "#6f6857" : Core.hpColor(hp);
    g.save(); g.shadowColor = hc; g.shadowBlur = 6;
    g.beginPath(); g.arc(c, c, R, -Math.PI / 2, -Math.PI / 2 + hp * Math.PI * 2);
    g.strokeStyle = hc; g.lineWidth = 10; g.stroke(); g.restore();
  }
  // Resource, thin, same start.
  if (m.max_power > 0 && pw > 0.002) {
    const pc = Core.powerColor(m.power_type);
    g.save(); g.shadowColor = pc; g.shadowBlur = 4;
    g.beginPath(); g.arc(c, c, R - 13, -Math.PI / 2, -Math.PI / 2 + pw * Math.PI * 2);
    g.strokeStyle = pc; g.lineWidth = 4; g.stroke(); g.restore();
  }
  // Facing notch in the class colour (enemy red, neutral dim), on the rim, glow instead of a hard stroke.
  g.save(); g.translate(c, c); g.rotate(notch);
  g.beginPath(); g.moveTo(R - 2, -8); g.lineTo(R + 13, 0); g.lineTo(R - 2, 8); g.closePath();
  g.fillStyle = color; g.shadowColor = color; g.shadowBlur = 6; g.fill();
  g.restore();
  // Role pip at 12 o'clock: a gold glyph over the rim; a creature carries no role.
  if (m.kind === "agent" || m.kind === "party") {
    g.save(); g.translate(c, c - R); g.scale(1.45, 1.45);
    g.shadowColor = NAVY; g.shadowBlur = 5;
    roleGlyph(g, m.dead ? "dps" : role);
    g.restore();
  }
  // Cast marker travelling round the rim.
  if (m.cast) {
    const a = -Math.PI / 2 + cast * Math.PI * 2;
    const x = c + Math.cos(a) * R, y = c + Math.sin(a) * R;
    g.save(); g.shadowColor = GOLD_LIGHT; g.shadowBlur = 7;
    g.beginPath(); g.arc(x, y, 5, 0, Math.PI * 2);
    g.fillStyle = GOLD_LIGHT; g.fill(); g.restore();
  }
  // Selection: one thin gold-light circle just outside the rim.
  if (sel) {
    g.beginPath(); g.arc(c, c, R + 13, 0, Math.PI * 2);
    g.strokeStyle = "rgba(255,243,204,0.9)"; g.lineWidth = 1.5; g.stroke();
  }
  p.tex.needsUpdate = true;
}

// A downward ray finds the floor under the unit; the first visible up-facing hit is the floor (a wall is skipped).
const floorRay = new THREE.Raycaster();
const viewRay = new THREE.Raycaster();
const WORLD_UP = new THREE.Vector3(0, 1, 0);
const floorBasis = new THREE.Matrix4();
const floorOrigin = new THREE.Vector3();
const floorDir = new THREE.Vector3(0, -1, 0);

function floorAt(x, y, z) {
  floorOrigin.set(x, y + 0.9, z);
  floorRay.set(floorOrigin, floorDir);
  floorRay.far = 8;
  const hits = floorRay.intersectObjects([terrainGroup, propGroup], true);
  for (const h of hits) {
    if (!h.object.visible) continue;
    const n = h.face ? h.face.normal.clone().transformDirection(h.object.matrixWorld) : WORLD_UP.clone();
    if (n.y < 0.25) continue;
    return { point: h.point.clone(), normal: n.normalize() };
  }
  return { point: new THREE.Vector3(x, y + 0.02, z), normal: WORLD_UP.clone() };
}

// placeRing puts the decal in the floor plane at the unit's feet: the floor hit gives the point and normal, the model
// footprint gives the radius. The ray is throttled: a unit that stands still costs four rays a second.
function placeRing(rec, m, now) {
  const p = rec.ring;
  const ox = m.x + rec.vis.x, oz = m.z + rec.vis.z;
  const moved = !rec.floorRef || Math.abs(ox - rec.floorRef.x) + Math.abs(oz - rec.floorRef.z) > 0.15;
  if (now >= (rec.nextFloor || 0) && (moved || now >= (rec.lastFloor || 0) + 1000)) {
    rec.nextFloor = now + 300;
    rec.lastFloor = now;
    rec.floorRef = { x: ox, z: oz };
    p.floor = floorAt(ox, m.y, oz);
    p.normal.copy(p.floor.normal);
  }
  const fl = p.floor;
  if (!fl) return;
  const north = new THREE.Vector3(1, 0, 0).projectOnPlane(fl.normal);
  if (north.lengthSq() < 1e-6) north.set(0, 0, 1); else north.normalize();
  const east = new THREE.Vector3().crossVectors(north, fl.normal).normalize();
  floorBasis.makeBasis(east, north, fl.normal);
  p.group.position.copy(fl.point).addScaledVector(fl.normal, 0.06);
  p.group.quaternion.setFromRotationMatrix(floorBasis);
  const s = p.radius * 2.55;
  p.mesh.scale.set(s, s, 1);
  p.ghost.scale.set(s, s, 1);
  p.glow.scale.set(p.radius * 3.4, p.radius * 3.4, 1);
  p.shadow.scale.set(p.radius * 2.2, p.radius * 2.2, 1);
}

// A unit is fully hidden when both its body centre and its head are behind geometry; a faded wall does not count.
function blockedFromCamera(target) {
  const origin = camera.position;
  const dir = target.clone().sub(origin);
  const dist = dir.length();
  if (dist < 0.6) return false;
  dir.divideScalar(dist);
  viewRay.set(origin, dir);
  viewRay.far = dist - 0.35;
  const hits = viewRay.intersectObjects([terrainGroup, propGroup], true);
  for (const h of hits) {
    if (!h.object.visible || state.faded.has(h.object)) continue;
    return true;
  }
  return false;
}

function hiddenFromCamera(rec, m) {
  const hx = m.x + rec.vis.x, hz = m.z + rec.vis.z;
  const top = Math.max(rec.top, rec.height || 0);
  const centre = new THREE.Vector3(hx, m.y + Math.min(1.4, Math.max(0.6, top * 0.5)), hz);
  const head = new THREE.Vector3(hx, m.y + top * 0.9, hz);
  return blockedFromCamera(centre) && blockedFromCamera(head);
}

// updateRings refreshes the decals: the style draw at 10 Hz (the cast marker moves even without a new frame), the
// floor ray at 4 Hz, the hidden test at 4 Hz. A hidden unit shows only the faint depth-test-off ring.
let nextRingDraw = 0;
function updateRings(now) {
  const draw = now >= nextRingDraw;
  if (draw) nextRingDraw = now + 100;
  for (const [id, rec] of markers) {
    const m = state.unitsById.get(id);
    if (!m) continue;
    placeRing(rec, m, now);
    if (draw) drawRingDecal(rec, m, now);
    if (now >= (rec.occAt || 0)) {
      rec.occAt = now + 300;
      rec.hidden = hiddenFromCamera(rec, m);
    }
    const hidden = !!rec.hidden;
    rec.ring.ghost.visible = hidden;
    rec.ring.glow.visible = !hidden;
    if (hidden) {
      rec.icon.visible = false;
      rec.vitals.sprite.visible = false;
      rec.label.visible = false;
    } else {
      rec.icon.visible = !!m.cast;
      rec.label.visible = m.id === state.selected;
    }
  }
}

function roundRect(g, x, y, w, h, r) {
  g.beginPath();
  g.moveTo(x + r, y);
  g.arcTo(x + w, y, x + w, y + h, r);
  g.arcTo(x + w, y + h, x, y + h, r);
  g.arcTo(x, y + h, x, y, r);
  g.arcTo(x, y, x + w, y, r);
  g.closePath();
}

// Spell icons in a rounded gold frame, to the side of the unit's head; the frame is ours, the picture is the
// client's icon (a neutral gold diamond when the icon is missing).
const framedIcons = new Map();
const iconPending = new Set();
const textureLoader = new THREE.TextureLoader();
let fallbackFrame = null;

function fallbackIconFrame() {
  if (fallbackFrame) return fallbackFrame;
  const c = document.createElement("canvas");
  c.width = c.height = 128;
  const g = c.getContext("2d");
  g.fillStyle = NAVY; roundRect(g, 4, 4, 120, 120, 22); g.fill();
  g.strokeStyle = GOLD; g.lineWidth = 6; roundRect(g, 4, 4, 120, 120, 22); g.stroke();
  g.save(); g.translate(64, 64); g.rotate(Math.PI / 4);
  g.fillStyle = GOLD; g.fillRect(-14, -14, 28, 28);
  g.restore();
  fallbackFrame = new THREE.CanvasTexture(c);
  fallbackFrame.colorSpace = THREE.SRGBColorSpace;
  return fallbackFrame;
}

function framedIconTexture(id, onLoad) {
  if (!(id > 0)) return fallbackIconFrame();
  const have = framedIcons.get(id);
  if (have) return have;
  if (iconPending.has(id)) return fallbackIconFrame();
  iconPending.add(id);
  textureLoader.load(Core.iconURL(state.map, id), (tex) => {
    const c = document.createElement("canvas");
    c.width = c.height = 128;
    const g = c.getContext("2d");
    g.fillStyle = NAVY; roundRect(g, 4, 4, 120, 120, 22); g.fill();
    const img = tex.image;
    if (img) {
      g.save(); roundRect(g, 12, 12, 104, 104, 16); g.clip();
      g.drawImage(img, 12, 12, 104, 104);
      g.restore();
    }
    g.strokeStyle = GOLD; g.lineWidth = 6; roundRect(g, 4, 4, 120, 120, 22); g.stroke();
    const framed = new THREE.CanvasTexture(c);
    framed.colorSpace = THREE.SRGBColorSpace;
    tex.dispose();
    framedIcons.set(id, framed);
    iconPending.delete(id);
    if (onLoad) onLoad(framed);
  }, undefined, () => {
    framedIcons.set(id, fallbackIconFrame());
    iconPending.delete(id);
  });
  return fallbackIconFrame();
}

// The selected unit's plate (the only per-unit plate): a thin health bar with a power strip, in the navy/gold style.
function makeVitals() {
  const canvas = document.createElement("canvas");
  canvas.width = 256;
  canvas.height = 64;
  const tex = new THREE.CanvasTexture(canvas);
  tex.colorSpace = THREE.SRGBColorSpace;
  const sprite = new THREE.Sprite(new THREE.SpriteMaterial({ map: tex, depthTest: false, transparent: true }));
  sprite.scale.set(1.25, 0.31, 1);
  sprite.renderOrder = 4;
  return { sprite, canvas, ctx: canvas.getContext("2d"), tex, hp: -1, pw: -1, dead: false, powered: false };
}

function drawVitals(rec, m) {
  const v = rec.vitals;
  const hp = Core.fraction(m.hp, m.max_hp);
  const pw = Core.fraction(m.power, m.max_power);
  const dead = !!m.dead;
  const powered = m.max_power > 0;
  if (v.hp >= 0 && Math.abs(v.hp - hp) < 0.01 && Math.abs(v.pw - pw) < 0.02 && v.dead === dead && v.powered === powered) return;
  v.hp = hp; v.pw = pw; v.dead = dead; v.powered = powered;
  const g = v.ctx, W = v.canvas.width;
  g.clearRect(0, 0, W, v.canvas.height);
  g.fillStyle = NAVY_SOFT;
  g.fillRect(4, 6, W - 8, 26);
  g.strokeStyle = "rgba(232,196,106,0.45)";
  g.lineWidth = 2;
  g.strokeRect(4, 6, W - 8, 26);
  g.fillStyle = dead ? "#6f6857" : Core.hpColor(hp);
  g.fillRect(6, 8, (W - 12) * Math.max(0.002, hp), 22);
  if (powered) {
    g.fillStyle = NAVY_SOFT;
    g.fillRect(4, 36, W - 8, 12);
    g.fillStyle = Core.powerColor(m.power_type);
    g.fillRect(6, 38, (W - 12) * Math.max(0.002, pw), 8);
  }
  v.tex.needsUpdate = true;
}

function makeMarker(m) {
  const group = new THREE.Group();
  group.userData.uid = m.id;
  // The ring is a ground decal in the marker group, not a child of the unit: it lies in the floor plane, which the
  // model does not share. The floor ray, the normal and the hidden test live on the ring record.
  const ring = makeRingDecal();
  ring.radius = Core.ringRadius(1.1);
  markerGroup.add(ring.group);
  // A token's body: the mini replaces it when one loads; every other unit still reads as a figure, not a bare ring.
  const body = new THREE.Mesh(bodyGeo, new THREE.MeshStandardMaterial({ color: Core.mixHex(m.token, "#6b7280", 0.45), roughness: 0.85, metalness: 0 }));
  body.position.y = 1.155;
  body.castShadow = true;
  body.receiveShadow = true;
  const label = new THREE.Sprite(labelMaterial(m.name, GOLD_LIGHT));
  label.scale.set(4.2, 0.63, 1);
  label.position.y = TOKEN.top + 1.55;
  label.renderOrder = 5;
  label.visible = false; // names only for the selected unit
  const vitals = makeVitals();
  vitals.sprite.position.y = TOKEN.top + 0.3;
  vitals.sprite.visible = false; // the separate plate is for the selected unit only
  // The cast icon floats next to the head in world space and is depth-tested, so a wall hides it with the unit.
  const icon = new THREE.Sprite(new THREE.SpriteMaterial({ map: fallbackIconFrame(), transparent: true }));
  icon.scale.set(0.8, 0.8, 1);
  icon.position.set(0.9, TOKEN.top + 0.55, 0);
  icon.renderOrder = 6;
  icon.visible = false;
  group.add(body, vitals.sprite, icon, label);
  markerGroup.add(group);
  const rec = {
    group, ring, body, vitals, icon, label,
    bodyBase: Core.mixHex(m.token, "#6b7280", 0.45),
    name: m.name, kind: m.kind, class: m.class, id: m.id, iconId: 0, top: TOKEN.top, height: TOKEN.top,
    vis: { x: 0, z: 0, top: TOKEN.top },
    mini: null, mixer: null, actions: {}, clip: "", deadDone: false, prev: null, prevAt: 0,
  };
  markers.set(m.id, rec);
  return rec;
}

// A miniature from the scene folder: minis/<displayId>.glb, else minis/race-<race>-<gender>.glb. A skinned model is
// cloned with SkeletonUtils (a plain clone shares the skeleton and would move every placement together) and gets its
// own mixer. When every file is missing the token stays.
function attachMini(rec, m) {
  if (rec.miniTried) return;
  const urls = Core.miniPaths(m).map((p) => "/api/view3d/assets/" + p);
  if (!urls.length) return;
  rec.miniTried = true;
  const tryNext = (i) => {
    if (i >= urls.length) return;
    const url = urls[i];
    if (miniMissing.has(url)) return tryNext(i + 1);
    let p = minis.get(url);
    if (!p) {
      p = loadGLTF(url).catch(() => null);
      minis.set(url, p);
    }
    p.then((g) => {
      if (!g) {
        miniMissing.add(url);
        return tryNext(i + 1);
      }
      if (markers.get(m.id) !== rec || rec.mini) return;
      applyMini(rec, g);
    });
  };
  tryNext(0);
}

// applyMini turns one decoded mini into this unit's own animated copy and moves the overhead UI over its head.
function applyMini(rec, g) {
  const obj = cloneSkeleton(g.scene);
  obj.traverse((o) => { if (o.isMesh) o.frustumCulled = true; });
  rec.mixer = new THREE.AnimationMixer(obj);
  rec.actions = {};
  for (const clip of g.animations || []) rec.actions[clip.name] = rec.mixer.clipAction(clip);
  const death = Object.keys(rec.actions).find((n) => n.toLowerCase().startsWith("death"));
  rec.mixer.addEventListener("finished", (e) => {
    if (death && e.action === rec.actions[death]) {
      rec.deadDone = true;
      playClip(rec, "Dead");
    }
  });
  // Measure the model before it joins the group (a world-space Box3 would include the group's map position).
  const box = new THREE.Box3().setFromObject(obj);
  const size = new THREE.Vector3();
  box.getSize(size);
  const top = Math.max(1.6, box.max.y - Math.min(0, box.min.y));
  rec.mini = obj;
  rec.group.add(obj);
  obj.traverse((o) => { if (o.isMesh) { o.castShadow = true; o.receiveShadow = true; } });
  rec.body.visible = false;
  // The ground ring and the contact shadow follow the model footprint: slightly wider than the body.
  rec.ring.radius = Core.ringRadius(Math.min(size.x, size.z));
  rec.top = top;
  rec.height = top;
  playClip(rec, "Stand");
}

// measureMini reads the posed skinned bounds. The exported animation can move the visible body away from the group
// origin, so the ring, the overheads and the hidden test follow the body the viewer actually sees, not the bind pose.
function measureMini(rec) {
  if (!rec.mini) return;
  rec.group.updateWorldMatrix(true, true);
  const box = new THREE.Box3();
  let any = false;
  rec.mini.traverse((o) => {
    if (!o.isMesh || !o.visible) return;
    if (o.isSkinnedMesh) {
      o.computeBoundingBox();
      if (!o.boundingBox) return;
      box.union(o.boundingBox.clone().applyMatrix4(o.matrixWorld));
    } else {
      box.expandByObject(o);
    }
    any = true;
  });
  if (!any || box.isEmpty()) return;
  const gp = rec.group.position;
  rec.vis = {
    x: (box.min.x + box.max.x) / 2 - gp.x,
    z: (box.min.z + box.max.z) / 2 - gp.z,
    top: Math.max(1.5, box.max.y - gp.y),
  };
  rec.top = rec.vis.top;
  const width = Math.max(0.3, Math.min(box.max.x - box.min.x, box.max.z - box.min.z));
  const want = Core.ringRadius(width);
  rec.ring.radius += (want - rec.ring.radius) * 0.2;
}

// playClip switches a mini's animation: the exporter's names first, then a case-insensitive prefix (a clip called
// "Stand02" is a Stand), with a short crossfade. Death plays once and clamps; Dead loops.
function playClip(rec, name) {
  if (!rec.mixer || !name || rec.clip === name) return;
  let action = rec.actions[name];
  if (!action) {
    const key = Object.keys(rec.actions).find((n) => n.toLowerCase().startsWith(name.toLowerCase()));
    if (!key) return;
    action = rec.actions[key];
  }
  const prev = rec.clip ? rec.actions[rec.clip] : null;
  action.reset();
  if (name === "Death") {
    action.setLoop(THREE.LoopOnce, 1);
    action.clampWhenFinished = true;
  } else {
    action.setLoop(THREE.LoopRepeat, Infinity);
  }
  action.play();
  if (prev && prev !== action) prev.crossFadeTo(action, 0.2, false);
  rec.clip = name;
}

function updateMarkers(units) {
  const models = Core.markerModel(units);
  state.unitsById = new Map(models.map((u) => [u.id, u]));
  const seen = new Set();
  let agent = null;
  const now = performance.now();
  for (const m of models) {
    seen.add(m.id);
    let rec = markers.get(m.id);
    if (!rec || rec.name !== m.name || rec.kind !== m.kind || rec.class !== m.class) {
      if (rec) removeMarker(m.id);
      rec = makeMarker(m);
    }
    rec.group.position.set(m.x, m.y, m.z);
    rec.body.material.color.set(m.dead ? "#6f6857" : rec.bodyBase);
    drawVitals(rec, m);
    const cast = m.cast;
    rec.icon.visible = !!cast;
    if (cast && rec.iconId !== cast.id) {
      rec.iconId = cast.id;
      rec.icon.material.map = framedIconTexture(cast.id, (t) => {
        if (rec.iconId === cast.id) {
          rec.icon.material.map = t;
          rec.icon.material.needsUpdate = true;
        }
      });
      rec.icon.material.needsUpdate = true;
    }
    const speed = Core.speedOf(rec.prev, m, (now - rec.prevAt) / 1000);
    rec.prev = { x: m.x, y: m.y, z: m.z };
    rec.prevAt = now;
    attachMini(rec, m);
    if (rec.mini) {
      if (!m.dead) rec.deadDone = false;
      let clip = Core.miniClip(m, speed);
      if (clip === "Death" && rec.deadDone) clip = "Dead";
      playClip(rec, clip);
    }
    if (m.kind === "agent") agent = m;
  }
  for (const id of [...markers.keys()]) if (!seen.has(id)) removeMarker(id);
  if (state.selected && !state.unitsById.has(state.selected)) state.selected = "";
  if (!state.selected && agent) state.selected = agent.id;
  updateLabels();
  updateTargetLabel();
  return agent;
}

// updateLabels shows a name only for the chosen unit; the per-unit plate is the selected unit's alone.
function updateLabels() {
  for (const [id, rec] of markers) {
    rec.label.visible = id === state.selected;
  }
}

// sizeOverheads keeps the cast icon, the selected plate and the name readable at any zoom. The ground ring is
// world-sized now, but the cast icon is a gold-framed square beside the unit's right shoulder (24-40 px) that
// follows the unit's facing, and the selected unit's plate and name are clamped in pixels too.
function sizeOverheads() {
  const h = canvas.clientHeight || 700;
  const perYard = h / (2 * Math.tan((camera.fov * Math.PI) / 360));
  for (const rec of markers.values()) {
    const d = Math.max(1, camera.position.distanceTo(rec.group.position));
    const ppy = perYard / d;
    const iconPx = Math.max(ICON_PX[0], Math.min(ICON_PX[1], 0.8 * ppy));
    const iconW = iconPx / ppy;
    rec.icon.scale.set(iconW, iconW, 1);
    // The unit's right side in world space: forward is (dirX, dirZ), so right is (-dirZ, dirX).
    const m = state.unitsById.get(rec.id);
    const dx = m ? m.dirX : 1, dz = m ? m.dirZ : 0;
    const side = rec.ring.radius * 0.55 + iconW * 0.55;
    const hx = rec.vis.x, hz = rec.vis.z;
    const uiTop = Math.max(rec.top, rec.height || 0);
    rec.icon.position.set(hx - dz * side, uiTop + 0.15, hz + dx * side);
    const sel = rec.id === state.selected;
    rec.vitals.sprite.visible = sel;
    let barY = uiTop + 0.3, barH = 0;
    if (sel) {
      const barPx = Math.max(BAR_PX[0], Math.min(BAR_PX[1], 1.25 * ppy));
      const barW = barPx / ppy;
      barH = barW * 0.31 / 1.25;
      rec.vitals.sprite.scale.set(barW, barH, 1);
      rec.vitals.sprite.position.set(hx, barY, hz);
    }
    const namePx = Math.max(NAME_PX[0], Math.min(NAME_PX[1], 4.2 * ppy));
    const nameW = namePx / ppy;
    const nameH = nameW * 0.63 / 4.2;
    rec.label.scale.set(nameW, nameH, 1);
    const baseY = sel ? barY + barH / 2 : uiTop + 0.6;
    rec.label.position.set(hx, baseY + 0.12 + nameH / 2, hz);
  }
}

function selectedModel() {
  return state.unitsById.get(state.selected) || state.agentUnit;
}

function updateTargetLabel() {
  const u = state.unitsById.get(state.selected);
  const el = $("target");
  if (el) el.textContent = u ? u.name : "";
}

function selectUnit(id) {
  state.selected = id || "";
  cam.yawOffset = 0;
  state.focusSet = false;
  $("follow").checked = true;
  updateTargetLabel();
}

function removeMarkers() {
  for (const id of [...markers.keys()]) removeMarker(id);
  state.unitsById = new Map();
  state.selected = "";
  updateTargetLabel();
}

function removeMarker(id) {
  const rec = markers.get(id);
  if (!rec) return;
  markerGroup.remove(rec.group);
  markerGroup.remove(rec.ring.group);
  rec.ring.mesh.material.map.dispose();
  rec.ring.mesh.material.dispose();
  rec.ring.ghost.material.dispose();
  rec.ring.glow.material.dispose();
  rec.ring.shadow.material.dispose();
  rec.ring.geom.dispose();
  rec.ring.glow.geometry.dispose();
  rec.ring.shadow.geometry.dispose();
  rec.body.material.dispose();
  rec.vitals.sprite.material.map.dispose();
  rec.vitals.sprite.material.dispose();
  rec.icon.material.dispose();
  if (rec.mixer) rec.mixer.stopAllAction();
  markers.delete(id);
}

// drawTargetLine joins the chosen unit to its target: dashed gold for our side, dashed red for an enemy.
function drawTargetLine(units, selected) {
  const target = selected && units.find((u) => u.id === selected.target);
  if (!selected || !target) { targetLine.visible = false; return; }
  targetLine.material.color.set(selected.kind === "hostile" ? "#e5534b" : GOLD);
  const sm = markers.get(selected.id), tm = markers.get(target.id);
  const sx = selected.x + (sm ? sm.vis.x : 0), sz = selected.z + (sm ? sm.vis.z : 0);
  const tx = target.x + (tm ? tm.vis.x : 0), tz = target.z + (tm ? tm.vis.z : 0);
  const p = targetLine.geometry.attributes.position;
  p.setXYZ(0, sx, selected.y + 0.5, sz);
  p.setXYZ(1, tx, target.y + 0.5, tz);
  p.needsUpdate = true;
  targetLine.geometry.computeBoundingSphere();
  targetLine.computeLineDistances();
  targetLine.visible = true;
}

function drawPath(path) {
  if (!path || path.length < 2) { pathLine.visible = false; return; }
  const pts = new Float32Array(path.length * 3);
  path.forEach((p, i) => {
    const q = Core.worldPos(p[0], p[1], p[2]);
    pts[i * 3] = q.x; pts[i * 3 + 1] = q.y + 0.35; pts[i * 3 + 2] = q.z;
  });
  pathLine.geometry.dispose();
  const g = new THREE.BufferGeometry();
  g.setAttribute("position", new THREE.BufferAttribute(pts, 3));
  pathLine.geometry = g;
  pathLine.visible = true;
}

// ---------------------------------------------------------------- camera

// Three cameras over the same scene: third person behind the selected unit, free fly (WASD, mouse look), and
// top-down. The selected unit is the follow target; click one or press Tab to change it.
const CAMERA_MODES = {
  overlook: { radius: OVERLOOK_RADIUS, phi: OVERLOOK_PHI },
  third: { radius: 9, phi: 0.95 },
  top: { radius: 70, phi: TOP_PHI },
  free: { speed: 40 },
};
let cameraMode = "overlook";
state.camera = "overlook";
state.selected = "";
state.unitsById = new Map();
state.flyPos = new THREE.Vector3();
state.flySpeed = CAMERA_MODES.free.speed;
state.freeYaw = 0;
state.freePitch = 0;

function setCameraMode(mode) {
  const next = CAMERA_MODES[mode] ? mode : "third";
  if (cameraMode === next) return;
  const old = CAMERA_MODES[cameraMode];
  if (cameraMode === "free") old.speed = state.flySpeed;
  else { old.radius = cam.radius; old.phi = cam.phi; }
  cameraMode = next;
  state.camera = next;
  const cfg = CAMERA_MODES[next];
  if (next === "free") {
    state.flySpeed = cfg.speed;
    state.flyPos.copy(camera.position);
    state.focus.copy(state.flyPos);
    state.focusSet = true;
    const d = new THREE.Vector3();
    camera.getWorldDirection(d);
    state.freePitch = Math.asin(Math.max(-1, Math.min(1, d.y)));
    state.freeYaw = Math.atan2(-d.x, -d.z);
  } else {
    cam.radius = cfg.radius;
    cam.phi = cfg.phi;
  }
  $("camera").value = next;
}

// groupFocus is the middle of the party, pulled toward the hostiles near it, so the default camera frames a whole
// pull instead of one unit. A raid boss 30 yards off is part of the shot; a mob across the map is not.
function groupFocus() {
  const members = [...state.unitsById.values()].filter((u) => u.kind === "agent" || u.kind === "party");
  if (!members.length) return null;
  const off = (u) => markers.get(u.id) || { vis: { x: 0, z: 0 } };
  let sx = 0, sy = 0, sz = 0;
  for (const u of members) { sx += u.x + off(u).vis.x; sy += u.y; sz += u.z + off(u).vis.z; }
  let n = members.length;
  const mx = sx / n, mz = sz / n;
  for (const u of state.unitsById.values()) {
    if (u.kind !== "hostile") continue;
    if (Math.hypot(u.x - mx, u.z - mz) > 30) continue;
    sx += u.x + off(u).vis.x; sy += u.y; sz += u.z + off(u).vis.z; n++;
  }
  return new THREE.Vector3(sx / n, sy / n + 1.5, sz / n);
}

// updateCamera pulls the focus to the selected unit (third person and top-down) or to the party (overlook) and
// smooths the orbit target. The free camera owns its position; it streams the scene around itself instead.
function updateCamera(dt) {
  if (state.camera === "free") return;
  if (state.camera === "overlook") {
    const g = groupFocus();
    if (g && $("follow").checked) {
      state.focus.lerp(g, Math.min(1, dt * 3));
      state.focusSet = true;
      // Auto-fit: the party and its pull fill about a third of the frame. A wheel zoom pauses this for a moment.
      if (performance.now() - state.lastZoom > 2500) {
        let r = 6;
        for (const u of state.unitsById.values()) {
          const d = Math.hypot(u.x - g.x, u.z - g.z);
          if (d < 45) r = Math.max(r, d + 3);
        }
        const want = Math.max(35, Math.min(85, r * 2.4 + 6));
        cam.radius += (want - cam.radius) * Math.min(1, dt * 1.2);
      }
    }
    cam.target.lerp(state.focus, Math.min(1, dt * 6));
    return;
  }
  const unit = selectedModel();
  if (unit && $("follow").checked) {
    const rec = markers.get(unit.id);
    const ox = rec ? rec.vis.x : 0, oz = rec ? rec.vis.z : 0;
    state.focus.lerp(new THREE.Vector3(unit.x + ox, unit.y + 1.6, unit.z + oz), Math.min(1, dt * 10));
    state.focusSet = true;
  }
  cam.target.lerp(state.focus, Math.min(1, dt * 12));
}

const cameraRay = new THREE.Raycaster();
let cameraRayTick = 0;

// clipThirdCamera pulls the camera in when the terrain or a wall is between the unit and where the orbit put it, so
// a dungeon corner does not hide the party. It runs every few frames: the ray is cheap but not free.
function clipThirdCamera(target, want) {
  if ((cameraRayTick++ & 3) !== 0) return;
  const dir = want.clone().sub(target);
  const dist = dir.length();
  if (dist < 0.5) return;
  dir.normalize();
  cameraRay.set(target, dir);
  cameraRay.far = dist;
  const hits = cameraRay.intersectObjects([terrainGroup, propGroup], true);
  if (hits.length) want.copy(target).addScaledVector(dir, Math.max(0.8, hits[0].distance - 0.4));
}

// updateSun keeps the shadow frustum around the focus: a 140-yard ortho box follows the party, so the soft shadows
// stay sharp where the camera looks instead of stretching over the whole map.
function updateSun() {
  sun.target.position.copy(state.focus);
  sun.position.copy(state.focus).add(new THREE.Vector3(-30, 80, 40));
  sun.target.updateMatrixWorld();
}

function placeCamera(dt) {
  wmoClip.constant = state.focus.y + 6;
  if (state.camera === "free") {
    placeFreeCamera(dt);
    return;
  }
  const unit = selectedModel();
  let theta = cam.theta;
  if (state.camera === "third" && unit) theta = Core.thirdPersonYaw(unit.facing) + cam.yawOffset;
  const r = cam.radius, sp = Math.sin(cam.phi), cp = Math.cos(cam.phi);
  const want = new THREE.Vector3(
    cam.target.x + r * sp * Math.cos(theta),
    cam.target.y + r * cp,
    cam.target.z + r * sp * Math.sin(theta),
  );
  if (state.camera === "third") clipThirdCamera(cam.target, want);
  camera.position.copy(want);
  camera.lookAt(cam.target);
}

function placeFreeCamera(dt) {
  const cosP = Math.cos(state.freePitch);
  const forward = new THREE.Vector3(-Math.sin(state.freeYaw) * cosP, Math.sin(state.freePitch), -Math.cos(state.freeYaw) * cosP);
  const right = new THREE.Vector3(Math.cos(state.freeYaw), 0, -Math.sin(state.freeYaw));
  const move = new THREE.Vector3();
  const k = state.keys;
  if (k.has("w")) move.add(forward);
  if (k.has("s")) move.sub(forward);
  if (k.has("d")) move.add(right);
  if (k.has("a")) move.sub(right);
  if (k.has("e")) move.y += 1;
  if (k.has("q")) move.y -= 1;
  if (move.lengthSq() > 0) {
    state.flyPos.addScaledVector(move.normalize(), state.flySpeed * (k.has("shift") ? 4 : 1) * dt);
    state.focus.copy(state.flyPos);
    state.focusSet = true;
  }
  camera.position.copy(state.flyPos);
  camera.rotation.set(state.freePitch, state.freeYaw, 0, "YXZ");
}

// pickUnit selects the unit nearest a click on screen: projecting every marker is cheaper and steadier than
// raycasting sprites, and it works for a unit whose model is only a capsule.
function unitAt(e) {
  const rect = canvas.getBoundingClientRect();
  const x = e.clientX - rect.left, y = e.clientY - rect.top;
  const v = new THREE.Vector3();
  let best = null, bestD = 44;
  camera.updateMatrixWorld();
  for (const u of state.unitsById.values()) {
    const rec = markers.get(u.id);
    const ox = rec ? rec.vis.x : 0, oz = rec ? rec.vis.z : 0, top = rec ? Math.max(rec.top, rec.height || 0) : 1.6;
    v.set(u.x + ox, u.y + top * 0.55, u.z + oz).project(camera);
    if (v.z < -1 || v.z > 1) continue;
    const sx = (v.x * 0.5 + 0.5) * rect.width, sy = (-v.y * 0.5 + 0.5) * rect.height;
    const d = Math.hypot(sx - x, sy - y);
    if (d < bestD) { bestD = d; best = u.id; }
  }
  return best;
}

function pickUnit(e) {
  const id = unitAt(e);
  if (id) selectUnit(id);
}

// ---------------------------------------------------------------- live and replay

async function getJSON(url, signal) {
  const r = await fetch(url, { cache: "no-store", signal });
  let j = null;
  try { j = await r.json(); } catch (_) { /* not JSON */ }
  if (!r.ok) {
    const err = new Error((j && (j.message || j.reason)) || ("HTTP " + r.status));
    err.status = r.status;
    throw err;
  }
  return j;
}

function applyAnswer(raw) {
  const ans = Core.normalizeAnswer(raw);
  state.answer = ans;
  const map = Core.answerMap(state.map, ans);
  if (map != null && map !== state.map) {
    state.map = map;
    state.sceneKey = "";
    removeMarkers();
    clearNavTiles();
    loadScene3D(map);
    loadScene(state.focus);
  }
  let units = [];
  if (ans.mode === "replay") {
    const at = Core.interpolate(ans.frames, state.timeline.t);
    units = at.units;
    drawPath(at.path);
  } else {
    units = ans.units;
    drawPath([]);
  }
  const agent = updateMarkers(units);
  state.agentUnit = agent;
  if (agent && !state.focusSet) {
    state.focus.set(agent.x, agent.y + 2.2, agent.z);
    state.focusSet = true;
    loadScene(state.focus);
  }
  const model = Core.markerModel(units);
  const chosen = model.find((u) => u.id === state.selected) || model.find((u) => u.kind === "agent");
  drawTargetLine(model, chosen);
  overlay.update({ chat: ans.chat, events: ans.events, notes: ans.notes, units }, state.agent || ans.agent);
  if (ans.mode === "live") {
    setStatus(Core.statusText("live", ans.state, ans.reason, ans.map), ans.state !== "live");
    if (ans.state !== "live") {
      removeMarkers();
      state.agentUnit = null;
      targetLine.visible = false;
    }
  }
}

// One live poll at a time: a slow or stalled answer never stacks another request on top of it, and a mode or
// agent change aborts the one in flight.
async function pollLive() {
  if (state.mode !== "live" || state.polling) return;
  state.polling = true;
  state.ctrl = new AbortController();
  const timer = setTimeout(() => state.ctrl.abort(), 5000);
  try {
    const ans = await getJSON(Core.liveURL(state.agent), state.ctrl.signal);
    applyAnswer(ans);
  } catch (err) {
    if (err && err.name === "AbortError") return;
    setStatus(Core.statusText("live", "no-serve", String(err.message || err), state.map), true);
    removeMarkers();
    state.agentUnit = null;
    overlay.update({ chat: [], events: [], notes: [String(err.message || err)] }, state.agent);
  } finally {
    clearTimeout(timer);
    state.polling = false;
    state.lastPoll = performance.now();
  }
}

async function loadReplay(name) {
  state.record = name;
  setStatus("Loading the run record…", false);
  try {
    const ans = await getJSON(Core.replayURL(name));
    const norm = Core.normalizeAnswer(ans);
    state.timeline = Core.newTimeline(norm.duration);
    state.replayFrames = norm.frames;
    $("timeline").max = String(norm.duration);
    $("timeline").value = "0";
    $("play").textContent = "Pause";
    state.map = Core.answerMap(state.map, norm);
    state.focusSet = false;
    state.sceneKey = "";
    clearNavTiles();
    if (state.map != null) loadScene3D(state.map);
    // The first frame places the focus; its agents and the scene then load around them.
    const first = Core.interpolate(norm.frames, 0);
    const agent = first.units.find((u) => u.kind === "agent") || first.units[0];
    if (agent) {
      const p = Core.worldPos(agent.x, agent.y, agent.z);
      state.focus.set(p.x, p.y + 2.2, p.z);
      state.focusSet = true;
    }
    await loadScene(state.focus);
    applyAnswer(ans);
    const notes = norm.notes.length ? " · " + norm.notes.join(" · ") : "";
    setStatus(Core.statusText("replay", "live", "", state.map) + notes, false);
  } catch (err) {
    setStatus("Replay: " + String(err.message || err), true);
  }
}

async function loadRecords() {
  const sel = $("record");
  try {
    const ans = await getJSON(Core.recordsURL());
    const list = Array.isArray(ans.records) ? ans.records : [];
    sel.replaceChildren();
    if (!list.length) {
      const o = document.createElement("option");
      o.textContent = "No run records";
      o.value = "";
      sel.appendChild(o);
      return;
    }
    for (const r of list) {
      const o = document.createElement("option");
      o.value = r.name;
      o.textContent = Core.recordLabel(r);
      sel.appendChild(o);
    }
    if (state.record) sel.value = state.record;
  } catch (err) {
    const o = document.createElement("option");
    o.textContent = "Records: " + String(err.message || err);
    o.value = "";
    sel.replaceChildren(o);
  }
}

async function loadAgents() {
  const sel = $("agent");
  try {
    const st = await getJSON("/api/state");
    const agents = (st.agents || []).filter((a) => a.kind === "forever");
    sel.replaceChildren();
    if (!agents.length) {
      const o = document.createElement("option");
      o.textContent = "No Forever serve slots";
      o.value = "";
      sel.appendChild(o);
      return;
    }
    for (const a of agents) {
      const o = document.createElement("option");
      o.value = a.id;
      o.textContent = (a.character || a.id) + (a.online ? "" : " (offline)");
      sel.appendChild(o);
    }
    if (state.agent) sel.value = state.agent;
    else state.agent = sel.value;
  } catch (err) {
    const o = document.createElement("option");
    o.textContent = "Agents: " + String(err.message || err);
    o.value = "";
    sel.replaceChildren(o);
  }
}

// ---------------------------------------------------------------- page

const overlay = Overlay.createOverlay(document, $("overlay"));

function setStatus(text, bad) {
  const s = $("status");
  s.textContent = text || "";
  s.className = "v3d-status" + (bad ? " bad" : "");
}

function setMode(mode) {
  if (state.ctrl) state.ctrl.abort();
  state.polling = false;
  state.mode = mode === "replay" ? "replay" : "live";
  $("timelinebox").hidden = state.mode !== "replay";
  $("agentbox").hidden = state.mode !== "live";
  $("recordbox").hidden = state.mode !== "replay";
  removeMarkers();
  state.agentUnit = null;
  state.sceneKey = "";
  state.focusSet = false;
  if (state.mode === "live") {
    loadAgents().then(pollLive);
  } else {
    loadRecords().then(() => {
      const name = state.record || $("record").value;
      if (name) loadReplay(name); else setStatus("Pick a run record to replay", true);
    });
  }
}

$("mode").addEventListener("change", (e) => setMode(e.target.value));
$("agent").addEventListener("change", (e) => {
  if (state.ctrl) state.ctrl.abort();
  state.polling = false;
  state.agent = e.target.value;
  pollLive();
});
$("record").addEventListener("change", (e) => loadReplay(e.target.value));
$("play").addEventListener("click", () => {
  state.timeline = Core.playPause(state.timeline);
  $("play").textContent = state.timeline.playing ? "Pause" : "Play";
});
$("speed").addEventListener("change", (e) => { state.timeline = Core.setRate(state.timeline, e.target.value); });
$("timeline").addEventListener("input", (e) => {
  state.timeline = Core.seek(state.timeline, parseFloat(e.target.value));
  if (state.timeline.ended) $("play").textContent = "Play";
  applyAnswer(state.answer);
});
$("follow").addEventListener("change", () => { state.focusSet = false; });
$("walk").addEventListener("change", applyTileVisibility);
$("models").addEventListener("change", applyModelToggle);
$("camera").addEventListener("change", (e) => setCameraMode(e.target.value));

const params = new URLSearchParams(location.search);
const wantLive = params.get("live"), wantReplay = params.get("replay");
if (wantReplay) {
  state.record = wantReplay;
  $("mode").value = "replay";
  setMode("replay");
} else {
  state.agent = wantLive || "";
  $("mode").value = "live";
  setMode("live");
}

resize();
const clock = new THREE.Clock();
let nextScene = 0;
function tick() {
  requestAnimationFrame(tick);
  const dt = Math.min(0.1, clock.getDelta());
  if (state.mode === "live") {
    if (Core.pollDue(performance.now(), state.lastPoll, state.polling, POLL_MS)) pollLive();
  } else if (state.timeline.playing) {
    state.timeline = Core.advance(state.timeline, dt);
    $("timeline").value = String(state.timeline.t);
    $("clock").textContent = state.timeline.t.toFixed(1) + " / " + state.timeline.duration.toFixed(1) + " s";
    if (state.timeline.ended) $("play").textContent = "Play";
    applyAnswer(state.answer);
  } else if (state.answer) {
    $("clock").textContent = state.timeline.t.toFixed(1) + " / " + state.timeline.duration.toFixed(1) + " s";
  }
  updateCamera(dt);
  for (const rec of markers.values()) {
    if (!rec.mixer) continue;
    rec.mixer.update(dt);
    const now = performance.now();
    if (now >= (rec.measureAt || 0) && camera.position.distanceToSquared(rec.group.position) < 14400) {
      rec.measureAt = now + 500;
      measureMini(rec);
    }
  }
  // The tiles follow the selected unit (or the free camera): a reload only when the 49-tile set changed.
  if (performance.now() > nextScene) {
    nextScene = performance.now() + 1000;
    if (state.focusSet) {
      loadScene(state.focus);
      if (state.index) refreshScene3D();
      applyCutaway();
      updateSun();
    }
  }
  placeCamera(dt);
  sizeOverheads();
  updateRings(performance.now());
  fadeOccluders(performance.now());
  renderer.render(scene, camera);
}
tick();

// Live answers come from the dashboard's poll cache; the first one also names the map and the focus.
setInterval(() => { if (state.mode === "live") loadAgents(); }, 15000);

