package mapart

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
)

// zoneMaps is a three-level UiMap tree, as the client has it: Azeroth (947) -> Eastern Kingdoms (1415) ->
// Elwynn Forest (1429).
func zoneMaps() []db2.UiMapRow {
	return []db2.UiMapRow{
		{ID: 947, Name: "Azeroth"},
		{ID: 1415, Name: "Eastern Kingdoms", ParentID: 947},
		{ID: 1429, Name: "Elwynn Forest", ParentID: 1415},
	}
}

func TestBuildZonesSortsByMapDepthArea(t *testing.T) {
	assigns := []db2.UiMapAssignment{
		rectAssign(3, 1429, 0, 12, Rect{XN: 3000, XS: 1000, Y0: 4000, Y1: 2000}),
		rectAssign(1, 947, 0, 0, Rect{XN: 8000, XS: -8000, Y0: 8000, Y1: -8000}),
		rectAssign(2, 1415, 0, 0, Rect{XN: 7000, XS: -7000, Y0: 7000, Y1: -7000}),
	}
	doc := BuildZones(assigns, zoneMaps())
	if doc.Source != zonesSource {
		t.Errorf("source = %q", doc.Source)
	}
	if doc.Convention.X != "north-positive" || doc.Convention.Y != "west-positive" {
		t.Errorf("convention = %+v", doc.Convention)
	}
	if len(doc.Zones) != 3 {
		t.Fatalf("zones = %d, want 3", len(doc.Zones))
	}
	// Depth first, so Azeroth (0) precedes Eastern Kingdoms (1) and Elwynn (2) even though its area is
	// larger; within a depth the larger area comes first.
	wantOrder := []int{947, 1415, 1429}
	for i, want := range wantOrder {
		if doc.Zones[i].ID != want {
			t.Fatalf("zone %d = %d, want %d (order %v)", i, doc.Zones[i].ID, want, doc.Zones[i])
		}
	}
	if got := doc.Zones[0]; got.Depth != 0 || got.Parent != 0 || got.Area != 0 {
		t.Errorf("Azeroth = %+v, want depth 0 and no parent", got)
	}
	if got := doc.Zones[1]; got.Depth != 1 || got.Parent != 947 {
		t.Errorf("Eastern Kingdoms = %+v, want depth 1 parent 947", got)
	}
	elwynn := doc.Zones[2]
	if elwynn.Depth != 2 || elwynn.Parent != 1415 || elwynn.Area != 12 {
		t.Errorf("Elwynn = %+v, want depth 2 parent 1415 area 12", elwynn)
	}
	// y0 is the east edge (the smaller world y) and y1 the west edge, the exporter's convention.
	if elwynn.XN != 3000 || elwynn.XS != 1000 || elwynn.Y0 != 2000 || elwynn.Y1 != 4000 {
		t.Errorf("Elwynn rect = %g,%g,%g,%g", elwynn.XN, elwynn.XS, elwynn.Y0, elwynn.Y1)
	}
	if elwynn.WYd != 2000 || elwynn.HYd != 2000 {
		t.Errorf("Elwynn w_yd/h_yd = %g/%g, want 2000/2000", elwynn.WYd, elwynn.HYd)
	}
}

func TestBuildZonesFirstAssignmentWins(t *testing.T) {
	assigns := []db2.UiMapAssignment{
		rectAssign(1, 1429, 0, 12, Rect{XN: 3000, XS: 1000, Y0: 4000, Y1: 2000}),
		rectAssign(2, 1429, 0, 12, Rect{XN: 9000, XS: 8000, Y0: 9000, Y1: 8000}),
	}
	doc := BuildZones(assigns, zoneMaps())
	if len(doc.Zones) != 1 {
		t.Fatalf("zones = %d, want 1", len(doc.Zones))
	}
	if doc.Zones[0].XN != 3000 {
		t.Errorf("kept rect xN = %g, want the first row's 3000", doc.Zones[0].XN)
	}
}

func TestBuildZonesSkipsUnnamedAndUnplaced(t *testing.T) {
	uimaps := append(zoneMaps(), db2.UiMapRow{ID: 1500, Name: "Unplaced", ParentID: 1415})
	assigns := []db2.UiMapAssignment{
		rectAssign(1, 2000, 0, 12, Rect{XN: 10, XS: 0, Y0: 10, Y1: 0}),   // no UiMap row
		rectAssign(2, 2000, 0, 12, Rect{XN: 99, XS: 90, Y0: 99, Y1: 90}), // same UiMap: still skipped
		rectAssign(3, 1500, 0, 12, Rect{}),                               // all-zero placement
		rectAssign(4, 1429, 0, 12, Rect{XN: 3000, XS: 1000, Y0: 4000, Y1: 2000}),
	}
	doc := BuildZones(assigns, uimaps)
	if len(doc.Zones) != 1 || doc.Zones[0].ID != 1429 {
		t.Fatalf("zones = %+v, want only Elwynn", doc.Zones)
	}
}

func TestBuildZonesDepthStopsAtAZoneRing(t *testing.T) {
	// Two UiMaps that name each other: the walk must stop, not spin, and the cap is 8 steps.
	uimaps := []db2.UiMapRow{
		{ID: 10, Name: "A", ParentID: 11},
		{ID: 11, Name: "B", ParentID: 10},
	}
	assigns := []db2.UiMapAssignment{
		rectAssign(1, 10, 0, 1, Rect{XN: 10, XS: 0, Y0: 10, Y1: 0}),
		rectAssign(2, 11, 0, 2, Rect{XN: 20, XS: 10, Y0: 20, Y1: 10}),
	}
	doc := BuildZones(assigns, uimaps)
	for _, z := range doc.Zones {
		if z.Depth < 0 || z.Depth > zoneDepthLimit {
			t.Errorf("zone %d depth = %d, want 0..%d", z.ID, z.Depth, zoneDepthLimit)
		}
	}
	if len(doc.Zones) != 2 {
		t.Fatalf("zones = %d, want 2", len(doc.Zones))
	}
}

func TestZonesDocWritesCompactJSON(t *testing.T) {
	assigns := []db2.UiMapAssignment{
		rectAssign(1, 1429, 0, 12, Rect{XN: 3000, XS: 1000, Y0: 4000, Y1: 2000}),
	}
	doc := BuildZones(assigns, zoneMaps())
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(data), ": ") || !strings.Contains(string(data), ",") {
		t.Errorf("not compact: %s", data)
	}
	var back struct {
		Source     string          `json:"source"`
		Convention ZonesConvention `json:"convention"`
		Zones      []Zone          `json:"zones"`
	}
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if back.Source != zonesSource || len(back.Zones) != 1 || back.Zones[0].Name != "Elwynn Forest" {
		t.Errorf("round trip = %+v", back)
	}
	if math.Abs(back.Zones[0].WYd-2000) > 1e-9 {
		t.Errorf("w_yd = %g", back.Zones[0].WYd)
	}

	path := filepath.Join(t.TempDir(), "zones.json")
	if err := doc.WriteFile(path); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	on, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(on) != string(data) {
		t.Errorf("WriteFile wrote\n%s\nwant\n%s", on, data)
	}
	if strings.HasSuffix(string(on), "\n") {
		t.Errorf("WriteFile ended with a newline")
	}
}
