package mapart

import (
	"encoding/binary"
	"math"
	"strings"
	"testing"
)

// One cell, one record: a duplicate MCNK that agrees is kept once, and one that disagrees is refused, because no
// placement can honour both.
func TestParseADTKeepsOneRecordPerCell(t *testing.T) {
	data := append(chunk("MVER", []byte{18, 0, 0, 0}), mcnk(3, 4, 12)...)
	data = append(data, mcnk(3, 4, 12)...) // the same cell again, same area
	got, err := ParseADT(data)
	if err != nil {
		t.Fatalf("ParseADT: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ParseADT kept %d records for one cell, want 1", len(got))
	}
	data = append(data, mcnk(3, 4, 13)...) // the same cell, a different area
	if _, err := ParseADT(data); err == nil || !strings.Contains(err.Error(), "named twice") {
		t.Fatalf("ParseADT with a conflicting duplicate = %v, want a refusal", err)
	}
}

// mcnk builds an ADT MCNK chunk: the 0x80-byte header of this client's layout, with IndexX at 0x04, IndexY at
// 0x08 and areaid at 0x34.
func mcnk(ix, iy, area uint32) []byte {
	body := make([]byte, 0x80)
	binary.LittleEndian.PutUint32(body[0x04:], ix)
	binary.LittleEndian.PutUint32(body[0x08:], iy)
	binary.LittleEndian.PutUint32(body[0x34:], area)
	return chunk("MCNK", body)
}

func TestParseADTReadsEveryMCNK(t *testing.T) {
	// The 2x2 cells are out of file order and every area id differs, so a parser that swapped IndexX and IndexY
	// (or read another offset) cannot pass.
	want := []MCNK{
		{IndexX: 0, IndexY: 1, AreaID: 11},
		{IndexX: 1, IndexY: 0, AreaID: 22},
		{IndexX: 1, IndexY: 1, AreaID: 33},
		{IndexX: 0, IndexY: 0, AreaID: 44},
	}
	data := chunk("MVER", []byte{18, 0, 0, 0})
	for _, m := range want {
		data = append(data, mcnk(m.IndexX, m.IndexY, m.AreaID)...)
	}
	got, err := ParseADT(data)
	if err != nil {
		t.Fatalf("ParseADT: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("ParseADT returned %d MCNKs, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("MCNK %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestParseADTRefusesAFileWithoutMCNK(t *testing.T) {
	_, err := ParseADT(chunk("MVER", []byte{18, 0, 0, 0}))
	if err == nil {
		t.Fatalf("an ADT without MCNK was accepted")
	}
	if !strings.Contains(err.Error(), "no MCNK") {
		t.Errorf("error %q does not say the file has no MCNK", err)
	}
	// A chunk shorter than the header is not an area cell either.
	if _, err := ParseADT(chunk("MCNK", make([]byte, 0x20))); err == nil {
		t.Errorf("a 0x20-byte MCNK body was accepted as an area cell")
	}
}

func TestBuildGridPlacesCells(t *testing.T) {
	// Two rows by two columns of tiles, each with its full 16 x 16 cells. Every cell's area is distinct, so a
	// placement that transposes IndexX and IndexY inside the tile, or moves a tile, changes the raster.
	tiles := []Tile{
		{Key: 0, Row: 0, Col: 0, ADT: 101},
		{Key: 1, Row: 0, Col: 1, ADT: 102},
		{Key: 64, Row: 1, Col: 0, ADT: 103},
		{Key: 65, Row: 1, Col: 1, ADT: 104},
	}
	maid := make([]uint32, wdtMAIDValues)
	for _, tl := range tiles {
		maid[tl.Key*wdtMAIDPerTile] = tl.ADT
	}
	adts := map[int][]MCNK{}
	for _, tl := range tiles {
		for ix := 0; ix < CellsPerTile; ix++ {
			for iy := 0; iy < CellsPerTile; iy++ {
				adts[tl.Key] = append(adts[tl.Key], MCNK{
					IndexX: uint32(ix),
					IndexY: uint32(iy),
					AreaID: uint32(tl.Key*1000 + ix*16 + iy),
				})
			}
		}
	}
	g, err := BuildGrid(0, WDT{FileDataID: 775971, MAID: maid}, adts)
	if err != nil {
		t.Fatalf("BuildGrid: %v", err)
	}
	if g.ID != 0 || g.WDT != 775971 {
		t.Errorf("grid = map %d WDT %d, want map 0 WDT 775971", g.ID, g.WDT)
	}
	if len(g.Tiles) != len(tiles) {
		t.Errorf("grid has %d tiles, want %d", len(g.Tiles), len(tiles))
	}
	if len(g.Cells) != Cells*Cells {
		t.Fatalf("len(Cells) = %d, want %d", len(g.Cells), Cells*Cells)
	}
	for _, tl := range tiles {
		for ix := 0; ix < CellsPerTile; ix++ {
			for iy := 0; iy < CellsPerTile; iy++ {
				row, col := tl.Row*CellsPerTile+iy, tl.Col*CellsPerTile+ix
				want := uint32(tl.Key*1000 + ix*16 + iy)
				if got := g.AreaAt(row, col); got != want {
					t.Fatalf("tile %d cell (%d, %d) = %d, want %d (MCNK IndexX %d IndexY %d)", tl.Key, row, col, got, want, ix, iy)
				}
			}
		}
	}
	// A cell no tile covers stays 0, and an out-of-grid lookup is 0 rather than a panic.
	if got := g.AreaAt(32, 32); got != 0 {
		t.Errorf("AreaAt(32, 32) = %d, want 0", got)
	}
	if got := g.AreaAt(-1, -1); got != 0 {
		t.Errorf("AreaAt(-1, -1) = %d, want 0", got)
	}
}

func TestBuildGridOmitsEmptyADT(t *testing.T) {
	maid := make([]uint32, wdtMAIDValues)
	maid[0] = 101
	maid[1] = 102
	g, err := BuildGrid(0, WDT{FileDataID: 5, MAID: maid}, map[int][]MCNK{0: {{IndexX: 0, IndexY: 0, AreaID: 7}}})
	if err != nil {
		t.Fatalf("BuildGrid with one unread ADT: %v", err)
	}
	if got := g.AreaAt(0, 0); got != 7 {
		t.Errorf("AreaAt(0, 0) = %d, want 7", got)
	}
	if got := g.AreaAt(0, 16); got != 0 {
		t.Errorf("the unread tile's first cell = %d, want 0", got)
	}
}

func TestBuildGridRefusesBadPlacement(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mcnks  []MCNK
		substr string
	}{
		{"index outside the tile", []MCNK{{IndexX: 16, IndexY: 0, AreaID: 1}}, "outside the tile"},
		{"IndexY outside the tile", []MCNK{{IndexX: 0, IndexY: 16, AreaID: 1}}, "outside the tile"},
		{"two areas on one cell", []MCNK{{IndexX: 3, IndexY: 4, AreaID: 1}, {IndexX: 3, IndexY: 4, AreaID: 2}}, "holds area"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			maid := make([]uint32, wdtMAIDValues)
			maid[0] = 101
			_, err := BuildGrid(0, WDT{FileDataID: 5, MAID: maid}, map[int][]MCNK{0: tc.mcnks})
			if err == nil {
				t.Fatalf("BuildGrid accepted %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.substr) {
				t.Errorf("error %q does not mention %q", err, tc.substr)
			}
		})
	}
	// The same area twice in one cell is the same claim, not a conflict.
	maid := make([]uint32, wdtMAIDValues)
	maid[0] = 101
	if _, err := BuildGrid(0, WDT{FileDataID: 5, MAID: maid},
		map[int][]MCNK{0: {{IndexX: 1, IndexY: 2, AreaID: 9}, {IndexX: 1, IndexY: 2, AreaID: 9}}}); err != nil {
		t.Errorf("BuildGrid refused a repeated identical cell: %v", err)
	}
	// A WDT with no tile at all cannot make a grid.
	if _, err := BuildGrid(0, WDT{FileDataID: 5, MAID: make([]uint32, wdtMAIDValues)}, nil); err == nil {
		t.Errorf("BuildGrid accepted a WDT without terrain tiles")
	}
}

func TestCellRectEdges(t *testing.T) {
	g := &MapGrid{}
	const eps = 1e-6
	check := func(name string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > eps {
			t.Errorf("%s = %.9f, want %.9f", name, got, want)
		}
	}
	r := g.CellRect(0, 0)
	check("cell (0,0) north", r.XN, WorldEdge)
	check("cell (0,0) south", r.XS, WorldEdge-CellYards)
	check("cell (0,0) west", r.Y0, WorldEdge)
	check("cell (0,0) east", r.Y1, WorldEdge-CellYards)
	// The last cell's south-east edges are the map's opposite corner.
	r = g.CellRect(Cells-1, Cells-1)
	check("last cell south", r.XS, WorldEdge-float64(Cells)*CellYards)
	check("last cell east", r.Y1, WorldEdge-float64(Cells)*CellYards)
	// Row counts south and column east: cell (31, 32) starts 31 cells below and 32 cells right of the corner.
	r = g.CellRect(31, 32)
	check("cell (31,32) north", r.XN, WorldEdge-31*CellYards)
	check("cell (31,32) west", r.Y0, WorldEdge-32*CellYards)
}

func FuzzParseADT(f *testing.F) {
	f.Add(append(chunk("MVER", []byte{18, 0, 0, 0}), mcnk(0, 1, 42)...))
	f.Add(chunk("MCNK", make([]byte, 0x80)))
	f.Add(chunk("MCNK", make([]byte, 0x10)))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseADT(data)
	})
}
