package scene3d

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
)

// Model is a small scene graph ready to be written as one GLB: named meshes, each a list of primitives, with an
// optional material (a base colour and an embedded PNG) per primitive. It is the shape all three exporters of this
// package produce; the viewer reads nothing else.
type Model struct {
	Name   string
	Meshes []Mesh
}

// Mesh is one node of the model.
type Mesh struct {
	Name  string
	Prims []Primitive
}

// Primitive is one draw call: triangles with optional normals, texture coordinates and per-vertex colours.
type Primitive struct {
	Positions []float32 // x, y, z
	Normals   []float32 // x, y, z; empty when the surface needs no shading data
	UVs       []float32 // u, v; empty when the material has no texture
	Colors    []float32 // r, g, b, a; empty when the model has no vertex colours
	Indices   []uint32
	Material  *Material
}

// Material is a glTF metallic-roughness material: flat colour, or that colour times an embedded PNG.
type Material struct {
	Name        string
	BaseColor   [4]float64 // nil (zero) means the glTF default, opaque white
	TexturePNG  []byte     // nil for a flat-colour material
	DoubleSided bool
	AlphaMode   string // "", "MASK" or "BLEND"; empty means OPAQUE
}

// WriteGLB encodes m as a binary glTF 2.0 file: one JSON chunk, one BIN chunk, every texture embedded, no external
// references. The bin packer aligns every buffer view to four bytes, the smallest alignment floats and integers
// need.
func WriteGLB(w io.Writer, m Model) error {
	if len(m.Meshes) == 0 {
		return errors.New("glb: the model has no mesh")
	}
	enc := &glbEncoder{}
	doc := gltfDoc{
		Asset:  gltfAsset{Version: "2.0", Generator: "forever-agent"},
		Scene:  0,
		Scenes: []gltfScene{{Name: m.Name, Nodes: make([]int, 0, len(m.Meshes))}},
		// An image is written once per distinct PNG and used by every material that carries it.
		Images:   []gltfImage{},
		Textures: []gltfTexture{},
		// Samplers are written once on first use.
		Accessors:   []gltfAccessor{},
		BufferViews: []gltfBufferView{},
		Materials:   []gltfMaterial{},
	}
	imageIndex := map[string]int{}
	textureIndex := map[int]int{}
	sampler := -1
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
			attrs := map[string]int{
				"POSITION": enc.vec3(&doc, prim.Positions, true),
			}
			if len(prim.Normals) > 0 {
				if len(prim.Normals) != len(prim.Positions) {
					return fmt.Errorf("glb: mesh %q primitive %d has %d normal values for %d position values", mesh.Name, pi, len(prim.Normals), len(prim.Positions))
				}
				attrs["NORMAL"] = enc.vec3(&doc, prim.Normals, false)
			}
			if len(prim.UVs) > 0 {
				if len(prim.UVs) != len(prim.Positions)/3*2 {
					return fmt.Errorf("glb: mesh %q primitive %d has %d uv values for %d vertices", mesh.Name, pi, len(prim.UVs), len(prim.Positions)/3)
				}
				attrs["TEXCOORD_0"] = enc.vec2(&doc, prim.UVs)
			}
			if len(prim.Colors) > 0 {
				if len(prim.Colors) != len(prim.Positions)/3*4 {
					return fmt.Errorf("glb: mesh %q primitive %d has %d colour values for %d vertices", mesh.Name, pi, len(prim.Colors), len(prim.Positions)/3)
				}
				attrs["COLOR_0"] = enc.vec4(&doc, prim.Colors)
			}
			matIdx := -1
			if prim.Material != nil {
				mat := *prim.Material
				gmat := gltfMaterial{Name: mat.Name, DoubleSided: mat.DoubleSided, AlphaMode: mat.AlphaMode}
				gmat.PBR.MetallicFactor, gmat.PBR.RoughnessFactor = 0, 1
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
				matIdx = len(doc.Materials)
				doc.Materials = append(doc.Materials, gmat)
			}
			gp := gltfPrimitive{Attributes: attrs, Indices: enc.indices(&doc, prim.Indices)}
			if matIdx >= 0 {
				gp.Material = &matIdx
			}
			gm.Primitives = append(gm.Primitives, gp)
		}
		doc.Nodes = append(doc.Nodes, gltfNode{Mesh: mi, Name: mesh.Name})
		doc.Scenes[0].Nodes = append(doc.Scenes[0].Nodes, mi)
		doc.Meshes = append(doc.Meshes, gm)
	}
	doc.Buffers = []gltfBuffer{{ByteLength: enc.bin.Len()}}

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

// floats stores a float32 slice.
func (e *glbEncoder) floats(doc *gltfDoc, v []float32, target int) int {
	data := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(data[i*4:], math.Float32bits(f))
	}
	return e.add(doc, data, target)
}

// vec3 stores a VEC3 accessor, computing the min and max glTF requires for positions.
func (e *glbEncoder) vec3(doc *gltfDoc, v []float32, bounds bool) int {
	view := e.floats(doc, v, 34962)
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
	view := e.floats(doc, v, 34962)
	doc.Accessors = append(doc.Accessors, gltfAccessor{BufferView: view, ComponentType: 5126, Count: len(v) / 2, Type: "VEC2"})
	return len(doc.Accessors) - 1
}

func (e *glbEncoder) vec4(doc *gltfDoc, v []float32) int {
	view := e.floats(doc, v, 34962)
	doc.Accessors = append(doc.Accessors, gltfAccessor{BufferView: view, ComponentType: 5126, Count: len(v) / 4, Type: "VEC4"})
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
	Accessors   []gltfAccessor   `json:"accessors"`
	BufferViews []gltfBufferView `json:"bufferViews"`
	Buffers     []gltfBuffer     `json:"buffers"`
}

type gltfAsset struct {
	Version   string `json:"version"`
	Generator string `json:"generator,omitempty"`
}

type gltfScene struct {
	Name  string `json:"name,omitempty"`
	Nodes []int  `json:"nodes"`
}

type gltfNode struct {
	Name string `json:"name,omitempty"`
	Mesh int    `json:"mesh"`
}

type gltfMesh struct {
	Name       string          `json:"name,omitempty"`
	Primitives []gltfPrimitive `json:"primitives"`
}

type gltfPrimitive struct {
	Attributes map[string]int `json:"attributes"`
	Indices    int            `json:"indices"`
	Material   *int           `json:"material,omitempty"`
}

type gltfMaterial struct {
	Name        string  `json:"name,omitempty"`
	PBR         gltfPBR `json:"pbrMetallicRoughness"`
	DoubleSided bool    `json:"doubleSided,omitempty"`
	AlphaMode   string  `json:"alphaMode,omitempty"`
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
