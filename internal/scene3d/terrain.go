package scene3d

import (
	"fmt"
	"math"

	"github.com/pjerra/forever-agent/internal/minimap"
)

// terrainModel builds one ADT tile's surface in the scene frame: the 145-vertex grid (9 x 9 corners plus the 8 x 8
// cell centres) of every chunk, holes cut, normals from the height field, and the tile's minimap picture mapped
// north-up and west-left from the tile's north-west corner. Vertices carry absolute world coordinates, so tiles line
// up without a node transform.
func terrainModel(t minimap.Tile, chunks []adtChunk, texPNG []byte) (Model, error) {
	if len(chunks) == 0 {
		return Model{}, fmt.Errorf("tile %d:%d has no terrain chunk", t.Row, t.Col)
	}
	if len(chunks) > 256 {
		return Model{}, fmt.Errorf("tile %d:%d has %d chunks; a tile is 16 x 16", t.Row, t.Col, len(chunks))
	}
	b := minimap.Bounds(t.Row, t.Col, t.Row, t.Col, minimap.TilePx)
	north, west := b.North, b.West
	south, east := north-minimap.TileSize, west-minimap.TileSize
	seen := make(map[[2]int]bool, len(chunks))
	for _, c := range chunks {
		if c.ix < 0 || c.ix >= 16 || c.iy < 0 || c.iy >= 16 {
			return Model{}, fmt.Errorf("tile %d:%d has a chunk at ix=%d iy=%d; a tile is 16 x 16", t.Row, t.Col, c.ix, c.iy)
		}
		if seen[[2]int{c.ix, c.iy}] {
			return Model{}, fmt.Errorf("tile %d:%d has two chunks at ix=%d iy=%d", t.Row, t.Col, c.ix, c.iy)
		}
		seen[[2]int{c.ix, c.iy}] = true
		if c.worldX > north+1 || c.worldX < south-1 || c.worldY > west+1 || c.worldY < east-1 {
			return Model{}, fmt.Errorf("tile %d:%d: chunk ix=%d iy=%d sits at (%0.2f, %0.2f), outside the tile (%0.2f..%0.2f, %0.2f..%0.2f): wrong ADT for this tile",
				t.Row, t.Col, c.ix, c.iy, c.worldX, c.worldY, south, north, east, west)
		}
	}

	verts := len(chunks) * 145
	positions := make([]float32, 0, verts*3)
	normals := make([]float32, 0, verts*3)
	uvs := make([]float32, 0, verts*2)
	indices := make([]uint32, 0, len(chunks)*256*3)
	for ci, c := range chunks {
		base := uint32(ci * 145)
		// Scene positions of the 9 x 9 corners, row-major; the normal of each comes from the field's slope.
		var grid [81][3]float64
		for r := range 9 {
			for col := range 9 {
				x := c.worldX - float64(r)*chunkUnit
				y := c.worldY - float64(col)*chunkUnit
				h := c.heights[r*9+col]
				if math.IsNaN(h) || math.IsInf(h, 0) {
					return Model{}, fmt.Errorf("tile %d:%d: chunk ix=%d iy=%d has a non-finite height at the corner %d,%d", t.Row, t.Col, c.ix, c.iy, r, col)
				}
				grid[r*9+col] = [3]float64{x, h, -y}
				positions = append(positions, float32(x), float32(h), float32(-y))
				u, v := uv(west, north, x, y)
				uvs = append(uvs, u, v)
			}
		}
		// Normals: cross the west-east and south-north tangents, so a flat chunk points up and a slope tilts away
		// from its rise. Clamping at the edge one-sides the difference there.
		var cornerNormals [81][3]float64
		for r := range 9 {
			for col := range 9 {
				rn, rs := max(r-1, 0), min(r+1, 8)
				cw, ce := max(col-1, 0), min(col+1, 8)
				tn := sub(grid[rn*9+col], grid[rs*9+col]) // toward north
				te := sub(grid[r*9+ce], grid[r*9+cw])     // toward east
				n := unit(cross(te, tn))
				cornerNormals[r*9+col] = n
				normals = append(normals, float32(n[0]), float32(n[1]), float32(n[2]))
			}
		}
		for r := range 8 {
			for col := range 8 {
				x := c.worldX - (float64(r)+0.5)*chunkUnit
				y := c.worldY - (float64(col)+0.5)*chunkUnit
				h := c.centres[r*8+col]
				if math.IsNaN(h) || math.IsInf(h, 0) {
					return Model{}, fmt.Errorf("tile %d:%d: chunk ix=%d iy=%d has a non-finite centre height at %d,%d", t.Row, t.Col, c.ix, c.iy, r, col)
				}
				positions = append(positions, float32(x), float32(h), float32(-y))
				u, v := uv(west, north, x, y)
				uvs = append(uvs, u, v)
				sum := add(add(cornerNormals[r*9+col], cornerNormals[r*9+col+1]), add(cornerNormals[(r+1)*9+col], cornerNormals[(r+1)*9+col+1]))
				n := unit(sum)
				normals = append(normals, float32(n[0]), float32(n[1]), float32(n[2]))
			}
		}
		// The client fans four triangles from each cell centre to its four corners; a hole cell is skipped whole.
		for r := range 8 {
			for col := range 8 {
				if c.holes&(1<<uint(r*8+col)) != 0 {
					continue
				}
				a := base + uint32(r*9+col)
				bb := base + uint32(r*9+col+1)
				cc := base + uint32((r+1)*9+col)
				dd := base + uint32((r+1)*9+col+1)
				m := base + 81 + uint32(r*8+col)
				indices = append(indices, a, cc, m, cc, dd, m, dd, bb, m, bb, a, m)
			}
		}
	}

	mat := &Material{Name: "terrain", BaseColor: [4]float64{0.55, 0.5, 0.42, 1}}
	if texPNG != nil {
		mat.BaseColor = [4]float64{1, 1, 1, 1}
		mat.TexturePNG = texPNG
	}
	return Model{
		Name: fmt.Sprintf("terrain_%d_%d", t.Row, t.Col),
		Meshes: []Mesh{{
			Name: fmt.Sprintf("terrain_%d_%d", t.Row, t.Col),
			Prims: []Primitive{{
				Positions: positions,
				Normals:   normals,
				UVs:       uvs,
				Indices:   indices,
				Material:  mat,
			}},
		}},
	}, nil
}

// uv maps a world position to the tile's minimap picture, whose top-left pixel is the tile's north-west corner.
// The clamp removes the float32 rounding that would otherwise put an edge vertex a hair outside the texture (and,
// under a clamped sampler, sample the opposite edge's column).
func uv(west, north, x, y float64) (float32, float32) {
	u := (west - y) / minimap.TileSize
	v := (north - x) / minimap.TileSize
	return float32(min(max(u, 0), 1)), float32(min(max(v, 0), 1))
}

func sub(a, b [3]float64) [3]float64 { return [3]float64{a[0] - b[0], a[1] - b[1], a[2] - b[2]} }
func add(a, b [3]float64) [3]float64 { return [3]float64{a[0] + b[0], a[1] + b[1], a[2] + b[2]} }

func cross(a, b [3]float64) [3]float64 {
	return [3]float64{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}

// unit normalises v; a degenerate v becomes straight up so a broken patch shades flat rather than black.
func unit(v [3]float64) [3]float64 {
	n := math.Sqrt(v[0]*v[0] + v[1]*v[1] + v[2]*v[2])
	if n < 1e-9 {
		return [3]float64{0, 1, 0}
	}
	return [3]float64{v[0] / n, v[1] / n, v[2] / n}
}
