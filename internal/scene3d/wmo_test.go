package scene3d

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/casc"
)

// wmoFixture is the read side of a client install: synthetic files by FileDataID.
type wmoFixture map[uint32][]byte

func (f wmoFixture) ReadFileDataID(id uint32) ([]byte, error) {
	if b, ok := f[id]; ok {
		return b, nil
	}
	return nil, casc.ErrNotFound
}

func wmoChunk(id string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	copy(b, []byte{id[3], id[2], id[1], id[0]})
	binary.LittleEndian.PutUint32(b[4:], uint32(len(payload)))
	copy(b[8:], payload)
	return b
}

func wmoChunks(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func putU32(b []byte, o int, v uint32) { binary.LittleEndian.PutUint32(b[o:], v) }

const (
	testWMORoot   = 42
	testWMOGroup  = 43
	testWMOTex    = 44
	testWMODoodad = 45
)

// wmoTestRoot builds a one-group WMO root with one material, one texture FileDataID and one default-set doodad.
func wmoTestRoot() []byte {
	mohd := make([]byte, 64)
	putU32(mohd, 0, 1)  // nTextures
	putU32(mohd, 4, 1)  // nGroups
	putU32(mohd, 16, 1) // nDoodadNames
	putU32(mohd, 20, 1) // nDoodadDefs
	putU32(mohd, 24, 1) // nDoodadSets
	putU32(mohd, 32, 7) // wmoID

	momt := make([]byte, 64)
	putU32(momt, 0, 0x4) // F_UNCULLED
	putU32(momt, 12, testWMOTex)
	copy(momt[28:32], []byte{0x30, 0x20, 0x10, 0xff})
	gfid := make([]byte, 4)
	putU32(gfid, 0, testWMOGroup)
	mods := make([]byte, 32)
	copy(mods, "Set_$DefaultGlobal")
	putU32(mods, 20, 0) // start
	putU32(mods, 24, 1) // count
	modd := make([]byte, 40)
	putU32(modd, 0, 0) // name 0
	putF32(modd, 4, 1)
	putF32(modd, 8, 2)
	putF32(modd, 12, 3)
	putF32(modd, 16, 0)
	putF32(modd, 20, 0.6)
	putF32(modd, 24, 0.8)
	putF32(modd, 28, 0)
	putF32(modd, 32, 2)
	modi := make([]byte, 4)
	putU32(modi, 0, testWMODoodad)
	ver := make([]byte, 4)
	putU32(ver, 0, 17)
	return wmoChunks(
		wmoChunk("MVER", ver),
		wmoChunk("MOHD", mohd),
		wmoChunk("MOMT", momt),
		wmoChunk("GFID", gfid),
		wmoChunk("MODS", mods),
		wmoChunk("MODD", modd),
		wmoChunk("MODI", modi),
	)
}

// wmoTestGroup builds one MOGP group with three vertices and two triangles: one render face and one collision face in
// the same batch. Vertex colours are BGRA, as the client stores them.
func wmoTestGroup() []byte {
	hdr := make([]byte, 68)
	putU32(hdr, 8, 0x2000) // SMOGroup::INTERIOR
	movt := make([]byte, 36)
	for i, v := range [][3]float32{{1, 2, 3}, {4, 5, 6}, {7, 9, 9}} {
		putF32(movt, i*12, v[0])
		putF32(movt, i*12+4, v[1])
		putF32(movt, i*12+8, v[2])
	}
	monr := make([]byte, 36)
	for i := range 3 {
		putF32(monr, i*12+8, 1)
	}
	motv := make([]byte, 24)
	for i, uv := range [][2]float32{{0.1, 0.2}, {0.3, 0.4}, {0.5, 0.6}} {
		putF32(motv, i*8, uv[0])
		putF32(motv, i*8+4, uv[1])
	}
	mocv := []byte{
		10, 20, 30, 200,
		40, 50, 60, 210,
		70, 80, 90, 220,
	}
	movi := make([]byte, 12)
	for i, v := range []uint16{0, 1, 2, 0, 2, 1} {
		binary.LittleEndian.PutUint16(movi[i*2:], v)
	}
	mopy := []byte{
		0x20, 0, // render
		0x08, 0xff, // collision only
	}
	moba := make([]byte, 24)
	putU32(moba, 12, 0)                         // startIndex
	binary.LittleEndian.PutUint16(moba[16:], 6) // count
	moba[23] = 0                                // material
	ver := make([]byte, 4)
	putU32(ver, 0, 17)
	return wmoChunks(
		wmoChunk("MVER", ver),
		wmoChunk("MOGP", wmoChunks(hdr,
			wmoChunk("MOVT", movt),
			wmoChunk("MONR", monr),
			wmoChunk("MOTV", motv),
			wmoChunk("MOCV", mocv),
			wmoChunk("MOVI", movi),
			wmoChunk("MOPY", mopy),
			wmoChunk("MOBA", moba),
		)),
	)
}

// wmoTestCeilingGroup builds one group with a floor triangle and a ceiling triangle, both renderable material 0.
func wmoTestCeilingGroup() []byte {
	hdr := make([]byte, 68)
	putU32(hdr, 8, 0x2000) // interior
	verts := [][3]float32{
		{0, 0, 0}, {10, 0, 0}, {0, 10, 0}, // local z=0, winding up in scene
		{0, 0, 20}, {0, 10, 20}, {10, 0, 20}, // local z=20, winding down in scene
	}
	movt := make([]byte, len(verts)*12)
	for i, v := range verts {
		putF32(movt, i*12, v[0])
		putF32(movt, i*12+4, v[1])
		putF32(movt, i*12+8, v[2])
	}
	monr := make([]byte, len(verts)*12)
	for i := range verts {
		putF32(monr, i*12+8, 1)
	}
	motv := make([]byte, len(verts)*8)
	mocv := make([]byte, len(verts)*4)
	for i := range verts {
		for k := range 4 {
			mocv[i*4+k] = 255
		}
	}
	movi := make([]byte, 12)
	for i, v := range []uint16{0, 1, 2, 3, 4, 5} {
		binary.LittleEndian.PutUint16(movi[i*2:], v)
	}
	mopy := []byte{0x20, 0, 0x20, 0}
	moba := make([]byte, 24)
	putU32(moba, 12, 0)
	binary.LittleEndian.PutUint16(moba[16:], 6)
	moba[23] = 0
	ver := make([]byte, 4)
	putU32(ver, 0, 17)
	return wmoChunks(
		wmoChunk("MVER", ver),
		wmoChunk("MOGP", wmoChunks(hdr,
			wmoChunk("MOVT", movt),
			wmoChunk("MONR", monr),
			wmoChunk("MOTV", motv),
			wmoChunk("MOCV", mocv),
			wmoChunk("MOVI", movi),
			wmoChunk("MOPY", mopy),
			wmoChunk("MOBA", moba),
		)),
	)
}

// wmoTestBLP builds a raw-BGRA BLP2 (encoding 3), which the decoder reads without a palette.
func wmoTestBLP(w, h int, pixel []byte) []byte {
	b := make([]byte, 148+1024+len(pixel))
	copy(b, "BLP2")
	putU32(b, 4, 1)
	b[8] = 3 // raw BGRA
	b[9] = 8
	putU32(b, 12, uint32(w))
	putU32(b, 16, uint32(h))
	putU32(b, 20, 148+1024)
	putU32(b, 84, uint32(len(pixel)))
	copy(b[148+1024:], pixel)
	return b
}

func wmoTestFiles() wmoFixture {
	return wmoFixture{
		testWMORoot:  wmoTestRoot(),
		testWMOGroup: wmoTestGroup(),
		testWMOTex: wmoTestBLP(2, 2, []byte{
			1, 2, 3, 255, 4, 5, 6, 255,
			7, 8, 9, 255, 10, 11, 12, 255,
		}),
	}
}

// wmoTestDoc mirrors the glTF JSON members the WMO tests read.
type wmoTestDoc struct {
	Scenes []struct {
		Nodes  []int           `json:"nodes"`
		Extras *wmoSceneExtras `json:"extras"`
	} `json:"scenes"`
	Nodes []struct {
		Extras *wmoGroupExtras `json:"extras"`
	} `json:"nodes"`
	Meshes []struct {
		Primitives []struct {
			Attributes map[string]int      `json:"attributes"`
			Indices    int                 `json:"indices"`
			Mode       int                 `json:"mode"`
			Extras     *wmoPrimitiveExtras `json:"extras"`
		} `json:"primitives"`
	} `json:"meshes"`
	Accessors []struct {
		BufferView    int  `json:"bufferView"`
		ComponentType int  `json:"componentType"`
		Count         int  `json:"count"`
		Normalized    bool `json:"normalized"`
	} `json:"accessors"`
	BufferViews []struct {
		ByteOffset int `json:"byteOffset"`
		ByteLength int `json:"byteLength"`
	} `json:"bufferViews"`
	Materials []struct {
		DoubleSided          bool `json:"doubleSided"`
		PBRMetallicRoughness struct {
			BaseColorFactor  []float64 `json:"baseColorFactor"`
			BaseColorTexture *struct {
				Index int `json:"index"`
			} `json:"baseColorTexture"`
		} `json:"pbrMetallicRoughness"`
	} `json:"materials"`
	Images []struct {
		BufferView int `json:"bufferView"`
	} `json:"images"`
}

// readGLB splits a GLB into its document and binary chunk, checking the framing.
func readGLB(t *testing.T, path string) (wmoTestDoc, []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 20 || string(data[:4]) != "glTF" {
		t.Fatalf("%s: not a GLB (%d bytes)", path, len(data))
	}
	le := binary.LittleEndian
	if v := le.Uint32(data[4:]); v != 2 {
		t.Fatalf("%s: GLB version %d", path, v)
	}
	if n := int(le.Uint32(data[8:])); n != len(data) {
		t.Fatalf("%s: header says %d bytes, file has %d", path, n, len(data))
	}
	at := 12
	if int(le.Uint32(data[at:]))+at+8 > len(data) || le.Uint32(data[at+4:]) != 0x4e4f534a {
		t.Fatalf("%s: no JSON chunk", path)
	}
	jlen := int(le.Uint32(data[at:]))
	j := data[at+8 : at+8+jlen]
	at += 8 + jlen
	var doc wmoTestDoc
	if err := json.Unmarshal(bytes.TrimRight(j, " "), &doc); err != nil {
		t.Fatalf("%s: JSON: %v", path, err)
	}
	var bin []byte
	if at < len(data) {
		if le.Uint32(data[at+4:]) != 0x004e4942 {
			t.Fatalf("%s: second chunk is not BIN", path)
		}
		bin = data[at+8 : at+8+int(le.Uint32(data[at:]))]
	}
	return doc, bin
}

func accessorBytes(t *testing.T, doc wmoTestDoc, bin []byte, index int) []byte {
	t.Helper()
	if index < 0 || index >= len(doc.Accessors) {
		t.Fatalf("accessor %d of %d", index, len(doc.Accessors))
	}
	return viewBytes(t, doc, bin, doc.Accessors[index].BufferView)
}

func viewBytes(t *testing.T, doc wmoTestDoc, bin []byte, index int) []byte {
	t.Helper()
	if index < 0 || index >= len(doc.BufferViews) {
		t.Fatalf("bufferView %d of %d", index, len(doc.BufferViews))
	}
	v := doc.BufferViews[index]
	if v.ByteOffset+v.ByteLength > len(bin) {
		t.Fatalf("bufferView %d runs past the %d-byte BIN chunk", index, len(bin))
	}
	return bin[v.ByteOffset : v.ByteOffset+v.ByteLength]
}

func TestExportWMO(t *testing.T) {
	dir := t.TempDir()
	placements, err := exportWMO(wmoTestFiles(), testWMORoot, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(placements) != 1 {
		t.Fatalf("%d doodad placements, want 1", len(placements))
	}
	p := placements[0]
	if p.Kind != "m2" || p.FDID != testWMODoodad {
		t.Errorf("placement %+v, want m2/%d", p, testWMODoodad)
	}
	if p.Pos != [3]float32{-1, 3, 2} {
		t.Errorf("doodad pos %v, want (-1, 3, 2) from local (1, 2, 3)", p.Pos)
	}
	for i, want := range []float64{0, 0.8, 0.6, 0} {
		if math.Abs(float64(p.Rot[i])-want) > 1e-6 {
			t.Errorf("doodad rot %v, want (0, 0.8, 0.6, 0) from local (0, 0.6, 0.8, 0)", p.Rot)
			break
		}
	}
	if p.Scale != 2 {
		t.Errorf("doodad scale %v, want 2", p.Scale)
	}

	doc, bin := readGLB(t, filepath.Join(dir, "wmo", "42.glb"))
	if len(doc.Meshes) != 1 || len(doc.Meshes[0].Primitives) != 1 {
		t.Fatalf("meshes %d, primitives %d; want 1 and 1", len(doc.Meshes), len(doc.Meshes[0].Primitives))
	}
	if len(doc.Nodes) != 1 || len(doc.Scenes[0].Nodes) != 1 {
		t.Fatalf("nodes %d, scene nodes %v; want one group node", len(doc.Nodes), doc.Scenes[0].Nodes)
	}
	if ex := doc.Scenes[0].Extras; ex == nil || ex.WMO != testWMORoot {
		t.Errorf("scene extras %+v, want the root FileDataID and frame", ex)
	}
	ex := doc.Nodes[0].Extras
	if ex == nil || ex.Group != 0 || !ex.Interior || ex.Flags != 0x2000 {
		t.Fatalf("group extras %+v, want group 0, interior, flags 0x2000", ex)
	}
	if ex.Min != [3]float64{-7, 3, 2} || ex.Max != [3]float64{-1, 9, 9} {
		t.Errorf("group bounds %v..%v, want -7,3,2..-1,9,9", ex.Min, ex.Max)
	}
	prim := doc.Meshes[0].Primitives[0]
	if prim.Mode != 4 {
		t.Errorf("primitive mode %d, want triangles", prim.Mode)
	}
	if pex := prim.Extras; pex == nil || pex.Group != 0 || pex.Material != 0 || pex.Ceiling {
		t.Errorf("primitive extras %+v, want a non-ceiling material 0 of group 0", pex)
	}
	if got := doc.Accessors[prim.Indices].Count; got != 3 {
		t.Errorf("indices %d, want 3: the collision face was not skipped", got)
	}
	idx := accessorBytes(t, doc, bin, prim.Indices)
	for i, want := range []uint32{0, 1, 2} {
		var got uint32
		if doc.Accessors[prim.Indices].ComponentType == 5123 {
			got = uint32(binary.LittleEndian.Uint16(idx[i*2:]))
		} else {
			got = binary.LittleEndian.Uint32(idx[i*4:])
		}
		if got != want {
			t.Errorf("index[%d] = %d, want %d", i, got, want)
		}
	}
	pos := accessorBytes(t, doc, bin, prim.Attributes["POSITION"])
	wantPos := [][3]float32{{-1, 3, 2}, {-4, 6, 5}, {-7, 9, 9}}
	for i, want := range wantPos {
		for k := range 3 {
			got := math.Float32frombits(binary.LittleEndian.Uint32(pos[(i*3+k)*4:]))
			if got != want[k] {
				t.Errorf("position[%d][%d] = %v, want %v", i, k, got, want[k])
			}
		}
	}
	nrm := accessorBytes(t, doc, bin, prim.Attributes["NORMAL"])
	for i := range 3 {
		got := math.Float32frombits(binary.LittleEndian.Uint32(nrm[(i*3+1)*4:]))
		if got != 1 {
			t.Errorf("normal[%d].y = %v, want 1", i, got)
		}
	}
	uv := accessorBytes(t, doc, bin, prim.Attributes["TEXCOORD_0"])
	if got := math.Float32frombits(binary.LittleEndian.Uint32(uv[4:])); got != 0.2 {
		t.Errorf("uv[0].v = %v, want 0.2", got)
	}
	col := accessorBytes(t, doc, bin, prim.Attributes["COLOR_0"])
	wantCol := []float32{30, 20, 10, 200, 60, 50, 40, 210, 90, 80, 70, 220}
	for i, want := range wantCol {
		got := math.Float32frombits(binary.LittleEndian.Uint32(col[i*4:])) * 255
		if math.Abs(float64(got-want)) > 0.01 {
			t.Errorf("colour[%d] = %v, want %v (BGRA source)", i, got, want)
		}
	}
	if len(doc.Materials) != 1 {
		t.Fatalf("%d materials, want 1", len(doc.Materials))
	}
	if !doc.Materials[0].DoubleSided {
		t.Errorf("F_UNCULLED did not make the material double-sided")
	}
	if doc.Materials[0].PBRMetallicRoughness.BaseColorTexture == nil {
		t.Fatalf("material has no base colour texture")
	}
	if doc.Materials[0].PBRMetallicRoughness.BaseColorFactor != nil {
		t.Errorf("a textured material also got a diffuse factor %v", doc.Materials[0].PBRMetallicRoughness.BaseColorFactor)
	}
	if len(doc.Images) != 1 {
		t.Fatalf("%d images, want 1", len(doc.Images))
	}
	pngData := viewBytes(t, doc, bin, doc.Images[0].BufferView)
	img, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		t.Fatalf("embedded texture: %v", err)
	}
	if img.Bounds().Dx() != 2 || img.Bounds().Dy() != 2 {
		t.Errorf("embedded texture is %v, want 2x2", img.Bounds())
	}
}

func TestExportWMOMissingTextureUsesDiffuse(t *testing.T) {
	files := wmoTestFiles()
	delete(files, testWMOTex)
	dir := t.TempDir()
	if _, err := exportWMO(files, testWMORoot, dir); err != nil {
		t.Fatal(err)
	}
	doc, _ := readGLB(t, filepath.Join(dir, "wmo", "42.glb"))
	if len(doc.Images) != 0 {
		t.Fatalf("%d images from an install without the texture", len(doc.Images))
	}
	pbr := doc.Materials[0].PBRMetallicRoughness
	if pbr.BaseColorTexture != nil {
		t.Fatalf("material kept a texture reference")
	}
	want := [4]float64{16.0 / 255, 32.0 / 255, 48.0 / 255, 1}
	if pbr.BaseColorFactor == nil {
		t.Fatalf("material has no diffuse fallback")
	}
	for i, w := range want {
		if math.Abs(pbr.BaseColorFactor[i]-w) > 1e-9 {
			t.Errorf("base colour factor %v, want %v (BGRA diffuse 30 20 10 ff)", pbr.BaseColorFactor, want)
			break
		}
	}
}

func TestExportWMOLeavesExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wmo", "42.glb")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	placements, err := exportWMO(wmoTestFiles(), testWMORoot, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(placements) != 1 {
		t.Errorf("%d placements from an existing output, want 1", len(placements))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep" {
		t.Errorf("existing GLB was overwritten (%d bytes)", len(data))
	}
}

func TestExportWMOMissingRoot(t *testing.T) {
	if _, err := exportWMO(wmoTestFiles(), 999, t.TempDir()); err == nil {
		t.Fatal("a missing root exported without error")
	}
}

func TestWMOCeiling(t *testing.T) {
	// Scene frame: x east, y up, z south. A triangle whose winding gives a downward geometric normal is a ceiling.
	pos := []float32{
		0, 0, 0, 10, 0, 0, 0, 0, 10, // clockwise seen from +y: normal (0,-100,0)
		0, 0, 0, 0, 0, 10, 10, 0, 0, // counter-clockwise seen from +y: normal (0,100,0)
		0, 0, 0, 10, 0, 0, 0, 10, 0, // vertical: normal (0,0,-100)
	}
	for i, want := range []bool{true, false, false} {
		got := wmoCeiling(pos, wmoTri{a: uint32(i * 3), b: uint32(i*3 + 1), c: uint32(i*3 + 2)})
		if got != want {
			t.Errorf("triangle %d ceiling=%v, want %v", i, got, want)
		}
	}
}

func TestExportWMOSplitsCeilings(t *testing.T) {
	files := wmoTestFiles()
	files[testWMOGroup] = wmoTestCeilingGroup()
	dir := t.TempDir()
	if _, err := exportWMO(files, testWMORoot, dir); err != nil {
		t.Fatal(err)
	}
	doc, _ := readGLB(t, filepath.Join(dir, "wmo", "42.glb"))
	if len(doc.Meshes) != 1 || len(doc.Meshes[0].Primitives) != 2 {
		t.Fatalf("%d meshes, %d primitives; want one group with a floor and a ceiling primitive",
			len(doc.Meshes), len(doc.Meshes[0].Primitives))
	}
	floor, ceiling := doc.Meshes[0].Primitives[0], doc.Meshes[0].Primitives[1]
	if floor.Extras == nil || floor.Extras.Ceiling {
		t.Errorf("first primitive extras %+v, want a non-ceiling floor", floor.Extras)
	}
	if ceiling.Extras == nil || !ceiling.Extras.Ceiling {
		t.Errorf("second primitive extras %+v, want a ceiling", ceiling.Extras)
	}
	if n := doc.Accessors[ceiling.Indices].Count; n != 3 {
		t.Errorf("ceiling primitive has %d indices, want 3", n)
	}
	if ex := doc.Nodes[0].Extras; ex == nil || ex.Min != [3]float64{-10, 0, 0} || ex.Max != [3]float64{0, 20, 10} {
		t.Errorf("group bounds %+v, want -10,0,0..0,20,10", ex)
	}
}

func TestWMOTextureMax(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1024, 2))
	got := shrink(src, maxTexture)
	if got.Bounds().Dx() != maxTexture || got.Bounds().Dy() != 1 {
		t.Fatalf("1024x2 became %v, want %dx1", got.Bounds(), maxTexture)
	}
}

// TestExportWMOFromClient is the client-gated check: TURTLE_CASC_INSTALL is the install holding .build.info and
// TURTLE_WMO_FDIDS a comma-separated list of root WMO FileDataIDs (a dungeon root and an outdoor building WMO are the
// interesting pair). It writes into a temporary folder and never into the repository.
func TestExportWMOFromClient(t *testing.T) {
	install, list := os.Getenv("TURTLE_CASC_INSTALL"), os.Getenv("TURTLE_WMO_FDIDS")
	if install == "" || list == "" {
		t.Skip("set TURTLE_CASC_INSTALL and TURTLE_WMO_FDIDS to export real WMO files")
	}
	st, err := casc.Open(install, "wowf")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	textures, ceilingsTotal := 0, 0
	for _, s := range strings.Split(list, ",") {
		id, err := strconv.ParseUint(strings.TrimSpace(s), 10, 32)
		if err != nil {
			t.Fatalf("TURTLE_WMO_FDIDS %q: %v", s, err)
		}
		placements, err := ExportWMO(st, uint32(id), dir)
		if err != nil {
			t.Fatalf("WMO %d: %v", id, err)
		}
		path := filepath.Join(dir, "wmo", strconv.FormatUint(id, 10)+".glb")
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		doc, bin := readGLB(t, path)
		triangles, ceilings, interior := 0, 0, 0
		for _, mesh := range doc.Meshes {
			for _, prim := range mesh.Primitives {
				n := doc.Accessors[prim.Indices].Count / 3
				triangles += n
				if prim.Extras != nil && prim.Extras.Ceiling {
					ceilings += n
				}
			}
		}
		for _, node := range doc.Nodes {
			if node.Extras != nil && node.Extras.Interior {
				interior++
			}
		}
		textures += len(doc.Images)
		ceilingsTotal += ceilings
		t.Logf("WMO %d: %d bytes (%d-byte BIN), %d triangles (%d ceiling), %d groups (%d interior), %d materials, %d textures, %d doodads",
			id, info.Size(), len(bin), triangles, ceilings, len(doc.Meshes), interior, len(doc.Materials), len(doc.Images), len(placements))
		if triangles == 0 {
			t.Errorf("WMO %d has no renderable triangle", id)
		}
		if len(doc.Nodes) == 0 || len(doc.Nodes) != len(doc.Meshes) || len(doc.Scenes[0].Nodes) != len(doc.Nodes) {
			t.Errorf("WMO %d: %d nodes, %d meshes, scene %v", id, len(doc.Nodes), len(doc.Meshes), doc.Scenes[0].Nodes)
		}
	}
	// A streamed install holds only the files it has downloaded, so a missing texture is data, not a bug; an
	// export with no ceiling face at all would mean the cut-away classification broke.
	if ceilingsTotal == 0 {
		t.Errorf("none of the WMOs has a ceiling triangle")
	}
	t.Logf("%d textures embedded in all", textures)
}
