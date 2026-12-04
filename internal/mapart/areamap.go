package mapart

import (
	"math"
	"sort"

	"github.com/pjerra/forever-agent/internal/db2"
)

// AreaChainLimit caps the AreaTable parent walk: a chain deeper than this, or a cycle, stops instead of looping.
const AreaChainLimit = 32

// ResolveKind is the step of the resolution order that answered a lookup.
type ResolveKind uint8

const (
	// ResolveNone is no answer: an empty area id, an id no row names, or no rectangle holds the point.
	ResolveNone ResolveKind = iota
	// ResolveDirect is a UiMapAssignment row whose AreaID is the cell's own area id.
	ResolveDirect
	// ResolveParent is a UiMapAssignment row for an ancestor of the cell's area id in AreaTable.
	ResolveParent
	// ResolveRect is the smallest UiMapAssignment rectangle that holds the point, whatever its area id.
	ResolveRect
)

// String names the step for a log line or the handover counters.
func (k ResolveKind) String() string {
	switch k {
	case ResolveDirect:
		return "direct"
	case ResolveParent:
		return "parent"
	case ResolveRect:
		return "rect"
	default:
		return "unresolved"
	}
}

// AreaStats counts how many lookups each step of the resolution order answered. Unresolved is the fourth
// counter, so the four always add up to the number of Resolve calls.
type AreaStats struct {
	Direct     int
	Parent     int
	Rect       int
	Unresolved int
}

// Total is the number of lookups the counters cover.
func (s AreaStats) Total() int { return s.Direct + s.Parent + s.Rect + s.Unresolved }

// areaRect is one UiMapAssignment's world rectangle, the rect fallback's candidate. size is its area in square
// yards and the sort key: the smallest rectangle that holds a point names its zone, because nested zone
// rectangles (a town inside its region) are the smaller ones.
type areaRect struct {
	uiMap uint32
	area  uint32
	rect  Rect
	size  float64
}

// AreaMap resolves an MCNK area id on a map to the UiMap whose picture shows it, from the client's
// UiMapAssignment and AreaTable rows only. A cell's area is the MCNK areaid; a UiMapAssignment row names the
// area it draws, so the order is
//
//  1. a UiMapAssignment row for this map whose AreaID is the cell's area id (direct);
//  2. the AreaTable ParentAreaID chain (capped at AreaChainLimit steps, cycles stop) at the first ancestor with
//     such a row whose rectangle holds the point (parent) -- this is how area 87, Goldshire, reaches UiMap 1429
//     through area 12, Elwynn Forest;
//  3. the smallest UiMapAssignment rectangle on this map that holds the point (rect);
//  4. nothing: 0 (unresolved).
//
// The rectangle test on step 2 is what keeps water out of the zones. This client's AreaTable names a parent
// for its seas that is not a containment: in build 70959 area 2399, The Great Sea, has ParentAreaID 85,
// Tirisfal Glades, whose UiMap is 1420. Following that link unconditionally would paint 44,266 ocean cells on
// map 0 as Tirisfal Glades; requiring the ancestor's own rectangle to hold the point resolves them to 0, as
// the ocean must. An ancestor row without a rectangle (a degenerate one) is still followed, because then the
// table offers no spatial evidence either way.
//
// Area 0 is the raster's "no area" value and always resolves to 0 without consulting the tables. Rows whose
// AreaID is 0 are not indexed: such a row cannot say what an area looks like, and indexing one would let a
// continent-wide rectangle answer every unknown point on the map.
type AreaMap struct {
	direct map[int32]map[uint32]uint32
	// directRect is the rectangle of the row direct chose, when it has one: a parent link is only followed
	// when the ancestor's rectangle holds the point (see ResolveKind).
	directRect map[int32]map[uint32]Rect
	parent     map[uint32]uint32
	rects      map[int32][]areaRect
	stats      AreaStats
}

// NewAreaMap indexes UiMapAssignment and AreaTable rows. UiMap ids of 0 are not answers, so they are skipped;
// a repeated (map, area) pair keeps the first row, as the Python bakes do.
func NewAreaMap(assigns []db2.UiMapAssignment, areas []db2.AreaTableRow) *AreaMap {
	m := &AreaMap{
		direct:     make(map[int32]map[uint32]uint32, len(assigns)),
		directRect: make(map[int32]map[uint32]Rect, len(assigns)),
		parent:     make(map[uint32]uint32, len(areas)),
		rects:      make(map[int32][]areaRect, len(assigns)),
	}
	for _, a := range areas {
		if a.ParentAreaID != 0 && a.ParentAreaID != a.ID {
			m.parent[a.ID] = a.ParentAreaID
		}
	}
	for _, a := range assigns {
		if a.UiMapID == 0 || a.AreaID <= 0 {
			continue
		}
		area := uint32(a.AreaID)
		byArea, ok := m.direct[a.MapID]
		if !ok {
			byArea = make(map[uint32]uint32)
			m.direct[a.MapID] = byArea
		}
		if _, seen := byArea[area]; !seen {
			byArea[area] = a.UiMapID
			if r, ok := assignmentRect(a); ok && r.XN > r.XS && r.Y0 > r.Y1 {
				byRect, ok := m.directRect[a.MapID]
				if !ok {
					byRect = make(map[uint32]Rect)
					m.directRect[a.MapID] = byRect
				}
				byRect[area] = r
			}
		}
	}
	for _, a := range assigns {
		if a.UiMapID == 0 || a.AreaID <= 0 {
			continue
		}
		r, ok := assignmentRect(a)
		if !ok {
			continue
		}
		size := (r.XN - r.XS) * (r.Y0 - r.Y1)
		if size <= 0 {
			continue
		}
		m.rects[a.MapID] = append(m.rects[a.MapID], areaRect{uiMap: a.UiMapID, area: uint32(a.AreaID), rect: r, size: size})
	}
	for _, rects := range m.rects {
		sort.SliceStable(rects, func(i, j int) bool {
			if rects[i].size != rects[j].size {
				return rects[i].size < rects[j].size
			}
			if rects[i].uiMap != rects[j].uiMap {
				return rects[i].uiMap < rects[j].uiMap
			}
			return rects[i].area < rects[j].area
		})
	}
	return m
}

// Resolve is the UiMap id of area id on map mapID at the world point (x, y) in yards, or 0. The point decides
// whether a parent link is followed (its rectangle must hold the point) and which rectangle answers, so pass
// the cell's centre: that is what the bake resolves.
func (m *AreaMap) Resolve(mapID int32, area uint32, x, y float64) uint32 {
	uiMap, _ := m.ResolveKind(mapID, area, x, y)
	return uiMap
}

// ResolveKind is Resolve plus the step that answered, and counts the lookup in Stats.
func (m *AreaMap) ResolveKind(mapID int32, area uint32, x, y float64) (uint32, ResolveKind) {
	if m == nil || area == 0 {
		if m != nil {
			m.stats.Unresolved++
		}
		return 0, ResolveNone
	}
	if uiMap, ok := m.direct[mapID][area]; ok {
		m.stats.Direct++
		return uiMap, ResolveDirect
	}
	cur := area
	for step := 0; step < AreaChainLimit; step++ {
		parent, ok := m.parent[cur]
		if !ok || parent == 0 || parent == cur {
			break
		}
		if uiMap, ok := m.direct[mapID][parent]; ok {
			rect, bounded := m.directRect[mapID][parent]
			if !bounded || rect.holdsPoint(x, y) {
				m.stats.Parent++
				return uiMap, ResolveParent
			}
		}
		cur = parent
	}
	for _, r := range m.rects[mapID] {
		if r.rect.holdsPoint(x, y) {
			m.stats.Rect++
			return r.uiMap, ResolveRect
		}
	}
	m.stats.Unresolved++
	return 0, ResolveNone
}

// Cell is Resolve at the centre of cell (row, col) of a map's grid, the point the bake resolves every raster
// cell at.
func (m *AreaMap) Cell(grid *MapGrid, row, col int) uint32 {
	if grid == nil {
		return 0
	}
	rect := grid.CellRect(row, col)
	return m.Resolve(int32(grid.ID), grid.AreaAt(row, col), (rect.XN+rect.XS)/2, (rect.Y0+rect.Y1)/2)
}

// Stats is the running count of each resolution step. The bake reads it after a pass to report how much of a
// map resolved by area rather than by rectangle.
func (m *AreaMap) Stats() AreaStats {
	if m == nil {
		return AreaStats{}
	}
	return m.stats
}

// ResetStats zeroes the counters before a new pass.
func (m *AreaMap) ResetStats() {
	if m != nil {
		m.stats = AreaStats{}
	}
}

// assignmentRect is an assignment row's world rectangle in the package's Rect form: XN the north edge, XS the
// south edge, Y0 the west edge (the larger world y) and Y1 the east edge. UiMapAssignment.Region[0] is the
// row's south-east corner and Region[1] its north-west one.
func assignmentRect(a db2.UiMapAssignment) (Rect, bool) {
	x0, x1 := float64(a.Region[0][0]), float64(a.Region[1][0])
	y0, y1 := float64(a.Region[0][1]), float64(a.Region[1][1])
	r := Rect{XN: math.Max(x0, x1), XS: math.Min(x0, x1), Y0: math.Max(y0, y1), Y1: math.Min(y0, y1)}
	if math.IsNaN(r.XN) || math.IsNaN(r.XS) || math.IsNaN(r.Y0) || math.IsNaN(r.Y1) {
		return Rect{}, false
	}
	return r, true
}

// holdsPoint reports whether the world point (x, y) lies in the rectangle. Rect's Y0 is the west edge, the
// larger y, so the y test runs from Y1 up to Y0.
func (r Rect) holdsPoint(x, y float64) bool {
	return x >= r.XS && x <= r.XN && y >= r.Y1 && y <= r.Y0
}
