package db2

import (
	"fmt"
	"math"
	"sort"
)

// The WorldMapOverlay tables of the 1.60 client build 70959, as the server's DB2Metadata.h of core commit
// 25be61f58f gives them: WorldMapOverlayMeta (DB2Metadata.h:26994) has 13 fields, all 13 stored (FileFieldCount
// 13), layout hash 0x9A196494, the record id as its index field 0 and UiMapArtID as its parent field 1;
// WorldMapOverlayTileMeta (DB2Metadata.h:27025) has 5 fields of which 4 are stored (FileFieldCount 4), layout
// hash 0x2C843422, and the UiMapArtID it hangs from is the parent field 4 (IndexField -1: the file's ids are
// its ID list, header flag 0x4). The names and order are WorldMapOverlayLoadInfo's (DB2LoadInfo.h:7178): ID,
// UiMapArtID, TextureWidth, TextureHeight, OffsetX, OffsetY, HitRectTop, HitRectBottom, HitRectLeft,
// HitRectRight, PlayerConditionID, Flags, AreaID1..4. The Python bake's META_OV/META_OVT (bake_zone.py:66,71)
// use the same field order.
const (
	worldMapOverlayLayoutHash     = 0x9A196494 // WorldMapOverlayMeta: 13 file fields of 13
	worldMapOverlayFields         = 13
	worldMapOverlayTileLayoutHash = 0x2C843422 // WorldMapOverlayTileMeta: 4 file fields of 5 (UiMapArtID is the parent)
	worldMapOverlayTileFields     = 4
)

// WorldMapOverlay field indices of the 70959 layout (WorldMapOverlayMeta, DB2Metadata.h:26994; named by
// WorldMapOverlayLoadInfo, DB2LoadInfo.h:7178). Field 0 is the record id, so Row.ID carries it.
const (
	worldMapOverlayFieldArtID   = 1 // FT_INT: UiMapArtID, the world-map art the overlay is painted on
	worldMapOverlayFieldWidth   = 2 // FT_SHORT: TextureWidth in art px
	worldMapOverlayFieldHeight  = 3 // FT_SHORT: TextureHeight in art px
	worldMapOverlayFieldOffsetX = 4 // FT_INT, signed: the patch's x in the art canvas
	worldMapOverlayFieldOffsetY = 5 // FT_INT, signed: the patch's y in the art canvas
)

// WorldMapOverlayTile field indices of the 70959 layout (WorldMapOverlayTileMeta, DB2Metadata.h:27025). The
// server has no LoadInfo struct for this table (searched G:/Apps/forevercore-src/src/server for "OverlayTile"
// -> 1 result, the Meta itself), so the names come from the Python bake's META_OVT (bake_zone.py:71), whose
// four columns are RowIndex, ColIndex, LayerIndex and FileDataID; the Meta's types (byte, byte, byte, signed
// int) agree. The UiMapArtID the tile hangs from is the file's parent lookup, not a stored column, so it comes
// from Row.Parent and not from a field index.
const (
	worldMapOverlayTileFieldRow   = 0 // FT_BYTE: the tile's row in the overlay's grid
	worldMapOverlayTileFieldCol   = 1 // FT_BYTE: the tile's column
	worldMapOverlayTileFieldLayer = 2 // FT_BYTE: the layer the tile is painted in
	worldMapOverlayTileFileDataID = 3 // FT_INT, signed: the BLP's FileDataID
)

// WorldMapOverlayTile is one 256 px tile of an overlay: its place in the overlay's grid and the FileDataID of
// its texture.
type WorldMapOverlayTile struct {
	Row        uint8
	Col        uint8
	Layer      uint8
	FileDataID int32
}

// WorldMapOverlay is one row of WorldMapOverlay.db2: a detail patch of the world map (roads, farms, town and
// place names) painted over the base map art of one UiMapArt, at (OX, OY) of the art canvas and W by H art px
// large, with its tiles.
type WorldMapOverlay struct {
	ID         uint32
	UiMapArtID uint32
	W          uint32
	H          uint32
	OX         uint32
	OY         uint32
	Tiles      []WorldMapOverlayTile
}

// WorldMapOverlays reads WorldMapOverlay.db2's rows in record order, then its copy rows, and joins
// WorldMapOverlayTile.db2's tiles to them by the tile's parent (the overlay id). A File has no path, so the
// tile table cannot be opened from the overlay file: the optional tileFiles argument is that file, opened by
// the caller; with two or more the join is ambiguous and refused. Called with no tile file, the overlays come
// back with Tiles empty and one note says so.
//
// The join is optional to the bake: a tile whose parent matches no overlay, a tile with no parent, and an
// overlay with a negative offset are all counted in the notes and never fail the read; a file with no rows
// comes back with a note too. A negative OffsetX or OffsetY (the columns are signed) has no place in the
// uint32 fields and skips that overlay. A layout that is not the 70959 one is refused rather than misread
// (see CheckLayout), which names the table and both values.
func (f *File) WorldMapOverlays(tileFiles ...*File) ([]WorldMapOverlay, []string, error) {
	if err := f.CheckLayout("WorldMapOverlay.db2", worldMapOverlayLayoutHash, worldMapOverlayFields); err != nil {
		return nil, nil, err
	}
	if len(tileFiles) > 1 {
		return nil, nil, fmt.Errorf("%d tile files given; WorldMapOverlays joins the tiles of one WorldMapOverlayTile.db2", len(tileFiles))
	}
	var byOverlay map[uint32][]WorldMapOverlayTile
	var notes []string
	if len(tileFiles) == 1 && tileFiles[0] != nil {
		var err error
		if byOverlay, notes, err = tileFiles[0].worldMapOverlayTiles(); err != nil {
			return nil, nil, err
		}
	}
	rows, rowNotes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	notes = append(notes, rowNotes...)
	out := make([]WorldMapOverlay, 0, len(rows))
	negative := 0
	for _, r := range rows {
		var o WorldMapOverlay
		o.ID = r.ID
		if o.UiMapArtID, err = f.uint32Immediate(r, worldMapOverlayFieldArtID); err != nil {
			return nil, nil, err
		}
		if r.HasParent && r.Parent != o.UiMapArtID {
			return nil, nil, fmt.Errorf("WorldMapOverlay.db2 id %d: UiMapArtID is %d and the parent lookup says %d",
				r.ID, o.UiMapArtID, r.Parent)
		}
		width, err := f.uint16Field(r, worldMapOverlayFieldWidth)
		if err != nil {
			return nil, nil, err
		}
		o.W = uint32(width)
		height, err := f.uint16Field(r, worldMapOverlayFieldHeight)
		if err != nil {
			return nil, nil, err
		}
		o.H = uint32(height)
		ox, err := f.int32Field(r, worldMapOverlayFieldOffsetX)
		if err != nil {
			return nil, nil, err
		}
		oy, err := f.int32Field(r, worldMapOverlayFieldOffsetY)
		if err != nil {
			return nil, nil, err
		}
		if ox < 0 || oy < 0 {
			negative++
			continue
		}
		o.OX, o.OY = uint32(ox), uint32(oy)
		if byOverlay != nil {
			o.Tiles = byOverlay[o.ID]
			delete(byOverlay, o.ID)
		}
		out = append(out, o)
	}
	if negative > 0 {
		notes = append(notes, fmt.Sprintf("%d WorldMapOverlay rows have a negative offset and are skipped", negative))
	}
	if len(byOverlay) > 0 {
		tiles := 0
		for _, ts := range byOverlay {
			tiles += len(ts)
		}
		notes = append(notes, fmt.Sprintf("%d WorldMapOverlayTile rows name an overlay this read did not return", tiles))
	}
	if len(out) == 0 {
		notes = append(notes, "WorldMapOverlay.db2 has no rows: this build has no map overlays")
	} else if byOverlay == nil {
		notes = append(notes, fmt.Sprintf("%d overlays read without a tile file: Tiles is empty", len(out)))
	}
	return out, notes, nil
}

// worldMapOverlayTiles reads WorldMapOverlayTile.db2's rows and groups them by the parent lookup, the
// overlay id each tile belongs to. A tile without a parent is no tile of any overlay and is skipped, counted in
// one note. Each overlay's tiles are sorted by layer, row and column, the order the client paints them in.
func (f *File) worldMapOverlayTiles() (map[uint32][]WorldMapOverlayTile, []string, error) {
	if err := f.CheckLayout("WorldMapOverlayTile.db2", worldMapOverlayTileLayoutHash, worldMapOverlayTileFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make(map[uint32][]WorldMapOverlayTile, len(rows))
	unparented := 0
	for _, r := range rows {
		if !r.HasParent || r.Parent == 0 {
			unparented++
			continue
		}
		var t WorldMapOverlayTile
		if t.Row, err = f.byteField(r, worldMapOverlayTileFieldRow); err != nil {
			return nil, nil, err
		}
		if t.Col, err = f.byteField(r, worldMapOverlayTileFieldCol); err != nil {
			return nil, nil, err
		}
		if t.Layer, err = f.byteField(r, worldMapOverlayTileFieldLayer); err != nil {
			return nil, nil, err
		}
		if t.FileDataID, err = f.int32Field(r, worldMapOverlayTileFileDataID); err != nil {
			return nil, nil, err
		}
		out[r.Parent] = append(out[r.Parent], t)
	}
	for id := range out {
		ts := out[id]
		sort.Slice(ts, func(i, j int) bool {
			if ts[i].Layer != ts[j].Layer {
				return ts[i].Layer < ts[j].Layer
			}
			if ts[i].Row != ts[j].Row {
				return ts[i].Row < ts[j].Row
			}
			return ts[i].Col < ts[j].Col
		})
	}
	if unparented > 0 {
		notes = append(notes, fmt.Sprintf("%d WorldMapOverlayTile rows have no overlay parent and are skipped", unparented))
	}
	return out, notes, nil
}

// uint32Immediate reads an unsigned 32-bit column whose storage may be an Immediate. Int would sign-extend
// an Immediate at its packed width whatever the meta's IsSigned says (wdc.go's Int treats every Immediate as
// signed), and WorldMapOverlayMeta's UiMapArtID is an unsigned 12-bit immediate: art 2121 would come back as
// -1975 and be refused as a negative id. Uint reads the bits as stored.
func (f *File) uint32Immediate(r Row, field int) (uint32, error) {
	v, err := f.Uint(r, field)
	if err != nil {
		return 0, err
	}
	if v > math.MaxUint32 {
		return 0, fmt.Errorf("record %d, field %d: %d is not a 32-bit id", r.rec, field, v)
	}
	return uint32(v), nil
}
