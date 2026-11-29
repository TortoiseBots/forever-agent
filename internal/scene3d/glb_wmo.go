package scene3d

// The GLB writer for one merged WMO: the client's render batches become glTF primitives grouped by WMO material, the
// textures are decoded from BLP and embedded as PNG, and every vertex attribute is written in the model-local scene
// frame (x north, y up, z east).

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"

	"github.com/pjerra/forever-agent/internal/blp"
)

const (
	wmoTextureMax = 512
	wmoPosTarget  = 34962 // ARRAY_BUFFER
	wmoIdxTarget  = 34963 // ELEMENT_ARRAY_BUFFER

	wmoComponentFloat = 5126
	wmoComponentUbyte = 5121
	wmoComponentUint  = 5125
)

// wmoMesh is the merged geometry of every group of one root, in scene coordinates.
type wmoMesh struct {
	positions       []float32 // x, y, z
	normals         []float32
	uvs             []float32 // u, v
	colors          []uint8   // r, g, b, a
	usesColors      bool
	indexByMaterial map[int][]uint32
}

// wmoTri is one renderable triangle of a group, in the group's own vertex indices.
type wmoTri struct {
	a, b, c uint32
	mat     int
}

// buildWMOMesh reads each group GFID names and merges its renderable triangles.
func buildWMOMesh(src wmoSource, root *wmoRoot) (*wmoMesh, error) {
	m := &wmoMesh{indexByMaterial: make(map[int][]uint32)}
	for _, fdid := range root.groupFDIDs {
		data, err := src.ReadFileDataID(fdid)
		if err != nil {
			return nil, fmt.Errorf("group FileDataID %d: %w", fdid, err)
		}
		if err := m.addGroup(data); err != nil {
			return nil, fmt.Errorf("group FileDataID %d: %w", fdid, err)
		}
	}
	return m, nil
}

// addGroup appends one group's vertices and its renderable triangles. Collision-only triangles (the MOPY material
// 0xff, or no F_RENDER) are left out; the client's vertex winding is counter-clockwise in a right-handed frame, so the
// scene conversion keeps it and the indices need no swap.
func (m *wmoMesh) addGroup(data []byte) error {
	p, err := wmoGroupPayload(data)
	if err != nil {
		return err
	}
	if len(p) < 68 {
		return errors.New("MOGP header truncated")
	}
	var movt, movi, movx, monr, motv, mocv, mopy, mpy2, moba []byte
	walkWMOChunks(p[68:], func(id string, d []byte) {
		switch id {
		case "MOVT":
			movt = d
		case "MOVI":
			movi = d
		case "MOVX":
			movx = d
		case "MONR":
			if monr == nil {
				monr = d
			}
		case "MOTV":
			if motv == nil {
				motv = d
			}
		case "MOCV":
			if mocv == nil {
				mocv = d
			}
		case "MOPY":
			mopy = d
		case "MPY2":
			mpy2 = d
		case "MOBA":
			moba = d
		}
	})
	n := len(movt) / 12
	if n == 0 {
		return nil
	}
	render, mat := wmoPolyHeader(mopy, mpy2)
	idx := func(i int) (uint32, bool) {
		if len(movi) >= i*2+2 {
			return uint32(wmoU16(movi, i*2)), true
		}
		if len(movx) >= i*4+4 {
			return wmoU32(movx, i*4), true
		}
		return 0, false
	}
	var tris []wmoTri
	seen := make([]bool, len(render))
	addTri := func(t int) {
		if t < 0 || t >= len(render) || seen[t] || !render[t] {
			return
		}
		a, ok := idx(3 * t)
		if !ok {
			return
		}
		b, ok := idx(3*t + 1)
		if !ok {
			return
		}
		c, ok := idx(3*t + 2)
		if !ok {
			return
		}
		if a >= uint32(n) || b >= uint32(n) || c >= uint32(n) {
			return
		}
		seen[t] = true
		tris = append(tris, wmoTri{a: a, b: b, c: c, mat: mat[t]})
	}
	if len(moba) >= 24 {
		for o := 0; o+24 <= len(moba); o += 24 {
			start, count := int(wmoU32(moba, o+12)), int(wmoU16(moba, o+16))
			for i := start; i+2 < start+count; i += 3 {
				addTri(i / 3)
			}
		}
	} else {
		for t := range len(render) {
			addTri(t)
		}
	}
	if len(tris) == 0 {
		return nil
	}

	pos := make([]float32, n*3)
	for i := range n {
		pos[i*3] = float32(-wmoF32(movt, i*12))
		pos[i*3+1] = float32(wmoF32(movt, i*12+8))
		pos[i*3+2] = float32(wmoF32(movt, i*12+4))
	}
	var nrm []float32
	if len(monr) >= n*12 {
		nrm = make([]float32, n*3)
		for i := range n {
			nrm[i*3] = float32(-wmoF32(monr, i*12))
			nrm[i*3+1] = float32(wmoF32(monr, i*12+8))
			nrm[i*3+2] = float32(wmoF32(monr, i*12+4))
		}
	} else {
		nrm = wmoFaceNormals(pos, tris, n)
	}
	uv := make([]float32, n*2)
	if len(motv) >= n*8 {
		for i := range n {
			uv[i*2] = float32(wmoF32(motv, i*8))
			uv[i*2+1] = float32(wmoF32(motv, i*8+4))
		}
	}
	col := make([]uint8, n*4)
	for i := range col {
		col[i] = 255
	}
	if len(mocv) >= n*4 {
		m.usesColors = true
		for i := range n {
			col[i*4] = mocv[i*4+2]
			col[i*4+1] = mocv[i*4+1]
			col[i*4+2] = mocv[i*4]
			col[i*4+3] = mocv[i*4+3]
		}
	}

	base := uint32(len(m.positions) / 3)
	m.positions = append(m.positions, pos...)
	m.normals = append(m.normals, nrm...)
	m.uvs = append(m.uvs, uv...)
	m.colors = append(m.colors, col...)
	for _, t := range tris {
		m.indexByMaterial[t.mat] = append(m.indexByMaterial[t.mat], base+t.a, base+t.b, base+t.c)
	}
	return nil
}

// wmoPolyHeader reads the per-triangle flags and material of a group. MPY2 (a 16-bit pair) is the newer list; MOPY is
// the 8-bit one. A triangle renders when F_RENDER (0x20) is set and its material is not the collision sentinel. A group
// with neither list (an antiportal, say) has no renderable triangle and contributes nothing.
func wmoPolyHeader(mopy, mpy2 []byte) ([]bool, []int) {
	if len(mopy) >= 2 {
		n := len(mopy) / 2
		render := make([]bool, n)
		mat := make([]int, n)
		for i := range n {
			f, material := mopy[i*2], int(mopy[i*2+1])
			render[i] = f&0x20 != 0 && material != 0xff
			mat[i] = material
		}
		return render, mat
	}
	if len(mpy2) >= 4 {
		n := len(mpy2) / 4
		render := make([]bool, n)
		mat := make([]int, n)
		for i := range n {
			f, material := wmoU16(mpy2, i*4), int(wmoU16(mpy2, i*4+2))
			render[i] = f&0x20 != 0 && material != 0xffff
			mat[i] = material
		}
		return render, mat
	}
	return nil, nil
}

// wmoFaceNormals computes smooth normals in the scene frame for groups without MONR, so an unlit-looking model is a
// data problem, not a missing attribute.
func wmoFaceNormals(pos []float32, tris []wmoTri, n int) []float32 {
	nrm := make([]float32, n*3)
	for _, t := range tris {
		i0, i1, i2 := int(t.a)*3, int(t.b)*3, int(t.c)*3
		e1x, e1y, e1z := pos[i1]-pos[i0], pos[i1+1]-pos[i0+1], pos[i1+2]-pos[i0+2]
		e2x, e2y, e2z := pos[i2]-pos[i0], pos[i2+1]-pos[i0+1], pos[i2+2]-pos[i0+2]
		x := e1y*e2z - e1z*e2y
		y := e1z*e2x - e1x*e2z
		z := e1x*e2y - e1y*e2x
		for _, i := range []int{i0, i1, i2} {
			nrm[i] += x
			nrm[i+1] += y
			nrm[i+2] += z
		}
	}
	for i := 0; i < len(nrm); i += 3 {
		l := math.Sqrt(float64(nrm[i]*nrm[i] + nrm[i+1]*nrm[i+1] + nrm[i+2]*nrm[i+2]))
		if l == 0 {
			nrm[i+1] = 1
			continue
		}
		nrm[i] = float32(float64(nrm[i]) / l)
		nrm[i+1] = float32(float64(nrm[i+1]) / l)
		nrm[i+2] = float32(float64(nrm[i+2]) / l)
	}
	return nrm
}

// wmoGroupPayload finds the MOGP chunk of a group file, also through the MD21 wrapper some builds use.
func wmoGroupPayload(data []byte) ([]byte, error) {
	var mogp, md21 []byte
	walkWMOChunks(data, func(id string, d []byte) {
		switch id {
		case "MOGP":
			if mogp == nil {
				mogp = d
			}
		case "MD21":
			if md21 == nil {
				md21 = d
			}
		}
	})
	if mogp == nil && md21 != nil {
		walkWMOChunks(md21, func(id string, d []byte) {
			if id == "MOGP" && mogp == nil {
				mogp = d
			}
		})
	}
	if mogp == nil {
		return nil, errors.New("no MOGP chunk")
	}
	return mogp, nil
}

// glTF 2.0 document. Only the members the export writes are declared.
type wmoGLBDoc struct {
	Asset       wmoGLBAsset        `json:"asset"`
	Scene       int                `json:"scene"`
	Scenes      []wmoGLBScene      `json:"scenes"`
	Nodes       []wmoGLBNode       `json:"nodes"`
	Meshes      []wmoGLBMesh       `json:"meshes,omitempty"`
	Materials   []wmoGLBMaterial   `json:"materials,omitempty"`
	Textures    []wmoGLBTexture    `json:"textures,omitempty"`
	Images      []wmoGLBImage      `json:"images,omitempty"`
	Samplers    []wmoGLBSampler    `json:"samplers,omitempty"`
	Accessors   []wmoGLBAccessor   `json:"accessors,omitempty"`
	BufferViews []wmoGLBBufferView `json:"bufferViews,omitempty"`
	Buffers     []wmoGLBBuffer     `json:"buffers,omitempty"`
}

type wmoGLBAsset struct {
	Version   string `json:"version"`
	Generator string `json:"generator"`
}

type wmoGLBScene struct {
	Nodes []int `json:"nodes"`
}

type wmoGLBNode struct {
	Name string `json:"name,omitempty"`
	Mesh *int   `json:"mesh,omitempty"`
}

type wmoGLBMesh struct {
	Primitives []wmoGLBPrimitive `json:"primitives"`
}

type wmoGLBPrimitive struct {
	Attributes map[string]int `json:"attributes"`
	Indices    int            `json:"indices"`
	Material   int            `json:"material"`
	Mode       int            `json:"mode"`
}

type wmoGLBMaterial struct {
	Name                 string     `json:"name,omitempty"`
	PBRMetallicRoughness *wmoGLBPBR `json:"pbrMetallicRoughness,omitempty"`
	DoubleSided          bool       `json:"doubleSided,omitempty"`
	AlphaMode            string     `json:"alphaMode,omitempty"`
	AlphaCutoff          *float64   `json:"alphaCutoff,omitempty"`
}

type wmoGLBPBR struct {
	BaseColorTexture *wmoGLBTextureRef `json:"baseColorTexture,omitempty"`
	BaseColorFactor  *[4]float64       `json:"baseColorFactor,omitempty"`
	MetallicFactor   float64           `json:"metallicFactor"`
	RoughnessFactor  float64           `json:"roughnessFactor"`
}

type wmoGLBTextureRef struct {
	Index int `json:"index"`
}

type wmoGLBTexture struct {
	Sampler int `json:"sampler"`
	Source  int `json:"source"`
}

type wmoGLBImage struct {
	BufferView int    `json:"bufferView"`
	MimeType   string `json:"mimeType"`
}

type wmoGLBSampler struct {
	MagFilter int `json:"magFilter"`
	MinFilter int `json:"minFilter"`
	WrapS     int `json:"wrapS"`
	WrapT     int `json:"wrapT"`
}

type wmoGLBAccessor struct {
	BufferView    int       `json:"bufferView"`
	ComponentType int       `json:"componentType"`
	Count         int       `json:"count"`
	Type          string    `json:"type"`
	Normalized    bool      `json:"normalized,omitempty"`
	Min           []float64 `json:"min,omitempty"`
	Max           []float64 `json:"max,omitempty"`
}

type wmoGLBBufferView struct {
	Buffer     int `json:"buffer"`
	ByteOffset int `json:"byteOffset,omitempty"`
	ByteLength int `json:"byteLength"`
	Target     int `json:"target,omitempty"`
}

type wmoGLBBuffer struct {
	ByteLength int `json:"byteLength"`
}

// buildWMOGlb writes the merged mesh as one GLB with the WMO textures embedded. A root with no renderable triangle
// still gets a valid scene with an empty node.
func buildWMOGlb(src wmoSource, root *wmoRoot, m *wmoMesh) ([]byte, error) {
	name := fmt.Sprintf("wmo_%d", root.fdid)
	doc := wmoGLBDoc{
		Asset:  wmoGLBAsset{Version: "2.0", Generator: "forever-agent scene3d"},
		Scenes: []wmoGLBScene{{Nodes: []int{0}}},
		Nodes:  []wmoGLBNode{{Name: name}},
	}
	ids := m.sortedMaterialIDs()
	if len(ids) == 0 {
		return marshalWMOGlb(doc, nil)
	}
	var bin []byte
	var views []wmoGLBBufferView
	add := func(data []byte, target int) int {
		for len(bin)%4 != 0 {
			bin = append(bin, 0)
		}
		views = append(views, wmoGLBBufferView{ByteLength: len(data), ByteOffset: len(bin), Target: target})
		bin = append(bin, data...)
		return len(views) - 1
	}

	min := [3]float64{math.Inf(1), math.Inf(1), math.Inf(1)}
	max := [3]float64{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
	for i := 0; i+2 < len(m.positions); i += 3 {
		for k := range 3 {
			v := float64(m.positions[i+k])
			min[k] = math.Min(min[k], v)
			max[k] = math.Max(max[k], v)
		}
	}
	posView := add(wmoFloatsToBytes(m.positions), wmoPosTarget)
	doc.Accessors = append(doc.Accessors, wmoGLBAccessor{
		BufferView: posView, ComponentType: wmoComponentFloat, Count: len(m.positions) / 3, Type: "VEC3",
		Min: min[:], Max: max[:],
	})
	nrmView := add(wmoFloatsToBytes(m.normals), wmoPosTarget)
	doc.Accessors = append(doc.Accessors, wmoGLBAccessor{
		BufferView: nrmView, ComponentType: wmoComponentFloat, Count: len(m.normals) / 3, Type: "VEC3",
	})
	uvView := add(wmoFloatsToBytes(m.uvs), wmoPosTarget)
	doc.Accessors = append(doc.Accessors, wmoGLBAccessor{
		BufferView: uvView, ComponentType: wmoComponentFloat, Count: len(m.uvs) / 2, Type: "VEC2",
	})
	attrs := map[string]int{"POSITION": 0, "NORMAL": 1, "TEXCOORD_0": 2}
	if m.usesColors {
		colView := add(m.colors, wmoPosTarget)
		doc.Accessors = append(doc.Accessors, wmoGLBAccessor{
			BufferView: colView, ComponentType: wmoComponentUbyte, Count: len(m.colors) / 4, Type: "VEC4", Normalized: true,
		})
		attrs["COLOR_0"] = 3
	}

	textures := make(map[uint32]int)
	texture := func(fdid uint32) (int, bool) {
		if t, ok := textures[fdid]; ok {
			return t, true
		}
		data, err := wmoTexturePNG(src, fdid)
		if err != nil {
			return 0, false
		}
		view := add(data, 0)
		imageIndex := len(doc.Images)
		doc.Images = append(doc.Images, wmoGLBImage{BufferView: view, MimeType: "image/png"})
		index := len(doc.Textures)
		doc.Textures = append(doc.Textures, wmoGLBTexture{Source: imageIndex})
		textures[fdid] = index
		return index, true
	}

	var prims []wmoGLBPrimitive
	for _, id := range ids {
		indices := m.indexByMaterial[id]
		view := add(wmoUintsToBytes(indices), wmoIdxTarget)
		accessor := len(doc.Accessors)
		doc.Accessors = append(doc.Accessors, wmoGLBAccessor{
			BufferView: view, ComponentType: wmoComponentUint, Count: len(indices), Type: "SCALAR",
		})
		var wm wmoMaterial
		if id >= 0 && id < len(root.materials) {
			wm = root.materials[id]
		}
		material := wmoGLBMaterial{
			Name:        fmt.Sprintf("%s_material_%d", name, id),
			DoubleSided: wm.flags&0x4 != 0,
			PBRMetallicRoughness: &wmoGLBPBR{
				MetallicFactor:  0,
				RoughnessFactor: 1,
			},
		}
		switch wm.blend {
		case 0:
		case 1:
			cutoff := 0.5
			material.AlphaMode = "MASK"
			material.AlphaCutoff = &cutoff
		default:
			material.AlphaMode = "BLEND"
		}
		if wm.texture != 0 {
			if t, ok := texture(wm.texture); ok {
				material.PBRMetallicRoughness.BaseColorTexture = &wmoGLBTextureRef{Index: t}
			}
		}
		if material.PBRMetallicRoughness.BaseColorTexture == nil {
			// The material's diffuse colour is the client's own tint for a material without a texture; it keeps a
			// client install that lacks the texture (a streamed install holds only what it has downloaded) readable.
			factor := [4]float64{
				float64(wm.diffuse[2]) / 255,
				float64(wm.diffuse[1]) / 255,
				float64(wm.diffuse[0]) / 255,
				float64(wm.diffuse[3]) / 255,
			}
			if factor[3] == 0 {
				factor[3] = 1
			}
			material.PBRMetallicRoughness.BaseColorFactor = &factor
		}
		materialIndex := len(doc.Materials)
		doc.Materials = append(doc.Materials, material)
		prims = append(prims, wmoGLBPrimitive{Attributes: attrs, Indices: accessor, Material: materialIndex, Mode: 4})
	}
	if len(doc.Textures) > 0 {
		doc.Samplers = []wmoGLBSampler{{MagFilter: 9729, MinFilter: 9987, WrapS: 10497, WrapT: 10497}}
		for i := range doc.Textures {
			doc.Textures[i].Sampler = 0
		}
	}
	meshIndex := 0
	doc.Meshes = []wmoGLBMesh{{Primitives: prims}}
	doc.Nodes[0].Mesh = &meshIndex
	doc.BufferViews = views
	doc.Buffers = []wmoGLBBuffer{{ByteLength: len(bin)}}
	return marshalWMOGlb(doc, bin)
}

// wmoTexturePNG decodes one BLP and returns a PNG of at most wmoTextureMax pixels on its longer side.
func wmoTexturePNG(src wmoSource, fdid uint32) ([]byte, error) {
	data, err := src.ReadFileDataID(fdid)
	if err != nil {
		return nil, err
	}
	img, err := blp.Decode(data)
	if err != nil {
		return nil, err
	}
	img = downscaleWMO(img, wmoTextureMax)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// downscaleWMO box-filters an image down to max pixels on its longer side; a smaller image is returned unchanged.
func downscaleWMO(src *image.NRGBA, max int) *image.NRGBA {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	if w <= max && h <= max {
		return src
	}
	nw, nh := max, max
	if w >= h {
		nh = max * h / w
	} else {
		nw = max * w / h
	}
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	for y := range nh {
		y0, y1 := y*h/nh, (y+1)*h/nh
		for x := range nw {
			x0, x1 := x*w/nw, (x+1)*w/nw
			var r, g, b, a uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					o := src.PixOffset(sx, sy)
					r += uint64(src.Pix[o])
					g += uint64(src.Pix[o+1])
					b += uint64(src.Pix[o+2])
					a += uint64(src.Pix[o+3])
				}
			}
			n := uint64((x1 - x0) * (y1 - y0))
			o := dst.PixOffset(x, y)
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = byte(r/n), byte(g/n), byte(b/n), byte(a/n)
		}
	}
	return dst
}

func wmoFloatsToBytes(v []float32) []byte {
	b := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	return b
}

func wmoUintsToBytes(v []uint32) []byte {
	b := make([]byte, len(v)*4)
	for i, u := range v {
		binary.LittleEndian.PutUint32(b[i*4:], u)
	}
	return b
}

// marshalWMOGlb frames the JSON and binary chunks of a glTF 2.0 binary. The JSON chunk is padded with spaces and the BIN
// chunk with zeroes to four-byte boundaries, as the format requires.
func marshalWMOGlb(doc wmoGLBDoc, bin []byte) ([]byte, error) {
	j, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	for len(j)%4 != 0 {
		j = append(j, ' ')
	}
	hasBin := len(bin) > 0
	for len(bin)%4 != 0 {
		bin = append(bin, 0)
	}
	total := 12 + 8 + len(j)
	if hasBin {
		total += 8 + len(bin)
	}
	out := make([]byte, total)
	le := binary.LittleEndian
	le.PutUint32(out, 0x46546c67) // "glTF"
	le.PutUint32(out[4:], 2)
	le.PutUint32(out[8:], uint32(total))
	at := 12
	le.PutUint32(out[at:], uint32(len(j)))
	le.PutUint32(out[at+4:], 0x4e4f534a) // "JSON"
	at += 8
	copy(out[at:], j)
	at += len(j)
	if hasBin {
		le.PutUint32(out[at:], uint32(len(bin)))
		le.PutUint32(out[at+4:], 0x004e4942) // "BIN\0"
		at += 8
		copy(out[at:], bin)
	}
	return out, nil
}
