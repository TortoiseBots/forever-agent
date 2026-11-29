package scene3d

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"

	"github.com/pjerra/forever-agent/internal/blp"
)

// The GLB the viewer loads is glTF 2.0 binary: one buffer holding the attribute arrays, the index array and the PNG
// textures, all four-byte aligned. The M2 itself is already in the scene frame after m2Parse, so the file is
// model-local with no node transform; the placement JSON puts it in the world.
const (
	m2GLBJSONChunk = 0x4E4F534A // "JSON"
	m2GLBBINChunk  = 0x004E4942 // "BIN\0"

	m2GLBMaxTexture = 512 // the longest side of an embedded texture, in pixels

	m2GLBComponentFloat = 5126 // FLOAT
	m2GLBComponentUint  = 5125 // UNSIGNED_INT

	m2GLBTargetArray        = 34962 // ARRAY_BUFFER
	m2GLBTargetElementArray = 34963 // ELEMENT_ARRAY_BUFFER

	m2GLBWrapRepeat   = 10497
	m2GLBFilterLinear = 9729
	m2GLBFilterMipmap = 9987
)

type m2GLBJSON struct {
	Asset       m2GLBAsset        `json:"asset"`
	Scene       int               `json:"scene"`
	Scenes      []m2GLBScene      `json:"scenes"`
	Nodes       []m2GLBNode       `json:"nodes"`
	Meshes      []m2GLBMesh       `json:"meshes"`
	Materials   []m2GLBMaterial   `json:"materials"`
	Accessors   []m2GLBAccessor   `json:"accessors"`
	BufferViews []m2GLBBufferView `json:"bufferViews"`
	Buffers     []m2GLBBuffer     `json:"buffers"`
	Textures    []m2GLBTexture    `json:"textures,omitempty"`
	Images      []m2GLBImage      `json:"images,omitempty"`
	Samplers    []m2GLBSampler    `json:"samplers,omitempty"`
}

type m2GLBAsset struct {
	Version   string `json:"version"`
	Generator string `json:"generator,omitempty"`
}

type m2GLBScene struct {
	Nodes []int `json:"nodes"`
}

type m2GLBNode struct {
	Mesh int `json:"mesh"`
}

type m2GLBMesh struct {
	Primitives []m2GLBPrimitive `json:"primitives"`
}

type m2GLBPrimitive struct {
	Attributes map[string]int `json:"attributes"`
	Indices    int            `json:"indices"`
	Material   int            `json:"material"`
}

type m2GLBMaterial struct {
	Name        string   `json:"name"`
	PBR         m2GLBPBR `json:"pbrMetallicRoughness"`
	AlphaMode   string   `json:"alphaMode,omitempty"`
	AlphaCutoff *float64 `json:"alphaCutoff,omitempty"`
	DoubleSided bool     `json:"doubleSided,omitempty"`
}

type m2GLBPBR struct {
	BaseColorFactor  []float64        `json:"baseColorFactor,omitempty"`
	BaseColorTexture *m2GLBTextureRef `json:"baseColorTexture,omitempty"`
	MetallicFactor   float64          `json:"metallicFactor"`
	RoughnessFactor  float64          `json:"roughnessFactor"`
}

type m2GLBTextureRef struct {
	Index int `json:"index"`
}

type m2GLBTexture struct {
	Sampler int `json:"sampler"`
	Source  int `json:"source"`
}

type m2GLBImage struct {
	BufferView int    `json:"bufferView"`
	MimeType   string `json:"mimeType"`
}

type m2GLBSampler struct {
	MagFilter int `json:"magFilter"`
	MinFilter int `json:"minFilter"`
	WrapS     int `json:"wrapS"`
	WrapT     int `json:"wrapT"`
}

type m2GLBAccessor struct {
	BufferView    int       `json:"bufferView"`
	ByteOffset    int       `json:"byteOffset,omitempty"`
	ComponentType int       `json:"componentType"`
	Count         int       `json:"count"`
	Type          string    `json:"type"`
	Min           []float32 `json:"min,omitempty"`
	Max           []float32 `json:"max,omitempty"`
}

type m2GLBBufferView struct {
	Buffer     int `json:"buffer"`
	ByteOffset int `json:"byteOffset,omitempty"`
	ByteLength int `json:"byteLength"`
	Target     int `json:"target,omitempty"`
}

type m2GLBBuffer struct {
	ByteLength int `json:"byteLength"`
}

// m2MaterialKey is a glTF material deduplicated by the M2 material it comes from and the texture actually embedded;
// texture is 0 for the neutral colour (no texture, a replaceable one, or one the install does not hold).
type m2MaterialKey struct {
	flags    uint16
	blending uint16
	texture  uint32
}

// m2BuildGLB turns the parsed mesh into a GLB. Textures are read from the client, downscaled and embedded as PNG; a
// texture that is missing, replaceable or cannot be decoded gives a neutral material instead of a failed model.
func m2BuildGLB(src m2Source, mesh *m2Mesh) ([]byte, error) {
	var bin bytes.Buffer
	g := &m2GLBJSON{
		Asset:  m2GLBAsset{Version: "2.0", Generator: "forever-agent scene3d"},
		Scene:  0,
		Scenes: []m2GLBScene{{Nodes: []int{0}}},
		Nodes:  []m2GLBNode{{Mesh: 0}},
	}
	// addView appends payload to the binary buffer and returns its bufferView index. Every view starts on a
	// four-byte boundary, which every accessor and image here needs.
	addView := func(payload []byte, target int) int {
		m2GLBPad4(&bin)
		view := len(g.BufferViews)
		g.BufferViews = append(g.BufferViews, m2GLBBufferView{
			Buffer: 0, ByteOffset: bin.Len(), ByteLength: len(payload), Target: target,
		})
		bin.Write(payload)
		return view
	}

	verts := len(mesh.positions) / 3
	if verts == 0 {
		return nil, fmt.Errorf("no vertex")
	}
	posView := addView(m2GLBFloats(mesh.positions), m2GLBTargetArray)
	min, max := m2GLBBounds(mesh.positions)
	g.Accessors = append(g.Accessors, m2GLBAccessor{
		BufferView: posView, ComponentType: m2GLBComponentFloat, Count: verts, Type: "VEC3", Min: min, Max: max,
	})
	posAccessor := len(g.Accessors) - 1
	normView := addView(m2GLBFloats(mesh.normals), m2GLBTargetArray)
	g.Accessors = append(g.Accessors, m2GLBAccessor{
		BufferView: normView, ComponentType: m2GLBComponentFloat, Count: verts, Type: "VEC3",
	})
	normAccessor := len(g.Accessors) - 1
	uvView := addView(m2GLBFloats(mesh.uvs), m2GLBTargetArray)
	g.Accessors = append(g.Accessors, m2GLBAccessor{
		BufferView: uvView, ComponentType: m2GLBComponentFloat, Count: verts, Type: "VEC2",
	})
	uvAccessor := len(g.Accessors) - 1

	// All draw lists share one index array; each primitive is one accessor into it.
	var indexData []uint32
	offsets := make([]int, len(mesh.drawables))
	for i, d := range mesh.drawables {
		offsets[i] = len(indexData)
		indexData = append(indexData, d.indices...)
	}
	indexView := addView(m2GLBUint32s(indexData), m2GLBTargetElementArray)
	indexAccessor := len(g.Accessors) // the index accessors come first in this block
	for _, d := range mesh.drawables {
		g.Accessors = append(g.Accessors, m2GLBAccessor{
			BufferView: indexView, ComponentType: m2GLBComponentUint, Count: len(d.indices), Type: "SCALAR",
		})
	}
	for i := range mesh.drawables {
		g.Accessors[indexAccessor+i].ByteOffset = offsets[i] * 4
	}

	// Images and materials are deduplicated: a doodad's batches often point at the same texture.
	images := map[uint32]int{} // texture FileDataID to image index; -1 once it does not decode
	materials := map[m2MaterialKey]int{}
	primitives := make([]m2GLBPrimitive, 0, len(mesh.drawables))
	for i, d := range mesh.drawables {
		imageIndex := -1
		if d.material.texture != 0 {
			index, seen := images[d.material.texture]
			if !seen {
				index = m2GLBAddImage(src, &g.BufferViews, &bin, &g.Images, d.material.texture)
				images[d.material.texture] = index
			}
			imageIndex = index
		}
		key := m2MaterialKey{flags: d.material.flags, blending: d.material.blending}
		if imageIndex >= 0 {
			key.texture = d.material.texture
		}
		matIndex, seen := materials[key]
		if !seen {
			var ref *m2GLBTextureRef
			if imageIndex >= 0 {
				g.Textures = append(g.Textures, m2GLBTexture{Sampler: 0, Source: imageIndex})
				ref = &m2GLBTextureRef{Index: len(g.Textures) - 1}
			}
			matIndex = m2GLBAppendMaterial(g, key, ref)
			materials[key] = matIndex
		}
		primitives = append(primitives, m2GLBPrimitive{
			Attributes: map[string]int{
				"POSITION":   posAccessor,
				"NORMAL":     normAccessor,
				"TEXCOORD_0": uvAccessor,
			},
			Indices:  indexAccessor + i,
			Material: matIndex,
		})
	}
	if len(g.Textures) > 0 {
		g.Samplers = []m2GLBSampler{{
			MagFilter: m2GLBFilterLinear, MinFilter: m2GLBFilterMipmap,
			WrapS: m2GLBWrapRepeat, WrapT: m2GLBWrapRepeat,
		}}
	}
	m2GLBPad4(&bin)
	g.Buffers = []m2GLBBuffer{{ByteLength: bin.Len()}}
	g.Meshes = []m2GLBMesh{{Primitives: primitives}}
	if len(g.Materials) == 0 {
		return nil, fmt.Errorf("no material")
	}
	return m2GLBAssemble(g, bin.Bytes())
}

// m2GLBAddImage decodes one BLP into a PNG and appends it to the buffer. It returns the image index, or -1 when the
// file is not installed or does not decode, which makes the material neutral.
func m2GLBAddImage(src m2Source, views *[]m2GLBBufferView, bin *bytes.Buffer, images *[]m2GLBImage, fdid uint32) int {
	data, err := src.ReadFileDataID(fdid)
	if err != nil {
		return -1
	}
	img, err := blp.Decode(data)
	if err != nil {
		return -1
	}
	img = m2Downscale(img, m2GLBMaxTexture)
	var pngData bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if enc.Encode(&pngData, img) != nil {
		return -1
	}
	m2GLBPad4(bin)
	view := len(*views)
	*views = append(*views, m2GLBBufferView{Buffer: 0, ByteOffset: bin.Len(), ByteLength: pngData.Len()})
	bin.Write(pngData.Bytes())
	*images = append(*images, m2GLBImage{BufferView: view, MimeType: "image/png"})
	return len(*images) - 1
}

// m2GLBAppendMaterial appends the glTF material for an M2 material; texture is nil for the neutral colour.
func m2GLBAppendMaterial(g *m2GLBJSON, key m2MaterialKey, texture *m2GLBTextureRef) int {
	mat := m2GLBMaterial{
		PBR: m2GLBPBR{MetallicFactor: 0, RoughnessFactor: 0.9},
	}
	if texture != nil {
		mat.PBR.BaseColorTexture = texture
	} else {
		mat.PBR.BaseColorFactor = []float64{0.62, 0.62, 0.62, 1}
	}
	switch {
	case key.blending == 1:
		mat.AlphaMode = "MASK"
		cutoff := 0.5
		mat.AlphaCutoff = &cutoff
	case key.blending >= 2:
		mat.AlphaMode = "BLEND"
	}
	mat.DoubleSided = key.flags&0x4 != 0
	g.Materials = append(g.Materials, mat)
	return len(g.Materials) - 1
}

// m2GLBAssemble serialises the JSON and binary chunks into a GLB file.
func m2GLBAssemble(g *m2GLBJSON, bin []byte) ([]byte, error) {
	jsonData, err := json.Marshal(g)
	if err != nil {
		return nil, err
	}
	for len(jsonData)%4 != 0 {
		jsonData = append(jsonData, ' ')
	}
	m2GLBPad4Bytes(&bin)
	total := 12 + 8 + len(jsonData) + 8 + len(bin)
	out := make([]byte, total)
	copy(out, "glTF")
	le := binary.LittleEndian
	le.PutUint32(out[4:], 2)
	le.PutUint32(out[8:], uint32(total))
	le.PutUint32(out[12:], uint32(len(jsonData)))
	le.PutUint32(out[16:], m2GLBJSONChunk)
	copy(out[20:], jsonData)
	at := 20 + len(jsonData)
	le.PutUint32(out[at:], uint32(len(bin)))
	le.PutUint32(out[at+4:], m2GLBBINChunk)
	copy(out[at+8:], bin)
	return out, nil
}

func m2GLBPad4(bin *bytes.Buffer) {
	for bin.Len()%4 != 0 {
		bin.WriteByte(0)
	}
}

func m2GLBPad4Bytes(b *[]byte) {
	for len(*b)%4 != 0 {
		*b = append(*b, 0)
	}
}

// m2GLBFloats packs float32 values little-endian, as glTF buffers store them.
func m2GLBFloats(v []float32) []byte {
	out := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(out[i*4:], math.Float32bits(f))
	}
	return out
}

func m2GLBUint32s(v []uint32) []byte {
	out := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(out[i*4:], x)
	}
	return out
}

// m2GLBBounds returns the per-axis minimum and maximum of an x, y, z list.
func m2GLBBounds(v []float32) (min, max []float32) {
	if len(v) < 3 {
		return []float32{0, 0, 0}, []float32{0, 0, 0}
	}
	min = []float32{v[0], v[1], v[2]}
	max = []float32{v[0], v[1], v[2]}
	for i := 0; i+2 < len(v); i += 3 {
		for k := range 3 {
			if v[i+k] < min[k] {
				min[k] = v[i+k]
			}
			if v[i+k] > max[k] {
				max[k] = v[i+k]
			}
		}
	}
	return min, max
}

// m2Downscale resamples an NRGBA image so its longest side is max, averaging the source pixels of each output pixel.
// A texture already within max is returned as it is.
func m2Downscale(img *image.NRGBA, max int) *image.NRGBA {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	if w <= max && h <= max {
		return img
	}
	long := w
	if h > w {
		long = h
	}
	tw := int(math.Round(float64(w) * float64(max) / float64(long)))
	th := int(math.Round(float64(h) * float64(max) / float64(long)))
	tw, th = max2Int(1, tw), max2Int(1, th)
	out := image.NewNRGBA(image.Rect(0, 0, tw, th))
	for y := range th {
		y0, y1 := y*h/th, (y+1)*h/th
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := range tw {
			x0, x1 := x*w/tw, (x+1)*w/tw
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, b, a, n int
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					c := img.NRGBAAt(sx, sy)
					r += int(c.R)
					g += int(c.G)
					b += int(c.B)
					a += int(c.A)
					n++
				}
			}
			out.SetNRGBA(x, y, color.NRGBA{uint8(r / n), uint8(g / n), uint8(b / n), uint8(a / n)})
		}
	}
	return out
}

func max2Int(a, b int) int {
	if a > b {
		return a
	}
	return b
}
