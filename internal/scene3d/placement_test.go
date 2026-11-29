package scene3d

import (
	"math"
	"testing"
)

// The bounds that pin this conversion are the client's own: for a placed WMO, MODF.Bounds holds the world box of
// the rotated model in the ADT frame. These four records are from Kalimdor tile 29:40, and the expected scene
// values are computed by hand from the record fields (clientMid = 32 * 533.33333333 = 17066.66666656).
func TestPlacementPosition(t *testing.T) {
	for _, tc := range []struct {
		name string
		pos  [3]float64
		want [3]float32
	}{
		// client (21484.859375, 30.434814, 15566.1640625): x = mid - 15566.1640625 = 1500.5026,
		// z = 21484.859375 - mid = 4418.1927, height unchanged.
		{"orgrimmar wmo", [3]float64{21484.859375, 30.434814453125, 15566.1640625}, [3]float32{1500.5026, 30.434814, 4418.1927}},
		// A dungeon's global WMO sits at the map origin, not the ADT grid.
		{"global origin", [3]float64{0, 0, 0}, [3]float32{0, 0, 0}},
	} {
		global := tc.name == "global origin"
		p, err := placement(rawPlacement{kind: "wmo", fdid: 1, hasFDID: true, pos: tc.pos, scale: 1}, global)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			if math.Abs(float64(p.Pos[i]-tc.want[i])) > 1e-3 {
				t.Fatalf("%s: pos[%d] = %v, want %v", tc.name, i, p.Pos[i], tc.want[i])
			}
		}
		if p.Rot != [4]float32{0, 0, 0, 1} {
			t.Fatalf("%s: rotation %v", tc.name, p.Rot)
		}
	}
	// A nonzero global position has no ADT offset either: scene = (-z, y, x).
	p, err := placement(rawPlacement{kind: "wmo", fdid: 1, hasFDID: true, pos: [3]float64{10, 20, 30}, scale: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	if p.Pos != [3]float32{-30, 20, 10} {
		t.Fatalf("global pos %v, want (-30, 20, 10)", p.Pos)
	}
}

// A client yaw grows from north toward west: yaw 90 takes the scene's +x (north) to -z (west), which is what the
// unit facing convention of the 3D view says. A pitch and a roll each rotate about their own scene axis, with the
// sign the two frames' half turn flips.
func TestPlacementRotation(t *testing.T) {
	for _, tc := range []struct {
		rot  [3]float64
		want quat
	}{
		{[3]float64{0, 90, 0}, about(0, 1, 0, math.Pi/2)},
		{[3]float64{0, -90, 0}, about(0, 1, 0, -math.Pi/2)},
		{[3]float64{30, 0, 0}, about(0, 0, 1, -deg(30))},
		{[3]float64{0, 0, 40}, about(1, 0, 0, -deg(40))},
	} {
		p, err := placement(rawPlacement{kind: "m2", fdid: 1, hasFDID: true, rot: tc.rot, scale: 1}, false)
		if err != nil {
			t.Fatal(err)
		}
		got := quat{float64(p.Rot[0]), float64(p.Rot[1]), float64(p.Rot[2]), float64(p.Rot[3])}
		// q and -q are the same rotation; compare both forms.
		if !sameRotation(got, tc.want) {
			t.Fatalf("rot %v -> %v, want %v", tc.rot, got, tc.want)
		}
	}
	// Yaw 90 applied to north must land west (-z) in the scene frame.
	p, _ := placement(rawPlacement{kind: "m2", fdid: 1, hasFDID: true, rot: [3]float64{0, 90, 0}, scale: 1}, false)
	q := quat{float64(p.Rot[0]), float64(p.Rot[1]), float64(p.Rot[2]), float64(p.Rot[3])}
	if d := q.rotate([3]float64{1, 0, 0}); math.Abs(d[0]) > 1e-6 || math.Abs(d[1]) > 1e-6 || math.Abs(d[2]+1) > 1e-6 {
		t.Fatalf("yaw 90 sends north to %v, want (0, 0, -1)", d)
	}
	// A combined triple is the yaw, then the (negative) scene-x and scene-z rotations, in that order.
	combined, _ := placement(rawPlacement{kind: "m2", fdid: 1, hasFDID: true, rot: [3]float64{10, 20, 30}, scale: 1}, false)
	want := about(0, 1, 0, deg(20)).mul(about(0, 0, 1, -deg(10))).mul(about(1, 0, 0, -deg(30)))
	got := quat{float64(combined.Rot[0]), float64(combined.Rot[1]), float64(combined.Rot[2]), float64(combined.Rot[3])}
	if !sameRotation(got, want) {
		t.Fatalf("combined rotation %v, want %v", got, want)
	}
}

// MDDF names its scale as a 16-bit count of 1024ths, and a record without a FileDataID is never converted.
func TestPlacementScale(t *testing.T) {
	p, err := placement(rawPlacement{kind: "m2", fdid: 7, hasFDID: true, scale: 1433.0 / 1024}, false)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(float64(p.Scale)-1.3994140625) > 1e-6 {
		t.Fatalf("scale %v", p.Scale)
	}
	if _, err := placement(rawPlacement{kind: "m2", fdid: 7, scale: 1}, false); err == nil {
		t.Fatal("a placement without a FileDataID was converted")
	}
	if _, err := placement(rawPlacement{kind: "m2", fdid: 0, hasFDID: true, scale: 1}, false); err == nil {
		t.Fatal("a placement with FileDataID 0 was converted")
	}
}

// A WMO's doodads are placed inside its own model frame; the composer must apply the instance's rotation and scale
// before adding its position.
func TestCompose(t *testing.T) {
	inst := Placement{Kind: "wmo", FDID: 1, Pos: [3]float32{100, 0, 0}, Rot: [4]float32{0, float32(math.Sqrt2 / 2), 0, float32(math.Sqrt2 / 2)}, Scale: 2}
	local := Placement{Kind: "m2", FDID: 9, Pos: [3]float32{1, 0, 0}, Rot: [4]float32{0, 0, 0, 1}, Scale: 0.5}
	got := compose(inst, local)
	// Scale 2 along the instance's north (+x) then yaw 90 turns it west (-z): (100, 0, -2).
	if math.Abs(float64(got.Pos[0])-100) > 1e-5 || math.Abs(float64(got.Pos[1])) > 1e-5 || math.Abs(float64(got.Pos[2])+2) > 1e-5 {
		t.Fatalf("composed position %v, want (100, 0, -2)", got.Pos)
	}
	if got.Scale != 1 {
		t.Fatalf("composed scale %v, want 1", got.Scale)
	}
	if !sameRotation(quat{float64(got.Rot[0]), float64(got.Rot[1]), float64(got.Rot[2]), float64(got.Rot[3])}, about(0, 1, 0, math.Pi/2)) {
		t.Fatalf("composed rotation %v", got.Rot)
	}
}

// sameRotation compares two unit quaternions up to the double cover.
func sameRotation(a, b quat) bool {
	same := math.Abs(a.x-b.x) < 1e-6 && math.Abs(a.y-b.y) < 1e-6 && math.Abs(a.z-b.z) < 1e-6 && math.Abs(a.w-b.w) < 1e-6
	flipped := math.Abs(a.x+b.x) < 1e-6 && math.Abs(a.y+b.y) < 1e-6 && math.Abs(a.z+b.z) < 1e-6 && math.Abs(a.w+b.w) < 1e-6
	return same || flipped
}
