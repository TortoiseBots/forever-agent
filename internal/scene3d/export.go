package scene3d

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/pjerra/forever-agent/internal/casc"
	"github.com/pjerra/forever-agent/internal/db2"
	"github.com/pjerra/forever-agent/internal/minimap"
)

// MaxTiles bounds one export. The 3D view asks for at most 49 tiles around its focus; 256 leaves room for a whole
// small zone and keeps an accidental --radius or --tiles list from writing a continent (each tile is a few
// megabytes).
const MaxTiles = 256

// The parts --with selects.
const (
	WithTerrain = "terrain"
	WithWMO     = "wmo"
	WithM2      = "m2"
)

// IndexVersion is the version field of index.json.
const IndexVersion = 1

// Index is <out>/<map>/index.json: what the folder holds. The terrain exporter writes it; the WMO and M2 exporters
// merge their FileDataIDs into wmo and m2 through AddIndexModels.
type Index struct {
	Version int      `json:"version"`
	Map     uint32   `json:"map"`
	Build   string   `json:"build"`
	Tiles   [][2]int `json:"tiles"`
	Global  bool     `json:"global"`
	WMO     []uint32 `json:"wmo"`
	M2      []uint32 `json:"m2"`
	Minis   []uint32 `json:"minis"`
}

// Around selects the tiles within Radius of the tile that holds x,y. A radius of 0 is that one tile.
type Around struct {
	X, Y   float64
	Radius int
}

// Options is one export run.
type Options struct {
	Install string
	Product string
	// DB2Dir is the folder holding Map.db2 (the server's dbc/<locale>): it names a map's WDT, and the client install
	// alone does not (its files are addressed by FileDataID, with no listfile to map a name to one).
	DB2Dir string
	Map    uint32
	// Tiles is the explicit selection; Around selects instead when Tiles is empty. With neither, a map that has a
	// WDT-level WMO exports that alone, and any other map is an error.
	Tiles  []minimap.Tile
	Around *Around
	// AllTiles exports every tile the WDT names, which is what an instance with an outdoor part needs.
	AllTiles bool
	// Minis are the CreatureDisplayInfo ids to write under minis/; nil writes none.
	Minis []uint32
	// RaceMinis also writes the playable races' base models (race-<raceID>-<gender>.glb).
	RaceMinis bool
	// MiniMaxTris caps a miniature's triangles; 0 means DefaultMiniMaxTriangles.
	MiniMaxTris int
	// CDN lets a streamed install fetch the files it lacks (the studio's textures) from the build's own CDN.
	CDN casc.CDNOptions
	// With names the parts to write: WithTerrain, WithWMO, WithM2.
	With []string
	// OutDir is the base folder; the files go to <OutDir>/<map>/.
	OutDir string
	// Log receives one line per tile and per skipped model; nil discards.
	Log func(format string, args ...any)
}

// Summary is what one run did.
type Summary struct {
	Map          uint32
	Name         string
	Directory    string
	InstanceType uint32
	Build        string
	Tiles        []minimap.Tile
	Global       bool
	TerrainNew   int
	TerrainKept  int
	TerrainGone  int
	Placeholder  int
	Placements   int
	WMOPieces    int
	M2Pieces     int
	WMOExported  int
	M2Exported   int
	ListedWMO    int
	ListedM2     int
	ListedMinis  int
	Legacy       int
	MinisOK      int
	MinisRefused []string
	Bytes        int64
	Errors       []string
}

// fileSource is the read side of the client the parsers use: the open CASC storage in a run, synthetic bytes in
// tests.
type fileSource interface {
	ReadFileDataID(id uint32) ([]byte, error)
}

// Run exports a map's scene files from the client into OutDir/<map>/. It is idempotent: a terrain tile whose GLB is
// there is kept, and a placements file is rewritten only when its contents change (so a later WMO pass can add its
// doodads). A tile that fails is reported in Summary.Errors and the run goes on; only a failure to open the client,
// read Map.db2 or the WDT stops it.
func Run(o Options) (Summary, error) {
	with := make(map[string]bool, 3)
	for _, w := range o.With {
		switch w {
		case WithTerrain, WithWMO, WithM2:
			with[w] = true
		default:
			return Summary{}, fmt.Errorf("--with: %q is not a part (terrain, wmo, m2)", w)
		}
	}
	if len(with) == 0 {
		return Summary{}, errors.New("--with names no part (terrain, wmo, m2)")
	}
	if o.OutDir == "" {
		return Summary{}, errors.New("the output folder is empty")
	}
	if o.DB2Dir == "" {
		return Summary{}, errors.New("--db2 is empty: Map.db2 names the map's WDT")
	}
	st, err := casc.OpenWithOptions(o.Install, o.Product, o.CDN)
	if err != nil {
		return Summary{}, err
	}
	defer st.Close()

	row, err := mapRow(o.DB2Dir, o.Map)
	if err != nil {
		return Summary{}, err
	}
	if row.WdtFileDataID <= 0 {
		return Summary{}, fmt.Errorf("map %d %s has no WDT (WdtFileDataID %d): there is no tile table to read", o.Map, row.MapName, row.WdtFileDataID)
	}
	wdtBytes, err := st.ReadFileDataID(uint32(row.WdtFileDataID))
	if err != nil {
		return Summary{}, fmt.Errorf("map %d: WDT FileDataID %d: %w", o.Map, row.WdtFileDataID, err)
	}
	return run(o, with, st, st, row, wdtBytes, st.Build().Version())
}

// run is Run with its inputs already open: the hooks get st, the parsers read through src, and the client build
// string comes from the caller. Tests drive it with synthetic bytes and a nil store.
func run(o Options, with map[string]bool, st *casc.Storage, src fileSource, row db2.Map, wdtBytes []byte, build string) (Summary, error) {
	logf := o.Log
	if logf == nil {
		logf = func(string, ...any) {}
	}
	wdt, err := parseWDT(wdtBytes)
	if err != nil {
		return Summary{}, fmt.Errorf("map %d: %w", o.Map, err)
	}
	globalRaw, err := globalPlacements(wdt.modf)
	if err != nil {
		return Summary{}, fmt.Errorf("map %d: WDT MODF: %w", o.Map, err)
	}

	var tiles []minimap.Tile
	if o.AllTiles {
		if len(o.Tiles) > 0 || o.Around != nil {
			return Summary{}, errors.New("--all-tiles and --tiles/--around are alternatives; give one")
		}
		tiles = wdt.allTiles()
	} else {
		tiles, err = selectTiles(o, len(globalRaw) > 0)
		if err != nil {
			return Summary{}, err
		}
	}
	if len(tiles) > MaxTiles {
		return Summary{}, fmt.Errorf("--with %d tiles: one export is at most %d", len(tiles), MaxTiles)
	}

	mapDir := filepath.Join(o.OutDir, strconv.FormatUint(uint64(o.Map), 10))
	if err := os.MkdirAll(filepath.Join(mapDir, "terrain"), 0o755); err != nil {
		return Summary{}, err
	}
	if err := os.MkdirAll(filepath.Join(mapDir, "placements"), 0o755); err != nil {
		return Summary{}, err
	}

	e := &exporter{st: st, src: src, o: o, with: with, log: logf, mapDir: mapDir,
		instance: row.InstanceType == 1 || row.InstanceType == 2,
		sum:      Summary{Map: o.Map, Name: row.MapName, Directory: row.Directory, InstanceType: row.InstanceType, Build: build, Tiles: tiles, Global: len(globalRaw) > 0}}
	for _, t := range tiles {
		e.tile(t, wdt)
	}
	if err := e.global(globalRaw); err != nil {
		return e.sum, err
	}
	if err := e.exportModels(); err != nil {
		return e.sum, err
	}
	e.exportMinis()
	if err := e.writeIndex(); err != nil {
		e.sum.Errors = append(e.sum.Errors, err.Error())
	}
	e.sum.Bytes = dirBytes(mapDir)
	return e.sum, nil
}

// Maps returns every row of the server's Map.db2, so a caller can pick the instance maps by their InstanceType
// (1 party, 2 raid) without a second DB2 reader.
func Maps(dir string) ([]db2.Map, error) {
	path, ok := minimap.FindFile(dir, "Map.db2")
	if !ok {
		return nil, fmt.Errorf("Map.db2 is not in %s (the server's extracted dbc/<locale> folder names each map's WDT)", dir)
	}
	f, err := db2.Open(path)
	if err != nil {
		return nil, err
	}
	rows, _, err := f.Maps()
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// mapRow finds one row of Map.db2.
func mapRow(dir string, id uint32) (db2.Map, error) {
	path, ok := minimap.FindFile(dir, "Map.db2")
	if !ok {
		return db2.Map{}, fmt.Errorf("Map.db2 is not in %s (the server's extracted dbc/<locale> folder names each map's WDT)", dir)
	}
	rows, err := Maps(dir)
	if err != nil {
		return db2.Map{}, err
	}
	for _, r := range rows {
		if r.ID == id {
			return r, nil
		}
	}
	return db2.Map{}, fmt.Errorf("map %d is not in %s", id, path)
}

// selectTiles resolves the selection: the explicit list, the --around square, or (with neither) no tiles at all,
// which is valid only for a map whose WDT carries a global WMO.
func selectTiles(o Options, global bool) ([]minimap.Tile, error) {
	var tiles []minimap.Tile
	switch {
	case len(o.Tiles) > 0 && o.Around != nil:
		return nil, errors.New("--tiles and --around are alternatives; give one")
	case len(o.Tiles) > 0:
		tiles = append(tiles, o.Tiles...)
	case o.Around != nil:
		if o.Around.Radius < 0 {
			return nil, fmt.Errorf("--radius %d is negative", o.Around.Radius)
		}
		if o.Around.Radius > maidGrid {
			return nil, fmt.Errorf("--radius %d is more tiles than a map has", o.Around.Radius)
		}
		c := minimap.TileOf(o.Around.X, o.Around.Y)
		for row := c.Row - o.Around.Radius; row <= c.Row+o.Around.Radius; row++ {
			for col := c.Col - o.Around.Radius; col <= c.Col+o.Around.Radius; col++ {
				tiles = append(tiles, minimap.Tile{Row: row, Col: col})
			}
		}
	case global:
		return nil, nil
	default:
		return nil, errors.New("choose tiles with --tiles r:c,... or --around x,y [--radius N]; this map has no WDT-level WMO to export on its own")
	}
	seen := map[[2]int]bool{}
	var out []minimap.Tile
	for _, t := range tiles {
		if t.Row < 0 || t.Row >= maidGrid || t.Col < 0 || t.Col >= maidGrid {
			return nil, fmt.Errorf("tile %d:%d is outside the map's 64 x 64 grid", t.Row, t.Col)
		}
		if seen[[2]int{t.Row, t.Col}] {
			continue
		}
		seen[[2]int{t.Row, t.Col}] = true
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Row != out[j].Row {
			return out[i].Row < out[j].Row
		}
		return out[i].Col < out[j].Col
	})
	return out, nil
}

// exporter is one run's state.
type exporter struct {
	st       *casc.Storage
	src      fileSource
	o        Options
	with     map[string]bool
	log      func(string, ...any)
	mapDir   string
	instance bool // a party or raid map: its flat-zero ADT tiles are placeholders
	sum      Summary
	// WMO, M2 and mini FileDataIDs met during the run, merged into the index.
	wmo, m2, minis []uint32
}

// tile exports one grid tile's terrain and placements. A tile that has no root ADT is counted and skipped, not an
// error: a map may carry a WDT-level WMO and a handful of terrain tiles, or a hole in its grid.
func (e *exporter) tile(t minimap.Tile, wdt wdtFile) {
	name := fmt.Sprintf("%d_%d", t.Row, t.Col)
	root := wdt.tileFDID(t, maidADT)
	if root == 0 {
		e.sum.TerrainGone++
		e.log("tile %s: no root ADT", name)
		return
	}
	glb := filepath.Join(e.mapDir, "terrain", name+".glb")
	if e.with[WithTerrain] {
		_, statErr := os.Stat(glb)
		exists := statErr == nil
		if exists && !e.instance {
			e.sum.TerrainKept++
		} else if placeholder, err := e.terrain(t, root, wdt.tileFDID(t, maidMinimap), glb); err != nil {
			e.sum.Errors = append(e.sum.Errors, fmt.Sprintf("tile %s: %v", name, err))
		} else if placeholder {
			e.sum.Placeholder++
			e.log("tile %s: placeholder ADT (flat at height 0); no terrain written", name)
		} else if exists {
			e.sum.TerrainKept++
		} else {
			e.sum.TerrainNew++
		}
	}
	obj := wdt.tileFDID(t, maidObj0)
	if obj == 0 {
		// No placements is the normal case for a tile of empty ground; still write an empty list, so the viewer's
		// fetch for the tile is a file rather than a 404 that reads like a failure.
		if err := e.writePlacements(filepath.Join(e.mapDir, "placements", name+".json"), nil); err != nil {
			e.sum.Errors = append(e.sum.Errors, fmt.Sprintf("tile %s: %v", name, err))
		}
		return
	}
	b, err := e.src.ReadFileDataID(obj)
	if err != nil {
		e.sum.Errors = append(e.sum.Errors, fmt.Sprintf("tile %s: _obj0 FileDataID %d: %v", name, obj, err))
		return
	}
	raw, err := parseObj0(b)
	if err != nil {
		e.sum.Errors = append(e.sum.Errors, fmt.Sprintf("tile %s: %v", name, err))
		return
	}
	pl, err := e.placements(raw, false)
	if err != nil {
		e.sum.Errors = append(e.sum.Errors, fmt.Sprintf("tile %s: %v", name, err))
		return
	}
	if err := e.writePlacements(filepath.Join(e.mapDir, "placements", name+".json"), pl); err != nil {
		e.sum.Errors = append(e.sum.Errors, fmt.Sprintf("tile %s: %v", name, err))
	}
}

// global exports the WDT-level WMO placements of a map with no terrain (a dungeon). A map without one has no
// global.json.
func (e *exporter) global(raw []rawPlacement) error {
	if len(raw) == 0 {
		return nil
	}
	pl, err := e.placements(raw, true)
	if err != nil {
		return err
	}
	return e.writePlacements(filepath.Join(e.mapDir, "placements", "global.json"), pl)
}

// exportModels writes the M2 models the placements reference. The WMO models were exported as their placements
// were converted (their doodads are part of the same pass).
func (e *exporter) exportModels() error {
	if !e.with[WithM2] {
		return nil
	}
	for _, id := range uniqueSorted(e.m2) {
		if err := ExportM2(e.st, id, e.mapDir); err != nil {
			if errors.Is(err, ErrNoGeometry) {
				e.log("M2 FileDataID %d has no static geometry; skipped", id)
				continue
			}
			e.sum.Errors = append(e.sum.Errors, fmt.Sprintf("M2 FileDataID %d: %v", id, err))
			continue
		}
		e.sum.M2Exported++
	}
	return nil
}

// exportMinis writes one miniature per CreatureDisplayInfo id, through the model catalog in DB2Dir. A model that
// cannot be a miniature (a .skel skeleton, more than the triangle cap, a file the install lacks) is refused and
// listed; the run goes on, because one oversized display must not fail a whole instance.
func (e *exporter) exportMinis() {
	if e.st == nil || (len(e.o.Minis) == 0 && !e.o.RaceMinis) {
		return
	}
	cat, err := OpenMiniCatalog(e.o.DB2Dir)
	if err != nil {
		e.sum.Errors = append(e.sum.Errors, fmt.Sprintf("minis: %v", err))
		return
	}
	for _, id := range uniqueSorted(e.o.Minis) {
		if err := exportDisplayMini(e.st, cat, id, e.mapDir, e.o.MiniMaxTris); err != nil {
			e.sum.MinisRefused = append(e.sum.MinisRefused, fmt.Sprintf("%d: %v", id, err))
			continue
		}
		e.sum.MinisOK++
		e.minis = append(e.minis, id)
	}
	if !e.o.RaceMinis {
		return
	}
	for race := uint32(1); race <= 12; race++ {
		for gender := uint32(0); gender <= 1; gender++ {
			if err := exportRaceMini(e.st, cat, race, gender, e.mapDir, e.o.MiniMaxTris); err != nil {
				e.sum.MinisRefused = append(e.sum.MinisRefused, fmt.Sprintf("race-%d-%d: %v", race, gender, err))
				continue
			}
			e.sum.MinisOK++
		}
	}
}

// terrain writes one tile's GLB: its root ADT's heights, holes and normals, textured by its minimap picture.
func (e *exporter) terrain(t minimap.Tile, root, tex uint32, out string) (bool, error) {
	b, err := e.src.ReadFileDataID(root)
	if err != nil {
		return false, fmt.Errorf("root ADT FileDataID %d: %w", root, err)
	}
	chunks, err := parseADT(b)
	if err != nil {
		return false, fmt.Errorf("root ADT FileDataID %d: %w", root, err)
	}
	if e.instance && flatZeroTile(chunks) {
		// A rerun after this rule existed would otherwise keep the flat tile the earlier run wrote.
		_ = os.Remove(out)
		return true, nil
	}
	if _, err := os.Stat(out); err == nil {
		return false, nil
	}
	var png []byte
	if tex != 0 {
		tb, err := e.src.ReadFileDataID(tex)
		switch {
		case err == nil:
			png, err = texturePNG(tb)
			if err != nil {
				return false, fmt.Errorf("minimap texture FileDataID %d: %w", tex, err)
			}
		case errors.Is(err, casc.ErrNotFound):
			e.log("tile %d_%d: minimap texture FileDataID %d is not installed; writing it untextured", t.Row, t.Col, tex)
		default:
			return false, fmt.Errorf("minimap texture FileDataID %d: %w", tex, err)
		}
	}
	model, err := terrainModel(t, chunks, png)
	if err != nil {
		return false, err
	}
	return false, writeGLB(out, model)
}

// placements converts raw records to the scene frame and, when the WMO part is selected, adds each placed WMO's
// default doodad set (composed with the WMO's own placement). It records the FileDataIDs to export and to list.
func (e *exporter) placements(raw []rawPlacement, global bool) ([]Placement, error) {
	out := make([]Placement, 0, len(raw))
	for _, r := range raw {
		if !r.hasFDID {
			e.sum.Legacy++
			continue
		}
		p, err := placement(r, global)
		if err != nil {
			e.sum.Legacy++
			continue
		}
		out = append(out, p)
		switch p.Kind {
		case "wmo":
			e.sum.WMOPieces++
			e.wmo = append(e.wmo, p.FDID)
			if e.with[WithWMO] {
				local, err := ExportWMO(e.st, p.FDID, e.mapDir)
				if err != nil {
					return nil, fmt.Errorf("WMO FileDataID %d: %w", p.FDID, err)
				}
				e.sum.WMOExported++
				for _, d := range local {
					d = compose(p, d)
					if d.Kind == "" {
						d.Kind = "m2"
					}
					out = append(out, d)
					if d.Kind == "m2" {
						e.m2 = append(e.m2, d.FDID)
					}
				}
			}
		case "m2":
			e.sum.M2Pieces++
			e.m2 = append(e.m2, p.FDID)
		}
	}
	return out, nil
}

// writePlacements writes a placements file, keeping an existing one whose bytes are already the wanted list. An
// empty list is written as [] rather than omitted, so the viewer never has to tell "no placements" from "no file".
func (e *exporter) writePlacements(path string, pl []Placement) error {
	if pl == nil {
		pl = []Placement{}
	}
	b, err := json.Marshal(pl)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	old, err := os.ReadFile(path)
	if err == nil && string(old) == string(b) {
		return nil
	}
	if err := writeFileAtomic(path, b); err != nil {
		return err
	}
	e.sum.Placements++
	return nil
}

// writeIndex writes index.json, merging the WMO and M2 lists already there so a terrain-only rerun does not drop
// what another part appended.
func (e *exporter) writeIndex() error {
	// The tile list is what the folder has: a requested tile with no ADT is not in it.
	var tiles [][2]int
	for _, t := range e.sum.Tiles {
		if _, err := os.Stat(filepath.Join(e.mapDir, "terrain", fmt.Sprintf("%d_%d.glb", t.Row, t.Col))); err == nil {
			tiles = append(tiles, [2]int{t.Row, t.Col})
		}
	}
	old := e.indexModels()
	idx := Index{
		Version: IndexVersion,
		Map:     e.sum.Map,
		Build:   e.sum.Build,
		Tiles:   tiles,
		Global:  e.sum.Global,
		WMO:     uniqueSorted(append(e.wmo, old.WMO...)),
		M2:      uniqueSorted(append(e.m2, old.M2...)),
		Minis:   uniqueSorted(append(e.minis, old.Minis...)),
	}
	if idx.WMO == nil {
		idx.WMO = []uint32{}
	}
	if idx.M2 == nil {
		idx.M2 = []uint32{}
	}
	if idx.Minis == nil {
		idx.Minis = []uint32{}
	}
	if idx.Tiles == nil {
		idx.Tiles = [][2]int{}
	}
	e.sum.ListedWMO, e.sum.ListedM2 = len(idx.WMO), len(idx.M2)
	e.sum.ListedMinis = len(idx.Minis)
	return writeJSON(filepath.Join(e.mapDir, "index.json"), idx)
}

// indexModels reads the WMO and M2 lists of an existing index.json, or an empty index when there is none.
func (e *exporter) indexModels() Index {
	var idx Index
	b, err := os.ReadFile(filepath.Join(e.mapDir, "index.json"))
	if err == nil {
		_ = json.Unmarshal(b, &idx)
	}
	return idx
}

// AddIndexModels merges model FileDataIDs into <mapDir>/index.json. It is the hook the WMO and M2 exporters use to
// list models their placements discovered (a WMO's doodads, for instance); rewrite is a no-op when nothing changed.
func AddIndexModels(mapDir string, wmo, m2 []uint32) error {
	var idx Index
	b, err := os.ReadFile(filepath.Join(mapDir, "index.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(mapDir, "index.json"), err)
	}
	idx.WMO = uniqueSorted(append(idx.WMO, wmo...))
	idx.M2 = uniqueSorted(append(idx.M2, m2...))
	if idx.WMO == nil {
		idx.WMO = []uint32{}
	}
	if idx.M2 == nil {
		idx.M2 = []uint32{}
	}
	return writeJSON(filepath.Join(mapDir, "index.json"), idx)
}

// writeJSON writes v as indented JSON with a trailing newline, and leaves the file alone when its bytes already
// match.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if old, err := os.ReadFile(path); err == nil && string(old) == string(b) {
		return nil
	}
	return writeFileAtomic(path, b)
}

// writeGLB encodes and writes a GLB through a temporary file, so an interrupted write leaves no half GLB that the
// idempotent skip would then keep.
func writeGLB(path string, m Model) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".glb-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := WriteGLB(f, m); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// writeFileAtomic writes b through a temporary file next to path and renames it into place.
func writeFileAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// dirBytes is the size of the map folder's files, for the run's summary.
func dirBytes(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// uniqueSorted returns ids without duplicates, ascending.
func uniqueSorted(ids []uint32) []uint32 {
	if len(ids) == 0 {
		return nil
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := ids[:1]
	for _, id := range ids[1:] {
		if id != out[len(out)-1] {
			out = append(out, id)
		}
	}
	return out
}
