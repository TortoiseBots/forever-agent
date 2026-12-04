package mapart

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
)

// The four quadrant colours the synthetic atlas tests paint, exact through the BLP decoder and the PNG encoder.
var (
	testRed   = color.NRGBA{R: 255, A: 255}
	testGreen = color.NRGBA{G: 255, A: 255}
	testBlue  = color.NRGBA{B: 255, A: 255}
	testGold  = color.NRGBA{R: 255, G: 200, A: 255}
)

// fakeArtBLP builds the simplest BLP2 the decoder takes: encoding 3, raw BGRA, one mip level. Its pixels come
// back exactly as written, which the quadrant checks rely on. No client bytes and no testdata file.
func fakeArtBLP(w, h int, c color.NRGBA) []byte {
	const header = 1172 // the 148-byte BLP2 header plus the 1024-byte palette area the decoder skips
	b := make([]byte, header+w*h*4)
	copy(b, "BLP2")
	le := binary.LittleEndian
	le.PutUint32(b[4:], 1)              // version
	b[8] = 3                            // encoding: raw BGRA
	le.PutUint32(b[12:], uint32(w))     // width
	le.PutUint32(b[16:], uint32(h))     // height
	le.PutUint32(b[20:], header)        // mip 0 offset
	le.PutUint32(b[84:], uint32(w*h*4)) // mip 0 size
	for i := 0; i < w*h; i++ {
		b[header+i*4+0] = c.B
		b[header+i*4+1] = c.G
		b[header+i*4+2] = c.R
		b[header+i*4+3] = c.A
	}
	return b
}

// fakeArtSource is an ArtSource of in-memory BLPs; an id it does not hold reads as not installed.
type fakeArtSource map[uint32][]byte

func (s fakeArtSource) ReadFileDataID(id uint32) ([]byte, error) {
	b, ok := s[id]
	if !ok {
		return nil, errors.New("not installed")
	}
	return b, nil
}

// fakeArtTile is one layer-0 UiMapArtTile row.
func fakeArtTile(art int32, row, col int, fdid int32) db2.UiMapArtTile {
	return db2.UiMapArtTile{RowIndex: uint8(row), ColIndex: uint8(col), FileDataID: fdid, UiMapArtID: uint32(art)}
}

// wantPixel compares one pixel of a composed picture.
func wantPixel(t *testing.T, img *image.NRGBA, x, y int, want color.NRGBA) {
	t.Helper()
	if got := img.NRGBAAt(x, y); got != want {
		t.Errorf("pixel (%d,%d) = %v, want %v", x, y, got, want)
	}
}

// readArtPNG reads a written picture back: it must be an 8-bit RGBA, non-interlaced PNG of the wanted size, the
// format the exporter copies and bake_zone.py's PIL saves.
func readArtPNG(t *testing.T, path string, w, h int) *image.NRGBA {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(raw) < 33 || string(raw[1:4]) != "PNG" || string(raw[12:16]) != "IHDR" {
		t.Fatalf("%s is not a PNG", path)
	}
	if raw[24] != 8 || raw[25] != 6 || raw[28] != 0 {
		t.Errorf("%s: bit depth %d, color type %d, interlace %d; want 8, 6, 0", path, raw[24], raw[25], raw[28])
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if b := img.Bounds(); b.Dx() != w || b.Dy() != h {
		t.Fatalf("%s is %dx%d, want %dx%d", path, b.Dx(), b.Dy(), w, h)
	}
	nrgba, ok := img.(*image.NRGBA)
	if !ok {
		t.Fatalf("%s decodes to %T, want *image.NRGBA", path, img)
	}
	return nrgba
}

// fullArtTiles lays a 4x3 grid of one-colour layer-0 tiles over the whole canvas (the last column and row are
// clipped by the canvas) and adds their BLPs to src from first onward.
func fullArtTiles(src fakeArtSource, art, first int32, c color.NRGBA) []db2.UiMapArtTile {
	var tiles []db2.UiMapArtTile
	id := first
	for row := 0; row < 3; row++ {
		for col := 0; col < 4; col++ {
			src[uint32(id)] = fakeArtBLP(ArtTilePx, ArtTilePx, c)
			tiles = append(tiles, fakeArtTile(art, row, col, id))
			id++
		}
	}
	return tiles
}

// oneArtTables is the smallest table set of one UiMap on one map with one layer-0 tile.
func oneArtTables(uiMap uint32, mapID, art, fdid int32) ArtTables {
	return ArtTables{
		Assignments: []db2.UiMapAssignment{{UiMapID: uiMap, MapID: mapID,
			UiMin: [2]float32{0, 0}, UiMax: [2]float32{1, 1},
			Region: [2][3]float32{{100, -50, 0}, {-100, 50, 0}}}},
		Arts:  []db2.UiMapXMapArt{{UiMapID: uiMap, PhaseID: artPhaseDefault, UiMapArtID: art}},
		Tiles: []db2.UiMapArtTile{fakeArtTile(art, 0, 0, fdid)},
	}
}

func TestBuildAtlasComposesQuadrants(t *testing.T) {
	src := fakeArtSource{}
	colors := [4]color.NRGBA{testRed, testGreen, testBlue, testGold}
	ids := [4]int32{100, 101, 102, 103}
	tables := oneArtTables(1429, 0, 7, ids[0])
	tables.Tiles = nil
	for row := 0; row < 2; row++ {
		for col := 0; col < 2; col++ {
			i := row*2 + col
			src[uint32(ids[i])] = fakeArtBLP(ArtTilePx, ArtTilePx, colors[i])
			tables.Tiles = append(tables.Tiles, fakeArtTile(7, row, col, ids[i]))
		}
	}

	a, err := BuildAtlas([]int32{0}, tables, src)
	if err != nil {
		t.Fatalf("BuildAtlas: %v", err)
	}
	if len(a.Tiles) != 1 {
		t.Fatalf("len(Tiles) = %d, want 1", len(a.Tiles))
	}
	want := AtlasTile{I: 1429, J: 0, Map: 0, W: ArtRect{XN: 100, XS: -100, Y0: -50, Y1: 50}}
	if a.Tiles[0] != want {
		t.Errorf("tile = %+v, want %+v", a.Tiles[0], want)
	}
	img := a.Images[1429]
	if img == nil {
		t.Fatal("no picture for UiMap 1429")
	}
	if b := img.Bounds(); b.Dx() != ArtCanvasWidth || b.Dy() != ArtCanvasHeight {
		t.Fatalf("picture is %dx%d, want %dx%d", b.Dx(), b.Dy(), ArtCanvasWidth, ArtCanvasHeight)
	}
	// Column is x, row is y: a transpose would put green and blue the other way round.
	wantPixel(t, img, 0, 0, testRed)
	wantPixel(t, img, 255, 0, testRed)
	wantPixel(t, img, 256, 0, testGreen)
	wantPixel(t, img, 300, 10, testGreen)
	wantPixel(t, img, 10, 300, testBlue)
	wantPixel(t, img, 300, 300, testGold)
	wantPixel(t, img, 700, 600, color.NRGBA{}) // past the 2x2 tiles: transparent, not black
	if len(a.Notes) != 0 {
		t.Errorf("notes = %v, want none", a.Notes)
	}
}

func TestBuildAtlasPhaseZeroOnly(t *testing.T) {
	src := fakeArtSource{
		500: fakeArtBLP(ArtTilePx, ArtTilePx, testRed),
		501: fakeArtBLP(ArtTilePx, ArtTilePx, testGreen),
	}
	tables := ArtTables{
		Assignments: []db2.UiMapAssignment{
			{UiMapID: 30, MapID: 0, UiMax: [2]float32{1, 1}}, // phase-3 art only: no picture the world map draws
			{UiMapID: 31, MapID: 0, UiMax: [2]float32{1, 1}}, // phase 0 preferred, lowest art id among phase-0 rows
		},
		Arts: []db2.UiMapXMapArt{
			{UiMapID: 30, PhaseID: 3, UiMapArtID: 9},
			{UiMapID: 31, PhaseID: 1, UiMapArtID: 8},
			{UiMapID: 31, PhaseID: 0, UiMapArtID: 9},
			{UiMapID: 31, PhaseID: 0, UiMapArtID: 6},
		},
		Tiles: []db2.UiMapArtTile{
			fakeArtTile(9, 0, 0, 500),
			fakeArtTile(6, 0, 0, 501),
		},
	}
	a, err := BuildAtlas([]int32{0}, tables, src)
	if err != nil {
		t.Fatalf("BuildAtlas: %v", err)
	}
	if len(a.Tiles) != 1 || a.Tiles[0].I != 31 {
		t.Fatalf("tiles = %+v, want only UiMap 31", a.Tiles)
	}
	if _, ok := a.Images[30]; ok {
		t.Error("UiMap 30 has no phase-0 art but was baked")
	}
	wantPixel(t, a.Images[31], 10, 10, testGreen) // art 6, not art 9
	if !strings.Contains(strings.Join(a.Notes, "\n"), "UiMap 30 has no phase-0 UiMapArt") {
		t.Errorf("notes = %v, want one naming UiMap 30", a.Notes)
	}
}

func TestBuildAtlasSkipsLayerOneAndMissingTiles(t *testing.T) {
	src := fakeArtSource{100: fakeArtBLP(ArtTilePx, ArtTilePx, testRed)}
	tables := oneArtTables(5, 1, 3, 999) // the only layer-0 row below is rewritten
	tables.Tiles = []db2.UiMapArtTile{
		fakeArtTile(3, 0, 0, 100),
		{RowIndex: 0, ColIndex: 1, LayerIndex: 1, FileDataID: 100, UiMapArtID: 3}, // another layer, ignored
		fakeArtTile(3, 1, 1, 404), // not installed: a hole
	}
	a, err := BuildAtlas([]int32{1}, tables, src)
	if err != nil {
		t.Fatalf("BuildAtlas: %v", err)
	}
	img := a.Images[5]
	if img == nil {
		t.Fatal("no picture for UiMap 5")
	}
	wantPixel(t, img, 10, 10, testRed)
	wantPixel(t, img, 300, 10, color.NRGBA{})  // layer 1 never paints
	wantPixel(t, img, 300, 300, color.NRGBA{}) // missing tile is a transparent hole, not an error
	if !strings.Contains(strings.Join(a.Notes, "\n"), "1 of 2 layer-0 tiles are not installed") {
		t.Errorf("notes = %v, want one counting the missing tile", a.Notes)
	}
}

func TestBuildAtlasSkipsUiMapWithoutArt(t *testing.T) {
	src := fakeArtSource{100: fakeArtBLP(ArtTilePx, ArtTilePx, testRed)}
	tables := ArtTables{
		Assignments: []db2.UiMapAssignment{
			{UiMapID: 40, MapID: 0, UiMax: [2]float32{1, 1}},
			{UiMapID: 41, MapID: 0, UiMax: [2]float32{1, 1}},
		},
		Arts: []db2.UiMapXMapArt{
			{UiMapID: 40, PhaseID: 0, UiMapArtID: 6},
			{UiMapID: 41, PhaseID: 0, UiMapArtID: 7}, // art 7 has no tile rows
		},
		Tiles: []db2.UiMapArtTile{fakeArtTile(6, 0, 0, 100)},
	}
	a, err := BuildAtlas([]int32{0}, tables, src)
	if err != nil {
		t.Fatalf("BuildAtlas: %v", err)
	}
	if len(a.Tiles) != 1 || a.Tiles[0].I != 40 {
		t.Fatalf("tiles = %+v, want only UiMap 40", a.Tiles)
	}
	if _, ok := a.Images[41]; ok {
		t.Error("UiMap 41 has no art tiles but was baked")
	}
	if !strings.Contains(strings.Join(a.Notes, "\n"), "UiMap 41 art 7: no layer-0 tile landed") {
		t.Errorf("notes = %v, want one naming UiMap 41", a.Notes)
	}
}

func TestBuildAtlasSkipsNon256Tile(t *testing.T) {
	src := fakeArtSource{
		100: fakeArtBLP(ArtTilePx, ArtTilePx, testRed),
		200: fakeArtBLP(512, 512, testBlue), // UiMap 1463's art is one 512 px tile in the real build
	}
	tables := ArtTables{
		Assignments: []db2.UiMapAssignment{
			{UiMapID: 60, MapID: 0, UiMax: [2]float32{1, 1}},
			{UiMapID: 61, MapID: 0, UiMax: [2]float32{1, 1}},
		},
		Arts: []db2.UiMapXMapArt{
			{UiMapID: 60, PhaseID: artPhaseDefault, UiMapArtID: 6},
			{UiMapID: 61, PhaseID: artPhaseDefault, UiMapArtID: 7},
		},
		Tiles: []db2.UiMapArtTile{fakeArtTile(6, 0, 0, 100), fakeArtTile(7, 0, 0, 200)},
	}
	a, err := BuildAtlas([]int32{0}, tables, src)
	if err != nil {
		t.Fatalf("BuildAtlas: %v", err)
	}
	if len(a.Tiles) != 1 || a.Tiles[0].I != 60 {
		t.Fatalf("tiles = %+v, want only UiMap 60", a.Tiles)
	}
	if _, ok := a.Images[61]; ok {
		t.Error("UiMap 61 has a 512 px tile but was baked")
	}
	if !strings.Contains(strings.Join(a.Notes, "\n"), "not a 256 px map-art tile; skipped") {
		t.Errorf("notes = %v, want the odd tile size recorded", a.Notes)
	}
}

func TestBuildAtlasSkipsInsetAssignment(t *testing.T) {
	src := fakeArtSource{
		100: fakeArtBLP(ArtTilePx, ArtTilePx, testRed),
		200: fakeArtBLP(ArtTilePx, ArtTilePx, testBlue),
	}
	tables := ArtTables{
		Assignments: []db2.UiMapAssignment{
			{UiMapID: 70, MapID: 0, UiMax: [2]float32{1, 1}},
			// UiMap 947's two real rows show a piece of the world picture on each continent; an atlas tile
			// maps the whole picture onto the rect, so it cannot crop.
			{UiMapID: 947, MapID: 0, UiMin: [2]float32{0.55, 0.1}, UiMax: [2]float32{0.9, 0.87}},
		},
		Arts: []db2.UiMapXMapArt{
			{UiMapID: 70, PhaseID: artPhaseDefault, UiMapArtID: 6},
			{UiMapID: 947, PhaseID: artPhaseDefault, UiMapArtID: 7},
		},
		Tiles: []db2.UiMapArtTile{fakeArtTile(6, 0, 0, 100), fakeArtTile(7, 0, 0, 200)},
	}
	a, err := BuildAtlas([]int32{0}, tables, src)
	if err != nil {
		t.Fatalf("BuildAtlas: %v", err)
	}
	if len(a.Tiles) != 1 || a.Tiles[0].I != 70 {
		t.Fatalf("tiles = %+v, want only UiMap 70", a.Tiles)
	}
	if _, ok := a.Images[947]; ok {
		t.Error("UiMap 947's inset assignment was baked")
	}
	if !strings.Contains(strings.Join(a.Notes, "\n"), "UiMap 947 shows part of its art") {
		t.Errorf("notes = %v, want the inset row recorded", a.Notes)
	}
}

func TestBuildAtlasEmptyMapNamesTheMap(t *testing.T) {
	tables := oneArtTables(1429, 0, 7, 100)
	src := fakeArtSource{100: fakeArtBLP(ArtTilePx, ArtTilePx, testRed)}
	if _, err := BuildAtlas([]int32{0, 1}, tables, src); err == nil || !strings.Contains(err.Error(), "map 1") {
		t.Fatalf("BuildAtlas for maps 0,1 = %v, want an error naming map 1", err)
	}
}

func TestBuildAtlasPaintsOverlay(t *testing.T) {
	testWhite := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	src := fakeArtSource{
		200: fakeArtBLP(ArtTilePx, ArtTilePx, testBlue),
		201: fakeArtBLP(ArtTilePx, ArtTilePx, testGreen),
		202: fakeArtBLP(ArtTilePx, ArtTilePx, testGold),
		203: fakeArtBLP(ArtTilePx, ArtTilePx, testWhite),
	}
	tables := oneArtTables(9, 0, 4, 100)
	tables.Tiles = fullArtTiles(src, 4, 100, testRed)
	tables.Overlays = []db2.WorldMapOverlay{{
		ID: 1, UiMapArtID: 4, W: 512, H: 512, OX: 100, OY: 50,
		Tiles: []db2.WorldMapOverlayTile{
			{Row: 1, Col: 1, FileDataID: 203},
			{Row: 0, Col: 0, FileDataID: 200},
			{Row: 1, Col: 0, FileDataID: 202},
			{Row: 0, Col: 1, FileDataID: 201},
		},
	}}
	a, err := BuildAtlas([]int32{0}, tables, src)
	if err != nil {
		t.Fatalf("BuildAtlas: %v", err)
	}
	img := a.Images[9]
	wantPixel(t, img, 10, 10, testRed)     // base art outside the patch
	wantPixel(t, img, 110, 60, testBlue)   // patch tile 0,0 at (OX,OY)
	wantPixel(t, img, 366, 60, testGreen)  // tile 0,1 at (OX+256,OY)
	wantPixel(t, img, 110, 316, testGold)  // tile 1,0 at (OX,OY+256)
	wantPixel(t, img, 366, 316, testWhite) // tile 1,1
	wantPixel(t, img, 611, 561, testWhite) // the patch's last pixel
	wantPixel(t, img, 612, 60, testRed)    // past the patch's W: the base shows through
	wantPixel(t, img, 110, 562, testRed)   // past the patch's H
	wantPixel(t, img, 110, 49, testRed)    // above the patch
}

func TestBuildAtlasClipsAndSkipsOverlays(t *testing.T) {
	src := fakeArtSource{
		200: fakeArtBLP(ArtTilePx, ArtTilePx, testBlue),
		201: fakeArtBLP(ArtTilePx, ArtTilePx, testGreen),
	}
	tables := oneArtTables(9, 0, 4, 100)
	tables.Tiles = fullArtTiles(src, 4, 100, testRed)
	tables.Overlays = []db2.WorldMapOverlay{
		// 12 x 8 px of this patch fit: the client clips it at the canvas edge.
		{ID: 1, UiMapArtID: 4, W: 256, H: 256, OX: ArtCanvasWidth - 12, OY: ArtCanvasHeight - 8,
			Tiles: []db2.WorldMapOverlayTile{{Row: 0, Col: 0, FileDataID: 200}}},
		// Starts past the canvas: nothing of it is drawn.
		{ID: 2, UiMapArtID: 4, W: 256, H: 256, OX: ArtCanvasWidth, OY: 0,
			Tiles: []db2.WorldMapOverlayTile{{Row: 0, Col: 0, FileDataID: 201}}},
	}
	a, err := BuildAtlas([]int32{0}, tables, src)
	if err != nil {
		t.Fatalf("BuildAtlas: %v", err)
	}
	img := a.Images[9]
	wantPixel(t, img, ArtCanvasWidth-1, ArtCanvasHeight-1, testBlue)
	wantPixel(t, img, ArtCanvasWidth-12, ArtCanvasHeight-8, testBlue)
	wantPixel(t, img, ArtCanvasWidth-13, ArtCanvasHeight-1, testRed) // before the patch
	wantPixel(t, img, ArtCanvasWidth-1, ArtCanvasHeight-9, testRed)  // above the patch
	if !strings.Contains(strings.Join(a.Notes, "\n"), "overlay 2: offset 1002,0 starts past the canvas") {
		t.Errorf("notes = %v, want the skipped patch named", a.Notes)
	}
}

func TestAtlasWrite(t *testing.T) {
	src := fakeArtSource{100: fakeArtBLP(ArtTilePx, ArtTilePx, testRed)}
	a, err := BuildAtlas([]int32{0}, oneArtTables(1429, 0, 7, 100), src)
	if err != nil {
		t.Fatalf("BuildAtlas: %v", err)
	}
	dir := t.TempDir()
	if err := a.Write(dir); err != nil {
		t.Fatalf("Write: %v", err)
	}
	img := readArtPNG(t, filepath.Join(dir, "atlas", "1429_0.png"), ArtCanvasWidth, ArtCanvasHeight)
	wantPixel(t, img, 10, 10, testRed)

	raw, err := os.ReadFile(filepath.Join(dir, "atlas.json"))
	if err != nil {
		t.Fatalf("atlas.json: %v", err)
	}
	var doc struct {
		Tiles []AtlasTile `json:"tiles"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("atlas.json: %v", err)
	}
	if !slices.Equal(doc.Tiles, a.Tiles) {
		t.Errorf("atlas.json tiles = %+v, want %+v", doc.Tiles, a.Tiles)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	if _, ok := keys["tiles"]; !ok || len(keys) != 1 {
		t.Errorf("atlas.json keys = %v, want exactly tiles", keys)
	}
}
