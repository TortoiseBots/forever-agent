package db2

import (
	"encoding/binary"
	"strings"
	"testing"
)

// uiMapTestFields is the UiMap layout as the test files store it: 15 plain 32-bit columns.
func uiMapTestFields() []tField {
	fs := make([]tField, uiMapFields)
	for i := range fs {
		fs[i] = tField{bitOffset: 32 * i, bitSize: 32}
	}
	return fs
}

// uiMapDB2 builds a UiMap.db2 whose rows are (id, Name, ParentUiMapID). The real file keeps the id in field 1
// (UiMapMeta's IndexField) and the parent in field 2, with a parent block that repeats field 2; the shared
// builder writes its Map.db2 shape's id at field 2 and names it in the header, so the ids and parents are
// patched into the records here and the header's id index is set to 1. columnParents go in the record's
// ParentUiMapID column, blockParents in the parent lookup: the two are separate arguments so a test can make
// them disagree.
func uiMapDB2(t testing.TB, layout uint32, ids []uint32, names []string, columnParents, blockParents []uint32) []byte {
	t.Helper()
	return uiMapDB2Fields(t, layout, ids, names, columnParents, blockParents, uiMapTestFields())
}

// uiMapDB2Fields is uiMapDB2 with the file's column storage spelled out, for the test that keeps the real
// file's packed id and parent.
func uiMapDB2Fields(t testing.TB, layout uint32, ids []uint32, names []string, columnParents, blockParents []uint32, fields []tField) []byte {
	t.Helper()
	if len(names) != len(ids) {
		t.Fatalf("%d names for %d ids", len(names), len(ids))
	}
	blank := make([]string, len(ids))
	parents := blockParents
	if parents == nil {
		parents = columnParents
	}
	b := buildMapDB2(t, mapDB2{
		dirs:      names, // field 0: Name
		names:     blank, // field 1 is the id, not a string
		ids:       ids,
		fields:    fields,
		layout:    layout,
		inlineIDs: true, // no ID list; the id is a record column
		parents:   parents,
		patch: func(i int, r []byte) {
			binary.LittleEndian.PutUint32(r[4:], ids[i])           // field 1: ID
			binary.LittleEndian.PutUint32(r[8:], columnParents[i]) // field 2: ParentUiMapID
			// The same two values at the packed area's first bits, where a file storing them as the real
			// build's signed immediates (13 and 12 bits, from packed byte 0) keeps them.
			binary.LittleEndian.PutUint64(r[testPackedOffset:], uint64(ids[i])|uint64(columnParents[i])<<13)
		},
	})
	binary.LittleEndian.PutUint16(b[offIDIndex:], uiMapTestIDField) // the id column is field 1, as UiMapMeta says
	return b
}

// uiMapTestIDField is UiMapMeta's IndexField: the record id is field 1's value, not a column the reader names.
const uiMapTestIDField = 1

func TestUiMapRows(t *testing.T) {
	data := uiMapDB2(t, uiMapLayoutHash,
		[]uint32{947, 1429, 1453},
		[]string{"Azeroth", "Elwynn Forest", "Stormwind City"},
		[]uint32{0, 1415, 1415},
		nil)
	f := openBytes(t, data)
	rows, notes, err := f.UiMapRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 0 {
		t.Errorf("notes = %v", notes)
	}
	if len(rows) != 3 {
		t.Fatalf("%d rows, want 3", len(rows))
	}
	first := rows[0]
	if first.ID != 947 || first.Name != "Azeroth" || first.ParentID != 0 {
		t.Errorf("first row = %+v", first)
	}
	second := rows[1]
	if second.ID != 1429 || second.Name != "Elwynn Forest" || second.ParentID != 1415 {
		t.Errorf("second row = %+v", second)
	}
	third := rows[2]
	if third.ID != 1453 || third.Name != "Stormwind City" || third.ParentID != 1415 {
		t.Errorf("third row = %+v", third)
	}
}

func TestUiMapLayoutRefusesOther(t *testing.T) {
	data := uiMapDB2(t, 0x1234ABCD,
		[]uint32{1}, []string{"Azeroth"}, []uint32{0}, nil)
	f := openBytes(t, data)
	_, _, err := f.UiMapRows()
	if err == nil || !strings.Contains(err.Error(), "UiMap.db2") ||
		!strings.Contains(err.Error(), "0x1234abcd") || !strings.Contains(err.Error(), "0xdb51d55f") {
		t.Fatalf("err = %v, want a refusal naming UiMap.db2 and both layout hashes", err)
	}
}

func TestUiMapParentAgreesWithLookup(t *testing.T) {
	// ParentUiMapID is both a column and the file's parent lookup. A row whose two disagree is refused: the
	// exporter groups zones by the column, so a silent pick would put the zone under the wrong map.
	data := uiMapDB2(t, uiMapLayoutHash,
		[]uint32{1429}, []string{"Elwynn Forest"}, []uint32{1415}, []uint32{1400})
	f := openBytes(t, data)
	_, _, err := f.UiMapRows()
	if err == nil || !strings.Contains(err.Error(), "parent lookup") || !strings.Contains(err.Error(), "1429") {
		t.Fatalf("err = %v, want the disagreeing row named", err)
	}
}

func TestUiMapRowsPackedID(t *testing.T) {
	// The real file stores the id as a 13-bit signed immediate and ParentUiMapID as a 12-bit one from its
	// packed byte 0 (UiMapMeta, DB2Metadata.h:24978), not as the plain columns the other tests build.
	fields := uiMapTestFields()
	fields[uiMapTestIDField] = tField{bitOffset: 32, bitSize: 13, comp: compSignedImmediate, packedOff: 0, packedW: 13}
	fields[uiMapFieldParent] = tField{bitOffset: 45, bitSize: 12, comp: compSignedImmediate, packedOff: 13, packedW: 12}
	data := uiMapDB2Fields(t, uiMapLayoutHash,
		[]uint32{1429, 1453}, []string{"Elwynn Forest", "Stormwind City"},
		[]uint32{1415, 1415}, nil, fields)
	f := openBytes(t, data)
	rows, _, err := f.UiMapRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("%d rows, want 2", len(rows))
	}
	if rows[0].ID != 1429 || rows[0].Name != "Elwynn Forest" || rows[0].ParentID != 1415 {
		t.Errorf("first row = %+v", rows[0])
	}
	if rows[1].ID != 1453 || rows[1].ParentID != 1415 {
		t.Errorf("second row = %+v", rows[1])
	}
}
