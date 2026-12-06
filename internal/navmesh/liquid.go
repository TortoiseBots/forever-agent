package navmesh

import "math"

// The liquid check's windows, in yards.
const (
	// LiquidOwnYd is how close to the point's z its floor must be to be its own surface (planlint's off-floor rule).
	LiquidOwnYd = 1.5
	// LiquidNearYd is how far round the point the mesh's water polygons are looked for.
	LiquidNearYd = 6.0
	// LiquidGapNearYd is the same for a point with no floor of its own, and it is one liquid grid cell: the client cuts a
	// 533.3-yd map tile into 128 cells (4.17 yd a cell), so a same-level surface within one cell is the pool the point
	// floats over; a surface in the next cell is the shore's own cell, not under the point.
	LiquidGapNearYd = 4.0
	// LiquidAboveYd is how far below a nearby water floor a point must stand to be under its surface.
	LiquidAboveYd = 2.0
	// LiquidLevelSlackYd is how far above a liquid surface a point may stand and still be in it: the client's jump height
	// (0.6 yd), which its liquid probe adds to the surface when it decides whether a point is in the water, and the run
	// leader's move rule applies it to every sample. A point below the surface is wading or swimming and is answered by
	// the own-floor rule instead, so the band is one-sided.
	LiquidLevelSlackYd = 0.6
	// LiquidScanDirs is the number of directions the nearby water is looked for in.
	LiquidScanDirs = 8
	// liquidScanUpYd bounds how high above the point the nearby water is looked for (deeper basins).
	liquidScanUpYd = 30.0
)

// Liquid is a navmesh answer to LiquidAt: whether the point is in or under a liquid, and the water floor that says so. Own
// says the water is the point's own floor; else it is a nearby water floor, LiquidAboveYd or more above the point, or at the
// point's own level when the point floats in a hole of the mesh (LiquidLevelSlackYd).
type Liquid struct {
	Wet   bool
	Z     float32
	Where Vec3
	Own   bool
	// Gap says the point has no floor of its own and was judged from a nearby surface at its own level (the pool's walk
	// line), not from its own or a nearby water floor.
	Gap bool
	// Radius is the nearby scan's radius in yards (LiquidNearYd, or LiquidGapNearYd for a gap point), for the messages.
	Radius float32
}

// DeepWaterAt says whether the mesh puts p in or under water (LiquidAt's wet answer from the water polygons): ocean or
// water at any depth. Lava and slime are not water: a point in a damaging liquid answers dry here, and the run refuses
// it as before. *Planner is one of these.
func (p *Planner) DeepWaterAt(mapID uint32, v Vec3) (bool, error) {
	liq, err := LiquidAt(p, mapID, v)
	if err != nil {
		return false, err
	}
	return liq.Wet, nil
}

// FloorReader is what LiquidAt asks of the navmesh: Floors. *Planner, planlint.Nav and the route-regen planner all are one.
type FloorReader interface {
	Floors(mapID uint32, x, y, lo, hi float32) ([]Floor, error)
}

// WaterFlagger is what LiquidAt asks of a reader that knows its polygon-flag table. *Planner is one: a Forever mesh
// gives water 0x04 (NavWater 0x08 is magma there), so a reader that hard-coded 0x08 would call a lava bed water.
type WaterFlagger interface {
	WaterFlag() uint16
}

// WaterFlag is the polygon-flag bit this format gives water (Format.Terrain().Water).
func (p *Planner) WaterFlag() uint16 { return p.format.Terrain().Water }

// LiquidAt says whether the mesh puts p in or under a liquid. The mmap generator flags the liquid's bed as NavWater where the
// liquid is at least a body deep, and plain ground over the shallows, so the point's own floor is the first answer; a point
// whose own floor is ground but that stands under a nearby water floor is in the water too (the lake bed a walk dips
// into, the canal under its rim). A point with no floor of its own in the mesh (the deep middle of a pool, where the walk
// line floats on the surface) is wet when a nearby water floor stands at its own level, the run leader's 0.6-yd swimmable
// slack included. Both answers are the tiles' own area flags: nothing is guessed from heights.
func LiquidAt(nav FloorReader, mapID uint32, p Vec3) (Liquid, error) {
	water := uint16(NavWater) // the 1.12 bit, for a reader that cannot say
	if w, ok := nav.(WaterFlagger); ok {
		water = w.WaterFlag()
	}
	fl, err := nav.Floors(mapID, p[0], p[1], p[2]-LiquidOwnYd, p[2]+LiquidOwnYd)
	if err != nil {
		return Liquid{}, err
	}
	own, ownD := Liquid{}, float32(math.MaxFloat32)
	for _, f := range fl {
		if f.Flags&water == 0 {
			continue
		}
		if d := float32(math.Abs(float64(f.Z - p[2]))); d <= LiquidOwnYd && d < ownD {
			own, ownD = Liquid{Wet: true, Z: f.Z, Where: p, Own: true}, d
		}
	}
	if own.Wet {
		return own, nil
	}
	// The nearby scan has two bands. A point with its own floor, or a floorless one, can stand under a surface
	// LiquidAboveYd or more above it (the lake bed a walk dips into, a submerged point): that band is read round the
	// full LiquidNearYd window. A point that floats in a hole of the mesh (the deep middle of a pool, where no walkable
	// polygon is left) is the other case: its surface stands at or just above its z, never LiquidAboveYd above it, and
	// the run leader's move rule refuses it when the level is within LiquidLevelSlackYd. That band is read within one
	// liquid grid cell (LiquidGapNearYd), because a same-level surface in the next cell is the shore, not the pool under
	// the point. A floorless point is wet from either band; Gap says it has no floor of its own to wade on.
	floorless := len(fl) == 0
	best := Liquid{}
	scan := func(r, lo float32) error {
		for k := range LiquidScanDirs {
			a := 2 * math.Pi * float64(k) / LiquidScanDirs
			q := Vec3{p[0] + r*float32(math.Cos(a)), p[1] + r*float32(math.Sin(a)), p[2]}
			fl, err := nav.Floors(mapID, q[0], q[1], lo, q[2]+liquidScanUpYd)
			if err != nil {
				return err
			}
			for _, f := range fl {
				if f.Flags&water == 0 {
					continue
				}
				if !best.Wet || f.Z < best.Z {
					best = Liquid{Wet: true, Z: f.Z, Where: q, Gap: floorless, Radius: r}
				}
			}
		}
		return nil
	}
	if floorless {
		if err := scan(LiquidGapNearYd, p[2]-LiquidLevelSlackYd); err != nil {
			return Liquid{}, err
		}
	}
	if err := scan(LiquidNearYd, p[2]+LiquidAboveYd); err != nil {
		return Liquid{}, err
	}
	return best, nil
}
