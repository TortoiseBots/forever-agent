package mapart

// The client's terrain grid: a continent is 64 x 64 ADT tiles of 533.33 yards, each tile 16 x 16 area cells of
// 33.33 yards, for 1024 x 1024 cells overall. Cell (0, 0) is the north-west corner of the map: row counts south
// from the north edge (world x), column counts east from the west edge (world y), as the client's tile names and
// UiMapAssignment's yard coordinates both do.
const (
	// Tiles is the side of a continent in ADT tiles.
	Tiles = 64
	// CellsPerTile is the side of one ADT in MCNK cells (a tile's MCNK IndexX/IndexY run 0..15).
	CellsPerTile = 16
	// Cells is the side of a continent in MCNK cells.
	Cells = Tiles * CellsPerTile
	// TileYards is the side of one ADT tile in yards.
	TileYards = 533.33333333
	// CellYards is the side of one MCNK cell in yards (33.33: TileYards / CellsPerTile).
	CellYards = TileYards / CellsPerTile
	// WorldEdge is the world coordinate of the map's north and west edges in yards (32 tiles from the centre).
	WorldEdge = 32 * TileYards
)

// Rect is a cell's world rectangle in yards. XN is the north edge (the larger world x), XS the south edge, Y0 the
// west edge (the larger world y, where the client's Y grows west) and Y1 the east edge.
type Rect struct {
	XN, XS, Y0, Y1 float64
}

// Tile is one ADT tile of a WDT's MAID: its index (row*Tiles+col), its grid position, and the FileDataIDs of the
// terrain file and the minimap texture (0 for either when the client has none).
type Tile struct {
	Key     int // MAID index = row*64 + col
	Row     int // 0..63, counted south from the north edge
	Col     int // 0..63, counted east from the west edge
	ADT     uint32
	Minimap uint32
}

// WDT is a map's terrain index: the MAID chunk's 64 x 64 entries of eight FileDataIDs, raw in file order, and the
// MAIN chunk's 64 x 64 entries of two uint32 (its first slot a flags word, not a FileDataID).
type WDT struct {
	FileDataID uint32
	MAID       []uint32 // 64*64*8, raw little-endian values
	MAIN       []uint32 // 64*64*2, raw values (flags in entry 0's slot)
}

// MCNK is one area cell of an ADT: the chunk header's IndexX, IndexY and areaid.
type MCNK struct {
	IndexX uint32
	IndexY uint32
	AreaID uint32
}

// MapGrid is a map's 1024 x 1024 area raster: every tile of its WDT, and one area id per cell (0 = no area).
type MapGrid struct {
	ID    uint32
	WDT   uint32
	Tiles map[int]Tile // key -> tile
	Cells []uint32     // 1024*1024, row*1024+col, 0 = no area
}

// AreaAt is the area id of cell (row, col), 0 outside the grid or for a cell no ADT covered.
func (g *MapGrid) AreaAt(row, col int) uint32 {
	if g == nil || row < 0 || row >= Cells || col < 0 || col >= Cells || len(g.Cells) != Cells*Cells {
		return 0
	}
	return g.Cells[row*Cells+col]
}

// CellRect is cell (row, col)'s world rectangle in yards. It is the cell's nominal square: the client's MCNK
// heights sit on that square's posts, so the rectangle is what a point-in-cell test and a raster share.
func (g *MapGrid) CellRect(row, col int) Rect {
	xn := WorldEdge - float64(row)*CellYards
	y0 := WorldEdge - float64(col)*CellYards
	return Rect{XN: xn, XS: xn - CellYards, Y0: y0, Y1: y0 - CellYards}
}
