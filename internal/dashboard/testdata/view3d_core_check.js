"use strict";
// Run by view3d_test.go under node: the 3D view's pure model (tile selection, the frame math, the timeline and
// the text rules).
const assert = require("assert");
const C = require(process.argv[2]);
const close = (a, b, eps = 1e-6) => assert.ok(Math.abs(a - b) <= eps, a + " != " + b);

// the game's coordinates become the scene's: north is +x, up is +y, west is -z
assert.deepStrictEqual(C.worldPos(10, -20, 5), { x: 10, y: 5, z: 20 });

// the grid tile of a position, as the core names tiles
assert.deepStrictEqual(C.tileOf(0, 0), { x: 32, y: 32 });
assert.deepStrictEqual(C.tileOf(600, 600), { x: 30, y: 30 });
assert.deepStrictEqual(C.tileOf(-600, -600), { x: 33, y: 33 }); // -600 / 533 = -1.12, 32 - (-1.12) = 33.12
const ext = C.tileExtent({ x: 30, y: 31 });
close(ext.x0, 1 * C.TILE_YARDS); close(ext.x1, 2 * C.TILE_YARDS);

// the tile budget: the nearest tiles around the focus, never more than the budget and never more than 49
let tiles = C.selectTiles(600, 600, 9);
assert.strictEqual(tiles.length, 9);
assert.deepStrictEqual(tiles[0], { x: 30, y: 30 });
assert.strictEqual(new Set(tiles.map((t) => t.x + ":" + t.y)).size, 9);
assert.strictEqual(C.selectTiles(600, 600, 49).length, 49);
assert.strictEqual(C.selectTiles(600, 600, 500).length, 49);
assert.strictEqual(C.selectTiles(-17000, -17000, 49).length, 49); // a corner still fills the budget
for (const t of C.selectTiles(0, 0, 49)) assert.ok(t.x >= 0 && t.x < 64 && t.y >= 0 && t.y < 64, "tile outside the grid " + t.x + ":" + t.y);

// the request URLs the page builds
assert.strictEqual(C.sceneURL(389, [{ x: 30, y: 31 }]), "/api/view3d/scene?map=389&tiles=30%3A31");
assert.strictEqual(C.liveURL("127.0.0.1:8774"), "/api/view3d/live?id=127.0.0.1%3A8774");
assert.strictEqual(C.liveURL(""), "/api/view3d/live");
assert.strictEqual(C.recordsURL(), "/api/view3d/records");
assert.strictEqual(C.replayURL("run-a"), "/api/view3d/replay/run-a");

// markers: scene coordinates, the kind's colour and the facing as a unit vector. A facing of 0 is north and grows
// to the west; the scene maps a game position (x, y, z) to (x, z, -y), so north is +x and west is -z.
let m = C.markerModel([{ id: "0x01", name: "Tank", kind: "agent", x: 100, y: -200, z: 30, facing: Math.PI / 2, hp: 5, max_hp: 10 }]);
close(m[0].x, 100); close(m[0].y, 30); close(m[0].z, 200);
close(m[0].dirX, Math.cos(Math.PI / 2)); close(m[0].dirZ, -Math.sin(Math.PI / 2)); // pi/2 is west: scene -z
const north = C.markerModel([{ id: "0x02", kind: "agent", facing: 0 }])[0];
close(north.dirX, 1); close(north.dirZ, 0); // 0 is north: scene +x
assert.strictEqual(m[0].color, C.KINDS.agent);
assert.strictEqual(C.markerModel([{ id: "x", kind: "nonsense" }])[0].kind, "neutral");
// the yaw of a three.js rotation.y: it turns +x to (cos yaw, 0, -sin yaw), so it must land on the facing
for (const facing of [0, Math.PI / 2, Math.PI, -Math.PI / 2]) {
  const u = C.markerModel([{ id: "u", kind: "agent", facing }])[0];
  const yaw = C.facingYaw(u.dirX, u.dirZ);
  close(Math.cos(yaw), Math.cos(facing));
  close(-Math.sin(yaw), -Math.sin(facing));
}

// interpolation: a unit's place and health between two frames, a unit that appears late, and the clamped ends
const frames = [
  { t: 0, units: [{ id: "a", name: "Tank", kind: "agent", x: 0, y: 0, z: 0, facing: 0, hp: 100, max_hp: 100, power: 20, max_power: 100, target: "b" },
    { id: "b", name: "Mob", kind: "hostile", x: 10, y: 0, z: 0, hp: 50, max_hp: 100 }] },
  { t: 10, units: [{ id: "a", name: "Tank", kind: "agent", x: 10, y: 20, z: 4, facing: Math.PI / 2, hp: 60, max_hp: 100, power: 40, max_power: 100, target: "b" },
    { id: "c", name: "Late", kind: "party", x: -5, y: 0, z: 0, hp: 10, max_hp: 10 }] },
];
let f = C.interpolate(frames, 5);
const byId = (fr, id) => fr.units.find((u) => u.id === id);
close(byId(f, "a").x, 5); close(byId(f, "a").y, 10); close(byId(f, "a").z, 2);
close(byId(f, "a").facing, Math.PI / 4); assert.strictEqual(byId(f, "a").hp, 80); assert.strictEqual(byId(f, "a").power, 30);
assert.ok(byId(f, "b"), "a unit the second frame dropped stays in place"); close(byId(f, "b").x, 10);
assert.ok(byId(f, "c"), "a unit that appears late is there");
assert.strictEqual(byId(f, "c").x, -5);
assert.strictEqual(C.interpolate(frames, -3).t, -3);
close(byId(C.interpolate(frames, 99), "a").x, 10);
assert.deepStrictEqual(C.interpolate([], 1), { t: 0, units: [], path: [] });

// a facing that crosses north takes the short way round
const turn = C.interpolate([
  { t: 0, units: [{ id: "a", x: 0, y: 0, z: 0, facing: 3.0 }] },
  { t: 1, units: [{ id: "a", x: 0, y: 0, z: 0, facing: -3.0 }] },
], 0.5);
assert.ok(Math.abs(turn.units[0].facing) > 3.1 && Math.abs(turn.units[0].facing) <= Math.PI + 0.01, "short turn: " + turn.units[0].facing);

// the timeline: play, speeds, seek, the end and a restart
let tl = C.newTimeline(10);
assert.strictEqual(tl.playing, true); assert.strictEqual(tl.rate, 1);
tl = C.advance(tl, 1.5); close(tl.t, 1.5);
tl = C.setRate(tl, 8); assert.strictEqual(tl.rate, 8);
tl = C.advance(tl, 1); close(tl.t, 9.5); assert.strictEqual(tl.ended, false);
tl = C.advance(tl, 10); close(tl.t, 10); assert.strictEqual(tl.ended, true); assert.strictEqual(tl.playing, false);
tl = C.playPause(tl); assert.strictEqual(tl.playing, true); assert.strictEqual(tl.t, 0);
assert.strictEqual(C.setRate(tl, 100).rate, 8);
assert.strictEqual(C.setRate(tl, 0.6).rate, 0.5);
assert.strictEqual(C.seek(tl, -5).t, 0);
assert.strictEqual(C.seek(tl, 99).t, 10);

// a poll is due only when none is in flight and the interval has passed
assert.strictEqual(C.pollDue(10000, 0, false, 2000), true);
assert.strictEqual(C.pollDue(1000, 0, false, 2000), false);
assert.strictEqual(C.pollDue(10000, 0, true, 2000), false);

// text: markup stays text, control characters go, a long name is cut
assert.strictEqual(C.cleanText("<b>Bob & co</b>"), "<b>Bob & co</b>");
assert.strictEqual(C.cleanText("  a\u0000b\t\tc\n"), "a b c");
assert.strictEqual(C.cleanText("x".repeat(200), 10), "x".repeat(10));
assert.strictEqual(C.cleanText(null), "");
const el = { innerHTML: null };
C.setText(el, "<i>name</i>");
assert.strictEqual(el.textContent, "<i>name</i>");
assert.strictEqual(el.innerHTML, null, "setText must never touch innerHTML");

// answers and scenes fill in their missing parts
const ans = C.normalizeAnswer({ mode: "replay", frames: [{ t: 5, units: [{ id: "a" }] }, { t: "1", units: [] }] });
assert.strictEqual(ans.mode, "replay"); assert.strictEqual(ans.frames.length, 2); assert.strictEqual(ans.frames[0].t, 1);
assert.deepStrictEqual(C.normalizeAnswer(null).units, []);
// map 0 is a real map: only an answer without a map is unset (null), and it leaves the page's map alone
assert.strictEqual(C.normalizeAnswer({ mode: "live", map: 0 }).map, 0);
assert.strictEqual(C.normalizeAnswer({ mode: "live" }).map, null);
assert.strictEqual(C.normalizeAnswer({ mode: "live", map: "389" }).map, 389);
assert.strictEqual(C.answerMap(null, { map: 0 }), 0, "map 0 is a map, not unset");
assert.strictEqual(C.answerMap(389, { map: 0 }), 0);
assert.strictEqual(C.answerMap(389, {}), 389, "an answer without a map keeps the current one");
assert.strictEqual(C.answerMap(389, C.normalizeAnswer({ mode: "no-serve" })), 389);
assert.ok(C.statusText("live", "live", "", 0).includes("(map 0)"));
// The record picker names the map, map 0 included: only a record that carries no map leaves it out.
assert.strictEqual(C.recordLabel({ name: "r1", map: 0, start: "2026-11-25T10:00:00Z" }), "r1 · map 0 · 2026-11-25T10:00:00Z");
assert.strictEqual(C.recordLabel({ name: "r2", start: "x" }), "r2 · x");
assert.strictEqual(C.recordLabel({ name: "r3", map: 389 }), "r3 · map 389");
const sc = C.normalizeScene({ map: 389, tiles: [{ x: 1, y: 2, vertices: [0, 0, -5, 0, 1, 3], indices: [0, 1, 2] }, { x: 2, y: 2, missing: true }] });
assert.strictEqual(sc.low, -5); assert.strictEqual(sc.high, 3); assert.strictEqual(sc.tiles[1].missing, true);
assert.strictEqual(C.statusText("live", "no-serve", "no answer", 389), "No serve: no answer");
assert.ok(C.statusText("replay", "live", "", 389).startsWith("Replay"));

// The generated scene's files: one map folder under /api/view3d/assets, every name built from numbers the page
// holds (the server matches the same shape).
assert.strictEqual(C.assetURL(389, "index.json"), "/api/view3d/assets/389/index.json");
assert.strictEqual(C.indexURL(389), "/api/view3d/assets/389/index.json");
assert.strictEqual(C.terrainURL(389, { x: 30, y: 31 }), "/api/view3d/assets/389/terrain/30_31.glb");
assert.strictEqual(C.placementsURL(389, { x: 30, y: 31 }), "/api/view3d/assets/389/placements/30_31.json");
assert.strictEqual(C.globalPlacementsURL(389), "/api/view3d/assets/389/placements/global.json");
assert.strictEqual(C.modelURL(389, "wmo", 123), "/api/view3d/assets/389/wmo/123.glb");
assert.strictEqual(C.modelURL(389, "m2", 456), "/api/view3d/assets/389/m2/456.glb");
assert.strictEqual(C.tileKey({ x: 30, y: 31 }), "30:31");
assert.deepStrictEqual(C.tileOfKey("30:31"), { x: 30, y: 31 });

// index.json: out-of-range and duplicate tiles go, a missing or non-numeric id goes, map 0 stays a map
const idx = C.normalizeIndex({
  version: 1, map: 389, global: false,
  tiles: [[30, 31], ["31", "30"], [30, 31], [64, 0], [-1, 5], ["x", 1], "no"],
  wmo: [1, "2", 1, -3, 0, "no"], m2: ["7", 7.9],
});
assert.deepStrictEqual(idx.tiles, [{ x: 30, y: 31 }, { x: 31, y: 30 }]);
assert.deepStrictEqual(idx.wmo, [1, 2]);
assert.deepStrictEqual(idx.m2, [7], "ids are whole numbers and unique");
assert.strictEqual(idx.map, 389); assert.strictEqual(idx.global, false);
assert.strictEqual(idx.version, 1);
assert.strictEqual(C.normalizeIndex({ map: 0, global: true }).map, 0);
assert.strictEqual(C.normalizeIndex({ map: 0, global: true }).global, true);
assert.deepStrictEqual(C.normalizeIndex(null).tiles, []);

// placements: the identity fills a partly written file, an unknown kind or an id of 0 is dropped
const pl = C.normalizePlacements([
  { kind: "wmo", fdid: 100, pos: [1, 2, 3], rot: [0, 0, 0, 1], scale: 2 },
  { kind: "m2", fdid: "200", pos: [1, 2], rot: "x", scale: 0 },
  { kind: "nope", fdid: 1 }, { kind: "m2", fdid: 0 }, null,
]);
assert.strictEqual(pl.length, 2);
assert.deepStrictEqual(pl[0], { kind: "wmo", fdid: 100, pos: [1, 2, 3], rot: [0, 0, 0, 1], scale: 2 });
assert.deepStrictEqual(pl[1].pos, [0, 0, 0]);
assert.deepStrictEqual(pl[1].rot, [0, 0, 0, 1]);
assert.strictEqual(pl[1].scale, 1);
assert.deepStrictEqual(C.normalizePlacements("no"), []);

// only the selected tiles the index lists have a terrain file to load
assert.deepStrictEqual(C.availableTiles(idx, [{ x: 30, y: 31 }, { x: 5, y: 5 }, { x: 31, y: 30 }]), [{ x: 30, y: 31 }, { x: 31, y: 30 }]);
assert.deepStrictEqual(C.availableTiles(null, [{ x: 1, y: 1 }]), []);

// minis: a player/bot is its race/gender model, a creature is its display id, a missing file is no model
assert.strictEqual(C.miniPath({ kind: "hostile", display_id: 777 }, 389), "389/minis/777.glb");
assert.strictEqual(C.miniPath({ kind: "party", race: 2, gender: 1 }, 389), "389/minis/race-2-1.glb");
assert.strictEqual(C.miniPath({ kind: "hostile", display_id: 777 }), "minis/777.glb");
assert.strictEqual(C.miniPath({ kind: "agent", display_id: 9 }), "");
assert.strictEqual(C.miniPath({}), "");
assert.strictEqual(C.miniURL(389, { kind: "neutral", display_id: 777 }), "/api/view3d/assets/389/minis/777.glb");
assert.strictEqual(C.miniURL(389, {}), "");
assert.strictEqual(C.iconURL(1, 324449), "/api/view3d/assets/icons/324449.png");
assert.strictEqual(C.iconURL(1, 0), "");
// A player or bot is always its race/gender model, never a creature display; a creature is always its display.
assert.deepStrictEqual(C.miniPaths({ kind: "agent", display_id: 123, race: 2, gender: 0 }, 389), ["389/minis/race-2-0.glb"]);
assert.deepStrictEqual(C.miniPaths({ kind: "party", display_id: 123 }, 389), []);
assert.deepStrictEqual(C.miniPaths({ kind: "party", race: 10, gender: 1 }, 389), ["389/minis/race-10-1.glb"]);
assert.deepStrictEqual(C.miniPaths({ kind: "hostile", display_id: 606, race: 2, gender: 0 }, 389), ["389/minis/606.glb"]);
assert.deepStrictEqual(C.miniPaths({ kind: "neutral", display_id: 112 }, 389), ["389/minis/112.glb"]);
assert.deepStrictEqual(C.miniPaths({ kind: "neutral", race: 2, gender: 0 }), []);
assert.deepStrictEqual(C.miniPaths(null), []);

// the cast panel: the name and timing, and a progress that is real when the frame knows the cast time
const cast = C.castModel({ id: 42, name: "Fireball", left_ms: 500, total_ms: 2000 });
assert.deepStrictEqual(cast, { id: 42, name: "Fireball", left: 500, total: 2000, target: "" });
assert.strictEqual(C.castModel(null, ""), null);
assert.strictEqual(C.castModel({}, "spell 42").name, "spell 42");
close(C.castProgress(cast), 0.75);
assert.ok(C.castProgress({ left: 0, total: 0 }, 0) >= 0 && C.castProgress({ left: 0, total: 0 }, 0) <= 1);

// movement speed and the mini clip it asks for
close(C.speedOf({ x: 0, y: 0, z: 0 }, { x: 3, y: 0, z: 4 }, 1), 5);
assert.strictEqual(C.miniClip({ dead: true }, 0), "Death");
assert.strictEqual(C.miniClip({ cast: { name: "Fireball" } }, 0), "SpellCast");
assert.strictEqual(C.miniClip({ action: "attack" }, 0), "Attack");
assert.strictEqual(C.miniClip({}, 5), "Run");
assert.strictEqual(C.miniClip({}, 1), "Walk");
assert.strictEqual(C.miniClip({}, 0), "Stand");

// the third-person camera sits behind the unit: facing north puts it south, facing west puts it east
close(Math.cos(C.thirdPersonYaw(0)), -1);
close(Math.sin(C.thirdPersonYaw(0)), 0);
close(Math.cos(C.thirdPersonYaw(Math.PI / 2)), 0);
close(Math.sin(C.thirdPersonYaw(Math.PI / 2)), 1);

// Tab selection wraps round the units
const list = [{ id: "a" }, { id: "b" }, { id: "c" }];
assert.strictEqual(C.nextUnit(list, "b", 1).id, "c");
assert.strictEqual(C.nextUnit(list, "c", 1).id, "a");
assert.strictEqual(C.nextUnit(list, "a", -1).id, "c");
assert.strictEqual(C.nextUnit(list, "zz", 1).id, "a");
assert.strictEqual(C.nextUnit([], "a", 1), null);

// markers and replay interpolation carry the model and cast facts
const mm = C.markerModel([{ id: "u", display_id: 777, race: 2, gender: 1, action: "attack", cast_info: { id: 42, name: "Fireball", total_ms: 2000, left_ms: 1000 } }])[0];
assert.strictEqual(mm.display_id, 777);
assert.strictEqual(mm.race, 2);
assert.strictEqual(mm.gender, 1);
assert.strictEqual(mm.action, "attack");
assert.strictEqual(mm.cast.name, "Fireball");
close(mm.cast.total, 2000);
assert.strictEqual(mm.cast.left, 1000);
const fi = C.interpolate([
  { t: 0, units: [{ id: "a", display_id: 777, cast_info: { id: 1, name: "x" }, action: "walk", role: "heal", power_type: "mana" }] },
  { t: 2, units: [{ id: "a" }] },
], 1);
assert.strictEqual(fi.units[0].display_id, 777);
assert.strictEqual(fi.units[0].cast_info.name, "x");
assert.strictEqual(fi.units[0].action, "walk");
assert.strictEqual(fi.units[0].role, "heal");
assert.strictEqual(fi.units[0].power_type, "mana");

// token and bar colours: the TBF v2 palette; health is red→gold→green for low→full
assert.strictEqual(C.tokenColor("party", "warrior"), "#c79c6e");
assert.strictEqual(C.tokenColor("party", "death knight"), "#c41f3b");
assert.strictEqual(C.tokenColor("hostile", "warrior"), "#fb7185");
assert.strictEqual(C.tokenColor("neutral", ""), "#67e8f9");
assert.strictEqual(C.tokenColor("agent", ""), C.KINDS.agent);
assert.strictEqual(C.hpColor(0), "#e5534b");
assert.strictEqual(C.hpColor(0.5), "#e8c46a");
assert.strictEqual(C.hpColor(1), "#55d078");
assert.strictEqual(C.powerColor("rage"), "#e5534b");
assert.strictEqual(C.powerColor("energy"), "#e8c46a");
assert.strictEqual(C.powerColor(""), "#4a8cff");
assert.strictEqual(C.mixHex("#000000", "#ffffff", 0.5), "#808080");
// the ring's role pip: the party slot's word first, else a class guess; the class colour only feeds the notch
assert.strictEqual(C.roleKind("tank", "warrior"), "tank");
assert.strictEqual(C.roleKind("heal", "priest"), "heal");
assert.strictEqual(C.roleKind("dps", "mage"), "dps");
assert.strictEqual(C.roleKind("", "warrior"), "tank");
assert.strictEqual(C.roleKind("", "priest"), "heal");
assert.strictEqual(C.roleKind("", "rogue"), "dps");
assert.strictEqual(C.roleColor("heal"), "#55d078");
assert.strictEqual(C.unitClassColor("party", "warrior"), "#c79c6e");
assert.strictEqual(C.unitClassColor("hostile", "warrior"), "#e5534b");
// ground ring radius: slightly wider than the footprint, clamped for a tiny or a boss-sized body
assert.strictEqual(C.ringRadius(0), 0.55);
assert.ok(Math.abs(C.ringRadius(2) - 1.24) < 1e-9);
assert.strictEqual(C.ringRadius(99), 3.2);
assert.strictEqual(C.unitClassColor("neutral", ""), "#9c9480");
assert.strictEqual(C.markerModel([{ id: "a", kind: "party", role: "heal" }])[0].role_kind, "heal");

console.log("ok");
