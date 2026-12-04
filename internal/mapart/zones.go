package mapart

import (
	"sort"

	"github.com/pjerra/forever-agent/internal/db2"
)

// The two label strings zones.json carries; the exporter only copies the file, so these are the format.
const (
	zonesSource = "UiMap + UiMapAssignment (client DB2, enUS)"
	// zoneDepthLimit is the ParentUiMapID walk's cap in the Python bake (bake_zones.py:86). A UiMap tree is
	// three levels deep (Azeroth -> continent -> zone), so the cap only stops a broken parent ring.
	zoneDepthLimit = 8
)

// Zone is one row of zones.json: a UiMap the world map can draw, its place in the UiMap tree, and the world
// rectangle UiMapAssignment gives it. y0 is the east edge (the smallest world y) and y1 the west edge, the
// frame the exporter's world_rect uses (see H-01's contract notes).
type Zone struct {
	Map    int32   `json:"map"`
	ID     int     `json:"id"`
	Name   string  `json:"name"`
	Parent int     `json:"parent"`
	Area   int32   `json:"area"`
	XN     float64 `json:"xN"`
	XS     float64 `json:"xS"`
	Y0     float64 `json:"y0"`
	Y1     float64 `json:"y1"`
	WYd    float64 `json:"w_yd"`
	HYd    float64 `json:"h_yd"`
	Depth  int     `json:"depth"`
}

// ZonesConvention is zones.json's convention block: the world frame the rectangles are in.
type ZonesConvention struct {
	X    string `json:"x"`
	Y    string `json:"y"`
	Rect string `json:"rect"`
}

// ZonesDoc is zones.json: the source line, the convention block and the zones sorted by (map, depth, -area).
type ZonesDoc struct {
	Source     string          `json:"source"`
	Convention ZonesConvention `json:"convention"`
	Zones      []Zone          `json:"zones"`
}

// BuildZones ports bake_zones.py: one row per UiMap that a UiMapAssignment places, in assignment order, first
// assignment per UiMap winning (a UiMap's later phases are not extra zones). As in the Python bake a row whose
// UiMap has no name, or whose placement is all zeros, is skipped but still claims its UiMap id.
func BuildZones(assigns []db2.UiMapAssignment, uimaps []db2.UiMapRow) ZonesDoc {
	meta := make(map[uint32]db2.UiMapRow, len(uimaps))
	for _, u := range uimaps {
		if _, seen := meta[u.ID]; !seen {
			meta[u.ID] = u
		}
	}
	zones := make([]Zone, 0, len(assigns))
	seen := make(map[uint32]bool, len(assigns))
	for _, a := range assigns {
		if seen[a.UiMapID] {
			continue
		}
		seen[a.UiMapID] = true
		u, named := meta[a.UiMapID]
		name, parent := "", -1
		if named {
			name, parent = u.Name, int(u.ParentID)
		}
		if name == "" {
			continue
		}
		if a.Region[0][0] == 0 && a.Region[1][0] == 0 {
			continue
		}
		r, ok := assignmentRect(a)
		if !ok {
			continue
		}
		z := Zone{
			Map: a.MapID, ID: int(a.UiMapID), Name: name, Parent: parent, Area: a.AreaID,
			XN: r.XN, XS: r.XS,
			Y0: r.Y1, // east edge, the smallest y
			Y1: r.Y0, // west edge, the largest y
		}
		z.WYd = round2(z.XN - z.XS)
		z.HYd = round2(z.Y1 - z.Y0)
		zones = append(zones, z)
	}
	byID := make(map[int]int, len(zones))
	for i := range zones {
		byID[zones[i].ID] = i
	}
	for i := range zones {
		depth, cur := 0, zones[i].Parent
		for depth < zoneDepthLimit {
			j, ok := byID[cur]
			if !ok {
				break
			}
			depth++
			cur = zones[j].Parent
		}
		zones[i].Depth = depth
	}
	sort.SliceStable(zones, func(i, j int) bool {
		if zones[i].Map != zones[j].Map {
			return zones[i].Map < zones[j].Map
		}
		if zones[i].Depth != zones[j].Depth {
			return zones[i].Depth < zones[j].Depth
		}
		return zones[i].WYd*zones[i].HYd > zones[j].WYd*zones[j].HYd
	})
	return ZonesDoc{
		Source: zonesSource,
		Convention: ZonesConvention{
			X:    "north-positive",
			Y:    "west-positive",
			Rect: "xN=max(x), xS=min(x), y0=min(y)=east, y1=max(y)=west",
		},
		Zones: zones,
	}
}

// WriteFile writes the document to path as compact JSON, the bytes the exporter copies.
func (d ZonesDoc) WriteFile(path string) error { return writeJSON(path, d) }
