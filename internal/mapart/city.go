package mapart

import (
	"errors"
	"fmt"
	"image"
	"path/filepath"

	"github.com/pjerra/forever-agent/internal/db2"
)

// CityMapIDs are the six capital city UiMaps whose interiors the client draws as floor plans, the ids
// bake_city_maps.py writes: Stormwind, Orgrimmar, Ironforge, Thunder Bluff, Darnassus, Undercity.
var CityMapIDs = []uint32{1453, 1454, 1455, 1456, 1457, 1458}

// CityEntry is one entry of city.json's list: the UiMap id, its optional enUS name, the Map.db2 map the city
// lies on and the world rectangle its floor plan covers. The exporter reads id, map, xN, xS, y0 and y1 only;
// name is the UiMap table's and is free to carry.
type CityEntry struct {
	ID   uint32 `json:"id"`
	Name string `json:"name,omitempty"`
	Map  int32  `json:"map"`
	ArtRect
}

// CitySet is the composed city maps of one bake: city.json's entries in CityMapIDs order and each city's
// picture. Notes list the cities a bake had to skip.
type CitySet struct {
	List   []CityEntry
	Images map[uint32]*image.NRGBA
	Notes  []string
}

// cityDoc is city.json: the exporter reads only the list array.
type cityDoc struct {
	List []CityEntry `json:"list"`
}

// BuildCities composes the six capitals of CityMapIDs.
func BuildCities(t ArtTables, src ArtSource) (*CitySet, error) {
	return BuildCitySet(CityMapIDs, t, src)
}

// BuildCitySet composes the given city UiMaps on the atlas route: phase-0 art, its layer-0 tiles at
// (col*256, row*256) on the 1002x668 canvas, no overlay patches (the floor plan is the picture). A city with no
// UiMapAssignment, no phase-0 art or no readable layer-0 tile is skipped and recorded in Notes; one missing
// capital must not fail the whole bake.
func BuildCitySet(ids []uint32, t ArtTables, src ArtSource) (*CitySet, error) {
	if src == nil {
		return nil, fmt.Errorf("mapart: BuildCitySet needs an art source")
	}
	c := &CitySet{Images: make(map[uint32]*image.NRGBA, len(ids))}
	for _, id := range ids {
		a, ok := assignmentOf(t.Assignments, id)
		if !ok {
			c.Notes = append(c.Notes, fmt.Sprintf("UiMap %d has no UiMapAssignment: city skipped", id))
			continue
		}
		art, ok := artOf(t.Arts, id)
		if !ok {
			c.Notes = append(c.Notes, fmt.Sprintf("UiMap %d has no phase-0 UiMapArt: city skipped", id))
			continue
		}
		img, painted, notes, err := composeArt(art, t, src, false)
		c.Notes = append(c.Notes, notes...)
		if err != nil {
			if errors.Is(err, errArtTileSize) {
				c.Notes = append(c.Notes, fmt.Sprintf("UiMap %d art %d: %v; city skipped", id, art, err))
				continue
			}
			return nil, fmt.Errorf("UiMap %d art %d: %w", id, art, err)
		}
		if painted == 0 {
			c.Notes = append(c.Notes, fmt.Sprintf(
				"UiMap %d art %d: no layer-0 tile landed on the canvas: city skipped", id, art))
			continue
		}
		entry := CityEntry{ID: id, Map: a.MapID, ArtRect: artRectOf(a)}
		if name := t.Names[id]; name != "" {
			entry.Name = name
		}
		c.List = append(c.List, entry)
		c.Images[id] = img
	}
	return c, nil
}

// assignmentOf is the first UiMapAssignment row of a UiMap, the row bake_zones.py's boxes dict keeps when a
// UiMap has more than one.
func assignmentOf(rows []db2.UiMapAssignment, id uint32) (db2.UiMapAssignment, bool) {
	for _, a := range rows {
		if a.UiMapID == id {
			return a, true
		}
	}
	return db2.UiMapAssignment{}, false
}

// Write writes each picture to dir/city/<uiMap>.png and the entries to dir/city.json.
func (c *CitySet) Write(dir string) error {
	for _, id := range sortedArtIDs(c.Images) {
		if err := writeArtPNG(filepath.Join(dir, "city", fmt.Sprintf("%d.png", id)), c.Images[id]); err != nil {
			return err
		}
	}
	doc := cityDoc{List: c.List}
	if doc.List == nil {
		doc.List = []CityEntry{}
	}
	return writeArtJSON(filepath.Join(dir, "city.json"), doc)
}
