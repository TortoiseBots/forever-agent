package db2

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// emptyWDC5 writes the file the Forever client ships for a table it has no row for: a WDC5 header with
// 0 records and 0 sections, no column meta, and one zeroed field structure per column. TransportRotation.db2
// is 212 bytes of exactly that shape (2 field structures of 4 bytes after the 204-byte header).
func emptyWDC5(t *testing.T, totalFields, recordSize int, layout uint32) []byte {
	t.Helper()
	var b bytes.Buffer
	u32 := func(v uint32) { binary.Write(&b, binary.LittleEndian, v) }
	u16 := func(v uint16) { binary.Write(&b, binary.LittleEndian, v) }
	b.WriteString("WDC5")
	u32(5)
	schema := make([]byte, 128)
	copy(schema, "WOWSTATIC_1_60_1_70959")
	b.Write(schema)
	u32(0) // records
	u32(uint32(totalFields))
	u32(uint32(recordSize))
	u32(0)      // string table size
	u32(0x1234) // table hash
	u32(layout)
	u32(0) // min id
	u32(0) // max id
	u32(1) // locale
	u16(flagNonInline)
	u16(0) // id index
	u32(uint32(totalFields))
	u32(0) // packed data offset
	u32(0) // parent lookups
	u32(0) // column meta
	u32(0) // common data
	u32(0) // pallet data
	u32(0) // sections
	for range totalFields {
		binary.Write(&b, binary.LittleEndian, int16(32)) // a zero-width column
		u16(uint16(recordSize))                          // past the record, as the client writes it
	}
	if want := 204 + 4*totalFields; b.Len() != want {
		t.Fatalf("the fixture is %d bytes, want %d", b.Len(), want)
	}
	return b.Bytes()
}

// writeAndOpen writes b as name in a fresh directory and opens it.
func writeAndOpen(t *testing.T, name string, b []byte) (*File, error) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return Open(path)
}

// TestEmptyTransportRotation loads the shape the client ships on Forever: a valid WDC5 table with no records,
// no sections and zeroed field structures must read as an empty TransportRotation, never as a field-layout error.
func TestEmptyTransportRotation(t *testing.T) {
	f, err := writeAndOpen(t, "TransportRotation.db2", emptyWDC5(t, transportRotationFields, 16, transportRotationLayoutHash))
	if err != nil {
		t.Fatalf("an empty table was refused: %v", err)
	}
	if f.Version != 5 || f.RecordCount != 0 || f.TotalFieldCount != transportRotationFields {
		t.Fatalf("file = version %d, %d records, %d fields", f.Version, f.RecordCount, f.TotalFieldCount)
	}
	rows, notes, err := f.TransportRotations()
	if err != nil {
		t.Fatalf("reading the empty table: %v", err)
	}
	if len(rows) != 0 || len(notes) != 0 {
		t.Fatalf("rows = %+v, notes = %q", rows, notes)
	}
}

// TestEmptyWDC5EveryLayout accepts the empty-file shape for any table's field count and layout: the reader checks
// no record layout when there is no record to read.
func TestEmptyWDC5EveryLayout(t *testing.T) {
	for _, c := range []struct {
		name    string
		fields  int
		record  int
		layout  uint32
		check   uint32 // 0: check c.layout
		table   string
		wantErr bool
	}{
		{"TransportAnimation", transportAnimationFields, 20, transportAnimationLayoutHash, 0, "TransportAnimation.db2", false},
		{"TransportRotation", transportRotationFields, 16, transportRotationLayoutHash, 0, "TransportRotation.db2", false},
		{"Map", 26, 44, mapLayoutHash, 0, "Map.db2", false},
		{"other layout", transportRotationFields, 16, transportRotationLayoutHash + 1, transportRotationLayoutHash, "TransportRotation.db2", true},
	} {
		f, err := writeAndOpen(t, c.name+".db2", emptyWDC5(t, c.fields, c.record, c.layout))
		if err != nil {
			t.Fatalf("%s: an empty table was refused: %v", c.name, err)
		}
		check := c.check
		if check == 0 {
			check = c.layout
		}
		err = f.CheckLayout(c.table, check, c.fields)
		if (err != nil) != c.wantErr {
			t.Fatalf("%s: CheckLayout error = %v, want error %v", c.name, err, c.wantErr)
		}
		rows, _, err := f.Rows()
		if err != nil || len(rows) != 0 {
			t.Fatalf("%s: rows = %+v, err = %v", c.name, rows, err)
		}
	}
}

// TestZeroWidthFieldWithRecordsRefused keeps hostile files refused: a file that does hold a record must still fit
// its columns in that record.
func TestZeroWidthFieldWithRecordsRefused(t *testing.T) {
	m := twoMaps()
	m.fields = mapFields()
	m.fields[0].bitSize = 0 // a zero-width column with records to read
	if _, err := parse(buildMapDB2(t, m)); err == nil {
		t.Fatal("a file with a record and a zero-width column was accepted")
	}
}
