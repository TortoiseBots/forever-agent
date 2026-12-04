#!/usr/bin/env python3
"""The exporter's own rules: the manifests it writes must be ones the dashboard loads, and a rebuild must never
replace a folder it did not write.

Run: python3 tools/mapart/test_export_mapart.py
Skips (does not fail) where Pillow, the exporter's own dependency, is missing.
"""

import contextlib
import io
import json
import os
import shutil
import sys
import tempfile
import unittest
from typing import Any

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

EM: Any
try:
    import export_mapart as EM
except ImportError:  # Pillow is what the exporter itself needs
    EM = None

requires_pillow = unittest.skipIf(EM is None, "Pillow (the exporter's dependency) is not installed")


@requires_pillow
class KeepLayersTest(unittest.TestCase):
    def test_a_map_with_terrain_and_atlas_but_no_city_art_keeps_two_layers(self):
        layers = [
            {"id": "terrain", "tiles": [{"file": "terrain_0.png"}]},
            {"id": "atlas", "tiles": [{"file": "atlas/1_1.png"}]},
            {"id": "city", "tiles": []},
        ]
        self.assertEqual([l["id"] for l in EM.keep_layers(layers)], ["terrain", "atlas"])

    def test_a_map_left_with_no_layers_is_an_empty_list(self):
        # build_map dies on this answer: a manifest with no layers is one the dashboard refuses
        self.assertEqual(EM.keep_layers([{"id": "city", "tiles": []}]), [])


@requires_pillow
class ManifestProblemsTest(unittest.TestCase):
    def test_a_manifest_the_dashboard_accepts_has_no_problems(self):
        doc = {"map": 0, "name": "x", "layers": [
            {"id": "terrain", "style": "terrain", "max_ypp": 0, "tiles": [
                {"file": "terrain_0.png", "x": 0, "y": 0, "w": 1, "h": 1}]},
            {"id": "atlas", "style": "atlas", "max_ypp": 12, "tiles": [
                {"file": "atlas/1_1.png", "x": 0, "y": 0, "w": 1, "h": 1}]},
        ]}
        self.assertEqual(EM.manifest_problems(doc, 0), [])

    def test_an_empty_optional_layer_is_a_problem(self):
        doc = {"map": 0, "name": "x", "layers": [
            {"id": "terrain", "tiles": [{"file": "terrain_0.png"}]},
            {"id": "city", "tiles": []},
        ]}
        problems = EM.manifest_problems(doc, 0)
        self.assertTrue(any("city" in p and "no tiles" in p for p in problems), problems)

    def test_a_file_name_the_dashboard_refuses_is_a_problem(self):
        for bad in ("/a.png", "../a.png", "a.jpg", "atlas\\a.png"):
            doc = {"map": 0, "name": "x", "layers": [{"id": "atlas", "tiles": [{"file": bad}]}]}
            self.assertTrue(EM.manifest_problems(doc, 0), bad)

    def test_a_manifest_naming_another_map_is_a_problem(self):
        doc = {"map": 3, "name": "x", "layers": [{"id": "atlas", "tiles": [{"file": "a.png"}]}]}
        self.assertTrue(EM.manifest_problems(doc, 0))


@requires_pillow
class OutDirGuardTest(unittest.TestCase):
    def _run(self, src, out):
        with contextlib.redirect_stderr(io.StringIO()):
            EM.check_out_dir(src, out)

    def test_a_folder_inside_the_source_is_refused(self):
        with tempfile.TemporaryDirectory() as root:
            src = os.path.join(root, "src")
            os.makedirs(src)
            with self.assertRaises(SystemExit):
                self._run(src, os.path.join(src, "out"))

    def test_a_folder_around_the_source_is_refused(self):
        with tempfile.TemporaryDirectory() as root:
            src = os.path.join(root, "src")
            os.makedirs(src)
            with self.assertRaises(SystemExit):
                self._run(src, root)

    def test_a_non_empty_folder_without_a_stamp_is_refused(self):
        with tempfile.TemporaryDirectory() as root:
            src = os.path.join(root, "src")
            out = os.path.join(root, "out")
            os.makedirs(src)
            os.makedirs(out)
            with open(os.path.join(out, "keep.txt"), "w", encoding="utf-8"):
                pass
            with self.assertRaises(SystemExit):
                self._run(src, out)
            # A file with the stamp's name but no stamp content is not ours either.
            for body in ("", "not json", '{"tool":"someone-else"}'):
                with open(os.path.join(out, EM.STAMP), "w", encoding="utf-8") as fh:
                    fh.write(body)
                with self.assertRaises(SystemExit):
                    self._run(src, out)
            EM.write_stamp(out, [])
            self._run(src, out)  # its own stamp: allowed, no exit

    def test_an_out_named_like_a_managed_path_is_refused(self):
        # Publishing an export AT art.mapart-old would make the next rebuild of art delete it (it carries an export stamp
        # and is the folder art parks its previous export in). The tool's own names are reserved for both flags.
        with tempfile.TemporaryDirectory() as root:
            src = os.path.join(root, "src")
            os.makedirs(src)
            for name in ("art.mapart-old", "art.mapart-build-x", "art.mapart-lock"):
                out = os.path.join(root, name)
                os.makedirs(out)
                with self.assertRaises(SystemExit):
                    self._run(src, out)
            src2 = os.path.join(root, "bake.mapart-old")
            os.makedirs(src2)
            with self.assertRaises(SystemExit):
                self._run(src2, os.path.join(root, "out"))

    def test_a_foreign_parked_folder_is_refused(self):
        # A <out>.mapart-old this tool did not write is refused before the build touches anything.
        with tempfile.TemporaryDirectory() as root:
            src = os.path.join(root, "src")
            out = os.path.join(root, "art")
            os.makedirs(src)
            os.makedirs(out)
            os.makedirs(out + EM.OLD_SUFFIX)
            keep = os.path.join(out + EM.OLD_SUFFIX, "keep.txt")
            with open(keep, "w", encoding="utf-8"):
                pass
            with self.assertRaises(SystemExit):
                self._run(src, out)
            self.assertTrue(os.path.exists(keep))

    def test_a_source_nested_under_a_managed_path_is_refused(self):
        # A staging or parked folder this tool may clean up must never hold --map-dir.
        with tempfile.TemporaryDirectory() as root:
            out = os.path.join(root, "art")
            os.makedirs(out)
            for managed in (out + EM.BUILD_SUFFIX + "-stale", out + EM.OLD_SUFFIX):
                os.makedirs(managed)
                src = os.path.join(managed, "src")
                os.makedirs(src)
                with self.assertRaises(SystemExit):
                    self._run(src, out)
                shutil.rmtree(managed)

    def test_clean_stale_builds_removes_only_this_destinations_staging(self):
        # Only a folder whose staging marker names THIS --out is an abandoned build and may be removed. A finished export
        # published under a similar name, a folder with a similar prefix, and a staging folder for another --out survive.
        with tempfile.TemporaryDirectory() as root:
            out = os.path.join(root, "art")
            os.makedirs(out)
            ours = out + EM.BUILD_SUFFIX + "-ours"
            published = out + EM.BUILD_SUFFIX + "-backup"
            lookalike = out + EM.BUILD_SUFFIX + "ings"
            elsewhere = os.path.join(root, "other")
            other_stage = elsewhere + EM.BUILD_SUFFIX + "-stage"
            for path in (ours, published, lookalike, other_stage):
                os.makedirs(path)
            EM.write_stamp(ours, [0])
            EM.write_staging(ours, out)
            EM.write_stamp(published, [0])  # a finished export someone published beside --out
            EM.write_staging(other_stage, elsewhere)
            removed = EM.clean_stale_builds(out)
            self.assertEqual(removed, [ours])
            self.assertFalse(os.path.exists(ours))
            self.assertTrue(EM.stamp_ok(published), "a published sibling export sharing the prefix was deleted")
            self.assertTrue(os.path.isdir(lookalike), "a folder with a similar prefix was deleted")
            self.assertTrue(os.path.isdir(other_stage), "another destination's staging folder was deleted")

    def test_a_fresh_export_is_not_refused(self):
        with tempfile.TemporaryDirectory() as root:
            out = os.path.join(root, "out")
            os.makedirs(out)
            EM.write_stamp(out, [0, 1])
            self.assertTrue(EM.stamp_ok(out))
            self.assertFalse(EM.stamp_ok(os.path.join(root, "missing")))

    def test_an_empty_folder_is_accepted(self):
        with tempfile.TemporaryDirectory() as root:
            src = os.path.join(root, "src")
            out = os.path.join(root, "out")
            os.makedirs(src)
            os.makedirs(out)
            self._run(src, out)


@requires_pillow
class BuildTest(unittest.TestCase):
    """A real build into a temp folder: the flow that used to delete --out before proving anything."""

    def _source(self, root):
        src = os.path.join(root, "bake")
        for d in ("minimap", "atlas", "city", "zone"):
            os.makedirs(os.path.join(src, d))
        EM.Image.new("RGBA", (20, 20), (10, 20, 30, 255)).save(os.path.join(src, "world_0.png"))
        EM.Image.new("RGBA", (8, 8), (40, 50, 60, 255)).save(os.path.join(src, "minimap", "0_0.png"))
        EM.Image.new("RGBA", (8, 8), (70, 80, 90, 255)).save(os.path.join(src, "atlas", "0_0.png"))
        EM.Image.new("RGBA", (20, 20), (90, 80, 70, 255)).save(os.path.join(src, "atlas_fill_0.png"))
        EM.Image.new("RGBA", (20, 20), (0, 0, 0, 255)).save(os.path.join(src, "zone", "947_full.png"))
        box = {"xN": 1000, "xS": 0, "y0": 0, "y1": 1000}
        maps = {"maps": [{
            "id": 0, "name": "Testland", "art": [20, 20], "bounds": box,
            "tiles": [{"file": "0_0.png", "xN": 1000, "xS": 0, "y0": 0, "y1": 1000}],
            "world": {"frame": [-1000.0, -1000.0, 1000.0, 1000.0, 0.1, 0.1, 0.9, 0.9], "crop": [0, 0, 20, 20]},
        }]}
        docs = {
            "maps.json": maps,
            "atlas.json": {"tiles": [{"map": 0, "i": 0, "j": 0, "w": box}]},
            "city.json": {"list": []},  # no capital art for this map
            "zones.json": {"zones": []},
            "zone_shapes.json": {"maps": {}},
        }
        for name, doc in docs.items():
            with open(os.path.join(src, name), "w", encoding="utf-8") as fh:
                json.dump(doc, fh)
        return src

    def _docs(self, src):
        out = []
        for name in ("maps.json", "atlas.json", "city.json"):
            with open(os.path.join(src, name), encoding="utf-8") as fh:
                out.append(json.load(fh))
        return out

    def test_a_map_without_city_art_builds_a_manifest_the_dashboard_accepts(self):
        with tempfile.TemporaryDirectory() as root:
            src = self._source(root)
            out = os.path.join(root, "art")
            os.makedirs(out)
            maps_doc, atlas_doc, city_doc = self._docs(src)
            with contextlib.redirect_stdout(io.StringIO()):
                summary = EM.build_map(out, src, EM.map_entry(maps_doc, 0), maps_doc,
                                       atlas_doc, city_doc, {"files": 0, "bytes": 0})

            self.assertNotIn("city", [lid for lid, _ in summary])
            with open(os.path.join(out, "0.json"), encoding="utf-8") as fh:
                man = json.load(fh)
            self.assertEqual([l["id"] for l in man["layers"]],
                             ["terrain", "terrain_detail", "atlas_fill", "atlas"])
            self.assertEqual(EM.manifest_problems(man, 0), [])

    def test_a_foreign_folder_is_refused_and_left_alone(self):
        with tempfile.TemporaryDirectory() as root:
            src = self._source(root)
            foreign = os.path.join(root, "foreign")
            os.makedirs(foreign)
            keep = os.path.join(foreign, "keep.txt")
            with open(keep, "w", encoding="utf-8") as fh:
                fh.write("not the tool's\n")
            with contextlib.redirect_stderr(io.StringIO()), contextlib.redirect_stdout(io.StringIO()):
                with self.assertRaises(SystemExit):
                    EM.main(["--map-dir", src, "--out", foreign])
            self.assertTrue(os.path.exists(keep), "the refused folder was modified")


@requires_pillow
class SwapInTest(unittest.TestCase):
    def test_the_new_folder_replaces_the_old_one_only_when_swapped(self):
        with tempfile.TemporaryDirectory() as root:
            out = os.path.join(root, "art")
            staging = os.path.join(root, "stage")
            os.makedirs(out)
            os.makedirs(staging)
            EM.write_stamp(out, [0])  # the previous export, one this tool wrote
            for name in ("old.txt",):
                with open(os.path.join(out, name), "w", encoding="utf-8"):
                    pass
            with open(os.path.join(staging, "new.txt"), "w", encoding="utf-8"):
                pass
            EM.swap_in(staging, out)
            self.assertTrue(os.path.exists(os.path.join(out, "new.txt")))
            self.assertFalse(os.path.exists(os.path.join(out, "old.txt")))
            self.assertFalse(os.path.exists(staging))

    def test_a_folder_that_changed_during_the_build_is_kept(self):
        # --out was empty (or ours) at check time; something else populated it while the export was building.
        with tempfile.TemporaryDirectory() as root:
            out = os.path.join(root, "art")
            staging = os.path.join(root, "stage")
            os.makedirs(out)
            os.makedirs(staging)
            with open(os.path.join(out, "keep.txt"), "w", encoding="utf-8") as fh:
                fh.write("not the tool's\n")
            with open(os.path.join(staging, "new.txt"), "w", encoding="utf-8"):
                pass
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                EM.swap_in(staging, out)
            self.assertTrue(os.path.exists(os.path.join(out, "keep.txt")), "the changed folder was modified")
            self.assertFalse(os.path.exists(os.path.join(out, "new.txt")), "the new folder was published over it")

    def test_a_parked_export_is_put_back_before_the_swap(self):
        # A killed run renamed --out aside and died before the new folder landed: the next run must restore it, then swap.
        with tempfile.TemporaryDirectory() as root:
            out = os.path.join(root, "art")
            staging = os.path.join(root, "stage")
            os.makedirs(staging)
            os.makedirs(out + EM.OLD_SUFFIX)
            EM.write_stamp(out + EM.OLD_SUFFIX, [0])
            with open(os.path.join(out + EM.OLD_SUFFIX, "previous.txt"), "w", encoding="utf-8"):
                pass
            with open(os.path.join(staging, "new.txt"), "w", encoding="utf-8"):
                pass
            EM.swap_in(staging, out)
            self.assertTrue(os.path.exists(os.path.join(out, "new.txt")))
            self.assertFalse(os.path.exists(os.path.join(out, "previous.txt")))
            self.assertFalse(os.path.exists(out + EM.OLD_SUFFIX))

    def test_a_foreign_parked_folder_is_refused_and_kept(self):
        # A <out>.mapart-old this tool did not write must never be deleted (or replaced) by a swap.
        with tempfile.TemporaryDirectory() as root:
            out = os.path.join(root, "art")
            staging = os.path.join(root, "stage")
            os.makedirs(out)
            os.makedirs(staging)
            os.makedirs(out + EM.OLD_SUFFIX)
            keep = os.path.join(out + EM.OLD_SUFFIX, "keep.txt")
            with open(keep, "w", encoding="utf-8") as fh:
                fh.write("not the tool's\n")
            with open(os.path.join(staging, "new.txt"), "w", encoding="utf-8"):
                pass
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                EM.swap_in(staging, out)
            self.assertTrue(os.path.exists(keep), "an unrelated .mapart-old was deleted")

    def test_an_empty_out_beside_a_parked_export_keeps_the_parked_one(self):
        # --out exists but is empty (a user recreated it); the parked folder is the real previous export and must survive
        # until the verified new one replaces it.
        with tempfile.TemporaryDirectory() as root:
            out = os.path.join(root, "art")
            staging = os.path.join(root, "stage")
            os.makedirs(out)
            os.makedirs(staging)
            os.makedirs(out + EM.OLD_SUFFIX)
            EM.write_stamp(out + EM.OLD_SUFFIX, [0])
            with open(os.path.join(out + EM.OLD_SUFFIX, "previous.txt"), "w", encoding="utf-8"):
                pass
            with open(os.path.join(staging, "new.txt"), "w", encoding="utf-8"):
                pass
            EM.swap_in(staging, out)
            self.assertTrue(os.path.exists(os.path.join(out, "new.txt")))
            self.assertFalse(os.path.exists(out + EM.OLD_SUFFIX))

    def test_two_exports_cannot_share_one_destination(self):
        with tempfile.TemporaryDirectory() as root:
            out = os.path.join(root, "art")
            lock = EM.acquire_lock(out)
            try:
                with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                    EM.acquire_lock(out)
            finally:
                EM.release_lock(lock)
            EM.release_lock(EM.acquire_lock(out))  # released: the next run can take it


if __name__ == "__main__":
    unittest.main()
