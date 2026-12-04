package mapart

import (
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
)

// testGrid builds a map grid with the given cells set and every other cell empty.
func testGrid(mapID uint32, areas map[gridPt]uint32) *MapGrid {
	raw := make([]uint32, Cells*Cells)
	for p, area := range areas {
		raw[p.r*Cells+p.c] = area
	}
	return &MapGrid{ID: mapID, Cells: raw}
}

// fillBlock adds a rows x cols block of one area id at (r0, c0).
func fillBlock(areas map[gridPt]uint32, r0, c0, rows, cols int, area uint32) {
	for r := r0; r < r0+rows; r++ {
		for c := c0; c < c0+cols; c++ {
			areas[gridPt{r, c}] = area
		}
	}
}

// mustShapes runs the bake and fails the test on error.
func mustShapes(t *testing.T, grids []*MapGrid, am *AreaMap, assigns []db2.UiMapAssignment, opts ShapesOptions) *ShapesDoc {
	t.Helper()
	doc, err := BuildShapes(grids, am, assigns, opts)
	if err != nil {
		t.Fatalf("BuildShapes: %v", err)
	}
	return doc
}

// mapShapesOf finds one map's entry.
func mapShapesOf(t *testing.T, doc *ShapesDoc, key string) *MapShapes {
	t.Helper()
	for _, kv := range doc.Maps {
		if kv.Key == key {
			return kv.Val
		}
	}
	t.Fatalf("map %q is not in the document (%d maps)", key, len(doc.Maps))
	return nil
}

// zoneShapeOf finds one zone's entry.
func zoneShapeOf(t *testing.T, shapes *MapShapes, uiMap uint32) *ZoneShape {
	t.Helper()
	key := strconv.FormatUint(uint64(uiMap), 10)
	for _, kv := range shapes.Zones {
		if kv.Key == key {
			return kv.Val
		}
	}
	t.Fatalf("UiMap %d is not in the map's zones (%d zones)", uiMap, len(shapes.Zones))
	return nil
}

// pointInRings is the even-odd rule the page uses: a point inside an odd number of rings is inside the zone,
// so a hole's centre is outside.
func pointInRings(rings [][][2]float64, x, y float64) bool {
	inside := false
	for _, ring := range rings {
		n := len(ring)
		for i := 0; i < n; i++ {
			x0, y0 := ring[i][0], ring[i][1]
			x1, y1 := ring[(i+1)%n][0], ring[(i+1)%n][1]
			if (y0 > y) != (y1 > y) {
				xi := x0 + (y-y0)*(x1-x0)/(y1-y0)
				if xi > x {
					inside = !inside
				}
			}
		}
	}
	return inside
}

// fillAgreement is bake_zone_shapes.py's fill_iou: the share of the zone's own cell centres that the rings
// contain.
func fillAgreement(rings [][][2]float64, cells []gridPt) float64 {
	if len(cells) == 0 {
		return 0
	}
	hit := 0
	for _, p := range cells {
		x := WorldEdge - (float64(p.r)+0.5)*CellYards
		y := WorldEdge - (float64(p.c)+0.5)*CellYards
		if pointInRings(rings, x, y) {
			hit++
		}
	}
	return float64(hit) / float64(len(cells))
}

// cellCentre is the world x and y of a cell's centre.
func cellCentre(p gridPt) (float64, float64) {
	return WorldEdge - (float64(p.r)+0.5)*CellYards, WorldEdge - (float64(p.c)+0.5)*CellYards
}

func TestShapesSquareRingAndRuns(t *testing.T) {
	areas := map[gridPt]uint32{}
	fillBlock(areas, 100, 200, 3, 3, 12)
	assigns := []db2.UiMapAssignment{rectAssign(1, 1429, 0, 12, Rect{})}
	doc := mustShapes(t, []*MapGrid{testGrid(0, areas)}, NewAreaMap(assigns, nil), assigns, ShapesOptions{NoSeaTrim: true})

	shapes := mapShapesOf(t, doc, "0")
	z := zoneShapeOf(t, shapes, 1429)
	if z.Cells != 9 || z.Points != 4 || len(z.Rings) != 1 || len(z.Rings[0]) != 4 {
		t.Fatalf("shape = %d cells, %d points, %d rings (%d points in the first)", z.Cells, z.Points, len(z.Rings), len(z.Rings[0]))
	}
	if z.Dropped != 0 || z.PartsDropped != 0 || z.City {
		t.Errorf("unexpected trim fields: %+v", z)
	}
	xN := round1(WorldEdge - 100*CellYards)
	xS := round1(WorldEdge - 103*CellYards)
	yW := round1(WorldEdge - 200*CellYards)
	yE := round1(WorldEdge - 203*CellYards)
	want := map[[2]float64]bool{{xN, yW}: true, {xN, yE}: true, {xS, yE}: true, {xS, yW}: true}
	for _, p := range z.Rings[0] {
		if !want[p] {
			t.Errorf("ring vertex %v is not a corner of the 3x3 block (%v %v %v %v)", p, xN, xS, yW, yE)
		}
	}
	area := ringArea(z.Rings[0])
	if math.Abs(area+9*CellYards*CellYards) > 1 {
		t.Errorf("ring area = %.2f, want %.2f", area, -9*CellYards*CellYards)
	}
	if area >= 0 {
		t.Errorf("ring area = %.2f: the trace's winding is negative (cells on the right)", area)
	}
	if z.Rings[0][0] == z.Rings[0][3] {
		t.Errorf("the ring repeats its first vertex; rings are closed implicitly")
	}

	// The hover raster: three rows, one run per block, all-zero rows omitted.
	if len(shapes.Rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(shapes.Rows))
	}
	wantRuns := map[string][]int32{
		"100": {0, 200, 1429, 3, 0, 821},
		"101": {0, 200, 1429, 3, 0, 821},
		"102": {0, 200, 1429, 3, 0, 821},
	}
	for _, kv := range shapes.Rows {
		w := wantRuns[kv.Key]
		if len(kv.Val) != len(w) {
			t.Fatalf("row %s runs = %v, want %v", kv.Key, kv.Val, w)
		}
		for i := range w {
			if kv.Val[i] != w[i] {
				t.Fatalf("row %s runs = %v, want %v", kv.Key, kv.Val, w)
			}
		}
		row, err := rleDecode(kv.Val, Cells)
		if err != nil {
			t.Fatalf("row %s: %v", kv.Key, err)
		}
		if row[200] != 1429 || row[199] != 0 || row[203] != 0 {
			t.Errorf("row %s decoded to %d/%d/%d at 199/200/203", kv.Key, row[199], row[200], row[203])
		}
	}
	if doc.Tol != DefaultShapeTolerance || doc.Grid != Cells || doc.Chunk != ShapesChunk {
		t.Errorf("header = tol %g grid %d chunk %g", doc.Tol, doc.Grid, doc.Chunk)
	}
}

func TestShapesDonutHasOuterAndInnerRings(t *testing.T) {
	areas := map[gridPt]uint32{}
	fillBlock(areas, 10, 10, 5, 5, 12)
	delete(areas, gridPt{12, 12})
	assigns := []db2.UiMapAssignment{rectAssign(1, 1429, 0, 12, Rect{})}
	doc := mustShapes(t, []*MapGrid{testGrid(0, areas)}, NewAreaMap(assigns, nil), assigns, ShapesOptions{NoSeaTrim: true})
	z := zoneShapeOf(t, mapShapesOf(t, doc, "0"), 1429)
	if z.Cells != 24 {
		t.Fatalf("cells = %d, want 24", z.Cells)
	}
	if len(z.Rings) != 2 {
		t.Fatalf("rings = %d, want the outer and the hole", len(z.Rings))
	}
	outer, inner := ringArea(z.Rings[0]), ringArea(z.Rings[1])
	if math.Abs(math.Abs(outer)-25*CellYards*CellYards) > 60 {
		t.Errorf("outer area = %.2f, want %.2f", outer, -25*CellYards*CellYards)
	}
	if math.Abs(math.Abs(inner)-CellYards*CellYards) > 5 {
		t.Errorf("hole area = %.2f, want %.2f", inner, CellYards*CellYards)
	}
	if !(outer < 0 && inner > 0) {
		t.Errorf("outer/hole areas = %.2f/%.2f, want a negative outer and a positive hole", outer, inner)
	}
	// Even-odd: a cell of the ring is inside, the hole's centre is not.
	x, y := cellCentre(gridPt{11, 11})
	if !pointInRings(z.Rings, x, y) {
		t.Errorf("cell (11, 11) centre is outside the rings")
	}
	hx, hy := cellCentre(gridPt{12, 12})
	if pointInRings(z.Rings, hx, hy) {
		t.Errorf("the hole's centre is inside the rings")
	}
	// Every cell the rings were traced from is inside them (the bake's fill_iou check).
	if got := fillAgreement(z.Rings, []gridPt{
		{10, 10}, {10, 11}, {10, 12}, {10, 13}, {10, 14},
		{11, 10}, {11, 11}, {11, 12}, {11, 13}, {11, 14},
		{12, 10}, {12, 11}, {12, 13}, {12, 14},
		{13, 10}, {13, 11}, {13, 12}, {13, 13}, {13, 14},
		{14, 10}, {14, 11}, {14, 12}, {14, 13}, {14, 14},
	}); got != 1 {
		t.Errorf("fill agreement = %.3f, want 1", got)
	}
}

func TestSimplifyTolerance(t *testing.T) {
	// Every interior vertex of this sawtooth is a real corner, so a zero tolerance must keep all of them.
	zigzag := [][2]float64{{0, 0}, {1, 1}, {2, 0}, {3, 1}, {4, 0}, {5, 1}, {6, 0}, {6, -6}, {0, -6}}
	if got := simplifyRing(zigzag, 0); len(got) != len(zigzag) {
		t.Errorf("tol 0 kept %d of %d vertices", len(got), len(zigzag))
	}
	if got := simplifyRing(zigzag, 2); len(got) >= len(zigzag) {
		t.Errorf("tol 2 yd kept %d of %d vertices", len(got), len(zigzag))
	}
	// A collinear vertex adds nothing at any tolerance and is dropped, which is the point of the pass.
	square := [][2]float64{{0, 0}, {5, 0}, {10, 0}, {10, -10}, {5, -10}, {0, -10}}
	if got := simplifyRing(square, 0); len(got) != 4 {
		t.Errorf("a square with collinear midpoints simplified to %d vertices, want 4", len(got))
	}
	// Too few points to simplify at all.
	short := [][2]float64{{0, 0}, {1, 1}, {2, 0}}
	if got := simplifyRing(short, 100); len(got) != 3 {
		t.Errorf("a 3-point ring came back with %d points", len(got))
	}
}

func TestRLEOneRunRow(t *testing.T) {
	row := make([]int32, Cells)
	for i := range row {
		row[i] = 1429
	}
	runs := rleEncode(row)
	if len(runs) != 2 || runs[0] != 1429 || runs[1] != Cells {
		t.Fatalf("runs = %v, want [1429 %d]", runs, Cells)
	}
	back, err := rleDecode(runs, Cells)
	if err != nil {
		t.Fatalf("rleDecode: %v", err)
	}
	for i := range row {
		if back[i] != row[i] {
			t.Fatalf("cell %d = %d, want %d", i, back[i], row[i])
		}
	}
	mixed := make([]int32, Cells)
	for i := 500; i < 524; i++ {
		mixed[i] = 3
	}
	mruns := rleEncode(mixed)
	if len(mruns) != 6 || mruns[1] != 500 || mruns[3] != 24 || mruns[5] != 500 {
		t.Fatalf("mixed runs = %v", mruns)
	}
	if _, err := rleDecode([]int32{1}, Cells); err == nil {
		t.Errorf("an odd run list decoded")
	}
	if _, err := rleDecode([]int32{1, Cells + 1}, Cells); err == nil {
		t.Errorf("an overflowing run decoded")
	}
	if _, err := rleDecode([]int32{1, 10}, Cells); err == nil {
		t.Errorf("a short run list decoded")
	}
}

// writeCityPNG writes a 64x64 picture with an opaque white square in [16,48) and a transparent border.
func writeCityPNG(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			if x >= 16 && x < 48 && y >= 16 && y < 48 {
				img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
			} else {
				img.SetRGBA(x, y, color.RGBA{0, 0, 0, 0})
			}
		}
	}
	path := filepath.Join(t.TempDir(), "1455.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return path
}

// writeLandSeaPNG writes a 128x128 picture: sea-coloured in its top-left 40x40 pixels (the map's north-west
// corner), land everywhere else.
func writeLandSeaPNG(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for y := 0; y < 128; y++ {
		for x := 0; x < 128; x++ {
			if x < 40 && y < 40 {
				img.SetRGBA(x, y, color.RGBA{16, 26, 32, 255})
			} else {
				img.SetRGBA(x, y, color.RGBA{200, 200, 200, 255})
			}
		}
	}
	path := filepath.Join(t.TempDir(), "world_0.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return path
}

// writeMobsJSON writes a spawn dump with no rows.
func writeMobsJSON(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mobs.json")
	if err := os.WriteFile(path, []byte("[]"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

func cityRect() Rect { return Rect{XN: 1000, XS: 904, Y0: 2000, Y1: 1904} }

func TestShapesCityFallsBackToItsRect(t *testing.T) {
	assigns := []db2.UiMapAssignment{rectAssign(1, 1455, 0, 153, cityRect())}
	doc := mustShapes(t, nil, NewAreaMap(assigns, nil), assigns, ShapesOptions{NoSeaTrim: true})
	z := zoneShapeOf(t, mapShapesOf(t, doc, "0"), 1455)
	if !z.City || z.Cell != CityCell || z.Shape != "rect" {
		t.Fatalf("city shape = %+v, want a rect at %g yd cells", z, CityCell)
	}
	if len(z.Rings) != 1 || len(z.Rings[0]) != 4 {
		t.Fatalf("rings = %d of %d points, want one 4-point ring", len(z.Rings), len(z.Rings[0]))
	}
	if area := ringArea(z.Rings[0]); math.Abs(math.Abs(area)-96*96) > 1 {
		t.Errorf("rect ring area = %.2f, want 9216", area)
	}
	if z.Cells != 32*32 {
		t.Errorf("cells = %d, want %d", z.Cells, 32*32)
	}
	if z.Points != 4 {
		t.Errorf("points = %d, want 4", z.Points)
	}
}

func TestShapesCityTracesItsPicture(t *testing.T) {
	assigns := []db2.UiMapAssignment{rectAssign(1, 1455, 0, 153, cityRect())}
	pngPath := writeCityPNG(t)
	doc := mustShapes(t, nil, NewAreaMap(assigns, nil), assigns, ShapesOptions{
		NoSeaTrim: true,
		CityPath:  func(uiMap uint32) string { return pngPath },
	})
	z := zoneShapeOf(t, mapShapesOf(t, doc, "0"), 1455)
	if z.Shape != "png" {
		t.Fatalf("shape = %q, want png", z.Shape)
	}
	if len(z.Rings) != 1 || len(z.Rings[0]) != 4 {
		t.Fatalf("rings = %d of %d points, want one 4-point ring", len(z.Rings), len(z.Rings[0]))
	}
	// The opaque half of the picture is 16 of the 32 cells each way: 48 x 48 yd, centred in the 96 yd rect.
	if area := ringArea(z.Rings[0]); math.Abs(math.Abs(area)-48*48) > 1 {
		t.Errorf("picture ring area = %.2f, want 2304", area)
	}
	if z.Cells != 16*16 {
		t.Errorf("cells = %d, want %d", z.Cells, 16*16)
	}
	lo, hi := 1000.0, 904.0
	centre := 0.0
	for _, p := range z.Rings[0] {
		if p[0] < lo {
			lo = p[0]
		}
		if p[0] > hi {
			hi = p[0]
		}
		centre += p[0]
	}
	centre /= float64(len(z.Rings[0]))
	if math.Abs(hi-976) > 0.2 || math.Abs(lo-928) > 0.2 || math.Abs(centre-952) > 0.2 {
		t.Errorf("picture ring x = %.1f..%.1f centre %.1f, want 976..928 centre 952", hi, lo, centre)
	}
}

func TestShapesSeaTrimDropsOpenSeaOnly(t *testing.T) {
	areas := map[gridPt]uint32{}
	fillBlock(areas, 500, 500, 11, 11, 5) // land, mid-map
	fillBlock(areas, 0, 0, 3, 3, 6)       // open sea, north-west corner
	assigns := []db2.UiMapAssignment{
		rectAssign(1, 1429, 0, 5, Rect{}),
		rectAssign(2, 1453, 0, 6, Rect{}),
	}
	world := writeLandSeaPNG(t)
	mobs := writeMobsJSON(t)
	doc := mustShapes(t, []*MapGrid{testGrid(0, areas)}, NewAreaMap(assigns, nil), assigns, ShapesOptions{
		WorldPath: func(uint32) string { return world },
		MobsPath:  func(uint32) string { return mobs },
	})
	if !doc.SeaTrim.Enabled {
		t.Fatalf("sea trim did not run: %+v", doc.SeaTrim)
	}
	if doc.SeaTrim.Dropped != 9 {
		t.Errorf("dropped = %d, want the 9 open-sea cells", doc.SeaTrim.Dropped)
	}
	shapes := mapShapesOf(t, doc, "0")
	if z := zoneShapeOf(t, shapes, 1429); z.Cells != 121 || z.Dropped != 0 || len(z.Rings) == 0 {
		t.Errorf("land zone = %d cells, %d dropped, %d rings", z.Cells, z.Dropped, len(z.Rings))
	}
	if z := zoneShapeOf(t, shapes, 1453); z.Cells != 0 || z.Dropped != 9 || len(z.Rings) != 0 {
		t.Errorf("sea zone = %d cells, %d dropped, %d rings", z.Cells, z.Dropped, len(z.Rings))
	}
	// The hover raster is the raw one: the trim changes rings, not the row runs.
	for _, kv := range shapes.Rows {
		if kv.Key != "0" {
			continue
		}
		row, err := rleDecode(kv.Val, Cells)
		if err != nil {
			t.Fatalf("row 0: %v", err)
		}
		if row[0] != 1453 || row[2] != 1453 || row[3] != 0 {
			t.Errorf("row 0 starts %d %d %d, want the raw 1453 1453 0", row[0], row[1], row[2])
		}
	}
}

func TestShapesSeaTrimOffWithoutAPicture(t *testing.T) {
	areas := map[gridPt]uint32{}
	fillBlock(areas, 0, 0, 3, 3, 6)
	assigns := []db2.UiMapAssignment{rectAssign(1, 1453, 0, 6, Rect{})}
	doc := mustShapes(t, []*MapGrid{testGrid(0, areas)}, NewAreaMap(assigns, nil), assigns, ShapesOptions{})
	if doc.SeaTrim.Enabled {
		t.Errorf("sea trim ran without a world picture")
	}
	if doc.SeaTrim.Note == "" {
		t.Errorf("sea_trim has no note saying why it is off")
	}
	if z := zoneShapeOf(t, mapShapesOf(t, doc, "0"), 1453); z.Cells != 9 {
		t.Errorf("cells = %d, want the untrimmed 9", z.Cells)
	}

	off := mustShapes(t, []*MapGrid{testGrid(0, areas)}, NewAreaMap(assigns, nil), assigns, ShapesOptions{NoSeaTrim: true})
	if off.SeaTrim.Enabled || !strings.Contains(off.SeaTrim.Note, "NoSeaTrim") {
		t.Errorf("NoSeaTrim block = %+v", off.SeaTrim)
	}
}

func TestShapesDropFarPartsKeepsTheNearestIslet(t *testing.T) {
	// A 4x4 body at (100,100), an islet with a one-cell channel between it and the body, and one forty cells
	// away.
	cells := make([]gridPt, 0, 32)
	for r := 100; r < 104; r++ {
		for c := 100; c < 104; c++ {
			cells = append(cells, gridPt{r, c})
		}
	}
	near := []gridPt{{100, 105}, {100, 106}, {101, 105}, {101, 106}}
	far := []gridPt{{140, 140}, {140, 141}, {141, 140}, {141, 141}}
	cells = append(append(cells, near...), far...)
	got := dropFarParts(cells, 2)
	kept := make(map[gridPt]bool, len(got))
	for _, p := range got {
		kept[p] = true
	}
	if !kept[gridPt{100, 105}] || !kept[gridPt{101, 106}] {
		t.Errorf("the islet next to the body was dropped")
	}
	if kept[gridPt{140, 140}] || kept[gridPt{141, 141}] {
		t.Errorf("the islet forty cells away was kept")
	}
	if len(got) != 16+4 {
		t.Errorf("kept %d cells, want 20", len(got))
	}
}

func TestShapesDocWritesCompactJSON(t *testing.T) {
	areas := map[gridPt]uint32{}
	fillBlock(areas, 1, 1, 2, 2, 12)
	assigns := []db2.UiMapAssignment{rectAssign(1, 1429, 0, 12, Rect{})}
	doc := mustShapes(t, []*MapGrid{testGrid(0, areas)}, NewAreaMap(assigns, nil), assigns, ShapesOptions{NoSeaTrim: true})
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	text := string(data)
	for _, want := range []string{`"source":`, `"chunk":533.3333`, `"grid":1024`, `"tol":18`, `"maps":{"0":{`, `"rows":{"1":`, `"zones":{"1429":`, `"sea_trim":{"enabled":false`} {
		if !strings.Contains(text, want) {
			t.Errorf("document lacks %s\n%s", want, text)
		}
	}
	if strings.Contains(text, ": ") || strings.Contains(text, "\n") {
		t.Errorf("document is not compact")
	}
	var back struct {
		Maps map[string]json.RawMessage `json:"maps"`
	}
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(back.Maps) != 1 || len(back.Maps["0"]) == 0 {
		t.Fatalf("round trip maps = %v", back.Maps)
	}
}

func TestBuildShapesRefusesABadGrid(t *testing.T) {
	if _, err := BuildShapes([]*MapGrid{{ID: 0, Cells: make([]uint32, 10)}}, NewAreaMap(nil, nil), nil, ShapesOptions{}); err == nil {
		t.Errorf("a grid with 10 cells was accepted")
	}
	if _, err := BuildShapes(nil, nil, nil, ShapesOptions{}); err == nil {
		t.Errorf("a nil AreaMap was accepted")
	}
}
