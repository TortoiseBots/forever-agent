package scene3d

import (
	"bytes"
	"fmt"
)

// m2BuildGLB turns the parsed mesh into a GLB. Textures are read from the client, downscaled and embedded as PNG; a
// texture that is missing, replaceable or cannot be decoded gives a neutral material instead of a failed model.
func m2BuildGLB(src m2Source, mesh *m2Mesh) ([]byte, error) {
	if len(mesh.positions) == 0 {
		return nil, fmt.Errorf("no vertex")
	}
	materials := make(map[m2MaterialInfo]*Material)
	model := Model{
		Name:   "m2",
		Meshes: []Mesh{{Name: "m2"}},
	}
	for _, d := range mesh.drawables {
		key := d.material
		mat, ok := materials[key]
		if !ok {
			mat = m2Material(src, key)
			materials[key] = mat
		}
		model.Meshes[0].Prims = append(model.Meshes[0].Prims, Primitive{
			Positions: mesh.positions,
			Normals:   mesh.normals,
			UVs:       mesh.uvs,
			Indices:   d.indices,
			Material:  mat,
		})
	}
	if len(model.Meshes[0].Prims) == 0 {
		return nil, fmt.Errorf("no material")
	}
	var buf bytes.Buffer
	if err := WriteGLB(&buf, model); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// m2Material builds the glTF material for one M2 material and its texture, or the neutral colour when the texture
// is not installed or does not decode.
func m2Material(src m2Source, key m2MaterialInfo) *Material {
	mat := &Material{
		Name:        fmt.Sprintf("m2_material_%d_%d", key.flags, key.blending),
		Roughness:   0.9,
		DoubleSided: key.flags&0x4 != 0,
	}
	switch {
	case key.blending == 1:
		cutoff := 0.5
		mat.AlphaMode = "MASK"
		mat.AlphaCutoff = &cutoff
	case key.blending >= 2:
		mat.AlphaMode = "BLEND"
	}
	if key.texture != 0 {
		if data, err := src.ReadFileDataID(key.texture); err == nil {
			if png, err := texturePNG(data); err == nil {
				mat.TexturePNG = png
			}
		}
	}
	if mat.TexturePNG == nil {
		mat.BaseColor = [4]float64{0.62, 0.62, 0.62, 1}
	}
	return mat
}
