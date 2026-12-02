package navmesh

import (
	"math"
	"testing"
)

// floorsAt answers Floors from a height-to-flags map of the (x, y) points it is asked about (rounded to the yard), so a test
// can put a water floor under the point or on one of the LiquidScanDirs ring points.
type floorsAt struct {
	at map[[2]int]Floor // key: rounded x, y; the Z and Flags to answer
}

func (f floorsAt) Floors(_ uint32, x, y, lo, hi float32) ([]Floor, error) {
	k := [2]int{int(math.Round(float64(x))), int(math.Round(float64(y)))}
	if q, ok := f.at[k]; ok && q.Z >= lo && q.Z <= hi {
		return []Floor{q}, nil
	}
	return nil, nil
}

func TestLiquidAtOwnFloor(t *testing.T) {
	nav := floorsAt{at: map[[2]int]Floor{{0, 0}: {Z: 12, Flags: NavWater}}}
	got, err := LiquidAt(nav, 1, Vec3{0, 0, 12})
	if err != nil || !got.Wet || !got.Own || got.Z != 12 {
		t.Fatalf("got %+v, %v, want the point's own NavWater floor", got, err)
	}
}

func TestLiquidAtUnderNearbySurface(t *testing.T) {
	// Ground under the point, and a water floor at x = LiquidNearYd standing LiquidAboveYd + 2 above it: the bed of a basin.
	nav := floorsAt{at: map[[2]int]Floor{
		{0, 0}:                             {Z: 4, Flags: NavGround},
		{int(math.Round(LiquidNearYd)), 0}: {Z: 10, Flags: NavWater},
	}}
	got, err := LiquidAt(nav, 1, Vec3{0, 0, 4})
	if err != nil || !got.Wet || got.Own || got.Z != 10 {
		t.Fatalf("got %+v, %v, want wet under a nearby surface at z 10", got, err)
	}
}

func TestLiquidAtShoreIsDry(t *testing.T) {
	// The point stands on its own ground floor and a water floor a little above it lies within LiquidAboveYd: the shore,
	// not a surface overhead.
	nav := floorsAt{at: map[[2]int]Floor{
		{0, 0}:                             {Z: 4, Flags: NavGround},
		{int(math.Round(LiquidNearYd)), 0}: {Z: 5, Flags: NavWater},
	}}
	got, err := LiquidAt(nav, 1, Vec3{0, 0, 4})
	if err != nil || got.Wet {
		t.Fatalf("got %+v, %v, want dry (the point's own floor is ground, the water is the shore)", got, err)
	}
}

// TestLiquidAtMeshGapAtSurface: a point in a hole of the mesh over a pool (no floor of its own within LiquidOwnYd) is wet
// when a water floor within LiquidGapNearYd stands at its own level, the run leader's 0.6-yd IsSwimmable slack included. This
// is blackfathom_deeps' step 6: the mmap walk line crosses the pool on the water surface, where no polygon stands at the point.
func TestLiquidAtMeshGapAtSurface(t *testing.T) {
	nav := floorsAt{at: map[[2]int]Floor{{int(math.Round(LiquidGapNearYd)), 0}: {Z: 4, Flags: NavWater}}}
	got, err := LiquidAt(nav, 1, Vec3{0, 0, 4})
	if err != nil || !got.Wet || got.Own || got.Z != 4 {
		t.Fatalf("got %+v, %v, want wet from the nearby surface at its own level", got, err)
	}
}

// TestLiquidAtGapBesideShoreIsDry: a floorless point beside a shore, with the water's surface LiquidGapNearYd or less away
// but more than LiquidLevelSlackYd below it, is dry: the gap window reads water at the point's own level (the run leader's
// jump-height band), so a shore standing above the pool is not the pool under the point.
func TestLiquidAtGapBesideShoreIsDry(t *testing.T) {
	p := Vec3{0, 0, 4}
	nav := floorsAt{at: map[[2]int]Floor{
		{int(math.Round(LiquidGapNearYd)), 0}: {Z: 4 - LiquidLevelSlackYd - 0.1, Flags: NavWater},
	}}
	got, err := LiquidAt(nav, 1, p)
	if err != nil || got.Wet {
		t.Fatalf("got %+v, %v, want dry (the shore beside the point stands below the gap's level band)", got, err)
	}
}

// TestLiquidAtFloorlessUnderNearbySurface: a floorless point can also stand under a surface LiquidAboveYd or more above
// it, and that band keeps the full LiquidNearYd window (the old detection the gap band must not replace).
func TestLiquidAtFloorlessUnderNearbySurface(t *testing.T) {
	nav := floorsAt{at: map[[2]int]Floor{
		{int(math.Round(LiquidNearYd)), 0}: {Z: 4 + LiquidAboveYd + 1, Flags: NavWater},
	}}
	got, err := LiquidAt(nav, 1, Vec3{0, 0, 4})
	if err != nil || !got.Wet || !got.Gap || got.Radius != LiquidNearYd {
		t.Fatalf("got %+v, %v, want wet, floorless, from the full LiquidNearYd window", got, err)
	}
}

// TestLiquidAtGapWaterBeyondTheGapWindowIsDry: a point just off its ground polygon with the pool's surface at the same level
// but beyond LiquidGapNearYd is not called wet: the width of that window is what keeps a shore waypoint from being erased.
func TestLiquidAtGapWaterBeyondTheGapWindowIsDry(t *testing.T) {
	nav := floorsAt{at: map[[2]int]Floor{{int(math.Round(LiquidNearYd)), 0}: {Z: 4, Flags: NavWater}}}
	got, err := LiquidAt(nav, 1, Vec3{0, 0, 4})
	if err != nil || got.Wet {
		t.Fatalf("got %+v, %v, want dry (the water is farther than the gap window)", got, err)
	}
}

func TestLiquidAtDry(t *testing.T) {
	nav := floorsAt{at: map[[2]int]Floor{{0, 0}: {Z: 8, Flags: NavGround}}}
	got, err := LiquidAt(nav, 1, Vec3{0, 0, 8})
	if err != nil || got.Wet {
		t.Fatalf("got %+v, %v, want dry", got, err)
	}
}
