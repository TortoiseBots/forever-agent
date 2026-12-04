package mapart

import (
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
)

// countingArtSource counts reads per FileDataID, so a test can see how often one picture was decoded.
type countingArtSource struct {
	files map[uint32][]byte
	reads map[uint32]int
}

func (c *countingArtSource) ReadFileDataID(id uint32) ([]byte, error) {
	c.reads[id]++
	b, ok := c.files[id]
	if !ok {
		return nil, errors.New("not installed")
	}
	return b, nil
}

// A WDT that names one minimap picture for two tiles reads and decodes it once.
func TestBuildMapsDecodesEachMinimapOnce(t *testing.T) {
	src := &countingArtSource{
		files: map[uint32][]byte{11: fakeArtBLP(8, 8, color.NRGBA{R: 255, A: 255})},
		reads: map[uint32]int{},
	}
	wdt := testWDT(t, map[int][2]uint32{
		0*Tiles + 0: {100, 11},
		0*Tiles + 1: {101, 11}, // the same picture, a second tile
	})
	rows := []db2.Map{{ID: 7, MapName: "Synthetic", WdtFileDataID: 500}}
	if _, err := BuildMaps(rows, map[uint32]WDT{7: wdt}, nil, src, nil); err != nil {
		t.Fatalf("BuildMaps: %v", err)
	}
	if got := src.reads[11]; got != 1 {
		t.Fatalf("the shared minimap was read %d times, want 1", got)
	}
}

// A minimap texture is capped at 512 a side, checked on the BLP header before it is decoded: a doubled tile is
// accepted, anything larger is refused.
func TestDecodeMinimapRefusesAnOversizedPicture(t *testing.T) {
	ok512 := fakeArtSource{11: fakeArtBLP(512, 512, color.NRGBA{A: 255})}
	if _, ok, err := decodeMinimap(ok512, 11); err != nil || !ok {
		t.Fatalf("decodeMinimap on a 512x512 BLP = %v, %v; want it decoded", ok, err)
	}
	big := fakeArtSource{11: fakeArtBLP(1024, 1024, color.NRGBA{A: 255})}
	if _, ok, err := decodeMinimap(big, 11); err == nil || !strings.Contains(err.Error(), "larger than a minimap") {
		t.Fatalf("decodeMinimap on a 1024x1024 BLP = %v, %v; want a refusal naming the size", ok, err)
	}
}

// testWDT builds a WDT whose MAID names one terrain and one minimap FileDataID per tile key (key = row*64+col).
func testWDT(t *testing.T, tiles map[int][2]uint32) WDT {
	values := make([]uint32, wdtMAIDValues)
	for key, ids := range tiles {
		values[key*wdtMAIDPerTile+wdtMAIDTerrain] = ids[0]
		values[key*wdtMAIDPerTile+wdtMAIDMinimap] = ids[1]
	}
	return mustWDT(t, wdtWithMAID(values))
}

func mustWDT(t *testing.T, raw []byte) WDT {
	t.Helper()
	w, err := ParseWDT(1, raw)
	if err != nil {
		t.Fatalf("ParseWDT: %v", err)
	}
	return w
}

// The WDT's tile grid, checked against the exporter's own maps.json for the same client: tile 1315 (row 20,
// column 35) is bake_maps.py's 204587.png at xN 6400.0, xS 5866.666666666667, y0 -2133.3333333333335,
// y1 -1600.0. The add-on's key is col*64+row, the WDT's is row*64+col, so a bake that read the two the same way
// would transpose the continents.
func TestMapTileRectMatchesTheExporterGrid(t *testing.T) {
	xn, xs, y0, y1 := mapTileRect(Tile{Row: 20, Col: 35})
	want := MapTile{XN: 6400.0, XS: 5866.666666666667, Y0: -2133.3333333333335, Y1: -1600.0}
	if !about(xn, want.XN, 1e-6) || !about(xs, want.XS, 1e-6) || !about(y0, want.Y0, 1e-6) || !about(y1, want.Y1, 1e-6) {
		t.Fatalf("tile (20,35) = %v %v %v %v, want %v", xn, xs, y0, y1, want)
	}
	if xn <= xs || y0 >= y1 {
		t.Fatalf("tile rect is not xN>xS, y0<y1: %v %v %v %v", xn, xs, y0, y1)
	}
}

func about(got, want, eps float64) bool {
	d := got - want
	return d < eps && d > -eps
}

// Two tiles of one row compose the base picture left-to-right in map order: column 0 is the west (left) half,
// column 1 the east half, and the map is north-up.
func TestBuildMapsComposesTheBasePicture(t *testing.T) {
	src := fakeArtSource{
		11: fakeArtBLP(8, 8, color.NRGBA{R: 255, A: 255}),
		12: fakeArtBLP(8, 8, color.NRGBA{G: 255, A: 255}),
	}
	wdt := testWDT(t, map[int][2]uint32{
		0*Tiles + 0: {100, 11}, // row 0, col 0: west
		0*Tiles + 1: {101, 12}, // row 0, col 1: east
	})
	type sinkCall struct {
		fdid uint32
		img  *image.NRGBA
	}
	var calls []sinkCall
	rows := []db2.Map{{ID: 7, MapName: "Synthetic", WdtFileDataID: 500}}
	m, err := BuildMaps(rows, map[uint32]WDT{7: wdt}, nil, src, func(fdid uint32, img *image.NRGBA) error {
		calls = append(calls, sinkCall{fdid, img})
		return nil
	})
	if err != nil {
		t.Fatalf("BuildMaps: %v", err)
	}
	if len(calls) != 2 || calls[0].fdid != 11 || calls[1].fdid != 12 {
		t.Fatalf("sink calls = %v, want 11 then 12", calls)
	}
	if len(m.Doc.Maps) != 1 {
		t.Fatalf("maps.json holds %d maps, want 1", len(m.Doc.Maps))
	}
	e := m.Doc.Maps[0]
	if e.ID != 7 || e.Name != "map 7" || e.Base != "/map/world_7.png" {
		t.Errorf("entry = %+v", e)
	}
	if e.Art != [2]int{MapsArtWidth, 1024} {
		t.Errorf("art = %v, want 2048x1024 (two tiles wide, one tall)", e.Art)
	}
	if !about(e.Bounds.XN, 17066.666666, 1e-3) || !about(e.Bounds.XS, 16533.333333, 1e-3) ||
		!about(e.Bounds.Y0, 16000, 1e-3) || !about(e.Bounds.Y1, 17066.666666, 1e-3) {
		t.Errorf("bounds = %+v", e.Bounds)
	}
	if e.World != nil {
		t.Errorf("world block = %+v, want none without a UiMap 947 row", e.World)
	}
	if len(m.Notes) == 0 {
		t.Error("a map without a UiMap 947 row should be noted")
	}
	world := m.Worlds[7]
	if world == nil || world.Bounds() != image.Rect(0, 0, 2048, 1024) {
		t.Fatalf("world picture = %v, want 2048x1024", world)
	}
	// The union bounds are exactly the two tiles, so the whole picture is painted: west on the left, east on the
	// right, and no sea pixel inside the frame.
	wantPixel(t, world, 256, 512, color.NRGBA{R: 255, A: 255})
	wantPixel(t, world, 1800, 512, color.NRGBA{G: 255, A: 255})
	wantPixel(t, world, 0, 0, color.NRGBA{R: 255, A: 255})
	// The document round-trips through Write as the exporter reads it.
	dir := t.TempDir()
	if err := m.Write(dir); err != nil {
		t.Fatalf("Write: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "maps.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc MapsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("maps.json does not parse: %v", err)
	}
	if doc.Source != mapsSource || doc.TileYd != TileYards || len(doc.Maps) != 1 {
		t.Errorf("maps.json = %+v", doc)
	}
	if len(doc.Maps[0].Tiles) != 2 || doc.Maps[0].Tiles[0].File != "11.png" || doc.Maps[0].Tiles[0].Fdid != 11 {
		t.Errorf("tiles = %+v", doc.Maps[0].Tiles)
	}
	readArtPNG(t, filepath.Join(dir, "world_7.png"), 2048, 1024)
}

// A tile whose MAID entry 7 is zero has no picture to draw: it is left out of maps.json with a note, so the
// exporter never asks for a file that was not written.
func TestBuildMapsSkipsTilesWithoutAMinimap(t *testing.T) {
	src := fakeArtSource{11: fakeArtBLP(4, 4, color.NRGBA{R: 255, A: 255})}
	wdt := testWDT(t, map[int][2]uint32{
		0: {100, 11},
		1: {101, 0},
	})
	rows := []db2.Map{{ID: 9, WdtFileDataID: 500}}
	m, err := BuildMaps(rows, map[uint32]WDT{9: wdt}, nil, src, nil)
	if err != nil {
		t.Fatalf("BuildMaps: %v", err)
	}
	if got := len(m.Doc.Maps[0].Tiles); got != 1 {
		t.Fatalf("tiles = %d, want 1", got)
	}
	found := false
	for _, n := range m.Notes {
		found = found || contains(n, "no minimap FileDataID")
	}
	if !found {
		t.Fatalf("notes = %v, want a line about the tile without a minimap", m.Notes)
	}
}

// A map whose WDT lists terrain but no drawable minimap tile is an error naming the map: maps.json must carry
// every tile the exporter draws, and an empty list would bake a blank continent.
func TestBuildMapsRefusesAMapWithoutTiles(t *testing.T) {
	wdt := testWDT(t, nil) // a WDT with no terrain tile at all
	rows := []db2.Map{{ID: 42, MapName: "Empty", WdtFileDataID: 500}}
	_, err := BuildMaps(rows, map[uint32]WDT{42: wdt}, nil, fakeArtSource{}, nil)
	if err == nil || !contains(err.Error(), "42") {
		t.Fatalf("err = %v, want a refusal naming map 42", err)
	}
}

// The world frame is UiMapAssignment 947's placement on the map, never a hard-coded table: region corners to
// min/max and the row's own Ui rect.
func TestBuildMapsWorldFrameFrom947(t *testing.T) {
	src := fakeArtSource{11: fakeArtBLP(4, 4, color.NRGBA{R: 255, A: 255})}
	wdt := testWDT(t, map[int][2]uint32{0: {100, 11}})
	assigns := []db2.UiMapAssignment{{
		UiMapID: ParchmentUiMap, MapID: 9,
		UiMin:  [2]float32{0.5, 0.1},
		UiMax:  [2]float32{0.9, 0.8},
		Region: [2][3]float32{{100, 50, 0}, {-100, -50, 0}},
	}}
	rows := []db2.Map{{ID: 9, WdtFileDataID: 500}}
	m, err := BuildMaps(rows, map[uint32]WDT{9: wdt}, assigns, src, nil)
	if err != nil {
		t.Fatalf("BuildMaps: %v", err)
	}
	w := m.Doc.Maps[0].World
	if w == nil {
		t.Fatal("world block missing with a UiMap 947 row")
	}
	want := [8]float64{-100, -50, 100, 50, 0.5, 0.1, 0.8999999761581421, 0.800000011920929}
	for i := range want {
		if !about(w.Frame[i], want[i], 1e-6) {
			t.Errorf("frame[%d] = %v, want %v", i, w.Frame[i], want[i])
		}
	}
}

// land_crop is the 0.5/99.5 percentile box of the bright pixels, not the extreme pixels: a solid block comes
// back as its own bounds.
func TestLandCropIsThePercentileBox(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 100, 100))
	fillImage(img, mapsSea)
	for y := 40; y < 70; y++ {
		for x := 30; x < 50; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 200, G: 180, B: 120, A: 255})
		}
	}
	// The 99.5 percentile of a 30x20 block sits just inside its last column and row (numpy's linear method
	// answers 49 and 69 too), which is why the box is a percentile box and not the block's own bounds.
	if got, want := landCrop(img), [4]int{30, 40, 49, 69}; got != want {
		t.Fatalf("crop = %v, want %v", got, want)
	}
	// A sea-only picture has no land pixel: the percentiles answer 0 rather than a negative index.
	if got := landCrop(image.NewNRGBA(image.Rect(0, 0, 8, 8))); got != [4]int{0, 0, 0, 0} {
		t.Fatalf("sea-only crop = %v", got)
	}
}

// The scaler is an exact area average when shrinking: four quadrants average to their mean.
func TestScaleRGBAAreaAverage(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	src.SetNRGBA(0, 0, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	src.SetNRGBA(1, 0, color.NRGBA{R: 100, G: 0, B: 0, A: 255})
	src.SetNRGBA(0, 1, color.NRGBA{R: 200, G: 0, B: 0, A: 255})
	src.SetNRGBA(1, 1, color.NRGBA{R: 44, G: 0, B: 0, A: 255})
	got := scaleRGBA(src, 1, 1)
	if c := got.NRGBAAt(0, 0); c != (color.NRGBA{R: 86, A: 255}) {
		t.Fatalf("2x2 -> 1x1 = %v, want the mean {86 0 0 255}", c)
	}
	up := scaleRGBA(src, 4, 4)
	if b := up.Bounds(); b.Dx() != 4 || b.Dy() != 4 {
		t.Fatalf("upscale bounds %v", b)
	}
	if c := up.NRGBAAt(0, 0); c != (color.NRGBA{A: 255}) {
		t.Fatalf("upscale corner = %v, want the top-left pixel", c)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
