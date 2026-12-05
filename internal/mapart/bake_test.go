package mapart

import (
	"encoding/json"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/db2"
)

// bakeFixture writes the smallest folder CheckFolder accepts for map 0: one map with one tile, one atlas tile,
// one city and the shared files.
func bakeFixture(t *testing.T, dir string) {
	t.Helper()
	img := func(w, h int) *image.NRGBA { return image.NewNRGBA(image.Rect(0, 0, w, h)) }
	doc := MapsDoc{
		Source: mapsSource,
		TileYd: TileYards,
		Maps: []MapEntry{{
			ID: 0, Name: "Eastern Kingdoms", Art: [2]int{64, 32},
			Bounds: MapBounds{XN: 100, XS: -100, Y0: -100, Y1: 100},
			Base:   "/map/world_0.png",
			Tiles:  []MapTile{{File: "7.png", Fdid: 7, XN: 100, XS: 0, Y0: 0, Y1: 100}},
			World:  &MapWorld{Frame: [8]float64{1, 2, 3, 4, 0.1, 0.2, 0.3, 0.4}, Crop: [4]int{1, 1, 2, 2}},
		}},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"maps.json":        raw,
		"atlas.json":       []byte(`{"tiles":[{"i":5,"j":0,"map":0,"w":{"xN":1,"xS":0,"y0":0,"y1":1}}]}`),
		"city.json":        []byte(`{"list":[{"id":1453,"map":0,"xN":1,"xS":0,"y0":0,"y1":1}]}`),
		"zone_shapes.json": []byte(`{"source":"x","chunk":533.3333,"grid":1024,"tol":18,"maps":{"0":{},"1":{}},"sea_trim":{}}`),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, pic := range map[string]*image.NRGBA{
		"world_0.png":       img(64, 32),
		"atlas/5_0.png":     img(1002, 668),
		"city/1453.png":     img(1002, 668),
		"zone/947_full.png": img(1002, 668),
		"minimap/7.png":     img(512, 512),
		"atlas_fill_0.png":  img(64, 32),
	} {
		if err := writeArtPNG(filepath.Join(dir, name), pic); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCheckFolderAcceptsAWholeFolder(t *testing.T) {
	dir := t.TempDir()
	bakeFixture(t, dir)
	if err := CheckFolder(dir, []uint32{0}); err != nil {
		t.Fatalf("CheckFolder: %v", err)
	}
}

// Every gap is one line of the error: a short base picture, a missing tile, a missing atlas or city picture, a
// missing parchment and a zone_shapes.json without map 1.
func TestCheckFolderNamesEveryProblem(t *testing.T) {
	dir := t.TempDir()
	bakeFixture(t, dir)
	// The base picture is the wrong size.
	if err := writeArtPNG(filepath.Join(dir, "world_0.png"), image.NewNRGBA(image.Rect(0, 0, 10, 10))); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"minimap/7.png", "atlas/5_0.png", "city/1453.png", "zone/947_full.png"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "zone_shapes.json"), []byte(`{"maps":{"0":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	err := CheckFolder(dir, []uint32{0, 1})
	if err == nil {
		t.Fatal("CheckFolder accepted a folder with six problems")
	}
	msg := err.Error()
	for _, want := range []string{
		"maps.json art is 64x32",
		"minimap/7.png",
		"atlas tile 5_0",
		"city 1453",
		"zone/947_full.png",
		"map 1 is not in maps.json",
		"zone_shapes.json has no map 1",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("check error does not name %q:\n%s", want, msg)
		}
	}
}

// The bake writes a new folder: an output path holding anything is refused before any read.
func TestPrepareOutRefusesANonEmptyFolder(t *testing.T) {
	dir := t.TempDir()
	if err := prepareOut(dir); err != nil {
		t.Fatalf("prepareOut on an empty folder: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := prepareOut(dir); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("prepareOut on a non-empty folder = %v, want a refusal", err)
	}
	if err := prepareOut(filepath.Join(dir, "x")); err == nil {
		t.Fatal("prepareOut accepted a file as the output folder")
	}
}

// A symlinked destination is refused: publishing renames onto the name, which would replace the link itself.
func TestPrepareOutRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "art")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	if err := prepareOut(link); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("prepareOut on a symlinked destination = %v, want a refusal naming the link", err)
	}
	if err := publishStaged(filepath.Join(dir, "staged"), link); err == nil {
		t.Fatal("publishStaged accepted a symlinked destination")
	}
	if _, err := os.Lstat(link); err != nil {
		t.Errorf("the refused publish removed the link: %v", err)
	}
}

// The staging folder names the destination it will become, and the published tree is readable as a plain folder
// would be: the exporter and the dashboard may run as another user.
func TestPublishedTreeIsReadable(t *testing.T) {
	out := filepath.Join(t.TempDir(), "art")
	staging, err := newStaging(out)
	if err != nil {
		t.Fatal(err)
	}
	if base := filepath.Base(staging); !strings.HasPrefix(base, "art.mapart-bake-") {
		t.Fatalf("staging folder %q does not name its destination", base)
	}
	if err := os.MkdirAll(filepath.Join(staging, "minimap"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "maps.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "minimap", "7.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishStaged(staging, out); err != nil {
		t.Fatalf("publishStaged: %v", err)
	}
	if runtime.GOOS == "windows" {
		return // Go reports a fixed mode on Windows; the permission bits are meaningful elsewhere
	}
	if fi, err := os.Stat(out); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("published folder mode = %v (%v), want 0755", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(filepath.Join(out, "maps.json")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("published file mode = %v (%v), want 0644", fi.Mode().Perm(), err)
	}
}

// The staged tree is kept when publishing fails, because the error points the reader at it; any other failure
// removes it.
func TestCleanupStaging(t *testing.T) {
	mk := func(t *testing.T) string {
		dir := filepath.Join(t.TempDir(), "staged")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	kept := mk(t)
	cleanupStaging(kept, false, true)
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a publish failure removed the finished bake: %v", err)
	}
	gone := mk(t)
	cleanupStaging(gone, false, false)
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Errorf("a bake that failed before publishing left its staging folder: %v", err)
	}
	published := mk(t)
	cleanupStaging(published, true, false)
	if _, err := os.Stat(published); err != nil {
		t.Errorf("the cleanup touched a published tree: %v", err)
	}
}

// Publishing is one rename of the finished tree: the destination appears whole, and no staging name is left.
func TestPublishStagedMovesTheWholeTree(t *testing.T) {
	parent := t.TempDir()
	out := filepath.Join(parent, "art")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	staging, err := newStaging(out)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(staging) != parent {
		t.Fatalf("staging %s is not beside %s", staging, out)
	}
	if strings.HasPrefix(staging, out+string(os.PathSeparator)) {
		t.Fatalf("staging %s is inside the destination", staging)
	}
	if err := os.MkdirAll(filepath.Join(staging, "minimap"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "maps.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "minimap", "7.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishStaged(staging, out); err != nil {
		t.Fatalf("publishStaged: %v", err)
	}
	for _, name := range []string{"maps.json", "minimap/7.png"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Errorf("%s did not land in the output folder: %v", name, err)
		}
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Errorf("staging folder %s is still there", staging)
	}
}

// A destination that filled up while the bake ran is refused: nothing moves, the staged tree is still named in
// the error, and the same command succeeds once the destination is empty again.
func TestPublishStagedLeavesBothFoldersForARetry(t *testing.T) {
	parent := t.TempDir()
	out := filepath.Join(parent, "art")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	staging, err := newStaging(out)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(staging)
	keep := filepath.Join(out, "keep.txt")
	if err := os.WriteFile(keep, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "maps.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = publishStaged(staging, out)
	if err == nil {
		t.Fatal("publishStaged published into a destination that filled up")
	}
	if !strings.Contains(err.Error(), staging) {
		t.Errorf("the error does not name the staged tree: %v", err)
	}
	if _, statErr := os.Stat(keep); statErr != nil {
		t.Errorf("the destination changed: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(staging, "maps.json")); statErr != nil {
		t.Errorf("the staged tree is gone: %v", statErr)
	}
	if err := os.Remove(keep); err != nil {
		t.Fatal(err)
	}
	if err := publishStaged(staging, out); err != nil {
		t.Fatalf("the retry failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "maps.json")); err != nil {
		t.Errorf("the retry did not publish: %v", err)
	}
}

// Two bakes never share a staging folder, and creating one does not create the destination.
func TestNewStagingIsExclusive(t *testing.T) {
	out := filepath.Join(t.TempDir(), "art")
	a, err := newStaging(out)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(a)
	b, err := newStaging(out)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(b)
	if a == b {
		t.Fatalf("two bakes got the same staging folder %s", a)
	}
	if base := filepath.Base(a); !strings.HasPrefix(base, "art.mapart-bake-") {
		t.Errorf("staging folder %q does not name the destination it will become", base)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("creating staging created the destination: %v", err)
	}
}

// The requested ids keep their order, duplicates are dropped, and an id Map.db2 does not carry is an error.
func TestPickMapsKeepsOrder(t *testing.T) {
	rows := []db2.Map{{ID: 1, MapName: "Kalimdor"}, {ID: 0, MapName: "Eastern Kingdoms"}}
	got, err := pickMaps(rows, uniqueIDs([]uint32{0, 1, 0}))
	if err != nil {
		t.Fatalf("pickMaps: %v", err)
	}
	if len(got) != 2 || got[0].ID != 0 || got[1].ID != 1 {
		t.Fatalf("pickMaps = %+v, want 0 then 1", got)
	}
	if _, err := pickMaps(rows, []uint32{5}); err == nil || !strings.Contains(err.Error(), "5") {
		t.Fatalf("pickMaps with an unknown id = %v, want a refusal naming 5", err)
	}
}
