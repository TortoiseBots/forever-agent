package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Map art is the optional folder of pre-baked pictures (--map-art): one <map id>.json manifest per map and the PNG tiles it names,
// all inside the folder. The page draws a layer's tiles under the plan in the file's order, so a view zoomed in past a layer's
// max_ypp gets the detailed art (a city floor plan) and a zoomed-out one keeps the coarse atlas or the drawn map.
const maxMapArtManifest = 1 << 20 // a manifest is a few KB; a continent's whole atlas of tiles still fits well under this

// mapArtPath is the shape of a tile file and of what /mapart/ hands out: folders of letters, digits, dots, dashes and underscores,
// ending in a .png, each segment starting with a letter or a digit. An absolute path, a backslash, a dot-dot and a dot file are
// refused before SafeJoin ever sees them.
var mapArtPath = regexp.MustCompile(`^(?:[A-Za-z0-9][A-Za-z0-9._-]*/)*[A-Za-z0-9][A-Za-z0-9._-]*\.png$`)

// mapArtNoFolder is the one line the page gets when the dashboard runs without the folder.
const mapArtNoFolder = "No map art: the dashboard has no --map-art folder"

// MapArtTile is one pre-baked picture of a layer, ready for the page: the rectangle it covers in the drawing's plane (the plane
// Project makes, the same one OverlayRect fills for a minimap picture: x,y is its top-left corner and w,h its size in yards) and
// the URL it is served at.
type MapArtTile struct {
	URL string  `json:"url"`
	X   float64 `json:"x"`
	Y   float64 `json:"y"`
	W   float64 `json:"w"`
	H   float64 `json:"h"`
}

// MapArtLayer is one layer of a map's art: its pictures in draw order, first furthest back. MaxYPP is the coarsest view the layer
// is drawn at (the view's yards per pixel), so a lower number means the layer shows only when zoomed in; 0 draws it at every zoom.
// Style names what the layer is made of ("terrain" or "atlas") when the extractor says so, and is empty for a layer that does not.
type MapArtLayer struct {
	ID     string       `json:"id"`
	Label  string       `json:"label"`
	Style  string       `json:"style,omitempty"`
	MaxYPP float64      `json:"max_ypp"`
	Tiles  []MapArtTile `json:"tiles"`
}

// MapArt is a map's pre-baked art: the map id, its name for the page, and its layers back to front.
type MapArt struct {
	Map    uint32        `json:"map"`
	Name   string        `json:"name"`
	Layers []MapArtLayer `json:"layers"`
}

// mapArtManifest is <dir>/<map id>.json as the extractor writes it. Map is a pointer so that a manifest without one is refused
// rather than read as map 0.
type mapArtManifest struct {
	Map    *uint32               `json:"map"`
	Name   string                `json:"name"`
	Layers []mapArtManifestLayer `json:"layers"`
}

type mapArtManifestLayer struct {
	ID     string               `json:"id"`
	Label  string               `json:"label"`
	Style  string               `json:"style"`
	MaxYPP float64              `json:"max_ypp"`
	Tiles  []mapArtManifestTile `json:"tiles"`
}

type mapArtManifestTile struct {
	File string  `json:"file"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	W    float64 `json:"w"`
	H    float64 `json:"h"`
}

// LoadMapArt reads <dir>/<id>.json and checks every tile it names: the manifest must be this map's, hold at least one layer and
// every layer at least one picture, the rectangles finite and positive, and every file a relative .png inside the folder (and
// there, so a manifest that lost its pictures is no art). The error is the one line the page gets instead of the art.
func LoadMapArt(dir string, id uint32) (MapArt, error) {
	if dir == "" {
		return MapArt{}, errors.New(mapArtNoFolder)
	}
	base := strconv.FormatUint(uint64(id), 10)
	full, err := SafeJoin(dir, base+".json")
	if err != nil {
		return MapArt{}, fmt.Errorf("No map art for map %d: the folder has no %s.json", id, base)
	}
	st, err := os.Stat(full)
	if err != nil || st.Size() > maxMapArtManifest {
		return MapArt{}, fmt.Errorf("Map art for map %d is unusable: %s.json is not a manifest", id, base)
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return MapArt{}, fmt.Errorf("Map art for map %d is unreadable: %v", id, err)
	}
	var man mapArtManifest
	if err := json.Unmarshal(b, &man); err != nil {
		return MapArt{}, fmt.Errorf("Map art for map %d is not JSON: %v", id, err)
	}
	if man.Map == nil {
		return MapArt{}, fmt.Errorf("Map art for map %d has no map id: %s.json must say which map it is", id, base)
	}
	if *man.Map != id {
		return MapArt{}, fmt.Errorf("Map art for map %d is %s.json of map %d: the file's name and its map must agree", id, base, *man.Map)
	}
	if len(man.Layers) == 0 {
		return MapArt{}, fmt.Errorf("Map art for map %d has no layers", id)
	}
	art := MapArt{Map: id, Name: man.Name, Layers: make([]MapArtLayer, 0, len(man.Layers))}
	for _, in := range man.Layers {
		if strings.TrimSpace(in.ID) == "" {
			return MapArt{}, fmt.Errorf("Map art for map %d has a layer without an id", id)
		}
		if in.Style != "" && in.Style != "terrain" && in.Style != "atlas" {
			return MapArt{}, fmt.Errorf("Map art for map %d: layer %q has style %q, want \"terrain\", \"atlas\" or nothing", id, in.ID, in.Style)
		}
		if math.IsNaN(in.MaxYPP) || math.IsInf(in.MaxYPP, 0) || in.MaxYPP < 0 {
			return MapArt{}, fmt.Errorf("Map art for map %d: layer %q has max_ypp %v, want a zoom in yards per pixel or 0 for every zoom", id, in.ID, in.MaxYPP)
		}
		if len(in.Tiles) == 0 {
			return MapArt{}, fmt.Errorf("Map art for map %d: layer %q has no tiles", id, in.ID)
		}
		l := MapArtLayer{ID: in.ID, Label: in.Label, Style: in.Style, MaxYPP: in.MaxYPP, Tiles: make([]MapArtTile, 0, len(in.Tiles))}
		for _, t := range in.Tiles {
			if !mapArtPath.MatchString(t.File) {
				return MapArt{}, fmt.Errorf("Map art for map %d: layer %q names %q, want a relative .png inside the folder", id, in.ID, t.File)
			}
			if !finiteRect(t.X, t.Y, t.W, t.H) || t.W <= 0 || t.H <= 0 {
				return MapArt{}, fmt.Errorf("Map art for map %d: tile %q has rectangle %v,%v %vx%v, want finite numbers and a size above zero", id, t.File, t.X, t.Y, t.W, t.H)
			}
			if _, err := SafeJoin(dir, t.File); err != nil {
				return MapArt{}, fmt.Errorf("Map art for map %d: tile %q is not in the folder", id, t.File)
			}
			l.Tiles = append(l.Tiles, MapArtTile{URL: "/mapart/" + base + "/" + t.File, X: t.X, Y: t.Y, W: t.W, H: t.H})
		}
		art.Layers = append(art.Layers, l)
	}
	return art, nil
}

// finiteRect reports whether all four numbers of a rectangle are finite: a NaN or an infinity would put a picture nowhere.
func finiteRect(x, y, w, h float64) bool {
	for _, f := range []float64{x, y, w, h} {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
	}
	return true
}

// serveMapArt answers /api/mapart/<map id> with the map's layers, or 404 with one line of reason when there is no art.
func serveMapArt(w http.ResponseWriter, r *http.Request, dir string) {
	id, err := strconv.ParseUint(strings.TrimPrefix(r.URL.Path, "/api/mapart/"), 10, 32)
	if err != nil {
		mapArtMissing(w, "No map art for this id: the route takes /api/mapart/<map id>")
		return
	}
	art, err := LoadMapArt(dir, uint32(id))
	if err != nil {
		mapArtMissing(w, err.Error())
		return
	}
	b, _ := json.Marshal(art)
	writeJSON(w, b)
}

// serveMapArtImage serves <map id>/<file> from the map art folder and nothing else: a .png under the folder, in the sub-folders
// the manifest names, and only for a map the folder has a manifest of. The path's shape keeps it a picture and SafeJoin keeps a
// symbolic link from pointing out of the folder.
func serveMapArtImage(w http.ResponseWriter, r *http.Request, dir string) {
	if dir == "" {
		mapArtMissing(w, mapArtNoFolder)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/mapart/")
	idText, file, ok := strings.Cut(name, "/")
	id, err := strconv.ParseUint(idText, 10, 32)
	if !ok || err != nil || !mapArtPath.MatchString(file) {
		mapArtMissing(w, "No such map art picture: the route takes /mapart/<map id>/<file>.png")
		return
	}
	base := strconv.FormatUint(id, 10)
	if _, err := SafeJoin(dir, base+".json"); err != nil {
		mapArtMissing(w, "No map art for map "+base+": the folder has no "+base+".json")
		return
	}
	full, err := SafeJoin(dir, file)
	if err != nil {
		mapArtMissing(w, "No such map art picture: the folder does not hold it")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, filepath.Clean(full))
}

// mapArtMissing answers 404 with one line of reason, the shape a minimap slot without a picture carries: {"reason":"..."}. The
// reason is held to one line like every other hand-written text the page shows.
func mapArtMissing(w http.ResponseWriter, reason string) {
	b, _ := json.Marshal(struct {
		Reason string `json:"reason"`
	}{shortReason(reason)})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write(b)
}

// maxMapArtIndex bounds the art index: a folder of a few continents holds a handful of manifests, and the page only needs the ids
// and names to offer them.
const maxMapArtIndex = 64

// MapArtIndexEntry is one map of the art index: the id the page asks /api/mapart/<id> with, and the name it shows for it.
type MapArtIndexEntry struct {
	Map  uint32 `json:"map"`
	Name string `json:"name"`
}

// MapArtIndex lists the maps the folder has art for, sorted by map id: <id>.json files only, each read for its map id and name.
// This is an index, not a validation: a manifest that is not JSON, names another map, or is too big to be one is skipped, so one
// broken file does not hide the rest. A file whose name is not a plain decimal id (01.json, notes.json, 3.json.bak) is not a
// manifest. An empty folder answers an empty list; no folder at all is the --map-art reason.
func MapArtIndex(dir string) ([]MapArtIndexEntry, error) {
	if dir == "" {
		return nil, errors.New(mapArtNoFolder)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("No map art: the --map-art folder cannot be read: %v", err)
	}
	out := make([]MapArtIndexEntry, 0, len(ents))
	for _, e := range ents {
		stem, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		id, err := strconv.ParseUint(stem, 10, 32)
		if err != nil || strconv.FormatUint(id, 10) != stem {
			continue
		}
		full, err := SafeJoin(dir, e.Name())
		if err != nil {
			continue
		}
		st, err := os.Stat(full)
		if err != nil || st.Size() > maxMapArtManifest {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		var man mapArtManifest
		if json.Unmarshal(b, &man) != nil || man.Map == nil || *man.Map != uint32(id) {
			continue
		}
		out = append(out, MapArtIndexEntry{Map: uint32(id), Name: man.Name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Map < out[j].Map })
	if len(out) > maxMapArtIndex {
		out = out[:maxMapArtIndex]
	}
	return out, nil
}

// serveMapArtIndex answers /api/mapart with every map the folder has art for, or 404 with one line of reason when it has none.
func serveMapArtIndex(w http.ResponseWriter, r *http.Request, dir string) {
	maps, err := MapArtIndex(dir)
	if err != nil {
		mapArtMissing(w, err.Error())
		return
	}
	if len(maps) == 0 {
		mapArtMissing(w, "No map art: the --map-art folder has no <map id>.json manifest")
		return
	}
	b, _ := json.Marshal(struct {
		Maps []MapArtIndexEntry `json:"maps"`
	}{maps})
	writeJSON(w, b)
}

// maxMapData bounds a map data file: the extractor's zone list is about 13 KB and its zone shapes about 216 KB, so anything past
// this is not one of them.
const maxMapData = 8 << 20

// mapDataFits reports whether a map data file of size bytes is small enough to serve. It is the handler's guard, kept separate so
// a test can check the bound without writing the file.
func mapDataFits(size int64) bool { return size <= maxMapData }

// mapDataFiles is the whitelist of the map data routes: the exact path, and the one file of the map art folder it serves. The page's
// zone layer asks for these; the world frame (world.json) is the same shape as the two zone files.
var mapDataFiles = map[string]string{
	"/api/mapdata/zones":       "zones.json",
	"/api/mapdata/zone-shapes": "zone_shapes.json",
	"/api/mapdata/world":       "world.json",
}

// serveMapData answers the map data routes with the exact bytes of their file: application/json, never cached, and only the three
// whitelisted names. A path outside the whitelist, a missing file or folder, and a file over the cap are 404 with one line of
// reason; the JSON is passed through as the extractor wrote it, never parsed or rewritten here.
func serveMapData(w http.ResponseWriter, r *http.Request, dir string) {
	file, ok := mapDataFiles[r.URL.Path]
	if !ok {
		mapArtMissing(w, "No such map data: the route takes /api/mapdata/zones, /api/mapdata/zone-shapes or /api/mapdata/world")
		return
	}
	if dir == "" {
		mapArtMissing(w, mapArtNoFolder)
		return
	}
	full, err := SafeJoin(dir, file)
	if err != nil {
		mapArtMissing(w, "No map data: the --map-art folder has no "+file)
		return
	}
	st, err := os.Stat(full)
	if err != nil {
		mapArtMissing(w, "No map data: the --map-art folder has no "+file)
		return
	}
	if !mapDataFits(st.Size()) {
		mapArtMissing(w, fmt.Sprintf("Map data %s is unusable: %s is %d bytes, over the %d byte cap", r.URL.Path, file, st.Size(), maxMapData))
		return
	}
	b, err := os.ReadFile(full)
	if err != nil {
		mapArtMissing(w, "Map data "+file+" is unreadable: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}
