package scene3d

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"github.com/pjerra/forever-agent/internal/casc"
)

// The modern M2 carries its legacy MD20 model in an MD21 chunk of a small container; the skin (the vertex lookup,
// index lists, submeshes and batches) is a separate file named by the SFID chunk, and the texture FileDataIDs come
// from the TXID chunk in the same order as the model's texture array.
//
// Only the bind-pose geometry is read here: positions, normals and the first UV set of the M2 vertex array, the
// submeshes and batches of skin level 0, and the batch material (for the blend mode and the two-sided flag). Bones,
// animations, particles and ribbons are not needed for a static prop and are not decoded.
const (
	m2VertexSize   = 48 // M2Vertex: pos float3, bone weights 4 bytes, bone indices 4 bytes, normal float3, uv float2 x2
	m2TextureSize  = 16 // M2Texture: type, flags, filename length, filename offset
	m2MaterialSize = 4  // M2Material: flags, blending mode

	m2HeaderSize      = 136 // the MD20 fields through the texture lookup table
	m2SkinHeaderSize  = 48  // magic, five arrays, bone count
	m2SkinSectionSize = 48
	m2SkinBatchSize   = 24

	// The MD20 header fields used, as byte offsets from the start of the MD20 data (wowdev M2/WotLK, the same
	// prefix in every later version).
	m2OffVersion       = 4
	m2OffVertexCount   = 60
	m2OffVertices      = 64
	m2OffTextureCount  = 80
	m2OffTextures      = 84
	m2OffMaterialCount = 112
	m2OffMaterials     = 116
	m2OffTexLookupLen  = 128
	m2OffTexLookup     = 132

	m2MaxTriangles = 50000 // a prop above this is no doodad; the export refuses it and the caller moves on
)

// ExportM2 writes the static bind-pose mesh of one M2 as a binary glTF file under outDir/m2/<fdid>.glb. outDir is
// the map's asset folder (the one holding index.json). A file already there is left alone, so a rerun is cheap.
//
// Textures are decoded from the client and embedded as PNG, downscaled to at most 512 px. A replaceable texture
// (creature skin, hair, ...) and a texture the install does not hold get a neutral material colour instead; neither
// fails the export. A model with more than m2MaxTriangles triangles is refused with an error, as is one that cannot
// be read. Particle and ribbon data is ignored.
func ExportM2(st *casc.Storage, fdid uint32, outDir string) error {
	return exportM2(st, fdid, outDir)
}

// m2Source is the part of the CASC storage the exporter reads, so tests can feed it synthetic files.
type m2Source interface {
	ReadFileDataID(id uint32) ([]byte, error)
}

func exportM2(src m2Source, fdid uint32, outDir string) error {
	if fdid == 0 {
		return errors.New("scene3d: M2 file id 0")
	}
	out := filepath.Join(outDir, "m2", fmt.Sprintf("%d.glb", fdid))
	if fi, err := os.Stat(out); err == nil && fi.Mode().IsRegular() {
		return nil
	}
	data, err := src.ReadFileDataID(fdid)
	if err != nil {
		return fmt.Errorf("scene3d: M2 %d: %w", fdid, err)
	}
	mesh, err := m2Parse(src, data)
	if err != nil {
		return fmt.Errorf("scene3d: M2 %d: %w", fdid, err)
	}
	triangles := 0
	for _, d := range mesh.drawables {
		triangles += len(d.indices) / 3
	}
	if triangles > m2MaxTriangles {
		return fmt.Errorf("scene3d: M2 %d: %d triangles, more than the %d a doodad may have", fdid, triangles, m2MaxTriangles)
	}
	glb, err := m2BuildGLB(src, mesh)
	if err != nil {
		return fmt.Errorf("scene3d: M2 %d: %w", fdid, err)
	}
	if err := m2WriteFile(out, glb); err != nil {
		return fmt.Errorf("scene3d: M2 %d: %w", fdid, err)
	}
	return nil
}

// m2Mesh is the geometry and the draw list of one model, in the viewer's scene frame: x north, y up, z east
// (a position is (x, z, -y) of the client's x, y, z).
type m2Mesh struct {
	positions []float32 // x, y, z per vertex
	normals   []float32 // x, y, z per vertex, unit length
	uvs       []float32 // u, v per vertex
	drawables []m2Drawable
}

type m2Drawable struct {
	indices  []uint32 // indices into m2Mesh's vertices
	material m2MaterialInfo
}

type m2MaterialInfo struct {
	flags    uint16 // M2Material.flags: 0x4 is two-sided
	blending uint16 // M2Material.blendingMode: 0 opaque, 1 alpha test, 2 and up blended
	texture  uint32 // texture FileDataID; 0 for a neutral material
}

// ErrNoGeometry marks a model whose skin draws no triangle (a particle-only or ribbon-only prop). The exporters
// report it as a skip, not a failed run.
var ErrNoGeometry = errors.New("no static geometry (the skin has no drawable triangle)")

// m2Parse reads an M2 container and its LOD 0 skin. The returned mesh has no drawable when the model has no
// triangle, which the caller treats like a corrupt model.
func m2Parse(src m2Source, data []byte) (*m2Mesh, error) {
	body, sfid, txid, err := m2SplitContainer(data)
	if err != nil {
		return nil, err
	}
	if len(body) < m2HeaderSize || string(body[:4]) != "MD20" {
		return nil, errors.New("not an MD20 model")
	}
	le := binary.LittleEndian
	nVerts, offVerts := le.Uint32(body[m2OffVertexCount:]), le.Uint32(body[m2OffVertices:])
	nTex, offTex := le.Uint32(body[m2OffTextureCount:]), le.Uint32(body[m2OffTextures:])
	nMat, offMat := le.Uint32(body[m2OffMaterialCount:]), le.Uint32(body[m2OffMaterials:])
	nLookup, offLookup := le.Uint32(body[m2OffTexLookupLen:]), le.Uint32(body[m2OffTexLookup:])
	if !m2Fits(offVerts, nVerts, m2VertexSize, len(body)) {
		return nil, fmt.Errorf("the vertex array (%d x %d) leaves the %d byte model", nVerts, m2VertexSize, len(body))
	}
	if !m2Fits(offTex, nTex, m2TextureSize, len(body)) {
		return nil, fmt.Errorf("the texture array (%d x %d) leaves the %d byte model", nTex, m2TextureSize, len(body))
	}
	if !m2Fits(offMat, nMat, m2MaterialSize, len(body)) {
		return nil, fmt.Errorf("the material array (%d x %d) leaves the %d byte model", nMat, m2MaterialSize, len(body))
	}
	if !m2Fits(offLookup, nLookup, 2, len(body)) {
		return nil, fmt.Errorf("the texture lookup table (%d x 2) leaves the %d byte model", nLookup, len(body))
	}

	mesh := &m2Mesh{
		positions: make([]float32, 0, nVerts*3),
		normals:   make([]float32, 0, nVerts*3),
		uvs:       make([]float32, 0, nVerts*2),
	}
	for i := uint32(0); i < nVerts; i++ {
		v := body[offVerts+i*m2VertexSize:]
		x, y, z := m2Float(v[0:]), m2Float(v[4:]), m2Float(v[8:])
		nx, ny, nz := m2Float(v[20:]), m2Float(v[24:]), m2Float(v[28:])
		u, w := m2Float(v[32:]), m2Float(v[36:])
		// M2 model space is x right, y forward, z up; the viewer wants y up and z east.
		mesh.positions = append(mesh.positions, x, z, -y)
		n := m2Unit(m2Vec3{nx, nz, -ny})
		mesh.normals = append(mesh.normals, n.x, n.y, n.z)
		mesh.uvs = append(mesh.uvs, u, w)
	}

	textures := make([]uint32, nTex) // the M2Texture type of each array entry
	for i := range textures {
		textures[i] = le.Uint32(body[offTex+uint32(i)*m2TextureSize:])
	}
	materials := make([]m2MaterialInfo, nMat)
	for i := range materials {
		m := body[offMat+uint32(i)*m2MaterialSize:]
		materials[i] = m2MaterialInfo{flags: le.Uint16(m[0:]), blending: le.Uint16(m[2:])}
	}
	lookup := make([]uint16, nLookup)
	for i := range lookup {
		lookup[i] = le.Uint16(body[offLookup+uint32(i)*2:])
	}

	if len(sfid) < 4 {
		return nil, errors.New("no skin file (the SFID chunk is missing or empty)")
	}
	skinFDID := binary.LittleEndian.Uint32(sfid)
	if skinFDID == 0 {
		return nil, errors.New("no skin file (the SFID chunk names none)")
	}
	skin, err := src.ReadFileDataID(skinFDID)
	if err != nil {
		return nil, fmt.Errorf("skin %d: %w", skinFDID, err)
	}
	if err := m2AddSkin(mesh, skin, len(mesh.positions)/3, materials, textures, lookup, txid); err != nil {
		return nil, fmt.Errorf("skin %d: %w", skinFDID, err)
	}
	if len(mesh.drawables) == 0 {
		return nil, ErrNoGeometry
	}
	return mesh, nil
}

// m2SplitContainer returns the MD20 body and the SFID and TXID chunk bodies of a modern M2 container. A bare MD20
// file is accepted as its own body: it has no skin chunk, so the caller reports the missing skin.
func m2SplitContainer(data []byte) (body, sfid, txid []byte, err error) {
	if len(data) >= 4 && string(data[:4]) == "MD20" {
		return data, nil, nil, nil
	}
	le := binary.LittleEndian
	for pos := 0; pos+8 <= len(data); {
		magic := string(data[pos : pos+4])
		size := uint64(le.Uint32(data[pos+4:]))
		start := pos + 8
		if uint64(start)+size > uint64(len(data)) {
			return nil, nil, nil, fmt.Errorf("the %s chunk (%d bytes) is cut at the end of the %d byte file", magic, size, len(data))
		}
		chunk := data[start : start+int(size)]
		switch magic {
		case "MD21":
			if body == nil {
				body = chunk
			}
		case "SFID":
			sfid = chunk
		case "TXID":
			txid = chunk
		}
		pos = start + int(size)
	}
	if body == nil {
		return nil, nil, nil, errors.New("no MD21 chunk")
	}
	return body, sfid, txid, nil
}

// m2AddSkin reads one skin file's LOD 0 sections and batches into the mesh. A section is drawn once, by the first
// batch that names it; a triangle with a vertex index that the skin's lookup does not resolve is left out rather
// than corrupting the index buffer.
func m2AddSkin(mesh *m2Mesh, skin []byte, vertices int, materials []m2MaterialInfo, textures []uint32, lookup []uint16, txid []byte) error {
	if len(skin) < 4 || string(skin[:4]) != "SKIN" {
		return errors.New("not a SKIN file")
	}
	if len(skin) < m2SkinHeaderSize {
		return fmt.Errorf("the %d byte header is cut", len(skin))
	}
	le := binary.LittleEndian
	arr := func(field int) (count, off uint32) {
		return le.Uint32(skin[field:]), le.Uint32(skin[field+4:])
	}
	nVLookup, offVLookup := arr(4)
	nIndex, offIndex := arr(12)
	nSection, offSection := arr(28)
	nBatch, offBatch := arr(36)
	if !m2Fits(offVLookup, nVLookup, 2, len(skin)) {
		return fmt.Errorf("the vertex lookup (%d x 2) leaves the %d byte skin", nVLookup, len(skin))
	}
	if !m2Fits(offIndex, nIndex, 2, len(skin)) {
		return fmt.Errorf("the index list (%d x 2) leaves the %d byte skin", nIndex, len(skin))
	}
	if !m2Fits(offSection, nSection, m2SkinSectionSize, len(skin)) {
		return fmt.Errorf("the section array (%d x %d) leaves the %d byte skin", nSection, m2SkinSectionSize, len(skin))
	}
	if !m2Fits(offBatch, nBatch, m2SkinBatchSize, len(skin)) {
		return fmt.Errorf("the batch array (%d x %d) leaves the %d byte skin", nBatch, m2SkinBatchSize, len(skin))
	}
	vlookup := func(i uint16) (uint32, bool) {
		if uint32(i) >= nVLookup {
			return 0, false
		}
		v := le.Uint16(skin[offVLookup+uint32(i)*2:])
		if int(v) >= vertices {
			return 0, false
		}
		return uint32(v), true
	}
	done := make([]bool, nSection)
	for b := uint32(0); b < nBatch; b++ {
		batch := skin[offBatch+b*m2SkinBatchSize:]
		sectionIndex := le.Uint16(batch[4:])
		if uint32(sectionIndex) >= nSection || done[sectionIndex] {
			continue
		}
		section := skin[offSection+uint32(sectionIndex)*m2SkinSectionSize:]
		if le.Uint16(section[2:]) != 0 { // level: the lower-detail copies are skipped
			continue
		}
		indexStart, indexCount := uint32(le.Uint16(section[8:])), uint32(le.Uint16(section[10:]))
		if uint64(indexStart)+uint64(indexCount) > uint64(nIndex) {
			continue
		}
		indices := make([]uint32, 0, indexCount)
		for i := uint32(0); i+2 < indexCount; i += 3 {
			var tri [3]uint32
			ok := true
			for k := range tri {
				local := le.Uint16(skin[offIndex+(indexStart+i+uint32(k))*2:])
				v, valid := vlookup(local)
				if !valid {
					ok = false
					break
				}
				tri[k] = v
			}
			if ok {
				indices = append(indices, tri[0], tri[1], tri[2])
			}
		}
		if len(indices) == 0 {
			continue
		}
		mat := m2MaterialInfo{}
		if int(le.Uint16(batch[10:])) < len(materials) {
			mat = materials[le.Uint16(batch[10:])]
		}
		mat.texture = m2BatchTexture(batch, textures, lookup, txid)
		done[sectionIndex] = true
		mesh.drawables = append(mesh.drawables, m2Drawable{indices: indices, material: mat})
	}
	return nil
}

// m2BatchTexture resolves a batch's base texture to a FileDataID, or 0 when the batch has none, when the texture is
// replaceable (type above 0: a creature's skin, hair or similar, which has no single file to draw) or when the
// TXID chunk does not name the file.
func m2BatchTexture(batch []byte, textures []uint32, lookup []uint16, txid []byte) uint32 {
	if binary.LittleEndian.Uint16(batch[14:]) == 0 { // textureCount
		return 0
	}
	combo := int(binary.LittleEndian.Uint16(batch[16:])) // textureComboIndex
	index := combo
	if len(lookup) > 0 {
		if combo >= len(lookup) {
			return 0
		}
		index = int(lookup[combo])
	}
	if index < 0 || index >= len(textures) || textures[index] != 0 {
		return 0
	}
	if (index+1)*4 > len(txid) {
		return 0
	}
	return binary.LittleEndian.Uint32(txid[index*4:])
}

// m2Fits reports whether count elements of stride bytes starting at off stay inside a data block of size bytes.
func m2Fits(off, count uint32, stride, size int) bool {
	return uint64(off)+uint64(count)*uint64(stride) <= uint64(size)
}

func m2Float(b []byte) float32 { return math.Float32frombits(binary.LittleEndian.Uint32(b)) }

type m2Vec3 struct{ x, y, z float32 }

// m2Unit normalises a normal the client's data may store slightly off unit length. A zero or non-finite normal
// becomes up, so a degenerate vertex still shades instead of turning black or NaN.
func m2Unit(v m2Vec3) m2Vec3 {
	l := math.Sqrt(float64(v.x*v.x + v.y*v.y + v.z*v.z))
	if l < 1e-9 || math.IsNaN(l) || math.IsInf(l, 0) {
		return m2Vec3{0, 1, 0}
	}
	return m2Vec3{float32(float64(v.x) / l), float32(float64(v.y) / l), float32(float64(v.z) / l)}
}

// m2WriteFile writes data to path through a temporary file in the same folder, so a reader never sees half a model.
func m2WriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
