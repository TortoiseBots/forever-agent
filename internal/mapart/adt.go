package mapart

import (
	"encoding/binary"
	"fmt"
)

// The ADT's area cells: every MCNK chunk of a terrain file carries one 16 x 16 cell of the tile. In this client's
// MCNK header (the 0x80-byte Legion-and-later layout) IndexX is at 0x04, IndexY at 0x08 and areaid at 0x34, all
// uint32; a chunk shorter than that header is not an area cell and is skipped.
const (
	adtMCNKHeaderBytes = 0x40
	adtMCNKIndexX      = 0x04
	adtMCNKIndexY      = 0x08
	adtMCNKAreaID      = 0x34
)

// ParseADT reads an ADT's MCNK area cells, in file order. A file with no MCNK is refused rather than read as an
// empty tile: the WDT pointed here, so a file without cells is a wrong or truncated ADT. The count is not fixed at
// 256 — a split or re-cut ADT may carry another number — but every index must fall inside the tile's 16 x 16 grid
// (BuildGrid asserts that when it places them).
func ParseADT(data []byte) ([]MCNK, error) {
	var out []MCNK
	// One record per cell: a chunk list that names a cell twice keeps the first, and refuses the file when the
	// two records disagree, because no placement can honour both.
	seen := make(map[uint64]uint32, 256)
	var conflict error
	walkChunks(data, func(id string, body []byte) {
		if id != "MCNK" || len(body) < adtMCNKHeaderBytes || conflict != nil {
			return
		}
		m := MCNK{
			IndexX: binary.LittleEndian.Uint32(body[adtMCNKIndexX:]),
			IndexY: binary.LittleEndian.Uint32(body[adtMCNKIndexY:]),
			AreaID: binary.LittleEndian.Uint32(body[adtMCNKAreaID:]),
		}
		if m.IndexX >= CellsPerTile || m.IndexY >= CellsPerTile {
			conflict = fmt.Errorf("cell index (%d, %d) is outside the tile's %d x %d grid",
				m.IndexX, m.IndexY, CellsPerTile, CellsPerTile)
			return
		}
		key := uint64(m.IndexX)<<32 | uint64(m.IndexY)
		if area, ok := seen[key]; ok {
			if area != m.AreaID {
				conflict = fmt.Errorf("cell (%d, %d) is named twice, with area %d and area %d",
					m.IndexX, m.IndexY, area, m.AreaID)
			}
			return
		}
		seen[key] = m.AreaID
		out = append(out, m)
	})
	if conflict != nil {
		return nil, conflict
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the ADT has no MCNK area cell (0 chunks of at least %#x header bytes)", adtMCNKHeaderBytes)
	}
	return out, nil
}

// place maps an MCNK of tile (tileRow, tileCol) to its continent cell: a cell's row is the tile's row times 16
// plus IndexY, its column the tile's column times 16 plus IndexX. IndexY therefore counts south inside a tile and
// IndexX counts east — the opposite of what their names suggest. The H-02 probe on map 0 proved it: over 212 tiles
// and 54,272 MCNK cells, this formula put 15,382 of 15,382 cells of areas that UiMapAssignment places on map 0
// into the cell whose AzerothGPS raster id is that area's UiMap (15,382/15,382 = 100.00%); with IndexX as the row
// it was 13,156/15,382 (85.53%), and with either axis flipped 0-30%. Anchors: Elwynn 12 -> UiMap 1429 (1,762
// cells, rows 752..811, cols 480..563), Westfall 40 -> 1436 (725 cells, rows 800..854, cols 451..501), Redridge
// 44 -> 1433 (812 cells, rows 769..815, cols 564..627).
func place(tileRow, tileCol int, m MCNK) (row, col int) {
	return tileRow*CellsPerTile + int(m.IndexY), tileCol*CellsPerTile + int(m.IndexX)
}

// BuildGrid assembles a map's area raster from its WDT and the MCNKs of the ADTs it lists. Tiles holds every MAID
// entry with a terrain file; a listed tile whose ADT was not read (an empty adts entry) is a hole in the raster,
// not an error. A tile's cells must lie inside its 16 x 16 grid, and two MCNKs of one tile must not claim one cell
// with different areas: either would mean the placement formula or the file is wrong.
func BuildGrid(id uint32, wdt WDT, adts map[int][]MCNK) (*MapGrid, error) {
	g, err := newGrid(id, wdt)
	if err != nil {
		return nil, err
	}
	for key := range g.Tiles {
		if len(adts[key]) == 0 {
			continue
		}
		if err := g.addTile(key, adts[key]); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// newGrid is the empty raster of one map: every MAID entry with a terrain file, every cell unset. A bake that reads
// its ADTs one at a time places each tile with addTile and never holds the whole set.
func newGrid(id uint32, wdt WDT) (*MapGrid, error) {
	g := &MapGrid{
		ID:    id,
		WDT:   wdt.FileDataID,
		Tiles: wdt.tilesOf(),
		Cells: make([]uint32, Cells*Cells),
	}
	if len(g.Tiles) == 0 {
		return nil, fmt.Errorf("map %d: the WDT lists no terrain tile (no MAID entry has a terrain FileDataID)", id)
	}
	return g, nil
}

// addTile places one tile's cells into the raster. A MCNK outside the tile's 16 x 16 grid, or two MCNKs claiming
// one cell with different areas, means the placement formula or the file is wrong.
func (g *MapGrid) addTile(key int, mcnks []MCNK) error {
	tile, ok := g.Tiles[key]
	if !ok {
		return fmt.Errorf("map %d: tile %d is not in the WDT", g.ID, key)
	}
	for _, m := range mcnks {
		if m.IndexX >= CellsPerTile || m.IndexY >= CellsPerTile {
			return fmt.Errorf("map %d tile %d (row %d col %d): MCNK index (%d, %d) is outside the tile's %d x %d grid",
				g.ID, key, tile.Row, tile.Col, m.IndexX, m.IndexY, CellsPerTile, CellsPerTile)
		}
		r, c := place(tile.Row, tile.Col, m)
		at := r*Cells + c
		if old := g.Cells[at]; old != 0 && old != m.AreaID {
			return fmt.Errorf("map %d tile %d: MCNK cell (%d, %d) holds area %d and area %d", g.ID, key, r, c, old, m.AreaID)
		}
		g.Cells[at] = m.AreaID
	}
	return nil
}
