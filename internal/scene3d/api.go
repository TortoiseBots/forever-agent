// Package scene3d builds the 3D view's scene files from the user's own game client: one GLB per terrain tile (its
// heights, holes, normals and minimap texture) and the placement lists of the models standing on it. Nothing in
// this package ships client data; every byte is read from the install the user points it at, at run time.
//
// The output folder is the contract with the viewer (docs/manual/developers/view3d-data-format.md and the scene
// export page): <out>/<map>/index.json, terrain/<row>_<col>.glb, placements/<row>_<col>.json and
// placements/global.json, plus wmo/<fdid>.glb and m2/<fdid>.glb from this package's siblings.
//
// All positions, rotations and model vertices are in the scene frame the existing 3D view uses: game (x north, y
// west, z up) turned to (x, z, -y), so up is +y and a heading of 0 points north.
package scene3d

import (
	"errors"

	"github.com/pjerra/forever-agent/internal/casc"
)

// Placement is one model instance of a scene, in the viewer's frame: position in yards with y up, rotation as a
// unit quaternion (x, y, z, w), and a uniform scale. The viewer sets object.position/quaternion/scale from it and
// nothing else.
//
// The scene frame is the game frame (x north, y west, z up) turned by (x, z, -y), the same frame the existing
// 3D view uses (docs/manual/developers/view3d-data-format.md): north is +x, west is -z, up is +y, and a heading of
// 0 points north, +pi/2 west.
type Placement struct {
	Kind  string     `json:"kind"` // "wmo" or "m2"
	FDID  uint32     `json:"fdid"`
	Pos   [3]float32 `json:"pos"`
	Rot   [4]float32 `json:"rot"`
	Scale float32    `json:"scale"`
}

// ErrNotBuilt is the error the model hooks return in a branch that has only the terrain exporter: the WMO and M2
// exporters are separate changes that replace these stubs in the same package.
var ErrNotBuilt = errors.New("scene3d: the WMO/M2 exporter is not built in this branch")

// ExportWMO writes one placed WMO as wmo/<fdid>.glb: the root's groups merged, one primitive per material, textures
// embedded, in the model-local scene frame.
//
// It also returns the placements of the WMO's default doodad set, already converted to that same model-local scene
// frame and marked kind "m2" with the doodad's M2 FileDataID. The caller composes each with the WMO instance's own
// placement and writes it into the tile's placement list, so a viewer that only applies Placement fields gets the
// doodads' world transforms.
//
// It is idempotent: an existing wmo/<fdid>.glb is kept, and the doodad list is returned either way (the caller
// rewrites a placement file only when its content changes).
func ExportWMO(st *casc.Storage, fdid uint32, outDir string) ([]Placement, error) {
	return nil, ErrNotBuilt
}

// ExportM2 writes one M2 as m2/<fdid>.glb: the static mesh of skin 0 with its textures embedded, in the model-local
// scene frame. It is idempotent; an existing file is kept.
func ExportM2(st *casc.Storage, fdid uint32, outDir string) error {
	return ErrNotBuilt
}
