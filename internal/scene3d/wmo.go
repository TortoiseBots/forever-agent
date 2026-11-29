package scene3d

// WMO (world map object) export: the buildings, dungeon walls and cave interiors of the client, merged into one glTF
// binary per root file.
//
// The client's WMO coordinates are (x, y, z) with z up, x south and y east: the root's bounding box matches the
// server's navmesh under north = -x, west = -y, up = z (checked against the Ragefire Chasm and Orgrimmar navmeshes).
// This package writes the scene frame the viewer uses, x north, y up and z east, so a local point becomes
// (-x, z, y). A WMO placed on a map then rotates about scene y by the placement's yaw; the export command composes
// that, and the doodad placements returned here are already in the model-local scene frame.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/pjerra/forever-agent/internal/casc"
)

// Placement is one model to draw in the scene: a WMO or an M2 at a position, rotation (x, y, z, w quaternion) and
// scale, in the scene frame the viewer uses: x north, y up, z east, one unit a yard. The JSON field names are the
// placements-file contract.
type Placement struct {
	Kind  string     `json:"kind"`
	Fdid  uint32     `json:"fdid"`
	Pos   [3]float64 `json:"pos"`
	Rot   [4]float64 `json:"rot"`
	Scale float64    `json:"scale"`
}

// wmoSource is the part of the client storage the export reads: a CASC install, or a test double with synthetic files.
type wmoSource interface {
	ReadFileDataID(id uint32) ([]byte, error)
}

// wmoMaterial is one MOMT entry as the renderer needs it. The texture is a FileDataID in a modern client (no MOTX).
type wmoMaterial struct {
	flags   uint32
	shader  uint32
	blend   uint32
	texture uint32
	diffuse [4]uint8 // bytes as stored: B, G, R, A
}

// wmoRoot is what the export reads from one WMO root file before it touches a group.
type wmoRoot struct {
	fdid       uint32
	nGroups    int
	materials  []wmoMaterial
	groupFDIDs []uint32
	doodads    []wmoDoodad
	doodadFDID []uint32
	setStart   int
	setCount   int
	hasSet     bool
}

// wmoDoodad is one MODD instance.
type wmoDoodad struct {
	name  uint32
	pos   [3]float64
	rot   [4]float64
	scale float64
}

// ExportWMO writes the WMO root fdid and all its groups to <outDir>/wmo/<fdid>.glb, a single glTF 2.0 binary in
// model-local scene coordinates (x north, y up, z east, yards), and returns the default doodad set's M2 placements.
// The placements are in the same model-local scene frame as the GLB: to put one in the world, rotate its pos by the
// WMO placement's quaternion and add the placement's pos, then multiply the quaternions (WMO first) and the scales,
// exactly as a scene graph node's local transform composes with its parent's. An existing output file is left alone.
func ExportWMO(st *casc.Storage, fdid uint32, outDir string) ([]Placement, error) {
	if st == nil {
		return nil, errors.New("scene3d: no client storage")
	}
	return exportWMO(st, fdid, outDir)
}

// exportWMO is ExportWMO against the read side the synthetic fixtures can satisfy.
func exportWMO(st wmoSource, fdid uint32, outDir string) ([]Placement, error) {
	root, err := readWMORoot(st, fdid)
	if err != nil {
		return nil, fmt.Errorf("WMO FileDataID %d: %w", fdid, err)
	}
	placements := root.doodadPlacements()
	path := filepath.Join(outDir, "wmo", strconv.FormatUint(uint64(fdid), 10)+".glb")
	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		return placements, nil
	}
	mesh, err := buildWMOMesh(st, root)
	if err != nil {
		return nil, fmt.Errorf("WMO FileDataID %d: %w", fdid, err)
	}
	data, err := buildWMOGlb(st, root, mesh)
	if err != nil {
		return nil, fmt.Errorf("WMO FileDataID %d: %w", fdid, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return nil, err
	}
	return placements, nil
}

// readWMORoot parses the root chunks the export needs: the group FileDataIDs (GFID), the materials (MOMT), the doodad
// set (MODS) and its instances (MODD) whose names are MODI FileDataIDs.
func readWMORoot(src wmoSource, fdid uint32) (*wmoRoot, error) {
	data, err := src.ReadFileDataID(fdid)
	if err != nil {
		return nil, err
	}
	var version, mohd, momt, motx, gfid, modi, modd, mods []byte
	walkWMOChunks(data, func(id string, d []byte) {
		switch id {
		case "MVER":
			version = append(version[:0], d...)
		case "MOHD":
			mohd = append(mohd[:0], d...)
		case "MOMT":
			momt = append(momt, d...)
		case "MOTX":
			motx = append(motx, d...)
		case "GFID":
			gfid = append(gfid, d...)
		case "MODI":
			modi = append(modi, d...)
		case "MODD":
			modd = append(modd, d...)
		case "MODS":
			mods = append(mods, d...)
		}
	})
	if len(version) < 4 {
		return nil, errors.New("no MVER chunk")
	}
	if v := binary.LittleEndian.Uint32(version); v != 17 {
		return nil, fmt.Errorf("WMO version %d, want 17", v)
	}
	if len(mohd) < 64 {
		return nil, errors.New("missing or short MOHD chunk")
	}
	if len(motx) > 0 {
		return nil, errors.New("legacy texture list (MOTX): material textures are names, not FileDataIDs")
	}
	r := &wmoRoot{fdid: fdid, nGroups: int(binary.LittleEndian.Uint32(mohd[4:]))}
	for o := 0; o+64 <= len(momt); o += 64 {
		m := wmoMaterial{
			flags:   wmoU32(momt, o),
			shader:  wmoU32(momt, o+4),
			blend:   wmoU32(momt, o+8),
			texture: wmoU32(momt, o+12),
		}
		copy(m.diffuse[:], momt[o+28:o+32])
		r.materials = append(r.materials, m)
	}
	if len(gfid) == 0 {
		return nil, errors.New("no GFID chunk: this WMO names its groups by file name, which the export does not resolve")
	}
	n := len(gfid) / 4
	if r.nGroups > n {
		return nil, fmt.Errorf("MOHD names %d groups but GFID holds %d", r.nGroups, n)
	}
	for i := range r.nGroups {
		r.groupFDIDs = append(r.groupFDIDs, wmoU32(gfid, i*4))
	}
	for o := 0; o+4 <= len(modi); o += 4 {
		r.doodadFDID = append(r.doodadFDID, wmoU32(modi, o))
	}
	for o := 0; o+40 <= len(modd); o += 40 {
		d := wmoDoodad{
			name:  wmoU32(modd, o) & 0xffffff,
			scale: wmoF32(modd, o+32),
		}
		copy(d.pos[:], []float64{wmoF32(modd, o+4), wmoF32(modd, o+8), wmoF32(modd, o+12)})
		copy(d.rot[:], []float64{wmoF32(modd, o+16), wmoF32(modd, o+20), wmoF32(modd, o+24), wmoF32(modd, o+28)})
		r.doodads = append(r.doodads, d)
	}
	if len(mods) >= 32 {
		start := int(wmoU32(mods, 20))
		count := int(wmoU32(mods, 24))
		r.setStart, r.setCount, r.hasSet = start, count, true
		if r.setStart > len(r.doodads) {
			r.setStart = len(r.doodads)
		}
		if r.setStart+r.setCount > len(r.doodads) {
			r.setCount = len(r.doodads) - r.setStart
		}
	}
	return r, nil
}

// doodadPlacements returns the default set's M2 placements in the WMO's model-local scene frame. A doodad position is
// the WMO's (x, y, z) with z up, so scene = (-x, z, y); its quaternion is expressed in the same local axes, and the
// basis change maps (qx, qy, qz, qw) to (-qx, qz, qy, qw). No negative scale or shear is involved, so the quaternion
// needs no renormalisation.
func (r *wmoRoot) doodadPlacements() []Placement {
	start, end := 0, len(r.doodads)
	if r.hasSet {
		start, end = r.setStart, r.setStart+r.setCount
	}
	var out []Placement
	for _, d := range r.doodads[start:end] {
		if int(d.name) >= len(r.doodadFDID) {
			continue
		}
		fdid := r.doodadFDID[d.name]
		if fdid == 0 {
			continue
		}
		out = append(out, Placement{
			Kind:  "m2",
			Fdid:  fdid,
			Pos:   [3]float64{sceneNeg(d.pos[0]), d.pos[2], d.pos[1]},
			Rot:   [4]float64{sceneNeg(d.rot[0]), d.rot[2], d.rot[1], d.rot[3]},
			Scale: d.scale,
		})
	}
	return out
}

// walkWMOChunks calls f for every chunk in file order and stops at a truncated tail. Chunk ids are stored
// little-endian, so the bytes of "MVER" read back reversed.
func walkWMOChunks(data []byte, f func(id string, payload []byte)) {
	for len(data) >= 8 {
		id := string([]byte{data[3], data[2], data[1], data[0]})
		n := int(binary.LittleEndian.Uint32(data[4:]))
		if n < 0 || n > len(data)-8 {
			return
		}
		f(id, data[8:8+n])
		data = data[8+n:]
	}
}

// sceneNeg negates the scene's x/z axes without producing a negative zero in the placements JSON.
func sceneNeg(v float64) float64 {
	if v == 0 {
		return 0
	}
	return -v
}

func wmoU32(b []byte, o int) uint32 { return binary.LittleEndian.Uint32(b[o:]) }
func wmoU16(b []byte, o int) uint16 { return binary.LittleEndian.Uint16(b[o:]) }
func wmoF32(b []byte, o int) float64 {
	return float64(math.Float32frombits(binary.LittleEndian.Uint32(b[o:])))
}

// sortedMaterialIDs returns the material ids that have renderable triangles, ascending, so the GLB is deterministic.
func (m *wmoMesh) sortedMaterialIDs() []int {
	ids := make([]int, 0, len(m.indexByMaterial))
	for id, idx := range m.indexByMaterial {
		if len(idx) > 0 {
			ids = append(ids, id)
		}
	}
	sort.Ints(ids)
	return ids
}
