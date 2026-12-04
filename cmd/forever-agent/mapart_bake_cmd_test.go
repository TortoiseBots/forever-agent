package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runMapartBake runs the command with args and returns its exit code and both streams.
func runMapartBake(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"mapart-bake"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// mapartBakeInstall writes the two marker files a bake's flags are checked against.
func mapartBakeInstall(t *testing.T) (cascDir, db2Dir string) {
	t.Helper()
	dir := t.TempDir()
	cascDir = filepath.Join(dir, "client")
	db2Dir = filepath.Join(dir, "dbc")
	for _, d := range []string{cascDir, db2Dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cascDir, ".build.info"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(db2Dir, "Map.db2"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return cascDir, db2Dir
}

// The four settings a bake cannot run without are usage errors before anything is opened: --casc needs a
// .build.info, --db2 a Map.db2, --out an absolute path, --maps at least one id.
func TestMapArtBakeValidatesItsFlags(t *testing.T) {
	cascDir, db2Dir := mapartBakeInstall(t)
	out := filepath.Join(t.TempDir(), "bake")
	for name, args := range map[string][]string{
		"no casc":    {"--db2", db2Dir, "--out", out, "--maps", "0"},
		"no build":   {"--casc", t.TempDir(), "--db2", db2Dir, "--out", out, "--maps", "0"},
		"no db2":     {"--casc", cascDir, "--out", out, "--maps", "0"},
		"no map.db2": {"--casc", cascDir, "--db2", t.TempDir(), "--out", out, "--maps", "0"},
		"no out":     {"--casc", cascDir, "--db2", db2Dir, "--maps", "0"},
		"relative":   {"--casc", cascDir, "--db2", db2Dir, "--out", "bake", "--maps", "0"},
		"no maps":    {"--casc", cascDir, "--db2", db2Dir, "--out", out},
		"bad maps":   {"--casc", cascDir, "--db2", db2Dir, "--out", out, "--maps", "0,x"},
		"empty id":   {"--casc", cascDir, "--db2", db2Dir, "--out", out, "--maps", "0,,1"},
		"positional": {"--casc", cascDir, "--db2", db2Dir, "--out", out, "--maps", "0", "extra"},
		"unknown":    {"--casc", cascDir, "--db2", db2Dir, "--out", out, "--maps", "0", "--nope"},
	} {
		code, _, stderr := runMapartBake(t, args...)
		if code != exitUsage {
			t.Errorf("%s: exit %d, want %d (stderr %q)", name, code, exitUsage, stderr)
		}
		if stderr == "" {
			t.Errorf("%s: no message on stderr", name)
		}
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("a refused run created %s", out)
	}
}

// A refused bake leaves no folder behind, whatever the output path held.
func TestMapArtBakeRefusesANonEmptyOut(t *testing.T) {
	cascDir, db2Dir := mapartBakeInstall(t)
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "keep"), []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runMapartBake(t, "--casc", cascDir, "--db2", db2Dir, "--out", out, "--maps", "0")
	if code != 1 || !strings.Contains(stderr, "not empty") {
		t.Fatalf("exit %d stderr %q, want a refusal saying the folder is not empty", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(out, "keep")); err != nil {
		t.Errorf("the refused run removed the existing file: %v", err)
	}
}

// A bake that fails leaves the destination exactly as it was — absent here — so the same command can be run
// again: the staging folder lives beside --out and only a finished, validated tree is renamed into place.
func TestMapArtBakeLeavesNoFolderWhenItFails(t *testing.T) {
	cascDir, db2Dir := mapartBakeInstall(t)
	out := filepath.Join(t.TempDir(), "art")
	for i := 1; i <= 2; i++ { // twice: a failed run must not block its own retry
		code, _, stderr := runMapartBake(t, "--casc", cascDir, "--db2", db2Dir, "--out", out, "--maps", "0")
		if code == exitOK {
			t.Fatalf("a bake against a placeholder Map.db2 succeeded (stderr %q)", stderr)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatalf("run %d left %s behind: %v", i, out, err)
		}
	}
	// The staging folder is beside the destination, and it is gone as well.
	entries, err := os.ReadDir(filepath.Dir(out))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".bake-staging-") {
			t.Errorf("a failed bake left its staging folder %s behind", e.Name())
		}
	}
}

// --check reads a finished folder and writes nothing, without a client or DB2 folder: it is the verification
// half of the bake, and the exporter's own inputs are the rule.
func TestMapArtBakeCheckReadsAndWritesNothing(t *testing.T) {
	out := t.TempDir()
	writeCheckFixture(t, out)
	before := dirEntries(t, out)
	code, stdout, stderr := runMapartBake(t, "--check", "--out", out, "--maps", "0")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "check passed") {
		t.Errorf("stdout %q does not say the check passed", stdout)
	}
	after := dirEntries(t, out)
	if strings.Join(before, ",") != strings.Join(after, ",") {
		t.Errorf("--check changed the folder:\nbefore %v\nafter %v", before, after)
	}
}

// --check on a folder with a gap exits non-zero and names it.
func TestMapArtBakeCheckNamesAGap(t *testing.T) {
	out := t.TempDir()
	writeCheckFixture(t, out)
	if err := os.Remove(filepath.Join(out, "minimap", "7.png")); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runMapartBake(t, "--check", "--out", out, "--maps", "0")
	if code != 1 || !strings.Contains(stderr, "minimap/7.png") {
		t.Fatalf("exit %d stderr %q, want a failure naming the missing tile", code, stderr)
	}
}

// writeCheckFixture is the smallest folder mapart.Run's check accepts for map 0.
func writeCheckFixture(t *testing.T, dir string) {
	t.Helper()
	mapsJSON := `{"source":"x","tile_yd":533.33333333,"maps":[{"id":0,"name":"Eastern Kingdoms","art":[8,4],` +
		`"bounds":{"xN":100,"xS":-100,"y0":-100,"y1":100},"base":"/map/world_0.png",` +
		`"tiles":[{"file":"7.png","fdid":7,"xN":100,"xS":0,"y0":0,"y1":100}],` +
		`"world":{"frame":[1,2,3,4,0.1,0.2,0.3,0.4],"crop":[0,0,1,1]}}]}`
	for name, data := range map[string]string{
		"maps.json":        mapsJSON,
		"atlas.json":       `{"tiles":[{"i":5,"j":0,"map":0,"w":{"xN":1,"xS":0,"y0":0,"y1":1}}]}`,
		"city.json":        `{"list":[]}`,
		"zone_shapes.json": `{"maps":{"0":{},"1":{}}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, size := range map[string][2]int{
		"world_0.png":       {8, 4},
		"minimap/7.png":     {16, 16},
		"atlas/5_0.png":     {16, 16},
		"zone/947_full.png": {16, 16},
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, image.NewNRGBA(image.Rect(0, 0, size[0], size[1]))); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// dirEntries is the folder's tree, sorted, so a before/after comparison sees any write.
func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
