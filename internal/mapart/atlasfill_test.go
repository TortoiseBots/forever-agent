package mapart

import (
	"image"
	"image/color"
	"testing"
)

// notchTile is a tile picture that is opaque everywhere except one corner rectangle, which is transparent: the
// corner facing the frame's centre. Drawn as the atlas draws it, four of them leave one enclosed hole.
func notchTile(w, h int, notch image.Rectangle) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if x >= notch.Min.X && x < notch.Max.X && y >= notch.Min.Y && y < notch.Max.Y {
				a = 0
			}
			img.SetNRGBA(x, y, color.NRGBA{R: 40, G: 90, B: 60, A: a})
		}
	}
	return img
}

// A tile larger than the frame is clipped before it is resampled: the visible part paints the whole canvas, and
// the tile's off-frame half costs nothing.
func TestBuildAtlasFillClipsToTheCanvas(t *testing.T) {
	bounds := MapBounds{XN: 50, XS: 0, Y0: 0, Y1: 50}
	art := [2]int{40, 80}
	// The tile is twice the frame in both axes, so its destination rect hangs off the right and bottom edges.
	tiles := []AtlasTile{{I: 7, J: 0, Map: 0, W: ArtRect{XN: 100, XS: 0, Y0: 0, Y1: 100}}}
	images := map[uint32]*image.NRGBA{7: notchTile(100, 100, image.Rect(0, 0, 0, 0))}

	out, stats, err := BuildAtlasFill(0, bounds, art, tiles, images, nil, AtlasFillOptions{})
	if err != nil {
		t.Fatalf("BuildAtlasFill: %v", err)
	}
	if stats.Tiles != 1 {
		t.Fatalf("tiles = %d, want 1", stats.Tiles)
	}
	// The visible half covers the frame, so the coverage the hole mask sees is the whole canvas. The returned
	// picture is the fill overlay, which stays transparent when no hole is enclosed.
	if stats.Coverage < 0.999 {
		t.Errorf("coverage = %.3f, want the frame fully covered by the clipped part", stats.Coverage)
	}
	if p := out.NRGBAAt(0, 0); p.A != 0 {
		t.Errorf("the fill overlay carries alpha at (0,0): %v", p)
	}
}

// A tile entirely outside the frame is counted and paints nothing.
func TestBuildAtlasFillSkipsATileOutsideTheFrame(t *testing.T) {
	bounds := MapBounds{XN: 50, XS: 0, Y0: 0, Y1: 50}
	art := [2]int{40, 80}
	tiles := []AtlasTile{{I: 7, J: 0, Map: 0, W: ArtRect{XN: 200, XS: 150, Y0: 0, Y1: 100}}}
	images := map[uint32]*image.NRGBA{7: notchTile(100, 100, image.Rect(0, 0, 0, 0))}
	out, stats, err := BuildAtlasFill(0, bounds, art, tiles, images, nil, AtlasFillOptions{})
	if err != nil {
		t.Fatalf("BuildAtlasFill: %v", err)
	}
	if stats.Tiles != 1 || stats.Coverage != 0 {
		t.Fatalf("tiles = %d, coverage = %.3f; want 1 tile and no paint", stats.Tiles, stats.Coverage)
	}
	if p := out.NRGBAAt(0, 0); p.A != 0 {
		t.Errorf("an off-frame tile painted the fill overlay at (0,0): %v", p)
	}
}

// TestBuildAtlasFillFillsOnlyTheEnclosedHole is the contract test: four 2x2 tiles with their inner corners cut
// out leave one hole in the middle, and only that hole is painted from the base picture. The frame's own edges
// are painted by the tiles, so nothing outside the hole may carry alpha.
func TestBuildAtlasFillFillsOnlyTheEnclosedHole(t *testing.T) {
	const tileW, tileH = 1002, 668
	// One tile per quadrant of a 0..100 x 0..100 world frame; each picture's inner corner is cut out, so the
	// four notches meet in a 40x40 px hole at the frame's centre.
	type quad struct {
		uiMap uint32
		rect  ArtRect
		notch image.Rectangle
	}
	quads := []quad{
		{1001, ArtRect{XN: 100, XS: 50, Y0: 50, Y1: 100}, image.Rect(tileW*4/5, tileH*4/5, tileW, tileH)}, // north-west
		{1002, ArtRect{XN: 100, XS: 50, Y0: 0, Y1: 50}, image.Rect(0, tileH*4/5, tileW/5, tileH)},         // north-east
		{1003, ArtRect{XN: 50, XS: 0, Y0: 50, Y1: 100}, image.Rect(tileW*4/5, 0, tileW, tileH/5)},         // south-west
		{1004, ArtRect{XN: 50, XS: 0, Y0: 0, Y1: 50}, image.Rect(0, 0, tileW/5, tileH/5)},                 // south-east
	}
	var tiles []AtlasTile
	images := map[uint32]*image.NRGBA{}
	for _, q := range quads {
		tiles = append(tiles, AtlasTile{I: q.uiMap, J: 0, Map: 0, W: q.rect})
		images[q.uiMap] = notchTile(tileW, tileH, q.notch)
	}

	bounds := MapBounds{XN: 100, XS: 0, Y0: 0, Y1: 100}
	world := image.NewNRGBA(image.Rect(0, 0, 200, 200))
	fillImage(world, color.NRGBA{R: 200, G: 150, B: 90, A: 255})

	out, stats, err := BuildAtlasFill(0, bounds, [2]int{200, 200}, tiles, images, world, AtlasFillOptions{})
	if err != nil {
		t.Fatalf("BuildAtlasFill: %v", err)
	}
	if stats.Tiles != 4 {
		t.Fatalf("tiles = %d, want 4", stats.Tiles)
	}
	if stats.FillPx == 0 {
		t.Fatal("nothing was filled; the enclosed hole was not found")
	}
	// The hole is the 40x40 px square around the centre (80..120). The closing works at 1/4 resolution, so its
	// edge is blocky by up to 4 px, and the 1.6 px feather reaches a few px further; nothing may be filled
	// beyond that, and the hole's inner half must all be filled.
	hole := image.Rect(80, 80, 120, 120)
	limit := hole.Inset(-8)
	inner := hole.Inset(10)
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			a := out.NRGBAAt(x, y).A
			if a > 0 && !image.Pt(x, y).In(limit) {
				t.Fatalf("pixel (%d,%d) is filled (alpha %d) outside the enclosed hole", x, y, a)
			}
			if image.Pt(x, y).In(inner) && a == 0 {
				t.Fatalf("pixel (%d,%d) inside the hole is not filled", x, y)
			}
		}
	}
	if c := out.NRGBAAt(100, 100); c != (color.NRGBA{R: 200, G: 150, B: 90, A: 255}) {
		t.Errorf("hole centre = %v, want the base colour", c)
	}
	if c := out.NRGBAAt(2, 2); c.A != 0 {
		t.Errorf("frame corner = %v, want transparent (open sea stays transparent)", c)
	}
	if stats.HolePx < 1000 || stats.HolePx > 2500 {
		t.Errorf("hole %d px, want about the 1600 px notch", stats.HolePx)
	}
}

// A fully opaque atlas encloses no hole: the result is a fully transparent picture, which is a valid file.
func TestBuildAtlasFillOpaqueAtlasIsTransparent(t *testing.T) {
	opaque := image.NewNRGBA(image.Rect(0, 0, 1002, 668))
	fillImage(opaque, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	tiles := []AtlasTile{{I: 7, J: 0, Map: 3, W: ArtRect{XN: 100, XS: -100, Y0: -100, Y1: 100}}}
	out, stats, err := BuildAtlasFill(3, MapBounds{XN: 100, XS: -100, Y0: -100, Y1: 100}, [2]int{64, 64},
		tiles, map[uint32]*image.NRGBA{7: opaque}, image.NewNRGBA(image.Rect(0, 0, 64, 64)), AtlasFillOptions{})
	if err != nil {
		t.Fatalf("BuildAtlasFill: %v", err)
	}
	if stats.HolePx != 0 || stats.FillPx != 0 {
		t.Fatalf("stats = %+v, want no hole under an opaque atlas", stats)
	}
	for i := 3; i < len(out.Pix); i += 4 {
		if out.Pix[i] != 0 {
			t.Fatalf("pixel %d has alpha %d, want a fully transparent fill", i/4, out.Pix[i])
		}
	}
}

// A hole whose base art is unusable (transparent, or the sea's flat colour) is not painted: the layer stays
// transparent there rather than claiming a colour the base does not have.
func TestBuildAtlasFillSkipsUnusableBase(t *testing.T) {
	tiles := []AtlasTile{{I: 7, J: 0, Map: 0, W: ArtRect{XN: 100, XS: 50, Y0: -100, Y1: 100}}}
	img := notchTile(1002, 668, image.Rect(0, 0, 1002/5, 668))
	out, stats, err := BuildAtlasFill(0, MapBounds{XN: 100, XS: -100, Y0: -100, Y1: 100}, [2]int{64, 64},
		tiles, map[uint32]*image.NRGBA{7: img}, image.NewNRGBA(image.Rect(0, 0, 64, 64)), AtlasFillOptions{})
	if err != nil {
		t.Fatalf("BuildAtlasFill: %v", err)
	}
	if stats.FillPx != 0 {
		t.Fatalf("filled %d px from a fully transparent base", stats.FillPx)
	}
	for i := 3; i < len(out.Pix); i += 4 {
		if out.Pix[i] != 0 {
			t.Fatalf("pixel %d has alpha %d, want nothing filled", i/4, out.Pix[i])
		}
	}
}
