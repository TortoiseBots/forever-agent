#!/usr/bin/env python3
"""Build the forever-agent map-art folder from the WoW minimap tile set.

World coordinates used by the source data: x grows north, y grows west.
A world rect {xN, xS, y0 (east edge), y1 (west edge)} becomes the
dashboard drawing-plane rect with:

    x = -y1
    y = -xN
    w = y1 - y0
    h = xN - xS

Every rect written by this tool is computed with that formula (then
rounded to 1e-6 of a world unit so the JSON stays stable).

Usage:
    python tools/mapart/export_mapart.py --map-dir <src> --out <dst> \
        [--maps 0,1] [--check]

Without --check the folder is built in a staging folder beside --out, verified
there, and only then swapped in, so a failed run leaves the previous export
untouched. --out must be empty or carry the stamp a previous export wrote, and
it may not overlap --map-dir; the destination is checked again at publication,
and a folder without this tool's stamp is kept, never deleted. One export per
--out runs at a time (a lock file sits beside it). With --check only the
verification pass runs against an existing folder. Exit code is non-zero on any
verification failure.
"""

import argparse
import json
import math
import os
import random
import re
import shutil
import sys
import tempfile
from typing import NoReturn

from PIL import Image, ImageDraw

# Layer table: id, label, style, max_ypp, file pattern.
# The order here is the order written into <map>.json.
LAYER_SPEC = [
    ("terrain", "Terrain", "terrain", 0),
    ("terrain_detail", "Terrain detail", "terrain", 12),
    ("atlas_fill", "Base map under the atlas", "atlas", 12),
    ("atlas", "Drawn world map (atlas)", "atlas", 12),
    ("city", "Capital floor plans", "atlas", 5),
]

ALPHA_INSIDE_SAMPLES = 40
ALPHA_OUTSIDE_SAMPLES = 40
ROUND_DIGITS = 6

# The dashboard's own rule for a tile file name (internal/dashboard/mapart.go): a relative .png, every segment starting
# with a letter or a digit. A manifest the dashboard would refuse must fail verification here too.
MAPART_FILE_RE = re.compile(r"^(?:[A-Za-z0-9][A-Za-z0-9._-]*/)*[A-Za-z0-9][A-Za-z0-9._-]*\.png$")
# STAMP marks a folder this tool wrote: the only non-empty --out a rebuild may replace. Its content names the tool, so a
# folder that merely holds a file of that name is not ours. STAMP_TOOL is that name.
STAMP = ".mapart-stamp"
STAMP_TOOL = "tools/mapart/export_mapart.py"
# STAGING marks a folder as an unfinished build for one exact --out. A staging folder also carries the export stamp, but
# the stamp alone does not say "staging": a finished export this tool wrote is stamped too, and a sibling someone
# published under a similar name must never be cleaned up. Only a staging marker naming THIS destination is removed.
STAGING = ".mapart-staging"
# LOCK, BUILD and OLD are the names this tool uses beside --out, in its own namespace: the per-destination lock, the
# staging folders a build writes and verifies, and the parked previous export.
LOCK_SUFFIX = ".mapart-lock"
BUILD_SUFFIX = ".mapart-build"
OLD_SUFFIX = ".mapart-old"


def die(msg) -> NoReturn:
    print("ERROR: %s" % msg, file=sys.stderr)
    sys.exit(2)


def _real(path):
    return os.path.normcase(os.path.realpath(os.path.abspath(path)))


def _inside(child, parent):
    """True when child is parent or lies under it; two different drives never contain each other."""
    try:
        return os.path.commonpath([child, parent]) == parent
    except ValueError:
        return False


def _managed_paths(out_dir):
    """Every path the exporter may create, park or remove beside --out: the destination, its lock, its parked export and
    any staging folder of a previous run. Fixed names and one prefix (with its trailing dash), all in the tool's own
    namespace; a sibling named like <out>.mapart-buildings is not ours and is never touched."""
    parent = os.path.dirname(out_dir) or "."
    base = os.path.basename(out_dir)
    paths = [out_dir, out_dir + LOCK_SUFFIX, out_dir + OLD_SUFFIX]
    prefix = base + BUILD_SUFFIX + "-"
    try:
        names = os.listdir(parent)
    except OSError:
        names = []
    paths.extend(os.path.join(parent, n) for n in names if n.startswith(prefix))
    return paths


def write_staging(staging, out_dir):
    """Mark a staging folder as an unfinished build for exactly this --out (resolved)."""
    with open(os.path.join(staging, STAGING), "w", encoding="utf-8") as fh:
        json.dump({"tool": STAMP_TOOL, "staging_for": _real(out_dir)}, fh)
        fh.write("\n")


def staging_ok(path, out_dir):
    """True when path carries the staging marker naming --out: only such a folder is an abandoned build of this
    destination, and only such a folder may be cleaned up. A finished export is stamped but not staged."""
    try:
        with open(os.path.join(path, STAGING), "r", encoding="utf-8") as fh:
            doc = json.load(fh)
    except (OSError, ValueError):
        return False
    return (isinstance(doc, dict) and doc.get("tool") == STAMP_TOOL
            and doc.get("staging_for") == _real(out_dir))


def _reserved_name(path):
    """True when the last component of path is a name this tool reserves: <anything>.mapart-old, <anything>.mapart-lock or
    a staging folder <anything>.mapart-build-*. An ordinary command must not publish an export into a path the tool
    itself manages."""
    name = os.path.basename(os.path.normpath(os.path.abspath(path))).lower()
    return (name.endswith(OLD_SUFFIX) or name.endswith(LOCK_SUFFIX)
            or (BUILD_SUFFIX + "-") in name)


def check_out_dir(src_dir, out_dir):
    """Refuse an --out this tool must not replace: one overlapping the source, or a non-empty folder it did not write.
    The source is also checked against every path the tool manages, so a source nested inside a staging or parked folder
    is refused before any cleanup can touch it. Neither flag may name one of the tool's own managed paths."""
    for label, path in (("--map-dir", src_dir), ("--out", out_dir)):
        if _reserved_name(path):
            die("refusing: %s names a path this tool manages (%s); a name carrying %s or ending in %s is reserved"
                % (label, os.path.basename(os.path.normpath(path)), BUILD_SUFFIX + "-*", OLD_SUFFIX))
    for managed in _managed_paths(out_dir):
        src, path = _real(src_dir), _real(managed)
        if _inside(src, path) or _inside(path, src):
            die("refusing: --map-dir and a path this tool manages overlap (%s, %s)" % (src, path))
    out = _real(out_dir)
    if os.path.exists(out) and not os.path.isdir(out):
        die("--out is not a folder: %s" % out)
    if os.path.isdir(out):
        names = os.listdir(out)
        if names and not stamp_ok(out):
            die("refusing to replace %s: it is not empty and carries no %s stamp from a previous export; "
                "point --out at an empty folder or at the folder this tool wrote" % (out, STAMP))
    old = out_dir + OLD_SUFFIX
    if os.path.exists(old) and (not os.path.isdir(old) or not stamp_ok(old)):
        die("refusing: %s exists beside --out and is not a folder this tool parked; move it away first" % old)


def clean_stale_builds(out_dir):
    """Remove the staging folders a killed run of THIS destination left beside --out. Only a folder whose staging marker
    names this --out is touched: a finished export published under a similar name, or an unrelated directory sharing the
    prefix, is left alone."""
    removed = []
    prefix = os.path.basename(out_dir) + BUILD_SUFFIX + "-"
    for path in _managed_paths(out_dir):
        if not os.path.basename(path).startswith(prefix):
            continue
        if os.path.isdir(path) and staging_ok(path, out_dir):
            shutil.rmtree(path, ignore_errors=True)
            removed.append(path)
    return removed


def stamp_ok(out_dir):
    """True when the folder carries the stamp this tool writes, with this tool's name in it: a folder that merely holds a
    file named .mapart-stamp (empty, another tool's, or not JSON) is not ours."""
    try:
        with open(os.path.join(out_dir, STAMP), "r", encoding="utf-8") as fh:
            doc = json.load(fh)
    except (OSError, ValueError):
        return False
    return isinstance(doc, dict) and doc.get("tool") == STAMP_TOOL


def acquire_lock(out_dir):
    """Take the per-destination lock beside --out, so two exports cannot stage and swap over each other. Returns its path."""
    path = out_dir + LOCK_SUFFIX
    try:
        fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY)
    except FileExistsError:
        die("another export is building %s (lock %s is held); wait for it, or delete the lock if no export is running"
            % (out_dir, path))
    with os.fdopen(fd, "w", encoding="utf-8") as fh:
        fh.write("%d\n" % os.getpid())
    return path


def release_lock(path):
    try:
        os.remove(path)
    except OSError:
        pass


def write_stamp(out_dir, ids):
    with open(os.path.join(out_dir, STAMP), "w", encoding="utf-8") as fh:
        json.dump({"tool": "tools/mapart/export_mapart.py", "maps": sorted(ids)}, fh)
        fh.write("\n")


def swap_in(staging, out_dir):
    """Replace out_dir with staging after a clean verify. The destination is re-checked at publication: a folder that
    appeared or changed while the export was building is refused, never deleted, and a folder without our stamp is kept.
    The previous export is parked beside --out until the new one is in place, and a killed run's parked folder is put back
    by the next run instead of being deleted."""
    old = out_dir + OLD_SUFFIX
    if os.path.exists(old):
        if not os.path.isdir(old) or not stamp_ok(old):
            die("refusing: %s exists beside --out and is not a folder this tool parked; move it away first" % old)
        if os.path.isdir(out_dir) and stamp_ok(out_dir):
            shutil.rmtree(old, ignore_errors=True)  # --out is the live export; the parked copy is a leftover
        elif not os.path.isdir(out_dir):
            os.replace(old, out_dir)  # a killed run parked the previous export: put it back before anything else
        elif not os.listdir(out_dir):
            os.rmdir(out_dir)  # an empty, unstamped --out next to a parked export: the parked one is the real export
            os.replace(old, out_dir)
        # else: --out is non-empty and unstamped; both are kept and the publication check below refuses.
    if os.path.exists(out_dir) and not os.path.isdir(out_dir):
        die("refusing to replace %s: it became a file while the export was building" % out_dir)
    if os.path.isdir(out_dir):
        names = os.listdir(out_dir)
        if names and not stamp_ok(out_dir):
            die("refusing to replace %s: it changed while the export was building and carries no %s stamp from this tool"
                % (out_dir, STAMP))
    parked = False
    try:
        if os.path.isdir(out_dir):
            if os.path.exists(old):
                shutil.rmtree(old, ignore_errors=True)
            os.replace(out_dir, old)
            parked = True
        os.replace(staging, out_dir)
    except BaseException:
        if parked and not os.path.isdir(out_dir):
            os.replace(old, out_dir)
        raise
    if parked:
        shutil.rmtree(old, ignore_errors=True)


def keep_layers(layers):
    """Drop a layer with no tiles: the dashboard refuses a whole manifest when any layer is empty."""
    return [layer for layer in layers if layer.get("tiles")]


def manifest_problems(doc, mid):
    """The dashboard's own manifest rules (internal/dashboard/mapart.go), as verify's problems."""
    problems = []
    got = doc.get("map")
    if not isinstance(got, int) or isinstance(got, bool) or got != int(mid):
        problems.append("map %d: the manifest says map %r" % (mid, got))
    layers = doc.get("layers", [])
    if not isinstance(layers, list) or not layers:
        problems.append("map %d: no layers (the dashboard rejects the manifest)" % mid)
        return problems
    for layer in layers:
        lid = layer.get("id")
        if not isinstance(lid, str) or not lid.strip():
            problems.append("map %d: a layer has no id" % mid)
            lid = "?"
        style = layer.get("style", "")
        if style not in ("", "terrain", "atlas"):
            problems.append("map %d layer %s: style %r, want terrain, atlas or nothing" % (mid, lid, style))
        my = layer.get("max_ypp", 0)
        if not isinstance(my, (int, float)) or not math.isfinite(float(my)) or float(my) < 0:
            problems.append("map %d layer %s: max_ypp %r, want a zoom in yards per pixel or 0" % (mid, lid, my))
        tiles = layer.get("tiles", [])
        if not isinstance(tiles, list) or not tiles:
            problems.append("map %d layer %s: no tiles (the dashboard rejects the whole manifest)" % (mid, lid))
            continue
        for idx, tile in enumerate(tiles):
            rel = tile.get("file", "") if isinstance(tile, dict) else ""
            if not isinstance(rel, str) or not MAPART_FILE_RE.match(rel):
                problems.append("map %d layer %s tile %d: %r is not a relative .png the dashboard accepts"
                                % (mid, lid, idx, rel))
    return problems


def load_json(path):
    with open(path, "r", encoding="utf-8") as fh:
        return json.load(fh)


def world_rect(w):
    """World rect -> drawing-plane rect (x, y, w, h), per the fixed formula."""
    x = -float(w["y1"])
    y = -float(w["xN"])
    width = float(w["y1"]) - float(w["y0"])
    height = float(w["xN"]) - float(w["xS"])
    return (
        round(x, ROUND_DIGITS),
        round(y, ROUND_DIGITS),
        round(width, ROUND_DIGITS),
        round(height, ROUND_DIGITS),
    )


def continental_box(bounds):
    """Whole continental box as a drawing-plane rect."""
    return world_rect(bounds)


def tile_px_rect(rect, box, img_w, img_h):
    """Drawing-plane rect -> pixel rect in the base image's own pixel space."""
    x, y, w, h = rect
    bx, by, bw, bh = box
    return (
        (x - bx) / bw * img_w,
        (y - by) / bh * img_h,
        w / bw * img_w,
        h / bh * img_h,
    )


def build_mask(px_rects, img_w, img_h, extra_px):
    """L mask, 255 inside the union of the rects (grown outward by extra_px)."""
    mask = Image.new("L", (img_w, img_h), 0)
    draw = ImageDraw.Draw(mask)
    for px0, py0, pw, ph in px_rects:
        x0 = int(math.floor(px0)) - extra_px
        y0 = int(math.floor(py0)) - extra_px
        x1 = int(math.ceil(px0 + pw)) + extra_px
        y1 = int(math.ceil(py0 + ph)) + extra_px
        x0 = max(0, min(img_w - 1, x0))
        y0 = max(0, min(img_h - 1, y0))
        x1 = max(0, min(img_w - 1, x1))
        y1 = max(0, min(img_h - 1, y1))
        if x1 < x0 or y1 < y0:
            continue
        draw.rectangle([x0, y0, x1, y1], fill=255)
    return mask


def copy_png(src, dst, stats):
    """Byte copy, accounting the copied PNG in the stats dict."""
    shutil.copyfile(src, dst)
    size = os.path.getsize(dst)
    stats["files"] += 1
    stats["bytes"] += size
    return size


def map_entry(maps_doc, mid):
    for m in maps_doc["maps"]:
        if int(m["id"]) == int(mid):
            return m
    return None


def build_map(out_dir, src_dir, entries, maps_doc, atlas_doc, cid_doc, stats):
    """Write one <id>.json plus its PNG folder tree. Returns the layer summary."""
    mid = entries["id"]
    name = entries["name"]
    bounds = entries["bounds"]
    img_w, img_h = entries["art"]
    box = continental_box(bounds)
    layers = []

    # --- terrain: the whole continental box, one tile ---------------------
    terrain_rel = "terrain_%d.png" % mid
    src_world = os.path.join(src_dir, "world_%d.png" % mid)
    if not os.path.exists(src_world):
        die("missing source base image %s" % src_world)
    shutil.copyfile(src_world, os.path.join(out_dir, terrain_rel))
    layers.append({
        "id": "terrain", "label": "Terrain", "style": "terrain", "max_ypp": 0,
        "tiles": [{
            "file": terrain_rel,
            "x": box[0], "y": box[1], "w": box[2], "h": box[3],
        }],
    })

    # --- terrain_detail: one tile per maps.json tile -----------------------
    detail_dir = "terrain_%d" % mid
    os.makedirs(os.path.join(out_dir, detail_dir), exist_ok=True)
    detail_tiles = []
    px_rects = []
    for t in entries.get("tiles", []):
        base = os.path.basename(t["file"])
        rel = detail_dir + "/" + base
        rect = world_rect(t)
        dst = os.path.join(out_dir, detail_dir, base)
        copy_png(os.path.join(src_dir, "minimap", base), dst, stats)
        detail_tiles.append({
            "file": rel, "x": rect[0], "y": rect[1], "w": rect[2], "h": rect[3],
        })
        px_rects.append(tile_px_rect(rect, box, img_w, img_h))
    layers.append({
        "id": "terrain_detail", "label": "Terrain detail", "style": "terrain",
        "max_ypp": 12, "tiles": detail_tiles,
    })

    # --- atlas_fill: whole continental box, copied base ---------------------
    fill_rel = "atlas_fill_%d.png" % mid
    src_fill = os.path.join(src_dir, "atlas_fill_%d.png" % mid)
    if not os.path.exists(src_fill):
        die("missing source atlas fill %s" % src_fill)
    copy_png(src_fill, os.path.join(out_dir, fill_rel), stats)
    layers.append({
        "id": "atlas_fill", "label": "Base map under the atlas", "style": "atlas",
        "max_ypp": 12, "tiles": [{
            "file": fill_rel,
            "x": box[0], "y": box[1], "w": box[2], "h": box[3],
        }],
    })

    # --- atlas: drawn world-map tiles for this map -------------------------
    os.makedirs(os.path.join(out_dir, "atlas"), exist_ok=True)
    atlas_tiles = []
    for t in atlas_doc["tiles"]:
        if int(t["map"]) != int(mid):
            continue
        fname = "%d_%d.png" % (t["i"], t["j"])
        rect = world_rect(t["w"])
        copy_png(os.path.join(src_dir, "atlas", fname),
                 os.path.join(out_dir, "atlas", fname), stats)
        atlas_tiles.append({
            "file": "atlas/" + fname,
            "x": rect[0], "y": rect[1], "w": rect[2], "h": rect[3],
        })
    layers.append({
        "id": "atlas", "label": "Drawn world map (atlas)", "style": "atlas",
        "max_ypp": 12, "tiles": atlas_tiles,
    })

    # --- city: capital floor plans -----------------------------------------
    os.makedirs(os.path.join(out_dir, "city"), exist_ok=True)
    city_tiles = []
    for c in cid_doc.get("list", []):
        if int(c["map"]) != int(mid):
            continue
        fname = "%d.png" % int(c["id"])
        rect = world_rect(c)
        copy_png(os.path.join(src_dir, "city", fname),
                 os.path.join(out_dir, "city", fname), stats)
        city_tiles.append({
            "file": "city/" + fname,
            "x": rect[0], "y": rect[1], "w": rect[2], "h": rect[3],
        })
    layers.append({
        "id": "city", "label": "Capital floor plans", "style": "atlas",
        "max_ypp": 5, "tiles": city_tiles,
    })

    # --- <id>.json ----------------------------------------------------------
    # The dashboard rejects a whole manifest when any layer has no tiles, so an optional layer that found no art for
    # this map is left out rather than written empty.
    layers = keep_layers(layers)
    if not layers:
        die("map %d has no tiles for any layer" % mid)
    doc = {"map": mid, "name": name, "layers": layers}
    with open(os.path.join(out_dir, "%d.json" % mid), "w", encoding="utf-8") as fh:
        json.dump(doc, fh, indent=1)

    # --- terrain_<id>.png: alpha cut to the tile coverage ------------------
    mask = build_mask(px_rects, img_w, img_h, extra_px=1)
    terrain_img = Image.open(src_world).convert("RGBA")
    if terrain_img.size != (img_w, img_h):
        die("base image %s is %dx%d, maps.json says %dx%d"
            % (src_world, terrain_img.size[0], terrain_img.size[1], img_w, img_h))
    terrain_img.putalpha(mask)
    terrain_img.save(os.path.join(out_dir, terrain_rel), format="PNG")

    return [(layer["id"], len(layer["tiles"])) for layer in layers]


def build_world(out_dir, src_dir, maps_doc, frame_ids, stats):
    """world.json, world_crop_<id>.png and world_atlas.png."""
    continents = []
    for mid in frame_ids:
        entry = map_entry(maps_doc, mid)
        if entry is None or not isinstance(entry.get("world"), dict):
            continue
        world = entry["world"]
        frame = world.get("frame")
        if not frame:
            continue
        crop = world["crop"]
        x0, y0, x1, y1 = [int(v) for v in crop]
        src_world = os.path.join(src_dir, "world_%d.png" % mid)
        src_img = Image.open(src_world)
        crop_img = src_img.crop((x0, y0, x1, y1))
        crop_img.save(os.path.join(out_dir, "world_crop_%d.png" % mid), format="PNG")
        # The crop's own rectangle in the drawing plane: the picture must be placed by mapping THIS rect through the
        # continent's UiMap frame, not stretched over the whole frame box (the crop is the land box, and its aspect is
        # not the assignment box's).
        b, art = entry["bounds"], entry["art"]
        yA = b["y1"] + (x0 / art[0]) * (b["y0"] - b["y1"])
        yB = b["y1"] + (x1 / art[0]) * (b["y0"] - b["y1"])
        xA = b["xN"] + (y0 / art[1]) * (b["xS"] - b["xN"])
        xB = b["xN"] + (y1 / art[1]) * (b["xS"] - b["xN"])
        plane = [-max(yA, yB), -max(xA, xB), abs(yB - yA), abs(xB - xA)]
        continents.append({
            "map": entry["id"],
            "name": entry["name"],
            "terrain": "world_crop_%d.png" % mid,
            "plane": [round(v, 3) for v in plane],
            "frame": [float(v) for v in frame],
        })

    world_doc = {"w": 1002, "h": 668, "atlas": "world_atlas.png",
                 "continents": continents}
    with open(os.path.join(out_dir, "world.json"), "w", encoding="utf-8") as fh:
        json.dump(world_doc, fh, indent=1)

    src_atlas = os.path.join(src_dir, "zone", "947_full.png")
    if not os.path.exists(src_atlas):
        die("missing world atlas %s" % src_atlas)
    copy_png(src_atlas, os.path.join(out_dir, "world_atlas.png"), stats)
    return len(continents)


def folder_stats(out_dir):
    files = 0
    total = 0
    pngs = 0
    png_bytes = 0
    for root, _dirs, names in os.walk(out_dir):
        for fn in names:
            p = os.path.join(root, fn)
            try:
                size = os.path.getsize(p)
            except OSError:
                continue
            files += 1
            total += size
            if fn.lower().endswith(".png"):
                pngs += 1
                png_bytes += size
    return files, total, pngs, png_bytes


def verify(out_dir, src_dir, ids):
    """Run all spec checks against an existing output folder. Returns problems."""
    problems = []
    maps_doc = load_json(os.path.join(src_dir, "maps.json"))
    by_id = {int(m["id"]): m for m in maps_doc["maps"]}

    for mid in ids:
        json_path = os.path.join(out_dir, "%d.json" % mid)
        if not os.path.exists(json_path):
            problems.append("missing %s" % json_path)
            print("  map %d: MISSING <id>.json" % mid)
            continue
        try:
            doc = load_json(json_path)
        except Exception as exc:  # noqa: BLE001 - report, do not crash
            problems.append("unparseable %s: %s" % (json_path, exc))
            continue
        # The dashboard's own rules first: a manifest it would refuse must fail here, not pass and be dropped there.
        problems.extend(manifest_problems(doc, mid))

        print("  map %d (%s):" % (mid, doc.get("name", "?")))
        entry = by_id.get(int(mid))
        img_w = img_h = None
        if entry is not None:
            img_w, img_h = entry["art"]

        for layer in doc.get("layers", []):
            lid = layer.get("id")
            tiles = layer.get("tiles", [])
            first_size = None
            for idx, t in enumerate(tiles):
                rect = (t.get("x"), t.get("y"), t.get("w"), t.get("h"))
                if not all(isinstance(v, (int, float)) for v in rect):
                    problems.append("map %d layer %s tile %d: non-numeric rect"
                                    % (mid, lid, idx))
                    continue
                if not all(math.isfinite(float(v)) for v in rect):
                    problems.append("map %d layer %s tile %d: non-finite rect"
                                    % (mid, lid, idx))
                    continue
                if float(rect[2]) <= 0 or float(rect[3]) <= 0:
                    problems.append("map %d layer %s tile %d: non-positive size"
                                    % (mid, lid, idx))

                rel = t.get("file", "")
                path = os.path.join(out_dir, *rel.split("/"))
                if not os.path.exists(path):
                    problems.append("map %d layer %s: missing file %s"
                                    % (mid, lid, rel))
                    continue
                try:
                    with Image.open(path) as im:
                        size = im.size
                        im.verify()
                except Exception as exc:  # noqa: BLE001
                    problems.append("map %d layer %s: unreadable PNG %s: %s"
                                    % (mid, lid, rel, exc))
                    continue
                expected = _expected_size(src_dir, lid, mid, rel)
                if expected is not None and size != expected:
                    problems.append("map %d layer %s: %s is %dx%d, expected %dx%d"
                                    % (mid, lid, rel, size[0], size[1],
                                       expected[0], expected[1]))
                if idx == 0:
                    first_size = size
            shown = ("first %dx%d" % first_size) if first_size else "no tiles"
            print("    %-14s %5d tiles, %s" % (lid, len(tiles), shown))

        # --- terrain alpha sampling ---------------------------------------
        if entry is None:
            continue
        if img_w is None or img_h is None:
            problems.append("map %d: no maps.json entry" % mid)
            continue
        img_w = int(img_w)
        img_h = int(img_h)
        box = continental_box(entry["bounds"])
        px_rects = []
        for t in entry.get("tiles", []):
            px_rects.append(tile_px_rect(world_rect(t), box, img_w, img_h))
        strict = build_mask(px_rects, img_w, img_h, extra_px=1)
        guard = build_mask(px_rects, img_w, img_h, extra_px=5)

        terrain_path = os.path.join(out_dir, "terrain_%d.png" % mid)
        if not os.path.exists(terrain_path):
            problems.append("missing %s" % terrain_path)
            continue
        alpha = Image.open(terrain_path).convert("RGBA").getchannel("A")

        # Inside samples: centres of tiles that fall inside the image.
        centres = []
        for pr in px_rects:
            cx = int(pr[0] + pr[2] / 2.0)
            cy = int(pr[1] + pr[3] / 2.0)
            if 0 <= cx < img_w and 0 <= cy < img_h:
                centres.append((cx, cy))
        inside_pts = _spread(centres, ALPHA_INSIDE_SAMPLES)
        inside_ok = 0
        for pt in inside_pts:
            if alpha.getpixel(pt) == 255:
                inside_ok += 1

        # Outside samples: points well away from any tile rect.
        rng = random.Random(424242 + int(mid))
        outside_pts = []
        tries = 0
        while len(outside_pts) < ALPHA_OUTSIDE_SAMPLES and tries < 200000:
            tries += 1
            pt = (rng.randrange(img_w), rng.randrange(img_h))
            if guard.getpixel(pt) == 0:
                outside_pts.append(pt)
        outside_ok = 0
        for pt in outside_pts:
            if alpha.getpixel(pt) == 0:
                outside_ok += 1

        print("    alpha: inside %d/%d pass, outside %d/%d pass"
              % (inside_ok, len(inside_pts), outside_ok, len(outside_pts)))
        if len(inside_pts) < ALPHA_INSIDE_SAMPLES:
            problems.append("map %d: only %d inside alpha samples available"
                            % (mid, len(inside_pts)))
        if inside_ok != len(inside_pts):
            problems.append("map %d: %d inside alpha samples are not 255"
                            % (mid, len(inside_pts) - inside_ok))
        if len(outside_pts) < ALPHA_OUTSIDE_SAMPLES:
            problems.append("map %d: only %d outside alpha samples available"
                            % (mid, len(outside_pts)))
        if outside_ok != len(outside_pts):
            problems.append("map %d: %d outside alpha samples are not 0"
                            % (mid, len(outside_pts) - outside_ok))

        # --- world crop ----------------------------------------------------
        world = entry.get("world") or {}
        if isinstance(world, dict) and world.get("frame") and world.get("crop"):
            x0, y0, x1, y1 = [int(v) for v in world["crop"]]
            exp = (x1 - x0, y1 - y0)
            crop_path = os.path.join(out_dir, "world_crop_%d.png" % mid)
            if not os.path.exists(crop_path):
                problems.append("missing %s" % crop_path)
            else:
                with Image.open(crop_path) as im:
                    size = im.size
                print("    world_crop_%d.png %dx%d (expected %dx%d)"
                      % (mid, size[0], size[1], exp[0], exp[1]))
                if size != exp:
                    problems.append("world_crop_%d.png is %dx%d, expected %dx%d"
                                    % (mid, size[0], size[1], exp[0], exp[1]))

    # --- world.json --------------------------------------------------------
    world_json = os.path.join(out_dir, "world.json")
    if not os.path.exists(world_json):
        problems.append("missing %s" % world_json)
    else:
        try:
            wdoc = load_json(world_json)
        except Exception as exc:  # noqa: BLE001
            problems.append("unparseable world.json: %s" % exc)
            wdoc = None
        if wdoc is not None:
            if wdoc.get("w") != 1002 or wdoc.get("h") != 668:
                problems.append("world.json frame size is not 1002x668")
            atlas_path = os.path.join(out_dir, wdoc.get("atlas", ""))
            if not os.path.exists(atlas_path):
                problems.append("missing world atlas %s" % atlas_path)
            else:
                with Image.open(atlas_path) as im:
                    print("  world atlas %dx%d" % im.size)
                    if im.size != (1002, 668):
                        problems.append("world atlas is not 1002x668")
            for cont in wdoc.get("continents", []):
                cid = cont.get("map")
                src_entry = by_id.get(int(cid)) if cid is not None else None
                if src_entry is None:
                    problems.append("world.json continent map %s not in maps.json" % cid)
                    continue
                src_frame = (src_entry.get("world") or {}).get("frame") or []
                if [float(v) for v in src_frame] != [float(v) for v in cont.get("frame", [])]:
                    problems.append("world.json frame for map %s differs from source" % cid)
                crop_path = os.path.join(out_dir, cont.get("terrain", ""))
                if not os.path.exists(crop_path):
                    problems.append("world.json terrain missing for map %s" % cid)
            print("  continents: %d" % len(wdoc.get("continents", [])))

    # --- zones files -------------------------------------------------------
    zs_path = os.path.join(out_dir, "zone_shapes.json")
    if not os.path.exists(zs_path):
        problems.append("missing zone_shapes.json")
    else:
        try:
            zs = load_json(zs_path)
            maps_key = zs.get("maps", {})
            for key in ("0", "1"):
                if key not in maps_key:
                    problems.append("zone_shapes.json has no maps.%s" % key)
            print("  zone_shapes.json maps: %s" % sorted(maps_key.keys()))
        except Exception as exc:  # noqa: BLE001
            problems.append("unparseable zone_shapes.json: %s" % exc)

    zones_path = os.path.join(out_dir, "zones.json")
    if not os.path.exists(zones_path):
        problems.append("missing zones.json")
    else:
        try:
            load_json(zones_path)
        except Exception as exc:  # noqa: BLE001
            problems.append("unparseable zones.json: %s" % exc)

    # --- final PNG set sanity ---------------------------------------------
    if not os.path.isdir(out_dir):
        problems.append("output folder %s does not exist" % out_dir)
    return problems


def _expected_size(src_dir, layer_id, mid, rel):
    """Expected pixel size of a copied layer file, from its source PNG."""
    try:
        if layer_id == "terrain":
            path = os.path.join(src_dir, "world_%d.png" % mid)
        elif layer_id == "terrain_detail":
            path = os.path.join(src_dir, "minimap", os.path.basename(rel))
        elif layer_id == "atlas_fill":
            path = os.path.join(src_dir, "atlas_fill_%d.png" % mid)
        elif layer_id == "atlas":
            path = os.path.join(src_dir, "atlas", os.path.basename(rel))
        elif layer_id == "city":
            path = os.path.join(src_dir, "city", os.path.basename(rel))
        else:
            return None
        if not os.path.exists(path):
            return None
        with Image.open(path) as im:
            return im.size
    except Exception:  # noqa: BLE001 - a broken source is reported elsewhere
        return None


def _spread(items, count):
    """Pick up to count items evenly spread through the list."""
    if len(items) <= count:
        return list(items)
    step = len(items) / float(count)
    return [items[int(i * step)] for i in range(count)]


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="Export forever-agent map art from WoW minimap tiles.")
    parser.add_argument("--map-dir", required=True,
                        help="source map folder (maps.json, atlas.json, ...)")
    parser.add_argument("--out", required=True, help="output folder")
    parser.add_argument("--maps", default=None,
                        help="comma separated map ids (default: every map with a world frame)")
    parser.add_argument("--check", action="store_true",
                        help="verify an existing output folder, do not rebuild")
    args = parser.parse_args(argv)

    src_dir = os.path.abspath(args.map_dir)
    out_dir = os.path.abspath(args.out)
    if not os.path.isdir(src_dir):
        die("map dir does not exist: %s" % src_dir)
    maps_json = os.path.join(src_dir, "maps.json")
    atlas_json = os.path.join(src_dir, "atlas.json")
    city_json = os.path.join(src_dir, "city.json")
    for p in (maps_json, atlas_json, city_json):
        if not os.path.exists(p):
            die("missing source file: %s" % p)

    maps_doc = load_json(maps_json)
    atlas_doc = load_json(atlas_json)
    city_doc = load_json(city_json)

    frame_ids = [int(m["id"]) for m in maps_doc["maps"]
                 if isinstance(m.get("world"), dict) and m["world"].get("frame")]
    if args.maps:
        asked = [int(x) for x in args.maps.split(",") if x.strip() != ""]
        # Maps with a world frame are always exported (world.json needs
        # them); explicitly asked maps are added on top.
        ids = sorted(set(frame_ids) | set(asked))
    else:
        ids = frame_ids

    for mid in ids:
        if map_entry(maps_doc, mid) is None:
            die("map %d is not present in maps.json" % mid)

    if args.check:
        if not os.path.isdir(out_dir):
            die("output folder does not exist: %s" % out_dir)
        print("Checking %s" % out_dir)
        problems = verify(out_dir, src_dir, ids)
        _finish(problems, out_dir)
        return

    # --- rebuild -----------------------------------------------------------
    # The new folder is built and verified in a unique staging folder beside --out, then swapped in under a per-destination
    # lock: a failed run leaves the previous export in place, and --out is never deleted before its replacement has proven
    # itself. A killed run leaves the staging folder, and possibly a parked export, beside --out; the next run removes the
    # first and puts the second back.
    check_out_dir(src_dir, out_dir)
    parent = os.path.dirname(out_dir) or "."
    os.makedirs(parent, exist_ok=True)
    lock = acquire_lock(out_dir)
    staging = None
    try:
        # Staging folders a killed run of THIS destination left behind, recognised by their staging marker naming --out;
        # any other folder sharing the prefix is left alone. Then the parked previous export, if a killed run left --out
        # missing (check_out_dir already refused a parked folder that is not ours).
        clean_stale_builds(out_dir)
        if not os.path.isdir(out_dir) and os.path.isdir(out_dir + OLD_SUFFIX):
            os.replace(out_dir + OLD_SUFFIX, out_dir)  # ... and its parked previous export
        # A unique staging folder per run, carrying the export stamp and the staging marker before anything is written: a
        # killed run leaves a folder the next run recognises as this destination's, and the lock keeps another run out.
        staging = tempfile.mkdtemp(prefix=os.path.basename(out_dir) + BUILD_SUFFIX + "-", dir=parent)
        write_stamp(staging, ids)
        write_staging(staging, out_dir)
        stats = {"files": 0, "bytes": 0}
        print("Building %s" % out_dir)
        summaries = {}
        for mid in ids:
            entry = map_entry(maps_doc, mid)
            summaries[mid] = build_map(staging, src_dir, entry, maps_doc,
                                       atlas_doc, city_doc, stats)

        n_cont = build_world(staging, src_dir, maps_doc,
                             [i for i in ids if i in frame_ids], stats)

        for fn in ("zones.json", "zone_shapes.json"):
            src = os.path.join(src_dir, fn)
            if not os.path.exists(src):
                die("missing source file: %s" % src)
            shutil.copyfile(src, os.path.join(staging, fn))
        write_stamp(staging, ids)

        print("Layers:")
        for mid in ids:
            summary_entry = map_entry(maps_doc, mid)
            name = summary_entry["name"] if summary_entry else str(mid)
            parts = ", ".join("%s=%d" % (lid, n) for lid, n in summaries[mid])
            print("  map %d %s: %s" % (mid, name, parts))
        print("Copied PNGs: %d files, %d bytes (%.1f MiB)"
              % (stats["files"], stats["bytes"], stats["bytes"] / 1048576.0))
        print("world.json continents: %d" % n_cont)

        files, total, pngs, png_bytes = folder_stats(staging)
        print("Out folder: %s" % out_dir)
        print("Out folder size: %d bytes (%.1f MiB), %d files, %d PNGs (%.1f MiB)"
              % (total, total / 1048576.0, files, pngs, png_bytes / 1048576.0))

        # --- verify the staged folder before it replaces anything -----------
        print("")
        print("Verifying the staged folder")
        problems = verify(staging, src_dir, ids)
        if problems:
            _finish(problems, staging)
        # The folder is becoming the export, not a staging folder: the marker that allowed a future run to clean it up as
        # an abandoned build must not travel with it.
        try:
            os.remove(os.path.join(staging, STAGING))
        except OSError:
            pass
        swap_in(staging, out_dir)
    finally:
        if staging is not None and os.path.isdir(staging):
            shutil.rmtree(staging, ignore_errors=True)
        release_lock(lock)

    print("")
    _finish([], out_dir)


def _finish(problems, out_dir):
    if problems:
        print("")
        print("VERIFY FAILED: %d problem(s)" % len(problems))
        for p in problems[:60]:
            print("  - %s" % p)
        sys.exit(1)
    files, total, pngs, png_bytes = folder_stats(out_dir)
    print("VERIFY OK: %d files, %d PNGs, %.1f MiB"
          % (files, pngs, total / 1048576.0))


if __name__ == "__main__":
    main()
