package mapart

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
)

func TestCityMapIDs(t *testing.T) {
	want := []uint32{1453, 1454, 1455, 1456, 1457, 1458}
	if !slices.Equal(CityMapIDs, want) {
		t.Fatalf("CityMapIDs = %v, want %v", CityMapIDs, want)
	}
}

// cityFixture builds one assignment and, unless id is missing, one phase-0 art with a layer-0 tile per city.
func cityFixture(missing uint32) (ArtTables, fakeArtSource) {
	src := fakeArtSource{}
	tables := ArtTables{Names: map[uint32]string{}}
	for i, id := range CityMapIDs {
		mapID := int32(0)
		if id == 1454 || id == 1457 { // Orgrimmar and Darnassus are on Kalimdor
			mapID = 1
		}
		tables.Assignments = append(tables.Assignments, db2.UiMapAssignment{
			UiMapID: id, MapID: mapID,
			Region: [2][3]float32{{float32(1000 + i), 0, 0}, {float32(900 + i), 100, 0}},
		})
		if id == missing {
			continue
		}
		art, fdid := int32(500+i), int32(700+i)
		tables.Arts = append(tables.Arts, db2.UiMapXMapArt{UiMapID: id, PhaseID: artPhaseDefault, UiMapArtID: art})
		src[uint32(fdid)] = fakeArtBLP(ArtTilePx, ArtTilePx, testGold)
		tables.Tiles = append(tables.Tiles, fakeArtTile(art, 0, 0, fdid))
		tables.Names[id] = "City " + strconv.Itoa(int(id))
	}
	return tables, src
}

func TestBuildCitiesComposesTheSix(t *testing.T) {
	tables, src := cityFixture(0)
	c, err := BuildCities(tables, src)
	if err != nil {
		t.Fatalf("BuildCities: %v", err)
	}
	if len(c.List) != 6 || len(c.Images) != 6 {
		t.Fatalf("%d entries, %d pictures; want 6 and 6", len(c.List), len(c.Images))
	}
	if len(c.Notes) != 0 {
		t.Errorf("notes = %v, want none", c.Notes)
	}
	for i, e := range c.List {
		id := CityMapIDs[i]
		if e.ID != id {
			t.Errorf("entry %d id = %d, want %d (CityMapIDs order)", i, e.ID, id)
		}
		wantMap := int32(0)
		if id == 1454 || id == 1457 {
			wantMap = 1
		}
		if e.Map != wantMap {
			t.Errorf("UiMap %d map = %d, want %d", id, e.Map, wantMap)
		}
		if want := "City " + strconv.Itoa(int(id)); e.Name != want {
			t.Errorf("UiMap %d name = %q, want %q", id, e.Name, want)
		}
		if e.XN != float64(1000+i) || e.XS != float64(900+i) || e.Y0 != 0 || e.Y1 != 100 {
			t.Errorf("UiMap %d rect = %+v, want xN %d xS %d y0 0 y1 100", id, e.ArtRect, 1000+i, 900+i)
		}
	}
	wantPixel(t, c.Images[1453], 10, 10, testGold)
}

func TestBuildCitiesSkipsMissingArt(t *testing.T) {
	tables, src := cityFixture(1458)
	c, err := BuildCities(tables, src)
	if err != nil {
		t.Fatalf("BuildCities: %v", err)
	}
	if len(c.List) != 5 {
		t.Fatalf("%d entries, want 5", len(c.List))
	}
	if _, ok := c.Images[1458]; ok {
		t.Error("Undercity has no art but was baked")
	}
	if !strings.Contains(strings.Join(c.Notes, "\n"), "UiMap 1458 has no phase-0 UiMapArt: city skipped") {
		t.Errorf("notes = %v, want the gap recorded", c.Notes)
	}
}

func TestBuildCitySetWithoutAssignment(t *testing.T) {
	c, err := BuildCitySet([]uint32{1453}, ArtTables{}, fakeArtSource{})
	if err != nil {
		t.Fatalf("BuildCitySet: %v", err)
	}
	if len(c.List) != 0 || len(c.Images) != 0 {
		t.Fatalf("%d entries, %d pictures; want none", len(c.List), len(c.Images))
	}
	if !strings.Contains(strings.Join(c.Notes, "\n"), "UiMap 1453 has no UiMapAssignment: city skipped") {
		t.Errorf("notes = %v, want the gap recorded", c.Notes)
	}
}

func TestCitySetWrite(t *testing.T) {
	tables, src := cityFixture(0)
	c, err := BuildCities(tables, src)
	if err != nil {
		t.Fatalf("BuildCities: %v", err)
	}
	dir := t.TempDir()
	if err := c.Write(dir); err != nil {
		t.Fatalf("Write: %v", err)
	}
	img := readArtPNG(t, filepath.Join(dir, "city", "1453.png"), ArtCanvasWidth, ArtCanvasHeight)
	wantPixel(t, img, 10, 10, testGold)
	readArtPNG(t, filepath.Join(dir, "city", "1458.png"), ArtCanvasWidth, ArtCanvasHeight)

	raw, err := os.ReadFile(filepath.Join(dir, "city.json"))
	if err != nil {
		t.Fatalf("city.json: %v", err)
	}
	var doc struct {
		List []map[string]json.RawMessage `json:"list"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("city.json: %v", err)
	}
	if len(doc.List) != 6 {
		t.Fatalf("city.json has %d entries, want 6", len(doc.List))
	}
	for _, key := range []string{"id", "name", "map", "xN", "xS", "y0", "y1"} {
		if _, ok := doc.List[0][key]; !ok {
			t.Errorf("city.json entry 0 has no %q: %s", key, raw)
		}
	}
	if got := string(doc.List[0]["id"]); got != "1453" {
		t.Errorf("city.json entry 0 id = %s, want 1453", got)
	}
	if got := string(doc.List[0]["map"]); got != "0" {
		t.Errorf("city.json entry 0 map = %s, want 0", got)
	}
}
