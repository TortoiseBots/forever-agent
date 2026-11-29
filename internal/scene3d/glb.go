package scene3d

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"unsafe"
)

// Model is a small scene graph ready to be written as one GLB. It is the shape every exporter of this package
// produces: terrain tiles (one mesh per tile chunk), WMO groups (one mesh per render group), static M2s (one mesh)
// and skinned minis (a bone hierarchy plus one skinned mesh). The viewer reads nothing else.
type Model struct {
	Name   string
	Extras any
	Meshes []Mesh
	// Nodes is an explicit node graph. When it is empty the writer makes one node per mesh, which is all the
	// static exporters need.
	Nodes      []Node
	SceneNodes []int
	Skins      []Skin
	Animations []Animation
}

// Mesh is one node of the model.
type Mesh struct {
	Name   string
	Prims  []Primitive
	Extras any
}

// Primitive is one draw call: triangles with optional normals, texture coordinates, per-vertex colours and skin
// weights. Joints is four joint indices per vertex; it is empty for an unskinned mesh.
type Primitive struct {
	Positions []float32 // x, y, z
	Normals   []float32 // x, y, z; empty when the surface needs no shading data
	UVs       []float32 // u, v; empty when the material has no texture
	Colors    []float32 // r, g, b, a; empty when the model has no vertex colours
	Joints    []uint16  // four per vertex; empty when the mesh is unskinned
	Weights   []float32 // four per vertex; required when Joints is set
	Indices   []uint32
	Material  *Material
	Extras    any
}

// Material is a glTF metallic-roughness material: flat colour, or that colour times an embedded PNG.
type Material struct {
	Name        string
	BaseColor   [4]float64 // nil (zero) means the glTF default, opaque white
	TexturePNG  []byte     // nil for a flat-colour material
	DoubleSided bool
	AlphaMode   string   // "", "MASK" or "BLEND"; empty means OPAQUE
	AlphaCutoff *float64 // with MASK; nil means the glTF default of 0.5
	Roughness   float64  // 0 means the glTF default of 1
}

// Node is one glTF node: a mesh, a joint of a skin, or both.
type Node struct {
	Name        string
	Mesh        *int
	Skin        *int
	Children    []int
	Translation []float32
	Rotation    []float32
	Scale       []float32
	Extras      any
}

// Skin binds a skinned mesh's joints to its skeleton. InverseBindMatrices is 16 floats per joint.
type Skin struct {
	InverseBindMatrices []float32
	Joints              []int
	Skeleton            int
}

// Animation is one named clip. A sampler's Output holds 3 floats per key (translation, scale) or 4 (rotation),
// decided by the channel path that uses it.
type Animation struct {
	Name     string
	Samplers []AnimSampler
	Channels []AnimChannel
}

// AnimSampler is one animation sampler's key data.
type AnimSampler struct {
	Input  []float32 // seconds, ascending
	Output []float32
}

// AnimChannel names the node and property a sampler drives.
type AnimChannel struct {
	Sampler int
	Node    int
	Path    string // "translation", "rotation" or "scale"
}

// materialKey deduplicates identical materials so a merged WMO does not repeat the same texture per primitive.
type materialKey struct {
	name        string
	baseColor   [4]float64
	texture     string
	doubleSided bool
	alphaMode   string
	alphaCutoff float64
	hasCutoff   bool
	roughness   float64
}

// WriteGLB encodes m as a binary glTF 2.0 file: one JSON chunk, one BIN chunk, every texture embedded, no external
// references. The bin packer aligns every buffer view to four bytes, the smallest alignment floats and integers
// need.
func WriteGLB(w io.Writer, m Model) error {
	if len(m.Meshes) == 0 && len(m.Nodes) == 0 {
		return errors.New("glb: the model has no mesh")
	}
	enc := &glbEncoder{}
	doc := gltfDoc{
		Asset:  gltfAsset{Version: "2.0", Generator: "forever-agent"},
		Scene:  0,
		Scenes: []gltfScene{{Name: m.Name, Extras: m.Extras}},
	}
	imageIndex := map[string]int{}
	textureIndex := map[int]int{}
	materialIndex := map[materialKey]int{}
	// A merged WMO and a miniature share one vertex array between all their primitives; encoding it once per
	// primitive would multiply the file by the primitive count. Key on the backing array and its length.
	type arrayKey struct {
		data   uintptr
		length int
		bounds bool
	}
	key := func(v []float32) arrayKey {
		return arrayKey{data: uintptr(unsafe.Pointer(unsafe.SliceData(v))), length: len(v)}
	}
	positions := map[arrayKey]int{}
	normals := map[arrayKey]int{}
	uvs := map[arrayKey]int{}
	colors := map[arrayKey]int{}
	weights := map[arrayKey]int{}
	type jointKey struct {
		data   uintptr
		length int
	}
	jointSets := map[jointKey]int{}
	sampler := -1
	addMaterial := func(mat Material) (int, error) {
		key := materialKey{
			name:        mat.Name,
			baseColor:   mat.BaseColor,
			doubleSided: mat.DoubleSided,
			alphaMode:   mat.AlphaMode,
			roughness:   mat.Roughness,
		}
		if mat.TexturePNG != nil {
			key.texture = string(mat.TexturePNG)
		}
		if mat.AlphaCutoff != nil {
			key.alphaCutoff, key.hasCutoff = *mat.AlphaCutoff, true
		}
		if index, ok := materialIndex[key]; ok {
			return index, nil
		}
		gmat := gltfMaterial{Name: mat.Name, DoubleSided: mat.DoubleSided, AlphaMode: mat.AlphaMode, AlphaCutoff: mat.AlphaCutoff}
		gmat.PBR.MetallicFactor, gmat.PBR.RoughnessFactor = 0, 1
		if mat.Roughness != 0 {
			gmat.PBR.RoughnessFactor = mat.Roughness
		}
		if mat.TexturePNG != nil {
			img, ok := imageIndex[string(mat.TexturePNG)]
			if !ok {
				img = len(doc.Images)
				imageIndex[string(mat.TexturePNG)] = img
				doc.Images = append(doc.Images, gltfImage{BufferView: enc.bytes(&doc, mat.TexturePNG), MIMEType: "image/png"})
			}
			tex, ok := textureIndex[img]
			if !ok {
				if sampler < 0 {
					sampler = len(doc.Samplers)
					doc.Samplers = append(doc.Samplers, gltfSampler{MagFilter: 9729, MinFilter: 9987, WrapS: 33071, WrapT: 33071})
				}
				tex = len(doc.Textures)
				textureIndex[img] = tex
				doc.Textures = append(doc.Textures, gltfTexture{Sampler: sampler, Source: img})
			}
			gmat.PBR.BaseColorTexture = &gltfTextureRef{Index: tex}
		} else {
			c := mat.BaseColor
			if c == [4]float64{} {
				c = [4]float64{1, 1, 1, 1}
			}
			gmat.PBR.BaseColorFactor = []float64{c[0], c[1], c[2], c[3]}
		}
		index := len(doc.Materials)
		doc.Materials = append(doc.Materials, gmat)
		materialIndex[key] = index
		return index, nil
	}

	for mi, mesh := range m.Meshes {
		if len(mesh.Prims) == 0 {
			return fmt.Errorf("glb: mesh %q has no primitive", mesh.Name)
		}
		gm := gltfMesh{Name: mesh.Name}
		for pi, prim := range mesh.Prims {
			if len(prim.Positions) == 0 || len(prim.Indices) == 0 {
				return fmt.Errorf("glb: mesh %q primitive %d is empty", mesh.Name, pi)
			}
			if len(prim.Positions)%3 != 0 || len(prim.Indices)%3 != 0 {
				return fmt.Errorf("glb: mesh %q primitive %d has a partial vertex or triangle", mesh.Name, pi)
			}
			verts := len(prim.Positions) / 3
			for _, i := range prim.Indices {
				if int(i) >= verts {
					return fmt.Errorf("glb: mesh %q primitive %d names vertex %d of %d", mesh.Name, pi, i, verts)
				}
			}
			pk := key(prim.Positions)
			pk.bounds = true
			posAccessor, ok := positions[pk]
			if !ok {
				posAccessor = enc.vec3(&doc, prim.Positions, true)
				positions[pk] = posAccessor
			}
			attrs := map[string]int{
				"POSITION": posAccessor,
			}
			if len(prim.Normals) > 0 {
				if len(prim.Normals) != len(prim.Positions) {
					return fmt.Errorf("glb: mesh %q primitive %d has %d normal values for %d position values", mesh.Name, pi, len(prim.Normals), len(prim.Positions))
				}
				nk := key(prim.Normals)
				accessor, ok := normals[nk]
				if !ok {
					accessor = enc.vec3(&doc, prim.Normals, false)
					normals[nk] = accessor
				}
				attrs["NORMAL"] = accessor
			}
			if len(prim.UVs) > 0 {
				if len(prim.UVs) != verts*2 {
					return fmt.Errorf("glb: mesh %q primitive %d has %d uv values for %d vertices", mesh.Name, pi, len(prim.UVs), verts)
				}
				uk := key(prim.UVs)
				accessor, ok := uvs[uk]
				if !ok {
					accessor = enc.vec2(&doc, prim.UVs)
					uvs[uk] = accessor
				}
				attrs["TEXCOORD_0"] = accessor
			}
			if len(prim.Colors) > 0 {
				if len(prim.Colors) != verts*4 {
					return fmt.Errorf("glb: mesh %q primitive %d has %d colour values for %d vertices", mesh.Name, pi, len(prim.Colors), verts)
				}
				ck := key(prim.Colors)
				accessor, ok := colors[ck]
				if !ok {
					accessor = enc.vec4(&doc, prim.Colors)
					colors[ck] = accessor
				}
				attrs["COLOR_0"] = accessor
			}
			if len(prim.Joints) > 0 {
				if len(prim.Joints) != verts*4 || len(prim.Weights) != verts*4 {
					return fmt.Errorf("glb: mesh %q primitive %d has %d joint and %d weight values for %d vertices", mesh.Name, pi, len(prim.Joints), len(prim.Weights), verts)
				}
				jk := jointKey{data: uintptr(unsafe.Pointer(unsafe.SliceData(prim.Joints))), length: len(prim.Joints)}
				accessor, ok := jointSets[jk]
				if !ok {
					accessor = enc.joints(&doc, prim.Joints)
					jointSets[jk] = accessor
				}
				attrs["JOINTS_0"] = accessor
				wk := key(prim.Weights)
				accessor, ok = weights[wk]
				if !ok {
					accessor = enc.vec4(&doc, prim.Weights)
					weights[wk] = accessor
				}
				attrs["WEIGHTS_0"] = accessor
			}
			matIdx := -1
			if prim.Material != nil {
				index, err := addMaterial(*prim.Material)
				if err != nil {
					return err
				}
				matIdx = index
			}
			gp := gltfPrimitive{Attributes: attrs, Indices: enc.indices(&doc, prim.Indices), Mode: 4, Extras: prim.Extras}
			if matIdx >= 0 {
				gp.Material = &matIdx
			}
			gm.Primitives = append(gm.Primitives, gp)
		}
		doc.Meshes = append(doc.Meshes, gm)
		if len(m.Nodes) == 0 {
			mi := mi
			doc.Nodes = append(doc.Nodes, gltfNode{Name: mesh.Name, Mesh: &mi, Extras: mesh.Extras})
		}
	}

	for _, skin := range m.Skins {
		if len(skin.InverseBindMatrices)%16 != 0 || len(skin.InverseBindMatrices)/16 != len(skin.Joints) {
			return fmt.Errorf("glb: a skin has %d inverse bind values for %d joints", len(skin.InverseBindMatrices), len(skin.Joints))
		}
		for _, j := range skin.Joints {
			if j < 0 || j >= len(m.Nodes) {
				return fmt.Errorf("glb: a skin names joint node %d of %d", j, len(m.Nodes))
			}
		}
		ibm := enc.floats(&doc, skin.InverseBindMatrices, 0)
		doc.Accessors[ibm].Type = "MAT4"
		doc.Accessors[ibm].Count = len(skin.Joints)
		doc.Skins = append(doc.Skins, gltfSkin{
			InverseBindMatrices: ibm,
			Joints:              skin.Joints,
			Skeleton:            skin.Skeleton,
		})
	}

	for _, anim := range m.Animations {
		if len(anim.Channels) == 0 {
			continue
		}
		ga := gltfAnimation{Name: anim.Name}
		for _, s := range anim.Samplers {
			if len(s.Input) < 1 || len(s.Output) == 0 || len(s.Output)%len(s.Input) != 0 {
				return fmt.Errorf("glb: animation %q has %d keys and %d values", anim.Name, len(s.Input), len(s.Output))
			}
			per := len(s.Output) / len(s.Input)
			if per != 3 && per != 4 {
				return fmt.Errorf("glb: animation %q has %d values per key", anim.Name, per)
			}
			typ := "VEC3"
			if per == 4 {
				typ = "VEC4"
			}
			input := enc.floats(&doc, s.Input, 0)
			doc.Accessors[input].Min = []float32{s.Input[0]}
			doc.Accessors[input].Max = []float32{s.Input[len(s.Input)-1]}
			output := enc.floats(&doc, s.Output, 0)
			doc.Accessors[output].Type = typ
			doc.Accessors[output].Count = len(s.Input)
			ga.Samplers = append(ga.Samplers, gltfAnimSampler{Input: input, Output: output, Interpolation: "LINEAR"})
		}
		for _, ch := range anim.Channels {
			if ch.Sampler < 0 || ch.Sampler >= len(ga.Samplers) {
				return fmt.Errorf("glb: animation %q channel names sampler %d of %d", anim.Name, ch.Sampler, len(ga.Samplers))
			}
			if ch.Node < 0 || ch.Node >= len(m.Nodes) {
				return fmt.Errorf("glb: animation %q channel names node %d of %d", anim.Name, ch.Node, len(m.Nodes))
			}
			ga.Channels = append(ga.Channels, gltfChannel{
				Sampler: ch.Sampler,
				Target:  gltfChannelTarget{Node: ch.Node, Path: ch.Path},
			})
		}
		doc.Animations = append(doc.Animations, ga)
	}

	if len(m.Nodes) > 0 {
		for _, n := range m.Nodes {
			doc.Nodes = append(doc.Nodes, gltfNode{
				Name: n.Name, Mesh: n.Mesh, Skin: n.Skin, Children: n.Children,
				Translation: n.Translation, Rotation: n.Rotation, Scale: n.Scale, Extras: n.Extras,
			})
		}
	}
	sceneNodes := m.SceneNodes
	if len(sceneNodes) == 0 {
		if len(m.Nodes) > 0 {
			for i := range m.Nodes {
				sceneNodes = append(sceneNodes, i)
			}
		} else {
			for i := range m.Meshes {
				sceneNodes = append(sceneNodes, i)
			}
		}
	}
	for _, n := range sceneNodes {
		if n < 0 || n >= len(doc.Nodes) {
			return fmt.Errorf("glb: the scene names node %d of %d", n, len(doc.Nodes))
		}
	}
	doc.Scenes[0].Nodes = sceneNodes
	doc.Buffers = []gltfBuffer{{ByteLength: len(pad(enc.bin.Bytes(), 0))}}

	js, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("glb: encode the JSON chunk: %w", err)
	}
	js = pad(js, ' ')
	bin := pad(enc.bin.Bytes(), 0)
	total := 12 + 8 + len(js) + 8 + len(bin)
	var head [12]byte
	binary.LittleEndian.PutUint32(head[0:], 0x46546C67) // "glTF"
	binary.LittleEndian.PutUint32(head[4:], 2)
	binary.LittleEndian.PutUint32(head[8:], uint32(total))
	if _, err := w.Write(head[:]); err != nil {
		return err
	}
	if err := writeChunk(w, js, 0x4E4F534A); err != nil { // "JSON"
		return err
	}
	return writeChunk(w, bin, 0x004E4942) // "BIN\0"
}

// writeChunk writes a GLB chunk: its length, its type and its already padded body.
func writeChunk(w io.Writer, body []byte, kind uint32) error {
	var h [8]byte
	binary.LittleEndian.PutUint32(h[0:], uint32(len(body)))
	binary.LittleEndian.PutUint32(h[4:], kind)
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(body)
	return err
}

// pad rounds b up to a four-byte boundary with fill (a space for JSON, zero for BIN).
func pad(b []byte, fill byte) []byte {
	if n := len(b) % 4; n != 0 {
		b = append(b, bytes.Repeat([]byte{fill}, 4-n)...)
	}
	return b
}

// glbEncoder appends data to the BIN chunk and records its buffer view and accessor.
type glbEncoder struct {
	bin bytes.Buffer
}

// add records data as a buffer view, padded to four bytes, and returns the view index.
func (e *glbEncoder) add(doc *gltfDoc, data []byte, target int) int {
	if n := e.bin.Len() % 4; n != 0 {
		e.bin.Write(bytes.Repeat([]byte{0}, 4-n))
	}
	view := gltfBufferView{Buffer: 0, ByteOffset: e.bin.Len(), ByteLength: len(data), Target: target}
	e.bin.Write(data)
	doc.BufferViews = append(doc.BufferViews, view)
	return len(doc.BufferViews) - 1
}

// bytes stores a PNG.
func (e *glbEncoder) bytes(doc *gltfDoc, data []byte) int { return e.add(doc, data, 0) }

// floats stores a float32 array as a scalar accessor; the caller may widen the type for vectors.
func (e *glbEncoder) floats(doc *gltfDoc, v []float32, target int) int {
	view := e.floatView(doc, v, target)
	doc.Accessors = append(doc.Accessors, gltfAccessor{BufferView: view, ComponentType: 5126, Count: len(v), Type: "SCALAR"})
	return len(doc.Accessors) - 1
}

// floatView stores a float32 array as a buffer view, for a vector accessor the caller describes.
func (e *glbEncoder) floatView(doc *gltfDoc, v []float32, target int) int {
	data := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(data[i*4:], math.Float32bits(f))
	}
	return e.add(doc, data, target)
}

// vec3 stores a VEC3 accessor, computing the min and max glTF requires for positions.
func (e *glbEncoder) vec3(doc *gltfDoc, v []float32, bounds bool) int {
	view := e.floatView(doc, v, 34962)
	acc := gltfAccessor{BufferView: view, ComponentType: 5126, Count: len(v) / 3, Type: "VEC3"}
	if bounds {
		acc.Min = make([]float32, 3)
		acc.Max = make([]float32, 3)
		for i := range 3 {
			acc.Min[i] = float32(math.Inf(1))
			acc.Max[i] = float32(math.Inf(-1))
		}
		for i := 0; i+2 < len(v); i += 3 {
			for k := range 3 {
				acc.Min[k] = min(acc.Min[k], v[i+k])
				acc.Max[k] = max(acc.Max[k], v[i+k])
			}
		}
	}
	doc.Accessors = append(doc.Accessors, acc)
	return len(doc.Accessors) - 1
}

func (e *glbEncoder) vec2(doc *gltfDoc, v []float32) int {
	view := e.floatView(doc, v, 34962)
	doc.Accessors = append(doc.Accessors, gltfAccessor{BufferView: view, ComponentType: 5126, Count: len(v) / 2, Type: "VEC2"})
	return len(doc.Accessors) - 1
}

func (e *glbEncoder) vec4(doc *gltfDoc, v []float32) int {
	view := e.floatView(doc, v, 34962)
	doc.Accessors = append(doc.Accessors, gltfAccessor{BufferView: view, ComponentType: 5126, Count: len(v) / 4, Type: "VEC4"})
	return len(doc.Accessors) - 1
}

// joints stores four joint indices per vertex, as bytes when every joint fits.
func (e *glbEncoder) joints(doc *gltfDoc, v []uint16) int {
	wide := false
	for _, j := range v {
		if j > math.MaxUint8 {
			wide = true
			break
		}
	}
	component := 5121
	var data []byte
	if wide {
		component = 5123
		data = make([]byte, len(v)*2)
		for i, j := range v {
			binary.LittleEndian.PutUint16(data[i*2:], j)
		}
	} else {
		data = make([]byte, len(v))
		for i, j := range v {
			data[i] = byte(j)
		}
	}
	view := e.add(doc, data, 34962)
	doc.Accessors = append(doc.Accessors, gltfAccessor{BufferView: view, ComponentType: component, Count: len(v) / 4, Type: "VEC4"})
	return len(doc.Accessors) - 1
}

// indices stores a triangle list, as unsigned short when every index fits, unsigned int otherwise.
func (e *glbEncoder) indices(doc *gltfDoc, v []uint32) int {
	wide := false
	for _, i := range v {
		if i > math.MaxUint16 {
			wide = true
			break
		}
	}
	var data []byte
	component := 5123
	if wide {
		component = 5125
		data = make([]byte, len(v)*4)
		for i, x := range v {
			binary.LittleEndian.PutUint32(data[i*4:], x)
		}
	} else {
		data = make([]byte, len(v)*2)
		for i, x := range v {
			binary.LittleEndian.PutUint16(data[i*2:], uint16(x))
		}
	}
	view := e.add(doc, data, 34963)
	doc.Accessors = append(doc.Accessors, gltfAccessor{BufferView: view, ComponentType: component, Count: len(v), Type: "SCALAR"})
	return len(doc.Accessors) - 1
}

type gltfDoc struct {
	Asset       gltfAsset        `json:"asset"`
	Scene       int              `json:"scene"`
	Scenes      []gltfScene      `json:"scenes"`
	Nodes       []gltfNode       `json:"nodes"`
	Meshes      []gltfMesh       `json:"meshes"`
	Materials   []gltfMaterial   `json:"materials,omitempty"`
	Textures    []gltfTexture    `json:"textures,omitempty"`
	Images      []gltfImage      `json:"images,omitempty"`
	Samplers    []gltfSampler    `json:"samplers,omitempty"`
	Skins       []gltfSkin       `json:"skins,omitempty"`
	Animations  []gltfAnimation  `json:"animations,omitempty"`
	Accessors   []gltfAccessor   `json:"accessors"`
	BufferViews []gltfBufferView `json:"bufferViews"`
	Buffers     []gltfBuffer     `json:"buffers"`
}

type gltfAsset struct {
	Version   string `json:"version"`
	Generator string `json:"generator,omitempty"`
}

type gltfScene struct {
	Name   string `json:"name,omitempty"`
	Nodes  []int  `json:"nodes"`
	Extras any    `json:"extras,omitempty"`
}

type gltfNode struct {
	Name        string    `json:"name,omitempty"`
	Mesh        *int      `json:"mesh,omitempty"`
	Skin        *int      `json:"skin,omitempty"`
	Children    []int     `json:"children,omitempty"`
	Translation []float32 `json:"translation,omitempty"`
	Rotation    []float32 `json:"rotation,omitempty"`
	Scale       []float32 `json:"scale,omitempty"`
	Extras      any       `json:"extras,omitempty"`
}

type gltfMesh struct {
	Name       string          `json:"name,omitempty"`
	Primitives []gltfPrimitive `json:"primitives"`
}

type gltfPrimitive struct {
	Attributes map[string]int `json:"attributes"`
	Indices    int            `json:"indices"`
	Material   *int           `json:"material,omitempty"`
	Mode       int            `json:"mode,omitempty"`
	Extras     any            `json:"extras,omitempty"`
}

type gltfMaterial struct {
	Name        string   `json:"name,omitempty"`
	PBR         gltfPBR  `json:"pbrMetallicRoughness"`
	DoubleSided bool     `json:"doubleSided,omitempty"`
	AlphaMode   string   `json:"alphaMode,omitempty"`
	AlphaCutoff *float64 `json:"alphaCutoff,omitempty"`
}

type gltfPBR struct {
	BaseColorFactor  []float64       `json:"baseColorFactor,omitempty"`
	BaseColorTexture *gltfTextureRef `json:"baseColorTexture,omitempty"`
	MetallicFactor   float64         `json:"metallicFactor"`
	RoughnessFactor  float64         `json:"roughnessFactor"`
}

type gltfTextureRef struct {
	Index int `json:"index"`
}

type gltfTexture struct {
	Sampler int `json:"sampler"`
	Source  int `json:"source"`
}

type gltfImage struct {
	BufferView int    `json:"bufferView"`
	MIMEType   string `json:"mimeType"`
}

type gltfSampler struct {
	MagFilter int `json:"magFilter,omitempty"`
	MinFilter int `json:"minFilter,omitempty"`
	WrapS     int `json:"wrapS,omitempty"`
	WrapT     int `json:"wrapT,omitempty"`
}

type gltfSkin struct {
	InverseBindMatrices int   `json:"inverseBindMatrices"`
	Joints              []int `json:"joints"`
	Skeleton            int   `json:"skeleton,omitempty"`
}

type gltfAnimation struct {
	Name     string            `json:"name"`
	Samplers []gltfAnimSampler `json:"samplers"`
	Channels []gltfChannel     `json:"channels"`
}

type gltfAnimSampler struct {
	Input         int    `json:"input"`
	Output        int    `json:"output"`
	Interpolation string `json:"interpolation,omitempty"`
}

type gltfChannel struct {
	Sampler int               `json:"sampler"`
	Target  gltfChannelTarget `json:"target"`
}

type gltfChannelTarget struct {
	Node int    `json:"node"`
	Path string `json:"path"`
}

type gltfAccessor struct {
	BufferView    int       `json:"bufferView"`
	ComponentType int       `json:"componentType"`
	Count         int       `json:"count"`
	Type          string    `json:"type"`
	Min           []float32 `json:"min,omitempty"`
	Max           []float32 `json:"max,omitempty"`
}

type gltfBufferView struct {
	Buffer     int `json:"buffer"`
	ByteOffset int `json:"byteOffset,omitempty"`
	ByteLength int `json:"byteLength"`
	Target     int `json:"target,omitempty"`
}

type gltfBuffer struct {
	ByteLength int `json:"byteLength"`
}
