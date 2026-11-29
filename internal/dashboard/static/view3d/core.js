"use strict";
// The 3D view's model, kept free of three.js and of the page so a node check can run it (like view.js for the map
// view). Everything here is pure: tile selection, the scene and frame URLs, frame interpolation, the timeline,
// the marker model and the text rules. view3d.js draws what this makes.
(function (root) {
  const TILE_YARDS = 533.3333333, TILE_GRID = 64, MAX_TILES = 49;
  const SPEEDS = [0.5, 1, 2, 4, 8];
  const KINDS = {
    agent: "#ffd257",   // the agent's own character: the one the camera follows
    party: "#5fb3ff",   // its party
    hostile: "#ff5f5f", // creatures that fight the party
    neutral: "#9aa4ad", // anything else
  };
  // The game's class colours, as the raid-replay look uses them on the token ring. A class name is the party row's
  // own word; an unknown one falls back to the kind colour.
  const CLASS_COLORS = {
    warrior: "#c79c6e", paladin: "#f58cba", hunter: "#abd473", rogue: "#fff569", priest: "#ffffff",
    shaman: "#0070de", mage: "#69ccf0", warlock: "#9482c9", druid: "#ff7d0a", "death knight": "#c41f3b",
    deathknight: "#c41f3b", monk: "#00ff96", "demon hunter": "#a330c9", demonhunter: "#a330c9", evoker: "#33937f",
  };
  const POWER_COLORS = { mana: "#4a8cff", rage: "#e5534b", energy: "#e8c46a", focus: "#b07a26", "runic power": "#7fd6e8" };
  const HP_STOPS = ["#e5534b", "#e8c46a", "#55d078"]; // low → mid → full
  const ROLE_COLORS = { tank: "#e8c46a", heal: "#55d078", dps: "#e5534b" };
  const RAD = Math.PI / 180;

  function hexToRgb(h) {
    const n = parseInt(String(h).replace("#", ""), 16);
    return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
  }
  function rgbToHex(r, g, b) {
    return "#" + [r, g, b].map((v) => Math.max(0, Math.min(255, Math.round(v))).toString(16).padStart(2, "0")).join("");
  }
  function mixHex(a, b, f) {
    const A = hexToRgb(a), B = hexToRgb(b), k = Math.max(0, Math.min(1, f));
    return rgbToHex(A[0] + (B[0] - A[0]) * k, A[1] + (B[1] - A[1]) * k, A[2] + (B[2] - A[2]) * k);
  }

  // The token ring colour: a player's class colour, an enemy rose, a neutral or guardian cyan.
  function tokenColor(kind, klass) {
    if (kind === "hostile") return "#fb7185";
    if (kind === "neutral") return "#67e8f9";
    return CLASS_COLORS[String(klass || "").toLowerCase()] || KINDS[kind] || KINDS.neutral;
  }
  // Health fill: red at 0 %, amber at 50 %, green at 100 %.
  function hpColor(f) {
    const v = Math.max(0, Math.min(1, f));
    return v < 0.5 ? mixHex(HP_STOPS[0], HP_STOPS[1], v / 0.5) : mixHex(HP_STOPS[1], HP_STOPS[2], (v - 0.5) / 0.5);
  }
  function powerColor(type) { return POWER_COLORS[String(type || "").toLowerCase()] || POWER_COLORS.mana; }

  // The role a ring carries at 12 o'clock: the party slot's own word first, else a class guess (a class can fill two
  // roles; the frame's role wins whenever the run names one).
  function roleKind(role, klass) {
    const r = String(role || "").toLowerCase();
    if (r.startsWith("tank")) return "tank";
    if (r.startsWith("heal") || r === "healer") return "heal";
    if (r.startsWith("dps") || r === "damage") return "dps";
    const c = String(klass || "").toLowerCase();
    if (["warrior", "death knight", "deathknight", "paladin", "druid", "monk", "demon hunter", "demonhunter"].includes(c)) return "tank";
    if (["priest", "shaman", "evoker"].includes(c)) return "heal";
    return "dps";
  }
  function roleColor(role) { return ROLE_COLORS[role] || ROLE_COLORS.dps; }

  // The class colour used only for the facing notch: a player's class colour, the enemy red, the neutral dim gold.
  function unitClassColor(kind, klass) {
    if (kind === "hostile") return "#e5534b";
    if (kind === "neutral") return "#9c9480";
    return CLASS_COLORS[String(klass || "").toLowerCase()] || "#e8c46a";
  }

  // The ground ring's radius from a footprint (the body's narrower horizontal extent): slightly wider than the body,
  // clamped for a tiny or a boss-sized model.
  function ringRadius(footprint) {
    const f = Number.isFinite(footprint) ? footprint : 1.1;
    return Math.max(0.55, Math.min(3.2, f * 0.62));
  }

  // Game coordinates (x north, y west, z up) to the scene's (x north, y up, z east): north is +x and west is -z,
  // so +z is east. One unit is one yard.
  function worldPos(x, y, z) { return { x: x, y: z, z: -y }; }

  // The grid tile holding a game position, as the core names tiles (32 - x/533, 32 - y/533).
  function tileOf(x, y) { return { x: Math.trunc(32 - x / TILE_YARDS), y: Math.trunc(32 - y / TILE_YARDS) }; }

  // The rectangle of a tile in yards.
  function tileExtent(t) {
    return { x0: (31 - t.x) * TILE_YARDS, y0: (31 - t.y) * TILE_YARDS, x1: (32 - t.x) * TILE_YARDS, y1: (32 - t.y) * TILE_YARDS };
  }

  // The tile budget around a focus position: the tiles nearest the focus tile's middle, ties by row then column,
  // inside the 64 x 64 grid. Returns [{x, y}] with x the row and y the column, nearest first.
  function selectTiles(px, py, budget) {
    const n = Math.max(1, Math.min(budget == null ? MAX_TILES : budget, MAX_TILES));
    const f = tileOf(px, py);
    const cx = Math.max(0, Math.min(TILE_GRID - 1, f.x)), cy = Math.max(0, Math.min(TILE_GRID - 1, f.y));
    const out = [];
    for (let x = 0; x < TILE_GRID; x++) {
      for (let y = 0; y < TILE_GRID; y++) {
        const dx = x - cx, dy = y - cy;
        out.push({ x, y, d: dx * dx + dy * dy });
      }
    }
    out.sort((a, b) => a.d - b.d || a.x - b.x || a.y - b.y);
    return out.slice(0, n).map((t) => ({ x: t.x, y: t.y }));
  }

  // The scene request for a map and its tiles (at most MAX_TILES, as the server refuses more).
  function sceneURL(map, tiles) {
    const list = tiles.slice(0, MAX_TILES).map((t) => t.x + ":" + t.y).join(",");
    return "/api/view3d/scene?map=" + encodeURIComponent(map) + "&tiles=" + encodeURIComponent(list);
  }
  function liveURL(id) { return "/api/view3d/live" + (id ? "?id=" + encodeURIComponent(id) : ""); }
  function recordsURL() { return "/api/view3d/records"; }
  function replayURL(name) { return "/api/view3d/replay/" + encodeURIComponent(name); }

  // One marker of a frame in the scene's coordinates, coloured by kind, with its facing as a unit vector.
  function markerModel(units) {
    return (units || []).map((u) => {
      const p = worldPos(u.x, u.y, u.z);
      const a = (u.facing || 0);
      return {
        id: String(u.id), name: u.name || "?", kind: KINDS[u.kind] ? u.kind : "neutral", color: KINDS[u.kind] || KINDS.neutral,
        class: u.class || "", token: tokenColor(u.kind, u.class), role: u.role || "",
        role_kind: roleKind(u.role, u.class),
        x: p.x, y: p.y, z: p.z, hp: u.hp || 0, max_hp: u.max_hp || 0, power: u.power || 0, max_power: u.max_power || 0,
        power_type: u.power_type || "",
        target: u.target || "", cast: castModel(u.cast_info, u.cast), action: u.action || "", dead: !!u.dead,
        display_id: u.display_id || 0, race: u.race || 0, gender: u.gender || 0, facing: a,
        dirX: Math.cos(a), dirZ: -Math.sin(a),
      };
    });
  }

  // The yaw of a three.js rotation.y that turns the scene's +x onto a direction: a yaw t maps +x to
  // (cos t, 0, -sin t), so t = atan2(-dirZ, dirX).
  function facingYaw(dirX, dirZ) { return Math.atan2(-dirZ, dirX); }

  // A number from a JSON field, or null when it is missing or not a number: map 0 is a real map, so only an
  // absent map is "unset".
  function numberOrNull(v) {
    const n = v == null || v === "" ? NaN : +v;
    return Number.isFinite(n) ? n : null;
  }

  // The map a frame belongs to: the answer's map, or the page's current one when the answer carries none.
  function answerMap(prev, ans) {
    const m = ans ? numberOrNull(ans.map) : null;
    if (m != null) return m;
    return prev == null ? null : prev;
  }

  // Health as a 0..1 fraction (0 when the maximum is unknown).
  function fraction(v, max) { return max > 0 ? Math.max(0, Math.min(1, v / max)) : 0; }

  // The frame at time t, interpolating every unit's position, facing and health between its two neighbouring
  // frames. Units of one id are the same unit; a unit missing from one of the two frames keeps the other's
  // place (it has just appeared or gone), so nothing jumps across the map.
  function interpolate(frames, t) {
    if (!frames || !frames.length) return { t: 0, units: [], path: [] };
    let i = 0;
    while (i < frames.length - 1 && frames[i + 1].t <= t) i++;
    const a = frames[i], b = frames[Math.min(i + 1, frames.length - 1)];
    const span = b.t - a.t;
    const f = span > 0 ? Math.max(0, Math.min(1, (t - a.t) / span)) : 0;
    const byId = new Map();
    for (const u of a.units || []) byId.set(u.id, { a: u, b: null });
    for (const u of b.units || []) {
      const cur = byId.get(u.id);
      if (cur) cur.b = u; else byId.set(u.id, { a: null, b: u });
    }
    const units = [];
    for (const { a: ua, b: ub } of byId.values()) {
      const u = ub || ua, o = ua || ub;
      units.push({
        id: String(u.id), name: u.name || o.name, kind: u.kind || o.kind, class: u.class || o.class, level: u.level || o.level,
        x: ua && ub ? ua.x + (ub.x - ua.x) * f : u.x,
        y: ua && ub ? ua.y + (ub.y - ua.y) * f : u.y,
        z: ua && ub ? ua.z + (ub.z - ua.z) * f : u.z,
        facing: ua && ub ? ua.facing + shortAngle(ua.facing || 0, ub.facing || 0) * f : u.facing,
        hp: ua && ub ? Math.round(ua.hp + (ub.hp - ua.hp) * f) : u.hp,
        max_hp: u.max_hp, power: ua && ub ? Math.round(ua.power + (ub.power - ua.power) * f) : u.power,
        max_power: u.max_power, power_type: u.power_type || o.power_type, role: u.role || o.role,
        target: u.target, cast: u.cast || o.cast,
        cast_info: u.cast_info || o.cast_info, action: u.action || o.action,
        display_id: u.display_id || o.display_id || 0, race: u.race || o.race || 0, gender: u.gender || o.gender || 0,
        dead: !!u.dead,
      });
    }
    return { t, units, path: (frames[i].path || []) };
  }

  // The signed shortest turn from angle a to angle b, in radians.
  function shortAngle(a, b) {
    let d = (b - a) % (2 * Math.PI);
    if (d > Math.PI) d -= 2 * Math.PI;
    if (d < -Math.PI) d += 2 * Math.PI;
    return d;
  }

  // A replay timeline: position in seconds, playing or not, at one of the speeds.
  function newTimeline(duration) {
    return { t: 0, duration: Math.max(0, duration || 0), playing: true, rate: 1, ended: false };
  }
  function setRate(tl, rate) {
    const r = Number(rate);
    let best = SPEEDS[0];
    for (const s of SPEEDS) if (Math.abs(s - r) < Math.abs(best - r)) best = s;
    return Object.assign({}, tl, { rate: best });
  }
  function seek(tl, t) {
    const v = Math.max(0, Math.min(tl.duration, isFinite(t) ? t : 0));
    return Object.assign({}, tl, { t: v, ended: v >= tl.duration, playing: v >= tl.duration ? false : tl.playing });
  }
  function playPause(tl) {
    if (tl.ended) return Object.assign({}, tl, { t: 0, ended: false, playing: true });
    return Object.assign({}, tl, { playing: !tl.playing });
  }
  // Advance by dt real seconds; stops at the end.
  function advance(tl, dt) {
    if (!tl.playing) return tl;
    const t = tl.t + Math.max(0, dt) * tl.rate;
    if (t >= tl.duration) return Object.assign({}, tl, { t: tl.duration, playing: false, ended: true });
    return Object.assign({}, tl, { t });
  }

  // Whether a poll is due: never while another one is in flight, so a slow answer cannot stack a request per frame.
  function pollDue(now, last, inFlight, every) { return !inFlight && now - last >= every; }

  // One line of text as the page shows it: control characters dropped, runs of white space collapsed, at most
  // max runes. Names come from a game server and are untrusted; the page sets every one with textContent.
  function cleanText(s, max) {
    const lim = max || 96;
    let out = "", space = false, n = 0;
    for (const ch of String(s == null ? "" : s)) {
      const c = ch.codePointAt(0);
      if (c < 0x20 || (c >= 0x7f && c <= 0x9f) || c === 0xfffd) { space = out.length > 0; continue; }
      if (c === 0x20 || c === 0x09) { space = out.length > 0; continue; }
      if (space && out.length) out += " ";
      space = false;
      out += ch;
      if (++n >= lim) break;
    }
    return out.trim();
  }

  // Put a line of text into an element the only safe way: textContent, never markup.
  function setText(el, s) { if (el) el.textContent = cleanText(s); return el; }

  // What a live or replay answer says, with the missing parts filled in, so the page needs no defensive checks.
  function normalizeAnswer(a) {
    a = a || {};
    const frames = Array.isArray(a.frames) ? a.frames.map((f) => ({ t: +f.t || 0, units: Array.isArray(f.units) ? f.units : [], path: f.path || [] })) : [];
    frames.sort((x, y) => x.t - y.t);
    return {
      mode: a.mode === "replay" ? "replay" : "live", state: a.state || (a.mode === "replay" ? "live" : ""),
      reason: a.reason || "", agent: a.agent || "", map: numberOrNull(a.map), at: a.at || "",
      duration: +a.duration || 0, t: +a.t || 0, units: Array.isArray(a.units) ? a.units : [], frames,
      chat: Array.isArray(a.chat) ? a.chat : [], events: Array.isArray(a.events) ? a.events : [], notes: Array.isArray(a.notes) ? a.notes : [],
    };
  }

  // The parsed scene: vertices and indices are arrays and each tile says where it is.
  function normalizeScene(s) {
    s = s || {};
    const tiles = (Array.isArray(s.tiles) ? s.tiles : []).map((t) => {
      const vertices = Array.isArray(t.vertices) ? t.vertices : [];
      let minZ = Infinity, maxZ = -Infinity;
      for (let i = 2; i < vertices.length; i += 3) { minZ = Math.min(minZ, vertices[i]); maxZ = Math.max(maxZ, vertices[i]); }
      return {
        x: +t.x || 0, y: +t.y || 0, missing: !!t.missing, vertices,
        indices: Array.isArray(t.indices) ? t.indices : [],
        min_z: isFinite(minZ) ? minZ : (+t.min_z || 0), max_z: isFinite(maxZ) ? maxZ : (+t.max_z || 0),
        triangles: +t.triangles || 0,
      };
    });
    let lo = Infinity, hi = -Infinity;
    for (const t of tiles) if (!t.missing && t.vertices.length) { lo = Math.min(lo, t.min_z); hi = Math.max(hi, t.max_z); }
    return { map: numberOrNull(s.map), format: s.format || "", tiles, triangles: +s.triangles || 0, truncated: !!s.truncated,
      note: s.note || "", low: isFinite(lo) ? lo : 0, high: isFinite(hi) ? hi : 0 };
  }

  // recordLabel is one entry of the record picker: the name, the map when the record names one (map 0 is a real
  // map: only an absent map is left out) and the start.
  function recordLabel(r) {
    const map = numberOrNull(r && r.map);
    const start = r && r.start ? String(r.start) : "";
    return (r && r.name ? String(r.name) : "") + (map != null ? " · map " + map : "") + (start ? " · " + start : "");
  }

  // The nine commands of the page's status line, so the page and its check agree on the words.
  function statusText(mode, state, reason, map) {
    if (mode === "replay") return "Replay of a recorded run" + (map != null ? " (map " + map + ")" : "");
    switch (state) {
      case "live": return "Live" + (map != null ? " (map " + map + ")" : "");
      case "no-serve": return "No serve: " + (reason || "the serve is not answering");
      case "waiting": return "Waiting: " + (reason || "the serve has not answered yet");
      default: return reason || "Live";
    }
  }

  // The generated scene (`forever-agent scene3d-export`) is one folder per map under /api/view3d/assets, plus the
  // shared wmo/, m2/ and minis/ folders at the export root (a model is the same on every map, so it is stored once).
  // Every name is built from numbers the page itself holds: the route matches the same shape on the server.
  function assetURL(map, path) { return "/api/view3d/assets/" + encodeURIComponent(String(map)) + "/" + path; }
  function indexURL(map) { return assetURL(map, "index.json"); }
  function terrainURL(map, t) { return assetURL(map, "terrain/" + t.x + "_" + t.y + ".glb"); }
  function placementsURL(map, t) { return assetURL(map, "placements/" + t.x + "_" + t.y + ".json"); }
  function globalPlacementsURL(map) { return assetURL(map, "placements/global.json"); }
  function modelURL(map, kind, fdid) { return assetURL(map, (kind === "m2" ? "m2/" : "wmo/") + fdid + ".glb"); }
  // A spell's icon, exported once from the client (scene3d-export --icons); "" when the frame names no spell.
  function iconURL(map, spellId) {
    const id = Math.trunc(+spellId);
    return id > 0 ? "/api/view3d/assets/icons/" + id + ".png" : "";
  }
  function tileKey(t) { return t.x + ":" + t.y; }
  function tileOfKey(key) { const a = String(key).split(":"); return { x: Math.trunc(+a[0]) || 0, y: Math.trunc(+a[1]) || 0 }; }

  // The index.json of an exported map: the tiles that exist, whether the map has a WDT-level WMO (a dungeon),
  // and the file data ids of the WMOs and M2s written so far. Unknown or out-of-range entries are dropped, so
  // the page only asks for names the server's own rule accepts.
  function normalizeIndex(j) {
    j = j || {};
    const seen = new Set(), tiles = [];
    for (const t of Array.isArray(j.tiles) ? j.tiles : []) {
      if (!Array.isArray(t) || t.length < 2) continue;
      const r = Math.trunc(+t[0]), c = Math.trunc(+t[1]);
      const key = r + ":" + c;
      if (!(r >= 0 && r < TILE_GRID && c >= 0 && c < TILE_GRID) || seen.has(key)) continue;
      seen.add(key);
      tiles.push({ x: r, y: c });
    }
    const ids = (v) => {
      const out = [], have = new Set();
      for (const n of Array.isArray(v) ? v : []) {
        const id = Math.trunc(+n);
        if (Number.isFinite(id) && id > 0 && !have.has(id)) { have.add(id); out.push(id); }
      }
      return out;
    };
    return { version: Math.trunc(+j.version) || 0, map: numberOrNull(j.map), global: !!j.global, tiles, wmo: ids(j.wmo), m2: ids(j.m2) };
  }

  // One placement file: [{kind, fdid, pos:[x,y,z], rot:[qx,qy,qz,qw], scale}], already in the scene's frame. A
  // placement with no usable position, rotation or scale gets the identity, so a partly written file still draws.
  function normalizePlacements(j) {
    const out = [];
    const vector = (v, n, fill) => {
      if (!Array.isArray(v) || v.length < n) return fill;
      const a = [];
      for (let i = 0; i < n; i++) {
        const x = +v[i];
        if (!Number.isFinite(x)) return fill;
        a.push(x);
      }
      return a;
    };
    for (const p of Array.isArray(j) ? j : []) {
      if (!p || (p.kind !== "wmo" && p.kind !== "m2")) continue;
      const fdid = Math.trunc(+p.fdid);
      if (!(Number.isFinite(fdid) && fdid > 0)) continue;
      const s = +p.scale;
      out.push({
        kind: p.kind, fdid, pos: vector(p.pos, 3, [0, 0, 0]), rot: vector(p.rot, 4, [0, 0, 0, 1]),
        scale: Number.isFinite(s) && s > 0 ? s : 1,
      });
    }
    return out;
  }

  // The selected tiles that index.json says were exported: only those have a terrain GLB to load.
  function availableTiles(index, tiles) {
    if (!index || !Array.isArray(index.tiles)) return [];
    const have = new Set(index.tiles.map(tileKey));
    return tiles.filter((t) => have.has(tileKey(t)));
  }

  // The mini models a unit can draw with. A player or bot (agent/party) is always its race/gender character model and
  // never a creature display: a display id it may carry is the client's character display, not a creature. An NPC or
  // creature (hostile/neutral) is always its display id; a race/gender on a creature is ignored. Missing file = the
  // token.
  function miniPaths(u, map) {
    if (!u) return [];
    const prefix = map === undefined || map === null || map === "" ? "" : String(map) + "/";
    const player = u.kind === "agent" || u.kind === "party";
    if (player) {
      const r = Math.trunc(+u.race), g = Math.trunc(+u.gender);
      if (Number.isFinite(r) && r > 0 && Number.isFinite(g) && g >= 0) return [prefix + "minis/race-" + r + "-" + g + ".glb"];
      return [];
    }
    const d = Math.trunc(+u.display_id);
    return Number.isFinite(d) && d > 0 ? [prefix + "minis/" + d + ".glb"] : [];
  }
  function miniPath(u, map) {
    const p = miniPaths(u, map);
    return p.length ? p[0] : "";
  }
  function miniURL(map, u) {
    const p = miniPath(u, map);
    return p ? "/api/view3d/assets/" + p : "";
  }

  // The spell in hand, as the page draws it: id, readable name, and the timing when the frame carries it.
  function castModel(c, text) {
    if (!c && !text) return null;
    c = c || {};
    const id = Math.trunc(+c.id) || 0;
    const name = c.name ? String(c.name) : (text ? String(text) : "");
    const total = Math.max(0, Math.trunc(+c.total_ms) || 0);
    const left = Math.max(0, Math.min(total || Infinity, Math.trunc(+c.left_ms) || 0));
    return { id, name: name || "Casting", left, total, target: c.target ? String(c.target) : "" };
  }

  // Cast progress 0..1: the real fraction when the frame knows the timing, else a slow pulse so the bar reads as
  // "casting" without inventing a duration.
  function castProgress(c, nowMs) {
    if (!c) return 0;
    if (c.total > 0) return Math.max(0, Math.min(1, 1 - c.left / c.total));
    return 0.5 + 0.5 * Math.sin((nowMs || 0) / 320);
  }

  // The horizontal speed a unit moved at between two samples, in yards a second.
  function speedOf(prev, cur, dt) {
    if (!prev || !cur || !(dt > 0)) return 0;
    const dx = cur.x - prev.x, dy = cur.y - prev.y, dz = cur.z - prev.z;
    return Math.sqrt(dx * dx + dy * dy + dz * dz) / dt;
  }

  // Which mini clip a unit plays: death, a spell, a melee swing, then walk or run by speed (Idle/Stand when still).
  // The mini's clip names are the exporter's: Stand, Walk, Run, Attack, SpellCast, Death, Dead.
  function miniClip(m, speed) {
    if (m.dead) return "Death";
    if (m.cast) return "SpellCast";
    if (/attack|swing|melee|strike/i.test(m.action || "")) return "Attack";
    if (speed > 4) return "Run";
    if (speed > 0.25) return "Walk";
    return "Stand";
  }

  // The orbit yaw that puts the camera behind a unit whose facing is a (game radians, 0 north, growing west). The
  // scene offset of the camera is (cos yaw, sin yaw) in (x, z); behind means the opposite of (cos a, -sin a).
  function thirdPersonYaw(facing) { return Math.atan2(Math.sin(facing || 0), -Math.cos(facing || 0)); }

  // The unit after id in units, wrapping; id not in the list starts at the first (step 1) or the last (step -1).
  function nextUnit(units, id, step) {
    const list = units || [];
    if (!list.length) return null;
    const s = step < 0 ? -1 : 1;
    let i = list.findIndex((u) => String(u.id) === String(id));
    if (i < 0) i = s > 0 ? -1 : 0;
    return list[(i + s + list.length) % list.length];
  }

  const api = { TILE_YARDS, TILE_GRID, MAX_TILES, SPEEDS, KINDS, worldPos, tileOf, tileExtent, selectTiles, sceneURL, liveURL,
    recordsURL, replayURL, assetURL, indexURL, terrainURL, placementsURL, globalPlacementsURL, modelURL, iconURL, tileKey, tileOfKey,
    miniPath, miniPaths, miniURL, castModel, castProgress, speedOf, miniClip, thirdPersonYaw, nextUnit,
    tokenColor, unitClassColor, hpColor, powerColor, roleKind, roleColor, ringRadius, mixHex,
    normalizeIndex, normalizePlacements, availableTiles,
    markerModel, facingYaw, answerMap, fraction, interpolate, shortAngle, newTimeline, setRate, seek, playPause, advance,
    cleanText, setText, normalizeAnswer, normalizeScene, statusText, recordLabel, pollDue };
  if (typeof module !== "undefined" && module.exports) module.exports = api; else root.View3DCore = api;
})(typeof self !== "undefined" ? self : this);
