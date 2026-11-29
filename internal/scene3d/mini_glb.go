package scene3d

import (
	"bytes"
	"fmt"
)

// The miniature GLB is glTF 2.0 binary with a skinned mesh: one joint node per M2 bone, an identity inverse bind
// matrix for each (the M2 bind pose is baked into the vertices), and one animation per named clip. The mesh node
// stands apart from the joint hierarchy so its world transform stays identity.
func miniBuildGLB(src miniSource, a *miniAsset) ([]byte, error) {
	verts := len(a.mesh.positions) / 3
	if verts == 0 {
		return nil, fmt.Errorf("no vertex")
	}
	if len(a.joints) != verts || len(a.weights) != verts {
		return nil, fmt.Errorf("%d joint and %d weight rows for %d vertices", len(a.joints), len(a.weights), verts)
	}
	joints := make([]uint16, 0, verts*4)
	weights := make([]float32, 0, verts*4)
	for i := range verts {
		joints = append(joints, a.joints[i][:]...)
		weights = append(weights, a.weights[i][:]...)
	}

	materials := make(map[m2MaterialInfo]*Material)
	model := Model{Name: "mini", Meshes: []Mesh{{Name: "mini"}}}
	for _, d := range a.mesh.drawables {
		mat, ok := materials[d.material]
		if !ok {
			mat = m2Material(src, d.material)
			materials[d.material] = mat
		}
		model.Meshes[0].Prims = append(model.Meshes[0].Prims, Primitive{
			Positions: a.mesh.positions,
			Normals:   a.mesh.normals,
			UVs:       a.mesh.uvs,
			Joints:    joints,
			Weights:   weights,
			Indices:   d.indices,
			Material:  mat,
		})
	}
	if len(model.Meshes[0].Prims) == 0 {
		return nil, fmt.Errorf("no material")
	}

	// Bone nodes, then the separate mesh node.
	nBones := len(a.bones)
	roots := make([]int, 0, 4)
	model.Nodes = make([]Node, nBones, nBones+1)
	for i := range a.bones {
		model.Nodes[i].Name = fmt.Sprintf("bone %d", i)
	}
	for i := range a.bones {
		parent := a.bones[i].parent
		if parent < 0 || parent >= nBones || parent == i || miniParentCycle(a.bones, i) {
			roots = append(roots, i)
			continue
		}
		model.Nodes[parent].Children = append(model.Nodes[parent].Children, i)
	}
	meshIndex, skinIndex := 0, 0
	model.Nodes = append(model.Nodes, Node{Name: "mesh", Mesh: &meshIndex, Skin: &skinIndex})
	model.SceneNodes = append([]int{nBones}, roots...)

	jointList := make([]int, nBones)
	identity := make([]float32, nBones*16)
	for i := range jointList {
		jointList[i] = i
		identity[i*16], identity[i*16+5], identity[i*16+10], identity[i*16+15] = 1, 1, 1, 1
	}
	skin := Skin{InverseBindMatrices: identity, Joints: jointList}
	if len(roots) > 0 {
		skin.Skeleton = roots[0]
	}
	model.Skins = []Skin{skin}

	for _, clip := range a.clips {
		anim := Animation{Name: clip.name}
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
			anim.Samplers = append(anim.Samplers, AnimSampler{Input: ch.times, Output: ch.values})
			anim.Channels = append(anim.Channels, AnimChannel{
				Sampler: len(anim.Samplers) - 1,
				Node:    ch.node,
				Path:    ch.path,
			})
		}
		if len(anim.Channels) > 0 {
			model.Animations = append(model.Animations, anim)
		}
	}

	var buf bytes.Buffer
	if err := WriteGLB(&buf, model); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// miniParentCycle reports whether bone i's parent chain comes back to i; such a bone is a scene root instead of a
// child, so the node hierarchy stays a tree.
func miniParentCycle(bones []miniBone, i int) bool {
	seen := 0
	for p := bones[i].parent; p >= 0 && p < len(bones) && seen <= len(bones); p = bones[p].parent {
		if p == i {
			return true
		}
		seen++
	}
	return false
}
