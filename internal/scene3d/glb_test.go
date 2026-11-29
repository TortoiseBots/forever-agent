package scene3d

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math"
	"testing"
)

// glbParts splits a GLB into its JSON document and BIN chunk, checking the header the way a loader would.
func glbParts(t *testing.T, b []byte) (map[string]any, []byte) {
	t.Helper()
	if len(b) < 20 || string(b[:4]) != "glTF" {
		t.Fatalf("missing glTF magic: %q", b[:min(4, len(b))])
	}
	if got := binary.LittleEndian.Uint32(b[4:]); got != 2 {
		t.Fatalf("glTF version %d", got)
	}
	if got := binary.LittleEndian.Uint32(b[8:]); int(got) != len(b) {
		t.Fatalf("header length %d, buffer %d", got, len(b))
	}
	var js, bin []byte
	for off := 12; off < len(b); {
		if off+8 > len(b) {
			t.Fatalf("truncated chunk header at %d", off)
		}
		n := int(binary.LittleEndian.Uint32(b[off:]))
		kind := binary.LittleEndian.Uint32(b[off+4:])
		if n%4 != 0 {
			t.Fatalf("chunk %#x length %d is not four-byte aligned", kind, n)
		}
		if off+8+n > len(b) {
			t.Fatalf("chunk %#x runs past the file", kind)
		}
		switch kind {
		case 0x4E4F534A:
			js = b[off+8 : off+8+n]
		case 0x004E4942:
			bin = b[off+8 : off+8+n]
		default:
			t.Fatalf("unknown chunk type %#x", kind)
		}
		off += 8 + n
	}
	if js == nil || bin == nil {
		t.Fatal("GLB lacks its JSON or BIN chunk")
	}
	if len(js)%4 != 0 {
		t.Fatalf("the JSON chunk is %d bytes, not four-byte padded", len(js))
	}
	var doc map[string]any
	if err := json.Unmarshal(js, &doc); err != nil {
		t.Fatalf("JSON chunk: %v", err)
	}
	return doc, bin
}

// num reads a JSON number, which encoding/json leaves out when it is zero.
func num(m map[string]any, key string) float64 {
	if v, ok := m[key].(float64); ok {
		return v
	}
	return 0
}

// accessor returns the accessor's values, checking its buffer view stays inside the BIN chunk and that its offset
// is aligned for its component.
func accessor(t *testing.T, doc map[string]any, bin []byte, n int) []float64 {
	t.Helper()
	accs := doc["accessors"].([]any)
	if n >= len(accs) {
		t.Fatalf("accessor %d of %d", n, len(accs))
	}
	a := accs[n].(map[string]any)
	views := doc["bufferViews"].([]any)
	v := views[int(a["bufferView"].(float64))].(map[string]any)
	off := int(num(v, "byteOffset"))
	count := int(a["count"].(float64))
	comp := int(a["componentType"].(float64))
	ncomp := map[string]int{"VEC3": 3, "VEC2": 2, "VEC4": 4, "SCALAR": 1}[a["type"].(string)]
	size := map[int]int{5126: 4, 5123: 2, 5125: 4}[comp]
	if off%size != 0 {
		t.Fatalf("accessor %d offset %d is not aligned to %d", n, off, size)
	}
	if off+count*ncomp*size > off+int(num(v, "byteLength")) || off+count*ncomp*size > len(bin) {
		t.Fatalf("accessor %d runs past its buffer view", n)
	}
	out := make([]float64, count*ncomp)
	for i := range out {
		at := off + i*size
		switch comp {
		case 5126:
			out[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(bin[at:])))
		case 5123:
			out[i] = float64(binary.LittleEndian.Uint16(bin[at:]))
		case 5125:
			out[i] = float64(binary.LittleEndian.Uint32(bin[at:]))
		}
	}
	return out
}

// A textured GLB carries positions with their bounds, normals, UVs, 16-bit indices for a small mesh, and the PNG
// embedded in the BIN chunk.
func TestWriteGLB(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.NRGBA{10, 20, 30, 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	quad := Primitive{
		Positions: []float32{0, 0, 0, 1, 0, 0, 0, 0, -1, 1, 0, -1},
		Normals:   []float32{0, 1, 0, 0, 1, 0, 0, 1, 0, 0, 1, 0},
		UVs:       []float32{0, 0, 1, 0, 0, 1, 1, 1},
		Indices:   []uint32{0, 1, 2, 1, 3, 2},
		Material:  &Material{Name: "t", TexturePNG: buf.Bytes()},
	}
	var glb bytes.Buffer
	if err := WriteGLB(&glb, Model{Name: "m", Meshes: []Mesh{{Name: "m", Prims: []Primitive{quad}}}}); err != nil {
		t.Fatal(err)
	}
	doc, bin := glbParts(t, glb.Bytes())
	if got := doc["asset"].(map[string]any)["version"]; got != "2.0" {
		t.Fatalf("asset version %v", got)
	}
	mats := doc["materials"].([]any)
	if len(mats) != 1 || mats[0].(map[string]any)["name"] != "t" {
		t.Fatalf("materials %v", mats)
	}
	if _, ok := mats[0].(map[string]any)["pbrMetallicRoughness"].(map[string]any)["baseColorTexture"]; !ok {
		t.Fatal("a textured material has no baseColorTexture")
	}
	imgs := doc["images"].([]any)
	if len(imgs) != 1 {
		t.Fatalf("images %v", imgs)
	}
	iv := doc["bufferViews"].([]any)[int(imgs[0].(map[string]any)["bufferView"].(float64))].(map[string]any)
	off := int(num(iv, "byteOffset"))
	n := int(num(iv, "byteLength"))
	if !bytes.Equal(bin[off:off+n], buf.Bytes()) {
		t.Fatal("the embedded image bytes differ from the PNG")
	}
	prim := doc["meshes"].([]any)[0].(map[string]any)["primitives"].([]any)[0].(map[string]any)
	attrs := prim["attributes"].(map[string]any)
	for _, k := range []string{"POSITION", "NORMAL", "TEXCOORD_0"} {
		if _, ok := attrs[k]; !ok {
			t.Fatalf("missing %s", k)
		}
	}
	pos := accessor(t, doc, bin, int(attrs["POSITION"].(float64)))
	if len(pos) != 12 || pos[0] != 0 || pos[8] != -1 || pos[11] != -1 {
		t.Fatalf("positions %v", pos)
	}
	acc := doc["accessors"].([]any)[int(attrs["POSITION"].(float64))].(map[string]any)
	if mn := acc["min"].([]any); len(mn) != 3 || mn[1].(float64) != 0 {
		t.Fatalf("position min %v", acc["min"])
	}
	if mx := acc["max"].([]any); len(mx) != 3 || mx[0].(float64) != 1 {
		t.Fatalf("position max %v", acc["max"])
	}
	idx := accessor(t, doc, bin, int(prim["indices"].(float64)))
	if len(idx) != 6 || idx[5] != 2 {
		t.Fatalf("indices %v", idx)
	}
	if comp := doc["accessors"].([]any)[int(prim["indices"].(float64))].(map[string]any)["componentType"]; int(comp.(float64)) != 5123 {
		t.Fatalf("small indices use component type %v, want 5123", comp)
	}

	// A flat-colour model writes no image and the default white when no colour is given.
	plain := Primitive{Positions: []float32{0, 0, 0, 1, 0, 0, 0, 0, -1}, Indices: []uint32{0, 1, 2}, Material: &Material{Name: "flat"}}
	glb.Reset()
	if err := WriteGLB(&glb, Model{Name: "p", Meshes: []Mesh{{Name: "p", Prims: []Primitive{plain}}}}); err != nil {
		t.Fatal(err)
	}
	doc, _ = glbParts(t, glb.Bytes())
	if _, ok := doc["images"]; ok {
		t.Fatal("an untextured model has an image")
	}
	factor := doc["materials"].([]any)[0].(map[string]any)["pbrMetallicRoughness"].(map[string]any)["baseColorFactor"].([]any)
	if len(factor) != 4 || factor[3].(float64) != 1 {
		t.Fatalf("base colour %v", factor)
	}

	// An empty model and a partial vertex list are refused rather than written as a broken GLB.
	if err := WriteGLB(&bytes.Buffer{}, Model{}); err == nil {
		t.Fatal("an empty model was written")
	}
	if err := WriteGLB(&bytes.Buffer{}, Model{Meshes: []Mesh{{Name: "x", Prims: []Primitive{{Positions: []float32{0, 0}}}}}}); err == nil {
		t.Fatal("a partial vertex was written")
	}
}

// The writer serves the model exporters too: several meshes and materials, vertex colours, and unsigned-int indices
// once a mesh passes 65535 vertices.
func TestWriteGLBManyPrimitives(t *testing.T) {
	colored := Primitive{
		Positions: []float32{0, 0, 0, 1, 0, 0, 0, 0, -1},
		Colors:    []float32{1, 0, 0, 1, 0, 1, 0, 1, 0, 0, 1, 1},
		Indices:   []uint32{0, 1, 2},
		Material:  &Material{Name: "mask", BaseColor: [4]float64{0.2, 0.3, 0.4, 0.5}, DoubleSided: true, AlphaMode: "MASK"},
	}
	// One index at 65536 needs a 65537-vertex mesh, which forces the 32-bit index type.
	positions := make([]float32, 65537*3)
	wide := Primitive{Positions: positions, Indices: []uint32{0, 1, 65536}}
	var buf bytes.Buffer
	if err := WriteGLB(&buf, Model{Name: "two", Meshes: []Mesh{
		{Name: "coloured", Prims: []Primitive{colored}},
		{Name: "wide", Prims: []Primitive{wide}},
	}}); err != nil {
		t.Fatal(err)
	}
	doc, bin := glbParts(t, buf.Bytes())
	if len(doc["meshes"].([]any)) != 2 || len(doc["nodes"].([]any)) != 2 {
		t.Fatalf("meshes %d, nodes %d", len(doc["meshes"].([]any)), len(doc["nodes"].([]any)))
	}
	if got := doc["scenes"].([]any)[0].(map[string]any)["name"]; got != "two" {
		t.Fatalf("scene name %v", got)
	}
	mat := doc["materials"].([]any)[0].(map[string]any)
	if mat["doubleSided"] != true || mat["alphaMode"] != "MASK" {
		t.Fatalf("material %v", mat)
	}
	if c := mat["pbrMetallicRoughness"].(map[string]any)["baseColorFactor"].([]any); len(c) != 4 || c[3].(float64) != 0.5 {
		t.Fatalf("base colour %v", c)
	}
	prim := doc["meshes"].([]any)[0].(map[string]any)["primitives"].([]any)[0].(map[string]any)
	colors := accessor(t, doc, bin, int(prim["attributes"].(map[string]any)["COLOR_0"].(float64)))
	if len(colors) != 12 || colors[1] != 0 {
		t.Fatalf("colours %v", colors)
	}
	widePrim := doc["meshes"].([]any)[1].(map[string]any)["primitives"].([]any)[0].(map[string]any)
	acc := doc["accessors"].([]any)[int(widePrim["indices"].(float64))].(map[string]any)
	if int(acc["componentType"].(float64)) != 5125 {
		t.Fatalf("a 65536 index uses component type %v", acc["componentType"])
	}
	if idx := accessor(t, doc, bin, int(widePrim["indices"].(float64))); idx[2] != 65536 {
		t.Fatalf("wide indices %v", idx)
	}
	// An index past the vertex list is refused rather than written as a broken mesh.
	bad := Primitive{Positions: []float32{0, 0, 0}, Indices: []uint32{0, 0, 1}}
	if err := WriteGLB(&bytes.Buffer{}, Model{Meshes: []Mesh{{Name: "bad", Prims: []Primitive{bad}}}}); err == nil {
		t.Fatal("an out-of-range index was written")
	}
}

// A texture larger than the cap is box-filtered down; a picture that already fits is kept byte for byte.
func TestShrink(t *testing.T) {
	big := image.NewNRGBA(image.Rect(0, 0, 1024, 512))
	for i := range big.Pix {
		big.Pix[i] = 200
	}
	got := shrink(big, 512)
	if got.Rect.Dx() != 512 || got.Rect.Dy() != 256 {
		t.Fatalf("shrank to %v", got.Rect)
	}
	if got.Pix[0] != 200 {
		t.Fatalf("pixel %d", got.Pix[0])
	}
	small := image.NewNRGBA(image.Rect(0, 0, 64, 32))
	if shrink(small, 512) != small {
		t.Fatal("a picture within the cap was copied")
	}
	// A tall picture is capped on its long side too.
	tall := image.NewNRGBA(image.Rect(0, 0, 256, 2048))
	got = shrink(tall, 512)
	if got.Rect.Dx() != 64 || got.Rect.Dy() != 512 {
		t.Fatalf("tall picture shrank to %v", got.Rect)
	}
}
