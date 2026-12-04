package db2

// The AreaTable layout of the 1.60 client build 70959 (the server's WOWSTATIC_1_60_1_70399 files; the server's
// DB2Metadata.h of core commit 25be61f58f): AreaTableMeta (DB2Metadata.h:892) has 24 fields, all 24 stored
// (FileFieldCount 24), layout hash 0x9995B797 and no index or parent column (IndexField and ParentIndexField
// are -1): the file keeps its ids in the ID list (header flag 0x4). The column names and order are
// AreaTableLoadInfo's (DB2LoadInfo.h:164): ID, ZoneName, AreaName, ContinentID, ParentAreaID, AreaBit, ...
// The LoadInfo's leading ID is the record id, not one of the 24 stored columns, and Flags1+Flags2 and
// LiquidTypeID1..4 are one array column each, so the 28 named columns after the ID are the 24 stored fields.
const (
	areaTableLayoutHash = 0x9995B797 // AreaTableMeta
	areaTableFields     = 24
)

// AreaTable field indices of the 70959 layout (AreaTableMeta, DB2Metadata.h:892; named by AreaTableLoadInfo,
// DB2LoadInfo.h:164). Field 0, ZoneName, is the directory-like name ("ElwynnForest") of the older client rows
// and is not read: the display name is AreaName.
const (
	areaTableFieldZoneName  = 0
	areaTableFieldAreaName  = 1 // FT_STRING: the enUS display name
	areaTableFieldContinent = 2 // FT_SHORT: the map id the area lies on
	areaTableFieldParent    = 3 // FT_SHORT: ParentAreaID, 0 at the root of a chain
)

// AreaTableRow is one row of AreaTable.db2: an area's id, the area above it in the parent chain (0 at the
// root), the map it lies on (ContinentID, the client's map id) and its enUS name.
type AreaTableRow struct {
	ID           uint32
	ParentAreaID uint32
	ContinentID  uint32
	Name         string
}

// AreaTableRows reads AreaTable.db2's rows in record order, then its copy rows. Name is the AreaName column;
// an empty AreaName stays empty (the ZoneName column is not substituted for it), and the 17 nameless rows of
// build 70959 sit in the file's two encrypted sections, so none of the 1404 rows read here is nameless: File.Notes
// names the skipped sections. A layout that is not the 70959 one is refused rather than misread (see
// CheckLayout).
func (f *File) AreaTableRows() ([]AreaTableRow, []string, error) {
	if err := f.CheckLayout("AreaTable.db2", areaTableLayoutHash, areaTableFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make([]AreaTableRow, 0, len(rows))
	for _, r := range rows {
		var a AreaTableRow
		a.ID = r.ID
		if a.Name, err = f.String(r, areaTableFieldAreaName); err != nil {
			return nil, nil, err
		}
		continent, err := f.uint16Field(r, areaTableFieldContinent)
		if err != nil {
			return nil, nil, err
		}
		a.ContinentID = uint32(continent)
		parent, err := f.uint16Field(r, areaTableFieldParent)
		if err != nil {
			return nil, nil, err
		}
		a.ParentAreaID = uint32(parent)
		out = append(out, a)
	}
	return out, notes, nil
}

// AreaName is one area's enUS name, read from AreaTable.db2's AreaName column. The table is read whole on
// every call (1421 rows in build 70959, 1404 of them readable: the file's two encrypted sections are skipped),
// so a caller that names many areas should keep AreaTableRows' result and index it instead. An id the table
// does not hold, one of an encrypted section's rows, or a file this reader cannot read, is ("", false): the
// signature has no room for an error, and a caller that must tell them apart calls AreaTableRows.
func (f *File) AreaName(id uint32) (string, bool) {
	rows, _, err := f.AreaTableRows()
	if err != nil {
		return "", false
	}
	for i := range rows {
		if rows[i].ID == id {
			return rows[i].Name, true
		}
	}
	return "", false
}
