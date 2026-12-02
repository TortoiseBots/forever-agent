package main

// The `.mmap path` answer parser and the parity comparison: the pure half of `forever path-parity`. The command's
// handler (ForeverCore's cs_mmaps.cpp HandleMmapPathCommand, read at the pinned core) queries a fresh
// PathGenerator for the GM's SELECTED UNIT as the path's start and the GM's own position as its end, and prints:
//
//	mmap path:
//	<target>'s path to <player>:
//	Building: SmoothPath
//	Result: true - Length: 19 - Type: 1
//	StartPosition     (12.000, 34.000, 5.000)
//	EndPosition       (56.000, 78.000, 5.000)
//	ActualEndPosition (55.900, 77.900, 5.000)
//
// `Length` is the smoothed point count (the core prints pointPath.size(), not a length in yards). A map without a
// loaded navmesh answers "NavMesh not loaded for current map." and no path lines. Two fields of the answer are the
// exact endpoints the server queried with, so the offline replay is asked the same hop, never a re-read one.

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/navmesh"
)

// mmapPathAnswer is one parsed `.mmap path` answer.
type mmapPathAnswer struct {
	Target    string // the selected unit, the path's start
	Player    string // the GM character, the path's end
	Building  string // SmoothPath, StraightPath or Raycast
	Result    bool   // the core's CalculatePath return
	Points    int    // the smoothed point count
	Type      uint32 // the core's PATHFIND_* bit set
	Start     navmesh.Vec3
	End       navmesh.Vec3 // the asked destination
	ActualEnd navmesh.Vec3
}

var (
	mmapPathTargetLine   = regexp.MustCompile(`^(.+)'s path to (.+):$`)
	mmapPathBuildingLine = regexp.MustCompile(`^Building: (StraightPath|SmoothPath|Raycast)$`)
	mmapPathResultLine   = regexp.MustCompile(`^Result: (true|false) - Length: ([0-9]+) - Type: ([0-9]+)$`)
	mmapPathPointLine    = regexp.MustCompile(`^(StartPosition|EndPosition|ActualEndPosition)\s+\((-?[0-9]+\.[0-9]+), (-?[0-9]+\.[0-9]+), (-?[0-9]+\.[0-9]+)\)$`)
)

// The command's refusal lines, before any path line.
const (
	mmapPathNoNavmesh = "NavMesh not loaded for current map."
	mmapPathNoTarget  = "Invalid target/source selection."
)

// parseMmapPathAnswer reads the lines one `.mmap path` reply carries. Every field the offline replay needs must be
// there: the target and player (to prove the selection took), the building (the parity is the smooth path), the
// result and type, the point count and the three positions. The refusal lines are errors, as is any missing field:
// a half-read answer is never compared.
func parseMmapPathAnswer(lines []string) (mmapPathAnswer, error) {
	var out mmapPathAnswer
	var header, target, building, result bool
	points := map[string]bool{}
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		switch {
		case line == "":
			continue
		case line == mmapPathNoNavmesh || line == mmapPathNoTarget:
			return mmapPathAnswer{}, errors.New(line)
		case line == "mmap path:":
			header = true
			continue
		}
		if m := mmapPathTargetLine.FindStringSubmatch(line); m != nil {
			if target {
				return mmapPathAnswer{}, fmt.Errorf("the answer names the path's target twice (%q)", line)
			}
			target = true
			out.Target, out.Player = m[1], m[2]
			continue
		}
		if m := mmapPathBuildingLine.FindStringSubmatch(line); m != nil {
			if building {
				return mmapPathAnswer{}, errors.New("the answer names the building twice")
			}
			building = true
			out.Building = m[1]
			continue
		}
		if m := mmapPathResultLine.FindStringSubmatch(line); m != nil {
			if result {
				return mmapPathAnswer{}, errors.New("the answer holds two Result lines")
			}
			result = true
			if m[1] == "true" {
				out.Result = true
			}
			n, err := strconv.Atoi(m[2])
			if err != nil {
				return mmapPathAnswer{}, fmt.Errorf("the answer's point count: %w", err)
			}
			out.Points = n
			t, err := strconv.ParseUint(m[3], 10, 32)
			if err != nil {
				return mmapPathAnswer{}, fmt.Errorf("the answer's type: %w", err)
			}
			out.Type = uint32(t)
			continue
		}
		if m := mmapPathPointLine.FindStringSubmatch(line); m != nil {
			if points[m[1]] {
				return mmapPathAnswer{}, fmt.Errorf("the answer holds two %s lines", m[1])
			}
			points[m[1]] = true
			v, err := mmapPathVec(m[2], m[3], m[4])
			if err != nil {
				return mmapPathAnswer{}, fmt.Errorf("the answer's %s: %w", m[1], err)
			}
			switch m[1] {
			case "StartPosition":
				out.Start = v
			case "EndPosition":
				out.End = v
			case "ActualEndPosition":
				out.ActualEnd = v
			}
			continue
		}
		if strings.HasPrefix(line, "StartPosition") || strings.HasPrefix(line, "EndPosition") || strings.HasPrefix(line, "ActualEndPosition") {
			return mmapPathAnswer{}, fmt.Errorf("malformed position line %q", line)
		}
	}
	switch {
	case !header:
		return mmapPathAnswer{}, errors.New("the answer holds no \"mmap path:\" line: it is not the command's reply")
	case !target:
		return mmapPathAnswer{}, errors.New("the answer names no path target")
	case !building:
		return mmapPathAnswer{}, errors.New("the answer names no building")
	case !result:
		return mmapPathAnswer{}, errors.New("the answer holds no Result line")
	case !points["StartPosition"] || !points["EndPosition"] || !points["ActualEndPosition"]:
		return mmapPathAnswer{}, errors.New("the answer is missing a position line")
	}
	return out, nil
}

// mmapPathVec reads the three decimals the core prints for one position.
func mmapPathVec(x, y, z string) (navmesh.Vec3, error) {
	var out navmesh.Vec3
	for i, s := range []string{x, y, z} {
		v, err := strconv.ParseFloat(s, 32)
		if err != nil {
			return navmesh.Vec3{}, err
		}
		out[i] = float32(v)
	}
	return out, nil
}

// The acceptance thresholds of one hop (issue #313, phase 3): the type bits equal, the point count within 2, the
// actual end within 1 yd sideways and 3 yd in Z (the offline replay has no terrain height normalization, so its Z is
// the mesh Z and the server may drop a point up to 6 yd onto the terrain; 3 yd leaves room for the usual drop).
const (
	pathParityPointsSlack = 2
	pathParityEndXYYd     = 1.0
	pathParityEndZYd      = 3.0
	// pathParityEpsilon keeps a delta that is the threshold to the float32's own precision inside it.
	pathParityEpsilon = 1e-3
)

// pathParityDelta is what one hop's two answers differ by, and the reasons a hop fails the thresholds. Reasons are
// empty exactly when the hop passes.
type pathParityDelta struct {
	TypeEqual bool    `json:"type_equal"`
	Points    int     `json:"points"` // server count minus offline count
	EndXY     float64 `json:"end_xy_yd"`
	EndZ      float64 `json:"end_z_yd"`
}

// pathParityCompare measures one hop: the server's `.mmap path` answer and the offline replay of the same query.
func pathParityCompare(server mmapPathAnswer, offline navmesh.ServerPath) pathParityDelta {
	dx := float64(server.ActualEnd[0]) - float64(offline.ActualEnd[0])
	dy := float64(server.ActualEnd[1]) - float64(offline.ActualEnd[1])
	dz := float64(server.ActualEnd[2]) - float64(offline.ActualEnd[2])
	return pathParityDelta{
		TypeEqual: server.Type == offline.Type,
		Points:    server.Points - len(offline.Points),
		EndXY:     math.Hypot(dx, dy),
		EndZ:      math.Abs(dz),
	}
}

// pathParityReasons names every threshold the delta misses, in a fixed order.
func pathParityReasons(d pathParityDelta) []string {
	var out []string
	if !d.TypeEqual {
		out = append(out, "type bits")
	}
	if absInt(d.Points) > pathParityPointsSlack {
		out = append(out, "point count")
	}
	if d.EndXY > pathParityEndXYYd+pathParityEpsilon {
		out = append(out, "end XY")
	}
	if d.EndZ > pathParityEndZYd+pathParityEpsilon {
		out = append(out, "end Z")
	}
	return out
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
