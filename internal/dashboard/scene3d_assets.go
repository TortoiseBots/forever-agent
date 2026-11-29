package dashboard

// The generated scene's files (issue #250, stage 2): `forever-agent scene3d-export` writes one folder per map
// (terrain GLBs, placements JSON and the WMO/M2 GLBs they name) under --scene3d-dir, and the 3D view loads them
// through one read-only route:
//
//	GET /api/view3d/assets/<map>/<index.json|terrain/r_c.glb|placements/r_c.json|placements/global.json|wmo/<fdid>.glb|m2/<fdid>.glb>
//
// Nothing here reads the game client: the folder holds the art the exporter generated from it locally. The path
// is matched against the fixed shape of that folder before anything is opened, so the route can only ever serve
// those files: no other subfolder, no name that is not a number, and every open goes through an os.Root on the
// map folder (a symlink that leaves it is refused).

import (
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// scene3DAssetMax is the largest file the route serves: a terrain tile with a 512 px texture is a few MB, and a
	// dungeon WMO with all groups merged can be tens of MB. Anything larger is a broken export, not a scene.
	scene3DAssetMax = 64 << 20
	// scene3DGridMax is the last valid row and column of the ADT grid (a map is 64 x 64 tiles).
	scene3DGridMax = 63
)

// serveScene3DAsset answers GET /api/view3d/assets/<map>/<file>. The viewer probes index.json first: a map with no
// export answers 404, and the page keeps the walkable mesh.
func serveScene3DAsset(w http.ResponseWriter, r *http.Request, p *Poller) {
	base := p.opt.Scene3DDir
	if base == "" {
		jsonError(w, http.StatusServiceUnavailable,
			"no scene3d folder: start the dashboard with --scene3d-dir (or run `forever-agent scene3d-export`)")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/view3d/assets/")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		jsonError(w, http.StatusNotFound, "no such scene3d file")
		return
	}
	first, rel := rest[:slash], rest[slash+1:]
	// wmo/, m2/ and minis/ are shared by every map at the export root (a model is stored once); every other first
	// segment is a map id. A per-map copy of a shared folder is accepted too, for an export that writes one.
	shared := first == "wmo" || first == "m2" || first == "minis" || first == "icons"
	dir, name := base, rest
	mapID := uint64(0)
	if !shared {
		var err error
		mapID, err = strconv.ParseUint(first, 10, 32)
		if err != nil || mapID > view3DMapMax || !scene3Digits(first) {
			jsonError(w, http.StatusNotFound, "no such scene3d file")
			return
		}
		dir, name = filepath.Join(base, first), rel
	}
	if !validScene3DAsset(name) {
		jsonError(w, http.StatusNotFound, "no such scene3d file")
		return
	}
	if st, err := os.Stat(base); err != nil || !st.IsDir() {
		jsonError(w, http.StatusServiceUnavailable,
			"scene3d: %s is not a folder: run `forever-agent scene3d-export --out %s`", base, base)
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		if shared {
			jsonError(w, http.StatusNotFound, "the scene3d folder has no %s/", first)
		} else {
			jsonError(w, http.StatusNotFound, "map %d has no scene3d export", mapID)
		}
		return
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		jsonError(w, http.StatusNotFound, "no such scene3d file")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		jsonError(w, http.StatusNotFound, "no such scene3d file")
		return
	}
	if st.Size() > scene3DAssetMax {
		jsonError(w, http.StatusRequestEntityTooLarge, "%s is larger than %d MiB", rel, scene3DAssetMax>>20)
		return
	}
	ctype := "application/octet-stream"
	cache := "public, max-age=3600"
	switch strings.ToLower(path.Ext(rel)) {
	case ".glb":
		ctype = "model/gltf-binary"
	case ".png":
		ctype = "image/png"
	case ".json":
		// index.json is appended to as the WMO/M2 parts finish, and placements appear with them: a browser must
		// revalidate, and the ETag below makes that one cheap 304.
		ctype, cache = "application/json; charset=utf-8", "public, max-age=0, must-revalidate"
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", cache)
	h.Set("ETag", fmt.Sprintf(`"%x-%x"`, st.Size(), st.ModTime().UnixNano()))
	// ServeContent answers HEAD, Range and If-None-Match through the open descriptor; the file was already
	// checked to be a regular file inside the map folder.
	http.ServeContent(w, r, path.Base(rel), st.ModTime(), f)
}

// validScene3DAsset says whether rel is one of the folder's fixed names: index.json, terrain/<r>_<c>.glb,
// placements/<r>_<c>.json, placements/global.json, wmo/<fdid>.glb or m2/<fdid>.glb. Rows, columns and file data
// ids are digits only and inside their bounds.
func validScene3DAsset(rel string) bool {
	switch {
	case rel == "index.json":
		return true
	case strings.HasPrefix(rel, "terrain/"):
		return scene3DGridFile(rel[len("terrain/"):], ".glb")
	case strings.HasPrefix(rel, "placements/"):
		name := rel[len("placements/"):]
		return name == "global.json" || scene3DGridFile(name, ".json")
	case strings.HasPrefix(rel, "wmo/"):
		return scene3DFileID(rel[len("wmo/"):])
	case strings.HasPrefix(rel, "m2/"):
		return scene3DFileID(rel[len("m2/"):])
	case strings.HasPrefix(rel, "minis/"):
		return scene3DMiniFile(rel[len("minis/"):])
	case strings.HasPrefix(rel, "icons/"):
		return scene3DIconFile(rel[len("icons/"):])
	}
	return false
}

// scene3DIconFile checks `<spellId>.png`, the small spell icon the export writes.
func scene3DIconFile(name string) bool {
	if !strings.HasSuffix(name, ".png") {
		return false
	}
	return scene3DFileNameID(strings.TrimSuffix(name, ".png"))
}

// scene3DMiniFile checks a unit model name: `<displayId>.glb` or `race-<race>-<gender>.glb`.
func scene3DMiniFile(name string) bool {
	if !strings.HasSuffix(name, ".glb") {
		return false
	}
	base := strings.TrimSuffix(name, ".glb")
	if !strings.HasPrefix(base, "race-") {
		return scene3DFileNameID(base)
	}
	parts := strings.Split(strings.TrimPrefix(base, "race-"), "-")
	if len(parts) != 2 {
		return false
	}
	for _, p := range parts {
		if !scene3Digits(p) || len(p) > 3 {
			return false
		}
	}
	return true
}

// scene3DFileNameID checks a bare decimal file data id.
func scene3DFileNameID(id string) bool {
	if !scene3Digits(id) || len(id) > 10 {
		return false
	}
	n, err := strconv.ParseUint(id, 10, 32)
	return err == nil && n > 0
}

// scene3DGridFile checks a `<row>_<col><suffix>` name: both numbers digits only, inside the 64 x 64 grid.
func scene3DGridFile(name, suffix string) bool {
	if !strings.HasSuffix(name, suffix) {
		return false
	}
	parts := strings.Split(strings.TrimSuffix(name, suffix), "_")
	if len(parts) != 2 {
		return false
	}
	for _, p := range parts {
		if !scene3Digits(p) || len(p) > 2 {
			return false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n > scene3DGridMax {
			return false
		}
	}
	return true
}

// scene3DFileID checks a `<fdid>.glb` name: a decimal file data id that fits the client's uint32.
func scene3DFileID(name string) bool {
	if !strings.HasSuffix(name, ".glb") {
		return false
	}
	return scene3DFileNameID(strings.TrimSuffix(name, ".glb"))
}

// scene3Digits says whether s is a non-empty run of ASCII digits. strconv would also take a leading sign, which
// the folder names never carry.
func scene3Digits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
