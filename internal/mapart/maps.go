package mapart

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"path/filepath"
	"sort"

	"github.com/pjerra/forever-agent/internal/blp"
	"github.com/pjerra/forever-agent/internal/db2"
)

// maps.json is the terrain half of the map-art folder: one entry per map, each with the minimap tiles its WDT
// lists, the world rectangle those tiles cover, and the composed base picture the exporter cuts its terrain layer
// from. It is bake_maps.py's document: the add-on's MinimapTiles block replaced by the WDT's MAID entry 7, which
// is where the add-on got the FileDataIDs by hand.
const (
	// MapsArtWidth is the base picture's width, bake_maps.py's art_size: 2048 px. The base is the only layer
	// above 12 yd/px (the view upscales it on the way in to the fine tiles), so it has to stay the sharpest
	// picture in the folder.
	MapsArtWidth = 2048
	// MapsArtMinHeight is the shortest base picture art_size allows (map 2991 is a 72-tile island).
	MapsArtMinHeight = 64
	// mapsTileYd is tile_yd: the terrain grid's tile size, the package's TileYards.
	mapsTileYd = TileYards
)

// mapsSea is the base picture's fill outside every tile: the client's deep-water colour, bake_maps.py's
// (16, 26, 32, 255). The exporter cuts the terrain layer's alpha to the tile rects, so the sea shows only where
// a tile is missing inside the frame.
var mapsSea = color.NRGBA{R: 16, G: 26, B: 32, A: 255}

// mapsSource is maps.json's source line, naming what this bake read instead of the add-on file.
const mapsSource = "client WDT MAID minimap FileDataIDs (Map.db2 -> WdtFileDataID) + tile grid"

// mapNames are the three names bake_maps.py carries for the world maps; any other map is "map <id>" there too.
var mapNames = map[uint32]string{
	0:    "Eastern Kingdoms",
	1:    "Kalimdor",
	2991: "Zephras Isle",
}

// mapBoundsFixed are the two frames bake_maps.py pins instead of deriving them from the tile union:
//
//   - map 0 keeps the known WorldMapArea bounds, so the existing markers and the atlas art do not move
//     (EK_BOUNDS, bake_maps.py:47);
//   - map 1 uses UiMapAssignment 46724 (UiMap 1414 Kalimdor): x -11733.3..12799.9, y -19733.21..17066.6,
//     the same rectangle the client's 1002x668 Kalimdor parchment covers, so terrain and atlas share one
//     projection (FRAMES[1], bake_maps.py:53).
//
// Every other map's frame is the union of its tiles' rects. y0 is the east edge (the smaller world y) and y1
// the west edge, the exporter's convention (see H-01's contract notes).
var mapBoundsFixed = map[uint32]MapBounds{
	0: {XN: 7466.6, XS: -18933.325, Y0: -19199.9, Y1: 16000.0},
	1: {XN: 12799.9, XS: -11733.3, Y0: -19733.21, Y1: 17066.6},
}

// MapBounds is maps.json's bounds object: the world rectangle the base picture covers, x north-positive and y
// west-positive. Y0 is the east edge (min y) and Y1 the west edge (max y), as the exporter's world_rect reads
// them.
type MapBounds struct {
	XN float64 `json:"xN"`
	XS float64 `json:"xS"`
	Y0 float64 `json:"y0"`
	Y1 float64 `json:"y1"`
}

// Rect returns the bounds as the package's grid rectangle. The package's Rect names Y0 the west edge (the
// larger y) and Y1 the east edge, the opposite order, because the grid walks cells from the north-west corner.
func (b MapBounds) Rect() Rect { return Rect{XN: b.XN, XS: b.XS, Y0: b.Y1, Y1: b.Y0} }

// MapTile is one maps.json tile: the picture's file under minimap/, its FileDataID, and the world rectangle the
// tile covers on the grid.
type MapTile struct {
	File string  `json:"file"`
	Fdid uint32  `json:"fdid"`
	XN   float64 `json:"xN"`
	XS   float64 `json:"xS"`
	Y0   float64 `json:"y0"`
	Y1   float64 `json:"y1"`
}

// MapWorld is maps.json's world block: the UiMap 947 world placement of the map (frame, eight numbers
// {minX, minY, maxX, maxY, u0, v0, u1, v1}) and the land bbox of the base picture (crop, [x0, y0, x1, y1] px).
// The frame is read from UiMapAssignment, never hard-coded; the crop is land_crop's 0.5/99.5 percentile box.
type MapWorld struct {
	Frame [8]float64 `json:"frame"`
	Crop  [4]int     `json:"crop"`
}

// MapEntry is one map of maps.json. base is the folder's path to the picture the exporter copies into its
// terrain layer; art is that picture's [w, h], the size the exporter holds the terrain layer to.
type MapEntry struct {
	ID     uint32    `json:"id"`
	Name   string    `json:"name"`
	Art    [2]int    `json:"art"`
	Bounds MapBounds `json:"bounds"`
	Base   string    `json:"base"`
	Tiles  []MapTile `json:"tiles"`
	World  *MapWorld `json:"world,omitempty"`
}

// MapsDoc is maps.json, byte-compatible with bake_maps.py's json.dumps(meta): compact, no trailing newline.
type MapsDoc struct {
	Source string     `json:"source"`
	TileYd float64    `json:"tile_yd"`
	Maps   []MapEntry `json:"maps"`
}

// Maps is one bake's terrain half: the document and each map's composed base picture. Notes list what the
// client data did not hold (a tile without a minimap FileDataID, a missing CASC object, a duplicate texture),
// so a bake can print them and a reader knows why a map carries fewer tiles than its WDT.
type Maps struct {
	Doc    MapsDoc
	Worlds map[uint32]*image.NRGBA
	Notes  []string
}

// TileSink receives each distinct minimap picture once, in first-use order, while BuildMaps composes. The bake
// passes a sink that writes minimap/<fdid>.png into the output folder; a test passes nil. The sink keeps the
// pictures out of memory: a 2048-wide tile is 1 MiB decoded and the two continents hold 1724 of them.
type TileSink func(fdid uint32, img *image.NRGBA) error

// BuildMaps composes the terrain half of a bake for the Map.db2 rows given, in that order. For each map it
// reads the WDT's non-zero minimap tiles (MAID entry 7) through src, hands each distinct picture to sink, and
// paints it into the map's base picture at its world rect, over the sea fill. A tile whose FileDataID is 0 or
// that the install does not hold is skipped with a note; a tile that is present but does not decode is an error,
// because that is corrupt client data rather than a gap. A map left with no tile at all is an error naming it:
// the exporter cannot place a picture, and a silent empty map would be a wrong bake.
func BuildMaps(rows []db2.Map, wdts map[uint32]WDT, assigns []db2.UiMapAssignment, src ArtSource, sink TileSink) (*Maps, error) {
	if src == nil {
		return nil, fmt.Errorf("mapart: BuildMaps needs an art source")
	}
	m := &Maps{Worlds: make(map[uint32]*image.NRGBA, len(rows))}
	m.Doc = MapsDoc{Source: mapsSource, TileYd: mapsTileYd, Maps: make([]MapEntry, 0, len(rows))}
	seen := make(map[uint32]bool, len(rows))
	written := make(map[uint32]bool)
	for _, row := range rows {
		if seen[row.ID] {
			continue
		}
		seen[row.ID] = true
		wdt, ok := wdts[row.ID]
		if !ok {
			return nil, fmt.Errorf("map %d (%s): no WDT was read for it (Map.db2 WdtFileDataID %d)",
				row.ID, row.MapName, row.WdtFileDataID)
		}
		entry, world, notes, err := buildMapEntry(row, wdt, assigns, src, sink, written)
		m.Notes = append(m.Notes, notes...)
		if err != nil {
			return nil, err
		}
		m.Doc.Maps = append(m.Doc.Maps, entry)
		m.Worlds[entry.ID] = world
	}
	return m, nil
}

// buildMapEntry is one map's tiles, bounds, base picture and world block. written is shared across the maps of
// the bake, so a texture two maps share is written once.
func buildMapEntry(row db2.Map, wdt WDT, assigns []db2.UiMapAssignment, src ArtSource, sink TileSink,
	written map[uint32]bool) (MapEntry, *image.NRGBA, []string, error) {
	var notes []string
	tiles := wdt.tilesOf()
	keys := make([]int, 0, len(tiles))
	for key := range tiles {
		keys = append(keys, key)
	}
	sort.Ints(keys)

	rects := make([]MapTile, 0, len(keys))
	imgs := make([]*image.NRGBA, 0, len(keys))
	// One decode per distinct FileDataID: a WDT may name one picture for several tiles, and the same pixels must
	// not be decoded (or held) once per reference.
	cache := make(map[uint32]*image.NRGBA, len(keys))
	for _, key := range keys {
		t := tiles[key]
		if t.Minimap == 0 {
			notes = append(notes, fmt.Sprintf("map %d tile %d (row %d col %d): no minimap FileDataID; skipped",
				row.ID, key, t.Row, t.Col))
			continue
		}
		img, ok := cache[t.Minimap]
		if !ok {
			var err error
			img, ok, err = decodeMinimap(src, t.Minimap)
			if err != nil {
				return MapEntry{}, nil, notes, fmt.Errorf("map %d tile %d (row %d col %d): minimap FileDataID %d: %w",
					row.ID, key, t.Row, t.Col, t.Minimap, err)
			}
			if !ok {
				notes = append(notes, fmt.Sprintf("map %d tile %d (row %d col %d): minimap FileDataID %d is not installed; skipped",
					row.ID, key, t.Row, t.Col, t.Minimap))
				continue
			}
			cache[t.Minimap] = img
		}
		xn, xs, y0, y1 := mapTileRect(t)
		dup := written[t.Minimap]
		if sink != nil && !dup {
			if err := sink(t.Minimap, img); err != nil {
				return MapEntry{}, nil, notes, err
			}
		}
		if dup {
			notes = append(notes, fmt.Sprintf("map %d tile %d: minimap FileDataID %d is already in the folder; the file is shared",
				row.ID, key, t.Minimap))
		}
		written[t.Minimap] = true
		rects = append(rects, MapTile{
			File: fmt.Sprintf("%d.png", t.Minimap),
			Fdid: t.Minimap,
			XN:   xn, XS: xs, Y0: y0, Y1: y1,
		})
		imgs = append(imgs, img)
	}
	if len(rects) == 0 {
		return MapEntry{}, nil, notes, fmt.Errorf("map %d (%s): the WDT lists no minimap tile to bake", row.ID, row.MapName)
	}

	bounds, ok := mapBoundsFixed[row.ID]
	if !ok {
		bounds = tileUnion(rects)
	}
	art := mapArtSize(bounds)
	world := image.NewNRGBA(image.Rect(0, 0, art[0], art[1]))
	fillImage(world, mapsSea)
	for i, t := range rects {
		paintTile(world, bounds, art, t, imgs[i])
	}

	entry := MapEntry{
		ID:     row.ID,
		Name:   mapName(row),
		Art:    art,
		Bounds: bounds,
		Base:   fmt.Sprintf("/map/world_%d.png", row.ID),
		Tiles:  rects,
	}
	if frame, ok := worldFrame947(assigns, row.ID); ok {
		entry.World = &MapWorld{Frame: frame, Crop: landCrop(world)}
	} else {
		notes = append(notes, fmt.Sprintf("map %d: no UiMapAssignment row for UiMap %d (the world frame); maps.json has no world block and the exporter will not export it by default",
			row.ID, ParchmentUiMap))
	}
	return entry, world, notes, nil
}

// mapName is bake_maps.py's NAMES table, with its own fallback ("map <id>") for every other map.
func mapName(row db2.Map) string {
	if name := mapNames[row.ID]; name != "" {
		return name
	}
	return fmt.Sprintf("map %d", row.ID)
}

// Bounds is a map's world rectangle as the package's Rect (WorldBounds for BuildShapes).
func (m *Maps) Bounds(id uint32) (Rect, bool) {
	for _, e := range m.Doc.Maps {
		if e.ID == id {
			return e.Bounds.Rect(), true
		}
	}
	return Rect{}, false
}

// Art is a map's base picture size.
func (m *Maps) Art(id uint32) ([2]int, bool) {
	for _, e := range m.Doc.Maps {
		if e.ID == id {
			return e.Art, true
		}
	}
	return [2]int{}, false
}

// mapTileRect is a WDT tile's world rect: the tile grid of mapart/types.go, in the exporter's names. A tile's
// row counts south from the north edge (x), its column east from the west edge (y). The WDT's MAID index is
// row*64+col (bake_maps.py's add-on grid is col*64+row, which is why its tile_rect reads the two the other way).
func mapTileRect(t Tile) (xn, xs, y0, y1 float64) {
	xn = (Tiles/2 - float64(t.Row)) * TileYards
	xs = (Tiles/2 - 1 - float64(t.Row)) * TileYards
	y0 = (Tiles/2 - 1 - float64(t.Col)) * TileYards
	y1 = (Tiles/2 - float64(t.Col)) * TileYards
	return xn, xs, y0, y1
}

// tileUnion is the frame of a map bake_maps.py does not pin: the union of its tiles' rects.
func tileUnion(tiles []MapTile) MapBounds {
	b := MapBounds{XN: tiles[0].XN, XS: tiles[0].XS, Y0: tiles[0].Y0, Y1: tiles[0].Y1}
	for _, t := range tiles[1:] {
		b.XN = math.Max(b.XN, t.XN)
		b.XS = math.Min(b.XS, t.XS)
		b.Y0 = math.Min(b.Y0, t.Y0)
		b.Y1 = math.Max(b.Y1, t.Y1)
	}
	return b
}

// mapArtSize is bake_maps.py's art_size: 2048 px wide, the height that keeps the bounds' aspect (so nothing is
// stretched), rounded and floored at 64 px.
func mapArtSize(b MapBounds) [2]int {
	spanX := b.XN - b.XS
	spanY := b.Y1 - b.Y0
	h := MapsArtMinHeight
	if spanY > 0 {
		h = max(MapsArtMinHeight, int(math.Round(MapsArtWidth*spanX/spanY)))
	}
	return [2]int{MapsArtWidth, h}
}

// worldFrame947 is UiMapAssignment's placement of UiMap 947 on a map as bake_maps.py's FRAME947 entry:
// {min x, min y, max x, max y, u0, v0, u1, v1} from the row's region corners and its Ui rect. The first row
// for the UiMap on the map wins, as the client's world map uses one placement.
func worldFrame947(assigns []db2.UiMapAssignment, mapID uint32) ([8]float64, bool) {
	for _, a := range assigns {
		if a.MapID != int32(mapID) || a.UiMapID != ParchmentUiMap {
			continue
		}
		x0, x1 := float64(a.Region[0][0]), float64(a.Region[1][0])
		y0, y1 := float64(a.Region[0][1]), float64(a.Region[1][1])
		return [8]float64{
			math.Min(x0, x1), math.Min(y0, y1), math.Max(x0, x1), math.Max(y0, y1),
			float64(a.UiMin[0]), float64(a.UiMin[1]), float64(a.UiMax[0]), float64(a.UiMax[1]),
		}, true
	}
	return [8]float64{}, false
}

// worldToArt is the page's worldToArt (bake_atlas_fill.py:41, verbatim): a world point as a pixel of the base
// picture. u counts right from the west edge, v down from the north edge.
func worldToArt(b MapBounds, art [2]int, x, y float64) (u, v float64) {
	u = (y - b.Y1) / (b.Y0 - b.Y1) * float64(art[0])
	v = (x - b.XN) / (b.XS - b.XN) * float64(art[1])
	return u, v
}

// paintTile paints one minimap tile into the base picture: the tile's world rect as a pixel rect (bake_maps.py's
// bake_base, rounded edges and a minimum of one pixel), the picture scaled to it, composited over the sea.
func paintTile(dst *image.NRGBA, b MapBounds, art [2]int, t MapTile, img *image.NRGBA) {
	u0, v0 := worldToArt(b, art, t.XN, t.Y0)
	u1, v1 := worldToArt(b, art, t.XS, t.Y1)
	if u1 < u0 {
		u0, u1 = u1, u0
	}
	if v1 < v0 {
		v0, v1 = v1, v0
	}
	w := max(1, int(math.Round(u1-u0)))
	h := max(1, int(math.Round(v1-v0)))
	scaled := scaleRGBA(img, w, h)
	alphaComposite(dst, scaled, int(math.Round(u0)), int(math.Round(v0)))
}

// landCrop is bake_maps.py's land_crop: the land bbox of a sea-filled base at the 0.5/99.5 percentile of
// brightness above 0.18, as [x0, y0, x1, y1] in the picture's own pixels. The percentile box, not the extreme
// pixels, so one stray island cannot span the frame.
func landCrop(img *image.NRGBA) [4]int {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	cols := make([]int, w)
	rows := make([]int, h)
	// 0.18 * 255 = 45.9, so a channel of 46 and up is land (the float test max(r,g,b)/255 > 0.18).
	const bright = 46
	for y := 0; y < h; y++ {
		row := img.Pix[y*img.Stride:]
		for x := 0; x < w; x++ {
			p := row[x*4:]
			if max(int(p[0]), int(p[1]), int(p[2])) >= bright {
				cols[x]++
				rows[y]++
			}
		}
	}
	x0 := histogramPercentile(cols, 0.5)
	y0 := histogramPercentile(rows, 0.5)
	x1 := histogramPercentile(cols, 99.5)
	y1 := histogramPercentile(rows, 99.5)
	return [4]int{
		int(math.Round(x0)), int(math.Round(y0)),
		int(math.Round(x1)), int(math.Round(y1)),
	}
}

// histogramPercentile is numpy's default (linear) percentile over the index sequence hist describes: hist[i]
// is how many samples equal i. Zero samples answer 0, as numpy's percentile of an empty array is not reached
// here (a base picture always has sea).
func histogramPercentile(hist []int, p float64) float64 {
	n := 0
	for _, c := range hist {
		n += c
	}
	if n == 0 {
		return 0
	}
	k := float64(n-1) * p / 100
	lo := int(math.Floor(k))
	frac := k - float64(lo)
	at := func(i int) float64 {
		if i >= n {
			i = n - 1
		}
		seen := 0
		for v, c := range hist {
			seen += c
			if seen > i {
				return float64(v)
			}
		}
		return float64(len(hist) - 1)
	}
	return at(lo) + frac*(at(lo+1)-at(lo))
}

// decodeMinimap reads and decodes one minimap texture. ok is false for a texture the install does not hold; a
// texture that is present but does not decode is an error (corrupt client data, not a gap).
// maxMinimapSide bounds a texture's dimensions before it is decoded. A 1.12 minimap tile is 256x256 and the BLP
// decoder accepts up to 8192 a side (256 MiB of RGBA), so one WDT slot that names something else would cost the
// whole bake's memory rather than one tile's. 512 accepts a doubled tile and caps a map at 1 MiB a picture.
const maxMinimapSide = 512

func decodeMinimap(src ArtSource, fdid uint32) (*image.NRGBA, bool, error) {
	raw, err := src.ReadFileDataID(fdid)
	if err != nil {
		return nil, false, nil
	}
	w, h, err := blp.Size(raw)
	if err != nil {
		return nil, false, fmt.Errorf("does not decode as a BLP: %w", err)
	}
	if w > maxMinimapSide || h > maxMinimapSide {
		return nil, false, fmt.Errorf("is %dx%d, larger than a minimap tile may be (%d a side); not decoded",
			w, h, maxMinimapSide)
	}
	img, derr := blp.Decode(raw)
	if derr != nil {
		return nil, false, fmt.Errorf("does not decode as a BLP: %w", derr)
	}
	return img, true, nil
}

// fillImage fills img with one colour.
func fillImage(img *image.NRGBA, c color.NRGBA) {
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i+0] = c.R
		img.Pix[i+1] = c.G
		img.Pix[i+2] = c.B
		img.Pix[i+3] = c.A
	}
}

// alphaComposite composites src over dst at (ax, ay), clipped to dst: PIL's Image.alpha_composite, in straight
// (non-premultiplied) 8-bit math. A source pixel that lands outside dst is dropped.
func alphaComposite(dst *image.NRGBA, src *image.NRGBA, ax, ay int) {
	db := dst.Bounds()
	sb := src.Bounds()
	for sy := 0; sy < sb.Dy(); sy++ {
		dy := ay + sy
		if dy < db.Min.Y || dy >= db.Max.Y {
			continue
		}
		for sx := 0; sx < sb.Dx(); sx++ {
			dx := ax + sx
			if dx < db.Min.X || dx >= db.Max.X {
				continue
			}
			s := src.Pix[sy*src.Stride+sx*4:]
			sa := int(s[3])
			if sa == 0 {
				continue
			}
			d := dst.Pix[(dy-db.Min.Y)*dst.Stride+(dx-db.Min.X)*4:]
			if sa == 255 {
				d[0], d[1], d[2], d[3] = s[0], s[1], s[2], 255
				continue
			}
			da := int(d[3])
			ia := 255 - sa
			outA := sa + (da*ia+127)/255
			for c := 0; c < 3; c++ {
				v := int(s[c])*sa + (int(d[c])*da*ia+127)/255
				if outA > 0 {
					v = (v + outA/2) / outA
				}
				d[c] = uint8(min(255, v))
			}
			d[3] = uint8(outA)
		}
	}
}

// scaleRGBA scales a picture to w x h with the package's own deterministic filter: an exact area average when
// shrinking (the minimap tiles are 512 px and land at 30-60 px on a 2048 px base, so a box filter is both right
// and cheap), bilinear when growing. bake_maps.py uses PIL's LANCZOS; the box filter is the same idea without
// the ringing, and the exporter holds no size or content rule on this picture.
// cropNRGBA returns the fractional sub-rectangle (fx0, fy0)-(fx1, fy1) of src, rounded outward to whole pixels:
// the source window a destination cell clipped to the canvas actually covers.
func cropNRGBA(src *image.NRGBA, fx0, fy0, fx1, fy1 float64) *image.NRGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw == 0 || sh == 0 {
		return image.NewNRGBA(image.Rect(0, 0, 1, 1))
	}
	x0 := min(max(int(math.Floor(fx0*float64(sw))), 0), sw-1)
	y0 := min(max(int(math.Floor(fy0*float64(sh))), 0), sh-1)
	x1 := min(max(int(math.Ceil(fx1*float64(sw))), x0+1), sw)
	y1 := min(max(int(math.Ceil(fy1*float64(sh))), y0+1), sh)
	dst := image.NewNRGBA(image.Rect(0, 0, x1-x0, y1-y0))
	for y := y0; y < y1; y++ {
		copy(dst.Pix[(y-y0)*dst.Stride:], src.Pix[y*src.Stride+x0*4:y*src.Stride+x1*4])
	}
	return dst
}

func scaleRGBA(src *image.NRGBA, w, h int) *image.NRGBA {
	if w <= 0 || h <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, 0, 0))
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw == 0 || sh == 0 {
		return image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	if w >= sw || h >= sh {
		return scaleBilinear(src, w, h)
	}
	return scaleBox(src, w, h)
}

// scaleBox is the exact area average: every destination pixel is the mean of the source pixels its cell covers,
// weighted by the overlap of a fractional edge.
func scaleBox(src *image.NRGBA, w, h int) *image.NRGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))

	// Horizontal pass: sh rows of w pixels, float32 per channel.
	tmp := make([]float32, sh*w*4)
	for y := 0; y < sh; y++ {
		row := src.Pix[y*src.Stride:]
		for x := 0; x < w; x++ {
			x0 := float64(x) * float64(sw) / float64(w)
			x1 := float64(x+1) * float64(sw) / float64(w)
			var r, g, b, a, sum float64
			for i := int(math.Floor(x0)); i < int(math.Ceil(x1)); i++ {
				if i < 0 || i >= sw {
					continue
				}
				overlap := math.Min(x1, float64(i+1)) - math.Max(x0, float64(i))
				if overlap <= 0 {
					continue
				}
				p := row[i*4:]
				r += float64(p[0]) * overlap
				g += float64(p[1]) * overlap
				b += float64(p[2]) * overlap
				a += float64(p[3]) * overlap
				sum += overlap
			}
			at := (y*w + x) * 4
			if sum > 0 {
				tmp[at+0] = float32(r / sum)
				tmp[at+1] = float32(g / sum)
				tmp[at+2] = float32(b / sum)
				tmp[at+3] = float32(a / sum)
			}
		}
	}
	for y := 0; y < h; y++ {
		y0 := float64(y) * float64(sh) / float64(h)
		y1 := float64(y+1) * float64(sh) / float64(h)
		for x := 0; x < w; x++ {
			var r, g, b, a, sum float64
			for j := int(math.Floor(y0)); j < int(math.Ceil(y1)); j++ {
				if j < 0 || j >= sh {
					continue
				}
				overlap := math.Min(y1, float64(j+1)) - math.Max(y0, float64(j))
				if overlap <= 0 {
					continue
				}
				at := (j*w + x) * 4
				r += float64(tmp[at+0]) * overlap
				g += float64(tmp[at+1]) * overlap
				b += float64(tmp[at+2]) * overlap
				a += float64(tmp[at+3]) * overlap
				sum += overlap
			}
			at := y*dst.Stride + x*4
			if sum > 0 {
				dst.Pix[at+0] = clampByte(r/sum + 0.5)
				dst.Pix[at+1] = clampByte(g/sum + 0.5)
				dst.Pix[at+2] = clampByte(b/sum + 0.5)
				dst.Pix[at+3] = clampByte(a/sum + 0.5)
			}
		}
	}
	return dst
}

// scaleBilinear samples the source at the destination pixel's centre with a 2x2 bilinear filter.
func scaleBilinear(src *image.NRGBA, w, h int) *image.NRGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		fy := (float64(y)+0.5)*float64(sh)/float64(h) - 0.5
		y0 := int(math.Floor(fy))
		ty := fy - float64(y0)
		for x := 0; x < w; x++ {
			fx := (float64(x)+0.5)*float64(sw)/float64(w) - 0.5
			x0 := int(math.Floor(fx))
			tx := fx - float64(x0)
			var acc [4]float64
			for dy := 0; dy < 2; dy++ {
				sy := clampInt(y0+dy, 0, sh-1)
				wy := ty
				if dy == 0 {
					wy = 1 - ty
				}
				for dx := 0; dx < 2; dx++ {
					sx := clampInt(x0+dx, 0, sw-1)
					wx := tx
					if dx == 0 {
						wx = 1 - tx
					}
					p := src.Pix[sy*src.Stride+sx*4:]
					wt := wx * wy
					for c := 0; c < 4; c++ {
						acc[c] += float64(p[c]) * wt
					}
				}
			}
			at := y*dst.Stride + x*4
			for c := 0; c < 4; c++ {
				dst.Pix[at+c] = clampByte(acc[c] + 0.5)
			}
		}
	}
	return dst
}

// clampByte rounds and clamps a channel value to 0..255.
func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v)
}

// Write writes each base picture to dir/world_<id>.png and the entries to dir/maps.json. The minimap pictures
// are the sink's (see TileSink), not this method's: they are written as they are decoded, which keeps them out
// of memory.
func (m *Maps) Write(dir string) error {
	ids := make([]uint32, 0, len(m.Worlds))
	for id := range m.Worlds {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		if err := writeArtPNG(filepath.Join(dir, fmt.Sprintf("world_%d.png", id)), m.Worlds[id]); err != nil {
			return err
		}
	}
	if m.Doc.Maps == nil {
		m.Doc.Maps = []MapEntry{}
	}
	return writeJSON(filepath.Join(dir, "maps.json"), m.Doc)
}
