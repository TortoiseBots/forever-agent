package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/minimap"
	"github.com/pjerra/forever-agent/internal/scene3d"
)

const scene3dUsage = "usage: forever-agent scene3d-export --install DIR --db2 DIR [--map ID (--tiles r:c,... | --around x,y [--radius N])] [--with terrain,wmo,m2] [--icons <spellId,...|all-cast>] [--product P] [--out DIR]\n" +
	"  writes the 3D view's scene files for one map into <out>/<map>/ (default ~/forever-agent/scene3d):\n" +
	"  terrain/<row>_<col>.glb per ADT tile (heights, holes, normals, the tile's minimap texture), placements/*.json,\n" +
	"  and index.json; --with wmo,m2 also writes wmo/<fdid>.glb and m2/<fdid>.glb. An existing file is kept.\n" +
	"  --icons writes <out>/icons/<spellId>.png (64 px) for the named spells, or for every SpellMisc row with\n" +
	"  'all-cast'; it can be given without --map.\n" +
	"  --install is the CASC install holding .build.info; --db2 is the server's dbc/<locale> folder with Map.db2, which\n" +
	"  names each map's WDT. A map with a WDT-level WMO (a dungeon) needs no tile selection and exports that alone."

// scene3dCmd exports the 3D view's scene files from the client the owner owns.
func scene3dCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scene3d-export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	install := fs.String("install", "", "the CASC install folder, holding .build.info (read only)")
	product := fs.String("product", "", "the .build.info product row to read; the only active row by default")
	db2Dir := fs.String("db2", "", "the server's dbc/<locale> folder holding Map.db2, which names the map's WDT")
	mapID := fs.Uint("map", 0, "the map id to export")
	tiles := fs.String("tiles", "", "tiles to export, comma separated as row:col (the server's MMMM_<row>_<col>.mmtile numbers)")
	around := fs.String("around", "", "export the tiles around a world position x,y instead of --tiles")
	radius := fs.Int("radius", 1, "with --around: how many tiles on each side of the position's tile")
	with := fs.String("with", "terrain,wmo,m2", "parts to write: terrain, wmo, m2")
	out := fs.String("out", "~/forever-agent/scene3d", "base folder; the files go to <out>/<map>/")
	icons := fs.String("icons", "", "spell icons to write into <out>/icons/<spellId>.png: a comma list of spell ids, or all-cast for every SpellMisc row")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	mapGiven := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "map" {
			mapGiven = true
		}
	})
	// Map 0 is a real map, so only a missing --map is unset.
	if fs.NArg() != 0 || *install == "" || *db2Dir == "" || (!mapGiven && *icons == "") || *mapID > math.MaxUint32 {
		fmt.Fprintln(stderr, scene3dUsage)
		return exitUsage
	}
	iconIDs, allIcons, err := parseIcons(*icons)
	if err != nil {
		fmt.Fprintf(stderr, "scene3d-export: --icons: %v\n", err)
		return exitUsage
	}
	if *tiles != "" && *around != "" {
		fmt.Fprintln(stderr, "scene3d-export: --tiles and --around are alternatives; give one")
		return exitUsage
	}
	var parts []string
	for _, p := range strings.Split(*with, ",") {
		p = strings.TrimSpace(p)
		switch p {
		case scene3d.WithTerrain, scene3d.WithWMO, scene3d.WithM2:
			parts = append(parts, p)
		default:
			fmt.Fprintf(stderr, "scene3d-export: --with %q: a part is terrain, wmo or m2\n", p)
			return exitUsage
		}
	}
	if mapGiven {
		sel := scene3d.Options{Install: expandHome(*install), Product: *product, DB2Dir: expandHome(*db2Dir),
			Map: uint32(*mapID), With: parts, OutDir: expandHome(*out)}
		switch {
		case *around != "":
			x, y, err := parseXY(*around)
			if err != nil {
				fmt.Fprintf(stderr, "scene3d-export: --around: %v\n", err)
				return exitUsage
			}
			sel.Around = &scene3d.Around{X: x, Y: y, Radius: *radius}
		case *tiles != "":
			ts, err := parseTiles(*tiles)
			if err != nil {
				fmt.Fprintf(stderr, "scene3d-export: --tiles: %v\n", err)
				return exitUsage
			}
			sel.Tiles = ts
		}
		sum, err := scene3d.Run(sel)
		if err != nil {
			fmt.Fprintln(stderr, "scene3d-export:", err)
			return 1
		}
		fmt.Fprintf(stdout, "map %d %s [%s]: build %s, %d tile(s), global %t\n",
			sum.Map, sum.Name, sum.Directory, sum.Build, len(sum.Tiles), sum.Global)
		fmt.Fprintf(stdout, "terrain: %d written, %d kept, %d without ADT; placements: %d file(s), %d wmo, %d m2\n",
			sum.TerrainNew, sum.TerrainKept, sum.TerrainGone, sum.Placements, sum.WMOPieces, sum.M2Pieces)
		fmt.Fprintf(stdout, "models: %d wmo, %d m2 exported; index: %d wmo, %d m2; %d placement(s) without a FileDataID\n",
			sum.WMOExported, sum.M2Exported, sum.ListedWMO, sum.ListedM2, sum.Legacy)
		for _, e := range sum.Errors {
			fmt.Fprintln(stderr, "scene3d-export:", e)
		}
		fmt.Fprintf(stdout, "%d bytes in %s\n", sum.Bytes, filepath.Join(expandHome(*out), strconv.FormatUint(uint64(sum.Map), 10)))
		if len(sum.Errors) > 0 {
			return 1
		}
	}
	if *icons != "" {
		isum, err := scene3d.RunIcons(scene3d.IconsOptions{Install: expandHome(*install), Product: *product,
			DB2Dir: expandHome(*db2Dir), OutDir: expandHome(*out), SpellIDs: iconIDs, All: allIcons})
		if err != nil {
			fmt.Fprintln(stderr, "scene3d-export:", err)
			return 1
		}
		fmt.Fprintf(stdout, "icons: %d written, %d kept, %d missing, %d failed in %s\n",
			isum.Written, isum.Kept, isum.Missing, isum.Failed, isum.Directory)
		for _, e := range isum.Errors {
			fmt.Fprintln(stderr, "scene3d-export:", e)
		}
		if isum.Failed > 0 {
			return 1
		}
	}
	return exitOK
}

// parseIcons reads --icons: "all-cast" means every SpellMisc row, else a comma list of positive spell ids.
func parseIcons(s string) (ids []uint32, all bool, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false, nil
	}
	if s == "all-cast" {
		return nil, true, nil
	}
	seen := map[uint32]bool{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseUint(part, 10, 32)
		if err != nil || id == 0 {
			return nil, false, fmt.Errorf("%q is not a spell id", part)
		}
		if !seen[uint32(id)] {
			seen[uint32(id)] = true
			ids = append(ids, uint32(id))
		}
	}
	if len(ids) == 0 {
		return nil, false, errors.New("no spell id given")
	}
	return ids, false, nil
}

// parseTiles reads "r:c,r:c".
func parseTiles(s string) ([]minimap.Tile, error) {
	var out []minimap.Tile
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		rs, cs, ok := strings.Cut(part, ":")
		if !ok {
			return nil, fmt.Errorf("%q is not row:col", part)
		}
		r, err := strconv.Atoi(strings.TrimSpace(rs))
		if err != nil {
			return nil, fmt.Errorf("%q: %v", part, err)
		}
		c, err := strconv.Atoi(strings.TrimSpace(cs))
		if err != nil {
			return nil, fmt.Errorf("%q: %v", part, err)
		}
		out = append(out, minimap.Tile{Row: r, Col: c})
	}
	return out, nil
}

// parseXY reads "x,y".
func parseXY(s string) (x, y float64, err error) {
	xs, ys, ok := strings.Cut(s, ",")
	if !ok {
		return 0, 0, fmt.Errorf("%q is not x,y", s)
	}
	if x, err = strconv.ParseFloat(strings.TrimSpace(xs), 64); err != nil {
		return 0, 0, fmt.Errorf("%q: %v", s, err)
	}
	if y, err = strconv.ParseFloat(strings.TrimSpace(ys), 64); err != nil {
		return 0, 0, fmt.Errorf("%q: %v", s, err)
	}
	return x, y, nil
}
