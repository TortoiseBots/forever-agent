package scene3d

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/pjerra/forever-agent/internal/casc"
)

// tinyBLP builds an uncompressed BLP2 (raw BGRA) of side x side pixels, the simplest icon the decoder takes.
func tinyBLP(side int) []byte {
	const header = 148 + 1024
	b := make([]byte, header+side*side*4)
	copy(b, "BLP2")
	binary.LittleEndian.PutUint32(b[4:], 1) // compression: paletted path, encoding below says raw
	b[8] = 3                                // encoding: raw BGRA
	b[9] = 8                                // alpha depth
	binary.LittleEndian.PutUint32(b[12:], uint32(side))
	binary.LittleEndian.PutUint32(b[16:], uint32(side))
	binary.LittleEndian.PutUint32(b[20:], header)                // mip 0 offset
	binary.LittleEndian.PutUint32(b[84:], uint32(len(b)-header)) // mip 0 size
	for i := header; i < len(b); i += 4 {
		b[i], b[i+1], b[i+2], b[i+3] = 10, 20, 30, 255 // BGRA: red=10, green=20, blue=30
	}
	return b
}

// fakeIcons serves the icon BLPs of a map; an id not in it is the client's missing-file error.
type fakeIcons map[uint32][]byte

func (f fakeIcons) ReadFileDataID(id uint32) ([]byte, error) {
	if b, ok := f[id]; ok {
		return b, nil
	}
	return nil, casc.ErrNotFound
}

func TestExportIcons(t *testing.T) {
	dir := t.TempDir()
	src := fakeIcons{10: tinyBLP(2), 11: []byte("not a blp")}
	rows := []spellIcon{{Spell: 5, Icon: 10}, {Spell: 6, Icon: 10}, {Spell: 7, Icon: 12}, {Spell: 8}}
	sum, err := exportIcons(src, rows, dir)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Written != 2 || sum.Missing != 2 || sum.Failed != 0 {
		t.Fatalf("summary %+v", sum)
	}
	for _, id := range []string{"5", "6"} {
		b, err := os.ReadFile(filepath.Join(dir, id+".png"))
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil || img.Bounds().Dx() != 2 || img.Bounds().Dy() != 2 {
			t.Fatalf("%s: %dx%d, %v", id, img.Bounds().Dx(), img.Bounds().Dy(), err)
		}
	}
	// A second run keeps what it wrote and still counts what is missing.
	sum, err = exportIcons(src, rows, dir)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Written != 0 || sum.Kept != 2 || sum.Missing != 2 {
		t.Fatalf("second run %+v", sum)
	}
	// A readable BLP that cannot be decoded is a failure, not a silent missing icon.
	bad := fakeIcons{11: []byte("not a blp")}
	if sum, _ := exportIcons(bad, []spellIcon{{Spell: 9, Icon: 11}}, t.TempDir()); sum.Failed != 1 || len(sum.Errors) != 1 {
		t.Fatalf("bad icon %+v", sum)
	}
}

func TestIconPNGShrinks(t *testing.T) {
	b, err := iconPNG(tinyBLP(128))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != iconSide || img.Bounds().Dy() != iconSide {
		t.Fatalf("icon %dx%d, want %d", img.Bounds().Dx(), img.Bounds().Dy(), iconSide)
	}
	if _, err := iconPNG([]byte("nope")); err == nil {
		t.Fatal("a non-BLP was accepted")
	}
}
