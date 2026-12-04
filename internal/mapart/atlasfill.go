package mapart

import (
	"fmt"
	"image"
	"math"
)

// atlas_fill_<id>.png is the layer the dashboard draws under the atlas tiles: the base world art painted only
// into the holes the drawn atlas leaves enclosed. AzerothGPS's MapZones tiles carry real alpha holes over parts
// of the map (the Wetlands marsh between Menethil Harbor and Dun Algaz is one) because the in-game atlas draws
// another layer underneath there; without this layer a hole shows the coarse detail raster as a flat patch that
// is not the drawn atlas. The port is bake_atlas_fill.py's: draw every atlas tile into the frame as the page
// draws it, find the holes a morphological closing of the painted mask encloses, and repaint those from
// world_<id>.png, feathered. Holes open to the sea stay transparent, so the dashboard's black background is
// untouched outside the map.
const (
	// AtlasFillRadius is the hole-bridging radius in art px (bake_atlas_fill.py's --radius default 60): a gap
	// the painted art surrounds within this distance is a hole, a wider one is open sea.
	AtlasFillRadius = 60.0
	// AtlasFillFeather is the edge blur of the fill mask in art px (its --feather default 1.6).
	AtlasFillFeather = 1.6
	// atlasFillCoverAlpha is the alpha a pixel needs to count as painted (bake_atlas_fill.py's >= 200).
	atlasFillCoverAlpha = 200
	// atlasFillWorkDiv is the reduction the closing works at: 4 art px = 69 yd, well below anything this
	// atlas resolves, and a 4x cheaper filter.
	atlasFillWorkDiv = 4
)

// AtlasFillOptions are the bake's two knobs. A zero value takes the Python bake's defaults.
type AtlasFillOptions struct {
	Radius  float64
	Feather float64
}

// AtlasFillStats is what one map's fill found, for the bake's log line: the tiles drawn, the enclosed hole's
// share of the frame, and how much of it the base art could cover.
type AtlasFillStats struct {
	Tiles    int
	HolePx   int
	FillPx   int
	Coverage float64 // painted share of the frame, 0..1
}

// BuildAtlasFill composes mapID's atlas_fill picture at the same size as its world picture. tiles are the
// bake's atlas entries (only the map's are drawn), images their pictures by UiMap, world the map's base
// picture. A missing atlas picture is a hole, as in the exporter; a world picture of another size is scaled to
// the frame. The result is fully transparent when the atlas is fully opaque or nothing is enclosed, which is a
// valid file.
func BuildAtlasFill(mapID uint32, bounds MapBounds, art [2]int, tiles []AtlasTile, images map[uint32]*image.NRGBA,
	world *image.NRGBA, opt AtlasFillOptions) (*image.NRGBA, AtlasFillStats, error) {
	if art[0] <= 0 || art[1] <= 0 {
		return nil, AtlasFillStats{}, fmt.Errorf("map %d: atlas fill needs a positive frame, got %dx%d", mapID, art[0], art[1])
	}
	radius := opt.Radius
	if radius <= 0 {
		radius = AtlasFillRadius
	}
	feather := opt.Feather
	if feather <= 0 {
		feather = AtlasFillFeather
	}
	w, h := art[0], art[1]

	canvas := image.NewNRGBA(image.Rect(0, 0, w, h))
	var stats AtlasFillStats
	for _, t := range tiles {
		if t.Map != int32(mapID) {
			continue
		}
		img := images[t.I]
		if img == nil {
			continue
		}
		u0, v0 := worldToArt(bounds, art, t.W.XN, t.W.Y0)
		u1, v1 := worldToArt(bounds, art, t.W.XS, t.W.Y1)
		if u1 < u0 {
			u0, u1 = u1, u0
		}
		if v1 < v0 {
			v0, v1 = v1, v0
		}
		tw := max(1, int(math.Round(u1-u0)))
		th := max(1, int(math.Round(v1-v0)))
		stats.Tiles++
		// Clip to the canvas before resampling: a tile that hangs off the frame must not pay for a full-size scale
		// of a picture the canvas will drop, and only the visible part is resampled.
		dx, dy := int(math.Round(u0)), int(math.Round(v0))
		x0, y0 := max(0, dx), max(0, dy)
		x1, y1 := min(w, dx+tw), min(h, dy+th)
		if x0 >= x1 || y0 >= y1 {
			continue
		}
		if x0 == dx && y0 == dy && x1 == dx+tw && y1 == dy+th {
			alphaComposite(canvas, scaleRGBA(img, tw, th), dx, dy)
			continue
		}
		// The source window is rounded outward to whole pixels, so the clipped edge keeps the pixels the
		// unclipped resample would have read there.
		sub := cropNRGBA(img,
			float64(x0-dx)/float64(tw), float64(y0-dy)/float64(th),
			float64(x1-dx)/float64(tw), float64(y1-dy)/float64(th))
		alphaComposite(canvas, scaleRGBA(sub, x1-x0, y1-y0), x0, y0)
	}

	cover := make([]bool, w*h)
	painted := 0
	for i := 0; i < w*h; i++ {
		if canvas.Pix[i*4+3] >= atlasFillCoverAlpha {
			cover[i] = true
			painted++
		}
	}
	stats.Coverage = float64(painted) / float64(w*h)

	holes := enclosedHoles(cover, w, h, radius)

	base := world
	if base == nil {
		base = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	if b := base.Bounds(); b.Dx() != w || b.Dy() != h {
		base = scaleRGBA(base, w, h)
	}

	fill := make([]bool, w*h)
	for i := range fill {
		if !holes[i] {
			continue
		}
		stats.HolePx++
		p := base.Pix[i*4:]
		if p[3] > 8 && max(int(p[0]), int(p[1]), int(p[2])) > 14 {
			fill[i] = true
			stats.FillPx++
		}
	}

	mask := blurMask(fill, w, h, feather)
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < w*h; i++ {
		if mask[i] == 0 {
			continue
		}
		p := base.Pix[i*4:]
		out.Pix[i*4+0] = p[0]
		out.Pix[i*4+1] = p[1]
		out.Pix[i*4+2] = p[2]
		out.Pix[i*4+3] = mask[i]
	}
	return out, stats, nil
}

// enclosedHoles is bake_atlas_fill.py's hole_mask: the unpainted pixels a morphological closing of the painted
// mask bridges. The mask is reduced by atlasFillWorkDiv (an area average), closed with a square element of
// 2*(radius/div)+1, and a pixel is a hole when the closed mask covers it but the painted mask does not. A
// coastline comes back unchanged (dilate then erode), so open sea is never a hole.
func enclosedHoles(cover []bool, w, h int, radius float64) []bool {
	sw, sh := max(1, w/atlasFillWorkDiv), max(1, h/atlasFillWorkDiv)
	small := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i, c := range cover {
		v := uint8(0)
		if c {
			v = 255
		}
		small.Pix[i*4+0] = v
		small.Pix[i*4+1] = v
		small.Pix[i*4+2] = v
		small.Pix[i*4+3] = 255
	}
	reduced := scaleRGBA(small, sw, sh)
	smallCover := make([]bool, sw*sh)
	for i := range smallCover {
		smallCover[i] = reduced.Pix[i*4] > 127
	}

	k := max(3, int(radius/atlasFillWorkDiv)*2+1)
	closed := maxFilter(smallCover, sw, sh, k)
	closed = minFilter(closed, sw, sh, k)
	holeSmall := make([]bool, sw*sh)
	for i := range holeSmall {
		holeSmall[i] = closed[i] && !smallCover[i]
	}

	// Back to full resolution with the nearest pixel, PIL's resize(NEAREST) mapping: a destination pixel takes
	// the source pixel its centre falls in.
	hole := make([]bool, w*h)
	for y := 0; y < h; y++ {
		sy := clampInt(int((float64(y)+0.5)*float64(sh)/float64(h)), 0, sh-1)
		for x := 0; x < w; x++ {
			sx := clampInt(int((float64(x)+0.5)*float64(sw)/float64(w)), 0, sw-1)
			hole[y*w+x] = holeSmall[sy*sw+sx]
		}
	}
	for i := range hole {
		hole[i] = hole[i] && !cover[i]
	}
	return hole
}

// maxFilter is a square maximum filter with clamped edges (PIL's MaxFilter).
func maxFilter(src []bool, w, h, k int) []bool {
	return squareFilter(src, w, h, k, false)
}

// minFilter is a square minimum filter with clamped edges (PIL's MinFilter).
func minFilter(src []bool, w, h, k int) []bool {
	return squareFilter(src, w, h, k, true)
}

// squareFilter runs one separable pass pair of a k x k rank filter: a horizontal pass then a vertical one, both
// with the sample window centred on the pixel and clamped at the edges.
func squareFilter(src []bool, w, h, k int, wantMin bool) []bool {
	r := k / 2
	tmp := make([]bool, w*h)
	for y := 0; y < h; y++ {
		row := y * w
		for x := 0; x < w; x++ {
			v := src[row+clampInt(x-r, 0, w-1)]
			for d := -r + 1; d <= r; d++ {
				c := src[row+clampInt(x+d, 0, w-1)]
				if wantMin {
					v = v && c
				} else {
					v = v || c
				}
			}
			tmp[row+x] = v
		}
	}
	out := make([]bool, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := tmp[clampInt(y-r, 0, h-1)*w+x]
			for d := -r + 1; d <= r; d++ {
				c := tmp[clampInt(y+d, 0, h-1)*w+x]
				if wantMin {
					v = v && c
				} else {
					v = v || c
				}
			}
			out[y*w+x] = v
		}
	}
	return out
}

// blurMask turns a bool mask into an 8-bit alpha: a separable Gaussian of sigma = feather, truncated at 3 sigma
// and clamped at the edges. PIL's GaussianBlur is its own three-box approximation of the same kernel; the
// exporter copies this picture and holds no rule on it, so a true Gaussian is the closer to the intent.
func blurMask(mask []bool, w, h int, feather float64) []uint8 {
	out := make([]uint8, w*h)
	if feather <= 0 {
		for i, m := range mask {
			if m {
				out[i] = 255
			}
		}
		return out
	}
	r := int(math.Ceil(3 * feather))
	weights := make([]float64, 2*r+1)
	var sum float64
	for i := range weights {
		d := float64(i - r)
		weights[i] = math.Exp(-d * d / (2 * feather * feather))
		sum += weights[i]
	}
	for i := range weights {
		weights[i] /= sum
	}
	src := make([]float64, w*h)
	for i, m := range mask {
		if m {
			src[i] = 1
		}
	}
	tmp := make([]float64, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var acc float64
			for d := -r; d <= r; d++ {
				acc += src[y*w+clampInt(x+d, 0, w-1)] * weights[d+r]
			}
			tmp[y*w+x] = acc
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var acc float64
			for d := -r; d <= r; d++ {
				acc += tmp[clampInt(y+d, 0, h-1)*w+x] * weights[d+r]
			}
			out[y*w+x] = uint8(clampByte(acc*255 + 0.5))
		}
	}
	return out
}
