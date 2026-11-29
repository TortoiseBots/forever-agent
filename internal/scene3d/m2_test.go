package scene3d

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// m2FakeSource is the client storage a test exports from: FileDataIDs to their bytes.
type m2FakeSource struct {
	files map[uint32][]byte
	reads int
}

func (s *m2FakeSource) ReadFileDataID(id uint32) ([]byte, error) {
	s.reads++
	if b, ok := s.files[id]; ok {
		return b, nil
	}
	return nil, fmt.Errorf("fake: FileDataID %d is not installed", id)
}

type m2TestVertex struct {
	pos, normal [3]float32
	uv          [2]float32
}

type m2TestSection struct {
	level                 uint16
	vertexStart, verts    uint16
	indexStart, indexSize uint16
}

type m2TestBatch struct {
	section, material uint16
	textureCount      uint16
	textureCombo      uint16
}

// m2TestMD20 builds the legacy model body of an M2 container: a header, the vertex array and the texture, material
// and texture-lookup arrays.
func m2TestMD20(verts []m2TestVertex, texTypes []uint32, mats [][2]uint16, lookup []uint16) []byte {
	le := binary.LittleEndian
	b := make([]byte, m2HeaderSize)
	copy(b, "MD20")
	le.PutUint32(b[4:], 272)
	if len(verts) > 0 {
		le.PutUint32(b[m2OffVertexCount:], uint32(len(verts)))
		le.PutUint32(b[m2OffVertices:], uint32(len(b)))
		for _, v := range verts {
			rec := make([]byte, m2VertexSize)
			for i := range 3 {
				le.PutUint32(rec[i*4:], math.Float32bits(v.pos[i]))
				le.PutUint32(rec[20+i*4:], math.Float32bits(v.normal[i]))
			}
			le.PutUint32(rec[32:], math.Float32bits(v.uv[0]))
			le.PutUint32(rec[36:], math.Float32bits(v.uv[1]))
			b = append(b, rec...)
		}
	}
	if len(texTypes) > 0 {
		le.PutUint32(b[m2OffTextureCount:], uint32(len(texTypes)))
		le.PutUint32(b[m2OffTextures:], uint32(len(b)))
		for _, typ := range texTypes {
			rec := make([]byte, m2TextureSize)
			le.PutUint32(rec, typ)
			b = append(b, rec...)
		}
	}
	if len(mats) > 0 {
		le.PutUint32(b[m2OffMaterialCount:], uint32(len(mats)))
		le.PutUint32(b[m2OffMaterials:], uint32(len(b)))
		for _, m := range mats {
			rec := make([]byte, m2MaterialSize)
			le.PutUint16(rec, m[0])
			le.PutUint16(rec[2:], m[1])
			b = append(b, rec...)
		}
	}
	if len(lookup) > 0 {
		le.PutUint32(b[m2OffTexLookupLen:], uint32(len(lookup)))
		le.PutUint32(b[m2OffTexLookup:], uint32(len(b)))
		for _, v := range lookup {
			b = binary.LittleEndian.AppendUint16(b, v)
		}
	}
	return b
}

// m2TestSkin builds a SKIN file of the given lookup, index list, sections and batches (no bones, LOD 0 only).
func m2TestSkin(lookup []uint16, indices []uint16, sections []m2TestSection, batches []m2TestBatch) []byte {
	le := binary.LittleEndian
	b := make([]byte, m2SkinHeaderSize)
	copy(b, "SKIN")
	array := func(field, count int) {
		le.PutUint32(b[field:], uint32(count))
		le.PutUint32(b[field+4:], uint32(len(b)))
	}
	array(4, len(lookup))
	for _, v := range lookup {
		b = binary.LittleEndian.AppendUint16(b, v)
	}
	array(12, len(indices))
	for _, v := range indices {
		b = binary.LittleEndian.AppendUint16(b, v)
	}
	array(28, len(sections))
	for _, s := range sections {
		rec := make([]byte, m2SkinSectionSize)
		le.PutUint16(rec[2:], s.level)
		le.PutUint16(rec[4:], s.vertexStart)
		le.PutUint16(rec[6:], s.verts)
		le.PutUint16(rec[8:], s.indexStart)
		le.PutUint16(rec[10:], s.indexSize)
		b = append(b, rec...)
	}
	array(36, len(batches))
	for _, bt := range batches {
		rec := make([]byte, m2SkinBatchSize)
		le.PutUint16(rec[4:], bt.section)
		le.PutUint16(rec[10:], bt.material)
		le.PutUint16(rec[14:], bt.textureCount)
		le.PutUint16(rec[16:], bt.textureCombo)
		b = append(b, rec...)
	}
	return b
}

// m2TestContainer wraps an MD20 body in the MD21 chunk and appends the SFID and TXID chunks, as the client writes it.
func m2TestContainer(md20, skin []byte, textures []uint32) []byte {
	var b []byte
	chunk := func(magic string, body []byte) {
		head := make([]byte, 8)
		copy(head, magic)
		binary.LittleEndian.PutUint32(head[4:], uint32(len(body)))
		b = append(b, head...)
		b = append(b, body...)
	}
	chunk("MD21", md20)
	if skin != nil {
		fs := make([]byte, 4)
		binary.LittleEndian.PutUint32(fs, 200)
		chunk("SFID", fs)
	}
	if textures != nil {
		tb := make([]byte, 4*len(textures))
		for i, id := range textures {
			binary.LittleEndian.PutUint32(tb[i*4:], id)
		}
		chunk("TXID", tb)
	}
	return b
}

// m2TestModel is one exportable model: 100 is the model, 200 its skin, and the texture FileDataIDs follow.
func m2TestModel(verts []m2TestVertex, texTypes []uint32, mats [][2]uint16, lookup []uint16, skin []byte, texFDIDs []uint32) []byte {
	return m2TestContainer(m2TestMD20(verts, texTypes, mats, lookup), skin, texFDIDs)
}

// m2TestBLP builds a palettized BLP2 of one mip: every pixel is the given colour.
func m2TestBLP(w, h int, c color.NRGBA) []byte {
	const header = 148 + 1024
	b := make([]byte, header)
	copy(b, "BLP2")
	le := binary.LittleEndian
	le.PutUint32(b[4:], 1)
	b[8], b[9], b[10] = 1, 8, 0
	le.PutUint32(b[12:], uint32(w))
	le.PutUint32(b[16:], uint32(h))
	le.PutUint32(b[20:], header)
	b[148+4], b[148+5], b[148+6], b[148+7] = c.B, c.G, c.R, c.A
	n := w * h
	px := make([]byte, 2*n)
	for i := range n {
		px[i] = 1
		px[n+i] = 255
	}
	le.PutUint32(b[84:], uint32(len(px)))
	return append(b, px...)
}

// m2TestQuad is four vertices of a quad in M2 space (x right, y forward, z up), normal up, identity UVs.
func m2TestQuad() []m2TestVertex {
	return []m2TestVertex{
		{pos: [3]float32{-1, -1, 0}, normal: [3]float32{0, 0, 1}, uv: [2]float32{0, 0}},
		{pos: [3]float32{1, -1, 0}, normal: [3]float32{0, 0, 1}, uv: [2]float32{1, 0}},
		{pos: [3]float32{1, 1, 0}, normal: [3]float32{0, 0, 1}, uv: [2]float32{1, 1}},
		{pos: [3]float32{-1, 1, 0}, normal: [3]float32{0, 0, 1}, uv: [2]float32{0, 1}},
	}
}

// m2TestDoc mirrors the glTF JSON members the M2 tests read.
type m2TestDoc struct {
	Buffers     []m2TestBuffer     `json:"buffers"`
	BufferViews []m2TestBufferView `json:"bufferViews"`
	Accessors   []m2TestAccessor   `json:"accessors"`
	Meshes      []m2TestMesh       `json:"meshes"`
	Nodes       []any              `json:"nodes"`
	Scenes      []any              `json:"scenes"`
	Materials   []m2TestMaterial   `json:"materials"`
	Textures    []m2TestTexture    `json:"textures"`
	Images      []m2TestImage      `json:"images"`
	Samplers    []m2TestSampler    `json:"samplers"`
}

type m2TestBuffer struct {
	ByteLength int `json:"byteLength"`
}

type m2TestBufferView struct {
	ByteOffset int `json:"byteOffset"`
	ByteLength int `json:"byteLength"`
}

type m2TestAccessor struct {
	BufferView    int       `json:"bufferView"`
	ByteOffset    int       `json:"byteOffset"`
	ComponentType int       `json:"componentType"`
	Count         int       `json:"count"`
	Type          string    `json:"type"`
	Min           []float32 `json:"min"`
	Max           []float32 `json:"max"`
}

type m2TestPrimitive struct {
	Attributes map[string]int `json:"attributes"`
	Indices    int            `json:"indices"`
	Material   int            `json:"material"`
}

type m2TestMesh struct {
	Primitives []m2TestPrimitive `json:"primitives"`
}

type m2TestTextureRef struct {
	Index int `json:"index"`
}

type m2TestPBR struct {
	BaseColorTexture *m2TestTextureRef `json:"baseColorTexture"`
	BaseColorFactor  []float64         `json:"baseColorFactor"`
}

type m2TestMaterial struct {
	AlphaMode   string    `json:"alphaMode"`
	AlphaCutoff *float64  `json:"alphaCutoff"`
	DoubleSided bool      `json:"doubleSided"`
	PBR         m2TestPBR `json:"pbrMetallicRoughness"`
}

type m2TestTexture struct {
	Sampler int `json:"sampler"`
	Source  int `json:"source"`
}

type m2TestImage struct {
	BufferView int `json:"bufferView"`
}

type m2TestSampler struct {
	WrapS     int `json:"wrapS"`
	WrapT     int `json:"wrapT"`
	MinFilter int `json:"minFilter"`
}

const (
	m2TestJSONChunk = 0x4E4F534A // "JSON"
	m2TestBINChunk  = 0x004E4942 // "BIN\0"
)

type m2TestGLB struct {
	doc m2TestDoc
	bin []byte
}

func m2ReadTestGLB(t *testing.T, data []byte) m2TestGLB {
	t.Helper()
	if len(data) < 20 || string(data[:4]) != "glTF" {
		t.Fatalf("not a GLB: %d bytes", len(data))
	}
	le := binary.LittleEndian
	if got := le.Uint32(data[4:]); got != 2 {
		t.Fatalf("glTF version %d, want 2", got)
	}
	if got := int(le.Uint32(data[8:])); got != len(data) {
		t.Fatalf("header length %d, file is %d bytes", got, len(data))
	}
	jsonLen, jsonType := int(le.Uint32(data[12:])), le.Uint32(data[16:])
	if jsonType != m2TestJSONChunk {
		t.Fatalf("first chunk type %#x, want JSON", jsonType)
	}
	if 20+jsonLen > len(data) {
		t.Fatalf("JSON chunk of %d bytes leaves the file", jsonLen)
	}
	var doc m2TestDoc
	if err := json.Unmarshal(data[20:20+jsonLen], &doc); err != nil {
		t.Fatalf("JSON chunk: %v", err)
	}
	at := 20 + jsonLen
	if at+8 > len(data) {
		t.Fatalf("no BIN chunk")
	}
	binLen, binType := int(le.Uint32(data[at:])), le.Uint32(data[at+4:])
	if binType != m2TestBINChunk {
		t.Fatalf("second chunk type %#x, want BIN", binType)
	}
	if at+8+binLen > len(data) {
		t.Fatalf("BIN chunk of %d bytes leaves the file", binLen)
	}
	g := m2TestGLB{doc: doc, bin: data[at+8 : at+8+binLen]}
	if len(doc.Buffers) != 1 || doc.Buffers[0].ByteLength != len(g.bin) {
		t.Fatalf("buffer length %v, BIN chunk is %d bytes", doc.Buffers, len(g.bin))
	}
	for i, v := range doc.BufferViews {
		if v.ByteOffset < 0 || v.ByteOffset+v.ByteLength > len(g.bin) {
			t.Fatalf("bufferView %d = [%d,+%d) leaves the %d byte buffer", i, v.ByteOffset, v.ByteLength, len(g.bin))
		}
	}
	if len(doc.Meshes) != 1 || len(doc.Nodes) != 1 || len(doc.Scenes) != 1 {
		t.Fatalf("scene structure: %d meshes, %d nodes, %d scenes", len(doc.Meshes), len(doc.Nodes), len(doc.Scenes))
	}
	return g
}

func (g m2TestGLB) accessor(t *testing.T, i int) (start, end int) {
	t.Helper()
	if i < 0 || i >= len(g.doc.Accessors) {
		t.Fatalf("accessor %d of %d", i, len(g.doc.Accessors))
	}
	a := g.doc.Accessors[i]
	if a.BufferView < 0 || a.BufferView >= len(g.doc.BufferViews) {
		t.Fatalf("accessor %d bufferView %d", i, a.BufferView)
	}
	v := g.doc.BufferViews[a.BufferView]
	elems := map[string]int{"SCALAR": 1, "VEC2": 2, "VEC3": 3, "VEC4": 4}[a.Type]
	if elems == 0 || (a.ComponentType != 5126 && a.ComponentType != 5125 && a.ComponentType != 5123) {
		t.Fatalf("accessor %d: type %q component %d", i, a.Type, a.ComponentType)
	}
	size := 4
	if a.ComponentType == 5123 {
		size = 2
	}
	start = v.ByteOffset + a.ByteOffset
	size *= elems * a.Count
	end = start + size
	if start < 0 || end > len(g.bin) || (v.ByteOffset+a.ByteOffset)%size0(a.ComponentType) != 0 {
		t.Fatalf("accessor %d = [%d,+%d) leaves the buffer or is misaligned", i, start, size)
	}
	return start, end
}

// size0 is the byte size of one component of an accessor.
func size0(component int) int {
	if component == 5123 {
		return 2
	}
	return 4
}

func (g m2TestGLB) floats(t *testing.T, i int) []float32 {
	t.Helper()
	start, end := g.accessor(t, i)
	out := make([]float32, (end-start)/4)
	for k := range out {
		out[k] = math.Float32frombits(binary.LittleEndian.Uint32(g.bin[start+k*4:]))
	}
	return out
}

func (g m2TestGLB) uints(t *testing.T, i int) []uint32 {
	t.Helper()
	start, end := g.accessor(t, i)
	a := g.doc.Accessors[i]
	if a.ComponentType == 5123 {
		out := make([]uint32, (end-start)/2)
		for k := range out {
			out[k] = uint32(binary.LittleEndian.Uint16(g.bin[start+k*2:]))
		}
		return out
	}
	out := make([]uint32, (end-start)/4)
	for k := range out {
		out[k] = binary.LittleEndian.Uint32(g.bin[start+k*4:])
	}
	return out
}

func TestExportM2Quad(t *testing.T) {
	dir := t.TempDir()
	skin := m2TestSkin([]uint16{0, 1, 2, 3}, []uint16{0, 1, 2, 0, 2, 3},
		[]m2TestSection{{verts: 4, indexSize: 6}}, []m2TestBatch{{section: 0, material: 0, textureCount: 1}})
	model := m2TestModel(m2TestQuad(), []uint32{0}, [][2]uint16{{0x4, 1}}, []uint16{0}, skin, []uint32{300})
	src := &m2FakeSource{files: map[uint32][]byte{100: model, 200: skin, 300: m2TestBLP(2, 2, color.NRGBA{10, 20, 30, 255})}}

	if err := exportM2(src, 100, dir); err != nil {
		t.Fatalf("exportM2: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "m2", "100.glb"))
	if err != nil {
		t.Fatal(err)
	}
	g := m2ReadTestGLB(t, data)
	if len(g.doc.Meshes[0].Primitives) != 1 {
		t.Fatalf("%d primitives, want 1", len(g.doc.Meshes[0].Primitives))
	}
	prim := g.doc.Meshes[0].Primitives[0]
	if len(g.doc.Materials) != 1 {
		t.Fatalf("%d materials, want 1", len(g.doc.Materials))
	}
	mat := g.doc.Materials[0]
	if mat.AlphaMode != "MASK" || mat.AlphaCutoff == nil || *mat.AlphaCutoff != 0.5 {
		t.Errorf("alpha mode %q cutoff %v, want MASK 0.5", mat.AlphaMode, mat.AlphaCutoff)
	}
	if !mat.DoubleSided {
		t.Error("material is not double-sided")
	}
	if mat.PBR.BaseColorTexture == nil || len(g.doc.Textures) != 1 || len(g.doc.Images) != 1 {
		t.Fatalf("material texture %v, %d glTF textures, %d images", mat.PBR.BaseColorTexture, len(g.doc.Textures), len(g.doc.Images))
	}
	tex := g.doc.Textures[mat.PBR.BaseColorTexture.Index]
	if tex.Source != 0 || tex.Sampler != 0 || len(g.doc.Samplers) != 1 {
		t.Fatalf("texture %+v, %d samplers", tex, len(g.doc.Samplers))
	}
	if s := g.doc.Samplers[0]; s.WrapS != 33071 || s.WrapT != 33071 || s.MinFilter != 9987 {
		t.Errorf("sampler %+v", s)
	}

	want := []float32{-1, 0, 1, 1, 0, 1, 1, 0, -1, -1, 0, -1}
	if got := g.floats(t, prim.Attributes["POSITION"]); !m2TestFloatEqual(got, want) {
		t.Errorf("positions = %v, want %v (x north, y up, z east)", got, want)
	}
	if got := g.floats(t, prim.Attributes["NORMAL"]); !m2TestFloatEqual(got, []float32{0, 1, 0, 0, 1, 0, 0, 1, 0, 0, 1, 0}) {
		t.Errorf("normals = %v, want up", got)
	}
	if got := g.floats(t, prim.Attributes["TEXCOORD_0"]); !m2TestFloatEqual(got, []float32{0, 0, 1, 0, 1, 1, 0, 1}) {
		t.Errorf("UVs = %v", got)
	}
	if got := g.uints(t, prim.Indices); !m2TestUintEqual(got, []uint32{0, 1, 2, 0, 2, 3}) {
		t.Errorf("indices = %v, want the skin's triangles", got)
	}
	pos := g.doc.Accessors[prim.Attributes["POSITION"]]
	if len(pos.Min) != 3 || !m2TestFloatEqual(pos.Min, []float32{-1, 0, -1}) || !m2TestFloatEqual(pos.Max, []float32{1, 0, 1}) {
		t.Errorf("POSITION min/max = %v/%v", pos.Min, pos.Max)
	}

	// The embedded image is the BLP's colour, as a decodable PNG.
	img, err := png.Decode(bytes.NewReader(g.bin[g.doc.BufferViews[g.doc.Images[0].BufferView].ByteOffset:][:g.doc.BufferViews[g.doc.Images[0].BufferView].ByteLength]))
	if err != nil {
		t.Fatalf("embedded PNG: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 2 || b.Dy() != 2 {
		t.Errorf("image is %v, want 2x2", b)
	}
	if got := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA); got != (color.NRGBA{10, 20, 30, 255}) {
		t.Errorf("pixel = %v, want the palette's BGR order decoded", got)
	}
}

func TestExportM2NeutralTextures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		texType   uint32
		texFDID   uint32
		installed bool
	}{
		{name: "replaceable", texType: 11, texFDID: 300, installed: true},
		{name: "missing file", texType: 0, texFDID: 300, installed: false},
		{name: "no TXID entry", texType: 0, texFDID: 0, installed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			skin := m2TestSkin([]uint16{0, 1, 2}, []uint16{0, 1, 2},
				[]m2TestSection{{verts: 3, indexSize: 3}}, []m2TestBatch{{section: 0, material: 0, textureCount: 1}})
			texs := []uint32{tc.texFDID}
			if tc.texFDID == 0 {
				texs = nil
			}
			model := m2TestModel(m2TestQuad()[:3], []uint32{tc.texType}, [][2]uint16{{0, 0}}, []uint16{0}, skin, texs)
			src := &m2FakeSource{files: map[uint32][]byte{100: model, 200: skin}}
			if tc.installed {
				src.files[300] = m2TestBLP(1, 1, color.NRGBA{255, 255, 255, 255})
			}
			if err := exportM2(src, 100, dir); err != nil {
				t.Fatalf("exportM2: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "m2", "100.glb"))
			if err != nil {
				t.Fatal(err)
			}
			g := m2ReadTestGLB(t, data)
			if len(g.doc.Images) != 0 || len(g.doc.Textures) != 0 {
				t.Errorf("%d images and %d textures, want none", len(g.doc.Images), len(g.doc.Textures))
			}
			mat := g.doc.Materials[0]
			if mat.PBR.BaseColorTexture != nil || len(mat.PBR.BaseColorFactor) != 4 {
				t.Errorf("material %+v, want the neutral colour", mat)
			}
			if mat.AlphaMode != "" || mat.DoubleSided {
				t.Errorf("neutral material alpha %q double-sided %v, want defaults", mat.AlphaMode, mat.DoubleSided)
			}
		})
	}
}

func TestExportM2TwoMaterials(t *testing.T) {
	dir := t.TempDir()
	skin := m2TestSkin([]uint16{0, 1, 2, 3}, []uint16{0, 1, 2, 1, 3, 2},
		[]m2TestSection{{verts: 4, indexSize: 3}, {indexStart: 3, verts: 3, indexSize: 3}},
		[]m2TestBatch{
			{section: 0, material: 0, textureCount: 1, textureCombo: 0},
			{section: 1, material: 1, textureCount: 1, textureCombo: 1},
		})
	model := m2TestModel(m2TestQuad(), []uint32{0, 0}, [][2]uint16{{0, 0}, {0x4, 2}}, []uint16{0, 1}, skin, []uint32{300, 301})
	src := &m2FakeSource{files: map[uint32][]byte{
		100: model, 200: skin,
		300: m2TestBLP(1, 1, color.NRGBA{1, 2, 3, 255}),
		301: m2TestBLP(1, 1, color.NRGBA{4, 5, 6, 255}),
	}}
	if err := exportM2(src, 100, dir); err != nil {
		t.Fatalf("exportM2: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "m2", "100.glb"))
	g := m2ReadTestGLB(t, data)
	if got := len(g.doc.Meshes[0].Primitives); got != 2 {
		t.Fatalf("%d primitives, want 2", got)
	}
	if len(g.doc.Materials) != 2 || len(g.doc.Textures) != 2 || len(g.doc.Images) != 2 {
		t.Fatalf("%d materials, %d textures, %d images", len(g.doc.Materials), len(g.doc.Textures), len(g.doc.Images))
	}
	if g.doc.Materials[0].AlphaMode != "" {
		t.Errorf("first material alpha %q, want opaque", g.doc.Materials[0].AlphaMode)
	}
	if g.doc.Materials[1].AlphaMode != "BLEND" {
		t.Errorf("second material alpha %q, want BLEND", g.doc.Materials[1].AlphaMode)
	}
	total := 0
	for _, p := range g.doc.Meshes[0].Primitives {
		total += len(g.uints(t, p.Indices))
	}
	if total != 6 {
		t.Errorf("%d indices in all, want 6 (no duplicate section)", total)
	}
}

func TestExportM2SkipsExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "m2", "100.glb")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("already here"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := &m2FakeSource{}
	if err := exportM2(src, 100, dir); err != nil {
		t.Fatalf("exportM2: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "already here" {
		t.Errorf("existing file was replaced: %q", got)
	}
	if src.reads != 0 {
		t.Errorf("%d client reads, want none", src.reads)
	}
}

func TestExportM2BadFiles(t *testing.T) {
	quad := m2TestQuad()
	goodSkin := m2TestSkin([]uint16{0, 1, 2, 3}, []uint16{0, 1, 2, 0, 2, 3},
		[]m2TestSection{{verts: 4, indexSize: 6}}, []m2TestBatch{{section: 0, material: 0, textureCount: 1}})
	goodMD20 := m2TestMD20(quad, []uint32{0}, [][2]uint16{{0, 0}}, []uint16{0})

	cases := map[string]struct {
		model []byte
		skin  []byte
		want  string
	}{
		"not an M2": {
			model: []byte("nope"),
			want:  "no MD21",
		},
		"cut container": {
			model: func() []byte { b := m2TestContainer(goodMD20, goodSkin, nil); return b[:len(b)-4] }(),
			skin:  goodSkin,
			want:  "cut at the end",
		},
		"no skin chunk": {
			model: m2TestContainer(goodMD20, nil, nil),
			want:  "no skin",
		},
		"skin not SKIN": {
			model: m2TestContainer(goodMD20, []byte("NOPE"), nil),
			skin:  []byte("NOPE"),
			want:  "not a SKIN",
		},
		"vertex array leaves": {
			model: func() []byte {
				b := bytes.Clone(goodMD20)
				binary.LittleEndian.PutUint32(b[m2OffVertexCount:], 1<<20)
				return m2TestContainer(b, goodSkin, nil)
			}(),
			skin: goodSkin,
			want: "vertex array",
		},
		"batch section out of range": {
			model: m2TestContainer(goodMD20, m2TestSkin([]uint16{0, 1, 2}, []uint16{0, 1, 2},
				[]m2TestSection{{verts: 3, indexSize: 3}}, []m2TestBatch{{section: 7, textureCount: 1}}), nil),
			skin: m2TestSkin([]uint16{0, 1, 2}, []uint16{0, 1, 2},
				[]m2TestSection{{verts: 3, indexSize: 3}}, []m2TestBatch{{section: 7, textureCount: 1}}),
			want: "no drawable",
		},
		"all hole triangles": {
			model: m2TestContainer(goodMD20, m2TestSkin([]uint16{0, 1, 2}, []uint16{9, 9, 9},
				[]m2TestSection{{verts: 3, indexSize: 3}}, []m2TestBatch{{section: 0}}), nil),
			skin: m2TestSkin([]uint16{0, 1, 2}, []uint16{9, 9, 9},
				[]m2TestSection{{verts: 3, indexSize: 3}}, []m2TestBatch{{section: 0}}),
			want: "no drawable",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			src := &m2FakeSource{files: map[uint32][]byte{100: tc.model}}
			if tc.skin != nil {
				src.files[200] = tc.skin
			}
			err := exportM2(src, 100, dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "m2", "100.glb")); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("a file was written for a bad model: %v", statErr)
			}
		})
	}
}

func TestDownscale(t *testing.T) {
	// The longest side becomes max, the aspect stays.
	src := image.NewNRGBA(image.Rect(0, 0, 600, 300))
	out := shrink(src, 512)
	if b := out.Bounds(); b.Dx() != 512 || b.Dy() != 256 {
		t.Errorf("600x300 -> %dx%d, want 512x256", b.Dx(), b.Dy())
	}
	if b := shrink(image.NewNRGBA(image.Rect(0, 0, 1024, 512)), 512).Bounds(); b.Dx() != 512 || b.Dy() != 256 {
		t.Errorf("1024x512 -> %dx%d, want 512x256", b.Dx(), b.Dy())
	}
	if small := image.NewNRGBA(image.Rect(0, 0, 64, 32)); shrink(small, 512) != small {
		t.Error("a texture within the cap was replaced")
	}

	// Each output pixel averages its source block: a 4x4 of two colour columns becomes 2x2 of the same colours.
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for y := range 4 {
		for x := range 4 {
			c := color.NRGBA{255, 0, 0, 255}
			if x >= 2 {
				c = color.NRGBA{0, 0, 255, 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	half := shrink(img, 2)
	if b := half.Bounds(); b.Dx() != 2 || b.Dy() != 2 {
		t.Fatalf("4x4 -> %v, want 2x2", b)
	}
	if got := half.NRGBAAt(0, 0); got != (color.NRGBA{255, 0, 0, 255}) {
		t.Errorf("left pixel = %v, want red", got)
	}
	if got := half.NRGBAAt(1, 1); got != (color.NRGBA{0, 0, 255, 255}) {
		t.Errorf("right pixel = %v, want blue", got)
	}
}

func TestM2NormalsAreUnit(t *testing.T) {
	for _, v := range []m2Vec3{{3, 0, 4}, {0, 0, 0}, {float32(math.Inf(1)), 0, 0}} {
		n := m2Unit(v)
		l := math.Sqrt(float64(n.x*n.x + n.y*n.y + n.z*n.z))
		if math.Abs(l-1) > 1e-5 {
			t.Errorf("m2Unit(%v) = %v, length %v", v, n, l)
		}
	}
}

func m2TestFloatEqual(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(float64(a[i]-b[i])) > 1e-5 {
			return false
		}
	}
	return true
}

func m2TestUintEqual(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
