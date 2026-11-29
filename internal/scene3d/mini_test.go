package scene3d

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type miniTestVertex struct {
	pos, normal [3]float32
	uv          [2]float32
	weights     [4]uint8
	bones       [4]uint8
}

// miniTestSkin builds a SKIN file whose sections share one bone combo block and draw a triangle per section.
func miniTestSkin(vertices int, sections, indexPerSection int) []byte {
	le := binary.LittleEndian
	b := make([]byte, m2SkinHeaderSize)
	copy(b, "SKIN")
	array := func(field, count int) {
		le.PutUint32(b[field:], uint32(count))
		le.PutUint32(b[field+4:], uint32(len(b)))
	}
	array(4, vertices)
	for i := 0; i < vertices; i++ {
		b = binary.LittleEndian.AppendUint16(b, uint16(i))
	}
	array(12, sections*indexPerSection)
	for s := 0; s < sections; s++ {
		for i := 0; i < indexPerSection; i++ {
			b = binary.LittleEndian.AppendUint16(b, uint16(i%3))
		}
	}
	array(28, sections)
	for s := 0; s < sections; s++ {
		rec := make([]byte, m2SkinSectionSize)
		le.PutUint16(rec[4:], 0)
		le.PutUint16(rec[6:], uint16(vertices))
		le.PutUint16(rec[8:], uint16(s*indexPerSection))
		le.PutUint16(rec[10:], uint16(indexPerSection))
		le.PutUint16(rec[12:], 2) // boneCount
		le.PutUint16(rec[14:], 0) // boneComboIndex
		b = append(b, rec...)
	}
	array(36, sections)
	for s := 0; s < sections; s++ {
		rec := make([]byte, m2SkinBatchSize)
		le.PutUint16(rec[4:], uint16(s))
		le.PutUint16(rec[10:], 0)
		le.PutUint16(rec[14:], 1)
		le.PutUint16(rec[16:], 0)
		b = append(b, rec...)
	}
	return b
}

// miniTestBuild builds a synthetic animated M2: two bones, a triangle per section, one replaceable texture
// (type 11, replaced by the display's first variation) and a rotation track on bone 1 that turns 90 degrees.
func miniTestBuild(ids []uint16, withGlobal, withDead bool, sections, indexPerSection int) []byte {
	return miniTestBuildWithType(ids, withGlobal, withDead, sections, indexPerSection, 11)
}

func miniTestBuildWithType(ids []uint16, withGlobal, withDead bool, sections, indexPerSection int, texType uint32) []byte {
	le := binary.LittleEndian
	body := make([]byte, m2HeaderSize)
	copy(body, "MD20")
	le.PutUint32(body[4:], 272)
	le.PutUint32(body[16:], 0x80)
	if !withDead {
		var kept []uint16
		for _, id := range ids {
			if id != 6 {
				kept = append(kept, id)
			}
		}
		ids = kept
	}

	verts := []miniTestVertex{
		{pos: [3]float32{1, 0, 0}, normal: [3]float32{0, 0, 1}, uv: [2]float32{1, 0}, weights: [4]uint8{255}, bones: [4]uint8{0}},
		{pos: [3]float32{0, 1, 0}, normal: [3]float32{0, 0, 1}, uv: [2]float32{0, 1}, weights: [4]uint8{255}, bones: [4]uint8{0}},
		{pos: [3]float32{0, 0, 1}, normal: [3]float32{0, 0, 1}, uv: [2]float32{0, 0}, weights: [4]uint8{255}, bones: [4]uint8{1}},
	}
	le.PutUint32(body[miniOffVertices:], uint32(len(verts)))
	le.PutUint32(body[miniOffVertices+4:], uint32(len(body)))
	for _, v := range verts {
		rec := make([]byte, miniVertexSize)
		for i := range 3 {
			le.PutUint32(rec[i*4:], math.Float32bits(v.pos[i]))
			le.PutUint32(rec[20+i*4:], math.Float32bits(v.normal[i]))
		}
		le.PutUint32(rec[32:], math.Float32bits(v.uv[0]))
		le.PutUint32(rec[36:], math.Float32bits(v.uv[1]))
		copy(rec[12:16], v.weights[:])
		copy(rec[16:20], v.bones[:])
		body = append(body, rec...)
	}
	le.PutUint32(body[miniOffTextures:], 1)
	le.PutUint32(body[miniOffTextures+4:], uint32(len(body)))
	tex := make([]byte, m2TextureSize)
	le.PutUint32(tex, texType) // replaceable: 1 skin, 6 hair, 11..13 monster skin
	body = append(body, tex...)
	le.PutUint32(body[miniOffMaterials:], 1)
	le.PutUint32(body[miniOffMaterials+4:], uint32(len(body)))
	body = append(body, 0, 0, 0, 0)
	le.PutUint32(body[miniOffTexLookup:], 1)
	le.PutUint32(body[miniOffTexLookup+4:], uint32(len(body)))
	body = binary.LittleEndian.AppendUint16(body, 0)
	le.PutUint32(body[miniOffReplace:], 12)
	le.PutUint32(body[miniOffReplace+4:], uint32(len(body)))
	replace := make([]int16, 12)
	for i := range replace {
		replace[i] = -1
	}
	if texType < uint32(len(replace)) {
		replace[texType] = 0
	}
	for _, v := range replace {
		body = binary.LittleEndian.AppendUint16(body, uint16(v))
	}
	le.PutUint32(body[miniOffBoneCombos:], 2)
	le.PutUint32(body[miniOffBoneCombos+4:], uint32(len(body)))
	body = binary.LittleEndian.AppendUint16(body, 0)
	body = binary.LittleEndian.AppendUint16(body, 1)

	// Shared key data: one rotation track that turns 90 degrees about the model's Y axis.
	timesOff := len(body)
	body = binary.LittleEndian.AppendUint32(body, 0)
	body = binary.LittleEndian.AppendUint32(body, 1000)
	valuesOff := len(body)
	for _, q := range [][4]uint16{{32767, 32767, 32767, 65535}, {32767, 55936, 32767, 55936}} {
		for _, v := range q {
			body = binary.LittleEndian.AppendUint16(body, v)
		}
	}
	outerTimes := make([]byte, len(ids)*8)
	outerValues := make([]byte, len(ids)*8)
	for i := 0; i < len(ids); i++ {
		le.PutUint32(outerTimes[i*8:], 2)
		le.PutUint32(outerTimes[i*8+4:], uint32(timesOff))
		le.PutUint32(outerValues[i*8:], 2)
		le.PutUint32(outerValues[i*8+4:], uint32(valuesOff))
	}
	outerTimesOff := len(body)
	body = append(body, outerTimes...)
	outerValuesOff := len(body)
	body = append(body, outerValues...)

	// Global loop track on bone 0: a constant 90-degree rotation.
	globalOuterTimes, globalOuterValues := 0, 0
	if withGlobal {
		globalTimes := len(body)
		body = binary.LittleEndian.AppendUint32(body, 0)
		globalValues := len(body)
		for _, v := range [4]uint16{32767, 55936, 32767, 55936} {
			body = binary.LittleEndian.AppendUint16(body, v)
		}
		globalOuterTimes = len(body)
		body = append(body,
			byte(1), 0, 0, 0, byte(globalTimes&0xFF), byte(globalTimes>>8&0xFF), byte(globalTimes>>16&0xFF), byte(globalTimes>>24&0xFF))
		globalOuterValues = len(body)
		body = append(body,
			byte(1), 0, 0, 0, byte(globalValues&0xFF), byte(globalValues>>8&0xFF), byte(globalValues>>16&0xFF), byte(globalValues>>24&0xFF))
	}

	le.PutUint32(body[miniOffSequences:], uint32(len(ids)))
	le.PutUint32(body[miniOffSequences+4:], uint32(len(body)))
	for _, id := range ids {
		rec := make([]byte, miniSequenceSize)
		le.PutUint16(rec[0:], id)
		le.PutUint32(rec[4:], 1000)
		le.PutUint32(rec[12:], 0x20) // inline data
		le.PutUint16(rec[62:], 0)
		body = append(body, rec...)
	}
	le.PutUint32(body[miniOffBones:], 2)
	le.PutUint32(body[miniOffBones+4:], uint32(len(body)))
	bones := make([]byte, 2*miniBoneSize)
	// bone 0: root at the origin.
	le.PutUint32(bones[0:], uint32(0xFFFFFFFF))
	le.PutUint16(bones[8:], 0xFFFF)
	if withGlobal {
		le.PutUint16(bones[36:], 0) // interp
		le.PutUint16(bones[38:], 0) // global sequence 0
		le.PutUint32(bones[40:], 1)
		le.PutUint32(bones[44:], uint32(globalOuterTimes))
		le.PutUint32(bones[48:], 1)
		le.PutUint32(bones[52:], uint32(globalOuterValues))
	} else {
		le.PutUint16(bones[38:], 0xFFFF)
	}
	// bone 1: child at (0, 0, 1), rotation track over every sequence.
	b := bones[miniBoneSize:]
	le.PutUint32(b[0:], 26)
	le.PutUint16(b[8:], 0)
	le.PutUint16(b[10:], 0)
	le.PutUint32(b[76:], math.Float32bits(0))
	le.PutUint32(b[80:], math.Float32bits(0))
	le.PutUint32(b[84:], math.Float32bits(1))
	le.PutUint16(b[18:], 0xFFFF) // translation: no data
	le.PutUint16(b[38:], 0xFFFF) // rotation: per-sequence data
	le.PutUint16(b[58:], 0xFFFF) // scale: no data
	le.PutUint16(b[36:], 1)      // rotation interpolation: linear
	le.PutUint32(b[36+4:], uint32(len(ids)))
	le.PutUint32(b[36+8:], uint32(outerTimesOff))
	le.PutUint32(b[36+12:], uint32(len(ids)))
	le.PutUint32(b[36+16:], uint32(outerValuesOff))
	body = append(body, bones...)

	// The global loop's length.
	le.PutUint32(body[20:], 1)
	le.PutUint32(body[24:], uint32(len(body)))
	body = binary.LittleEndian.AppendUint32(body, 1000)

	model := m2TestContainer(body, miniTestSkin(len(verts), sections, indexPerSection), []uint32{300})
	return model
}

type miniTestDoc struct {
	Buffers     []struct{ ByteLength int } `json:"buffers"`
	BufferViews []struct {
		ByteOffset int `json:"byteOffset"`
		ByteLength int `json:"byteLength"`
	} `json:"bufferViews"`
	Accessors []struct {
		BufferView    int    `json:"bufferView"`
		ByteOffset    int    `json:"byteOffset"`
		ComponentType int    `json:"componentType"`
		Count         int    `json:"count"`
		Type          string `json:"type"`
	} `json:"accessors"`
	Meshes []struct {
		Primitives []struct {
			Attributes map[string]int `json:"attributes"`
			Indices    int            `json:"indices"`
		} `json:"primitives"`
	} `json:"meshes"`
	Materials []struct {
		PBR struct {
			BaseColorTexture *struct {
				Index int `json:"index"`
			} `json:"baseColorTexture"`
		} `json:"pbrMetallicRoughness"`
	} `json:"materials"`
	Images   []struct{} `json:"images"`
	Textures []struct{} `json:"textures"`
	Skins    []struct {
		InverseBindMatrices int   `json:"inverseBindMatrices"`
		Joints              []int `json:"joints"`
	} `json:"skins"`
	Animations []miniTestAnimation `json:"animations"`
}

type miniTestChannel struct {
	Sampler int `json:"sampler"`
	Target  struct {
		Node int    `json:"node"`
		Path string `json:"path"`
	} `json:"target"`
}

type miniTestAnimation struct {
	Name     string `json:"name"`
	Samplers []struct {
		Input  int `json:"input"`
		Output int `json:"output"`
	} `json:"samplers"`
	Channels []miniTestChannel `json:"channels"`
}

type miniTestGLB struct {
	doc miniTestDoc
	bin []byte
}

func miniReadTestGLB(t *testing.T, data []byte) miniTestGLB {
	t.Helper()
	if len(data) < 20 || string(data[:4]) != "glTF" {
		t.Fatalf("not a GLB: %d bytes", len(data))
	}
	le := binary.LittleEndian
	if got := int(le.Uint32(data[8:])); got != len(data) {
		t.Fatalf("header length %d, file is %d bytes", got, len(data))
	}
	jlen := int(le.Uint32(data[12:]))
	var doc miniTestDoc
	if err := json.Unmarshal(data[20:20+jlen], &doc); err != nil {
		t.Fatalf("JSON chunk: %v", err)
	}
	at := 20 + jlen
	blen := int(le.Uint32(data[at:]))
	g := miniTestGLB{doc: doc, bin: data[at+8 : at+8+blen]}
	if doc.Buffers[0].ByteLength != len(g.bin) {
		t.Fatalf("buffer length %d, BIN is %d", doc.Buffers[0].ByteLength, len(g.bin))
	}
	for i, v := range doc.BufferViews {
		if v.ByteOffset < 0 || v.ByteOffset+v.ByteLength > len(g.bin) {
			t.Fatalf("bufferView %d leaves the buffer", i)
		}
	}
	return g
}

func (g miniTestGLB) bytes(t *testing.T, accessor int) []byte {
	t.Helper()
	a := g.doc.Accessors[accessor]
	v := g.doc.BufferViews[a.BufferView]
	start := v.ByteOffset + a.ByteOffset
	comps := map[string]int{"SCALAR": 1, "VEC2": 2, "VEC3": 3, "VEC4": 4, "MAT4": 16}[a.Type]
	if comps == 0 {
		t.Fatalf("accessor %d has type %q", accessor, a.Type)
	}
	size := 4
	switch a.ComponentType {
	case 5121:
		size = 1
	case 5123:
		size = 2
	}
	n := a.Count * comps * size
	if start < 0 || start+n > len(g.bin) {
		t.Fatalf("accessor %d leaves the buffer", accessor)
	}
	return g.bin[start : start+n]
}

func (g miniTestGLB) floats(t *testing.T, accessor int) []float32 {
	t.Helper()
	raw := g.bytes(t, accessor)
	out := make([]float32, len(raw)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return out
}

func miniTestFindClip(doc miniTestDoc, name string) *miniTestAnimation {
	for i := range doc.Animations {
		if doc.Animations[i].Name == name {
			return &doc.Animations[i]
		}
	}
	return nil
}

func TestExportMiniSkinned(t *testing.T) {
	dir := t.TempDir()
	ids := []uint16{0, 4, 5, 17, 53, 1, 6}
	model := miniTestBuild(ids, true, true, 1, 3)
	src := &m2FakeSource{files: map[uint32][]byte{
		100: model, 200: miniTestSkin(3, 1, 3), 300: m2TestBLP(1, 1, color.NRGBA{9, 8, 7, 255}),
	}}
	if err := exportMiniModel(src, 100, [4]uint32{300}, "42", dir); err != nil {
		t.Fatalf("exportMiniModel: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "minis", "42.glb"))
	if err != nil {
		t.Fatal(err)
	}
	g := miniReadTestGLB(t, data)
	if len(g.doc.Skins) != 1 || len(g.doc.Skins[0].Joints) != 2 {
		t.Fatalf("skins %+v", g.doc.Skins)
	}
	ibm := g.floats(t, g.doc.Skins[0].InverseBindMatrices)
	if len(ibm) != 32 || ibm[0] != 1 || ibm[5] != 1 || ibm[10] != 1 || ibm[15] != 1 || ibm[16] != 1 {
		t.Errorf("inverse bind matrices are not two identities: %v", ibm)
	}
	prim := g.doc.Meshes[0].Primitives[0]
	joints := g.bytes(t, prim.Attributes["JOINTS_0"])
	if len(joints) != 12 || joints[0] != 0 || joints[8] != 1 {
		t.Errorf("JOINTS_0 = %v, want vertices 0,1 on bone 0 and vertex 2 on bone 1", joints)
	}
	weights := g.floats(t, prim.Attributes["WEIGHTS_0"])
	if len(weights) != 12 || weights[0] != 1 || weights[4] != 1 || weights[8] != 1 {
		t.Errorf("WEIGHTS_0 = %v", weights)
	}
	// The display variation replaced texture type 11; it is embedded and used.
	if len(g.doc.Images) != 1 || len(g.doc.Textures) != 1 || g.doc.Materials[0].PBR.BaseColorTexture == nil {
		t.Errorf("%d images, %d textures, material %+v", len(g.doc.Images), len(g.doc.Textures), g.doc.Materials[0])
	}
	for _, name := range []string{"Stand", "Walk", "Run", "Attack", "SpellCast", "Death", "Dead"} {
		if miniTestFindClip(g.doc, name) == nil {
			t.Errorf("clip %q is missing", name)
		}
	}
	stand := miniTestFindClip(g.doc, "Stand")
	if stand == nil {
		t.Fatal("no Stand clip")
	}
	var rot *miniTestChannel
	for i := range stand.Channels {
		if stand.Channels[i].Target.Node == 1 && stand.Channels[i].Target.Path == "rotation" {
			rot = &stand.Channels[i]
		}
	}
	if rot == nil {
		t.Fatal("Stand has no rotation channel on bone 1")
	}
	sampler := stand.Samplers[rot.Sampler]
	times := g.floats(t, sampler.Input)
	quats := g.floats(t, sampler.Output)
	if len(times) < 2 || len(quats) != len(times)*4 {
		t.Fatalf("rotation samples: %d times, %d values", len(times), len(quats))
	}
	last := quats[len(quats)-4:]
	if math.Abs(float64(last[3])) < 0.5 || math.Abs(float64(last[2])) < 0.5 {
		t.Errorf("last Stand rotation = %v, want a 90 degree turn", last)
	}
	// The global sequence's constant rotation is part of every clip, even though it is not a per-sequence track.
	var globalRot bool
	for _, ch := range stand.Channels {
		if ch.Target.Node == 0 && ch.Target.Path == "rotation" {
			globalRot = true
		}
	}
	if !globalRot {
		t.Error("the global-sequence rotation of bone 0 is missing")
	}
}

func TestExportMiniDerivesDead(t *testing.T) {
	dir := t.TempDir()
	ids := []uint16{0, 1}
	model := miniTestBuild(ids, false, false, 1, 3)
	src := &m2FakeSource{files: map[uint32][]byte{100: model, 200: miniTestSkin(3, 1, 3)}}
	if err := exportMiniModel(src, 100, [4]uint32{300}, "7", dir); err != nil {
		t.Fatalf("exportMiniModel: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "minis", "7.glb"))
	g := miniReadTestGLB(t, data)
	dead := miniTestFindClip(g.doc, "Dead")
	if dead == nil {
		t.Fatal("no Dead clip derived from Death")
	}
	for _, ch := range dead.Channels {
		if s := dead.Samplers[ch.Sampler]; len(g.floats(t, s.Input)) != 1 {
			t.Errorf("Dead channel %s has more than one key", ch.Target.Path)
		}
	}
	if miniTestFindClip(g.doc, "Walk") != nil {
		t.Error("a Walk clip was invented")
	}
}

func TestExportMiniRejectsSkeleton(t *testing.T) {
	dir := t.TempDir()
	model := miniTestBuild([]uint16{0}, false, false, 1, 3)
	model = append(model, []byte("SKID")...)
	model = binary.LittleEndian.AppendUint32(model, 4)
	model = binary.LittleEndian.AppendUint32(model, 1234)
	src := &m2FakeSource{files: map[uint32][]byte{100: model, 200: miniTestSkin(3, 1, 3)}}
	err := exportMiniModel(src, 100, [4]uint32{300}, "9", dir)
	if err == nil || !strings.Contains(err.Error(), ".skel") {
		t.Fatalf("error = %v, want the .skel refusal", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "minis", "9.glb")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("a file was written for a .skel model")
	}
}

func TestExportMiniRefusesHugeModel(t *testing.T) {
	dir := t.TempDir()
	// Four sections of 32000 indices: 42666 triangles, above the 30k cap.
	model := miniTestBuild([]uint16{0}, false, false, 4, 32000)
	src := &m2FakeSource{files: map[uint32][]byte{100: model, 200: miniTestSkin(3, 4, 32000)}}
	err := exportMiniModel(src, 100, [4]uint32{300}, "5", dir)
	if err == nil || !strings.Contains(err.Error(), "triangles") {
		t.Fatalf("error = %v, want the triangle cap", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "minis", "5.glb")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("a file was written for a refused model")
	}
}

func TestExportMiniSkipsExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "minis", "3.glb")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := &m2FakeSource{}
	if err := exportMiniModel(src, 100, [4]uint32{}, "3", dir); err != nil {
		t.Fatalf("exportMiniModel: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "kept" {
		t.Errorf("existing file replaced: %q", b)
	}
	if src.reads != 0 {
		t.Errorf("%d client reads, want none", src.reads)
	}
}

func TestMiniCatalogNeedsDB2(t *testing.T) {
	if _, err := OpenMiniCatalog(t.TempDir()); err == nil {
		t.Fatal("OpenMiniCatalog accepted a folder without the tables")
	}
}

func TestMiniLocalTransform(t *testing.T) {
	// A rotation of 90 degrees about the vertical axis around pivot (0,0,4) moves the origin to (4,0,0) and back.
	pivot := [3]float32{0, 0, 4}
	q := [4]float32{float32(math.Sqrt2 / 2), 0, 0, float32(math.Sqrt2 / 2)}
	translation, rotation, scale := miniLocalTransform(pivot, [3]float32{}, q, [3]float32{1, 1, 1})
	if math.Abs(float64(translation[0])) > 1e-5 || math.Abs(float64(translation[1]-4)) > 1e-5 || math.Abs(float64(translation[2]-4)) > 1e-5 {
		t.Errorf("translation = %v, want (0,4,4)", translation)
	}
	if rotation != q || scale != [3]float32{1, 1, 1} {
		t.Errorf("rotation %v scale %v", rotation, scale)
	}
}

func TestExportDisplayMini(t *testing.T) {
	dir := t.TempDir()
	cat := &MiniCatalog{displays: map[uint32]MiniDisplay{
		42: {ID: 42, ModelFDID: 100, Textures: [4]uint32{300}},
	}}
	src := &m2FakeSource{files: map[uint32][]byte{
		100: miniTestBuild([]uint16{0}, false, false, 1, 3),
		200: miniTestSkin(3, 1, 3),
		300: m2TestBLP(1, 1, color.NRGBA{1, 2, 3, 255}),
	}}
	if err := exportDisplayMini(src, cat, 42, dir, 0); err != nil {
		t.Fatalf("exportDisplayMini: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "minis", "42.glb")); err != nil {
		t.Error(err)
	}
	if err := exportDisplayMini(src, cat, 43, dir, 0); err == nil {
		t.Error("an unknown display was accepted")
	}
}

// The command's --mini-max-tris lowers the cap for one run; the default accepts a model that a smaller cap refuses.
func TestExportMiniCustomCap(t *testing.T) {
	dir := t.TempDir()
	cat := &MiniCatalog{displays: map[uint32]MiniDisplay{
		42: {ID: 42, ModelFDID: 100},
	}}
	src := &m2FakeSource{files: map[uint32][]byte{
		100: miniTestBuild([]uint16{0}, false, false, 1, 6),
		200: miniTestSkin(3, 1, 6),
	}}
	err := exportDisplayMini(src, cat, 42, dir, 1)
	if err == nil || !strings.Contains(err.Error(), "more than the 1") {
		t.Fatalf("error = %v, want the custom cap", err)
	}
	if err := exportDisplayMini(src, cat, 42, dir, 0); err != nil {
		t.Fatalf("default cap: %v", err)
	}
}

func TestExportRaceMini(t *testing.T) {
	dir := t.TempDir()
	classic := miniClassicRace[[2]uint32{1, 0}]
	if classic == 0 {
		t.Skip("no classic human male model in the table")
	}
	cat := &MiniCatalog{
		displays: map[uint32]MiniDisplay{
			42: {ID: 42, ModelFDID: 999}, // not installed: the classic model must be used
			43: {ID: 43, ModelFDID: 100},
		},
		races: map[[2]uint32]uint32{{1, 0}: 42, {24, 0}: 43},
	}
	src := &m2FakeSource{files: map[uint32][]byte{
		classic: miniTestBuild([]uint16{0}, false, false, 1, 3),
		200:     miniTestSkin(3, 1, 3),
		100:     miniTestBuild([]uint16{0}, false, false, 1, 3),
	}}
	if err := exportRaceMini(src, cat, 1, 0, dir, 0); err != nil {
		t.Fatalf("classic race: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "minis", "race-1-0.glb")); err != nil {
		t.Errorf("classic race file: %v", err)
	}
	if err := exportRaceMini(src, cat, 24, 0, dir, 0); err != nil {
		t.Fatalf("race without a classic model: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "minis", "race-24-0.glb")); err != nil {
		t.Errorf("race file: %v", err)
	}
	if err := exportRaceMini(src, cat, 3, 0, dir, 0); err == nil {
		t.Error("an unknown race was accepted")
	}
	if err := exportRaceMini(src, cat, 1, 2, dir, 0); err == nil {
		t.Error("an unknown gender was accepted")
	}
}

func TestMiniJointWidth(t *testing.T) {
	// More than 255 joints need UNSIGNED_SHORT JOINTS_0; a byte would write 299 as 43.
	asset := &miniAsset{
		mesh: &m2Mesh{
			positions: []float32{0, 0, 0, 1, 0, 0, 0, 1, 0},
			normals:   []float32{0, 0, 1, 0, 0, 1, 0, 0, 1},
			uvs:       []float32{0, 0, 1, 0, 0, 1},
			drawables: []m2Drawable{{indices: []uint32{0, 1, 2}}},
		},
		bones:   make([]miniBone, 300),
		joints:  [][4]uint16{{299}, {}, {}},
		weights: [][4]float32{{1}, {1}, {1}},
	}
	for i := range asset.bones {
		asset.bones[i].parent = -1
	}
	data, err := miniBuildGLB(&m2FakeSource{}, asset)
	if err != nil {
		t.Fatalf("miniBuildGLB: %v", err)
	}
	g := miniReadTestGLB(t, data)
	joints := g.bytes(t, g.doc.Meshes[0].Primitives[0].Attributes["JOINTS_0"])
	if got := g.doc.Accessors[g.doc.Meshes[0].Primitives[0].Attributes["JOINTS_0"]].ComponentType; got != 5123 {
		t.Fatalf("JOINTS_0 component type %d, want %d", got, 5123)
	}
	if got := binary.LittleEndian.Uint16(joints); got != 299 {
		t.Errorf("first joint = %d, want 299", got)
	}
}

func TestMiniTextureByType(t *testing.T) {
	// A race model's skin is texture type 1; the display variations use types 11..13.
	model := miniTestBuildWithType([]uint16{0}, false, false, 1, 3, 1)
	src := &m2FakeSource{files: map[uint32][]byte{
		100: model, 200: miniTestSkin(3, 1, 3), 300: m2TestBLP(1, 1, color.NRGBA{4, 5, 6, 255}),
	}}
	asset, err := miniParse(src, model, map[int]uint32{1: 300}, nil, false)
	if err != nil {
		t.Fatalf("miniParse: %v", err)
	}
	if got := asset.mesh.drawables[0].material.texture; got != 300 {
		t.Errorf("skin texture = %d, want 300 for texture type 1", got)
	}
}

func TestClassicRaceTextureDefaults(t *testing.T) {
	for _, key := range [][2]uint32{{2, 0}, {8, 1}, {5, 0}, {6, 0}, {10, 1}} {
		tr, ok := miniClassicRaceTextures[key]
		if !ok || tr.skin == 0 || tr.hair == 0 {
			t.Errorf("race %v has no default skin/hair texture: %+v (present %v)", key, tr, ok)
		}
	}
}

// A character model carries every hair style and every robe, tabard and boot patch as its own skin section; the
// default set keeps the body, one hair and facial variant per group, and the xx01 "none" variant of the clothing
// groups. Drawing all of them dresses the character in flat white cloth.
func TestMiniDefaultParts(t *testing.T) {
	parts := []uint16{0, 2, 18, 102, 103, 110, 201, 202, 302, 311, 401, 402, 505, 701, 702, 1501, 1502, 4002}
	skin := make([]byte, len(parts)*m2SkinSectionSize)
	for i, p := range parts {
		binary.LittleEndian.PutUint16(skin[i*m2SkinSectionSize:], p)
	}
	got := miniDefaultParts(skin, uint32(len(parts)))
	want := []uint16{0, 2, 18, 102, 201, 302, 401, 701, 1501}
	for _, p := range parts {
		_, kept := got[p]
		should := slices.Contains(want, p)
		if kept != should {
			t.Errorf("part %d kept = %v, want %v", p, kept, should)
		}
	}
	if _, dup := got[4002]; dup {
		t.Error("group 40's first variant was kept as a clothing 'none'")
	}
}
