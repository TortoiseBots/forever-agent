package scene3d

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
	"github.com/pjerra/forever-agent/internal/minimap"
)

// testMap is one synthetic open-world map: a WDT with one tile, its root ADT, an _obj0 with one M2 and one WMO, and
// a minimap FileDataID the fake client does not hold (the tile must then be written untextured rather than fail).
func testMap() (fakeSource, []byte) {
	maid := maidTable()
	setMAID(maid, [2]int{0, 0}, maidADT, 100)
	setMAID(maid, [2]int{0, 0}, maidObj0, 101)
	setMAID(maid, [2]int{0, 0}, maidMinimap, 102)
	corners, centres := flatGrid(0)
	src := fakeSource{
		100: adtBytes(mcnkBytes(0, 0, clientMid, clientMid, 0, 0, 0, 0, corners, centres)),
		101: obj0Bytes(
			mddfRecord(7, 1, [3]float64{clientMid, 50, clientMid}, [3]float64{0, 90, 0}, 1, 0x40),
			modfRecord(8, 2, [3]float64{clientMid, 51, clientMid}, [3]float64{}, 0x8, 0, 0, 1),
		),
	}
	return src, wdtBytes(maid, nil)
}

// One run writes the tile's GLB, its placement list and the index; a second run keeps the GLB and rewrites nothing.
func TestRunWritesAndIsIdempotent(t *testing.T) {
	src, wdt := testMap()
	dir := t.TempDir()
	o := Options{Map: 42, Tiles: []minimap.Tile{{Row: 0, Col: 0}}, With: []string{WithTerrain}, OutDir: dir}
	row := db2.Map{ID: 42, Directory: "Test", MapName: "Test Map", WdtFileDataID: 1}
	sum, err := run(o, map[string]bool{WithTerrain: true}, nil, src, row, wdt, "1.60.1.71139")
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Errors) > 0 {
		t.Fatalf("errors: %v", sum.Errors)
	}
	if sum.TerrainNew != 1 || sum.Placements != 1 || sum.M2Pieces != 1 || sum.WMOPieces != 1 || sum.Legacy != 0 {
		t.Fatalf("summary %+v", sum)
	}
	mapDir := filepath.Join(dir, "42")

	// The index lists the tile and the two models the placements name.
	var idx Index
	b, err := os.ReadFile(filepath.Join(mapDir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		t.Fatal(err)
	}
	if idx.Version != IndexVersion || idx.Map != 42 || idx.Build != "1.60.1.71139" || idx.Global {
		t.Fatalf("index %+v", idx)
	}
	if len(idx.Tiles) != 1 || idx.Tiles[0] != [2]int{0, 0} {
		t.Fatalf("index tiles %v", idx.Tiles)
	}
	if len(idx.WMO) != 1 || idx.WMO[0] != 8 || len(idx.M2) != 1 || idx.M2[0] != 7 {
		t.Fatalf("index models %v %v", idx.WMO, idx.M2)
	}
	if idx.Tiles == nil || idx.WMO == nil || idx.M2 == nil {
		t.Fatal("an index list is null rather than []")
	}

	// The placement list is in the scene frame; the texture was missing, so the GLB carries no image.
	var pl []Placement
	b, err = os.ReadFile(filepath.Join(mapDir, "placements", "0_0.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &pl); err != nil {
		t.Fatal(err)
	}
	if len(pl) != 2 || pl[0].Kind != "m2" || pl[0].FDID != 7 || !nearVec(pl[0].Pos, [3]float32{0, 50, 0}) {
		t.Fatalf("placements %+v", pl)
	}
	if pl[1].Kind != "wmo" || pl[1].FDID != 8 || !nearVec(pl[1].Pos, [3]float32{0, 51, 0}) {
		t.Fatalf("placements %+v", pl)
	}
	glb, err := os.ReadFile(filepath.Join(mapDir, "terrain", "0_0.glb"))
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := glbParts(t, glb)
	if _, ok := doc["images"]; ok {
		t.Fatal("a tile without a texture carries an image")
	}

	// The second run keeps the GLB and leaves the placement file alone.
	sum, err = run(o, map[string]bool{WithTerrain: true}, nil, src, row, wdt, "1.60.1.71139")
	if err != nil {
		t.Fatal(err)
	}
	if sum.TerrainKept != 1 || sum.TerrainNew != 0 || sum.Placements != 0 {
		t.Fatalf("second run summary %+v", sum)
	}
	if len(sum.Errors) > 0 {
		t.Fatalf("second run errors: %v", sum.Errors)
	}
}

// A map with a WDT-level WMO exports that alone when no tile is asked for, and its placement list is the global one.
func TestRunGlobalOnly(t *testing.T) {
	maid := maidTable()
	src := fakeSource{
		100: adtBytes(mcnkBytes(0, 0, clientMid, clientMid, 0, 0, 0, 0, [81]float32{}, [64]float32{})),
	}
	wdt := wdtBytes(maid, modfRecord(109483, 0xffffffff, [3]float64{}, [3]float64{}, 0x8, 0, 0, 1))
	dir := t.TempDir()
	row := db2.Map{ID: 389, Directory: "OrgrimmarInstance", MapName: "Ragefire Chasm", WdtFileDataID: 1}
	sum, err := run(Options{Map: 389, With: []string{WithTerrain}, OutDir: dir}, map[string]bool{WithTerrain: true}, nil, src, row, wdt, "b")
	if err != nil {
		t.Fatal(err)
	}
	if !sum.Global || len(sum.Tiles) != 0 || sum.Placements != 1 {
		t.Fatalf("summary %+v", sum)
	}
	var pl []Placement
	b, err := os.ReadFile(filepath.Join(dir, "389", "placements", "global.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &pl); err != nil {
		t.Fatal(err)
	}
	if len(pl) != 1 || pl[0].FDID != 109483 || pl[0].Pos != [3]float32{0, 0, 0} {
		t.Fatalf("global placements %+v", pl)
	}
	// A map with no WDT-level WMO and no selection has nothing to export, and says so.
	if _, err := run(Options{Map: 1, With: []string{WithTerrain}, OutDir: dir}, map[string]bool{WithTerrain: true},
		nil, src, db2.Map{ID: 1}, wdtBytes(maid, nil), "b"); err == nil {
		t.Fatal("a map with no tiles and no global WMO was accepted")
	}
}

// The WMO and M2 hooks are stubs in this branch; a run that needs one fails visibly instead of writing a folder
// that pretends the models are there.
func TestRunRefusesUnbuiltHooks(t *testing.T) {
	src, wdt := testMap()
	dir := t.TempDir()
	row := db2.Map{ID: 42, WdtFileDataID: 1}
	opts := Options{Map: 42, Tiles: []minimap.Tile{{Row: 0, Col: 0}}, With: []string{WithTerrain, WithWMO}, OutDir: dir}
	sum, err := run(opts, map[string]bool{WithTerrain: true, WithWMO: true}, nil, src, row, wdt, "b")
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Errors) != 1 || !strings.Contains(sum.Errors[0], ErrNotBuilt.Error()) {
		t.Fatalf("summary errors %v", sum.Errors)
	}
	if _, err := os.Stat(filepath.Join(dir, "42", "placements", "0_0.json")); err == nil {
		t.Fatal("a placement file was written although its WMO failed")
	}
}

// AddIndexModels merges the model lists, keeping what is already there and leaving the file alone when nothing
// changed; a later terrain-only run must not drop the merged ids.
func TestAddIndexModels(t *testing.T) {
	src, wdt := testMap()
	dir := t.TempDir()
	row := db2.Map{ID: 42, WdtFileDataID: 1}
	o := Options{Map: 42, Tiles: []minimap.Tile{{Row: 0, Col: 0}}, With: []string{WithTerrain}, OutDir: dir}
	with := map[string]bool{WithTerrain: true}
	if _, err := run(o, with, nil, src, row, wdt, "b"); err != nil {
		t.Fatal(err)
	}
	mapDir := filepath.Join(dir, "42")
	if err := AddIndexModels(mapDir, []uint32{9, 8}, []uint32{3, 7}); err != nil {
		t.Fatal(err)
	}
	var idx Index
	b, _ := os.ReadFile(filepath.Join(mapDir, "index.json"))
	if err := json.Unmarshal(b, &idx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(idx.WMO, []uint32{8, 9}) {
		t.Fatalf("wmo %v, want [8 9]", idx.WMO)
	}
	if !slices.Equal(idx.M2, []uint32{3, 7}) {
		t.Fatalf("m2 %v, want [3 7]", idx.M2)
	}
	// A terrain-only rerun keeps the appended ids.
	if _, err := run(o, with, nil, src, row, wdt, "b"); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(mapDir, "index.json"))
	if err := json.Unmarshal(b, &idx); err != nil {
		t.Fatal(err)
	}
	if len(idx.WMO) != 2 || len(idx.M2) != 2 {
		t.Fatalf("rerun dropped models: %v %v", idx.WMO, idx.M2)
	}
}

// nearVec compares scene positions with the slack the client's float32 coordinates leave: a value stored as
// float32 and added to the 17066.67 yard origin does not come back bit-exact.
func nearVec(a, b [3]float32) bool {
	for i := range 3 {
		if d := float64(a[i] - b[i]); d > 1e-3 || d < -1e-3 {
			return false
		}
	}
	return true
}

func TestSelectTiles(t *testing.T) {
	// --around picks the square of tiles around the position's tile.
	got, err := selectTiles(Options{Around: &Around{X: 1600, Y: -4400, Radius: 1}}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := minimap.TileOf(1600, -4400)
	if len(got) != 9 || got[0] != (minimap.Tile{Row: want.Row - 1, Col: want.Col - 1}) || got[8] != (minimap.Tile{Row: want.Row + 1, Col: want.Col + 1}) {
		t.Fatalf("around tiles %v", got)
	}
	// An explicit list is sorted and deduplicated.
	got, err = selectTiles(Options{Tiles: []minimap.Tile{{Row: 3, Col: 2}, {Row: 1, Col: 2}, {Row: 3, Col: 2}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (minimap.Tile{Row: 1, Col: 2}) || got[1] != (minimap.Tile{Row: 3, Col: 2}) {
		t.Fatalf("explicit tiles %v", got)
	}
	for name, o := range map[string]Options{
		"both":       {Tiles: []minimap.Tile{{}}, Around: &Around{}},
		"negative":   {Around: &Around{Radius: -1}},
		"too far":    {Around: &Around{Radius: 65}},
		"off grid":   {Tiles: []minimap.Tile{{Row: 64}}},
		"no choice":  {},
		"off grid c": {Tiles: []minimap.Tile{{Col: -1}}},
	} {
		if _, err := selectTiles(o, false); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	if got, err := selectTiles(Options{}, true); err != nil || len(got) != 0 {
		t.Fatalf("global map: %v, %v", got, err)
	}
	// A radius of 0 is one tile, the one the position is in.
	got, err = selectTiles(Options{Around: &Around{X: 0, Y: 0}}, false)
	if err != nil || len(got) != 1 || got[0] != minimap.TileOf(0, 0) {
		t.Fatalf("radius 0: %v, %v", got, err)
	}
}
