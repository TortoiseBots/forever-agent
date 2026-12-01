package navmesh

import (
	"errors"
	"fmt"
)

// ForeverPathOptions are the PathGenerator inputs the server takes from its config and the unit's
// session (PathGenerator.cpp:125-157, :1205-1322). The zero value is a bot player with the slope cost
// off, which is the server's default (Pathfinding.SlopeCoefficient = 0.0).
type ForeverPathOptions struct {
	// SlopeCoefficient is Pathfinding.SlopeCoefficient: a segment on a 30-degree slope costs
	// 1 + 30*coefficient/100 times its length (1.3 at 1.0), capped at 2.0. 0 disables it.
	SlopeCoefficient float32
	// RealPlayer asks with a real player's (or creature's) budgets: 74 polygons and 74 points instead
	// of a bot player's 512 (PathGenerator.h DEFAULT_*_PATH_LENGTH, MAX_*_PATH_LENGTH).
	RealPlayer bool
}

// ForeverServerPath replays ForeverCore's PathGenerator query for one fresh hop on a map, which is how
// the bot module's lead-move judge decides whether a move can be walked (TbRunOrders.cpp:
// PathGenerator(bot).CalculatePath(from, to, forceDest=false)). The answer is the SMOOTHED path (4-yd
// steps, 0.3-yd slop), whose corridor has the bot player's or a real player's budget and can be shorter
// than the goal where the poly or point budget runs out; the type bits say whether it is normal,
// incomplete, a shortcut or nothing.
//
// The port is a grounded walker: no previous corridor (a fresh PathGenerator), no raycast or straight
// path, no flying/swimming/falling case, no liquid route check, and the map's force filter flags empty.
// NormalizePath (terrain height) is not ported, so Points' Z is the mesh Z. The error is for what a retry
// will not fix (no folder, no map, a broken tile, no engine, the wrong format); an unreachable goal is a
// ServerPath with PathNoPath, not an error.
func (p *Planner) ForeverServerPath(mapID uint32, from, to Vec3, o ForeverPathOptions) (ServerPath, error) {
	if p.format != Forever {
		return ServerPath{}, errors.New("navmesh: ForeverServerPath replays ForeverCore's PathGenerator; use ServerPath for a 1.12 mmap set")
	}
	if !(o.SlopeCoefficient >= 0 && o.SlopeCoefficient <= 10) { // also refuses NaN
		return ServerPath{}, fmt.Errorf("navmesh: slope coefficient %g is outside 0..10", o.SlopeCoefficient)
	}
	if p.dir == "" {
		return ServerPath{}, errors.New(`navmesh: no tiles folder; set "mmaps_dir" in the settings file`)
	}
	p.mu.Lock()
	m, err := p.mesh(mapID)
	p.mu.Unlock()
	if err != nil {
		return ServerPath{}, err
	}
	names, err := p.list(mapID)
	if err != nil {
		return ServerPath{}, err
	}
	p.mu.Lock()
	if p.maps[mapID] != m {
		p.mu.Unlock()
		return ServerPath{}, errClosed
	}
	m.missing = nil
	want := wantTiles(p.format, names, mapID, from, to, 3, p.max)
	p.mu.Unlock()
	data, err := p.fetch(m, want)
	if err != nil {
		return ServerPath{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.maps[mapID] != m {
		return ServerPath{}, errClosed
	}
	if err := p.load(m, want, data); err != nil {
		return ServerPath{}, err
	}
	typ, pts, actual, polys, sdist, edist := m.eng.foreverServerPath(from, to, o)
	sp := ServerPath{Type: typ, Points: pts, ActualEnd: actual, Polys: polys, StartDist: sdist, EndDist: edist}
	for i := 1; i < len(pts); i++ {
		sp.Length += dist3D(pts[i-1], pts[i])
	}
	return sp, nil
}
