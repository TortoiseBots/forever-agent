package main

import (
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/casc"
	"github.com/pjerra/forever-agent/internal/db2"
	"github.com/pjerra/forever-agent/internal/minimap"
	"github.com/pjerra/forever-agent/internal/scene3d"
	"github.com/pjerra/forever-agent/internal/worlddb"
)

const scene3dUsage = "usage: forever-agent scene3d-export --install DIR --db2 DIR (--map ID (--tiles r:c,... | --around x,y [--radius N]) | --instances all|dungeons|raids|ID,...) [--with terrain,wmo,m2]\n" +
	"  [--minis ID,...|all-on-map] [--race-minis] [--mini-max-tris N] [--all-tiles] [--world-dsn DSN] [--cdn-cache DIR] [--no-cdn] [--product P] [--out DIR]\n" +
	"  writes the 3D view's scene files into <out>/<map>/ (default ~/forever-agent/scene3d):\n" +
	"  terrain/<row>_<col>.glb per ADT tile (heights, holes, normals, the tile's minimap texture), placements/*.json,\n" +
	"  wmo/<fdid>.glb, m2/<fdid>.glb, minis/<displayId>.glb and index.json. An existing file is kept.\n" +
	"  --install is the CASC install holding .build.info; --db2 is the server's dbc/<locale> folder with Map.db2, which\n" +
	"  names each map's WDT. --instances runs every party (dungeon) or raid map of Map.db2 and exports all its ADT\n" +
	"  tiles plus the WDT-level WMO; --minis all-on-map resolves the creatures that spawn there through --world-dsn."

// scene3dCmd exports the 3D view's scene files from the client the owner owns.
func scene3dCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scene3d-export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	install := fs.String("install", "", "the CASC install folder, holding .build.info (read only)")
	product := fs.String("product", "", "the .build.info product row to read; the only active row by default")
	db2Dir := fs.String("db2", "", "the server's dbc/<locale> folder holding Map.db2, which names the map's WDT")
	mapID := fs.Uint("map", 0, "the map id to export")
	instances := fs.String("instances", "", "export every instance map: all, dungeons, raids, or comma separated map ids")
	tiles := fs.String("tiles", "", "tiles to export, comma separated as row:col (the server's MMMM_<row>_<col>.mmtile numbers)")
	around := fs.String("around", "", "export the tiles around a world position x,y instead of --tiles")
	radius := fs.Int("radius", 1, "with --around: how many tiles on each side of the position's tile")
	allTiles := fs.Bool("all-tiles", false, "export every tile the WDT names (an instance's outdoor part)")
	with := fs.String("with", "terrain,wmo,m2", "parts to write: terrain, wmo, m2")
	minis := fs.String("minis", "", "miniatures to write: CreatureDisplayInfo ids, or all-on-map")
	raceMinis := fs.Bool("race-minis", false, "also write the playable races' base models (race-<race>-<gender>.glb)")
	miniMax := fs.Int("mini-max-tris", scene3d.DefaultMiniMaxTriangles, "refuse a miniature above this many triangles")
	worldDSN := fs.String("world-dsn", os.Getenv("FOREVER_WORLD_DSN"), "MySQL DSN of the ForeverCore world database (read only); --minis all-on-map needs it")
	cache := fs.String("cdn-cache", casc.DefaultCDNCacheDir, "folder for the client files fetched from the build's CDN")
	noCDN := fs.Bool("no-cdn", false, "read only the install's local files, never the build's CDN")
	icons := fs.String("icons", "", "spell icons into <out>/icons/<spellId>.png: a comma list of spell ids, or all-cast")
	out := fs.String("out", "~/forever-agent/scene3d", "base folder; the files go to <out>/<map>/")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	mapGiven, instancesGiven := false, false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "map":
			mapGiven = true
		case "instances":
			instancesGiven = true
		}
	})
	iconIDs, allIcons, iconErr := parseIcons(*icons)
	// Map 0 is a real map, so only a missing --map is unset; --icons alone is a valid run.
	if fs.NArg() != 0 || *install == "" || *db2Dir == "" || (mapGiven && instancesGiven) ||
		(!mapGiven && !instancesGiven && *icons == "") || *mapID > math.MaxUint32 {
		fmt.Fprintln(stderr, scene3dUsage)
		return exitUsage
	}
	if iconErr != nil {
		fmt.Fprintf(stderr, "scene3d-export: --icons: %v\n", iconErr)
		return exitUsage
	}
	if *tiles != "" && *around != "" {
		fmt.Fprintln(stderr, "scene3d-export: --tiles and --around are alternatives; give one")
		return exitUsage
	}
	if *miniMax < 1 {
		fmt.Fprintln(stderr, "scene3d-export: --mini-max-tris must be at least 1")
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
	cdn := casc.DefaultCDNOptions()
	cdn.CacheDir = expandHome(*cache)
	cdn.Disabled = *noCDN
	base := scene3d.Options{
		Install: expandHome(*install), Product: *product, DB2Dir: expandHome(*db2Dir),
		With: parts, OutDir: expandHome(*out), CDN: cdn, RaceMinis: *raceMinis, MiniMaxTris: *miniMax,
	}
	fail := 0
	if instancesGiven || mapGiven {
		if instancesGiven {
			rows, err := selectInstances(expandHome(*db2Dir), *instances)
			if err != nil {
				fmt.Fprintln(stderr, "scene3d-export: --instances:", err)
				return exitUsage
			}
			for _, row := range rows {
				sel := base
				sel.Map, sel.AllTiles = row.ID, true
				sel.Minis, err = resolveMinis(*minis, row.ID, *worldDSN)
				if err != nil {
					fmt.Fprintf(stderr, "scene3d-export: map %d %s: minis skipped: %v\n", row.ID, row.MapName, err)
					sel.Minis = nil
				}
				sum, err := scene3d.Run(sel)
				if code := reportRun(sum, err, stdout, stderr, true); code != 0 {
					fail = 1
				}
			}
		} else {
			sel := base
			sel.Map = uint32(*mapID)
			sel.AllTiles = *allTiles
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
			var err error
			sel.Minis, err = parseMinis(*minis)
			if err != nil {
				fmt.Fprintf(stderr, "scene3d-export: --minis: %v\n", err)
				return exitUsage
			}
			if *minis == "all-on-map" {
				var err error
				sel.Minis, err = resolveMinis(*minis, sel.Map, *worldDSN)
				if err != nil {
					fmt.Fprintf(stderr, "scene3d-export: minis skipped: %v\n", err)
					sel.Minis = nil
				}
			}
			sum, err := scene3d.Run(sel)
			if code := reportRun(sum, err, stdout, stderr, false); code != 0 {
				fail = 1
			}
		}
	}
	if *icons != "" {
		isum, err := scene3d.RunIcons(scene3d.IconsOptions{
			Install: expandHome(*install), Product: *product, DB2Dir: expandHome(*db2Dir),
			OutDir: expandHome(*out), SpellIDs: iconIDs, All: allIcons,
		})
		if err != nil {
			fmt.Fprintln(stderr, "scene3d-export: icons:", err)
			fail = 1
		} else {
			fmt.Fprintf(stdout, "icons: %d written, %d kept, %d missing, %d failed in %s\n",
				isum.Written, isum.Kept, isum.Missing, isum.Failed, isum.Directory)
			for _, e := range isum.Errors {
				fmt.Fprintln(stderr, "scene3d-export:", e)
			}
		}
	}
	return fail
}

// reportRun prints one run's summary and returns the command's exit code for it.
func reportRun(sum scene3d.Summary, err error, stdout, stderr io.Writer, oneLine bool) int {
	if err != nil {
		fmt.Fprintln(stderr, "scene3d-export:", err)
		return 1
	}
	if oneLine {
		fmt.Fprintf(stdout, "map %d %s [%s] %s: %d tile(s), global %t, wmo %d/%d, m2 %d, minis %d (refused %d), %d bytes\n",
			sum.Map, sum.Name, sum.Directory, instanceKind(sum.InstanceType), len(sum.Tiles), sum.Global,
			sum.WMOExported, sum.ListedWMO, sum.M2Exported, sum.MinisOK, len(sum.MinisRefused), sum.Bytes)
	} else {
		fmt.Fprintf(stdout, "map %d %s [%s]: build %s, %d tile(s), global %t\n",
			sum.Map, sum.Name, sum.Directory, sum.Build, len(sum.Tiles), sum.Global)
		fmt.Fprintf(stdout, "terrain: %d written, %d kept, %d without ADT, %d placeholder; placements: %d file(s), %d wmo, %d m2\n",
			sum.TerrainNew, sum.TerrainKept, sum.TerrainGone, sum.Placeholder, sum.Placements, sum.WMOPieces, sum.M2Pieces)
		fmt.Fprintf(stdout, "models: %d wmo, %d m2 exported; minis: %d written; index: %d wmo, %d m2, %d minis; %d placement(s) without a FileDataID\n",
			sum.WMOExported, sum.M2Exported, sum.MinisOK, sum.ListedWMO, sum.ListedM2, sum.ListedMinis, sum.Legacy)
		if len(sum.MinisRefused) > 0 {
			fmt.Fprintf(stdout, "minis refused: %d\n", len(sum.MinisRefused))
		}
	}
	for _, r := range sum.MinisRefused {
		fmt.Fprintf(stderr, "scene3d-export: map %d: mini %s\n", sum.Map, r)
	}
	for _, e := range sum.Errors {
		fmt.Fprintln(stderr, "scene3d-export:", e)
	}
	if len(sum.Errors) > 0 {
		return 1
	}
	return 0
}

// instanceKind names a Map.db2 instance type in the summary line (1 party, 2 raid).
func instanceKind(t uint32) string {
	switch t {
	case 1:
		return "party"
	case 2:
		return "raid"
	case 3:
		return "pvp"
	case 4:
		return "arena"
	}
	return "map"
}

// selectInstances resolves --instances to Map rows: every party map, every raid map, every instance, or the named ids.
func selectInstances(db2Dir, what string) ([]db2.Map, error) {
	rows, err := scene3d.Maps(db2Dir)
	if err != nil {
		return nil, err
	}
	pick := map[uint32]bool{}
	switch strings.TrimSpace(what) {
	case "all":
		for _, r := range rows {
			if r.InstanceType == 1 || r.InstanceType == 2 {
				pick[r.ID] = true
			}
		}
	case "dungeons":
		for _, r := range rows {
			if r.InstanceType == 1 {
				pick[r.ID] = true
			}
		}
	case "raids":
		for _, r := range rows {
			if r.InstanceType == 2 {
				pick[r.ID] = true
			}
		}
	default:
		ids, err := parseIDs(what)
		if err != nil {
			return nil, err
		}
		known := map[uint32]bool{}
		for _, r := range rows {
			known[r.ID] = true
		}
		for _, id := range ids {
			if !known[id] {
				return nil, fmt.Errorf("map %d is not in Map.db2", id)
			}
			pick[id] = true
		}
	}
	var out []db2.Map
	for _, r := range rows {
		if pick[r.ID] {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%q names no instance map", what)
	}
	return out, nil
}

// parseMinis reads --minis: empty, all-on-map, or a comma separated id list.
func parseMinis(s string) ([]uint32, error) {
	switch strings.TrimSpace(s) {
	case "", "all-on-map":
		return nil, nil
	}
	return parseIDs(s)
}

// resolveMinis resolves --minis for one map; all-on-map needs the world database.
func resolveMinis(what string, mapID uint32, dsn string) ([]uint32, error) {
	if strings.TrimSpace(what) != "all-on-map" {
		return parseMinis(what)
	}
	if dsn == "" {
		return nil, nil
	}
	ids, err := worlddb.DisplayIDs(dsn, mapID)
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// parseIDs reads a comma separated id list.
func parseIDs(s string) ([]uint32, error) {
	var out []uint32
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("%q holds an empty id", s)
		}
		id, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("%q: %v", part, err)
		}
		out = append(out, uint32(id))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%q names no id", s)
	}
	return out, nil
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
		id, err := strconv.ParseUint(part, 10, 32)
		if err != nil || id == 0 {
			return nil, false, fmt.Errorf("%q is not a positive spell id", part)
		}
		if !seen[uint32(id)] {
			seen[uint32(id)] = true
			ids = append(ids, uint32(id))
		}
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
