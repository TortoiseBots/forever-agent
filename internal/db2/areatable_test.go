package db2

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
)

// areaTableTestFields is the AreaTable layout as the test files store it: 24 plain 32-bit columns. The real
// file bit-packs all but the two strings (AreaTableMeta's immediates and pallets); these tests pin the column
// order the reader uses, which is what a layout hash cannot say.
func areaTableTestFields() []tField {
	fs := make([]tField, areaTableFields)
	for i := range fs {
		fs[i] = tField{bitOffset: 32 * i, bitSize: 32}
	}
	return fs
}

// areaTableDB2 builds an AreaTable.db2 whose rows are (id, ZoneName, AreaName, ContinentID, ParentAreaID).
// The ids are the file's ID list (header flag 0x4), as the real file's are; the two strings sit at fields 0
// and 1, where the builder writes its two string columns.
func areaTableDB2(t testing.TB, layout uint32, ids []uint32, zoneNames, areaNames []string, continents, parents []uint32) []byte {
	t.Helper()
	m := mapDB2{
		dirs:   zoneNames,
		names:  areaNames,
		ids:    ids,
		fields: areaTableTestFields(),
		layout: layout,
		patch: func(i int, r []byte) {
			binary.LittleEndian.PutUint32(r[8:], continents[i]) // field 2: ContinentID
			binary.LittleEndian.PutUint32(r[12:], parents[i])   // field 3: ParentAreaID
		},
	}
	return buildMapDB2(t, m)
}

// areaChain is the parent walk the exporter must do: from id up ParentAreaID to the root (0) or to the first
// id the table does not hold. A cycle and a chain deeper than limit are errors, so a malformed table can never
// spin a bake.
func areaChain(rows []AreaTableRow, id uint32, limit int) ([]AreaTableRow, error) {
	byID := make(map[uint32]AreaTableRow, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	var out []AreaTableRow
	seen := make(map[uint32]bool, limit)
	cur := id
	for range limit {
		r, ok := byID[cur]
		if !ok {
			if len(out) == 0 {
				return nil, fmt.Errorf("area %d is not in the table", id)
			}
			return out, nil
		}
		if seen[cur] {
			return nil, fmt.Errorf("area %d: the parent chain cycles at %d", id, cur)
		}
		seen[cur] = true
		out = append(out, r)
		if r.ParentAreaID == 0 {
			return out, nil
		}
		cur = r.ParentAreaID
	}
	return nil, fmt.Errorf("area %d: the parent chain is deeper than %d", id, limit)
}

func TestAreaTableRows(t *testing.T) {
	data := areaTableDB2(t, areaTableLayoutHash,
		[]uint32{87, 12, 0, 5300},
		[]string{"Goldshire", "ElwynnForest", "EasternKingdoms", "Durotar"},
		[]string{"Goldshire", "Elwynn Forest", "", "Durotar"},
		[]uint32{0, 0, 0, 1},
		[]uint32{12, 0, 0, 0})
	f := openBytes(t, data)
	rows, notes, err := f.AreaTableRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 0 {
		t.Errorf("notes = %v", notes)
	}
	if len(rows) != 4 {
		t.Fatalf("%d rows, want 4", len(rows))
	}
	first := rows[0]
	if first.ID != 87 || first.ParentAreaID != 12 || first.ContinentID != 0 || first.Name != "Goldshire" {
		t.Errorf("first row = %+v", first)
	}
	second := rows[1]
	if second.ID != 12 || second.ParentAreaID != 0 || second.ContinentID != 0 || second.Name != "Elwynn Forest" {
		t.Errorf("second row = %+v", second)
	}
	// The AreaName column is the name; ZoneName ("Durotar") is not, and an empty AreaName stays empty.
	third := rows[2]
	if third.ID != 0 || third.Name != "" {
		t.Errorf("root row = %+v, want the empty AreaName, not its ZoneName", third)
	}
	fourth := rows[3]
	if fourth.ID != 5300 || fourth.ContinentID != 1 || fourth.Name != "Durotar" {
		t.Errorf("fourth row = %+v", fourth)
	}
	if name, ok := f.AreaName(12); !ok || name != "Elwynn Forest" {
		t.Errorf("AreaName(12) = %q, %v", name, ok)
	}
	if name, ok := f.AreaName(0); !ok || name != "" {
		t.Errorf("AreaName(0) = %q, %v; the row exists with an empty name", name, ok)
	}
	if name, ok := f.AreaName(4242); ok {
		t.Errorf("AreaName(4242) = %q, true; the id is not in the table", name)
	}
}

func TestAreaTableChain(t *testing.T) {
	// 87 (Goldshire) -> 12 (Elwynn Forest), whose ContinentID 0 is the continent: the map the area lies on is
	// the column, not another area in the chain. ParentAreaID 0 is the root and ends the walk; the id 0 row the
	// real file also holds is not a parent.
	data := areaTableDB2(t, areaTableLayoutHash,
		[]uint32{87, 12, 0},
		[]string{"Goldshire", "ElwynnForest", "EasternKingdoms"},
		[]string{"Goldshire", "Elwynn Forest", ""},
		[]uint32{0, 0, 0},
		[]uint32{12, 0, 0})
	f := openBytes(t, data)
	rows, _, err := f.AreaTableRows()
	if err != nil {
		t.Fatal(err)
	}
	chain, err := areaChain(rows, 87, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) != 2 || chain[0].ID != 87 || chain[1].ID != 12 {
		t.Fatalf("chain = %+v, want 87 -> 12", chain)
	}
	if chain[0].ParentAreaID != 12 || chain[1].ParentAreaID != 0 {
		t.Errorf("chain parents = %d, %d", chain[0].ParentAreaID, chain[1].ParentAreaID)
	}
	if chain[len(chain)-1].ContinentID != 0 {
		t.Errorf("the continent at the end of the chain is %d, want 0", chain[len(chain)-1].ContinentID)
	}
	if _, err := areaChain(rows, 4242, 8); err == nil || !strings.Contains(err.Error(), "not in the table") {
		t.Errorf("areaChain(4242) err = %v, want the unknown id named", err)
	}

	// A table whose two rows name each other must stop at the cycle guard rather than spin.
	cyc := areaTableDB2(t, areaTableLayoutHash,
		[]uint32{5, 6}, []string{"A", "B"}, []string{"A", "B"},
		[]uint32{0, 0}, []uint32{6, 5})
	cycFile := openBytes(t, cyc)
	cycRows, _, err := cycFile.AreaTableRows()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := areaChain(cycRows, 5, 8); err == nil || !strings.Contains(err.Error(), "cycles") {
		t.Errorf("areaChain on a cycle err = %v, want the cycle named", err)
	}
}

func TestAreaTableLayoutRefusesOther(t *testing.T) {
	// A file of another client layout would misread every column; the refusal names the table and both values.
	data := areaTableDB2(t, 0x1234ABCD,
		[]uint32{1}, []string{"A"}, []string{"A"}, []uint32{0}, []uint32{0})
	f := openBytes(t, data)
	_, _, err := f.AreaTableRows()
	if err == nil || !strings.Contains(err.Error(), "AreaTable.db2") ||
		!strings.Contains(err.Error(), "0x1234abcd") || !strings.Contains(err.Error(), "0x9995b797") {
		t.Fatalf("err = %v, want a refusal naming AreaTable.db2 and both layout hashes", err)
	}

	// The field count is the other half of the layout: 23 columns are not the 70959 table either.
	short := buildMapDB2(t, mapDB2{
		dirs:   []string{"A"},
		names:  []string{"A"},
		ids:    []uint32{1},
		fields: areaTableTestFields()[:23],
		layout: areaTableLayoutHash,
	})
	_, _, err = openBytes(t, short).AreaTableRows()
	if err == nil || !strings.Contains(err.Error(), "23 fields") || !strings.Contains(err.Error(), "24") {
		t.Fatalf("err = %v, want the field counts named", err)
	}
}
