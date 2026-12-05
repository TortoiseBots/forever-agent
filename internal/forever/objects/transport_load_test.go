package objects

// Loading the transport tables from the client's files: Forever ships TransportRotation.db2 as a valid WDC5
// table with no records, and that empty file must not keep a lift on its stationary position. The fixtures
// below are written the way the client writes them (WDC5, plain field structures, the transport entry as the
// parent lookup), so the tests cover the reader and the table together.

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The 1.60 client build 70959 layout hashes (DB2Metadata.h TransportAnimationMeta, TransportRotationMeta).
const (
	fixtureAnimationLayoutHash = 0xE622B105
	fixtureRotationLayoutHash  = 0xD92B0C43
)

// animRow is one TransportAnimation record: the point at TimeIndex milliseconds and its sequence id.
type animRow struct {
	pos  [3]float32
	seq  uint8
	time uint32
}

// transportAnimationDB2 writes TransportAnimation.db2 for one game object entry: three plain columns (the
// 3-float point, the sequence byte, the time index) and one parent entry per record naming the entry.
func transportAnimationDB2(t *testing.T, entry uint32, rows []animRow) []byte {
	t.Helper()
	const (
		headerLen = 204
		secLen    = 40
		recordLen = 20 // 12 bytes of point, the sequence byte, the 4-byte time index
	)
	type field struct{ bits, at int }
	fields := []field{{96, 0}, {8, 12}, {32, 13}}
	dataStart := headerLen + secLen + 4*len(fields)
	n := len(rows)
	parents := 12 + 8*n // NumEntries, MinId, MaxId, then {entry, record index} per record

	var b bytes.Buffer
	le := binary.LittleEndian
	u32 := func(v uint32) { _ = binary.Write(&b, le, v) }
	u16 := func(v uint16) { _ = binary.Write(&b, le, v) }
	b.WriteString("WDC5")
	u32(5)
	schema := make([]byte, 128)
	copy(schema, "WOWSTATIC_1_60_1_70959")
	b.Write(schema)
	u32(uint32(n)) // records
	u32(uint32(len(fields)))
	u32(recordLen)
	u32(0)      // string table size
	u32(0x1234) // table hash
	u32(fixtureAnimationLayoutHash)
	u32(0)   // min id
	u32(0)   // max id
	u32(1)   // locale
	u16(0x4) // the ids are in the ID list
	u16(0)   // id index
	u32(uint32(len(fields)))
	u32(0) // packed data offset
	u32(1) // one parent lookup
	u32(0) // column meta
	u32(0) // common data
	u32(0) // pallet data
	u32(1) // one section
	var tact [8]byte
	b.Write(tact[:])
	u32(uint32(dataStart))
	u32(uint32(n))
	u32(0) // section string table
	u32(0) // offset records end
	u32(uint32(4 * n))
	u32(uint32(parents))
	u32(0) // offset map ids
	u32(0) // copy table
	for _, f := range fields {
		_ = binary.Write(&b, le, int16(32-f.bits))
		u16(uint16(f.at))
	}
	for _, r := range rows {
		rec := make([]byte, recordLen)
		for i, v := range r.pos {
			le.PutUint32(rec[4*i:], math.Float32bits(v))
		}
		rec[12] = r.seq
		le.PutUint32(rec[13:], r.time)
		b.Write(rec)
	}
	for i := range n {
		u32(uint32(i + 1))
	}
	u32(uint32(n)) // parent entries
	u32(0)         // MinId
	u32(0)         // MaxId
	for i := range n {
		u32(entry)
		u32(uint32(i))
	}
	return b.Bytes()
}

// emptyTransportRotationDB2 is the file the client ships on Forever: a WDC5 table with 0 records, 0 sections
// and two zeroed field structures, 212 bytes in all.
func emptyTransportRotationDB2(t *testing.T) []byte {
	t.Helper()
	const totalFields = 2
	var b bytes.Buffer
	le := binary.LittleEndian
	u32 := func(v uint32) { _ = binary.Write(&b, le, v) }
	u16 := func(v uint16) { _ = binary.Write(&b, le, v) }
	b.WriteString("WDC5")
	u32(5)
	schema := make([]byte, 128)
	copy(schema, "WOWSTATIC_1_60_1_70959")
	b.Write(schema)
	u32(0) // records
	u32(totalFields)
	u32(16) // record size
	u32(0)  // string table size
	u32(0x1234)
	u32(fixtureRotationLayoutHash)
	u32(0) // min id
	u32(0) // max id
	u32(1) // locale
	u16(0x4)
	u16(0) // id index
	u32(totalFields)
	u32(0) // packed data offset
	u32(0) // parent lookups
	u32(0) // column meta
	u32(0) // common data
	u32(0) // pallet data
	u32(0) // sections
	for range totalFields {
		_ = binary.Write(&b, le, int16(32)) // a zero-width column
		u16(16)                             // past the 16-byte record
	}
	if b.Len() != 212 {
		t.Fatalf("the fixture is %d bytes, want 212", b.Len())
	}
	return b.Bytes()
}

func writeDB2Fixture(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestEmptyRotationTableKeepsElevatorMoving loads the real shape from disk: TransportAnimation.db2 with an
// entry's nodes and the empty TransportRotation.db2 Forever ships. The table must build, hold no rotations,
// and the lift's position must follow the nodes over time.
func TestEmptyRotationTableKeepsElevatorMoving(t *testing.T) {
	now := time.Unix(1700000000, 0)
	dir := t.TempDir()
	writeDB2Fixture(t, filepath.Join(dir, "TransportAnimation.db2"), transportAnimationDB2(t, 9001, []animRow{
		{pos: [3]float32{0, 0, 0}, time: 0},
		{pos: [3]float32{0, 10, 0}, time: 2000},
	}))
	writeDB2Fixture(t, filepath.Join(dir, "TransportRotation.db2"), emptyTransportRotationDB2(t))

	tbl, err := LoadTransportTable(dir)
	if err != nil {
		t.Fatalf("an empty TransportRotation.db2 stopped the table: %v", err)
	}
	a := tbl.Get(9001)
	if a == nil {
		t.Fatal("no animation for entry 9001")
	}
	if len(a.Nodes) != 2 || a.Period != 2000 || len(a.Rotations) != 0 {
		t.Fatalf("animation: %d nodes, period %d, %d rotations", len(a.Nodes), a.Period, len(a.Rotations))
	}
	progress := float32(0)
	st := freeRunState(a, progress)
	st.anchorCreate(now)
	x0, y0, z0, ok := st.PositionAt(now)
	if !ok || !near(x0, 100) || !near(y0, 200) || !near(z0, 30) {
		t.Fatalf("at create: %.2f %.2f %.2f (ok %v)", x0, y0, z0, ok)
	}
	x1, y1, z1, ok := st.PositionAt(now.Add(time.Second))
	if !ok || !near(x1, 100) || !near(y1, 205) || !near(z1, 30) {
		t.Fatalf("one second later: %.2f %.2f %.2f (ok %v)", x1, y1, z1, ok)
	}
}

// TestMissingRotationTableKeepsElevatorMoving: the rotation file is optional, so a folder without it loads too.
func TestMissingRotationTableKeepsElevatorMoving(t *testing.T) {
	now := time.Unix(1700000000, 0)
	dir := t.TempDir()
	writeDB2Fixture(t, filepath.Join(dir, "TransportAnimation.db2"), transportAnimationDB2(t, 9001, []animRow{
		{pos: [3]float32{0, 0, 0}, time: 0},
		{pos: [3]float32{0, 10, 0}, time: 2000},
	}))
	tbl, err := LoadTransportTable(dir)
	if err != nil {
		t.Fatalf("a missing TransportRotation.db2 stopped the table: %v", err)
	}
	a := tbl.Get(9001)
	if a == nil || len(a.Nodes) != 2 || len(a.Rotations) != 0 {
		t.Fatalf("animation: %+v", a)
	}
	progress := float32(0)
	st := freeRunState(a, progress)
	st.anchorCreate(now)
	if x, y, z, ok := st.PositionAt(now.Add(500 * time.Millisecond)); !ok || !near(x, 100) || !near(y, 202.5) || !near(z, 30) {
		t.Fatalf("500 ms later: %.2f %.2f %.2f (ok %v)", x, y, z, ok)
	}
}

// TestMissingAnimationTableStillFails: only the animation file is required; its absence keeps the caller's
// log line and the stationary position.
func TestMissingAnimationTableStillFails(t *testing.T) {
	if _, err := LoadTransportTable(t.TempDir()); err == nil {
		t.Fatal("a folder without TransportAnimation.db2 was accepted")
	}
}
