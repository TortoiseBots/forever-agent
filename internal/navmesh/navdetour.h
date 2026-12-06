// navdetour.h - a small C API over the core's Detour for the cgo engine (engine_cgo.go).
// Coordinates in and out are WoW (x, y, z); Detour's own are (y, z, x).
#ifndef TURTLE_AGENT_NAVDETOUR_H
#define TURTLE_AGENT_NAVDETOUR_H

#ifdef __cplusplus
extern "C" {
#endif

// 100 * DT_NAVMESH_VERSION + sizeof(dtPolyRef): 708 is the core's build (Detour 7, 64-bit refs).
int nd_version(void);

// params: the map's NNN.mmap file, a raw dtNavMeshParams (28 bytes). NULL when Detour refuses it.
void* nd_create(const unsigned char* params, int size);
void nd_destroy(void* h);

// A whole .mmtile file. mmapVersion is the generator version the file must carry (6 for the 1.12
// format, 16 for ForeverCore; the tile header layout is the same 20 bytes). 0 added (*tile = its ref);
// -1 bad header, -2 mmap/Detour version mismatch, -3 truncated, -4 Detour refused the tile.
int nd_add_tile(void* h, const unsigned char* file, int size, unsigned mmapVersion, unsigned long long* tile);

// Unloads a tile nd_add_tile added. 0 done, -1 Detour refused.
int nd_remove_tile(void* h, unsigned long long tile);

// The nearest walkable point to p within the half extents ext (WoW x/y, then height).
// 0 found (out set), -1 none.
int nd_nearest(void* h, const float* p, const float* ext, unsigned short include, unsigned short exclude,
               float* out);

// The closest point of each walkable polygon within the half extents ext (WoW x/y, then height), nearest first:
// up to max of them, each as WoW (x, y, z); returns the count, -1 when Detour fails. The nearest is not always the
// answer (a point inside an avoid box is refused, and the next one is tried), so the caller sees the order.
int nd_nearest_candidates(void* h, const float* p, const float* ext, unsigned short include, unsigned short exclude,
                          float* out, int max);

// The navmesh surfaces at (p[0], p[1]) from height lo to hi, any polygon flags (a falling body
// lands on ground, water, lava and too-steep slopes alike): up to max heights in z and their
// polygon flags in flags. Returns the count, or -1 when Detour fails.
int nd_floors(void* h, const float* p, float lo, float hi, float* z, unsigned short* flags, int max);

// The polygons of every loaded tile whose bounds overlap the box box = {x0, y0, x1, y1} (WoW x/y, x0 <= x1,
// y0 <= y1), for drawing: per polygon n, the polygon flags, then n corners as WoW (x, y, z). Off-mesh connections
// are skipped. Returns the number of floats the answer takes; at most max of them are written to out (out may be
// NULL with max 0 to ask the size). -1 when Detour has no mesh.
int nd_polys(void* h, const float* box, float* out, int max);

// Adds flag to the polygon flags of every loaded polygon whose part inside box = {x0, y0, z0, x1, y1, z1} (WoW; x0 <= x1, y0 <= y1,
// z0 <= z1; the polygon clipped by the box's planes) covers at least share (0 to 1) of its (x, y) area: the plan's avoid boxes mark ground
// the tiles do not flag (shallow lava the mmap generator leaves as ground) as NAV_MAGMA, so the walk filter keeps out of it. Returns the
// count of polygons it marked, -1 when Detour has no mesh.
int nd_mark_box(void* h, const float* box, unsigned short flag, float share);

// nd_server_path replays the server's own query (the core's PathInfo: BuildPolyPath +
// findSmoothPath, MoveMap.cpp:333): 2048 search nodes, at most 256 polys, ground|water
// included, nothing excluded, a smoothed path of at most 256 points.
int nd_server_path(void* h, const float* start, const float* end, float* out, int max_points, int* count, float* actual_end, unsigned* type, float* start_dist, float* end_dist);
// A walkability ray along the mesh surface from start to end (WoW x, y, z; the height of end is ignored, the ray runs
// over the polygons). 0 done: *t = the fraction of the way from start to end at which the ray meets the mesh's edge
// (an unwalkable polygon, a missing tile, a wall of the mesh), or a value over 1 when it reaches end; -1 start is off the mesh;
// -3 Detour failure. The visited-polygon list the query fills is bounded (256), so a long ray cannot overrun it.
int nd_raycast(void* h, const float* start, const float* end, unsigned short include, unsigned short exclude,
               float* t);

// findPath + findStraightPath between the floor points under start and end, as the
// server's PathFinder. 0 complete, 1 partial (out ends at the reachable point nearest the
// goal), 2 partial because the goal is over 7 yd from the mesh, -1 start off the mesh,
// -2 goal off the mesh, -3 Detour failure. *count = points written (3 floats each); goal
// = the floor point found for end (set from 0 up).
int nd_find_path(void* h, const float* start, const float* end, unsigned short include, unsigned short exclude,
                 float* out, int max_points, int* count, float* goal);

// nd_route plans the Forever client's walk route the way PathGenerator::BuildPolyPath does for a bot
// player: GetPolyByLocation's 3 x 5 x 3 yd search box, then 3 x 50 x 3 (PathGenerator.cpp:425-493), a
// 512-poly/512-point budget (PathGenerator.h:38-43), a goal over 7 yd from the mesh clamped to its
// polygon and the route marked partial, and Detour's straight path as the corners (not the server's
// smooth path). *kind: 0 complete (normal), 1 partial (incomplete), 2 none (nopath). *snappedStart and
// *snappedEnd are the points on the mesh the route runs between; *flags is the OR of every corridor
// polygon's flags; *sdist/*edist are the asked points' 3-D distance to their polygons (FLT_MAX when
// there is none). Return 0 on a written answer, -1 when the start is off the mesh, -2 the end, -3 a
// Detour failure.
int nd_route(void* h, const float* start, const float* end, unsigned short include, unsigned short exclude,
             float* out, int max_points, int* count, float* snapped_start, float* snapped_end,
             unsigned* kind, unsigned short* flags, float* sdist, float* edist);

// nd_forever_server_path replays ForeverCore's PathGenerator::CalculatePath for one fresh query on a
// grounded walker: GetPolyByLocation (3 x 5 x 3 then 3 x 50 x 3), the 7-yd far-from-poly clamp, findPath
// with the poly budget, and FindSmoothPath (4-yd steps, 0.3-yd slop, the corridor surface filter) with the
// point budget. slope is Pathfinding.SlopeCoefficient (0 disables the slope cost); bot_player 1 uses the
// bot player's 512 polygon/point budgets, 0 the 74/74 of a real player or a creature. start and end are WoW
// (x, y, z); out takes up to max_points points in the same order; actual_end is BuildShortcut's/FindSmoothPath's
// last point (the asked goal when no path was built); type is the raw PATHFIND_* bit set (PathGenerator.h:53-61);
// poly_count is the polygon corridor's length (0 for a shortcut); start_dist/end_dist are the asked points'
// distance to their polygons (0 when there is none). 0 done, -1 for a null handle. A missing tile or an
// off-mesh start/goal is an answer (NOPATH or NORMAL|NOT_USING_PATH), not an error.
int nd_forever_server_path(void* h, const float* start, const float* end, float slope, int bot_player,
                           float* out, int max_points, int* count, float* actual_end, unsigned* type,
                           int* poly_count, float* start_dist, float* end_dist);

#ifdef __cplusplus
}
#endif

#endif
