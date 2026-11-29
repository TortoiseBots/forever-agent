package scene3d

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
)

// The miniature GLB is glTF 2.0 binary with a skinned mesh: one joint node per M2 bone, an identity inverse bind
// matrix for each (the M2 bind pose is baked into the vertices), and one animation per named clip. The mesh node
// stands apart from the joint hierarchy so its world transform stays identity.

const (
	miniGLBComponentByte  = 5121 // UNSIGNED_BYTE
	miniGLBComponentShort = 5123 // UNSIGNED_SHORT
	miniGLBComponentFloat = 5126
	miniGLBComponentUint  = 5125
)

type miniGLBJSON struct {
	Asset       m2GLBAsset         `json:"asset"`
	Scene       int                `json:"scene"`
	Scenes      []m2GLBScene       `json:"scenes"`
	Nodes       []miniGLBNode      `json:"nodes"`
	Meshes      []m2GLBMesh        `json:"meshes"`
	Materials   []m2GLBMaterial    `json:"materials"`
	Skins       []miniGLBSkin      `json:"skins"`
	Animations  []miniGLBAnimation `json:"animations,omitempty"`
	Accessors   []m2GLBAccessor    `json:"accessors"`
	BufferViews []m2GLBBufferView  `json:"bufferViews"`
	Buffers     []m2GLBBuffer      `json:"buffers"`
	Textures    []m2GLBTexture     `json:"textures,omitempty"`
	Images      []m2GLBImage       `json:"images,omitempty"`
	Samplers    []m2GLBSampler     `json:"samplers,omitempty"`
}

type miniGLBNode struct {
	Name        string    `json:"name,omitempty"`
	Mesh        *int      `json:"mesh,omitempty"`
	Skin        *int      `json:"skin,omitempty"`
	Children    []int     `json:"children,omitempty"`
	Translation []float32 `json:"translation,omitempty"`
	Rotation    []float32 `json:"rotation,omitempty"`
	Scale       []float32 `json:"scale,omitempty"`
}

type miniGLBSkin struct {
	InverseBindMatrices int   `json:"inverseBindMatrices"`
	Joints              []int `json:"joints"`
	Skeleton            int   `json:"skeleton,omitempty"`
}

type miniGLBAnimation struct {
	Name     string           `json:"name"`
	Samplers []miniGLBSampler `json:"samplers"`
	Channels []miniGLBChannel `json:"channels"`
}

type miniGLBSampler struct {
	Input         int    `json:"input"`
	Output        int    `json:"output"`
	Interpolation string `json:"interpolation,omitempty"`
}

type miniGLBChannel struct {
	Sampler int                  `json:"sampler"`
	Target  miniGLBChannelTarget `json:"target"`
}

type miniGLBChannelTarget struct {
	Node int    `json:"node"`
	Path string `json:"path"`
}

func miniBuildGLB(src miniSource, a *miniAsset) ([]byte, error) {
	var bin bytes.Buffer
	g := &miniGLBJSON{
		Asset:  m2GLBAsset{Version: "2.0", Generator: "forever-agent scene3d minis"},
		Scene:  0,
		Scenes: []m2GLBScene{{}},
	}
	addView := func(payload []byte, target int) int {
		m2GLBPad4(&bin)
		view := len(g.BufferViews)
		g.BufferViews = append(g.BufferViews, m2GLBBufferView{Buffer: 0, ByteOffset: bin.Len(), ByteLength: len(payload), Target: target})
		bin.Write(payload)
		return view
	}
	addAccessor := func(payload []byte, component, count int, typ string, min, max []float32, target int) int {
		view := addView(payload, target)
		index := len(g.Accessors)
		g.Accessors = append(g.Accessors, m2GLBAccessor{
			BufferView: view, ComponentType: component, Count: count, Type: typ, Min: min, Max: max,
		})
		return index
	}

	verts := len(a.mesh.positions) / 3
	if verts == 0 {
		return nil, fmt.Errorf("no vertex")
	}
	posMin, posMax := m2GLBBounds(a.mesh.positions)
	posAccessor := addAccessor(m2GLBFloats(a.mesh.positions), miniGLBComponentFloat, verts, "VEC3", posMin, posMax, m2GLBTargetArray)
	normAccessor := addAccessor(m2GLBFloats(a.mesh.normals), miniGLBComponentFloat, verts, "VEC3", nil, nil, m2GLBTargetArray)
	uvAccessor := addAccessor(m2GLBFloats(a.mesh.uvs), miniGLBComponentFloat, verts, "VEC2", nil, nil, m2GLBTargetArray)
	jointType, jointBytes := miniGLBComponentByte, 1
	if len(a.bones) > 255 {
		jointType, jointBytes = miniGLBComponentShort, 2
	}
	jointData := make([]byte, verts*4*jointBytes)
	for i := range a.joints {
		for k := range 4 {
			if jointBytes == 1 {
				jointData[i*4+k] = byte(a.joints[i][k])
			} else {
				binary.LittleEndian.PutUint16(jointData[(i*4+k)*2:], a.joints[i][k])
			}
		}
	}
	jointAccessor := addAccessor(jointData, jointType, verts, "VEC4", nil, nil, m2GLBTargetArray)
	weightData := make([]float32, 0, verts*4)
	for _, w := range a.weights {
		weightData = append(weightData, w[0], w[1], w[2], w[3])
	}
	weightAccessor := addAccessor(m2GLBFloats(weightData), miniGLBComponentFloat, verts, "VEC4", nil, nil, m2GLBTargetArray)

	// Draw lists share one index array; each primitive is one accessor into it.
	var indexData []uint32
	offsets := make([]int, len(a.mesh.drawables))
	for i, d := range a.mesh.drawables {
		offsets[i] = len(indexData)
		indexData = append(indexData, d.indices...)
	}
	indexView := addView(m2GLBUint32s(indexData), m2GLBTargetElementArray)
	indexAccessor := len(g.Accessors)
	for _, d := range a.mesh.drawables {
		g.Accessors = append(g.Accessors, m2GLBAccessor{
			BufferView: indexView, ComponentType: miniGLBComponentUint, Count: len(d.indices), Type: "SCALAR",
		})
	}
	for i := range a.mesh.drawables {
		g.Accessors[indexAccessor+i].ByteOffset = offsets[i] * 4
	}

	images := map[uint32]int{}
	materials := map[m2MaterialKey]int{}
	primitives := make([]m2GLBPrimitive, 0, len(a.mesh.drawables))
	for i, d := range a.mesh.drawables {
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
			matIndex = miniAppendMaterial(g, key, ref)
			materials[key] = matIndex
		}
		primitives = append(primitives, m2GLBPrimitive{
			Attributes: map[string]int{
				"POSITION": posAccessor, "NORMAL": normAccessor, "TEXCOORD_0": uvAccessor,
				"JOINTS_0": jointAccessor, "WEIGHTS_0": weightAccessor,
			},
			Indices: indexAccessor + i, Material: matIndex,
		})
	}
	if len(g.Textures) > 0 {
		g.Samplers = []m2GLBSampler{{MagFilter: m2GLBFilterLinear, MinFilter: m2GLBFilterMipmap, WrapS: m2GLBWrapRepeat, WrapT: m2GLBWrapRepeat}}
	}

	// Bone nodes, then the separate mesh node.
	nBones := len(a.bones)
	roots := make([]int, 0, 4)
	for i := range a.bones {
		g.Nodes = append(g.Nodes, miniGLBNode{Name: fmt.Sprintf("bone %d", i)})
	}
	for i := range a.bones {
		parent := a.bones[i].parent
		if parent < 0 || parent >= nBones || parent == i || miniParentCycle(a.bones, i) {
			roots = append(roots, i)
			continue
		}
		g.Nodes[parent].Children = append(g.Nodes[parent].Children, i)
	}
	meshIndex, skinIndex := 0, 0
	meshNode := len(g.Nodes)
	g.Nodes = append(g.Nodes, miniGLBNode{Name: "mesh", Mesh: &meshIndex, Skin: &skinIndex})
	sceneNodes := append([]int{meshNode}, roots...)
	g.Scenes[0] = m2GLBScene{Nodes: sceneNodes}

	joints := make([]int, nBones)
	identity := make([]float32, nBones*16)
	for i := range joints {
		joints[i] = i
		identity[i*16], identity[i*16+5], identity[i*16+10], identity[i*16+15] = 1, 1, 1, 1
	}
	ibm := addAccessor(m2GLBFloats(identity), miniGLBComponentFloat, nBones, "MAT4", nil, nil, 0)
	skin := miniGLBSkin{InverseBindMatrices: ibm, Joints: joints}
	if len(roots) > 0 {
		skin.Skeleton = roots[0]
	}
	g.Skins = []miniGLBSkin{skin}

	for _, clip := range a.clips {
		anim := miniGLBAnimation{Name: clip.name}
		for _, ch := range clip.channels {
			if len(ch.times) == 0 || len(ch.values) == 0 || ch.node < 0 || ch.node >= nBones {
				continue
			}
			want := 3
			if ch.path == "rotation" {
				want = 4
			}
			if len(ch.values)%want != 0 || len(ch.values)/want != len(ch.times) {
				continue
			}
			input := addAccessor(m2GLBFloats(ch.times), miniGLBComponentFloat, len(ch.times), "SCALAR",
				[]float32{ch.times[0]}, []float32{ch.times[len(ch.times)-1]}, 0)
			typ := "VEC3"
			if want == 4 {
				typ = "VEC4"
			}
			output := addAccessor(m2GLBFloats(ch.values), miniGLBComponentFloat, len(ch.times), typ, nil, nil, 0)
			anim.Samplers = append(anim.Samplers, miniGLBSampler{Input: input, Output: output, Interpolation: "LINEAR"})
			anim.Channels = append(anim.Channels, miniGLBChannel{
				Sampler: len(anim.Samplers) - 1,
				Target:  miniGLBChannelTarget{Node: ch.node, Path: ch.path},
			})
		}
		if len(anim.Channels) > 0 {
			g.Animations = append(g.Animations, anim)
		}
	}

	g.Meshes = []m2GLBMesh{{Primitives: primitives}}
	if len(g.Materials) == 0 {
		return nil, fmt.Errorf("no material")
	}
	m2GLBPad4(&bin)
	g.Buffers = []m2GLBBuffer{{ByteLength: bin.Len()}}
	return miniGLBAssemble(g, bin.Bytes())
}

// miniParentCycle reports whether bone i's parent chain comes back to i; such a bone is a scene root instead of a
// child, so the node hierarchy stays a tree.
func miniParentCycle(bones []miniBone, i int) bool {
	seen := map[int]bool{i: true}
	for cur := bones[i].parent; cur >= 0 && cur < len(bones); cur = bones[cur].parent {
		if seen[cur] {
			return true
		}
		seen[cur] = true
		if len(seen) > len(bones) {
			return true
		}
	}
	return false
}

// miniAppendMaterial appends the glTF material for an M2 material; texture is nil for the neutral colour.
func miniAppendMaterial(g *miniGLBJSON, key m2MaterialKey, texture *m2GLBTextureRef) int {
	mat := m2GLBMaterial{PBR: m2GLBPBR{MetallicFactor: 0, RoughnessFactor: 0.9}}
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

func miniGLBAssemble(g *miniGLBJSON, bin []byte) ([]byte, error) {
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
