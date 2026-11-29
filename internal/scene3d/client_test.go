package scene3d

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/pjerra/forever-agent/internal/minimap"
)

// TestRealClient reads the owner's own install, so it runs only when both variables name it. Nothing from the
// client is kept: the exports land in the test's temporary folder and are removed with it.
func TestRealClient(t *testing.T) {
	install, db2Dir := os.Getenv("FC_SCENE3D_CLIENT"), os.Getenv("FC_SCENE3D_DB2")
	if install == "" || db2Dir == "" {
		t.Skip("set FC_SCENE3D_CLIENT (the CASC install) and FC_SCENE3D_DB2 (the dbc/<locale> folder) to read the client")
	}
	out := t.TempDir()

	// A dungeon is one WDT-level WMO: no tile, one global placement.
	sum, err := Run(Options{Install: install, DB2Dir: db2Dir, Map: 389, With: []string{WithTerrain}, OutDir: out})
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Errors) > 0 {
		t.Fatalf("Ragefire: %v", sum.Errors)
	}
	if !sum.Global || len(sum.Tiles) != 0 || sum.WMOPieces != 1 {
		t.Fatalf("Ragefire summary %+v", sum)
	}
	var global []Placement
	b, err := os.ReadFile(filepath.Join(out, "389", "placements", "global.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &global); err != nil {
		t.Fatal(err)
	}
	if len(global) != 1 || global[0].Kind != "wmo" || global[0].Pos != [3]float32{0, 0, 0} {
		t.Fatalf("Ragefire global placements %+v", global)
	}

	// A tile of Kalimdor at Orgrimmar: 256 chunks, a texture, and the city's own models.
	sum, err = Run(Options{Install: install, DB2Dir: db2Dir, Map: 1, Tiles: []minimap.Tile{{Row: 29, Col: 40}},
		With: []string{WithTerrain}, OutDir: out})
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Errors) > 0 {
		t.Fatalf("Kalimdor: %v", sum.Errors)
	}
	if sum.TerrainNew != 1 || sum.M2Pieces == 0 || sum.WMOPieces == 0 || sum.Legacy != 0 || sum.Bytes == 0 {
		t.Fatalf("Kalimdor summary %+v", sum)
	}
	glb, err := os.ReadFile(filepath.Join(out, "1", "terrain", "29_40.glb"))
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := glbParts(t, glb)
	if _, ok := doc["images"]; !ok {
		t.Fatal("the tile has no embedded minimap texture")
	}
	var idx Index
	b, err = os.ReadFile(filepath.Join(out, "1", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		t.Fatal(err)
	}
	if len(idx.Tiles) != 1 || idx.Tiles[0] != [2]int{29, 40} || idx.Build == "" {
		t.Fatalf("index %+v", idx)
	}
}
