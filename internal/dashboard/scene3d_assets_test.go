package dashboard

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tinyGLB is one valid GLB (a single untransformed triangle): the route's test needs bytes that start like the
// exporter's files, never a real model from a game client.
func tinyGLB(t *testing.T) []byte {
	t.Helper()
	jsonText := []byte(`{"asset":{"version":"2.0"},"scene":0,"scenes":[{"nodes":[0]}],"nodes":[{"mesh":0}],` +
		`"meshes":[{"primitives":[{"attributes":{"POSITION":0}}]}],` +
		`"accessors":[{"bufferView":0,"componentType":5126,"count":3,"type":"VEC3","max":[1,1,0],"min":[0,0,0]}],` +
		`"bufferViews":[{"buffer":0,"byteOffset":0,"byteLength":36}],"buffers":[{"byteLength":36}]}`)
	bin := make([]byte, 36)
	pad := func(b []byte, fill byte) []byte {
		for len(b)%4 != 0 {
			b = append(b, fill)
		}
		return b
	}
	jsonText = pad(jsonText, ' ')
	bin = pad(bin, 0)
	var body bytes.Buffer
	write := func(v any) { _ = binary.Write(&body, binary.LittleEndian, v) }
	write(uint32(0x4e4f534a)) // "JSON"
	write(uint32(len(jsonText)))
	body.Write(jsonText)
	write(uint32(0x004e4942)) // "BIN\0"
	write(uint32(len(bin)))
	body.Write(bin)
	var out bytes.Buffer
	writeOut := func(v any) { _ = binary.Write(&out, binary.LittleEndian, v) }
	writeOut(uint32(0x46546c67)) // "glTF"
	writeOut(uint32(2))
	writeOut(uint32(12 + body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

// scene3DFixture writes a small exported map folder the way scene3d-export lays it out.
func scene3DFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "389")
	files := map[string][]byte{
		"index.json":             []byte(`{"version":1,"map":389,"build":"1.60.1.71139","tiles":[[30,30]],"global":true,"wmo":[123],"m2":[456]}`),
		"terrain/30_30.glb":      tinyGLB(t),
		"placements/30_30.json":  []byte(`[{"kind":"m2","fdid":456,"pos":[1,2,3],"rot":[0,0,0,1],"scale":1}]`),
		"placements/global.json": []byte(`[{"kind":"wmo","fdid":123,"pos":[0,0,0],"rot":[0,0,0,1],"scale":1}]`),
		"wmo/123.glb":            tinyGLB(t),
		"m2/456.glb":             tinyGLB(t),
		"minis/777.glb":          tinyGLB(t),
		"minis/race-2-1.glb":     tinyGLB(t),
	}
	// The export also keeps models once at its root, shared by every map.
	shared := map[string][]byte{
		"wmo/123.glb":      tinyGLB(t),
		"m2/456.glb":       tinyGLB(t),
		"minis/777.glb":    tinyGLB(t),
		"icons/324449.png": []byte("\x89PNG\r\n\x1a\n"),
	}
	for name, b := range shared {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, b := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func scene3DPollerAt(dir string) *Poller {
	return NewPoller(Options{TestsDir: dir, ConfigDir: dir, Scene3DDir: dir})
}

func TestScene3DAssets(t *testing.T) {
	root := scene3DFixture(t)
	h := Handler(scene3DPollerAt(root), "", nil)

	code, body := getJSON(t, h, "/api/view3d/assets/389/index.json")
	if code != http.StatusOK || !strings.Contains(string(body), `"tiles":[[30,30]]`) {
		t.Fatalf("%d: %s", code, body)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/view3d/assets/389/terrain/30_30.glb", nil)
	req.Host = "127.0.0.1:8790"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d: %s", rec.Code, rec.Body.Bytes())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "model/gltf-binary" {
		t.Errorf("Content-Type %q, want model/gltf-binary", ct)
	}
	if !strings.HasPrefix(rec.Header().Get("Cache-Control"), "public") {
		t.Errorf("Cache-Control %q", rec.Header().Get("Cache-Control"))
	}
	if got := rec.Body.Bytes(); !bytes.HasPrefix(got, []byte("glTF")) || !bytes.Equal(got, tinyGLB(t)) {
		t.Errorf("the served GLB is not the fixture")
	}
	for _, name := range []string{"placements/30_30.json", "placements/global.json", "wmo/123.glb", "m2/456.glb", "minis/777.glb", "minis/race-2-1.glb"} {
		if code, body := getJSON(t, h, "/api/view3d/assets/389/"+name); code != http.StatusOK || len(body) == 0 {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	// The shared root folders hold one copy of each model for every map.
	for _, name := range []string{"wmo/123.glb", "m2/456.glb", "minis/777.glb", "icons/324449.png"} {
		if code, body := getJSON(t, h, "/api/view3d/assets/"+name); code != http.StatusOK || len(body) == 0 {
			t.Errorf("shared %s: %d %s", name, code, body)
		}
	}
}

func TestScene3DAssetCacheHeaders(t *testing.T) {
	root := scene3DFixture(t)
	h := Handler(scene3DPollerAt(root), "", nil)
	req := httptest.NewRequest(http.MethodGet, "/api/view3d/assets/389/index.json", nil)
	req.Host = "127.0.0.1:8790"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	etag := rec.Header().Get("ETag")
	if rec.Code != http.StatusOK || etag == "" {
		t.Fatalf("%d etag %q", rec.Code, etag)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/view3d/assets/389/index.json", nil)
	req.Host = "127.0.0.1:8790"
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("revalidation: %d, %d bytes", rec.Code, rec.Body.Len())
	}
	head := httptest.NewRequest(http.MethodHead, "/api/view3d/assets/389/m2/456.glb", nil)
	head.Host = "127.0.0.1:8790"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, head)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") == "" {
		t.Fatalf("HEAD: %d, %d bytes, length %q", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Length"))
	}
}

func TestScene3DAssetRefusals(t *testing.T) {
	root := scene3DFixture(t)
	p := scene3DPollerAt(root)
	cases := []struct {
		path string
		want int
	}{
		{"/api/view3d/assets/389/missing.json", http.StatusNotFound},
		{"/api/view3d/assets/390/index.json", http.StatusNotFound},
		{"/api/view3d/assets/389/terrain/64_0.glb", http.StatusNotFound},
		{"/api/view3d/assets/389/terrain/30_30.GLB", http.StatusNotFound},
		{"/api/view3d/assets/389/terrain/30_30.glb/", http.StatusNotFound},
		{"/api/view3d/assets/389/../index.json", http.StatusNotFound},
		{"/api/view3d/assets/389/wmo/abc.glb", http.StatusNotFound},
		{"/api/view3d/assets/389/wmo/0.glb", http.StatusNotFound},
		{"/api/view3d/assets/389/wmo/4294967296.glb", http.StatusNotFound},
		{"/api/view3d/assets/389/m2/456.json", http.StatusNotFound},
		{"/api/view3d/assets/389/minis/0.glb", http.StatusNotFound},
		{"/api/view3d/assets/389/minis/race-2.glb", http.StatusNotFound},
		{"/api/view3d/assets/389/minis/race-2-1-3.glb", http.StatusNotFound},
		{"/api/view3d/assets/389/minis/race-x-1.glb", http.StatusNotFound},
		{"/api/view3d/assets/389/minis/../index.json", http.StatusNotFound},
		{"/api/view3d/assets/icons/0.png", http.StatusNotFound},
		{"/api/view3d/assets/icons/x.png", http.StatusNotFound},
		{"/api/view3d/assets/icons/324449.glb", http.StatusNotFound},
		{"/api/view3d/assets/389/other/456.glb", http.StatusNotFound},
		{"/api/view3d/assets/389x/index.json", http.StatusNotFound},
		{"/api/view3d/assets/389", http.StatusNotFound},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		rec := httptest.NewRecorder()
		serveScene3DAsset(rec, req, p)
		if rec.Code != c.want {
			t.Errorf("%s: %d, want %d", c.path, rec.Code, c.want)
		}
	}

	// Without the flag, and with a folder that does not exist, the page is told why; the viewer keeps the navmesh.
	noDir := &Poller{}
	req := httptest.NewRequest(http.MethodGet, "/api/view3d/assets/389/index.json", nil)
	rec := httptest.NewRecorder()
	serveScene3DAsset(rec, req, noDir)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "--scene3d-dir") {
		t.Fatalf("no flag: %d %s", rec.Code, rec.Body.Bytes())
	}
	missing := NewPoller(Options{Scene3DDir: filepath.Join(root, "nope")})
	rec = httptest.NewRecorder()
	serveScene3DAsset(rec, req, missing)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "not a folder") {
		t.Fatalf("missing folder: %d %s", rec.Code, rec.Body.Bytes())
	}
}

func TestScene3DAssetNotAFile(t *testing.T) {
	root := scene3DFixture(t)
	if err := os.MkdirAll(filepath.Join(root, "389", "terrain", "31_31.glb"), 0o755); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(root, "389", "m2", "999.glb")
	if err := os.WriteFile(big, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, scene3DAssetMax+1); err != nil {
		t.Fatal(err)
	}
	p := scene3DPollerAt(root)
	for _, c := range []struct {
		path string
		want int
	}{
		{"/api/view3d/assets/389/terrain/31_31.glb", http.StatusNotFound},
		{"/api/view3d/assets/389/m2/999.glb", http.StatusRequestEntityTooLarge},
	} {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		rec := httptest.NewRecorder()
		serveScene3DAsset(rec, req, p)
		if rec.Code != c.want {
			t.Errorf("%s: %d, want %d", c.path, rec.Code, c.want)
		}
	}
}

func TestScene3DAssetSymlinkEscape(t *testing.T) {
	root := scene3DFixture(t)
	outside := filepath.Join(t.TempDir(), "secret.glb")
	if err := os.WriteFile(outside, []byte("not a scene"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "389", "m2", "777.glb")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/view3d/assets/389/m2/777.glb", nil)
	rec := httptest.NewRecorder()
	serveScene3DAsset(rec, req, scene3DPollerAt(root))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("a symlink out of the map folder: %d %s", rec.Code, rec.Body.Bytes())
	}
}
