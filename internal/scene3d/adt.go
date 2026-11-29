package scene3d

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/pjerra/forever-agent/internal/minimap"
)

// The client's map files are the same ones the minimap code reads: a WDT names a map's terrain tiles in its MAID
// chunk, each tile's terrain, object placements and minimap texture are three more FileDataIDs of that entry, and a
// map with no terrain (an indoor dungeon) carries one WDT-level WMO. The grid is 64 x 64 tiles of 533.33 yards;
// row runs along world x (north), column along world y (west), both counting away from the grid's north-west edge.
const (
	// andtPerTile is the size of one MAID entry: the root ADT, seven split-file parts, and the minimap texture.
	maidPerTile = 8
	maidGrid    = 64
	// The entries this package reads: the root terrain ADT, the object placements (_obj0), and the minimap picture.
	maidADT     = 0
	maidObj0    = 1
	maidMinimap = 7
	// maidSize is the MAID body of a 64 x 64 map: eight FileDataIDs per tile.
	maidSize = maidGrid * maidGrid * maidPerTile * 4

	// chunkYards is one MCNK inside a tile; chunkUnit is the step between two height-grid vertices.
	chunkYards = minimap.TileSize / 16
	chunkUnit  = chunkYards / 8
	// clientMid is the client's ADT coordinate origin: 32 tiles from the grid edge to (0, 0).
	clientMid = 32 * minimap.TileSize
)

// wdtFile is the part of a WDT this package reads: the MAID tile table and the WDT-level (global) WMO placements.
type wdtFile struct {
	// maid is the 64 x 64 x 8 FileDataID table; nil when the WDT has no MAID chunk (an older client's map).
	maid []byte
	// modf is the WDT's MODF body, the placements of the map's global WMO (a dungeon's shell).
	modf []byte
}

func parseWDT(b []byte) (wdtFile, error) {
	var w wdtFile
	err := walkChunks(b, func(id string, body []byte) error {
		switch id {
		case "MAID":
			if len(body) != maidSize {
				return fmt.Errorf("WDT MAID is %d bytes; 64 x 64 tiles of eight FileDataIDs are %d", len(body), maidSize)
			}
			w.maid = body
		case "MODF":
			w.modf = body
		}
		return nil
	})
	if err != nil {
		return wdtFile{}, fmt.Errorf("WDT: %w", err)
	}
	return w, nil
}

// tileFDID returns the FileDataID of one part of a tile, or 0 when the tile has no such part or the WDT has no MAID.
func (w wdtFile) tileFDID(t minimap.Tile, part int) uint32 {
	if len(w.maid) == 0 || t.Row < 0 || t.Row >= maidGrid || t.Col < 0 || t.Col >= maidGrid {
		return 0
	}
	at := (t.Row*maidGrid + t.Col) * maidPerTile * 4
	return binary.LittleEndian.Uint32(w.maid[at+part*4:])
}

// allTiles returns every tile the WDT names a root ADT for, row-major. An instance's outdoor part is such a map; a
// dungeon with only a WDT-level WMO names none.
func (w wdtFile) allTiles() []minimap.Tile {
	var tiles []minimap.Tile
	for row := range maidGrid {
		for col := range maidGrid {
			if w.tileFDID(minimap.Tile{Row: row, Col: col}, maidADT) != 0 {
				tiles = append(tiles, minimap.Tile{Row: row, Col: col})
			}
		}
	}
	return tiles
}

// flatZeroTile reports a placeholder ADT: the instance WDTs of this build carry tiles whose every chunk is the
// empty height field (base height 0, no MCNR heights), left behind by the instance's world terrain. Drawing them
// would put a sea-level plane under a dungeon that stands hundreds of yards above it.
func flatZeroTile(chunks []adtChunk) bool {
	if len(chunks) == 0 {
		return false
	}
	for _, c := range chunks {
		if c.baseZ != 0 {
			return false
		}
		for _, h := range c.heights {
			if h != 0 {
				return false
			}
		}
		for _, h := range c.centres {
			if h != 0 {
				return false
			}
		}
	}
	return true
}

// adtChunk is one MCNK of a root ADT: its 9 x 9 outer height grid, its 8 x 8 cell-centre heights, the cells the
// client draws as holes, and where it sits in the world.
type adtChunk struct {
	ix, iy int
	// worldX and worldY are the north and west edges of the chunk in game coordinates.
	worldX, worldY float64
	baseZ          float64
	heights        [81]float64 // V9, row-major: row runs south (world x down), column runs east (world y down)
	centres        [64]float64 // V8, row-major
	holes          uint64      // bit row*8+col is a hole; the client only renders holes on this 8 x 8 cell grid
}

// parseADT reads the MCNK chunks of a root ADT. The texture and placement parts live in their own files and are not
// read here.
func parseADT(b []byte) ([]adtChunk, error) {
	var chunks []adtChunk
	err := walkChunks(b, func(id string, body []byte) error {
		if id != "MCNK" {
			return nil
		}
		c, err := parseMCNK(body)
		if err != nil {
			return err
		}
		chunks = append(chunks, c)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("ADT: %w", err)
	}
	if len(chunks) == 0 {
		return nil, errors.New("ADT has no MCNK chunk")
	}
	return chunks, nil
}

// parseMCNK reads one MCNK body. The 128-byte header holds the chunk's position and its hole mask; MCVT, in a
// sub-chunk that this client stores right after the header, holds 145 heights relative to the header's base height.
func parseMCNK(body []byte) (adtChunk, error) {
	const headerSize = 128
	if len(body) < headerSize {
		return adtChunk{}, errShortChunk("MCNK", len(body), headerSize)
	}
	le := binary.LittleEndian
	var c adtChunk
	flags := le.Uint32(body[0:])
	c.ix, c.iy = int(le.Uint32(body[4:])), int(le.Uint32(body[8:]))
	// The header names the axes the way the client's older files did: zpos is world x, xpos is world y, ypos is the
	// base height every MCVT entry is relative to.
	c.worldX = float64(math.Float32frombits(le.Uint32(body[104:])))
	c.worldY = float64(math.Float32frombits(le.Uint32(body[108:])))
	c.baseZ = float64(math.Float32frombits(le.Uint32(body[112:])))
	if flags&0x10000 != 0 {
		// A high-resolution hole mask (8 x 8 cells) lives in the bytes that older files used for the MCVT/MCNR offsets.
		c.holes = le.Uint64(body[20:])
	} else if low := le.Uint16(body[60:]); low != 0 {
		// The old mask is 4 x 4: one bit covers a 2 x 2 block of the 8 x 8 cells.
		for r := range 4 {
			for col := range 4 {
				if low&(1<<(r*4+col)) == 0 {
					continue
				}
				for dr := range 2 {
					for dc := range 2 {
						c.holes |= 1 << uint((r*2+dr)*8+(col*2+dc))
					}
				}
			}
		}
	}
	mcvt, ok := findSubChunk(body, "MCVT")
	if !ok || len(mcvt) < 145*4 {
		return adtChunk{}, fmt.Errorf("MCNK %d,%d has no 145-float MCVT (%d bytes)", c.ix, c.iy, len(mcvt))
	}
	for y := range 9 {
		for x := range 9 {
			c.heights[y*9+x] = c.baseZ + f32(mcvt[(y*17+x)*4:])
		}
	}
	for y := range 8 {
		for x := range 8 {
			c.centres[y*8+x] = c.baseZ + f32(mcvt[(y*17+9+x)*4:])
		}
	}
	return c, nil
}

// rawPlacement is one MDDF or MODF record before the conversion into the scene frame.
type rawPlacement struct {
	kind    string // "wmo" or "m2"
	fdid    uint32
	hasFDID bool
	pos     [3]float64 // client frame: x and z horizontal, y height
	rot     [3]float64 // degrees
	scale   float64
}

// parseObj0 reads the M2 (MDDF) and WMO (MODF) placements of a tile's _obj0 ADT. A record that names a file by its
// legacy path index instead of a FileDataID is returned with hasFDID false: this client writes FileDataIDs, and a
// path index cannot be resolved without the client's listfile.
func parseObj0(b []byte) ([]rawPlacement, error) {
	var out []rawPlacement
	err := walkChunks(b, func(id string, body []byte) error {
		switch id {
		case "MDDF":
			if len(body)%36 != 0 {
				return fmt.Errorf("MDDF is %d bytes; MDDF records are 36", len(body))
			}
			for i := range len(body) / 36 {
				e := body[i*36:]
				flags := binary.LittleEndian.Uint16(e[34:])
				p := rawPlacement{kind: "m2", fdid: binary.LittleEndian.Uint32(e), hasFDID: flags&0x40 != 0,
					scale: float64(binary.LittleEndian.Uint16(e[32:])) / 1024}
				if p.scale <= 0 {
					p.scale = 1
				}
				p.pos = [3]float64{f32(e[8:]), f32(e[12:]), f32(e[16:])}
				p.rot = [3]float64{f32(e[20:]), f32(e[24:]), f32(e[28:])}
				out = append(out, p)
			}
		case "MODF":
			if len(body)%64 != 0 {
				return fmt.Errorf("MODF is %d bytes; MODF records are 64", len(body))
			}
			for i := range len(body) / 64 {
				e := body[i*64:]
				flags := binary.LittleEndian.Uint16(e[56:])
				p := rawPlacement{kind: "wmo", fdid: binary.LittleEndian.Uint32(e), hasFDID: flags&0x8 != 0, scale: 1}
				if flags&0x4 != 0 {
					p.scale = float64(binary.LittleEndian.Uint16(e[62:])) / 1024
				}
				if p.scale <= 0 {
					p.scale = 1
				}
				p.pos = [3]float64{f32(e[8:]), f32(e[12:]), f32(e[16:])}
				p.rot = [3]float64{f32(e[20:]), f32(e[24:]), f32(e[28:])}
				out = append(out, p)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("_obj0: %w", err)
	}
	return out, nil
}

// globalPlacements converts the WDT's MODF records: the shell of a map with no terrain (a dungeon).
func globalPlacements(modf []byte) ([]rawPlacement, error) {
	if len(modf) == 0 {
		return nil, nil
	}
	return parseObj0(fakeChunk("MODF", modf))
}

// fakeChunk wraps a chunk body into a one-chunk buffer, so the record parsers can be shared with a chunk read
// elsewhere.
func fakeChunk(id string, body []byte) []byte {
	out := make([]byte, 8+len(body))
	out[0], out[1], out[2], out[3] = id[3], id[2], id[1], id[0]
	binary.LittleEndian.PutUint32(out[4:], uint32(len(body)))
	copy(out[8:], body)
	return out
}

// f32 reads a little-endian float32 at the start of b.
func f32(b []byte) float64 { return float64(math.Float32frombits(binary.LittleEndian.Uint32(b))) }
