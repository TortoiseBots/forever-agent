package scene3d

import (
	"math"
	"testing"

	"github.com/pjerra/forever-agent/internal/minimap"
)

// The client stores a chunk id byte-reversed; the reader must reverse it back and keep the size little-endian.
func TestWalkChunksReversesIDs(t *testing.T) {
	b := chunkBytes("MVER", []byte{18, 0, 0, 0})
	b = append(b, chunkBytes("MCNK", []byte{1, 2, 3})...)
	var ids []string
	var sizes []int
	if err := walkChunks(b, func(id string, body []byte) error {
		ids = append(ids, id)
		sizes = append(sizes, len(body))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != "MVER" || ids[1] != "MCNK" || sizes[0] != 4 || sizes[1] != 3 {
		t.Fatalf("got ids %v sizes %v", ids, sizes)
	}
	// On disk MVER is "REVM"; a reader that did not reverse would never see MVER.
	if string(b[:4]) != "REVM" {
		t.Fatalf("fixture does not store the reversed id: %q", b[:4])
	}
	if err := walkChunks([]byte("MVER\x10\x00\x00\x00"), func(string, []byte) error { return nil }); err == nil {
		t.Fatal("a chunk past the end of the buffer was accepted")
	}
}

// Heights are the chunk's base height plus the MCVT delta, and the 8 x 8 centre grid comes from the interleaved
// second half of each row.
func TestParseMCNKHeightsAndHoles(t *testing.T) {
	var corners [81]float32
	var centres [64]float32
	corners[0], centres[0] = 1.5, 2.5
	body := mcnkBytes(3, 5, 17066.666, 16000, 100, 0, 0, 0, corners, centres)
	c, err := parseMCNK(body)
	if err != nil {
		t.Fatal(err)
	}
	if c.ix != 3 || c.iy != 5 {
		t.Fatalf("ix, iy = %d, %d", c.ix, c.iy)
	}
	if math.Abs(c.worldX-17066.666) > 1e-3 || math.Abs(c.worldY-16000) > 1e-3 || math.Abs(c.baseZ-100) > 1e-3 {
		t.Fatalf("position = (%v, %v, %v)", c.worldX, c.worldY, c.baseZ)
	}
	if c.heights[0] != 101.5 || c.centres[0] != 102.5 {
		t.Fatalf("heights[0] = %v, centres[0] = %v; want base+delta", c.heights[0], c.centres[0])
	}
	if c.holes != 0 {
		t.Fatalf("a chunk with no hole mask got %#x", c.holes)
	}

	// The old 4 x 4 mask covers a 2 x 2 block of the 8 x 8 cells: bit 5 is row 1, column 1, so cells 2..3 x 2..3.
	body = mcnkBytes(0, 0, 0, 0, 0, 0, 1<<5, 0, [81]float32{}, [64]float32{})
	c, err = parseMCNK(body)
	if err != nil {
		t.Fatal(err)
	}
	want := uint64(0)
	for r := 2; r <= 3; r++ {
		for col := 2; col <= 3; col++ {
			want |= 1 << uint(r*8+col)
		}
	}
	if c.holes != want {
		t.Fatalf("low-resolution holes %#x, want %#x", c.holes, want)
	}

	// Bit 0x10000 switches to the high-resolution 8-byte mask in the header union.
	body = mcnkBytes(0, 0, 0, 0, 0, 0x10000, 0xffff, 1<<17, [81]float32{}, [64]float32{})
	c, err = parseMCNK(body)
	if err != nil {
		t.Fatal(err)
	}
	if c.holes != 1<<17 {
		t.Fatalf("high-resolution holes %#x, want %#x", c.holes, uint64(1<<17))
	}

	// A chunk without MCVT cannot be placed, so it is an error, not a flat patch.
	body = make([]byte, 128)
	if _, err := parseMCNK(body); err == nil {
		t.Fatal("a chunk without MCVT was accepted")
	}
}

// A root ADT holds MCNK chunks only; the reader skips the rest.
func TestParseADT(t *testing.T) {
	corners, centres := flatGrid(0)
	grid := mcnkBytes(0, 0, 1600, -4266.666, -2.8, 0, 0, 0, corners, centres)
	chunks, err := parseADT(adtBytes(grid, grid))
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 2 || chunks[0].ix != 0 || chunks[1].iy != 0 {
		t.Fatalf("got %d chunks: %+v", len(chunks), chunks)
	}
	if _, err := parseADT(chunkBytes("MVER", []byte{18, 0, 0, 0})); err == nil {
		t.Fatal("an ADT with no MCNK was accepted")
	}
}

// The WDT's MAID is one 8-FileDataID entry per tile; file part 0 is the root ADT, 1 the placements and 7 the
// minimap texture. A tile outside the grid has no part rather than reading a neighbour's.
func TestParseWDT(t *testing.T) {
	maid := maidTable()
	setMAID(maid, [2]int{29, 40}, maidADT, 100)
	setMAID(maid, [2]int{29, 40}, maidObj0, 101)
	setMAID(maid, [2]int{29, 40}, maidMinimap, 102)
	setMAID(maid, [2]int{0, 0}, maidADT, 200)
	w, err := parseWDT(wdtBytes(maid, modfRecord(9, 1, [3]float64{1, 2, 3}, [3]float64{}, 0x8, 0, 0, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := w.tileFDID(minimap.Tile{Row: 29, Col: 40}, maidADT); got != 100 {
		t.Fatalf("root ADT %d", got)
	}
	if got := w.tileFDID(minimap.Tile{Row: 29, Col: 40}, maidObj0); got != 101 {
		t.Fatalf("obj0 %d", got)
	}
	if got := w.tileFDID(minimap.Tile{Row: 29, Col: 40}, maidMinimap); got != 102 {
		t.Fatalf("minimap %d", got)
	}
	if got := w.tileFDID(minimap.Tile{Row: 29, Col: 41}, maidADT); got != 0 {
		t.Fatalf("a tile with no entry got %d", got)
	}
	if got := w.tileFDID(minimap.Tile{Row: 64, Col: 0}, maidADT); got != 0 {
		t.Fatalf("a tile outside the grid got %d", got)
	}
	if len(w.modf) != 64 {
		t.Fatalf("MODF body %d bytes", len(w.modf))
	}
	// A MAID of the wrong size is a different format's, not something to read halfway.
	if _, err := parseWDT(wdtBytes(make([]byte, 100), nil)); err == nil {
		t.Fatal("a short MAID was accepted")
	}
}

// MDDF records are 36 bytes: scale sits at 32 and the flags at 34. Reading the flags from the scale word (an easy
// off-by-one) turns every second placement into a legacy path index.
func TestParseObj0RecordOffsets(t *testing.T) {
	mddf := mddfRecord(201774, 77, [3]float64{21723.906, 46.738, 15922.42}, [3]float64{18.5, 312.5, 4.5}, 1433.0/1024, 0x40)
	modf := modfRecord(109483, 5, [3]float64{0, 0, 0}, [3]float64{10, 20, 30}, 0x8, 3, 4, 1)
	pl, err := parseObj0(obj0Bytes(mddf, modf))
	if err != nil {
		t.Fatal(err)
	}
	if len(pl) != 2 {
		t.Fatalf("got %d placements", len(pl))
	}
	m, w := pl[0], pl[1]
	if m.kind != "m2" || m.fdid != 201774 || !m.hasFDID {
		t.Fatalf("MDDF %+v", m)
	}
	if math.Abs(m.scale-1.3994140625) > 1e-9 {
		t.Fatalf("MDDF scale %v, want 1433/1024", m.scale)
	}
	for i, want := range [3]float64{21723.906, 46.738, 15922.42} {
		if math.Abs(m.pos[i]-want) > 1e-3 {
			t.Fatalf("MDDF pos %v, want %v", m.pos, [3]float64{21723.906, 46.738, 15922.42})
		}
	}
	if w.kind != "wmo" || w.fdid != 109483 || !w.hasFDID || w.scale != 1 {
		t.Fatalf("MODF %+v", w)
	}
	if w.rot != [3]float64{10, 20, 30} {
		t.Fatalf("MODF rot %v", w.rot)
	}

	// A record without the FileDataID bit carries a legacy path index; it is reported, not guessed.
	mddf = mddfRecord(3, 1, [3]float64{}, [3]float64{}, 1, 0)
	if pl, err = parseObj0(obj0Bytes(mddf, nil)); err != nil || len(pl) != 1 || pl[0].hasFDID {
		t.Fatalf("legacy MDDF = %+v, %v", pl, err)
	}
	// MODF scale is 1 without flag 0x4, and the field is used with it.
	for _, tc := range []struct {
		flags uint16
		scale float64
		want  float64
	}{{0x8, 0.5, 1}, {0x8 | 0x4, 0.5, 0.5}, {0x8 | 0x4, 0, 1}} {
		pl, err := parseObj0(obj0Bytes(nil, modfRecord(1, 1, [3]float64{}, [3]float64{}, tc.flags, 0, 0, tc.scale)))
		if err != nil || len(pl) != 1 || pl[0].scale != tc.want {
			t.Fatalf("MODF flags %#x scale %v -> %+v, %v", tc.flags, tc.scale, pl, err)
		}
	}
	// A record count that does not divide the chunk is refused, not truncated silently.
	if _, err := parseObj0(obj0Bytes(make([]byte, 40), nil)); err == nil {
		t.Fatal("a 40-byte MDDF was accepted")
	}
}

// The global WMO's MODF is the same record layout as a tile's.
func TestGlobalPlacements(t *testing.T) {
	body := modfRecord(109483, 0xffffffff, [3]float64{}, [3]float64{}, 0x8, 0, 0, 1)
	pl, err := globalPlacements(body)
	if err != nil || len(pl) != 1 || pl[0].fdid != 109483 || pl[0].kind != "wmo" {
		t.Fatalf("global placements %+v, %v", pl, err)
	}
	if pl, err := globalPlacements(nil); err != nil || len(pl) != 0 {
		t.Fatalf("no MODF -> %+v, %v", pl, err)
	}
}

// The MCNK position the header names must be the tile's own corner: this is the check that catches a transposed
// MAID lookup (the wrong ADT for the requested tile).
func TestTerrainRejectsAChunkOutsideItsTile(t *testing.T) {
	corners, centres := flatGrid(0)
	grid := mcnkBytes(0, 0, 1600, -4266.666, 0, 0, 0, 0, corners, centres)
	chunks, err := parseADT(adtBytes(grid))
	if err != nil {
		t.Fatal(err)
	}
	// The tile (29, 40) spans x 1066.67..1600 and y -4800..-4266.67; its neighbour's chunk is a yard east.
	if _, err := terrainModel(minimap.Tile{Row: 29, Col: 40}, chunks, nil); err != nil {
		t.Fatalf("matching tile refused: %v", err)
	}
	if _, err := terrainModel(minimap.Tile{Row: 29, Col: 41}, chunks, nil); err == nil {
		t.Fatal("a chunk from the neighbouring tile was accepted")
	}
	// Duplicate chunk indices would draw the same ground twice.
	dup := append(append([]adtChunk(nil), chunks...), chunks[0])
	if _, err := terrainModel(minimap.Tile{Row: 29, Col: 40}, dup, nil); err == nil {
		t.Fatal("duplicate chunk indices were accepted")
	}
	if _, err := terrainModel(minimap.Tile{Row: 29, Col: 40}, nil, nil); err == nil {
		t.Fatal("an empty tile was accepted")
	}
}

// An instance WDT can name ADT tiles whose height field is entirely the empty one; those are placeholders left over
// from the world terrain, not ground to draw under the dungeon.
func TestFlatZeroTile(t *testing.T) {
	empty := []adtChunk{{}, {}}
	if !flatZeroTile(empty) {
		t.Fatal("an all-zero tile is not a placeholder")
	}
	raised := []adtChunk{{baseZ: 0.5}}
	if flatZeroTile(raised) {
		t.Fatal("a tile with a base height is a placeholder")
	}
	edge := []adtChunk{{}}
	edge[0].heights[80] = 0.01
	if flatZeroTile(edge) {
		t.Fatal("a tile with one raised vertex is a placeholder")
	}
	centre := []adtChunk{{}}
	centre[0].centres[63] = -0.01
	if flatZeroTile(centre) {
		t.Fatal("a tile with one raised centre is a placeholder")
	}
	if flatZeroTile(nil) {
		t.Fatal("no chunks is not a placeholder")
	}
}
