package db2

import (
	"encoding/binary"
	"strings"
	"testing"
)

// worldMapOverlayTestFields is the WorldMapOverlay layout as the test files store it: 13 plain 32-bit columns.
func worldMapOverlayTestFields() []tField {
	fs := make([]tField, worldMapOverlayFields)
	for i := range fs {
		fs[i] = tField{bitOffset: 32 * i, bitSize: 32}
	}
	return fs
}

// worldMapOverlayTileTestFields is the WorldMapOverlayTile layout as the test files store it: 4 plain 32-bit
// columns; the fifth meta field, UiMapArtID, is the parent lookup.
func worldMapOverlayTileTestFields() []tField {
	fs := make([]tField, worldMapOverlayTileFields)
	for i := range fs {
		fs[i] = tField{bitOffset: 32 * i, bitSize: 32}
	}
	return fs
}

// overlayTestRow is one WorldMapOverlay row a test builds.
type overlayTestRow struct {
	ID    uint32
	ArtID uint32
	W, H  uint32
	OX    uint32
	OY    uint32
}

// overlayTileTestRow is one WorldMapOverlayTile row a test builds, with the overlay its parent names.
type overlayTileTestRow struct {
	Row        uint8
	Col        uint8
	Layer      uint8
	FileDataID int32
	Overlay    uint32
}

// worldMapOverlayDB2 builds a WorldMapOverlay.db2. The real file keeps the id in field 0 (its IndexField) and
// UiMapArtID in field 1, which is also the parent field; the shared builder writes its Map.db2 shape's id at
// field 2 and names it in the header, so every column is patched here and the header's id index is set to 0.
func worldMapOverlayDB2(t testing.TB, layout uint32, rows []overlayTestRow) []byte {
	t.Helper()
	return worldMapOverlayDB2Fields(t, layout, rows, worldMapOverlayTestFields())
}

// worldMapOverlayDB2Fields is worldMapOverlayDB2 with the file's column storage spelled out, for the test
// that keeps UiMapArtID as the real file's unsigned immediate.
func worldMapOverlayDB2Fields(t testing.TB, layout uint32, rows []overlayTestRow, fields []tField) []byte {
	t.Helper()
	ids := make([]uint32, len(rows))
	parents := make([]uint32, len(rows))
	blank := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
		parents[i] = r.ArtID
	}
	b := buildMapDB2(t, mapDB2{
		dirs:      blank,
		names:     blank,
		ids:       ids,
		fields:    fields,
		layout:    layout,
		inlineIDs: true,
		parents:   parents,
		patch: func(i int, r []byte) {
			binary.LittleEndian.PutUint32(r[0:], rows[i].ID)    // field 0: ID
			binary.LittleEndian.PutUint32(r[4:], rows[i].ArtID) // field 1: UiMapArtID
			binary.LittleEndian.PutUint32(r[8:], rows[i].W)     // field 2: TextureWidth
			binary.LittleEndian.PutUint32(r[12:], rows[i].H)    // field 3: TextureHeight
			binary.LittleEndian.PutUint32(r[16:], rows[i].OX)   // field 4: OffsetX
			binary.LittleEndian.PutUint32(r[20:], rows[i].OY)   // field 5: OffsetY
			// The art id again at the packed area's first bits, where the real file's unsigned 12-bit
			// immediate keeps it.
			binary.LittleEndian.PutUint16(r[testPackedOffset:], uint16(rows[i].ArtID))
		},
	})
	binary.LittleEndian.PutUint16(b[offIDIndex:], 0) // the id column is field 0, as WorldMapOverlayMeta says
	return b
}

// worldMapOverlayTileDB2 builds a WorldMapOverlayTile.db2. The real file keeps its ids in the ID list (header
// flag 0x4) and the overlay each tile belongs to in the parent lookup, so the rows are (Row, Col, Layer,
// FileDataID) with Overlay as the parent.
func worldMapOverlayTileDB2(t testing.TB, layout uint32, rows []overlayTileTestRow) []byte {
	t.Helper()
	ids := make([]uint32, len(rows))
	parents := make([]uint32, len(rows))
	blank := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = uint32(i + 1)
		parents[i] = r.Overlay
	}
	return buildMapDB2(t, mapDB2{
		dirs:    blank,
		names:   blank,
		ids:     ids,
		fields:  worldMapOverlayTileTestFields(),
		layout:  layout,
		parents: parents,
		patch: func(i int, r []byte) {
			r[0] = rows[i].Row
			r[4] = rows[i].Col
			r[8] = rows[i].Layer
			binary.LittleEndian.PutUint32(r[12:], uint32(rows[i].FileDataID))
		},
	})
}

func TestWorldMapOverlaysJoin(t *testing.T) {
	overlays := []overlayTestRow{
		{ID: 84, ArtID: 1194, W: 256, H: 240, OX: 238, OY: 428},
		{ID: 85, ArtID: 1195, W: 512, H: 256, OX: 0, OY: 0},
		{ID: 86, ArtID: 1194, W: 256, H: 256, OX: 12, OY: 34},
	}
	tiles := []overlayTileTestRow{
		{Row: 1, Col: 0, Layer: 0, FileDataID: 272807, Overlay: 84},
		{Row: 0, Col: 1, Layer: 0, FileDataID: 272808, Overlay: 84},
		{Row: 0, Col: 0, Layer: 0, FileDataID: 272806, Overlay: 84},
		{Row: 0, Col: 0, Layer: 1, FileDataID: 272809, Overlay: 85},
		{Row: 0, Col: 0, Layer: 0, FileDataID: 1, Overlay: 999}, // no overlay 999 in the file
	}
	f := openBytes(t, worldMapOverlayDB2(t, worldMapOverlayLayoutHash, overlays))
	tf := openBytes(t, worldMapOverlayTileDB2(t, worldMapOverlayTileLayoutHash, tiles))
	got, notes, err := f.WorldMapOverlays(tf)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("%d overlays, want 3", len(got))
	}
	first := got[0]
	if first.ID != 84 || first.UiMapArtID != 1194 || first.W != 256 || first.H != 240 || first.OX != 238 || first.OY != 428 {
		t.Errorf("first overlay = %+v", first)
	}
	wantTiles := []WorldMapOverlayTile{
		{Row: 0, Col: 0, Layer: 0, FileDataID: 272806},
		{Row: 0, Col: 1, Layer: 0, FileDataID: 272808},
		{Row: 1, Col: 0, Layer: 0, FileDataID: 272807},
	}
	if len(first.Tiles) != len(wantTiles) {
		t.Fatalf("overlay 84 has %d tiles, want %d: %v", len(first.Tiles), len(wantTiles), first.Tiles)
	}
	for i := range wantTiles {
		if first.Tiles[i] != wantTiles[i] {
			t.Errorf("overlay 84 tile %d = %+v, want %+v", i, first.Tiles[i], wantTiles[i])
		}
	}
	if len(got[1].Tiles) != 1 || got[1].Tiles[0].Layer != 1 || got[1].Tiles[0].FileDataID != 272809 {
		t.Errorf("overlay 85 tiles = %+v", got[1].Tiles)
	}
	if len(got[2].Tiles) != 0 {
		t.Errorf("overlay 86 tiles = %+v, want none", got[2].Tiles)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "1 WorldMapOverlayTile rows") {
		t.Errorf("notes = %v, want the orphan tile counted", notes)
	}
}

func TestWorldMapOverlaysWithoutTileFile(t *testing.T) {
	overlays := []overlayTestRow{{ID: 84, ArtID: 1194, W: 256, H: 240, OX: 238, OY: 428}}
	f := openBytes(t, worldMapOverlayDB2(t, worldMapOverlayLayoutHash, overlays))
	got, notes, err := f.WorldMapOverlays()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != 84 || len(got[0].Tiles) != 0 {
		t.Fatalf("got %+v, want overlay 84 without tiles", got)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "without a tile file") {
		t.Errorf("notes = %v, want the missing tile table named", notes)
	}
}

func TestWorldMapOverlayNegativeOffsetSkipped(t *testing.T) {
	// OffsetX and OffsetY are signed columns; a negative one has no place in the uint32 fields and skips the
	// row with a note instead of wrapping to a wild coordinate.
	overlays := []overlayTestRow{
		{ID: 84, ArtID: 1194, W: 256, H: 240, OX: 0, OY: 0},
		{ID: 85, ArtID: 1195, W: 256, H: 240, OX: ^uint32(0), OY: 0},
	}
	f := openBytes(t, worldMapOverlayDB2(t, worldMapOverlayLayoutHash, overlays))
	got, notes, err := f.WorldMapOverlays()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != 84 {
		t.Fatalf("got %+v, want only overlay 84", got)
	}
	if len(notes) < 1 || !strings.Contains(notes[0], "negative offset") {
		t.Errorf("notes = %v, want the skipped row counted", notes)
	}
}

func TestWorldMapOverlayUnsignedArtID(t *testing.T) {
	// UiMapArtID is an unsigned 12-bit Immediate in the real file (WorldMapOverlayMeta, DB2Metadata.h:26994);
	// the build's art ids run to 2186, past the 2047 an 11-bit signed read would carry. Int sign-extends every
	// Immediate, which would turn art 2121 into -1975 and refuse a valid overlay.
	fields := worldMapOverlayTestFields()
	fields[worldMapOverlayFieldArtID] = tField{bitOffset: 32, bitSize: 12, comp: compImmediate, packedOff: 0, packedW: 12}
	parsed := openBytes(t, worldMapOverlayDB2Fields(t, worldMapOverlayLayoutHash,
		[]overlayTestRow{{ID: 84, ArtID: 2121, W: 256, H: 240, OX: 0, OY: 0}}, fields))
	got, notes, err := parsed.WorldMapOverlays()
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "without a tile file") {
		t.Errorf("notes = %v", notes)
	}
	if len(got) != 1 || got[0].UiMapArtID != 2121 {
		t.Fatalf("got %+v, want art 2121", got)
	}
}

func TestWorldMapOverlayLayoutRefusesOther(t *testing.T) {
	overlays := []overlayTestRow{{ID: 84, ArtID: 1194, W: 256, H: 240, OX: 0, OY: 0}}
	f := openBytes(t, worldMapOverlayDB2(t, 0x1234ABCD, overlays))
	if _, _, err := f.WorldMapOverlays(); err == nil ||
		!strings.Contains(err.Error(), "WorldMapOverlay.db2") ||
		!strings.Contains(err.Error(), "0x1234abcd") || !strings.Contains(err.Error(), "0x9a196494") {
		t.Fatalf("err = %v, want a refusal naming WorldMapOverlay.db2 and both layout hashes", err)
	}

	// The tile table is checked on its own file, so a wrong one is named as the tile table, not the overlay.
	ok := openBytes(t, worldMapOverlayDB2(t, worldMapOverlayLayoutHash, overlays))
	bad := openBytes(t, worldMapOverlayTileDB2(t, 0x1234ABCD,
		[]overlayTileTestRow{{Row: 0, Col: 0, Layer: 0, FileDataID: 1, Overlay: 84}}))
	if _, _, err := ok.WorldMapOverlays(bad); err == nil ||
		!strings.Contains(err.Error(), "WorldMapOverlayTile.db2") ||
		!strings.Contains(err.Error(), "0x2c843422") {
		t.Fatalf("err = %v, want a refusal naming WorldMapOverlayTile.db2", err)
	}
}
