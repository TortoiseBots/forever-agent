"use strict";
// Run by view_test.go under node: the map's own decisions — which art a style and a zoom draw, the two-continents frame,
// where a zone's name goes (and when it must be dropped), and which zone holds a world point.
const assert = require("assert");
const M = require(process.argv[2]);

// ---- the style ----
assert.strictEqual(M.DEFAULT_STYLE, "terrain", "terrain is the default style");
assert.strictEqual(M.styleOf("atlas"), "atlas");
assert.strictEqual(M.styleOf("terrain"), "terrain");
assert.strictEqual(M.styleOf("zone"), "terrain", "a stored style the page no longer has falls back to terrain");
assert.strictEqual(M.styleOf(null), "terrain");
assert.strictEqual(M.WORLD_YPP, 12, "the hand-off is 12 yards per pixel");

// ---- the layers: style and zoom gates ----
const tile = (url) => ({ url: url, x: 0, y: 0, w: 10, h: 10 });
const layers = [
  { id: "terrain", style: "terrain", max_ypp: 0, tiles: [tile("base.png")] },
  { id: "terrain_detail", style: "terrain", max_ypp: 12, tiles: [tile("t1.png"), tile("t2.png")] },
  { id: "atlas_fill", style: "atlas", max_ypp: 12, tiles: [tile("fill.png")] },
  { id: "atlas", style: "atlas", max_ypp: 12, tiles: [tile("a1.png")] },
  { id: "city", style: "atlas", max_ypp: 5, tiles: [tile("city.png")] },
  { id: "anystyle", max_ypp: 0, tiles: [tile("any.png")] },
  { id: "empty", style: "terrain", max_ypp: 0, tiles: [] },
];
const ids = (list) => list.map((o) => o.layer.id);
assert.deepStrictEqual(ids(M.drawOrder(layers, "terrain", 12)), ["terrain", "anystyle", "terrain_detail"], "terrain at the hand-off: both bases, then the detail");
assert.deepStrictEqual(ids(M.drawOrder(layers, "terrain", 12.01)), ["terrain", "anystyle"], "past 12 yards per pixel the detail is gone");
assert.deepStrictEqual(ids(M.drawOrder(layers, "atlas", 4.5)), ["anystyle", "atlas_fill", "atlas", "city"], "atlas: fill, then tiles, then a capital's floor plan");
assert.deepStrictEqual(ids(M.drawOrder(layers, "atlas", 5.5)), ["anystyle", "atlas_fill", "atlas"], "a capital's plan stops at 5 yards per pixel");
assert.deepStrictEqual(ids(M.drawOrder(layers, "terrain", 40)), ["terrain", "anystyle"], "a layer with no max_ypp draws at every zoom");
assert.ok(!M.drawable(layers[6], "terrain", 4), "a layer with no tiles never draws");
assert.ok(M.drawable(layers[5], "atlas", 4) && M.drawable(layers[5], "terrain", 4), "a layer with no style belongs to both");

// Drawing order keeps the manifest's order for a tie.
const tie = [{ id: "a", style: "terrain", max_ypp: 12, tiles: [tile("a.png")] }, { id: "b", style: "terrain", max_ypp: 12, tiles: [tile("b.png")] }];
assert.deepStrictEqual(ids(M.drawOrder(tie, "terrain", 4)), ["a", "b"]);

// ---- the view's tiles: only what touches the box, in draw order ----
const spaced = [
  { id: "base", style: "terrain", max_ypp: 0, tiles: [{ url: "far.png", x: 1000, y: 1000, w: 100, h: 100 }, { url: "edge.png", x: 90, y: 0, w: 20, h: 20 }] },
  { id: "detail", style: "terrain", max_ypp: 12, tiles: [{ url: "in.png", x: 10, y: 10, w: 20, h: 20 }] },
];
assert.deepStrictEqual(M.tilesIn(spaced, "terrain", 4, [0, 0, 100, 100]).map((h) => h.tile.url), ["edge.png", "in.png"], "a tile that only touches the edge counts, one outside does not");
assert.deepStrictEqual(M.tilesIn(spaced, "terrain", 40, [0, 0, 100, 100]).map((h) => h.tile.url), ["edge.png"], "past the gate only the base is left");
assert.deepStrictEqual(M.tilesIn(spaced, "atlas", 4, [0, 0, 100, 100]), [], "no atlas layer, no tiles");
assert.deepStrictEqual(M.tilesIn(spaced, "terrain", 4, null), [], "no view box, no tiles");

// ---- the two-continents frame ----
const W = 1002, H = 668;
const ek = { map: 0, name: "Eastern Kingdoms", terrain: "world_crop_0.png", frame: [-16000, -7466.7, 6933.3, 8000, 0.5505, 0.0994, 0.8966, 0.8691] };
const kal = { map: 1, name: "Kalimdor", terrain: "world_crop_1.png", frame: [-12800, -9600, 12266.7, 6933.3, 0.0399, 0.0855, 0.4083, 0.9234] };
const world = { w: W, h: H, atlas: "world_atlas.png", continents: [ek, kal] };
assert.strictEqual(M.frameOf(world, 0), ek);
assert.strictEqual(M.frameOf(world, 1), kal);
assert.strictEqual(M.frameOf(world, 33), null, "a map with no frame has no place on the parchment");

// Stormwind's centre, in the drawing plane's yards: plane x = -world y, plane y = -world x.
const sw = M.planeToFrame(ek, -700, 8700, W, H);
assert.ok(Math.abs(sw.u - 715.3) < 1 && Math.abs(sw.v - 416.9) < 1, "Stormwind lands in the southern half of the EK box, got " + sw.u.toFixed(1) + "," + sw.v.toFixed(1));
const back = M.frameToPlane(ek, sw.u, sw.v, W, H);
assert.ok(Math.abs(back.x + 700) < 0.01 && Math.abs(back.y - 8700) < 0.01, "the frame's inverse is the mouse's transform");
const bx = M.frameBox(ek, W, H);
assert.ok(bx.x0 < sw.u && sw.u < bx.x1 && bx.y0 < sw.v && sw.v < bx.y1, "a marker on EK sits inside EK's box");
assert.ok(M.frameBox(kal, W, H).x1 < bx.x0, "the two continents' boxes do not overlap across");
assert.ok(Math.abs(M.worldYdPerPx(ek, W) - 44.6) < 0.2, "EK's parchment is 44.6 yards a pixel, got " + M.worldYdPerPx(ek, W));
assert.ok(Math.abs(M.worldYdPerPx(kal, W) - 44.8) < 0.2, "Kalimdor's parchment is 44.8 yards a pixel, got " + M.worldYdPerPx(kal, W));
assert.strictEqual(M.frameNearest(world, sw.u, sw.v, W, H), ek, "a point in EK's box belongs to EK");
assert.strictEqual(M.frameNearest(world, 20, 300, W, H), kal, "a point in the sea beside Kalimdor is nearest Kalimdor");
const cl = M.frameClamp(ek, -5000, 5000, W, H);
assert.ok(cl.u === bx.x0 && cl.v === bx.y1, "a point far outside is clamped onto the box");

// ---- zone labels ----
const zm = (name, x0, y0, x1, y1) => ({ name: name, depth: 2, w_yd: x1 - x0, h_yd: y1 - y0, x0: x0, y0: y0, x1: x1, y1: y1 });
const boxOf = (z) => ({ x0: z.x0, y0: z.y0, x1: z.x1, y1: z.y1 });
const measure = (t) => t.length * 7;
const PW = 900, PH = 600;

// Smallest first, and a big zone that would overlap the small one's label is dropped, not moved.
const country = zm("Elwynn Forest", 100, 100, 800, 500);   // centre (450,300), 700x400 px
const town = zm("Goldshire", 420, 280, 480, 320);           // centre (450,300), 60x40 px — same centre
const placed = M.zoneLabels([country, town], boxOf, PW, PH, measure);
assert.deepStrictEqual(placed.map((p) => p.zone.name), ["Goldshire"], "the smallest box places first and the overlapping big one is dropped");
assert.strictEqual(placed[0].x, 450);
assert.strictEqual(placed[0].y, 300);

// Too little of a zone on screen: 40 px wide, 16 px tall.
const thin = M.zoneLabels([zm("Slim", 420, 280, 460, 296)], boxOf, PW, PH, measure);
assert.deepStrictEqual(thin, [], "a zone needs 52x20 px of itself on screen");
assert.deepStrictEqual(M.zoneLabels([zm("Wide", 420, 280, 500, 300)], boxOf, PW, PH, measure).map((p) => p.zone.name), ["Wide"], "60x20 px earns a name");
// A container is never named, and a zone with no area is skipped.
assert.deepStrictEqual(M.zoneLabels([{ name: "Azeroth", depth: 0, w_yd: 5000, h_yd: 5000, x0: 100, y0: 100, x1: 800, y1: 500 }], boxOf, PW, PH, measure), []);
assert.deepStrictEqual(M.zoneLabels([{ name: "Zero", depth: 2, w_yd: 0, h_yd: 0, x0: 100, y0: 100, x1: 800, y1: 500 }], boxOf, PW, PH, measure), []);
// Its own centre off screen: an edge zone keeps its name off screen instead of sliding into the view.
assert.deepStrictEqual(M.zoneLabels([zm("Far", -900, 100, -100, 500)], boxOf, PW, PH, measure), []);
// Two zones side by side both keep their names.
const two = M.zoneLabels([zm("West", 40, 100, 340, 300), zm("East", 400, 100, 700, 300)], boxOf, PW, PH, measure);
assert.deepStrictEqual(two.map((p) => p.zone.name), ["West", "East"]);

// ---- the zone under a point ----
const shapes = {
  chunk: 533.3333,
  maps: {
    "0": {
      rows: { "512": [0, 512, 1420, 420] },  // row 512: columns 0-511 no zone, 512-931 zone 1420, 932-1351 none
      zones: { "1420": { rings: [], cells: 420 } },
    },
  },
};
// x = 0 -> row 512; y = 0 -> col 512 (inside 1420); y = 533.3333*16 = 8533 -> col 256 (outside)
assert.strictEqual(M.zoneAt(shapes, 0, 0, 0), "1420");
assert.strictEqual(M.zoneAt(shapes, 0, 0, 8533), null);
assert.strictEqual(M.zoneAt(shapes, 0, 999999, 0), null, "a point outside the raster holds no zone");
assert.strictEqual(M.zoneAt(shapes, 1, 0, 0), null, "a map with no raster holds no zone");
// A city footprint wins over the land under it, and the smallest footprint wins over a bigger one.
const city = {
  chunk: 533.3333,
  maps: { "0": { rows: { "512": [1420, 1024] }, zones: {
    "1420": { rings: [[[-100, -100], [100, -100], [100, 100], [-100, 100]]], cells: 1000 },
    "1455": { city: true, rings: [[[-10, -10], [10, -10], [10, 10], [-10, 10]]], cells: 50 },
  } } },
};
assert.strictEqual(M.zoneAt(city, 0, 0, 0), "1455", "the city footprint holds the point");
assert.strictEqual(M.zoneAt(city, 0, 0, 60), "1420", "outside the city, the cell raster answers");
assert.ok(M.inRings([[[-10, -10], [10, -10], [10, 10], [-10, 10]]], 0, 0), "inside a square ring");
assert.ok(!M.inRings([[[-10, -10], [10, -10], [10, 10], [-10, 10]]], 50, 0), "outside it");

// ---- the hovered zone's path ----
const d = M.ringsPath([[[0, 0], [10, 0], [10, 10]], [[2, 2], [4, 2], [4, 4]]], (x, y) => ({ x: x * 2, y: y * 2 }));
assert.strictEqual(d, "M0.0 0.0L20.0 0.0L20.0 20.0ZM4.0 4.0L8.0 4.0L8.0 8.0Z", "every ring is its own closed subpath");

console.log("ok");
