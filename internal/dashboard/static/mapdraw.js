"use strict";
// What a map draws, kept free of the page so a test can run it under node: which art layers a style and a zoom draw, where
// a zone's name goes and when it has to be dropped, which zone holds a world point, and the one frame that puts both
// continents on one canvas. The page owns the DOM; every rule the eye checks on the map is decided here.
(function (root) {
  // The two styles the owner asked for: the client's own terrain tiles, and the hand-drawn atlas. Terrain is the default.
  const STYLES = ["terrain", "atlas"];
  const DEFAULT_STYLE = "terrain";
  // The zoom the world frame hands over to a continent, in yards per pixel, both ways: zoom in past it and the continent's
  // detail takes over at the same centre and scale; zoom out past it and the two continents come back.
  const WORLD_YPP = 12;
  // A zone label needs this much of its zone on screen, and never sits closer than this to the panel's edge.
  const LABEL_MIN_W = 52, LABEL_MIN_H = 20, LABEL_H = 18, LABEL_PAD_X = 6, LABEL_EDGE_X = 24, LABEL_EDGE_Y = 14;

  // styleOf reads a stored style: anything but the atlas is the terrain (a stored "zone" of the old page included).
  function styleOf(v) { return v === "atlas" ? "atlas" : DEFAULT_STYLE; }

  // drawable says whether one layer is drawn at this style and this zoom. A layer without a style belongs to both. A layer
  // draws only at or below its max_ypp (a lower number is a closer view), so an atlas tile stops at 12 yd/px while a base
  // picture with no max_ypp draws at every zoom.
  function drawable(layer, style, ypp) {
    if (!layer || !Array.isArray(layer.tiles) || !layer.tiles.length) return false;
    if (layer.style && layer.style !== style) return false;
    const max = +layer.max_ypp || 0;
    return !(max > 0 && ypp > max);
  }

  // drawOrder is the layers that draw, furthest back first: a layer that draws at every zoom is the ground under the rest,
  // then the ones that need a closer view, coarsest first, so the atlas tiles land on their fill and a capital's floor plan
  // lands on the atlas tiles. Ties keep the manifest's own order.
  function drawOrder(layers, style, ypp) {
    const out = [];
    (layers || []).forEach((l, i) => { if (drawable(l, style, ypp)) out.push({ layer: l, index: i, max: +l.max_ypp || 0 }); });
    out.sort((a, b) => {
      const ga = a.max > 0 ? 1 : 0, gb = b.max > 0 ? 1 : 0;
      if (ga !== gb) return ga - gb;
      if (a.max !== b.max) return b.max - a.max;
      return a.index - b.index;
    });
    return out;
  }

  // tilesIn is what the view actually draws: the drawable layers' tiles that touch the view box [x, y, w, h].
  function tilesIn(layers, style, ypp, box) {
    const out = [];
    if (!box) return out;
    const [vx, vy, vw, vh] = box;
    for (const o of drawOrder(layers, style, ypp)) {
      for (const t of o.layer.tiles) {
        if (!t || !t.url || !(t.w > 0) || !(t.h > 0)) continue;
        if (t.x >= vx + vw || t.x + t.w <= vx || t.y >= vy + vh || t.y + t.h <= vy) continue;
        out.push({ layer: o.layer, tile: t });
      }
    }
    return out;
  }

  // ---- the world frame ----
  // Every map ships a frame: {minX, minY, maxX, maxY, u0, v0, u1, v1} in its own world yards and the parchment's fractions.
  // It is the client's own UiMapAssignment mapping, the one the game uses to stand the player's arrow on its world map, so a
  // marker cannot drift the way a fitted land box does.
  function frameOf(world, mapId) {
    const list = world && Array.isArray(world.continents) ? world.continents : [];
    return list.find((c) => +c.map === +mapId) || null;
  }
  function frameBox(fr, W, H) {
    return { x0: fr.frame[4] * W, y0: fr.frame[5] * H, x1: fr.frame[6] * W, y1: fr.frame[7] * H };
  }
  // planeToFrame: the drawing plane's yards to the parchment's pixels. The plane runs x east and y south (Project: -y, -x),
  // so u takes x and v takes y, and both stay upright: no rotation, no mirror.
  function planeToFrame(fr, x, y, W, H) {
    const f = fr.frame;
    const b = (f[6] - f[4]) * W / (f[3] - f[1]); // parchment px per plane yard, across
    const d = (f[7] - f[5]) * H / (f[2] - f[0]); // and down
    return { u: (f[4] * W + f[3] * b) + b * x, v: (f[5] * H + f[2] * d) + d * y };
  }
  function frameToPlane(fr, u, v, W, H) {
    const f = fr.frame;
    const b = (f[6] - f[4]) * W / (f[3] - f[1]);
    const d = (f[7] - f[5]) * H / (f[2] - f[0]);
    return { x: (u - (f[4] * W + f[3] * b)) / b, y: (v - (f[5] * H + f[2] * d)) / d };
  }
  // worldYdPerPx: how many yards one parchment pixel covers on this continent. The hand-off is measured in it, and a
  // continent view's own scale is derived from it (scale = worldYdPerPx / wanted yd per px).
  function worldYdPerPx(fr, W) {
    const f = fr.frame;
    return Math.abs(f[3] - f[1]) / (Math.abs(f[6] - f[4]) * W);
  }
  // frameNearest picks the continent a parchment point belongs to: the one whose box holds it, else the closest box.
  function frameNearest(world, u, v, W, H) {
    let best = null, bd = Infinity;
    for (const c of (world && world.continents) || []) {
      const bx = frameBox(c, W, H);
      if (u >= bx.x0 && u <= bx.x1 && v >= bx.y0 && v <= bx.y1) return c;
      const dx = Math.max(bx.x0 - u, 0, u - bx.x1), dy = Math.max(bx.y0 - v, 0, v - bx.y1), dd = dx * dx + dy * dy;
      if (dd < bd) { bd = dd; best = c; }
    }
    return best;
  }
  // frameClamp keeps a parchment point inside a continent's box: the screen centre at world zoom is the sea between the
  // continents, and inverting that lands in open water.
  function frameClamp(fr, u, v, W, H) {
    const b = frameBox(fr, W, H);
    return { u: Math.min(b.x1, Math.max(b.x0, u)), v: Math.min(b.y1, Math.max(b.y0, v)) };
  }

  // ---- zones ----
  // zoneLabels places one name per zone, at the ZONE'S OWN centre: anchoring on the visible slice drags an edge zone's name
  // into the middle of the zone you are looking at. The smallest box places first (a city beats the country around it), a
  // label that would overlap one already placed is dropped (never moved), a zone needs 52x20 px of itself on screen, and a
  // container (depth below 2) is never named.
  //   zones    the records {name, depth, w_yd, h_yd, ...}
  //   boxOf(z) the zone's box on the panel, in pixels: {x0, y0, x1, y1}
  //   measure  the pixel width of a name, so the collision box is the drawn one
  function zoneLabels(zones, boxOf, pw, ph, measure) {
    const out = [], placed = [];
    const list = (zones || []).filter((z) => (z.depth | 0) >= 2 && z.w_yd > 0 && z.h_yd > 0)
      .sort((a, b) => a.w_yd * a.h_yd - b.w_yd * b.h_yd);
    for (const z of list) {
      const q = boxOf(z);
      if (!q) continue;
      const cx = (q.x0 + q.x1) / 2, cy = (q.y0 + q.y1) / 2;
      if (!(cx >= LABEL_EDGE_X && cx <= pw - LABEL_EDGE_X && cy >= LABEL_EDGE_Y && cy <= ph - LABEL_EDGE_Y)) continue;
      if (Math.min(q.x1, pw) - Math.max(q.x0, 0) < LABEL_MIN_W) continue;
      if (Math.min(q.y1, ph) - Math.max(q.y0, 0) < LABEL_MIN_H) continue;
      const tw = measure(z.name);
      const box = { x0: cx - tw / 2 - LABEL_PAD_X, x1: cx + tw / 2 + LABEL_PAD_X, y0: cy - LABEL_H / 2, y1: cy + LABEL_H / 2 };
      if (placed.some((b) => box.x1 > b.x0 && box.x0 < b.x1 && box.y1 > b.y0 && box.y0 < b.y1)) continue;
      placed.push(box);
      out.push({ zone: z, x: cx, y: cy, w: tw });
    }
    return out;
  }

  // inRings is the even-odd test over a zone's rings, in world yards.
  function inRings(rings, x, y) {
    let inside = false;
    for (const r of rings || []) {
      for (let i = 0, j = r.length - 1; i < r.length; j = i++) {
        const xi = r[i][0], yi = r[i][1], xj = r[j][0], yj = r[j][1];
        if ((yi > y) !== (yj > y) && x < (xj - xi) * (y - yi) / (yj - yi) + xi) inside = !inside;
      }
    }
    return inside;
  }

  // zoneAt is the zone holding a world point, from the add-on's own 33.3-yard cell raster: one UiMap per cell, so two zones
  // can never both claim the cursor (the UiMap rectangles it replaced overlapped by thousands of cells). Ironforge and
  // Undercity carry no raster cells; their city footprints are tested first and win over the land under them.
  function zoneAt(shapes, mapId, x, y) {
    const S = shapes && shapes.maps && shapes.maps[String(mapId | 0)];
    if (!S) return null;
    const zs = S.zones || {};
    let best = null, ba = Infinity;
    for (const id in zs) {
      const sh = zs[id];
      if (!sh || !sh.city || !Array.isArray(sh.rings)) continue;
      if (!inRings(sh.rings, x, y)) continue;
      if ((sh.cells || 0) < ba) { ba = sh.cells || 0; best = id; }
    }
    if (best) return String(best);
    const T = shapes.chunk || 533.3333;
    const row = Math.floor((32 - x / T) * 16), col = Math.floor((32 - y / T) * 16);
    if (row < 0 || row >= 1024 || col < 0 || col >= 1024) return null;
    const runs = S.rows && S.rows[String(row)];
    if (!runs) return null;
    let c = 0;
    for (let i = 0; i < runs.length; i += 2) {
      const id = runs[i], n = runs[i + 1];
      if (col >= c && col < c + n) return id ? String(id) : null;
      c += n;
    }
    return null;
  }

  // ringsPath is the SVG path data of every ring of a zone, projected by proj(x, y) -> {x, y}; the fill is even-odd, so a
  // hole stays a hole. No rectangle is ever a fallback: a zone without a baked shape paints nothing.
  function ringsPath(rings, proj) {
    let d = "";
    for (const r of rings || []) {
      for (let i = 0; i < r.length; i++) {
        const q = proj(r[i][0], r[i][1]);
        d += (i ? "L" : "M") + q.x.toFixed(1) + " " + q.y.toFixed(1);
      }
      d += "Z";
    }
    return d;
  }

  const api = { STYLES, DEFAULT_STYLE, WORLD_YPP, LABEL_MIN_W, LABEL_MIN_H, styleOf, drawable, drawOrder, tilesIn,
    frameOf, frameBox, planeToFrame, frameToPlane, worldYdPerPx, frameNearest, frameClamp, zoneLabels, inRings, zoneAt, ringsPath };
  if (typeof module !== "undefined" && module.exports) module.exports = api; else root.MapDraw = api;
})(typeof self !== "undefined" ? self : this);
