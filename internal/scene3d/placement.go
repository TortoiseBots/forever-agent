package scene3d

import (
	"errors"
	"math"
)

// quat is a unit quaternion in the scene frame.
type quat struct{ x, y, z, w float64 }

// about returns the rotation of angle radians about a principal axis (the axis itself is not normalised here; the
// callers pass unit axes).
func about(ax, ay, az, angle float64) quat {
	s, c := math.Sin(angle/2), math.Cos(angle/2)
	return quat{ax * s, ay * s, az * s, c}
}

// mul returns a*b: the rotation a applied after b.
func (a quat) mul(b quat) quat {
	return quat{
		a.w*b.x + a.x*b.w + a.y*b.z - a.z*b.y,
		a.w*b.y - a.x*b.z + a.y*b.w + a.z*b.x,
		a.w*b.z + a.x*b.y - a.y*b.x + a.z*b.w,
		a.w*b.w - a.x*b.x - a.y*b.y - a.z*b.z,
	}
}

// rotate applies q to v.
func (q quat) rotate(v [3]float64) [3]float64 {
	p := quat{v[0], v[1], v[2], 0}
	r := q.mul(p).mul(quat{-q.x, -q.y, -q.z, q.w})
	return [3]float64{r.x, r.y, r.z}
}

// placement converts one client placement into the scene frame.
//
// A client placement stores (x, z, y): the first and third components are the ADT-frame horizontals, the second is
// the height, and the ADT frame counts 17066.67 yards to the map's (0, 0). The global WMO of a dungeon WDT is the
// exception: the client places it through the map origin instead of the ADT grid, so its horizontals carry no
// 17066.67 offset. Both cases come from the core's vmap extractor, whose bounds (MODF.Bounds, already in the ADT
// frame) match this conversion to the last decimal on a map tile (see placement_test.go).
//
// The rotation is the client's Euler triple (degrees) around the vertical, the x and the z axes, in that order. A
// client yaw grows from north toward west, which is a rotation about the scene's +y axis; the two horizontal axes
// sit a half turn apart between the two frames, so the other two angles change sign.
func placement(p rawPlacement, global bool) (Placement, error) {
	if !p.hasFDID || p.fdid == 0 {
		return Placement{}, errors.New("placement without a FileDataID")
	}
	var pos [3]float64
	if global {
		pos = [3]float64{-p.pos[2], p.pos[1], p.pos[0]}
	} else {
		pos = [3]float64{clientMid - p.pos[2], p.pos[1], p.pos[0] - clientMid}
	}
	for i := range pos {
		if pos[i] == 0 {
			pos[i] = 0 // a signed zero would print as -0 in the placement file
		}
	}
	q := about(0, 1, 0, deg(p.rot[1])).mul(about(0, 0, 1, -deg(p.rot[0]))).mul(about(1, 0, 0, -deg(p.rot[2])))
	n := math.Sqrt(q.x*q.x + q.y*q.y + q.z*q.z + q.w*q.w)
	return Placement{
		Kind:  p.kind,
		FDID:  p.fdid,
		Pos:   [3]float32{float32(pos[0]), float32(pos[1]), float32(pos[2])},
		Rot:   [4]float32{float32(q.x / n), float32(q.y / n), float32(q.z / n), float32(q.w / n)},
		Scale: float32(p.scale),
	}, nil
}

// compose returns local placed inside the instance, both in the scene frame.
func compose(inst, local Placement) Placement {
	iq := quat{float64(inst.Rot[0]), float64(inst.Rot[1]), float64(inst.Rot[2]), float64(inst.Rot[3])}
	lq := quat{float64(local.Rot[0]), float64(local.Rot[1]), float64(local.Rot[2]), float64(local.Rot[3])}
	off := iq.rotate([3]float64{
		float64(local.Pos[0]) * float64(inst.Scale),
		float64(local.Pos[1]) * float64(inst.Scale),
		float64(local.Pos[2]) * float64(inst.Scale),
	})
	q := iq.mul(lq)
	n := math.Sqrt(q.x*q.x + q.y*q.y + q.z*q.z + q.w*q.w)
	return Placement{
		Kind: local.Kind,
		FDID: local.FDID,
		Pos: [3]float32{
			float32(float64(inst.Pos[0]) + off[0]),
			float32(float64(inst.Pos[1]) + off[1]),
			float32(float64(inst.Pos[2]) + off[2]),
		},
		Rot:   [4]float32{float32(q.x / n), float32(q.y / n), float32(q.z / n), float32(q.w / n)},
		Scale: inst.Scale * local.Scale,
	}
}

func deg(d float64) float64 { return d * math.Pi / 180 }
