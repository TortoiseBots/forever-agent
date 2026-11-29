package scene3d

import (
	"math"
	"testing"

	"github.com/pjerra/forever-agent/internal/minimap"
)

// Tile (0, 0) spans the world's north-west corner: x and y from 17066.67 - 533.33 to 17066.67. A flat chunk there
// yields 145 vertices and 256 triangles, every one wound counter-clockwise seen from above, with the texture's
// north-west corner at UV (0, 0).
func TestTerrainModelFlat(t *testing.T) {
	corners, centres := flatGrid(10)
	grid := mcnkBytes(0, 0, clientMid, clientMid, 100, 0, 0, 0, corners, centres)
	chunks, err := parseADT(adtBytes(grid))
	if err != nil {
		t.Fatal(err)
	}
	m, err := terrainModel(minimap.Tile{Row: 0, Col: 0}, chunks, []byte("png"))
	if err != nil {
		t.Fatal(err)
	}
	prim := m.Meshes[0].Prims[0]
	if len(prim.Positions) != 145*3 || len(prim.Indices) != 256*3 {
		t.Fatalf("got %d vertices and %d indices", len(prim.Positions)/3, len(prim.Indices)/3)
	}
	if prim.Material.TexturePNG == nil {
		t.Fatal("the texture was not attached")
	}
	// The first corner is the tile's north-west corner at the chunk base height plus its MCVT delta.
	if prim.Positions[0] != float32(clientMid) || prim.Positions[1] != 110 || prim.Positions[2] != float32(-clientMid) {
		t.Fatalf("first vertex %v", prim.Positions[:3])
	}
	// UV (0,0) at that corner, and the 8 x 8 cell step along each axis.
	// The fixture's MCNK position is stored as a float32 of clientMid, which leaves the corner a hair inside the
	// tile; both UVs are within a millionth of the texture's north-west corner.
	if math.Abs(float64(prim.UVs[0])) > 1e-4 || math.Abs(float64(prim.UVs[1])) > 1e-4 {
		t.Fatalf("first uv %v", prim.UVs[:2])
	}
	if math.Abs(float64(prim.UVs[2])-chunkUnit/minimap.TileSize) > 1e-4 || math.Abs(float64(prim.UVs[3])) > 1e-4 {
		t.Fatalf("second uv %v", prim.UVs[:2])
	}
	// Every triangle of a flat surface faces straight up: four triangles per cell, all counter-clockwise.
	for i := 0; i < len(prim.Indices); i += 3 {
		p := func(k uint32) [3]float32 {
			return [3]float32{prim.Positions[k*3], prim.Positions[k*3+1], prim.Positions[k*3+2]}
		}
		a, b, c := p(prim.Indices[i]), p(prim.Indices[i+1]), p(prim.Indices[i+2])
		ux, uz := b[0]-a[0], b[2]-a[2]
		vx, vz := c[0]-a[0], c[2]-a[2]
		if cy := uz*vx - ux*vz; cy <= 0 {
			t.Fatalf("triangle %d at index %d is wound downwards", i/3, i)
		}
	}
	for i := 1; i < len(prim.Normals); i += 3 {
		if prim.Normals[i] < 0.99 {
			t.Fatalf("normal %d is %v, want up", i/3, prim.Normals[i-1:i+2])
		}
	}
}

// A hole cell loses its four triangles and nothing else.
func TestTerrainModelHoles(t *testing.T) {
	corners, centres := flatGrid(0)
	// Low-resolution bit 9 is row 2, column 1, which covers the 2 x 2 block of cells (4..5, 2..3).
	grid := mcnkBytes(0, 0, clientMid, clientMid, 0, 0, 1<<9, 0, corners, centres)
	chunks, err := parseADT(adtBytes(grid))
	if err != nil {
		t.Fatal(err)
	}
	m, err := terrainModel(minimap.Tile{Row: 0, Col: 0}, chunks, nil)
	if err != nil {
		t.Fatal(err)
	}
	prim := m.Meshes[0].Prims[0]
	if got, want := len(prim.Indices)/3, (64-4)*4; got != want {
		t.Fatalf("%d triangles after the hole, want %d", got, want)
	}
	if prim.Material.TexturePNG != nil {
		t.Fatal("an untextured tile got a texture")
	}
	if want := [4]float64{0.55, 0.5, 0.42, 1}; prim.Material.BaseColor != want {
		t.Fatalf("flat colour %v", prim.Material.BaseColor)
	}
}

// A sloped chunk's normal leans downhill, and two chunks that share an edge height share the vertex position too:
// the MCVT delta is relative to each chunk's own base, so a doubled or dropped base shows as a seam.
func TestTerrainModelSlopeAndSeam(t *testing.T) {
	var slope [81]float32
	var flat [64]float32
	for r := range 9 {
		for col := range 9 {
			slope[r*9+col] = float32(-r) // one yard lower per unit southward
		}
	}
	// Chunk 0's north edge is at 100 and its south edge at 92; chunk 1 starts at 92, so the seam is continuous.
	chunks, err := parseADT(adtBytes(
		mcnkBytes(0, 0, clientMid, clientMid, 100, 0, 0, 0, slope, flat),
		mcnkBytes(0, 1, clientMid-chunkYards, clientMid, 92, 0, 0, 0, slope, flat),
	))
	if err != nil {
		t.Fatal(err)
	}
	m, err := terrainModel(minimap.Tile{Row: 0, Col: 0}, chunks, nil)
	if err != nil {
		t.Fatal(err)
	}
	prim := m.Meshes[0].Prims[0]
	// The slope descends southward, so the normal leans south (-x): +x is north.
	n := prim.Normals[:3]
	if math.Abs(float64(n[0])) < 0.01 || n[0] >= 0 || n[1] <= 0 || n[2] != 0 {
		t.Fatalf("slope normal %v, want a negative x and an up y", n)
	}
	if math.Abs(float64(n[0]*n[0]+n[1]*n[1]+n[2]*n[2])-1) > 1e-5 {
		t.Fatalf("normal %v is not unit length", n)
	}
	// Chunk 0 corner (8, c) and chunk 1 corner (0, c) are the same point: same x, same height, same z offset.
	for c := range 9 {
		a := prim.Positions[(8*9+c)*3 : (8*9+c)*3+3]
		b := prim.Positions[(145+c)*3 : (145+c)*3+3]
		// The fixture's chunk positions pass through float32 (the client stores them that way), so the shared x
		// differs by a few thousandths of a yard; the heights are exact.
		if math.Abs(float64(a[0]-b[0])) > 0.01 || a[1] != b[1] || math.Abs(float64(a[2]-b[2])) > 0.01 {
			t.Fatalf("seam at column %d: chunk 0 %v, chunk 1 %v", c, a, b)
		}
	}
}
