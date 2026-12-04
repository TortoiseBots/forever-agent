package mapart

import (
	"errors"
	"fmt"
	"image"
	"image/draw"
	"math"
	"path/filepath"
	"slices"

	"github.com/pjerra/forever-agent/internal/blp"
	"github.com/pjerra/forever-agent/internal/db2"
)

// ArtTables are the client tables a map-art bake reads: the UiMapAssignment, UiMapXMapArt, UiMapArtTile and
// WorldMapOverlay rows, plus the optional UiMap names city.json carries. The caller opens each file once and
// shares the set between the atlas, the city maps and the parchment.
type ArtTables struct {
	Assignments []db2.UiMapAssignment
	Arts        []db2.UiMapXMapArt
	Tiles       []db2.UiMapArtTile
	Overlays    []db2.WorldMapOverlay
	// Names is UiMap id -> enUS name, for city.json's optional name. nil is fine.
	Names map[uint32]string
}

// errArtTileSize marks a layer-0 tile that is not the 256 px the canvas grid is built on. The atlas and the city
// set skip such a UiMap with a note, because two UiMaps of the 1.60 build (1463 and 1464) carry one 512 px tile
// where the rest of the client has 4x3 grids of 256 px tiles; the parchment, which may not be skipped, fails on
// it like bake_zone.py does.
var errArtTileSize = errors.New("not a 256 px map-art tile")

// artPhaseDefault is the UiMapXMapArt phase the world map always shows. A UiMap with art in other phases only
// has no picture the map can draw without a phase, so it is skipped rather than guessed.
const artPhaseDefault = 0

// ArtRect is a map-art rectangle on the world map, in yards: XN the north edge, XS the south edge, Y0 the west
// edge and Y1 the east edge (the client's Y grows west). It is the package's Rect with the exporter's names.
type ArtRect struct {
	XN float64 `json:"xN"`
	XS float64 `json:"xS"`
	Y0 float64 `json:"y0"`
	Y1 float64 `json:"y1"`
}

// Rect returns the rectangle as the package's grid Rect.
func (r ArtRect) Rect() Rect { return Rect(r) }

// artRectOf is a UiMapAssignment's world region as the exporter's rectangle, exactly bake_zone.py's conversion:
// xN = max(region.x), xS = min(region.x), y0 = min(region.y), y1 = max(region.y) over the two corners.
func artRectOf(a db2.UiMapAssignment) ArtRect {
	x0, x1 := float64(a.Region[0][0]), float64(a.Region[1][0])
	y0, y1 := float64(a.Region[0][1]), float64(a.Region[1][1])
	return ArtRect{XN: max(x0, x1), XS: min(x0, x1), Y0: min(y0, y1), Y1: max(y0, y1)}
}

// AtlasTile is one entry of atlas.json: the UiMap (i) and layer (j) whose 1002x668 art is atlas/<i>_<j>.png, the
// Map.db2 map the UiMap is assigned to, and the world rectangle that art covers. The exporter reads these five
// numbers and the picture; nothing else of the document is read.
type AtlasTile struct {
	I   uint32  `json:"i"`
	J   int     `json:"j"`
	Map int32   `json:"map"`
	W   ArtRect `json:"w"`
}

// Atlas is the composed per-zone world-map art of one bake: the atlas.json entries in table order and each
// UiMap's picture. Notes list what the client data did not hold, so a bake can print them.
type Atlas struct {
	Tiles  []AtlasTile
	Images map[uint32]*image.NRGBA
	Notes  []string
}

// atlasDoc is atlas.json: the exporter reads only the tiles array.
type atlasDoc struct {
	Tiles []AtlasTile `json:"tiles"`
}

// wholePicture reports whether an assignment shows the whole art picture: its Ui rect is 0,0..1,1 of the
// picture. The atlas tile maps the whole picture onto the world rectangle, and the exporter's format has no
// crop, so a row with an inset Ui rect cannot be baked as an atlas tile. Only UiMap 947's two rows (the world
// map drawn on each continent) are inset in the 1.60 build.
func wholePicture(a db2.UiMapAssignment) bool {
	const eps = 1e-4
	return math.Abs(float64(a.UiMin[0])) < eps && math.Abs(float64(a.UiMin[1])) < eps &&
		math.Abs(float64(a.UiMax[0])-1) < eps && math.Abs(float64(a.UiMax[1])-1) < eps
}

// artOf is the phase-0 UiMapArt picture of a UiMap: the lowest non-zero art id among its default-phase rows.
// A UiMap with no phase-0 row has no art the world map can draw, and reports false.
func artOf(arts []db2.UiMapXMapArt, uiMap uint32) (int32, bool) {
	best := int32(0)
	for _, x := range arts {
		if x.UiMapID != uiMap || x.PhaseID != artPhaseDefault || x.UiMapArtID <= 0 {
			continue
		}
		if best == 0 || x.UiMapArtID < best {
			best = x.UiMapArtID
		}
	}
	return best, best != 0
}

// artImage reads and decodes one map-art texture. ok is false for a row the install does not hold (no
// FileDataID, or a source error); the caller leaves that hole transparent. Bytes that are present but do not
// decode are an error, because that is corrupt client data rather than a gap.
func artImage(src ArtSource, id int32) (img *image.NRGBA, ok bool, err error) {
	if id <= 0 {
		return nil, false, nil
	}
	b, rerr := src.ReadFileDataID(uint32(id))
	if rerr != nil {
		return nil, false, nil
	}
	img, derr := blp.Decode(b)
	if derr != nil {
		return nil, false, fmt.Errorf("FileDataID %d: %w", id, derr)
	}
	return img, true, nil
}

// composeArt builds one UiMapArt picture on the client's 1002x668 canvas: the art's layer-0 tiles painted at
// (col*256, row*256) and, when withOverlays, the WorldMapOverlay patches of that art at (OX, OY) and W x H.
// A tile the source does not hold is left transparent and counted in a note, as the client leaves an
// uninstalled texture; a tile that decodes to anything but 256x256 is an error, as bake_zone.py refuses it.
// painted is the number of layer-0 tiles that landed on the canvas.
func composeArt(art int32, t ArtTables, src ArtSource, withOverlays bool) (img *image.NRGBA, painted int, notes []string, err error) {
	rows := make([]db2.UiMapArtTile, 0, len(t.Tiles))
	for _, tl := range t.Tiles {
		if tl.UiMapArtID == uint32(art) && tl.LayerIndex == 0 {
			rows = append(rows, tl)
		}
	}
	if len(rows) == 0 {
		return nil, 0, nil, nil
	}
	slices.SortFunc(rows, func(a, b db2.UiMapArtTile) int {
		if a.RowIndex != b.RowIndex {
			return int(a.RowIndex) - int(b.RowIndex)
		}
		return int(a.ColIndex) - int(b.ColIndex)
	})
	for i := 1; i < len(rows); i++ {
		if rows[i].RowIndex == rows[i-1].RowIndex && rows[i].ColIndex == rows[i-1].ColIndex {
			return nil, 0, notes, fmt.Errorf("UiMapArtTile.db2 has two layer-0 tiles for row %d column %d of art %d (%d and %d)",
				rows[i].RowIndex, rows[i].ColIndex, art, rows[i-1].FileDataID, rows[i].FileDataID)
		}
	}

	canvas := image.NewNRGBA(image.Rect(0, 0, ArtCanvasWidth, ArtCanvasHeight))
	missing := 0
	for _, tl := range rows {
		tile, ok, terr := artImage(src, tl.FileDataID)
		if terr != nil {
			return nil, 0, notes, fmt.Errorf("art %d tile %d,%d: %w", art, tl.RowIndex, tl.ColIndex, terr)
		}
		if !ok {
			missing++
			continue
		}
		if b := tile.Bounds(); b.Dx() != ArtTilePx || b.Dy() != ArtTilePx {
			return nil, 0, notes, fmt.Errorf("art %d tile %d,%d: FileDataID %d is %dx%d: %w",
				art, tl.RowIndex, tl.ColIndex, tl.FileDataID, b.Dx(), b.Dy(), errArtTileSize)
		}
		if blit(canvas, image.Pt(int(tl.ColIndex)*ArtTilePx, int(tl.RowIndex)*ArtTilePx), tile, draw.Src) {
			painted++
		}
	}
	if missing > 0 {
		notes = append(notes, fmt.Sprintf("art %d: %d of %d layer-0 tiles are not installed; they are transparent",
			art, missing, len(rows)))
	}

	if withOverlays {
		var overNotes []string
		var oerr error
		if overNotes, oerr = paintOverlays(canvas, art, t.Overlays, src); oerr != nil {
			return nil, 0, append(notes, overNotes...), oerr
		}
		notes = append(notes, overNotes...)
	}
	return canvas, painted, notes, nil
}

// paintOverlays paints a UiMapArt's WorldMapOverlay patches on canvas. A patch is W x H art px at (OX, OY) made
// of 256 px tiles at (col*256, row*256); it is clipped to the room left on the canvas, and a patch that starts
// past the canvas edge is skipped. One note per skipped patch or missing tile keeps the noise down.
func paintOverlays(canvas *image.NRGBA, art int32, overlays []db2.WorldMapOverlay, src ArtSource) ([]string, error) {
	var notes []string
	for _, ov := range overlays {
		if ov.UiMapArtID != uint32(art) {
			continue
		}
		ox, oy := int(ov.OX), int(ov.OY)
		if ox >= ArtCanvasWidth || oy >= ArtCanvasHeight {
			notes = append(notes, fmt.Sprintf("art %d overlay %d: offset %d,%d starts past the canvas; skipped",
				art, ov.ID, ox, oy))
			continue
		}
		pw, ph := int(ov.W), int(ov.H)
		if room := ArtCanvasWidth - ox; pw > room {
			pw = room
		}
		if room := ArtCanvasHeight - oy; ph > room {
			ph = room
		}
		if pw <= 0 || ph <= 0 {
			notes = append(notes, fmt.Sprintf("art %d overlay %d: %dx%d at %d,%d has no pixel on the canvas; skipped",
				art, ov.ID, ov.W, ov.H, ox, oy))
			continue
		}
		tiles := slices.Clone(ov.Tiles)
		slices.SortFunc(tiles, func(a, b db2.WorldMapOverlayTile) int {
			if a.Layer != b.Layer {
				return int(a.Layer) - int(b.Layer)
			}
			if a.Row != b.Row {
				return int(a.Row) - int(b.Row)
			}
			return int(a.Col) - int(b.Col)
		})
		patch := image.NewNRGBA(image.Rect(0, 0, pw, ph))
		missing := 0
		for _, tl := range tiles {
			tile, ok, err := artImage(src, tl.FileDataID)
			if err != nil {
				return notes, fmt.Errorf("art %d overlay %d tile %d,%d: %w", art, ov.ID, tl.Row, tl.Col, err)
			}
			if !ok {
				missing++
				continue
			}
			blit(patch, image.Pt(int(tl.Col)*ArtTilePx, int(tl.Row)*ArtTilePx), tile, draw.Over)
		}
		if missing > 0 {
			notes = append(notes, fmt.Sprintf("art %d overlay %d: %d of %d tiles are not installed; they are transparent",
				art, ov.ID, missing, len(tiles)))
		}
		blit(canvas, image.Pt(ox, oy), patch, draw.Over)
	}
	return notes, nil
}

// BuildAtlas composes the world-map atlas of the requested Map.db2 ids: for every UiMapAssignment row of a
// requested map, that UiMap's phase-0 art on the client's 1002x668 canvas (tiles and overlay patches) and the
// exporter's atlas.json entry -- i is the UiMap, j is 0, map is the map id, w is the assignment's world rect.
// A UiMap without phase-0 art, with an inset Ui rect, with tiles that are not 256 px, or whose layer-0 tiles
// are all absent is skipped with a note; a requested map left with no atlas tile at all is an error naming it.
func BuildAtlas(maps []int32, t ArtTables, src ArtSource) (*Atlas, error) {
	if src == nil {
		return nil, fmt.Errorf("mapart: BuildAtlas needs an art source")
	}
	a := &Atlas{Images: make(map[uint32]*image.NRGBA)}
	done := make(map[int32]bool, len(maps))
	for _, mid := range maps {
		if done[mid] {
			continue
		}
		done[mid] = true
		before := len(a.Tiles)
		seen := make(map[uint32]bool)
		for _, as := range t.Assignments {
			if as.MapID != mid {
				continue
			}
			if seen[as.UiMapID] {
				a.Notes = append(a.Notes, fmt.Sprintf(
					"map %d: UiMap %d has more than one UiMapAssignment row; the first is used", mid, as.UiMapID))
				continue
			}
			seen[as.UiMapID] = true
			if !wholePicture(as) {
				a.Notes = append(a.Notes, fmt.Sprintf(
					"map %d UiMap %d shows part of its art (Ui rect %v..%v): an atlas tile cannot crop, skipped",
					mid, as.UiMapID, as.UiMin, as.UiMax))
				continue
			}
			art, ok := artOf(t.Arts, as.UiMapID)
			if !ok {
				a.Notes = append(a.Notes, fmt.Sprintf("UiMap %d has no phase-0 UiMapArt: skipped", as.UiMapID))
				continue
			}
			img, painted, notes, err := composeArt(art, t, src, true)
			a.Notes = append(a.Notes, notes...)
			if err != nil {
				if errors.Is(err, errArtTileSize) {
					a.Notes = append(a.Notes, fmt.Sprintf("map %d UiMap %d art %d: %v; skipped", mid, as.UiMapID, art, err))
					continue
				}
				return nil, fmt.Errorf("map %d UiMap %d art %d: %w", mid, as.UiMapID, art, err)
			}
			if painted == 0 {
				a.Notes = append(a.Notes, fmt.Sprintf(
					"UiMap %d art %d: no layer-0 tile landed on the canvas: skipped", as.UiMapID, art))
				continue
			}
			a.Tiles = append(a.Tiles, AtlasTile{I: as.UiMapID, J: 0, Map: mid, W: artRectOf(as)})
			a.Images[as.UiMapID] = img
		}
		if len(a.Tiles) == before {
			return nil, fmt.Errorf("mapart: map %d has no atlas tiles", mid)
		}
	}
	return a, nil
}

// Write writes each picture to dir/atlas/<uiMap>_0.png and the entries to dir/atlas.json.
func (a *Atlas) Write(dir string) error {
	for _, id := range sortedArtIDs(a.Images) {
		if err := writeArtPNG(filepath.Join(dir, "atlas", fmt.Sprintf("%d_0.png", id)), a.Images[id]); err != nil {
			return err
		}
	}
	doc := atlasDoc{Tiles: a.Tiles}
	if doc.Tiles == nil {
		doc.Tiles = []AtlasTile{}
	}
	return writeArtJSON(filepath.Join(dir, "atlas.json"), doc)
}
