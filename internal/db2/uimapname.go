package db2

import "fmt"

// The UiMap layout of the 1.60 client build 70959, as the server's DB2Metadata.h of core commit 25be61f58f
// gives it: UiMapMeta (DB2Metadata.h:24978) has 15 fields, all 15 stored (FileFieldCount 15), layout hash
// 0xDB51D55F, the record id as its index field 1 and ParentUiMapID as its parent field 2. The names and order
// are UiMapLoadInfo's (DB2LoadInfo.h:6797): Name, ID, ParentUiMapID, Flags, System, Type, ... The Python
// bake's META_MAP (bake_zones.py:37) agrees: name 0, id 1, parent 2.
const (
	uiMapLayoutHash = 0xDB51D55F // UiMapMeta
	uiMapFields     = 15
)

// UiMap field indices of the 70959 layout (UiMapMeta, DB2Metadata.h:24978; UiMapLoadInfo, DB2LoadInfo.h:6797).
// Field 1 is the record id (the meta's IndexField), so Row.ID carries it and no column index is declared for
// it.
const (
	uiMapFieldName   = 0 // FT_STRING: the enUS display name
	uiMapFieldParent = 2 // FT_INT: ParentUiMapID (the meta's ParentIndexField), 0 at the root
)

// UiMapRow is one row of UiMap.db2: a map of the world map's tree, its enUS name and the map above it
// (ParentID, 0 at the root such as Azeroth).
type UiMapRow struct {
	ID       uint32
	Name     string
	ParentID uint32
}

// UiMapRows reads UiMap.db2's rows in record order, then its copy rows. ParentUiMapID is both a column and
// the file's parent lookup; a row whose two disagree is refused, because the exporter groups rows by the
// column while a later reader may trust the parent block. A layout that is not the 70959 one is refused
// rather than misread (see CheckLayout).
func (f *File) UiMapRows() ([]UiMapRow, []string, error) {
	if err := f.CheckLayout("UiMap.db2", uiMapLayoutHash, uiMapFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make([]UiMapRow, 0, len(rows))
	for _, r := range rows {
		var u UiMapRow
		u.ID = r.ID
		if u.Name, err = f.String(r, uiMapFieldName); err != nil {
			return nil, nil, err
		}
		if u.ParentID, err = f.uint32Field(r, uiMapFieldParent); err != nil {
			return nil, nil, err
		}
		if r.HasParent && r.Parent != u.ParentID {
			return nil, nil, fmt.Errorf("UiMap.db2 id %d: ParentUiMapID is %d and the parent lookup says %d",
				r.ID, u.ParentID, r.Parent)
		}
		out = append(out, u)
	}
	return out, notes, nil
}
