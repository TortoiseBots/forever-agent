package mapart

import (
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"slices"
)

// The client's map-art canvas: C_Map.GetMapArtLayers returns a 1002x668 picture (UiMapArtStyleLayer style 1),
// the frame bake_zone.py calls ZW x ZH. Every UiMapArt tile is 256 px of that canvas at (col*256, row*256), and
// the client clips whatever hangs past the canvas edge rather than growing it.
const (
	// ArtCanvasWidth is the map-art canvas width in pixels.
	ArtCanvasWidth = 1002
	// ArtCanvasHeight is the map-art canvas height in pixels.
	ArtCanvasHeight = 668
	// ArtTilePx is the side of one UiMapArt/WorldMapOverlay tile in pixels.
	ArtTilePx = 256
)

// ArtSource is where the map-art textures come from: the client's CASC storage in a bake (*casc.Storage
// satisfies it), an in-memory map in tests. A FileDataID the source does not hold is a transparent hole in the
// picture rather than an error, so a partial install still bakes; the caller's notes say what was missing.
type ArtSource interface {
	ReadFileDataID(id uint32) ([]byte, error)
}

// blit paints src at at of dst, clipped to dst's bounds, and reports whether any pixel landed. Clipping here is
// the client's own behaviour for a tile or an overlay patch that reaches past the 1002x668 canvas.
func blit(dst *image.NRGBA, at image.Point, src image.Image, op draw.Op) bool {
	sb := src.Bounds()
	dr := image.Rect(at.X, at.Y, at.X+sb.Dx(), at.Y+sb.Dy()).Intersect(dst.Bounds())
	if dr.Empty() {
		return false
	}
	draw.Draw(dst, dr, src, sb.Min.Add(dr.Min.Sub(at)), op)
	return true
}

// withAlpha keeps the alpha channel of a picture image/png would otherwise write as opaque truecolor: the
// encoder drops the channel of a fully opaque image, while bake_zone.py's PIL saves are RGBA (color type 6,
// 8-bit, non-interlaced) and the bake's sources follow the source art. No pixel changes; only the header does.
type withAlpha struct{ *image.NRGBA }

// Opaque reports false so the encoder writes color type 6 (8-bit RGBA) whatever the pixels hold.
func (withAlpha) Opaque() bool { return false }

// writeArtPNG writes img as an 8-bit RGBA, non-interlaced PNG, creating the parent folder.
func writeArtPNG(path string, img *image.NRGBA) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := png.Encode(f, withAlpha{img}); err != nil {
		f.Close()
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// writeArtJSON writes v as indented JSON with a trailing newline, the shape bake_zone.py's json.dump(indent=1)
// leaves its documents in.
func writeArtJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// sortedArtIDs orders a picture set's UiMap ids, so a bake writes the same files in the same order on every run.
func sortedArtIDs(images map[uint32]*image.NRGBA) []uint32 {
	ids := make([]uint32, 0, len(images))
	for id := range images {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
