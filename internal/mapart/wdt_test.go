package mapart

import (
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

// chunk wraps a body in a chunk header: the four id bytes are stored reversed in the file.
func chunk(id string, body []byte) []byte {
	out := make([]byte, 8+len(body))
	out[0], out[1], out[2], out[3] = id[3], id[2], id[1], id[0]
	binary.LittleEndian.PutUint32(out[4:], uint32(len(body)))
	copy(out[8:], body)
	return out
}

// wdtWithMAID builds a WDT whose MAID holds values (exactly 64*64*8 of them), preceded by an MVER chunk.
func wdtWithMAID(values []uint32, extra ...[]byte) []byte {
	maid := make([]byte, 4*len(values))
	for i, v := range values {
		binary.LittleEndian.PutUint32(maid[i*4:], v)
	}
	out := chunk("MVER", []byte{18, 0, 0, 0})
	for _, e := range extra {
		out = append(out, e...)
	}
	return append(out, chunk("MAID", maid)...)
}

func TestParseWDT(t *testing.T) {
	values := make([]uint32, wdtMAIDValues)
	values[1315*wdtMAIDPerTile+wdtMAIDTerrain] = 778497
	values[1315*wdtMAIDPerTile+wdtMAIDMinimap] = 204587
	main := make([]byte, 8*wdtTiles)
	binary.LittleEndian.PutUint32(main, 2) // MAIN's first slot is a flags word, not a FileDataID
	data := wdtWithMAID(values, chunk("MAIN", main))

	w, err := ParseWDT(775971, data)
	if err != nil {
		t.Fatalf("ParseWDT: %v", err)
	}
	if w.FileDataID != 775971 {
		t.Errorf("FileDataID = %d, want 775971", w.FileDataID)
	}
	if len(w.MAID) != wdtMAIDValues {
		t.Fatalf("len(MAID) = %d, want %d", len(w.MAID), wdtMAIDValues)
	}
	if got := w.MAID[1315*wdtMAIDPerTile+wdtMAIDTerrain]; got != 778497 {
		t.Errorf("MAID entry 0 of tile 1315 = %d, want 778497", got)
	}
	if got := w.MAID[1315*wdtMAIDPerTile+wdtMAIDMinimap]; got != 204587 {
		t.Errorf("MAID entry 7 of tile 1315 = %d, want 204587", got)
	}
	if len(w.MAIN) != wdtMAINValues {
		t.Fatalf("len(MAIN) = %d, want %d", len(w.MAIN), wdtMAINValues)
	}
	if w.MAIN[0] != 2 {
		t.Errorf("MAIN[0] = %d, want 2 (the flags word)", w.MAIN[0])
	}

	tiles := w.tilesOf()
	if len(tiles) != 1 {
		t.Fatalf("tilesOf() has %d tiles, want 1", len(tiles))
	}
	tl, ok := tiles[1315]
	if !ok {
		t.Fatalf("tilesOf() has no tile 1315")
	}
	if want := (Tile{Key: 1315, Row: 20, Col: 35, ADT: 778497, Minimap: 204587}); tl != want {
		t.Errorf("tile 1315 = %+v, want %+v", tl, want)
	}
	if _, ok := tiles[0]; ok {
		t.Errorf("tilesOf() invented tile 0 from an all-zero MAID entry")
	}
}

func TestParseWDTRefusesOtherMAIDSize(t *testing.T) {
	short := wdtWithMAID(make([]uint32, 4))
	_, err := ParseWDT(7, short)
	if err == nil {
		t.Fatalf("a 16-byte MAID was accepted")
	}
	if !strings.Contains(err.Error(), "16") || !strings.Contains(err.Error(), "131072") {
		t.Errorf("error %q does not name both the 16 bytes found and the 131072 expected", err)
	}
	if errors.Is(err, ErrNoMAID) {
		t.Errorf("a wrong-sized MAID was reported as no MAID")
	}
}

func TestParseWDTWithoutMAIDNamesTheFallback(t *testing.T) {
	_, err := ParseWDT(9, chunk("MVER", []byte{18, 0, 0, 0}))
	if err == nil {
		t.Fatalf("a WDT without MAID was accepted")
	}
	if !errors.Is(err, ErrNoMAID) {
		t.Errorf("error %v is not ErrNoMAID", err)
	}
	if !strings.Contains(err.Error(), "no filename lookup") {
		t.Errorf("error %q does not name the fallback internal/casc lacks", err)
	}
}

func TestParseWDTSkipsTruncatedChunks(t *testing.T) {
	data := wdtWithMAID(make([]uint32, wdtMAIDValues))
	// A tail whose header claims more than the file holds must not be read as MAID data.
	data = append(data, []byte{'D', 'I', 'A', 'M', 0xff, 0xff, 0x00, 0x00, 1, 2, 3}...)
	if _, err := ParseWDT(1, data); err != nil {
		t.Fatalf("ParseWDT on a WDT with a truncated tail: %v", err)
	}
	// A header that claims a huge MAID and then ends is a WDT without a readable MAID.
	truncated := []byte{'D', 'I', 'A', 'M', 0xff, 0xff, 0xff, 0x7f}
	if _, err := ParseWDT(1, truncated); !errors.Is(err, ErrNoMAID) {
		t.Fatalf("truncated MAID header: err = %v, want ErrNoMAID", err)
	}
}

func FuzzParseWDT(f *testing.F) {
	values := make([]uint32, wdtMAIDValues)
	values[0] = 1
	f.Add(wdtWithMAID(values))
	f.Add(wdtWithMAID(make([]uint32, 4)))
	f.Add([]byte("MVER"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		w, err := ParseWDT(3, data)
		if err == nil && len(w.MAID) != wdtMAIDValues {
			t.Fatalf("accepted a WDT with %d MAID values", len(w.MAID))
		}
	})
}
