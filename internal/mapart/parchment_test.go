package mapart

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
)

func TestBuildParchment(t *testing.T) {
	src := fakeArtSource{}
	tables := ArtTables{
		Arts:  []db2.UiMapXMapArt{{UiMapID: ParchmentUiMap, PhaseID: artPhaseDefault, UiMapArtID: 12}},
		Tiles: fullArtTiles(src, 12, 900, testGold),
	}
	p, err := BuildParchment(tables, src)
	if err != nil {
		t.Fatalf("BuildParchment: %v", err)
	}
	if p.UiMap != 947 {
		t.Errorf("UiMap = %d, want 947", p.UiMap)
	}
	if b := p.Image.Bounds(); b.Dx() != ArtCanvasWidth || b.Dy() != ArtCanvasHeight {
		t.Fatalf("parchment is %dx%d, want %dx%d", b.Dx(), b.Dy(), ArtCanvasWidth, ArtCanvasHeight)
	}
	// Every corner is covered: the 4x3 grid's last column and row are clipped, not missing.
	wantPixel(t, p.Image, 0, 0, testGold)
	wantPixel(t, p.Image, ArtCanvasWidth-1, ArtCanvasHeight-1, testGold)
}

func TestBuildParchmentWithout947(t *testing.T) {
	if _, err := BuildParchment(ArtTables{Arts: []db2.UiMapXMapArt{
		{UiMapID: ParchmentUiMap, PhaseID: 2, UiMapArtID: 12},
	}}, fakeArtSource{}); err == nil || !strings.Contains(err.Error(), "947") {
		t.Fatalf("BuildParchment without phase-0 art = %v, want an error naming UiMap 947", err)
	}
	if _, err := BuildParchment(ArtTables{Arts: []db2.UiMapXMapArt{
		{UiMapID: ParchmentUiMap, PhaseID: artPhaseDefault, UiMapArtID: 12},
	}}, fakeArtSource{}); err == nil || !strings.Contains(err.Error(), "947") {
		t.Fatalf("BuildParchment with no tiles = %v, want an error naming UiMap 947", err)
	}
}

func TestParchmentWrite(t *testing.T) {
	src := fakeArtSource{}
	tables := ArtTables{
		Arts:  []db2.UiMapXMapArt{{UiMapID: ParchmentUiMap, PhaseID: artPhaseDefault, UiMapArtID: 12}},
		Tiles: fullArtTiles(src, 12, 900, testGold),
	}
	p, err := BuildParchment(tables, src)
	if err != nil {
		t.Fatalf("BuildParchment: %v", err)
	}
	dir := t.TempDir()
	if err := p.Write(dir); err != nil {
		t.Fatalf("Write: %v", err)
	}
	img := readArtPNG(t, filepath.Join(dir, "zone", "947_full.png"), ArtCanvasWidth, ArtCanvasHeight)
	wantPixel(t, img, 500, 400, testGold)
}
