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

// artGet fetches one path of a test server and returns its status, content type, cache control and body.
func artGet(t *testing.T, srv *httptest.Server, path string) (code int, ct, cache, body string) {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"), string(b)
}

// A layer's style says what the art is made of: "terrain" and "atlas" are kept and reach the page, a layer with no style carries
// none, and any other value is refused with the layer named.
func TestMapArtLayerStyle(t *testing.T) {
	dir := t.TempDir()
	const man = `{"map":0,"name":"Eastern Kingdoms","layers":[
		{"id":"terrain","label":"Terrain","style":"terrain","tiles":[{"file":"t/a.png","x":0,"y":0,"w":1,"h":1}]},
		{"id":"atlas","label":"Atlas","style":"atlas","max_ypp":12,"tiles":[{"file":"a/b.png","x":0,"y":0,"w":1,"h":1}]},
		{"id":"city","label":"Stormwind","max_ypp":2,"tiles":[{"file":"c/d.png","x":0,"y":0,"w":1,"h":1}]}]}`
	writeArtManifest(t, dir, "0.json", man, "t/a.png", "a/b.png", "c/d.png")

	art, err := LoadMapArt(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(art.Layers) != 3 {
		t.Fatalf("layers = %+v", art.Layers)
	}
	if got := art.Layers[0].Style; got != "terrain" {
		t.Errorf("terrain style = %q, want terrain", got)
	}
	if got := art.Layers[1].Style; got != "atlas" {
		t.Errorf("atlas style = %q, want atlas", got)
	}
	if got := art.Layers[2].Style; got != "" {
		t.Errorf("a layer with no style = %q, want it empty", got)
	}

	// the served layers carry it, and an empty style stays out of the JSON
	p := NewPoller(Options{MapArtDir: dir, ConfigDir: t.TempDir(), Agents: "auto"})
	srv := httptest.NewServer(Handler(p, "", nil))
	defer srv.Close()
	code, ct, _, body := artGet(t, srv, "/api/mapart/0")
	if code != 200 || ct != "application/json" {
		t.Fatalf("/api/mapart/0 = %d %s %s", code, ct, body)
	}
	var served struct {
		Layers []struct {
			ID    string `json:"id"`
			Style string `json:"style"`
		} `json:"layers"`
	}
	if err := json.Unmarshal([]byte(body), &served); err != nil {
		t.Fatalf("art = %s: %v", body, err)
	}
	if len(served.Layers) != 3 || served.Layers[0].Style != "terrain" || served.Layers[1].Style != "atlas" || served.Layers[2].Style != "" {
		t.Errorf("served layers = %+v", served.Layers)
	}
	if n := strings.Count(body, `"style"`); n != 2 {
		t.Errorf("style appears %d times in %s, want only the two layers that have one", n, body)
	}

	// any other style is refused, and the reason names the layer
	bad := t.TempDir()
	const zone = `{"map":0,"name":"x","layers":[{"id":"floors","style":"zone","tiles":[{"file":"x.png","x":0,"y":0,"w":1,"h":1}]}]}`
	writeArtManifest(t, bad, "0.json", zone, "x.png")
	if _, err := LoadMapArt(bad, 0); err == nil {
		t.Error("a layer of style zone was loaded")
	} else if !strings.Contains(err.Error(), `layer "floors" has style "zone"`) || !strings.Contains(err.Error(), "terrain") {
		t.Errorf("style refusal = %v, want the layer and the wanted values named", err)
	}
	// the route answers the same one line as a 404 reason
	pb := NewPoller(Options{MapArtDir: bad, ConfigDir: t.TempDir(), Agents: "auto"})
	srvb := httptest.NewServer(Handler(pb, "", nil))
	defer srvb.Close()
	if code, ct, _, body := artGet(t, srvb, "/api/mapart/0"); code != 404 || ct != "application/json" || !strings.Contains(body, `style`) {
		t.Errorf("/api/mapart/0 with a bad style = %d %s %s, want 404 JSON naming the style", code, ct, body)
	}
}

// The art index lists every <map id>.json the folder holds, by map id, and answers 404 with one line of reason when the folder has
// none.
func TestMapArtIndex(t *testing.T) {
	dir := t.TempDir()
	writeArtManifest(t, dir, "1.json", strings.Replace(oneTile("one.png", 0, 0, 1, 1), `"map":0`, `"map":1`, 1), "one.png")
	writeArtManifest(t, dir, "0.json", oneTile("zero.png", 0, 0, 1, 1), "zero.png")
	// neither a junk file nor a name that is not a plain decimal id is a manifest
	writeArtFile(t, dir, "junk.txt", "no")
	writeArtFile(t, dir, "notes.json", `{"map":2,"name":"Notes"}`)
	writeArtFile(t, dir, "01.json", `{"map":3,"name":"Leading zero"}`)

	maps, err := MapArtIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(maps) != 2 || maps[0].Map != 0 || maps[1].Map != 1 {
		t.Fatalf("index = %+v, want maps 0 and 1", maps)
	}
	if maps[0].Name != "Eastern Kingdoms" || maps[1].Name != "Eastern Kingdoms" {
		t.Errorf("names = %q, %q", maps[0].Name, maps[1].Name)
	}

	p := NewPoller(Options{MapArtDir: dir, ConfigDir: t.TempDir(), Agents: "auto"})
	srv := httptest.NewServer(Handler(p, "", nil))
	defer srv.Close()
	code, ct, _, body := artGet(t, srv, "/api/mapart")
	if code != 200 || ct != "application/json" {
		t.Fatalf("/api/mapart = %d %s %s", code, ct, body)
	}
	var got struct {
		Maps []MapArtIndexEntry `json:"maps"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("index = %s: %v", body, err)
	}
	if len(got.Maps) != 2 || got.Maps[0].Map != 0 || got.Maps[1].Map != 1 {
		t.Fatalf("index = %+v, want maps 0 and 1", got.Maps)
	}
	if i, j := strings.Index(body, `"map":0`), strings.Index(body, `"map":1`); i < 0 || j < 0 || i > j {
		t.Errorf("index body = %s, want map 0 before map 1", body)
	}
	// the exact path did not shadow one map's art
	if code, _, _, body := artGet(t, srv, "/api/mapart/0"); code != 200 || !strings.Contains(body, "\"layers\"") {
		t.Errorf("/api/mapart/0 = %d %s, want the art", code, body)
	}

	// a folder with no manifest is 404 with one line of reason
	empty := t.TempDir()
	writeArtFile(t, empty, "junk.txt", "no")
	pe := NewPoller(Options{MapArtDir: empty, ConfigDir: t.TempDir(), Agents: "auto"})
	srve := httptest.NewServer(Handler(pe, "", nil))
	defer srve.Close()
	code, ct, _, body = artGet(t, srve, "/api/mapart")
	if code != 404 || ct != "application/json" || !strings.Contains(body, "\"reason\"") || !strings.Contains(body, "manifest") {
		t.Errorf("/api/mapart of an empty folder = %d %s %s, want 404 JSON with a reason", code, ct, body)
	}
}

// The map data routes pass the extractor's bytes through untouched: zones, zone shapes and the world frame, each only at its own
// path, with no-store, and 404 for anything else.
func TestMapArtMapData(t *testing.T) {
	dir := t.TempDir()
	const zones = `{"zones":[{"name":"Elwynn Forest","min":0,"max":100}]}` + "\n"
	const shapes = `{"shapes":[{"id":1,"points":[[0,0],[1,0],[1,1]]}]}`
	const world = `{"world":{"width":1000,"height":500},"origin":{"x":-16000,"y":-7466.6}}`
	writeArtFile(t, dir, "zones.json", zones)
	writeArtFile(t, dir, "zone_shapes.json", shapes)
	writeArtFile(t, dir, "world.json", world)
	writeArtFile(t, dir, "secret.json", `{"secret":true}`)

	p := NewPoller(Options{MapArtDir: dir, ConfigDir: t.TempDir(), Agents: "auto"})
	srv := httptest.NewServer(Handler(p, "", nil))
	defer srv.Close()

	for _, tc := range []struct{ path, want string }{
		{"/api/mapdata/zones", zones},
		{"/api/mapdata/zone-shapes", shapes},
		{"/api/mapdata/world", world},
	} {
		code, ct, cache, body := artGet(t, srv, tc.path)
		if code != 200 || ct != "application/json" || cache != "no-store" {
			t.Errorf("%s = %d %s %q, want 200 application/json no-store", tc.path, code, ct, cache)
		}
		if body != tc.want {
			t.Errorf("%s = %q, want the file's exact bytes %q", tc.path, body, tc.want)
		}
	}

	// only the three names, and nothing else under the path
	for _, path := range []string{"/api/mapdata/secret", "/api/mapdata/zones/extra", "/api/mapdata/", "/api/mapdata"} {
		code, ct, _, body := artGet(t, srv, path)
		if code != 404 || ct != "application/json" || !strings.Contains(body, "\"reason\"") {
			t.Errorf("%s = %d %s %s, want 404 JSON with a reason", path, code, ct, body)
		}
	}
	// a dot-dot path never reaches a file: the server answers 404, and never the file it points at
	if code, _, _, body := artGet(t, srv, "/api/mapdata/../secret"); code != 404 || strings.Contains(body, "true") {
		t.Errorf("/api/mapdata/../secret = %d %s, want 404 and no file", code, body)
	}

	// a file the folder does not hold is 404 with the file's name in the reason
	part := t.TempDir()
	writeArtFile(t, part, "zones.json", zones)
	pp := NewPoller(Options{MapArtDir: part, ConfigDir: t.TempDir(), Agents: "auto"})
	srvp := httptest.NewServer(Handler(pp, "", nil))
	defer srvp.Close()
	if code, ct, _, body := artGet(t, srvp, "/api/mapdata/world"); code != 404 || ct != "application/json" || !strings.Contains(body, "world.json") {
		t.Errorf("/api/mapdata/world with no file = %d %s %s, want 404 naming world.json", code, ct, body)
	}

	// no folder at all: the --map-art reason
	pn := NewPoller(Options{ConfigDir: t.TempDir(), Agents: "auto"})
	srvn := httptest.NewServer(Handler(pn, "", nil))
	defer srvn.Close()
	if code, _, _, body := artGet(t, srvn, "/api/mapdata/zones"); code != 404 || !strings.Contains(body, "--map-art") {
		t.Errorf("/api/mapdata/zones without a folder = %d %s, want 404 with the --map-art reason", code, body)
	}
}

// The map data guard refuses a file over the cap. The bound is checked directly, and the handler is shown to refuse an oversized
// file made sparse with Truncate, so neither case writes or allocates 8 MB.
func TestMapArtMapDataCap(t *testing.T) {
	if maxMapData != 8<<20 {
		t.Errorf("maxMapData = %d, want 8 MiB", maxMapData)
	}
	if mapDataFits(maxMapData + 1) {
		t.Errorf("mapDataFits(%d) = true, want one byte over the cap refused", maxMapData+1)
	}
	if !mapDataFits(maxMapData) {
		t.Errorf("mapDataFits(%d) = false, want the cap itself served", maxMapData)
	}

	dir := t.TempDir()
	writeArtFile(t, dir, "zones.json", "{}")
	if err := os.Truncate(filepath.Join(dir, "zones.json"), maxMapData+1); err != nil {
		t.Fatal(err)
	}
	p := NewPoller(Options{MapArtDir: dir, ConfigDir: t.TempDir(), Agents: "auto"})
	srv := httptest.NewServer(Handler(p, "", nil))
	defer srv.Close()
	code, ct, _, body := artGet(t, srv, "/api/mapdata/zones")
	if code != 404 || ct != "application/json" || !strings.Contains(body, "cap") {
		t.Errorf("an oversized zones.json = %d %s %s, want 404 JSON naming the cap", code, ct, body)
	}
}

// The index bounds its scan, not only its answer: with every file valid, the lowest ids fill the answer and the rest are never
// opened, so a folder of thousands of manifests cannot make the route read them all. (A broken file does not fill a slot; see
// TestMapArtIndexSkipsBroken.)
func TestMapArtIndexCap(t *testing.T) {
	dir := t.TempDir()
	for id := 0; id < maxMapArtIndex+6; id++ {
		man := fmt.Sprintf(`{"map":%d,"name":"m%d","layers":[{"id":"a","tiles":[{"file":"a%d.png","x":0,"y":0,"w":1,"h":1}]}]}`, id, id, id)
		writeArtManifest(t, dir, fmt.Sprintf("%d.json", id), man, fmt.Sprintf("a%d.png", id))
	}
	maps, err := MapArtIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(maps) != maxMapArtIndex {
		t.Fatalf("index = %d entries, want the %d cap", len(maps), maxMapArtIndex)
	}
	for i, m := range maps {
		if m.Map != uint32(i) {
			t.Fatalf("entry %d = map %d, want the lowest ids in order", i, m.Map)
		}
	}
}

// A .png the map's manifest does not list is not that map's art, even when it sits in the folder.
func TestMapArtImageUnlisted(t *testing.T) {
	dir := t.TempDir()
	writeArtManifest(t, dir, "0.json", oneTile("a.png", 0, 0, 1, 1), "a.png")
	writeArtFile(t, dir, "b.png", "\x89PNG fake")

	p := NewPoller(Options{MapArtDir: dir, ConfigDir: t.TempDir(), Agents: "auto"})
	srv := httptest.NewServer(Handler(p, "", nil))
	defer srv.Close()

	if code, _, _, body := artGet(t, srv, "/mapart/0/a.png"); code != 200 {
		t.Fatalf("the listed picture = %d %s, want 200", code, body)
	}
	if code, _, _, body := artGet(t, srv, "/mapart/0/b.png"); code != 404 {
		t.Fatalf("an unlisted picture = %d %s, want 404", code, body)
	}
}

// world.json's pictures are served under the map id the page asks them with, even though only world.json names them: the
// world frame's atlas and each continent's terrain crop. A name of another shape admits nothing, and a picture neither file
// names stays 404.
func TestMapArtWorldPictures(t *testing.T) {
	dir := t.TempDir()
	writeArtManifest(t, dir, "0.json", oneTile("a.png", 0, 0, 1, 1), "a.png")
	writeArtManifest(t, dir, "1.json", strings.Replace(oneTile("b.png", 0, 0, 1, 1), `"map":0`, `"map":1`, 1), "b.png")
	const world = `{"w":1002,"h":668,"atlas":"world_atlas.png","continents":[
		{"map":0,"name":"Eastern Kingdoms","terrain":"world_crop_0.png"},
		{"map":1,"name":"Kalimdor","terrain":"world_crop_1.png"}]}`
	writeArtFile(t, dir, "world.json", world)
	writeArtFile(t, dir, "world_atlas.png", "\x89PNG atlas")
	writeArtFile(t, dir, "world_crop_0.png", "\x89PNG crop")
	writeArtFile(t, dir, "world_crop_1.png", "\x89PNG crop")
	writeArtFile(t, dir, "stray.png", "\x89PNG stray")

	p := NewPoller(Options{MapArtDir: dir, ConfigDir: t.TempDir(), Agents: "auto"})
	srv := httptest.NewServer(Handler(p, "", nil))
	defer srv.Close()

	for _, path := range []string{
		"/mapart/0/world_crop_0.png", "/mapart/1/world_crop_1.png", "/mapart/0/world_atlas.png",
	} {
		if code, ct, _, body := artGet(t, srv, path); code != 200 || ct != "image/png" {
			t.Errorf("%s = %d %s %q, want 200 image/png", path, code, ct, body)
		}
	}
	if code, _, _, body := artGet(t, srv, "/mapart/0/stray.png"); code != 404 {
		t.Errorf("a picture in neither file = %d %s, want 404", code, body)
	}

	// The names are cached by world.json's size and time: a rewrite is seen on the next request, and a name the new file
	// dropped stops being admitted.
	writeArtFile(t, dir, "world.json", `{"atlas":"atlas_two.png","continents":[{"map":0,"terrain":"crop_two.png"}]}`)
	for _, name := range []string{"atlas_two.png", "crop_two.png"} {
		writeArtFile(t, dir, name, "\x89PNG again")
	}
	for _, path := range []string{"/mapart/0/atlas_two.png", "/mapart/0/crop_two.png"} {
		if code, ct, _, body := artGet(t, srv, path); code != 200 || ct != "image/png" {
			t.Errorf("after the rewrite %s = %d %s %q, want 200 image/png", path, code, ct, body)
		}
	}
	if code, _, _, body := artGet(t, srv, "/mapart/0/world_crop_0.png"); code == 200 {
		t.Errorf("a name the rewritten world.json dropped was still served: %s", body)
	}

	// A world.json that names a path outside the folder shape, or a file that is not a .png, admits nothing.
	writeArtFile(t, dir, "world.json", `{"atlas":"../secret.png","continents":[{"map":0,"terrain":"world_crop_0.jpg"}]}`)
	writeArtFile(t, dir, "secret.png", "\x89PNG secret")
	for _, path := range []string{"/mapart/0/secret.png", "/mapart/0/world_crop_0.jpg"} {
		if code, _, _, body := artGet(t, srv, path); code == 200 {
			t.Errorf("%s was served through a refused world.json name: %s", path, body)
		}
	}
}

// Every image URL the page builds is served: each layer tile under its map, and the world frame's pictures in BOTH styles
// (each continent's terrain crop under its map id, the atlas under the first one). This is the fixture the exporter
// produces, so a manifest the verifier accepts cannot name a picture the route refuses.
func TestMapArtPageImageURLs(t *testing.T) {
	dir := t.TempDir()
	const man0 = `{"map":0,"name":"Eastern Kingdoms","layers":[
		{"id":"terrain","style":"terrain","max_ypp":0,"tiles":[{"file":"terrain_0.png","x":-16000,"y":-7466.6,"w":35199.9,"h":26399.9}]},
		{"id":"atlas","style":"atlas","max_ypp":12,"tiles":[{"file":"atlas/0_0.png","x":-16000,"y":-7466.6,"w":1427.5,"h":1427.5}]},
		{"id":"city","style":"atlas","max_ypp":5,"tiles":[{"file":"city/1.png","x":-9000,"y":-1000,"w":800,"h":600}]}]}`
	const man1 = `{"map":1,"name":"Kalimdor","layers":[
		{"id":"terrain","style":"terrain","max_ypp":0,"tiles":[{"file":"terrain_1.png","x":-12800,"y":-9600,"w":12266.7,"h":6933.3}]},
		{"id":"atlas","style":"atlas","max_ypp":12,"tiles":[{"file":"atlas/1_0.png","x":-12800,"y":-9600,"w":1427.5,"h":1427.5}]}]}`
	writeArtManifest(t, dir, "0.json", man0, "terrain_0.png", "atlas/0_0.png", "city/1.png")
	writeArtManifest(t, dir, "1.json", man1, "terrain_1.png", "atlas/1_0.png")
	const world = `{"w":1002,"h":668,"atlas":"world_atlas.png","continents":[
		{"map":0,"name":"Eastern Kingdoms","terrain":"world_crop_0.png"},
		{"map":1,"name":"Kalimdor","terrain":"world_crop_1.png"}]}`
	writeArtFile(t, dir, "world.json", world)
	for _, name := range []string{"world_atlas.png", "world_crop_0.png", "world_crop_1.png"} {
		writeArtFile(t, dir, name, "\x89PNG world")
	}

	p := NewPoller(Options{MapArtDir: dir, ConfigDir: t.TempDir(), Agents: "auto"})
	srv := httptest.NewServer(Handler(p, "", nil))
	defer srv.Close()

	// The tile URLs come from the route the page reads, exactly as it reads them.
	var urls []string
	for _, id := range []string{"0", "1"} {
		code, _, _, body := artGet(t, srv, "/api/mapart/"+id)
		if code != 200 {
			t.Fatalf("/api/mapart/%s = %d %s", id, code, body)
		}
		var art struct {
			Layers []struct {
				Tiles []struct {
					URL string `json:"url"`
				} `json:"tiles"`
			} `json:"layers"`
		}
		if err := json.Unmarshal([]byte(body), &art); err != nil {
			t.Fatalf("art %s = %s: %v", id, body, err)
		}
		for _, l := range art.Layers {
			for _, tl := range l.Tiles {
				urls = append(urls, tl.URL)
			}
		}
	}

	// The world frame's URLs, as app.js builds them: the crop under each continent's map, the atlas under the first one.
	var w struct {
		Atlas      string `json:"atlas"`
		Continents []struct {
			Map     uint32 `json:"map"`
			Terrain string `json:"terrain"`
		} `json:"continents"`
	}
	code, _, _, body := artGet(t, srv, "/api/mapdata/world")
	if code != 200 {
		t.Fatalf("/api/mapdata/world = %d %s", code, body)
	}
	if err := json.Unmarshal([]byte(body), &w); err != nil {
		t.Fatalf("world = %s: %v", body, err)
	}
	for _, c := range w.Continents {
		urls = append(urls, fmt.Sprintf("/mapart/%d/%s", c.Map, c.Terrain))
	}
	if len(w.Continents) > 0 {
		urls = append(urls, fmt.Sprintf("/mapart/%d/%s", w.Continents[0].Map, w.Atlas))
	}
	if len(urls) < 4 {
		t.Fatalf("only %d image URLs built: %v", len(urls), urls)
	}
	for _, path := range urls {
		if code, ct, _, body := artGet(t, srv, path); code != 200 || ct != "image/png" {
			t.Errorf("the page asks %s = %d %s %q, want 200 image/png", path, code, ct, body)
		}
	}
}

// A broken low-id manifest does not consume an index slot: the scan validates as it reads, so the answer is the lowest VALID
// ids, not the lowest ids whatever they hold.
func TestMapArtIndexSkipsBroken(t *testing.T) {
	dir := t.TempDir()
	writeArtFile(t, dir, "0.json", "{broken")
	writeArtFile(t, dir, "1.json", `{"map":2,"name":"names another map"}`)
	writeArtFile(t, dir, "2.json", strings.Repeat(" ", maxMapArtManifest+1)+oneTile("a.png", 0, 0, 1, 1))
	writeArtManifest(t, dir, "3.json", strings.Replace(oneTile("c.png", 0, 0, 1, 1), `"map":0`, `"map":3`, 1), "c.png")
	writeArtManifest(t, dir, "4.json", strings.Replace(oneTile("d.png", 0, 0, 1, 1), `"map":0`, `"map":4`, 1), "d.png")

	maps, err := MapArtIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(maps) != 2 || maps[0].Map != 3 || maps[1].Map != 4 {
		t.Fatalf("index = %+v, want maps 3 and 4", maps)
	}
}

// A manifest that is a symbolic link out of the folder is refused like a tile: every read goes through the folder's root,
// so the name and the file cannot disagree.
func TestMapArtSymlinkedManifest(t *testing.T) {
	outside := t.TempDir()
	writeArtManifest(t, outside, "0.json", oneTile("a.png", 0, 0, 1, 1), "a.png")
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "0.json"), filepath.Join(dir, "0.json")); err != nil {
		t.Skip("no symbolic links here: the symlinked manifest is not checked")
	}
	if _, err := LoadMapArt(dir, 0); err == nil {
		t.Fatal("a manifest symlinked out of the folder was loaded")
	}
}
