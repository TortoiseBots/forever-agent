package mapart

import (
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
)

// rectAssign builds a UiMapAssignment row for a world rectangle: UiMapAssignment.Region[0] is the row's
// south-east corner (small x, small y) and Region[1] its north-west one, as internal/db2/uimap.go documents.
func rectAssign(id, uiMap uint32, mapID, areaID int32, r Rect) db2.UiMapAssignment {
	return db2.UiMapAssignment{
		ID:         id,
		UiMapID:    uiMap,
		OrderIndex: int32(id),
		MapID:      mapID,
		AreaID:     areaID,
		Region:     [2][3]float32{{float32(r.XS), float32(r.Y1), 0}, {float32(r.XN), float32(r.Y0), 0}},
	}
}

// goldshire is the brief's reference chain: area 87 (Goldshire) -> 12 (Elwynn Forest) -> UiMap 1429. Elwynn's
// rectangle holds the world origin, where the tests resolve, as it holds every Goldshire cell.
func goldshire() (*AreaMap, []db2.UiMapAssignment, []db2.AreaTableRow) {
	assigns := []db2.UiMapAssignment{
		rectAssign(1, 1429, 0, 12, Rect{XN: 1000, XS: -1000, Y0: 1000, Y1: -1000}),
	}
	areas := []db2.AreaTableRow{
		{ID: 87, ParentAreaID: 12, Name: "Goldshire"},
		{ID: 12, ParentAreaID: 0, Name: "Elwynn Forest"},
	}
	return NewAreaMap(assigns, areas), assigns, areas
}

func TestAreaMapParentChainReachesGoldshire(t *testing.T) {
	m, _, _ := goldshire()
	// Area 87 has no assignment row of its own, so only the parent chain can answer.
	ui, kind := m.ResolveKind(0, 87, 0, 0)
	if ui != 1429 {
		t.Fatalf("Resolve(0, 87) = %d, want 1429", ui)
	}
	if kind != ResolveParent {
		t.Errorf("ResolveKind = %v, want parent", kind)
	}
	if got := m.Stats(); got.Parent != 1 || got.Total() != 1 {
		t.Errorf("stats = %+v after one parent lookup", got)
	}
}

func TestAreaMapDirectBeatsChain(t *testing.T) {
	m, _, _ := goldshire()
	ui, kind := m.ResolveKind(0, 12, 0, 0)
	if ui != 1429 || kind != ResolveDirect {
		t.Fatalf("Resolve(0, 12) = %d/%v, want 1429/direct", ui, kind)
	}
	// A direct hit answers even far outside the assigned rectangle.
	if ui := m.Resolve(0, 12, 50000, 50000); ui != 1429 {
		t.Errorf("Resolve outside the rect = %d, want the direct 1429", ui)
	}
}

func TestAreaMapIsPerMap(t *testing.T) {
	m, _, _ := goldshire()
	if ui, kind := m.ResolveKind(1, 12, 0, 0); ui != 0 || kind != ResolveNone {
		t.Errorf("Resolve(1, 12) = %d/%v, want 0/unresolved: the row is a map-0 assignment", ui, kind)
	}
}

func TestAreaMapCycleStops(t *testing.T) {
	// Areas 5 and 6 name each other and neither has an assignment row; a rectangle on area 77 covers the
	// point, so a resolver that looped would never reach the rectangle, and one that gave up early would
	// miss it.
	areas := []db2.AreaTableRow{
		{ID: 5, ParentAreaID: 6, Name: "Loop A"},
		{ID: 6, ParentAreaID: 5, Name: "Loop B"},
	}
	assigns := []db2.UiMapAssignment{
		rectAssign(1, 1453, 0, 77, Rect{XN: 10, XS: -10, Y0: 10, Y1: -10}),
	}
	m := NewAreaMap(assigns, areas)
	ui, kind := m.ResolveKind(0, 5, 0, 0)
	if ui != 1453 || kind != ResolveRect {
		t.Fatalf("Resolve(0, 5) = %d/%v, want 1453/rect", ui, kind)
	}
	if bare := NewAreaMap(nil, areas); bare.Resolve(0, 5, 0, 0) != 0 {
		t.Errorf("a cycle with no assignment row resolved to something")
	}
}

func TestAreaMapChainLengthIsCapped(t *testing.T) {
	// 100 -> 101 -> ... -> 139 is forty steps; the root's assignment row must not be reachable through a
	// walk deeper than AreaChainLimit.
	areas := make([]db2.AreaTableRow, 0, 40)
	for id := uint32(100); id < 140; id++ {
		areas = append(areas, db2.AreaTableRow{ID: id, ParentAreaID: id + 1})
	}
	// The row's rectangle holds the query point, so a lookup the chain cannot reach still answers through the
	// rectangle step; the kind is what shows the chain was capped.
	at := Rect{XN: 1000, XS: 900, Y0: 1000, Y1: 900}
	inside := func(assigns []db2.UiMapAssignment, areas []db2.AreaTableRow) ResolveKind {
		_, kind := NewAreaMap(assigns, areas).ResolveKind(0, 100, 950, 950)
		return kind
	}
	root := []db2.UiMapAssignment{rectAssign(1, 1429, 0, 140, at)}
	if kind := inside(root, areas); kind == ResolveParent {
		t.Errorf("a 40-step chain resolved through the parent step past the %d-step cap", AreaChainLimit)
	}
	// 100 -> ... -> 130 is 31 steps; a row on 131 is inside the cap and one on 132 is not.
	short := areas[:31]
	for id, want := range map[uint32]ResolveKind{131: ResolveParent, 132: ResolveRect} {
		assigns := []db2.UiMapAssignment{rectAssign(1, 1429, 0, int32(id), at)}
		if kind := inside(assigns, short); kind != want {
			t.Errorf("a 31-step chain with the row on area %d answered %v, want %v", id, kind, want)
		}
	}
}

func TestAreaMapRectFallbackPicksSmallest(t *testing.T) {
	assigns := []db2.UiMapAssignment{
		rectAssign(1, 1429, 0, 12, Rect{XN: 1000, XS: -1000, Y0: 1000, Y1: -1000}), // the region
		rectAssign(2, 1453, 0, 153, Rect{XN: 100, XS: -100, Y0: 100, Y1: -100}),    // a town inside it
	}
	m := NewAreaMap(assigns, nil)
	if ui, kind := m.ResolveKind(0, 999, 0, 0); ui != 1453 || kind != ResolveRect {
		t.Errorf("Resolve inside both rects = %d/%v, want the smaller 1453/rect", ui, kind)
	}
	if ui, kind := m.ResolveKind(0, 999, 500, 500); ui != 1429 || kind != ResolveRect {
		t.Errorf("Resolve in the large rect only = %d/%v, want 1429/rect", ui, kind)
	}
	if ui, kind := m.ResolveKind(0, 999, 5000, 5000); ui != 0 || kind != ResolveNone {
		t.Errorf("Resolve outside every rect = %d/%v, want 0/unresolved", ui, kind)
	}
}

func TestAreaMapOceanAndEmptyAreaAreUnresolved(t *testing.T) {
	// Area 2399 is the ocean. A row whose AreaID is 0 cannot say what an area looks like, so it is not
	// indexed and cannot answer for the ocean either, however large its rectangle.
	assigns := []db2.UiMapAssignment{
		rectAssign(1, 947, 0, 0, Rect{XN: 20000, XS: -20000, Y0: 20000, Y1: -20000}),
	}
	m := NewAreaMap(assigns, []db2.AreaTableRow{{ID: 2399, ParentAreaID: 0, Name: "Ocean"}})
	if ui, kind := m.ResolveKind(0, 2399, 0, 0); ui != 0 || kind != ResolveNone {
		t.Errorf("Resolve(0, 2399) = %d/%v, want 0/unresolved", ui, kind)
	}
	if ui, kind := m.ResolveKind(0, 0, 0, 0); ui != 0 || kind != ResolveNone {
		t.Errorf("Resolve(0, 0) = %d/%v, want 0/unresolved", ui, kind)
	}
	if got := m.Stats(); got.Unresolved != 2 || got.Rect != 0 || got.Total() != 2 {
		t.Errorf("stats = %+v, want 2 unresolved and no rect hit", got)
	}
}

func TestAreaMapStatsAddUp(t *testing.T) {
	m, _, _ := goldshire()
	m.Resolve(0, 12, 0, 0)        // direct
	m.Resolve(0, 87, 0, 0)        // parent
	m.Resolve(0, 999, 5000, 5000) // no area and no rectangle holds the point -> unresolved
	m.Resolve(0, 12, 950, 950)    // direct
	if got := m.Stats(); got.Total() != 4 || got.Direct != 2 || got.Parent != 1 || got.Unresolved != 1 {
		t.Errorf("stats = %+v after 4 lookups", got)
	}
	m.ResetStats()
	if got := m.Stats(); got.Total() != 0 {
		t.Errorf("stats after ResetStats = %+v", got)
	}
}

func TestAreaMapCellUsesTheCellCentre(t *testing.T) {
	// The rectangle covers the north-west corner cell only and names area 77; the cells carry the unknown
	// area 99, so only the rectangle can answer, and the cell one row south is outside it.
	assigns := []db2.UiMapAssignment{
		rectAssign(1, 1429, 0, 77, Rect{
			XN: WorldEdge, XS: WorldEdge - CellYards,
			Y0: WorldEdge, Y1: WorldEdge - CellYards,
		}),
	}
	m := NewAreaMap(assigns, nil)
	cells := make([]uint32, Cells*Cells)
	cells[0] = 99     // cell (0, 0)
	cells[Cells] = 99 // cell (1, 0)
	g := &MapGrid{ID: 0, Cells: cells}
	if ui := m.Cell(g, 0, 0); ui != 1429 {
		t.Errorf("Cell(0, 0) = %d, want 1429 through the rect", ui)
	}
	if ui := m.Cell(g, 1, 0); ui != 0 {
		t.Errorf("Cell(1, 0) = %d, want 0: its centre is south of the rect", ui)
	}
	// A known area resolves from the assignment row alone, whatever the rectangle.
	cells[0], cells[Cells] = 12, 12
	direct := NewAreaMap([]db2.UiMapAssignment{rectAssign(1, 1429, 0, 12, Rect{})}, nil)
	if ui := direct.Cell(g, 1, 0); ui != 1429 {
		t.Errorf("Cell(1, 0) = %d, want the direct 1429", ui)
	}
}

func TestAreaMapNilIsEmpty(t *testing.T) {
	var m *AreaMap
	if ui, kind := m.ResolveKind(0, 12, 0, 0); ui != 0 || kind != ResolveNone {
		t.Errorf("nil AreaMap = %d/%v", ui, kind)
	}
	if m.Stats().Total() != 0 {
		t.Errorf("nil AreaMap counted a lookup")
	}
	m.ResetStats()
}

func TestAreaMapParentLinkNeedsItsRect(t *testing.T) {
	// Build 70959 links The Great Sea (2399) to Tirisfal Glades (85). That link is not a containment: it may
	// answer inside Tirisfal's own rectangle, and the open ocean is 0 everywhere else. Without this rule the
	// bake paints 44,266 map-0 ocean cells as Tirisfal Glades.
	areas := []db2.AreaTableRow{
		{ID: 2399, ParentAreaID: 85, Name: "The Great Sea"},
		{ID: 85, ParentAreaID: 0, Name: "Tirisfal Glades"},
	}
	assigns := []db2.UiMapAssignment{rectAssign(1, 1420, 0, 85, Rect{XN: 1000, XS: 900, Y0: 1000, Y1: 900})}
	m := NewAreaMap(assigns, areas)
	if ui, kind := m.ResolveKind(0, 2399, 0, 0); ui != 0 || kind != ResolveNone {
		t.Errorf("ocean outside Tirisfal's rect = %d/%v, want 0/unresolved", ui, kind)
	}
	if ui, kind := m.ResolveKind(0, 2399, 950, 950); ui != 1420 || kind != ResolveParent {
		t.Errorf("ocean inside Tirisfal's rect = %d/%v, want 1420/parent", ui, kind)
	}
}
