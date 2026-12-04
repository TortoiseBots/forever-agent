package mapart

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/casc"
	"github.com/pjerra/forever-agent/internal/db2"
)

// Options is one mapart-bake run: the client install and the server's DB2 folder to read, the folder to write,
// the maps to bake, and whether to only check a finished folder. Logf, when not nil, receives one line per
// phase and per skipped input; nil is silent.
type Options struct {
	CASCInstall string
	Product     string
	DB2Dir      string
	OutDir      string
	Maps        []uint32
	Check       bool
	Logf        func(string, ...any)
}

// Run bakes the client-only map-art source folder: maps.json and the minimap pictures, atlas.json and its
// pictures, city.json, zone/947_full.png, zones.json, zone_shapes.json and atlas_fill_<id>.png, in the order the
// exporter's inputs need (maps -> atlas -> city -> parchment -> zones -> shapes -> atlas fill). It writes into
// OutDir/.bake-staging-<pid> and publishes the folder's entries into OutDir only after every phase has run, so
// a failed bake does not leave a half folder behind; a failure while publishing keeps the staging folder and
// says where it is. With Check it reads the finished folder instead and writes nothing.
func Run(ctx context.Context, o Options) error {
	logf := o.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if o.OutDir == "" {
		return fmt.Errorf("an output folder is required")
	}
	if len(o.Maps) == 0 {
		return fmt.Errorf("at least one map id is required")
	}
	if o.Check {
		return CheckFolder(o.OutDir, o.Maps)
	}
	if o.CASCInstall == "" {
		return fmt.Errorf("the CASC install folder is required")
	}
	if o.DB2Dir == "" {
		return fmt.Errorf("the DB2 folder is required")
	}
	ids := uniqueIDs(o.Maps)
	if err := prepareOut(o.OutDir); err != nil {
		return err
	}

	logf("reading DB2 tables from %s", o.DB2Dir)
	in, err := readTables(o.DB2Dir)
	if err != nil {
		return err
	}
	chosen, err := pickMaps(in.maps, ids)
	if err != nil {
		return err
	}
	logf("maps %v", ids)

	logf("opening CASC install %s (product %q)", o.CASCInstall, o.Product)
	store, err := casc.Open(o.CASCInstall, o.Product)
	if err != nil {
		return err
	}
	defer store.Close()

	// Terrain grids first: the WDT and ADT names only the client has, and zones/shapes are built from them.
	wdts := make(map[uint32]WDT, len(chosen))
	grids := make([]*MapGrid, 0, len(chosen))
	for _, row := range chosen {
		if err := ctx.Err(); err != nil {
			return err
		}
		wdt, grid, adtsRead, err := readGrid(ctx, store, row, logf)
		if err != nil {
			return err
		}
		wdts[row.ID] = wdt
		grids = append(grids, grid)
		logf("map %d (%s): WDT %d, %d tiles, %d ADTs read", row.ID, row.MapName, row.WdtFileDataID,
			len(wdt.tilesOf()), adtsRead)
	}

	staging, err := newStaging(o.OutDir)
	if err != nil {
		return err
	}
	published, keepStaging := false, false
	defer func() {
		cleanupStaging(staging, published, keepStaging)
	}()

	// maps: the minimap pictures go out as they decode (a sink), the base pictures and the document below.
	logf("baking terrain maps")
	maps, err := BuildMaps(chosen, wdts, in.assigns, store, func(fdid uint32, img *image.NRGBA) error {
		return writeArtPNG(filepath.Join(staging, "minimap", fmt.Sprintf("%d.png", fdid)), img)
	})
	if err != nil {
		return err
	}
	for _, n := range maps.Notes {
		logf("%s", n)
	}

	artTables := ArtTables{
		Assignments: in.assigns,
		Arts:        in.arts,
		Tiles:       in.artTiles,
		Overlays:    in.overlays,
		Names:       uiMapNames(in.uiMaps),
	}
	logf("baking atlas")
	atlas, err := BuildAtlas(mapIDs(chosen), artTables, store)
	if err != nil {
		return err
	}
	for _, n := range atlas.Notes {
		logf("%s", n)
	}
	logf("atlas: %d tiles", len(atlas.Tiles))

	logf("baking city maps")
	cities, err := BuildCities(artTables, store)
	if err != nil {
		return err
	}
	for _, n := range cities.Notes {
		logf("%s", n)
	}

	logf("baking the world parchment")
	parchment, err := BuildParchment(artTables, store)
	if err != nil {
		return err
	}

	// The maps go to disk before the shapes: BuildShapes reads world_<id>.png for its sea trim, and the city
	// shapes read city/<uiMap>.png.
	if err := maps.Write(staging); err != nil {
		return err
	}
	for _, e := range maps.Doc.Maps {
		logf("map %d (%s): %d tiles, art %dx%d", e.ID, e.Name, len(e.Tiles), e.Art[0], e.Art[1])
	}
	logf("terrain: %d notes", len(maps.Notes))
	if err := atlas.Write(staging); err != nil {
		return err
	}
	if err := cities.Write(staging); err != nil {
		return err
	}
	if err := parchment.Write(staging); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	logf("baking zone names")
	zones := BuildZones(in.assigns, in.uiMaps)
	if err := zones.WriteFile(filepath.Join(staging, "zones.json")); err != nil {
		return err
	}
	logf("zones.json: %d zones", len(zones.Zones))

	if err := ctx.Err(); err != nil {
		return err
	}
	logf("baking zone shapes")
	areaMap := NewAreaMap(in.assigns, in.areas)
	doc, err := BuildShapes(grids, areaMap, in.assigns, ShapesOptions{
		WorldPath: func(id uint32) string {
			if _, ok := maps.Bounds(id); !ok {
				return ""
			}
			return filepath.Join(staging, fmt.Sprintf("world_%d.png", id))
		},
		WorldBounds: maps.Bounds,
		CityPath: func(uiMap uint32) string {
			path := filepath.Join(staging, "city", fmt.Sprintf("%d.png", uiMap))
			if _, err := os.Stat(path); err != nil {
				return ""
			}
			return path
		},
	})
	if err != nil {
		return err
	}
	if err := doc.WriteFile(filepath.Join(staging, "zone_shapes.json")); err != nil {
		return err
	}
	logf("zone_shapes.json: %d maps, sea trim %v", len(doc.Maps), doc.SeaTrim.Enabled)

	logf("baking the atlas fills")
	for _, entry := range maps.Doc.Maps {
		if err := ctx.Err(); err != nil {
			return err
		}
		fill, stats, err := BuildAtlasFill(entry.ID, entry.Bounds, entry.Art, atlas.Tiles, atlas.Images,
			maps.Worlds[entry.ID], AtlasFillOptions{})
		if err != nil {
			return err
		}
		if err := writeArtPNG(filepath.Join(staging, fmt.Sprintf("atlas_fill_%d.png", entry.ID)), fill); err != nil {
			return err
		}
		logf("map %d: atlas fill %d tiles, coverage %.1f%%, enclosed hole %d px, filled %d px",
			entry.ID, stats.Tiles, 100*stats.Coverage, stats.HolePx, stats.FillPx)
	}

	// The finished tree is held to the exporter's inputs while it is still staging: a gap fails here, with --out
	// untouched, so the same command can simply be run again.
	if err := CheckFolder(staging, ids); err != nil {
		return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), staging+string(os.PathSeparator),
			o.OutDir+string(os.PathSeparator)))
	}
	if err := publishStaged(staging, o.OutDir); err != nil {
		// The tree is the finished bake and the error names it: leave it for the retry or a manual move.
		keepStaging = true
		return err
	}
	published = true
	logf("wrote %s", o.OutDir)
	return nil
}

// tables are the DB2 rows one bake reads once and shares.
type tables struct {
	maps     []db2.Map
	assigns  []db2.UiMapAssignment
	arts     []db2.UiMapXMapArt
	artTiles []db2.UiMapArtTile
	overlays []db2.WorldMapOverlay
	uiMaps   []db2.UiMapRow
	areas    []db2.AreaTableRow
}

// readTables opens the eight DB2 files of the bake and reads their rows. Every table is required: a missing one
// would silently drop a layer or a zone.
func readTables(dir string) (tables, error) {
	var t tables
	var err error
	if t.maps, err = readTable(dir, "Map.db2", (*db2.File).Maps); err != nil {
		return t, err
	}
	if t.assigns, err = readTable(dir, "UiMapAssignment.db2", (*db2.File).UiMapAssignments); err != nil {
		return t, err
	}
	if t.arts, err = readTable(dir, "UiMapXMapArt.db2", (*db2.File).UiMapXMapArts); err != nil {
		return t, err
	}
	if t.artTiles, err = readTable(dir, "UiMapArtTile.db2", (*db2.File).UiMapArtTiles); err != nil {
		return t, err
	}
	overlayFile, err := db2.Open(filepath.Join(dir, "WorldMapOverlay.db2"))
	if err != nil {
		return t, fmt.Errorf("WorldMapOverlay.db2: %w", err)
	}
	overlayTiles, err := db2.Open(filepath.Join(dir, "WorldMapOverlayTile.db2"))
	if err != nil {
		return t, fmt.Errorf("WorldMapOverlayTile.db2: %w", err)
	}
	if t.overlays, _, err = overlayFile.WorldMapOverlays(overlayTiles); err != nil {
		return t, fmt.Errorf("WorldMapOverlay.db2: %w", err)
	}
	if t.uiMaps, err = readTable(dir, "UiMap.db2", (*db2.File).UiMapRows); err != nil {
		return t, err
	}
	if t.areas, err = readTable(dir, "AreaTable.db2", (*db2.File).AreaTableRows); err != nil {
		return t, err
	}
	return t, nil
}

// readTable opens one DB2 file, reads its rows and closes over the path in the error. The reader's notes (an
// encrypted section it skipped) are not a bake failure and are dropped: the rows it did read are what the
// document carries.
func readTable[T any](dir, name string, fn func(*db2.File) ([]T, []string, error)) ([]T, error) {
	f, err := db2.Open(filepath.Join(dir, name))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	rows, _, err := fn(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return rows, nil
}

// pickMaps is the requested Map.db2 rows in the requested order; an id the file does not carry is an error.
func pickMaps(rows []db2.Map, ids []uint32) ([]db2.Map, error) {
	byID := make(map[uint32]db2.Map, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	out := make([]db2.Map, 0, len(ids))
	for _, id := range ids {
		r, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("Map.db2 has no map %d", id)
		}
		out = append(out, r)
	}
	return out, nil
}

// readGrid reads one map's WDT and every ADT its MAID names. An ADT the install does not hold is a hole in the
// area raster (BuildGrid's contract), noted once; a file that reads but does not parse is an error.
func readGrid(ctx context.Context, store *casc.Storage, row db2.Map, logf func(string, ...any)) (WDT, *MapGrid, int, error) {
	if row.WdtFileDataID <= 0 {
		return WDT{}, nil, 0, fmt.Errorf("map %d (%s) has no WDT (Map.db2 WdtFileDataID %d)",
			row.ID, row.MapName, row.WdtFileDataID)
	}
	fdid := uint32(row.WdtFileDataID)
	raw, err := store.ReadFileDataID(fdid)
	if err != nil {
		return WDT{}, nil, 0, fmt.Errorf("map %d WDT %d: %w", row.ID, fdid, err)
	}
	wdt, err := ParseWDT(fdid, raw)
	if err != nil {
		return WDT{}, nil, 0, fmt.Errorf("map %d: %w", row.ID, err)
	}
	grid, err := newGrid(row.ID, wdt)
	if err != nil {
		return WDT{}, nil, 0, err
	}
	tiles := wdt.tilesOf()
	keys := make([]int, 0, len(tiles))
	for key := range tiles {
		keys = append(keys, key)
	}
	sort.Ints(keys)
	read := 0
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return WDT{}, nil, 0, err
		}
		t := tiles[key]
		data, err := store.ReadFileDataID(t.ADT)
		if err != nil {
			logf("map %d tile %d: ADT %d is not installed; its cells stay empty", row.ID, key, t.ADT)
			continue
		}
		mcnks, err := ParseADT(data)
		if err != nil {
			return WDT{}, nil, 0, fmt.Errorf("map %d tile %d ADT %d: %w", row.ID, key, t.ADT, err)
		}
		// Place the tile as it is read: this slice is the only copy of its cells and it goes out of scope here,
		// so a 700-ADT map never holds its whole MCNK set.
		if err := grid.addTile(key, mcnks); err != nil {
			return WDT{}, nil, 0, err
		}
		read++
	}
	return wdt, grid, read, nil
}

// uiMapNames is UiMap id -> name, for city.json's optional name.
func uiMapNames(rows []db2.UiMapRow) map[uint32]string {
	out := make(map[uint32]string, len(rows))
	for _, r := range rows {
		if _, seen := out[r.ID]; !seen {
			out[r.ID] = r.Name
		}
	}
	return out
}

// mapIDs is the Map.db2 ids of the chosen rows, for BuildAtlas.
func mapIDs(rows []db2.Map) []int32 {
	out := make([]int32, 0, len(rows))
	for _, r := range rows {
		out = append(out, int32(r.ID))
	}
	return out
}

// uniqueIDs keeps the first occurrence of each map id.
func uniqueIDs(ids []uint32) []uint32 {
	seen := make(map[uint32]bool, len(ids))
	out := make([]uint32, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// prepareOut refuses an output path that is not a folder or is a folder with something in it: the bake writes a
// whole folder, and publishing into a folder that already holds files could only overwrite them.
func prepareOut(out string) error {
	fi, err := os.Lstat(out)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		// The bake publishes with a rename onto the name, which would replace the link: name the folder itself.
		return fmt.Errorf("%s is a symlink: the bake writes a new folder, so give the folder it points at", out)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", out)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	return fmt.Errorf("%s is not empty (%d entries): the bake writes a new folder", out, len(entries))
}

// stagingName is the prefix a bake stages under, beside its destination. The destination's own name comes first,
// so a folder left behind by a crash says which output it belongs to.
func stagingName(out string) string {
	return filepath.Base(out) + ".mapart-bake-"
}

// newStaging creates the private folder a bake writes into before it publishes. It sits beside OutDir rather than
// inside it, so the destination stays exactly as the caller left it until the finished tree is one rename away,
// and os.MkdirTemp makes the name exclusive and private: a folder another run owns is never removed or reused.
func newStaging(out string) (string, error) {
	parent := filepath.Dir(out)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	return os.MkdirTemp(parent, stagingName(out))
}

// outputMode makes the finished tree readable the way a plain folder is. The staging folder is 0700 for the bake,
// and the rename would keep that mode on the published folder, which the exporter and the dashboard may read as
// another user.
func outputMode(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if d.IsDir() {
			mode = 0o755
		}
		return os.Chmod(path, mode)
	})
}

// cleanupStaging removes the staging folder unless the bake published it, or failed while publishing: there the
// tree is the finished bake the error names, and deleting it would make that message a lie.
func cleanupStaging(staging string, published, keep bool) {
	if !published && !keep {
		os.RemoveAll(staging)
	}
}

// publishStaged moves a finished, already validated tree into place with one rename. The destination is checked
// again here, after the minutes a bake takes: if it filled up in the meantime nothing is touched and the error
// names the staging folder. Only a real, empty folder is removed to make room for the rename; a symlink or a file
// is refused by prepareOut. A failed rename leaves both folders as they were, so the command can be retried.
func publishStaged(staging, out string) error {
	if err := prepareOut(out); err != nil {
		return fmt.Errorf("%w (the finished bake is in %s)", err, staging)
	}
	if fi, err := os.Lstat(out); err == nil {
		// prepareOut has refused a symlink, a file and a folder holding anything; what may remain is a real, empty
		// folder, and the rename needs its name.
		if !fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is not an empty folder (the finished bake is in %s)", out, staging)
		}
		if err := os.Remove(out); err != nil {
			return fmt.Errorf("%w (the finished bake is in %s)", err, staging)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("%w (the finished bake is in %s)", err, staging)
	}
	if err := outputMode(staging); err != nil {
		return fmt.Errorf("%w (the finished bake is in %s)", err, staging)
	}
	if err := os.Rename(staging, out); err != nil {
		return fmt.Errorf("%w (the finished bake is in %s)", err, staging)
	}
	return nil
}

// CheckFolder re-reads a finished folder and holds it to the exporter's inputs: every map has a maps.json entry
// whose base picture is its art size and whose every tile file exists, every atlas.json and city.json picture
// exists, the world parchment is there, and zone_shapes.json carries the continents the bake drew (map 0 and
// map 1, when either was asked for). The error is one line per problem, so a bake's report names every gap
// rather than the first.
func CheckFolder(dir string, ids []uint32) error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	var doc MapsDoc
	if err := readJSONFile(filepath.Join(dir, "maps.json"), &doc); err != nil {
		add("maps.json: %v", err)
	}
	byID := make(map[uint32]MapEntry, len(doc.Maps))
	for _, e := range doc.Maps {
		byID[e.ID] = e
	}
	for _, e := range doc.Maps {
		path := filepath.Join(dir, fmt.Sprintf("world_%d.png", e.ID))
		w, h, err := pngSize(path)
		switch {
		case err != nil:
			add("map %d: %v", e.ID, err)
		case w != e.Art[0] || h != e.Art[1]:
			add("map %d: %s is %dx%d, maps.json art is %dx%d", e.ID, path, w, h, e.Art[0], e.Art[1])
		}
		for _, t := range e.Tiles {
			if _, err := os.Stat(filepath.Join(dir, "minimap", t.File)); err != nil {
				add("map %d: tile file minimap/%s: %v", e.ID, t.File, err)
			}
		}
	}
	for _, id := range ids {
		if _, ok := byID[id]; !ok {
			add("map %d is not in maps.json", id)
		}
	}

	var atlas atlasDoc
	if err := readJSONFile(filepath.Join(dir, "atlas.json"), &atlas); err != nil {
		add("atlas.json: %v", err)
	}
	for _, t := range atlas.Tiles {
		name := filepath.Join(dir, "atlas", fmt.Sprintf("%d_%d.png", t.I, t.J))
		if _, err := os.Stat(name); err != nil {
			add("atlas tile %d_%d: %v", t.I, t.J, err)
		}
	}

	var city cityDoc
	if err := readJSONFile(filepath.Join(dir, "city.json"), &city); err != nil {
		add("city.json: %v", err)
	}
	for _, c := range city.List {
		name := filepath.Join(dir, "city", fmt.Sprintf("%d.png", c.ID))
		if _, err := os.Stat(name); err != nil {
			add("city %d: %v", c.ID, err)
		}
	}

	if _, err := os.Stat(filepath.Join(dir, "zone", "947_full.png")); err != nil {
		add("zone/947_full.png: %v", err)
	}

	var shapes struct {
		Maps map[string]json.RawMessage `json:"maps"`
	}
	if err := readJSONFile(filepath.Join(dir, "zone_shapes.json"), &shapes); err != nil {
		add("zone_shapes.json: %v", err)
	} else {
		for _, id := range ids {
			key := strconv.FormatUint(uint64(id), 10)
			if id != 0 && id != 1 {
				continue
			}
			if _, ok := shapes.Maps[key]; !ok {
				add("zone_shapes.json has no map %s", key)
			}
		}
	}

	if len(problems) > 0 {
		return fmt.Errorf("check found %d problems:\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
	return nil
}

// readJSONFile decodes one JSON file into v.
func readJSONFile(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// pngSize is a PNG's width and height from its header, without decoding the picture.
func pngSize(path string) (int, int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, err
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", path, err)
	}
	return cfg.Width, cfg.Height, nil
}
