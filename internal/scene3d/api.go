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

// ErrNotBuilt is kept for a build that has only some of the exporters: the WMO and M2 exporters in this package
// supersede the stubs the terrain-only branch shipped, and a test may still return this to check the caller's path.
var ErrNotBuilt = errors.New("scene3d: the WMO/M2 exporter is not built in this branch")
