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
type MapArtLayer struct {
	ID     string       `json:"id"`
	Label  string       `json:"label"`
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
		if math.IsNaN(in.MaxYPP) || math.IsInf(in.MaxYPP, 0) || in.MaxYPP < 0 {
			return MapArt{}, fmt.Errorf("Map art for map %d: layer %q has max_ypp %v, want a zoom in yards per pixel or 0 for every zoom", id, in.ID, in.MaxYPP)
		}
		if len(in.Tiles) == 0 {
			return MapArt{}, fmt.Errorf("Map art for map %d: layer %q has no tiles", id, in.ID)
		}
		l := MapArtLayer{ID: in.ID, Label: in.Label, MaxYPP: in.MaxYPP, Tiles: make([]MapArtTile, 0, len(in.Tiles))}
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
