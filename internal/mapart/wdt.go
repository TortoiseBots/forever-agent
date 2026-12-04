package mapart

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// The WDT's terrain index. MAID holds 64 x 64 entries of eight FileDataIDs in MAID-index order (row*64+col, row
// counting south from the north edge): entry 0 is the tile's terrain file, entry 7 its minimap texture. MAIN holds
// 64 x 64 entries of two uint32, but its first slot is a flags word, not a FileDataID, so it cannot name the ADTs.
const (
	wdtTiles       = Tiles * Tiles
	wdtMAIDPerTile = 8
	wdtMAIDValues  = wdtTiles * wdtMAIDPerTile
	wdtMAIDBytes   = wdtMAIDValues * 4
	wdtMAINPerTile = 2
	wdtMAINValues  = wdtTiles * wdtMAINPerTile
	wdtMAIDTerrain = 0
	wdtMAIDMinimap = 7
)

// ErrNoMAID is the WDT that lists no ADT FileDataIDs at all: a pre-MAID format or a stripped file. The ADT names
// are not in the client's CASC root or any other table, and internal/casc has no filename lookup (no listfile), so
// there is no fallback to read such a map's terrain by.
var ErrNoMAID = errors.New("the WDT has no MAID chunk: the ADT FileDataIDs are only in MAID, and internal/casc has no filename lookup to fall back to")

// ParseWDT reads a WDT's MAID and MAIN chunks. FileDataID is recorded, not checked: the caller read the bytes.
//
// A MAID chunk is accepted only at exactly 64 x 64 x 8 uint32; any other size is refused with its byte count,
// because a short MAID would silently move every tile. Several MAID chunks are joined in file order, as the client
// joins them. MAIN is recorded raw when present and is never used for ADT ids.
func ParseWDT(fdid uint32, data []byte) (WDT, error) {
	w := WDT{FileDataID: fdid}
	var maid, main []byte
	sawMAID := false
	walkChunks(data, func(id string, body []byte) {
		switch id {
		case "MAID":
			sawMAID = true
			maid = append(maid, body...)
		case "MAIN":
			main = append(main, body...)
		}
	})
	if !sawMAID {
		return WDT{}, fmt.Errorf("WDT FileDataID %d: %w", fdid, ErrNoMAID)
	}
	if len(maid) != wdtMAIDBytes {
		return WDT{}, fmt.Errorf("WDT FileDataID %d: the MAID chunk holds %d bytes; 64 x 64 entries of eight FileDataIDs are %d",
			fdid, len(maid), wdtMAIDBytes)
	}
	w.MAID = make([]uint32, wdtMAIDValues)
	for i := range w.MAID {
		w.MAID[i] = binary.LittleEndian.Uint32(maid[i*4:])
	}
	if n := len(main) / 4; n > 0 {
		w.MAIN = make([]uint32, n)
		for i := range w.MAIN {
			w.MAIN[i] = binary.LittleEndian.Uint32(main[i*4:])
		}
	}
	return w, nil
}

// tilesOf is the WDT's tile list: every MAID entry with a terrain FileDataID, keyed by its MAID index. A tile with
// no terrain file (an all-zero MAID entry, as a map with a hole in its grid has) is not a tile.
func (w WDT) tilesOf() map[int]Tile {
	out := make(map[int]Tile, wdtTiles/8)
	for key := 0; key < wdtTiles && key*wdtMAIDPerTile+wdtMAIDPerTile <= len(w.MAID); key++ {
		at := key * wdtMAIDPerTile
		adt := w.MAID[at+wdtMAIDTerrain]
		if adt == 0 {
			continue
		}
		out[key] = Tile{
			Key:     key,
			Row:     key / Tiles,
			Col:     key % Tiles,
			ADT:     adt,
			Minimap: w.MAID[at+wdtMAIDMinimap],
		}
	}
	return out
}

// walkChunks calls f for every chunk of a WMO, WDT or ADT, in file order, and stops at a truncated tail.
func walkChunks(d []byte, f func(id string, data []byte)) {
	for len(d) >= 8 {
		id := string([]byte{d[3], d[2], d[1], d[0]})
		n := int(binary.LittleEndian.Uint32(d[4:]))
		if n < 0 || n > len(d)-8 {
			return
		}
		f(id, d[8:8+n])
		d = d[8+n:]
	}
}
