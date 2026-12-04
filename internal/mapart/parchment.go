package mapart

import (
	"fmt"
	"image"
	"path/filepath"
)

// ParchmentUiMap is the world-map UiMap whose art is the whole world on one 1002x668 picture: the exporter's
// mandatory zone/947_full.png.
const ParchmentUiMap = 947

// Parchment is the composed world map, the picture world.json frames every continent on.
type Parchment struct {
	UiMap uint32
	Image *image.NRGBA
}

// BuildParchment composes UiMap 947 with the atlas route: its phase-0 art, layer-0 tiles at (col*256,
// row*256) and the art's overlay patches. The exporter cannot run without the file, so a 947 without phase-0
// art, or a canvas no tile landed on, is an error naming the UiMap.
func BuildParchment(t ArtTables, src ArtSource) (*Parchment, error) {
	if src == nil {
		return nil, fmt.Errorf("mapart: BuildParchment needs an art source")
	}
	art, ok := artOf(t.Arts, ParchmentUiMap)
	if !ok {
		return nil, fmt.Errorf("mapart: UiMap %d has no phase-0 UiMapArt: the world parchment cannot be baked", ParchmentUiMap)
	}
	img, painted, _, err := composeArt(art, t, src, true)
	if err != nil {
		return nil, fmt.Errorf("UiMap %d art %d: %w", ParchmentUiMap, art, err)
	}
	if painted == 0 {
		return nil, fmt.Errorf("mapart: UiMap %d art %d has no layer-0 tile on the canvas: the world parchment cannot be baked",
			ParchmentUiMap, art)
	}
	return &Parchment{UiMap: ParchmentUiMap, Image: img}, nil
}

// Write writes the picture to dir/zone/947_full.png.
func (p *Parchment) Write(dir string) error {
	return writeArtPNG(filepath.Join(dir, "zone", "947_full.png"), p.Image)
}
