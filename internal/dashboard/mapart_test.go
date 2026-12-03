package dashboard

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeArtFile writes one file of the map art folder, making its sub-folders.
func writeArtFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeArtManifest writes <map id>.json and the tiles it names, each a fake PNG.
func writeArtManifest(t *testing.T, dir, name, manifest string, tiles ...string) {
	t.Helper()
	for _, f := range tiles {
		writeArtFile(t, dir, f, "\x89PNG fake")
	}
	writeArtFile(t, dir, name, manifest)
}

// oneTile is a manifest of map 0 with one layer and one tile, for the cases that only change a number or a file name.
func oneTile(file string, x, y, w, h float64) string {
	return fmt.Sprintf(`{"map":0,"name":"Eastern Kingdoms","layers":[{"id":"atlas","label":"Atlas","tiles":[{"file":%q,"x":%v,"y":%v,"w":%v,"h":%v}]}]}`,
		file, x, y, w, h)
}

// The extractor's manifest: two layers, the file's order kept as the draw order, every file checked inside the folder.
func TestMapArtManifest(t *testing.T) {
	dir := t.TempDir()
	const man = `{"map":0,"name":"Eastern Kingdoms","layers":[
		{"id":"atlas","label":"Atlas (drawn map)","max_ypp":12,"tiles":[
			{"file":"atlas/23_8.png","x":-16000,"y":-7466.6,"w":1427.5,"h":1427.5},
			{"file":"atlas/24_8.png","x":-14572.5,"y":-7466.6,"w":1427.5,"h":1427.5}]},
		{"id":"city","label":"Stormwind","max_ypp":2,"tiles":[
			{"file":"city/stormwind.png","x":-9000,"y":-1000,"w":800,"h":600}]}]}`
	writeArtManifest(t, dir, "0.json", man, "atlas/23_8.png", "atlas/24_8.png", "city/stormwind.png")

	art, err := LoadMapArt(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if art.Map != 0 || art.Name != "Eastern Kingdoms" || len(art.Layers) != 2 {
		t.Fatalf("art = %+v", art)
	}
	if l := art.Layers[0]; l.ID != "atlas" || l.Label != "Atlas (drawn map)" || l.MaxYPP != 12 || len(l.Tiles) != 2 {
		t.Errorf("atlas = %+v", l)
	}
	if got, want := art.Layers[1].Tiles[0].URL, "/mapart/0/city/stormwind.png"; got != want {
		t.Errorf("url = %s, want %s", got, want)
	}
	if tl := art.Layers[1].Tiles[0]; tl.X != -9000 || tl.Y != -1000 || tl.W != 800 || tl.H != 600 {
		t.Errorf("rectangle = %+v", tl)
	}
	if art.Layers[1].MaxYPP != 2 {
		t.Errorf("city max_ypp = %v, want 2", art.Layers[1].MaxYPP)
	}
	// a map the folder has no manifest for is no art at all
	if _, err := LoadMapArt(dir, 1); err == nil || !strings.Contains(err.Error(), "no 1.json") {
		t.Errorf("map 1 = %v, want the missing manifest reason", err)
	}
	// a layer's absent max_ypp draws it at every zoom
	writeArtFile(t, dir, "always.png", "\x89PNG fake")
	writeArtManifest(t, dir, "1.json", `{"map":1,"name":"x","layers":[{"id":"a","tiles":[{"file":"always.png","x":0,"y":0,"w":1,"h":1}]}]}`)
	if art, err := LoadMapArt(dir, 1); err != nil || art.Layers[0].MaxYPP != 0 {
		t.Errorf("map 1 = %+v, %v, want max_ypp 0", art, err)
	}
	// no folder at all, the reason the page shows
	if _, err := LoadMapArt("", 0); err == nil || !strings.Contains(err.Error(), "--map-art") {
		t.Errorf("no folder = %v, want the --map-art reason", err)
	}
}

// A manifest is refused when its map id is not the file's, a layer or tile list is empty, a number is not finite and positive, or
// a file is not a relative .png that SafeJoin finds inside the folder.
func TestMapArtRefused(t *testing.T) {
	tests := []struct {
		name     string
		manifest string
		tile     string // the tile file to write beside the manifest, if any
	}{
		{"map id does not match the file name", strings.Replace(oneTile("a.png", 0, 0, 1, 1), `"map":0`, `"map":1`, 1), "a.png"},
		{"no map id", strings.Replace(oneTile("a.png", 0, 0, 1, 1), `"map":0,`, "", 1), "a.png"},
		{"no layers", `{"map":0,"name":"x","layers":[]}`, ""},
		{"no tiles", `{"map":0,"name":"x","layers":[{"id":"a","tiles":[]}]}`, ""},
		{"a layer without an id", `{"map":0,"name":"x","layers":[{"id":" ","tiles":[{"file":"a.png","x":0,"y":0,"w":1,"h":1}]}]}`, "a.png"},
		{"a negative max_ypp", strings.Replace(oneTile("a.png", 0, 0, 1, 1), `"tiles"`, `"max_ypp":-1,"tiles"`, 1), "a.png"},
		{"a zero width", oneTile("a.png", 0, 0, 0, 1), "a.png"},
		{"a negative height", oneTile("a.png", 0, 0, 1, -1), "a.png"},
		{"an absolute file", oneTile("/a.png", 0, 0, 1, 1), ""},
		{"a dot-dot file", oneTile("../a.png", 0, 0, 1, 1), ""},
		{"a backslash file", oneTile(`atlas\a.png`, 0, 0, 1, 1), ""},
		{"a file that is not a png", oneTile("a.jpg", 0, 0, 1, 1), ""},
		{"a missing tile", oneTile("gone.png", 0, 0, 1, 1), ""},
		{"not JSON", `{broken`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.tile != "" {
				writeArtFile(t, dir, tc.tile, "\x89PNG fake")
			}
			writeArtFile(t, dir, "0.json", tc.manifest)
			if art, err := LoadMapArt(dir, 0); err == nil {
				t.Fatalf("loaded %+v, want a refusal", art)
			} else if err.Error() == "" {
				t.Error("the refusal has no reason")
			}
		})
	}

	// a manifest too big to be one is not read
	big := t.TempDir()
	writeArtFile(t, big, "0.json", strings.Repeat(" ", maxMapArtManifest+1)+oneTile("a.png", 0, 0, 1, 1))
	if _, err := LoadMapArt(big, 0); err == nil {
		t.Error("an oversized manifest was read")
	}

	// a tile that is a symbolic link out of the folder is refused
	outside := t.TempDir()
	writeArtFile(t, outside, "a.png", "\x89PNG fake")
	link := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "a.png"), filepath.Join(link, "a.png")); err != nil {
		t.Log("no symbolic links here: the escape by link is not checked")
	} else {
		writeArtFile(t, link, "0.json", oneTile("a.png", 0, 0, 1, 1))
		if _, err := LoadMapArt(link, 0); err == nil {
			t.Error("a symlinked tile out of the folder was loaded")
		}
	}
}

// The two routes: one map's art as JSON with a URL per tile, the tiles themselves as image/png from inside the folder only, and
// 404 with one line of reason when there is no folder or no manifest.
func TestMapArtRoutes(t *testing.T) {
	dir := t.TempDir()
	const man = `{"map":0,"name":"Eastern Kingdoms","layers":[
		{"id":"atlas","label":"Atlas (drawn map)","max_ypp":12,"tiles":[{"file":"atlas/23_8.png","x":-16000,"y":-7466.6,"w":1427.5,"h":1427.5}]},
		{"id":"city","label":"Stormwind","max_ypp":2,"tiles":[{"file":"city/stormwind.png","x":-9000,"y":-1000,"w":800,"h":600}]}]}`
	writeArtManifest(t, dir, "0.json", man, "atlas/23_8.png", "city/stormwind.png")
	writeArtFile(t, dir, "stray.txt", "no")
	writeArtFile(t, dir, "9/stray.png", "\x89PNG fake") // a picture of a map with no manifest is not art

	p := NewPoller(Options{MapArtDir: dir, ConfigDir: t.TempDir(), Agents: "auto"})
	srv := httptest.NewServer(Handler(p, "", nil))
	defer srv.Close()
	get := func(path string) (int, string, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
	}

	code, ct, body := get("/api/mapart/0")
	if code != 200 || ct != "application/json" {
		t.Fatalf("/api/mapart/0 = %d %s %s", code, ct, body)
	}
	var art struct {
		Map    uint32 `json:"map"`
		Name   string `json:"name"`
		Layers []struct {
			ID     string  `json:"id"`
			Label  string  `json:"label"`
			MaxYPP float64 `json:"max_ypp"`
			Tiles  []struct {
				URL string  `json:"url"`
				X   float64 `json:"x"`
				Y   float64 `json:"y"`
				W   float64 `json:"w"`
				H   float64 `json:"h"`
			} `json:"tiles"`
		} `json:"layers"`
	}
	if err := json.Unmarshal([]byte(body), &art); err != nil {
		t.Fatalf("art = %s: %v", body, err)
	}
	if art.Map != 0 || art.Name != "Eastern Kingdoms" || len(art.Layers) != 2 {
		t.Fatalf("art = %+v", art)
	}
	if l := art.Layers[0]; l.ID != "atlas" || l.MaxYPP != 12 || len(l.Tiles) != 1 || l.Tiles[0].URL != "/mapart/0/atlas/23_8.png" {
		t.Errorf("atlas = %+v", l)
	}
	if tl := art.Layers[1].Tiles[0]; tl.X != -9000 || tl.W != 800 || tl.H != 600 {
		t.Errorf("city tile = %+v", tl)
	}

	// no manifest, a bad id or a longer path: 404, JSON, one line of reason
	for _, path := range []string{"/api/mapart/1", "/api/mapart/abc", "/api/mapart/", "/api/mapart/-1", "/api/mapart/0/x"} {
		code, ct, body := get(path)
		if code != 404 || ct != "application/json" {
			t.Errorf("%s = %d %s %s, want 404 JSON", path, code, ct, body)
			continue
		}
		var reason struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(body), &reason); err != nil || reason.Reason == "" {
			t.Errorf("%s reason = %s", path, body)
		}
	}
	if _, _, body := get("/api/mapart/1"); !strings.Contains(body, "no 1.json") {
		t.Errorf("missing manifest reason = %s", body)
	}

	if code, ct, body := get("/mapart/0/atlas/23_8.png"); code != 200 || ct != "image/png" || !strings.HasPrefix(body, "\x89PNG") {
		t.Errorf("image = %d %s %q", code, ct, body)
	}
	for _, path := range []string{
		"/mapart/0/0.json", "/mapart/0/stray.txt", "/mapart/0/atlas/23_8.jpg", "/mapart/0/atlas", "/mapart/0/",
		"/mapart/", "/mapart/abc/atlas/23_8.png", "/mapart/0/nope.png", "/mapart/0/../0.json", "/mapart/0/%2e%2e/0.json",
		"/mapart/9/stray.png",
	} {
		if code, _, body := get(path); code == 200 {
			t.Errorf("%s was served: %s", path, body)
		}
	}

	// a tile that is a symbolic link out of the folder is never served
	outside := t.TempDir()
	writeArtFile(t, outside, "x.png", "\x89PNG out")
	if err := os.Symlink(filepath.Join(outside, "x.png"), filepath.Join(dir, "x.png")); err != nil {
		t.Log("no symbolic links here")
	} else if code, _, body := get("/mapart/0/x.png"); code == 200 {
		t.Errorf("a symlinked tile out of the folder was served: %s", body)
	}

	// the guard keeps both routes read-only
	resp, err := http.Post(srv.URL+"/api/mapart/0", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/mapart/0 = %d, want 405", resp.StatusCode)
	}
	resp, err = http.Head(srv.URL + "/mapart/0/atlas/23_8.png")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("HEAD image = %d, want 200", resp.StatusCode)
	}

	// no folder configured: both routes answer 404 with the --map-art reason
	p2 := NewPoller(Options{ConfigDir: t.TempDir(), Agents: "auto"})
	srv2 := httptest.NewServer(Handler(p2, "", nil))
	defer srv2.Close()
	for _, path := range []string{"/api/mapart/0", "/mapart/0/atlas/23_8.png"} {
		resp, err := http.Get(srv2.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 404 || !strings.Contains(string(b), "--map-art") {
			t.Errorf("%s without a folder = %d %s, want 404 with the --map-art reason", path, resp.StatusCode, b)
		}
	}
}
