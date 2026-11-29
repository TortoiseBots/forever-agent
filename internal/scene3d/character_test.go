package scene3d

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testDB2Field is one column of a synthetic table: its width in bits. Every column is byte aligned, so the
// tests can write plain uint32 values as the client files' column meta would.
type testDB2Field struct{ bits int }

// testDB2Row is one row: its id, its parent (for tables with a relation column) and one value list per field.
type testDB2Row struct {
	id, parent uint32
	vals       [][]uint32
}

// testDB2Bytes builds a WDC5 file with one section, the ids in the ID list and one parent per row. It is the
// smallest file the db2 reader accepts, which keeps these tests independent of the server's extracted files.
func testDB2Bytes(t *testing.T, layout uint32, fields []testDB2Field, rows []testDB2Row) []byte {
	t.Helper()
	var recordSize, fieldBits int
	offsets := make([]int, len(fields))
	for i, f := range fields {
		if f.bits%32 != 0 || f.bits == 0 {
			t.Fatalf("field %d: %d bits", i, f.bits)
		}
		offsets[i] = fieldBits / 8
		fieldBits += f.bits
	}
	recordSize = fieldBits / 8
	const sectionHeader = 40
	const headerBeforeFields = 136 + 68
	fileOffset := headerBeforeFields + sectionHeader + 4*len(fields)
	parentBytes := 12 + 8*len(rows)

	var b bytes.Buffer
	u32 := func(v uint32) { _ = binary.Write(&b, binary.LittleEndian, v) }
	u16 := func(v uint16) { _ = binary.Write(&b, binary.LittleEndian, v) }
	b.WriteString("WDC5")
	u32(5)
	schema := make([]byte, 128)
	copy(schema, "WOWSTATIC_1_60_1_71139")
	b.Write(schema)
	u32(uint32(len(rows)))
	u32(uint32(len(fields)))
	u32(uint32(recordSize))
	u32(0) // string table
	u32(0x1234)
	u32(layout)
	u32(0)
	u32(0)
	u32(1)
	u16(0x4) // ids in the ID list
	u16(0)
	u32(uint32(len(fields)))
	u32(0) // packed data offset
	u32(1) // parent lookups
	u32(0) // column meta
	u32(0) // common data
	u32(0) // pallet data
	u32(1) // sections
	// section header
	binary.Write(&b, binary.LittleEndian, uint64(0)) // tact id
	u32(uint32(fileOffset))
	u32(uint32(len(rows)))
	u32(0) // string table size
	u32(0) // offset records end
	u32(uint32(4 * len(rows)))
	u32(uint32(parentBytes))
	u32(0)
	u32(0)
	// field structures: 32-bit width as 32 - bits, then the byte offset
	for i, f := range fields {
		u16(uint16(32 - f.bits))
		u16(uint16(offsets[i]))
	}
	if b.Len() != fileOffset {
		t.Fatalf("header is %d bytes, the section offset says %d", b.Len(), fileOffset)
	}
	for _, r := range rows {
		rec := make([]byte, recordSize)
		for i, f := range fields {
			width := f.bits / 32
			var vs []uint32
			if i < len(r.vals) {
				vs = r.vals[i]
			}
			for k := range width {
				var v uint32
				if k < len(vs) {
					v = vs[k]
				}
				binary.LittleEndian.PutUint32(rec[offsets[i]+k*4:], v)
			}
		}
		b.Write(rec)
	}
	for _, r := range rows {
		u32(r.id)
	}
	u32(uint32(len(rows)))
	u32(0)
	u32(0)
	for i, r := range rows {
		u32(r.parent)
		u32(uint32(i))
	}
	return b.Bytes()
}

func writeTestTable(t *testing.T, dir, name string, layout uint32, fields []testDB2Field, rows []testDB2Row) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), testDB2Bytes(t, layout, fields, rows), 0o644); err != nil {
		t.Fatal(err)
	}
}

func scalarFields(n int) []testDB2Field {
	out := make([]testDB2Field, n)
	for i := range out {
		out[i] = testDB2Field{bits: 32}
	}
	return out
}

func TestOpenCharacterCatalogSynthetic(t *testing.T) {
	dir := t.TempDir()
	modelData := testDB2Row{id: 10, vals: withField(miniModelFields, 2, 1000)}
	writeTestTable(t, dir, "CreatureModelData.db2", miniModelLayout, scalarFields(miniModelFields), []testDB2Row{modelData})
	writeTestTable(t, dir, "CreatureDisplayInfo.db2", miniDisplayLayout, scalarFields(miniDisplayFields),
		[]testDB2Row{{id: 20, vals: withField(miniDisplayFields, 1, 10)}})

	display := make([]testDB2Field, charDisplayFields)
	for i := range display {
		display[i] = testDB2Field{bits: 32}
	}
	display[10] = testDB2Field{bits: 64}
	display[11] = testDB2Field{bits: 64}
	display[12] = testDB2Field{bits: 64}
	display[13] = testDB2Field{bits: 192}
	display[14] = testDB2Field{bits: 192}
	display[15] = testDB2Field{bits: 64}
	displayRow := testDB2Row{id: 30}
	displayRow.vals = withField(charDisplayFields, 10, 123)
	displayRow.vals[11] = []uint32{456, 0}
	displayRow.vals[13] = []uint32{3, 0, 1, 0, 0, 0}
	displayRow.vals[15] = []uint32{247, 247}
	writeTestTable(t, dir, "ItemDisplayInfo.db2", charDisplayLayout, display, []testDB2Row{displayRow})

	writeTestTable(t, dir, "ItemAppearance.db2", charAppearLayout, scalarFields(charAppearFields),
		[]testDB2Row{{id: 40, vals: withField(charAppearFields, 1, 30)}})
	regionRow := testDB2Row{id: 50, parent: 30, vals: make([][]uint32, charRegionFields)}
	regionRow.vals[0] = []uint32{3}
	regionRow.vals[1] = []uint32{789}
	writeTestTable(t, dir, "ItemDisplayInfoMaterialRes.db2", charRegionLayout, scalarFields(charRegionFields), []testDB2Row{regionRow})
	writeTestTable(t, dir, "TextureFileData.db2", charTextureLayout, scalarFields(charTextureFields),
		[]testDB2Row{{id: 900, parent: 789}})
	writeTestTable(t, dir, "ComponentTextureFileData.db2", charCompLayout, scalarFields(charCompFields),
		[]testDB2Row{{id: 900, vals: withField(charCompFields, 0, 0)}})
	modelFields := scalarFields(charModelFileFields)
	modelFields[0] = testDB2Field{bits: 192}
	modelRow := testDB2Row{id: 1000, parent: 123}
	modelRow.vals = make([][]uint32, charModelFileFields)
	modelRow.vals[0] = make([]uint32, 6)
	modelRow.vals[1] = []uint32{1000}
	modelRow.vals[4] = []uint32{123}
	writeTestTable(t, dir, "ModelFileData.db2", charModelFileLayout, modelFields, []testDB2Row{modelRow})
	writeTestTable(t, dir, "CharComponentTextureLayouts.db2", charLayoutFields, scalarFields(2),
		[]testDB2Row{{id: 1, vals: [][]uint32{{1024}, {1024}}}})
	sectionRow := testDB2Row{id: 1, parent: 1, vals: make([][]uint32, charSectionFields)}
	for i, v := range []uint32{1, 3, 512, 0, 512, 256, 0} {
		sectionRow.vals[i] = []uint32{v}
	}
	writeTestTable(t, dir, "CharComponentTextureSections.db2", charSectionLayout, scalarFields(charSectionFields), []testDB2Row{sectionRow})

	cat, err := OpenCharacterCatalog(dir)
	if err != nil {
		t.Fatalf("OpenCharacterCatalog: %v", err)
	}
	d, ok := cat.Display(30)
	if !ok {
		t.Fatal("display 30 is not in the catalog")
	}
	if d.GeosetGroup != [6]int32{3, 0, 1, 0, 0, 0} || d.ModelResources != [2]uint32{123, 0} ||
		d.ModelMaterials != [2]uint32{456, 0} {
		t.Errorf("display 30 = %+v", d)
	}
	if id, ok := cat.Appearance(40); !ok || id != 30 || cat.appearTypes[40] != 0 {
		t.Errorf("appearance 40 = %d, %v, type %d", id, ok, cat.appearTypes[40])
	}
	if id, ok := cat.ModelFileID(123); !ok || id != 1000 {
		t.Errorf("model resource 123 = %d, %v", id, ok)
	}
	if id, ok := cat.textureFDID(789, 2, 0, 1); !ok || id != 900 {
		t.Errorf("material 789 = %d, %v", id, ok)
	}
	if l := cat.layouts[1]; l != [2]uint32{1024, 1024} {
		t.Errorf("layout 1 = %v", l)
	}
	if s := cat.sections[1]; len(s) != 1 || s[0] != (characterSection{Type: 3, X: 512, Width: 512, Height: 256}) {
		t.Errorf("layout 1 sections = %+v", s)
	}
}

// withField is a row with one scalar value set.
func withField(fields int, index int, value uint32) [][]uint32 {
	vals := make([][]uint32, fields)
	vals[index] = []uint32{value}
	return vals
}

func TestCharacterTint(t *testing.T) {
	if got := characterTint(0xff808080, 0xff808080); got != [3]float32{1, 1, 1} {
		t.Errorf("same swatch tinted: %v", got)
	}
	got := characterTint(0xff808080, 0xff404040)
	if got[0] > 0.51 || got[0] < 0.49 || got[1] != got[0] || got[2] != got[0] {
		t.Errorf("half swatch = %v, want 0.5 on each channel", got[0])
	}
	if got := characterTint(0, 0xffffffff); got != [3]float32{1, 1, 1} {
		t.Errorf("missing default swatch tinted: %v", got)
	}
}

func TestCharacterDress(t *testing.T) {
	d := newCharacterDress()
	d.set(1, 4)
	d.set(4, 3)
	d.item("chest", characterDisplay{GeosetGroup: [6]int32{0, 0, 1}})
	d.item("feet", characterDisplay{GeosetGroup: [6]int32{3}})
	first := map[uint16]uint16{1: 102, 2: 201, 3: 301}
	keep := d.keep(first)
	for part, want := range map[uint16]bool{
		0: true, 102: false, 104: true, 201: true, 403: true, 401: false,
		503: true, 501: false, 802: false, 1302: true, 1301: false,
		1102: false, 1802: false,
	} {
		if got := keep(part); got != want {
			t.Errorf("part %d kept = %v, want %v", part, got, want)
		}
	}
}

func TestCharacterSkinComposite(t *testing.T) {
	skinColor := color.NRGBA{10, 20, 30, 255}
	itemColor := color.NRGBA{200, 100, 50, 255}
	src := &m2FakeSource{files: map[uint32][]byte{
		1: m2TestBLP(8, 8, skinColor),
		2: m2TestBLP(4, 2, itemColor),
	}}
	cat := &CharacterCatalog{
		layouts:  map[uint32][2]uint32{1: {1024, 1024}},
		sections: map[uint32][]characterSection{1: {{Type: 3, X: 512, Y: 0, Width: 512, Height: 256}}},
	}
	data, err := characterSkinTexturePNG(src, cat, 1, [3]float32{1, 1, 1}, []characterRegionDraw{{Section: 3, FDID: 2}})
	if err != nil {
		t.Fatalf("characterSkinTexturePNG: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != characterTextureSide || img.Bounds().Dy() != characterTextureSide {
		t.Fatalf("composite is %v, want %d square", img.Bounds(), characterTextureSide)
	}
	pixel := func(x, y int) color.NRGBA {
		r, g, b, a := img.At(x, y).RGBA()
		return color.NRGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)}
	}
	if got := pixel(20, 20); got != skinColor {
		t.Errorf("skin pixel = %v, want %v", got, skinColor)
	}
	if got := pixel(300, 20); got != itemColor {
		t.Errorf("item region pixel = %v, want %v", got, itemColor)
	}
}

func TestCharacterHashStable(t *testing.T) {
	a := CharacterSpec{Race: 2, Gender: 0, Items: []CharacterItem{{Slot: "Head", DisplayID: 1}}}
	b := CharacterSpec{Items: []CharacterItem{{Slot: "Head", DisplayID: 1}}, Race: 2}
	ha, err := CharacterHash(a)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := CharacterHash(b)
	if err != nil || ha != hb {
		t.Errorf("hashes %q %q, %v; the field order must not change the file", ha, hb, err)
	}
	if len(ha) != 32 {
		t.Errorf("hash %q is not 32 hex digits", ha)
	}
}

func TestCharacterSlotNames(t *testing.T) {
	for in, want := range map[string]string{
		"Head": "head", "helm": "head", "Shoulders": "shoulder", "chest": "chest",
		"Waist": "waist", "feet": "feet", "Gloves": "hands", "main-hand": "mainhand",
		"off hand": "offhand", "cape": "back", "bogus": "",
	} {
		if got := characterSlot(in); got != want {
			t.Errorf("characterSlot(%q) = %q, want %q", in, got, want)
		}
	}
}

// A syntactically valid spec with an unknown race must fail before any client read.
func TestExportCharacterRefusesUnknownRace(t *testing.T) {
	var spec CharacterSpec
	if err := json.Unmarshal([]byte(`{"race":99,"gender":0}`), &spec); err != nil {
		t.Fatal(err)
	}
	_, err := exportCharacter(&m2FakeSource{}, &CharacterCatalog{}, spec, t.TempDir())
	if err == nil || !contains(err.Error(), "classic base model") {
		t.Errorf("error = %v, want the race refusal", err)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
