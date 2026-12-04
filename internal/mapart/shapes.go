package mapart

import (
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/db2"
)

// zone_shapes.json's fixed numbers: the 33.3333-yard area raster, the Douglas-Peucker tolerances and the ring
// area floors, all as bake_zone_shapes.py has them. The client and the bake agree on the chunk size to four
// decimals (TileYards is 533.33333333), so the document keeps the bake's literal.
const (
	// ShapesChunk is the world size of the raster's 32x32 frame in yards, the document's "chunk".
	ShapesChunk = 533.3333
	// DefaultShapeTolerance is the ring tolerance of a raster zone in yards.
	DefaultShapeTolerance = 18.0
	// DefaultCityTolerance is the ring tolerance of a city footprint in yards.
	DefaultCityTolerance = 8.0
	// DefaultSeaThreshold is the share of a 33-yard cell that must be sea art before it can be trimmed.
	DefaultSeaThreshold = 0.5
	// MinZoneRingArea and MinCityRingArea drop specks, in square yards.
	MinZoneRingArea = 900.0
	MinCityRingArea = 30.0
	// CityCell is the cell size of a city picture, yards.
	CityCell = 3.0
	// farPartGap is how far an islet may sit from a zone's largest part and still be kept, in cells.
	farPartGap = 2
)

// shapesSource is the document's source line. Unlike the Python bake's, it names the client raster this one is
// built from rather than the add-on table.
const shapesSource = "ADT MCNK areaid raster (33.3333 yd) + UiMapAssignment; cities 1455/1458 from city/<uiMap>.png or their assignment rect"

// CityUiMaps are the two capitals the client's area raster does not carry, so they are drawn from their own
// pictures or, without one, from their UiMapAssignment rectangle.
var CityUiMaps = []uint32{1455, 1458}

// ShapesOptions are the bake's knobs and its inputs from the rest of the pipeline. A nil path function turns
// its feature off; a zero tolerance or threshold takes the Python bake's default.
type ShapesOptions struct {
	// Tol is the raster zones' Douglas-Peucker tolerance in yards (default 18).
	Tol float64
	// CityTol is the cities' tolerance (default 8).
	CityTol float64
	// SeaThreshold is the share of a cell that must be sea art to call the cell sea (default 0.5).
	SeaThreshold float64
	// NoSeaTrim bakes the raw raster, sea included, as `--no-sea-trim` does.
	NoSeaTrim bool
	// WorldPath is the drawn base picture of a map, `world_<id>.png`. The sea trim reads it; without it the
	// trim is off and sea_trim says so.
	WorldPath func(mapID uint32) string
	// WorldBounds is the world rectangle the base picture covers, which is maps.json's bounds for that map.
	// A nil function means the whole 32x32-tile frame.
	WorldBounds func(mapID uint32) (Rect, bool)
	// MobsPath is a map's spawn dump (`mobs*.json`): a cell holding a spawn is never trimmed.
	MobsPath func(mapID uint32) string
	// CityPath is a city's walk picture, `city/<uiMap>.png`.
	CityPath func(uiMap uint32) string
}

// withDefaults fills the Python bake's defaults into zero fields.
func (o ShapesOptions) withDefaults() ShapesOptions {
	if o.Tol <= 0 {
		o.Tol = DefaultShapeTolerance
	}
	if o.CityTol <= 0 {
		o.CityTol = DefaultCityTolerance
	}
	if o.SeaThreshold <= 0 {
		o.SeaThreshold = DefaultSeaThreshold
	}
	return o
}

// SeaTrim is the document's sea_trim block.
type SeaTrim struct {
	Enabled bool    `json:"enabled"`
	Thresh  float64 `json:"thresh"`
	Dropped int     `json:"dropped"`
	Note    string  `json:"note,omitempty"`
}

// ZoneShape is one zone's geometry: closed rings in world yards ([x, y] pairs, first vertex not repeated), the
// number of raster cells the rings were traced from, and the vertex total. A city shape carries city and the
// cell size, and shape says whether its ring came from the picture or from the assignment rectangle.
type ZoneShape struct {
	Rings        [][][2]float64 `json:"rings"`
	Cells        int            `json:"cells"`
	Points       int            `json:"points"`
	Dropped      int            `json:"dropped"`
	PartsDropped int            `json:"parts_dropped"`
	City         bool           `json:"city,omitempty"`
	Cell         float64        `json:"cell,omitempty"`
	Shape        string         `json:"shape,omitempty"`
}

// MapShapes is one map's hover raster and zone rings. A row absent from Rows is all zeros.
type MapShapes struct {
	Rows  orderedMap[[]int32]    `json:"rows"`
	Zones orderedMap[*ZoneShape] `json:"zones"`
}

// ShapesDoc is zone_shapes.json.
type ShapesDoc struct {
	Source  string                 `json:"source"`
	Chunk   float64                `json:"chunk"`
	Grid    int                    `json:"grid"`
	Tol     float64                `json:"tol"`
	Maps    orderedMap[*MapShapes] `json:"maps"`
	SeaTrim SeaTrim                `json:"sea_trim"`
}

// WriteFile writes the document to path as compact JSON, the bytes the exporter copies.
func (d *ShapesDoc) WriteFile(path string) error { return writeJSON(path, d) }

// BuildShapes ports bake_zone_shapes.py's raster half: for every map it resolves each MCNK cell's area id to a
// UiMap (AreaMap), writes the 1024 x 1024 hover raster as per-row runs, then traces and simplifies each zone's
// cells into rings. Sea trim drops a zone's open-sea cells that hold no spawn; drop_far_parts keeps the zone's
// largest body plus islets within two cells of it. The capitals in CityUiMaps are added from their pictures or
// their assignment rectangles.
func BuildShapes(grids []*MapGrid, areaMap *AreaMap, assigns []db2.UiMapAssignment, opts ShapesOptions) (*ShapesDoc, error) {
	opt := opts.withDefaults()
	if areaMap == nil {
		return nil, fmt.Errorf("mapart: BuildShapes needs an AreaMap")
	}
	doc := &ShapesDoc{
		Source: shapesSource,
		Chunk:  ShapesChunk,
		Grid:   Cells,
		Tol:    opt.Tol,
		Maps:   make(orderedMap[*MapShapes], 0, len(grids)),
	}
	ordered := append([]*MapGrid(nil), grids...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })

	cityAssign := make(map[uint32]db2.UiMapAssignment, len(CityUiMaps))
	for _, a := range assigns {
		if a.UiMapID == 0 {
			continue
		}
		if _, seen := cityAssign[a.UiMapID]; !seen {
			cityAssign[a.UiMapID] = a
		}
	}

	notes := make([]string, 0, 2)
	enabled := false
	for _, g := range ordered {
		if g == nil {
			return nil, fmt.Errorf("mapart: BuildShapes got a nil grid")
		}
		if len(g.Cells) != Cells*Cells {
			return nil, fmt.Errorf("mapart: grid %d has %d cells; want %d", g.ID, len(g.Cells), Cells*Cells)
		}
		shapes, note, dropped, trimmed := buildMapShapes(g, areaMap, opt)
		if trimmed {
			enabled = true
			doc.SeaTrim.Dropped += dropped
		}
		if note != "" {
			notes = append(notes, note)
		}
		doc.Maps = append(doc.Maps, orderedKV[*MapShapes]{Key: strconv.FormatUint(uint64(g.ID), 10), Val: shapes})
	}

	for _, uid := range CityUiMaps {
		a, ok := cityAssign[uid]
		if !ok {
			notes = append(notes, fmt.Sprintf("city %d has no UiMapAssignment row", uid))
			continue
		}
		rect, ok := assignmentRect(a)
		if !ok || rect.XN <= rect.XS || rect.Y0 <= rect.Y1 {
			notes = append(notes, fmt.Sprintf("city %d has no usable UiMapAssignment rectangle", uid))
			continue
		}
		shapes := ensureMapShapes(&doc.Maps, a.MapID)
		shapes.Zones = setZoneShape(shapes.Zones, uid, buildCityShape(uid, rect, opt))
	}

	doc.SeaTrim.Enabled = !opt.NoSeaTrim && enabled
	if opt.NoSeaTrim {
		doc.SeaTrim.Note = "sea trim off (NoSeaTrim)"
	} else if len(notes) > 0 {
		doc.SeaTrim.Note = strings.Join(notes, "; ")
	}
	doc.SeaTrim.Thresh = opt.SeaThreshold
	return doc, nil
}

// buildMapShapes is one map's raster, sea trim and rings. It returns the map's sea-trim note ("" when the trim
// ran or was off by request), the number of zone cells it dropped and whether the trim ran at all.
func buildMapShapes(g *MapGrid, areaMap *AreaMap, opt ShapesOptions) (*MapShapes, string, int, bool) {
	raster := make([]int32, Cells*Cells)
	xCentre := make([]float64, Cells)
	for r := 0; r < Cells; r++ {
		xCentre[r] = WorldEdge - (float64(r)+0.5)*CellYards
	}
	for r := 0; r < Cells; r++ {
		base := r * Cells
		x := xCentre[r]
		for c := 0; c < Cells; c++ {
			area := g.Cells[base+c]
			if area == 0 {
				continue
			}
			uiMap := areaMap.Resolve(int32(g.ID), area, x, WorldEdge-(float64(c)+0.5)*CellYards)
			if uiMap != 0 && uiMap <= math.MaxInt32 {
				raster[base+c] = int32(uiMap)
			}
		}
	}

	shapes := &MapShapes{Rows: make(orderedMap[[]int32], 0, 64), Zones: make(orderedMap[*ZoneShape], 0, 16)}
	for r := 0; r < Cells; r++ {
		runs := rleEncode(raster[r*Cells : (r+1)*Cells])
		if len(runs) == 2 && runs[0] == 0 {
			continue
		}
		shapes.Rows = append(shapes.Rows, orderedKV[[]int32]{Key: strconv.Itoa(r), Val: runs})
	}

	zoneCells := make(map[uint32][]gridPt, 16)
	uids := make([]uint32, 0, 16)
	for i, v := range raster {
		if v == 0 {
			continue
		}
		uid := uint32(v)
		if _, seen := zoneCells[uid]; !seen {
			uids = append(uids, uid)
		}
		zoneCells[uid] = append(zoneCells[uid], gridPt{r: i / Cells, c: i % Cells})
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })

	mask, note := loadSeaMask(g.ID, opt)
	dropped := 0
	for _, uid := range uids {
		cells := zoneCells[uid]
		cutSea := 0
		if mask != nil {
			keep := make([]gridPt, 0, len(cells))
			for _, p := range cells {
				i := p.r*Cells + p.c
				if mask.open[i] && float64(mask.frac[i]) >= opt.SeaThreshold && !mask.spawn[i] {
					cutSea++
					continue
				}
				keep = append(keep, p)
			}
			cells = keep
			dropped += cutSea
		}
		before := len(cells)
		cells = dropFarParts(cells, farPartGap)
		rings := make([][][2]float64, 0, 4)
		for _, ring := range traceCells(cells) {
			pts := simplifyRing(ringWorld(ring), opt.Tol)
			if len(pts) >= 3 && math.Abs(ringArea(pts)) >= MinZoneRingArea {
				rings = append(rings, pts)
			}
		}
		points := 0
		for _, r := range rings {
			points += len(r)
		}
		shapes.Zones = append(shapes.Zones, orderedKV[*ZoneShape]{
			Key: strconv.FormatUint(uint64(uid), 10),
			Val: &ZoneShape{Rings: rings, Cells: len(cells), Points: points, Dropped: cutSea, PartsDropped: before - len(cells)},
		})
	}
	return shapes, note, dropped, mask != nil
}

// buildCityShape is one capital: the picture's opaque footprint traced on the 3-yard cell grid, or the
// assignment rectangle as a four-point ring when there is no picture.
func buildCityShape(uid uint32, rect Rect, opt ShapesOptions) *ZoneShape {
	out := &ZoneShape{City: true, Cell: CityCell, Shape: "rect"}
	var rings [][][2]float64
	if opt.CityPath != nil {
		if path := opt.CityPath(uid); path != "" {
			if img, err := readPNG(path); err == nil {
				cells := cityCellsFromImage(img, rect)
				out.Cells = len(cells)
				out.Shape = "png"
				for _, ring := range traceCells(cells) {
					pts := simplifyRing(cityRingWorld(ring, rect), opt.CityTol)
					if len(pts) >= 3 && math.Abs(ringArea(pts)) >= MinCityRingArea {
						rings = append(rings, pts)
					}
				}
			}
		}
	}
	if out.Shape == "rect" {
		rings = [][][2]float64{{ // the traced rings' winding: north-east, north-west, south-west, south-east
			{round1(rect.XN), round1(rect.Y0)},
			{round1(rect.XN), round1(rect.Y1)},
			{round1(rect.XS), round1(rect.Y1)},
			{round1(rect.XS), round1(rect.Y0)},
		}}
		out.Cells = int(math.Ceil((rect.XN-rect.XS)/CityCell)) * int(math.Ceil((rect.Y0-rect.Y1)/CityCell))
	}
	out.Rings = rings
	out.Points = 0
	for _, r := range rings {
		out.Points += len(r)
	}
	return out
}

// ensureMapShapes finds map id's entry, adding one in id order when the map has no grid of its own (a capital
// picture can exist for a map whose terrain the caller did not pass).
func ensureMapShapes(maps *orderedMap[*MapShapes], id int32) *MapShapes {
	key := strconv.FormatInt(int64(id), 10)
	for _, kv := range *maps {
		if kv.Key == key {
			return kv.Val
		}
	}
	shapes := &MapShapes{Rows: make(orderedMap[[]int32], 0), Zones: make(orderedMap[*ZoneShape], 0)}
	pos := len(*maps)
	for i, kv := range *maps {
		n, err := strconv.Atoi(kv.Key)
		if err == nil && n > int(id) {
			pos = i
			break
		}
	}
	*maps = append(*maps, orderedKV[*MapShapes]{})
	copy((*maps)[pos+1:], (*maps)[pos:])
	(*maps)[pos] = orderedKV[*MapShapes]{Key: key, Val: shapes}
	return shapes
}

// setZoneShape sets zones[uiMap] to shape, replacing an entry the raster already gave that UiMap (a capital
// whose area cells the raster carries is drawn from its picture, as the Python bake's cities are).
func setZoneShape(zones orderedMap[*ZoneShape], uiMap uint32, shape *ZoneShape) orderedMap[*ZoneShape] {
	key := strconv.FormatUint(uint64(uiMap), 10)
	for i, kv := range zones {
		if kv.Key == key {
			zones[i].Val = shape
			return zones
		}
	}
	pos := len(zones)
	for i, kv := range zones {
		n, err := strconv.Atoi(kv.Key)
		if err == nil && n > int(uiMap) {
			pos = i
			break
		}
	}
	zones = append(zones, orderedKV[*ZoneShape]{})
	copy(zones[pos+1:], zones[pos:])
	zones[pos] = orderedKV[*ZoneShape]{Key: key, Val: shape}
	return zones
}

// rleEncode turns one raster row into [uiMap, run, uiMap, run, ...]; the runs add up to the row's length.
func rleEncode(row []int32) []int32 {
	out := make([]int32, 0, 16)
	for i := 0; i < len(row); {
		j := i + 1
		for j < len(row) && row[j] == row[i] {
			j++
		}
		out = append(out, row[i], int32(j-i))
		i = j
	}
	return out
}

// rleDecode expands [uiMap, run, ...] back to a row of width cells.
func rleDecode(runs []int32, width int) ([]int32, error) {
	if len(runs)%2 != 0 {
		return nil, fmt.Errorf("mapart: %d run values, want pairs", len(runs))
	}
	out := make([]int32, 0, width)
	for i := 0; i+1 < len(runs); i += 2 {
		n := int(runs[i+1])
		if n < 0 || len(out)+n > width {
			return nil, fmt.Errorf("mapart: run %d of %d cells overflows a row of %d", i/2, n, width)
		}
		for k := 0; k < n; k++ {
			out = append(out, runs[i])
		}
	}
	if len(out) != width {
		return nil, fmt.Errorf("mapart: runs decode to %d cells, want %d", len(out), width)
	}
	return out, nil
}

// gridPt is a raster cell (r, c), and also a lattice point of the same index space: the corner north-west of
// the cell with that index.
type gridPt struct{ r, c int }

// less orders points by row, then column.
func (p gridPt) less(q gridPt) bool {
	if p.r != q.r {
		return p.r < q.r
	}
	return p.c < q.c
}

// dropFarParts keeps the largest 8-connected part of cells plus every part within gap cells of it, in the
// cells' original order. It is bake_zone_shapes.py's drop_far_parts: a zone rectangle that also covers a
// detached island stops claiming it.
func dropFarParts(cells []gridPt, gap int) []gridPt {
	if len(cells) <= 1 {
		return cells
	}
	have := make(map[gridPt]bool, len(cells))
	for _, p := range cells {
		have[p] = true
	}
	seen := make(map[gridPt]bool, len(cells))
	comps := make([][]gridPt, 0, 4)
	for _, start := range cells {
		if seen[start] {
			continue
		}
		seen[start] = true
		stack := []gridPt{start}
		comp := make([]gridPt, 0, 16)
		for len(stack) > 0 {
			v := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			comp = append(comp, v)
			for dr := -1; dr <= 1; dr++ {
				for dc := -1; dc <= 1; dc++ {
					n := gridPt{v.r + dr, v.c + dc}
					if have[n] && !seen[n] {
						seen[n] = true
						stack = append(stack, n)
					}
				}
			}
		}
		comps = append(comps, comp)
	}
	if len(comps) <= 1 {
		return cells
	}
	sort.SliceStable(comps, func(i, j int) bool {
		if len(comps[i]) != len(comps[j]) {
			return len(comps[i]) > len(comps[j])
		}
		return comps[i][0].less(comps[j][0])
	})
	halo := make(map[gridPt]bool, len(comps[0])*4)
	for _, p := range comps[0] {
		for dr := -gap; dr <= gap; dr++ {
			for dc := -gap; dc <= gap; dc++ {
				halo[gridPt{p.r + dr, p.c + dc}] = true
			}
		}
	}
	keep := make(map[gridPt]bool, len(cells))
	for _, p := range comps[0] {
		keep[p] = true
	}
	for _, comp := range comps[1:] {
		near := false
		for _, p := range comp {
			if halo[p] {
				near = true
				break
			}
		}
		if near {
			for _, p := range comp {
				keep[p] = true
			}
		}
	}
	out := make([]gridPt, 0, len(cells))
	for _, p := range cells {
		if keep[p] {
			out = append(out, p)
		}
	}
	return out
}

// traceCells is bake_zone_shapes.py's trace_cells: every cell contributes the sides that touch a non-member,
// each side directed so the cell sits on the right of travel, and a pinch vertex takes the sharpest right
// turn, which keeps touching loops apart. Holes come out as their own rings. Rings are closed implicitly; the
// repeated first vertex is not in the result.
func traceCells(cells []gridPt) [][]gridPt {
	if len(cells) == 0 {
		return nil
	}
	have := make(map[gridPt]bool, len(cells))
	for _, p := range cells {
		have[p] = true
	}
	next := make(map[gridPt][]gridPt, len(cells)*2)
	add := func(a, b gridPt) { next[a] = append(next[a], b) }
	for _, p := range cells {
		r, c := p.r, p.c
		if !have[gridPt{r - 1, c}] {
			add(gridPt{r, c}, gridPt{r, c + 1}) // north side
		}
		if !have[gridPt{r, c + 1}] {
			add(gridPt{r, c + 1}, gridPt{r + 1, c + 1}) // east side
		}
		if !have[gridPt{r + 1, c}] {
			add(gridPt{r + 1, c + 1}, gridPt{r + 1, c}) // south side
		}
		if !have[gridPt{r, c - 1}] {
			add(gridPt{r + 1, c}, gridPt{r, c}) // west side
		}
	}
	starts := make([]gridPt, 0, len(next))
	for p := range next {
		starts = append(starts, p)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i].less(starts[j]) })
	var rings [][]gridPt
	for _, start := range starts {
		if _, ok := next[start]; !ok {
			continue
		}
		ring := []gridPt{start}
		cur := start
		var prev gridPt
		havePrev := false
		for {
			outs := next[cur]
			if len(outs) == 0 {
				break
			}
			var nv gridPt
			if len(outs) == 1 {
				nv = outs[0]
				delete(next, cur)
			} else {
				dr, dc := 0, 0
				if havePrev {
					dr, dc = prev.r, prev.c
				}
				// Right turn in (c, r) screen space, then straight, then left, then back.
				want := [4][2]int{{-dc, dr}, {dr, dc}, {dc, -dr}, {-dr, -dc}}
				pick := -1
				for _, w := range want {
					cand := gridPt{cur.r + w[0], cur.c + w[1]}
					for i, o := range outs {
						if o == cand {
							pick = i
							break
						}
					}
					if pick >= 0 {
						break
					}
				}
				if pick < 0 {
					pick = 0
				}
				nv = outs[pick]
				outs = append(outs[:pick], outs[pick+1:]...)
				if len(outs) == 0 {
					delete(next, cur)
				} else {
					next[cur] = outs
				}
			}
			prev = gridPt{nv.r - cur.r, nv.c - cur.c}
			havePrev = true
			ring = append(ring, nv)
			cur = nv
			if cur == start {
				break
			}
		}
		if len(ring) >= 4 {
			rings = append(rings, ring[:len(ring)-1])
		}
	}
	sort.SliceStable(rings, func(i, j int) bool {
		ai, aj := math.Abs(ringArea(ringWorld(rings[i]))), math.Abs(ringArea(ringWorld(rings[j])))
		if ai != aj {
			return ai > aj
		}
		return rings[i][0].less(rings[j][0])
	})
	return rings
}

// ringWorld maps lattice points to world [x, y] yards, one decimal, as the bake records them. x is the north
// edge of the lattice row and y the west edge of the lattice column.
func ringWorld(ring []gridPt) [][2]float64 {
	pts := make([][2]float64, len(ring))
	for i, p := range ring {
		pts[i] = [2]float64{
			round1(WorldEdge - float64(p.r)*CellYards),
			round1(WorldEdge - float64(p.c)*CellYards),
		}
	}
	return pts
}

// cityRingWorld maps a city lattice point to the world corner its 3-yard cells start at: the rectangle's north
// edge runs along lattice row 0 and its west edge along column 0.
func cityRingWorld(ring []gridPt, rect Rect) [][2]float64 {
	pts := make([][2]float64, len(ring))
	for i, p := range ring {
		pts[i] = [2]float64{
			round1(rect.XN - float64(p.r)*CityCell),
			round1(rect.Y0 - float64(p.c)*CityCell),
		}
	}
	return pts
}

// simplifyRing is bake_zone_shapes.py's simplify_ring: Douglas-Peucker on a closed ring, split at the point
// farthest from the first one. A ring of fewer than five points is returned unchanged.
func simplifyRing(pts [][2]float64, tol float64) [][2]float64 {
	n := len(pts)
	if n < 5 {
		return pts
	}
	x0, y0 := pts[0][0], pts[0][1]
	far, fd := 0, -1.0
	for i := 1; i < n; i++ {
		dx, dy := pts[i][0]-x0, pts[i][1]-y0
		if d := dx*dx + dy*dy; d > fd {
			fd, far = d, i
		}
	}
	a := dpOpen(pts[:far+1], tol)
	b := append(append(make([][2]float64, 0, n-far+1), pts[far:]...), pts[0])
	b = dpOpen(b, tol)
	out := append(append(make([][2]float64, 0, len(a)+len(b)), a...), b[1:]...)
	if len(out) > 0 && out[len(out)-1] == out[0] {
		out = out[:len(out)-1]
	}
	if len(out) < 3 {
		return pts
	}
	return out
}

// dpOpen is iterative Douglas-Peucker on an open chain.
func dpOpen(pts [][2]float64, tol float64) [][2]float64 {
	if len(pts) < 3 {
		return pts
	}
	keep := make([]bool, len(pts))
	keep[0], keep[len(pts)-1] = true, true
	stack := [][2]int{{0, len(pts) - 1}}
	for len(stack) > 0 {
		a, b := stack[len(stack)-1][0], stack[len(stack)-1][1]
		stack = stack[:len(stack)-1]
		if b <= a+1 {
			continue
		}
		ax, ay := pts[a][0], pts[a][1]
		bx, by := pts[b][0], pts[b][1]
		dx, dy := bx-ax, by-ay
		seg2 := dx*dx + dy*dy
		best, bi := -1.0, -1
		for i := a + 1; i < b; i++ {
			px, py := pts[i][0], pts[i][1]
			var d2 float64
			if seg2 == 0 {
				d2 = (px-ax)*(px-ax) + (py-ay)*(py-ay)
			} else {
				u := ((px-ax)*dx + (py-ay)*dy) / seg2
				if u < 0 {
					u = 0
				} else if u > 1 {
					u = 1
				}
				qx, qy := ax+u*dx, ay+u*dy
				d2 = (px-qx)*(px-qx) + (py-qy)*(py-qy)
			}
			if d2 > best {
				best, bi = d2, i
			}
		}
		if best > tol*tol {
			keep[bi] = true
			stack = append(stack, [2]int{a, bi}, [2]int{bi, b})
		}
	}
	out := make([][2]float64, 0, len(pts))
	for i, p := range pts {
		if keep[i] {
			out = append(out, p)
		}
	}
	return out
}

// ringArea is the shoelace area in square yards: negative for the trace's winding (the cells sit on the right
// of travel), positive for a hole.
func ringArea(pts [][2]float64) float64 {
	var s float64
	for i := range pts {
		x0, y0 := pts[i][0], pts[i][1]
		x1, y1 := pts[(i+1)%len(pts)][0], pts[(i+1)%len(pts)][1]
		s += x0*y1 - x1*y0
	}
	return s / 2
}

// seaMask is one map's sea trim: per cell the share of its centre sample that is sea art, the cells reachable
// from the map border (open sea, so a lake stays), and the cells holding a spawn.
type seaMask struct {
	frac  []float32
	open  []bool
	spawn []bool
}

// loadSeaMask builds a map's sea mask, or returns a note saying why there is none. The trim needs both the
// drawn base picture (world_<id>.png) and the spawn dump: without a spawn list a cell could not be proven
// empty, so the bake would rather keep its sea than cut populated ground.
func loadSeaMask(mapID uint32, opt ShapesOptions) (*seaMask, string) {
	if opt.NoSeaTrim {
		return nil, ""
	}
	if opt.WorldPath == nil {
		return nil, "no world picture paths"
	}
	path := opt.WorldPath(mapID)
	if path == "" {
		return nil, fmt.Sprintf("map %d: no world picture", mapID)
	}
	img, err := readPNG(path)
	if err != nil {
		return nil, fmt.Sprintf("map %d: no world picture", mapID)
	}
	if opt.MobsPath == nil {
		return nil, fmt.Sprintf("map %d: no mobs file", mapID)
	}
	mobs := opt.MobsPath(mapID)
	if mobs == "" {
		return nil, fmt.Sprintf("map %d: no mobs file", mapID)
	}
	spawn, err := loadSpawnCells(mobs)
	if err != nil {
		return nil, fmt.Sprintf("map %d: mobs file: %v", mapID, err)
	}
	bounds := Rect{XN: WorldEdge, XS: -WorldEdge, Y0: WorldEdge, Y1: -WorldEdge}
	if opt.WorldBounds != nil {
		if r, ok := opt.WorldBounds(mapID); ok {
			bounds = r
		}
	}
	mask := &seaMask{frac: seaFraction(img, bounds), spawn: spawn}
	mask.open = openSeaMask(mask.frac, opt.SeaThreshold)
	return mask, ""
}

// seaFraction is bake_zone_shapes.py's load_sea without maps.json: for every 33-yard cell, the share of its
// nine centre samples (the centre and its eight neighbours in picture pixels) that is flat sea colour or void
// black. A cell whose centre falls outside the picture's world rectangle is all sea.
func seaFraction(img image.Image, bounds Rect) []float32 {
	rgba := rgbaOf(img)
	w, h := rgba.Bounds().Dx(), rgba.Bounds().Dy()
	isSea := func(x, y int) bool {
		i := rgba.PixOffset(x, y)
		r, g, b := int(rgba.Pix[i]), int(rgba.Pix[i+1]), int(rgba.Pix[i+2])
		flat := absInt(r-16) <= 8 && absInt(g-26) <= 8 && absInt(b-32) <= 8
		return flat || (r <= 12 && g <= 12 && b <= 12)
	}
	type sample struct {
		pos    int
		inside bool
	}
	vs := make([]sample, Cells)
	for r := 0; r < Cells; r++ {
		x := WorldEdge - (float64(r)+0.5)*CellYards
		v := (x - bounds.XN) / (bounds.XS - bounds.XN) * float64(h-1)
		vs[r] = sample{pos: clampInt(int(math.Round(v)), 0, h-1), inside: x >= bounds.XS && x <= bounds.XN}
	}
	us := make([]sample, Cells)
	for c := 0; c < Cells; c++ {
		y := WorldEdge - (float64(c)+0.5)*CellYards
		u := (y - bounds.Y0) / (bounds.Y1 - bounds.Y0) * float64(w-1)
		us[c] = sample{pos: clampInt(int(math.Round(u)), 0, w-1), inside: y >= bounds.Y1 && y <= bounds.Y0}
	}
	frac := make([]float32, Cells*Cells)
	for r := 0; r < Cells; r++ {
		base := r * Cells
		for c := 0; c < Cells; c++ {
			if !vs[r].inside || !us[c].inside {
				frac[base+c] = 1
				continue
			}
			acc := 0
			for dv := -1; dv <= 1; dv++ {
				vv := clampInt(vs[r].pos+dv, 0, h-1)
				for du := -1; du <= 1; du++ {
					if isSea(clampInt(us[c].pos+du, 0, w-1), vv) {
						acc++
					}
				}
			}
			frac[base+c] = float32(acc) / 9
		}
	}
	return frac
}

// openSeaMask is the cells at or above thresh that are 8-connected to the map border.
func openSeaMask(frac []float32, thresh float64) []bool {
	wet := make([]bool, len(frac))
	for i, f := range frac {
		wet[i] = float64(f) >= thresh
	}
	seen := make([]bool, len(frac))
	stack := make([]int32, 0, 4096)
	push := func(i int) {
		if wet[i] && !seen[i] {
			seen[i] = true
			stack = append(stack, int32(i))
		}
	}
	for i := 0; i < Cells; i++ {
		push(i * Cells)
		push(i*Cells + Cells - 1)
		push(i)
		push((Cells-1)*Cells + i)
	}
	for len(stack) > 0 {
		v := int(stack[len(stack)-1])
		stack = stack[:len(stack)-1]
		r, c := v/Cells, v%Cells
		for dr := -1; dr <= 1; dr++ {
			for dc := -1; dc <= 1; dc++ {
				rr, cc := r+dr, c+dc
				if rr >= 0 && rr < Cells && cc >= 0 && cc < Cells {
					push(rr*Cells + cc)
				}
			}
		}
	}
	return seen
}

// loadSpawnCells is bake_zone_shapes.py's spawn_cells: the cells holding at least one spawn of a maps' mobs
// dump, a JSON array of rows whose third and fourth fields are the spawn's world x and y.
func loadSpawnCells(path string) ([]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows [][]json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	out := make([]bool, Cells*Cells)
	for _, row := range rows {
		if len(row) < 4 {
			continue
		}
		x, okX := rawFloat(row[2])
		y, okY := rawFloat(row[3])
		if !okX || !okY {
			continue
		}
		r := int((WorldEdge - x) / CellYards)
		c := int((WorldEdge - y) / CellYards)
		if r >= 0 && r < Cells && c >= 0 && c < Cells {
			out[r*Cells+c] = true
		}
	}
	return out, nil
}

// rawFloat reads a JSON number or numeric string as a float.
func rawFloat(m json.RawMessage) (float64, bool) {
	var f float64
	if err := json.Unmarshal(m, &f); err == nil {
		return f, true
	}
	var s string
	if err := json.Unmarshal(m, &s); err == nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return v, true
		}
	}
	return 0, false
}

// cityCellsFromImage samples a city picture's opaque pixels on the 3-yard cell grid its assignment rectangle
// covers, and returns the cells that are on. A pixel is on when it is not transparent and not near-black, so
// both an alpha cutout and a black-background luminance mask work.
func cityCellsFromImage(img image.Image, rect Rect) []gridPt {
	rgba := rgbaOf(img)
	w, h := rgba.Bounds().Dx(), rgba.Bounds().Dy()
	nx := int(math.Ceil((rect.XN - rect.XS) / CityCell))
	ny := int(math.Ceil((rect.Y0 - rect.Y1) / CityCell))
	cells := make([]gridPt, 0, nx*ny/2)
	for i := 0; i < nx; i++ {
		x := rect.XN - (float64(i)+0.5)*CityCell
		py := clampInt(int(math.Round((rect.XN-x)/(rect.XN-rect.XS)*float64(h-1))), 0, h-1)
		for j := 0; j < ny; j++ {
			y := rect.Y0 - (float64(j)+0.5)*CityCell
			px := clampInt(int(math.Round((rect.Y0-y)/(rect.Y0-rect.Y1)*float64(w-1))), 0, w-1)
			o := rgba.PixOffset(px, py)
			if cityPixelOn(rgba.Pix[o], rgba.Pix[o+1], rgba.Pix[o+2], rgba.Pix[o+3]) {
				cells = append(cells, gridPt{r: i, c: j})
			}
		}
	}
	return cells
}

// cityPixelOn is the city picture's mask rule: not transparent, and not near-black.
func cityPixelOn(r, g, b, a uint8) bool {
	if a < 128 {
		return false
	}
	return 0.2126*float64(r)+0.7152*float64(g)+0.0722*float64(b) >= 32
}

// readPNG decodes a picture file.
func readPNG(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return png.Decode(f)
}

// rgbaOf converts any picture to 8-bit RGBA once, so the samplers read pixels instead of interfaces.
func rgbaOf(img image.Image) *image.RGBA {
	if r, ok := img.(*image.RGBA); ok {
		return r
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst
}

// clampInt bounds v to [lo, hi].
func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// absInt is |v| for the sea colour's per-channel test.
func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
