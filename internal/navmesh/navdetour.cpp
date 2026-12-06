//go:build cgo

// navdetour.cpp - a small C API over the core's Detour (vendored in detour/, zlib) for the
// cgo engine. The calls mirror the server's PathFinder (src/game/Maps/PathFinder.cpp):
// FindWalkPoly's extents and its "not above the point" rule, findPath, then findStraightPath.
// Unlike the server, both run between the floor points findNearestPoly found, not the asked
// start and end (see nd_find_path). Ported from wow-play-harness native/navdetour.cpp, without its
// wall margin: a headless client has no collision to catch on corners.
#include <cfloat>
#include <cstdint>
#include <cstring>
#include <utility>

#include "DetourAlloc.h"
#include "DetourCommon.h"
#include "DetourNavMesh.h"
#include "DetourNavMeshQuery.h"
#include "navdetour.h"

namespace {
const uint32_t MMAP_MAGIC = 0x4d4d4150;  // 'MMAP'
const uint32_t MMAP_VERSION = 6;         // core MoveMapSharedDefines.h
const int MAX_POLYS = 2048;              // the server keeps 256 (PathFinder.h MAX_PATH_LENGTH)
const int MAX_NODES = 65535;             // the 1.12 planner's offline node pool (Planner.Plan); unchanged
// The server's own query: one dtNavMeshQuery per map init'ed with SERVER_NODES nodes (the core's MoveMap.cpp:333).
const int SERVER_NODES = 2048;          // MoveMap.cpp:333
// Forever's route query: MMapManager.cpp:39 NAV_MESH_QUERY_MAX_NODES (raised 1024 -> 8192 there so long bot routes do
// not run out of nodes and come back incomplete). The Forever corner route (nd_route, so PathTo and walk-check) uses
// this pool so its complete/partial verdict is the server's, not the 65,535-node one's.
const int ROUTE_NODES = 8192;           // MMapManager.cpp:39
const int SERVER_MAX_POLYS = 256;       // PathFinder.h MAX_PATH_LENGTH
const int SERVER_MAX_POINTS = 256;      // PathFinder.h MAX_POINT_PATH_LENGTH
const float SMOOTH_PATH_SLOP = 0.4f;    // PathFinder.cpp getSteerTarget
const float SMOOTH_PATH_STEP_SIZE = 2.0f;  // PathFinder.cpp findSmoothPath
const unsigned PT_NORMAL = 0x1;         // PathFinder.h PATHFIND_NORMAL
const unsigned PT_SHORTCUT = 0x2;       // PATHFIND_SHORTCUT (unused: no swimming modelled)
const unsigned PT_INCOMPLETE = 0x4;     // PATHFIND_INCOMPLETE
const unsigned PT_NOPATH = 0x8;         // PATHFIND_NOPATH

struct MmapTileHeader {
    uint32_t mmapMagic, dtVersion, mmapVersion, size, usesLiquids;
};

struct Nav {
    dtNavMesh* mesh = nullptr;
    dtNavMeshQuery* query = nullptr;
    dtNavMeshQuery* route = nullptr;
    dtNavMeshQuery* server = nullptr;
};
inline void toDt(const float* w, float* d) { d[0] = w[1]; d[1] = w[2]; d[2] = w[0]; }
inline void toWow(const float* d, float* w) { w[0] = d[2]; w[1] = d[0]; w[2] = d[1]; }

dtQueryFilter makeFilter(unsigned short include, unsigned short exclude) {
    dtQueryFilter f;
    f.setIncludeFlags(include);
    f.setExcludeFlags(exclude);
    return f;
}

// PathInfo::FindWalkPoly: extents 5 yd round, 10 yd of height, and never a point more than
// 3 yd above the asked one.
dtPolyRef findWalkPoly(Nav* n, const float* p, const dtQueryFilter& f, float* closest, float* dist) {
    const float ext[3] = {5.0f, 10.0f, 5.0f};
    dtPolyRef ref = 0;
    if (dtStatusFailed(n->query->findNearestPoly(p, ext, &f, &ref, closest)) || !ref)
        return 0;
    if (closest[1] > p[1] + 3.0f)
        return 0;
    *dist = dtVdist(closest, p);
    return ref;
}
// The bytes dtNavMesh::addTile reads for a tile with this header (DetourNavMesh.cpp
// addTile's layout), so a header that claims more than the file holds is refused before
// Detour reads past the end.
uint64_t tileDataSize(const unsigned char* data) {
    auto a4 = [](uint64_t x) { return (x + 3) & ~(uint64_t)3; };
    dtMeshHeader h;
    std::memcpy(&h, data, sizeof(h));
    if (h.polyCount < 0 || h.vertCount < 0 || h.maxLinkCount < 0 || h.detailMeshCount < 0 ||
        h.detailVertCount < 0 || h.detailTriCount < 0 || h.bvNodeCount < 0 || h.offMeshConCount < 0)
        return UINT64_MAX;
    return (uint64_t)a4(sizeof(dtMeshHeader)) + a4(sizeof(float) * 3 * (uint64_t)h.vertCount) +
           a4(sizeof(dtPoly) * (uint64_t)h.polyCount) + a4(sizeof(dtLink) * (uint64_t)h.maxLinkCount) +
           a4(sizeof(dtPolyDetail) * (uint64_t)h.detailMeshCount) +
           a4(sizeof(float) * 3 * (uint64_t)h.detailVertCount) +
           a4(sizeof(unsigned char) * 4 * (uint64_t)h.detailTriCount) +
           a4(sizeof(dtBVNode) * (uint64_t)h.bvNodeCount) +
           a4(sizeof(dtOffMeshConnection) * (uint64_t)h.offMeshConCount);
}

// validateTile checks every index Detour will follow once the tile is in the mesh, and refuses the tile otherwise.
// The server added the same kind of check for the links it walks after a tile is loaded (MMapManager.cpp:469-528,
// ValidateTileLinkIntegrity: every link index below maxLinkCount or DT_NULL_LINK, with a chain-length cap); here the
// indices are the ones a file can get wrong, because a file is read once and never rebuilt:
//   * each polygon's vertCount and vertex indices (getPortalPoints, getPolyHeight, queryPolygonsInTile index
//     tile->verts[poly->verts[k]] with no range check);
//   * each edge's neighbour: 0, a local poly index + 1 below polyCount, or an external link whose direction is in
//     0..7 (connectExtLinks indexes dtOppositeTile with it, DetourNavMesh.cpp:415);
//   * the detail mesh of every ground polygon: ranges inside detailVertCount/detailTriCount, and each triangle index
//     below poly.vertCount + detail.vertCount (getPolyHeight, DetourNavMesh.cpp:682-731);
//   * the bounding volume tree: a leaf below polyCount and an escape that lands inside bvNodeCount
//     (queryPolygonsInTile, DetourNavMeshQuery.cpp:712-800);
//   * each off-mesh connection's poly: an off-mesh polygon in offMeshBase..offMeshBase+offMeshConCount
//     (baseOffMeshLinks and getOffMeshConnectionByRef, DetourNavMesh.cpp:561-616, :1500-1518).
// The ranges themselves fit the file: tileDataSize was checked against the file's bytes before this runs.
bool validateTile(const unsigned char* data, uint32_t size) {
    auto a4 = [](uint64_t x) { return (x + 3) & ~(uint64_t)3; };
    dtMeshHeader h;
    std::memcpy(&h, data, sizeof(h));
    // maxLinkCount 0 is not "no links": addTile writes links[maxLinkCount-1] (DetourNavMesh.cpp:1002), so it would
    // write before the array.
    if (h.polyCount < 0 || h.vertCount < 0 || h.maxLinkCount < 1 || h.detailMeshCount < 0 ||
        h.detailVertCount < 0 || h.detailTriCount < 0 || h.bvNodeCount < 0 || h.offMeshConCount < 0 ||
        h.offMeshBase < 0)
        return false;
    // detailMeshes[ip] is indexed by every ground polygon's index (getPolyHeight), so a ground polygon needs one.
    if (h.detailMeshCount > h.polyCount || h.offMeshBase > h.polyCount || h.offMeshConCount > h.polyCount)
        return false;
    if (tileDataSize(data) > size)
        return false;

    uint64_t off = a4(sizeof(dtMeshHeader)) + a4(sizeof(float) * 3 * (uint64_t)h.vertCount);
    const dtPoly* polys = (const dtPoly*)(data + off);
    off += a4(sizeof(dtPoly) * (uint64_t)h.polyCount);
    off += a4(sizeof(dtLink) * (uint64_t)h.maxLinkCount);  // the file's links are ignored: addTile rebuilds them
    const dtPolyDetail* detail = (const dtPolyDetail*)(data + off);
    off += a4(sizeof(dtPolyDetail) * (uint64_t)h.detailMeshCount);
    off += a4(sizeof(float) * 3 * (uint64_t)h.detailVertCount);
    const unsigned char* detailTris = data + off;
    off += a4(sizeof(unsigned char) * 4 * (uint64_t)h.detailTriCount);
    const dtBVNode* bv = (const dtBVNode*)(data + off);
    off += a4(sizeof(dtBVNode) * (uint64_t)h.bvNodeCount);
    const dtOffMeshConnection* offMesh = (const dtOffMeshConnection*)(data + off);

    for (int i = 0; i < h.polyCount; ++i) {
        const dtPoly& p = polys[i];
        const int nv = p.vertCount;
        if (p.getType() == DT_POLYTYPE_OFFMESH_CONNECTION) {
            if (nv != 2)
                return false;
            // getOffMeshConnectionByRef computes ip - offMeshBase and indexes the connection array.
            if (i < h.offMeshBase || i - h.offMeshBase >= h.offMeshConCount)
                return false;
        } else {
            if (nv < 3 || nv > DT_VERTS_PER_POLYGON)
                return false;
            if (i >= h.detailMeshCount)
                return false;
        }
        for (int k = 0; k < nv; ++k) {
            if (p.verts[k] >= h.vertCount)
                return false;
            const unsigned short nei = p.neis[k];
            if (nei == 0)
                continue;
            if (nei & DT_EXT_LINK) {
                if ((nei & 0xff) > 7)
                    return false;
            } else if ((int)(nei - 1) >= h.polyCount) {
                return false;
            }
        }
        if (p.getType() == DT_POLYTYPE_OFFMESH_CONNECTION)
            continue;
        const dtPolyDetail& d = detail[i];
        if ((uint64_t)d.vertBase + d.vertCount > (uint64_t)h.detailVertCount ||
            (uint64_t)d.triBase + d.triCount > (uint64_t)h.detailTriCount)
            return false;
        for (int j = 0; j < d.triCount; ++j) {
            const unsigned char* t = &detailTris[((uint64_t)d.triBase + j) * 4];
            for (int k = 0; k < 3; ++k)
                if (t[k] >= nv + d.vertCount)  // the polygon's own verts, then the detail verts
                    return false;
        }
    }

    for (int i = 0; i < h.offMeshConCount; ++i) {
        const dtOffMeshConnection& con = offMesh[i];
        if (con.poly >= h.polyCount || polys[con.poly].getType() != DT_POLYTYPE_OFFMESH_CONNECTION)
            return false;
    }

    for (int i = 0; i < h.bvNodeCount; ++i) {
        const int idx = bv[i].i;
        if (idx >= 0) {
            if (idx >= h.polyCount)
                return false;
        } else {
            const int escape = -idx;
            if (escape < 1 || (int64_t)i + escape > h.bvNodeCount)
                return false;
        }
    }
    return true;
}
}  // namespace

extern "C" int nd_version(void) { return 100 * DT_NAVMESH_VERSION + (int)sizeof(dtPolyRef); }

extern "C" void* nd_create(const unsigned char* params, int size) {
    if (size < (int)sizeof(dtNavMeshParams))
        return nullptr;
    dtNavMeshParams p;
    std::memcpy(&p, params, sizeof(p));
    Nav* n = new Nav;
    n->mesh = dtAllocNavMesh();
    n->query = dtAllocNavMeshQuery();
    n->route = dtAllocNavMeshQuery();
    n->server = dtAllocNavMeshQuery();
    if (!n->mesh || !n->query || !n->route || !n->server || dtStatusFailed(n->mesh->init(&p)) ||
        dtStatusFailed(n->query->init(n->mesh, MAX_NODES)) ||
        dtStatusFailed(n->route->init(n->mesh, ROUTE_NODES)) ||
        dtStatusFailed(n->server->init(n->mesh, SERVER_NODES))) {
        dtFreeNavMeshQuery(n->server);
        dtFreeNavMeshQuery(n->route);
        dtFreeNavMeshQuery(n->query);
        dtFreeNavMesh(n->mesh);
        delete n;
        return nullptr;
    }
    return n;
}

extern "C" void nd_destroy(void* h) {
    Nav* n = (Nav*)h;
    if (!n)
        return;
    dtFreeNavMeshQuery(n->server);
    dtFreeNavMeshQuery(n->route);
    dtFreeNavMeshQuery(n->query);
    dtFreeNavMesh(n->mesh);
    delete n;
}

extern "C" int nd_add_tile(void* h, const unsigned char* file, int size, unsigned mmapVersion,
                          unsigned long long* tile) {
    Nav* n = (Nav*)h;
    if (!n || size < (int)sizeof(MmapTileHeader))
        return -1;
    MmapTileHeader hd;
    std::memcpy(&hd, file, sizeof(hd));
    if (hd.mmapMagic != MMAP_MAGIC)
        return -1;
    if (hd.mmapVersion != mmapVersion || hd.dtVersion != (uint32_t)DT_NAVMESH_VERSION)
        return -2;
    if (hd.size > (uint32_t)size - sizeof(hd))
        return -3;
    if (hd.size < sizeof(dtMeshHeader) || tileDataSize(file + sizeof(hd)) > hd.size)
        return -3;
    if (!validateTile(file + sizeof(hd), hd.size))
        return -5;
    unsigned char* data = (unsigned char*)dtAlloc(hd.size, DT_ALLOC_PERM);
    if (!data)
        return -4;
    std::memcpy(data, file + sizeof(hd), hd.size);
    dtTileRef ref = 0;
    if (dtStatusFailed(n->mesh->addTile(data, (int)hd.size, DT_TILE_FREE_DATA, 0, &ref))) {
        dtFree(data);
        return -4;
    }
    *tile = ref;
    return 0;
}

extern "C" int nd_remove_tile(void* h, unsigned long long tile) {
    Nav* n = (Nav*)h;
    return dtStatusFailed(n->mesh->removeTile((dtTileRef)tile, nullptr, nullptr)) ? -1 : 0;
}

extern "C" int nd_nearest(void* h, const float* p, const float* ext, unsigned short include,
                          unsigned short exclude, float* out) {
    Nav* n = (Nav*)h;
    dtQueryFilter f = makeFilter(include, exclude);
    float dp[3], dext[3] = {ext[1], ext[2], ext[0]}, c[3];
    toDt(p, dp);
    dtPolyRef ref = 0;
    if (dtStatusFailed(n->query->findNearestPoly(dp, dext, &f, &ref, c)) || !ref)
        return -1;
    toWow(c, out);
    return 0;
}

extern "C" int nd_nearest_candidates(void* h, const float* p, const float* ext, unsigned short include,
                                     unsigned short exclude, float* out, int max) {
    Nav* n = (Nav*)h;
    if (!n || !out || max <= 0)
        return -1;
    if (max > 128)
        max = 128;
    dtQueryFilter f = makeFilter(include, exclude);
    float dp[3], dext[3] = {ext[1], ext[2], ext[0]};
    toDt(p, dp);
    dtPolyRef refs[128];
    int nrefs = 0;
    if (dtStatusFailed(n->query->queryPolygons(dp, dext, &f, refs, &nrefs, 128)))
        return -1;
    struct Cand {
        float d2;
        float p[3];
    } cands[128];
    int nc = 0;
    for (int i = 0; i < nrefs; ++i) {
        float c[3];
        if (dtStatusFailed(n->query->closestPointOnPoly(refs[i], dp, c, nullptr)))
            continue;
        const float dx = c[0] - dp[0], dy = c[1] - dp[1], dz = c[2] - dp[2];
        const float d2 = dx * dx + dy * dy + dz * dz;
        int j;
        if (nc < max) {
            j = nc; // the slot is counted once, after it is written (see the ++nc below)
        } else {
            if (d2 >= cands[max - 1].d2)
                continue; // farther than every kept candidate
            j = max - 1;
        }
        while (j > 0 && cands[j - 1].d2 > d2) {
            cands[j] = cands[j - 1];
            --j;
        }
        cands[j].d2 = d2;
        std::memcpy(cands[j].p, c, sizeof(c));
        if (nc < max)
            ++nc;
    }
    for (int i = 0; i < nc; ++i) {
        float w[3];
        toWow(cands[i].p, w);
        out[3 * i] = w[0];
        out[3 * i + 1] = w[1];
        out[3 * i + 2] = w[2];
    }
    return nc;
}

extern "C" int nd_floors(void* h, const float* p, float lo, float hi, float* z, unsigned short* flags, int max) {
    Nav* n = (Nav*)h;
    dtQueryFilter f = makeFilter(0xffff, 0);
    // A thin column round the point: every polygon whose bounds overlap it, then the
    // surface height of each one the point lies over.
    float w[3] = {p[0], p[1], (lo + hi) / 2}, c[3];
    toDt(w, c);
    const float ext[3] = {0.05f, (hi - lo) / 2 + 0.5f, 0.05f};
    dtPolyRef refs[64];
    int nrefs = 0;
    if (dtStatusFailed(n->query->queryPolygons(c, ext, &f, refs, &nrefs, 64)))
        return -1;
    int count = 0;
    for (int i = 0; i < nrefs && count < max; ++i) {
        float y = 0;
        if (dtStatusFailed(n->query->getPolyHeight(refs[i], c, &y)) || y < lo || y > hi)
            continue;
        unsigned short fl = 0;
        n->mesh->getPolyFlags(refs[i], &fl);
        z[count] = y;
        flags[count] = fl;
        ++count;
    }
    return count;
}

extern "C" int nd_polys(void* h, const float* box, float* out, int max) {
    Nav* n = (Nav*)h;
    if (!n || !n->mesh)
        return -1;
    long total = 0;
    const dtNavMesh* mesh = n->mesh;
    for (int ti = 0; ti < mesh->getMaxTiles(); ++ti) {
        const dtMeshTile* t = mesh->getTile(ti);
        if (!t || !t->header)
            continue;
        // Detour's bounds are (y, z, x): the tile's WoW box is x from bmin[2] to bmax[2], y from bmin[0] to bmax[0].
        if (t->header->bmax[2] < box[0] || t->header->bmin[2] > box[2] || t->header->bmax[0] < box[1] ||
            t->header->bmin[0] > box[3])
            continue;
        for (int pi = 0; pi < t->header->polyCount; ++pi) {
            const dtPoly* p = &t->polys[pi];
            if (p->getType() != DT_POLYTYPE_GROUND || p->vertCount < 3)
                continue;
            float lo[2] = {1e30f, 1e30f}, hi[2] = {-1e30f, -1e30f};
            for (int k = 0; k < p->vertCount; ++k) {
                const float* v = &t->verts[p->verts[k] * 3];
                lo[0] = v[2] < lo[0] ? v[2] : lo[0];
                hi[0] = v[2] > hi[0] ? v[2] : hi[0];
                lo[1] = v[0] < lo[1] ? v[0] : lo[1];
                hi[1] = v[0] > hi[1] ? v[0] : hi[1];
            }
            if (hi[0] < box[0] || lo[0] > box[2] || hi[1] < box[1] || lo[1] > box[3])
                continue;
            long need = 2 + 3L * p->vertCount;
            if (out && total + need <= max) {
                float* o = out + total;
                o[0] = (float)p->vertCount;
                o[1] = (float)p->flags;
                for (int k = 0; k < p->vertCount; ++k)
                    toWow(&t->verts[p->verts[k] * 3], o + 2 + 3 * k);
            }
            total += need;
        }
    }
    return (int)total;
}

namespace {
// clipPlane keeps the part of the convex polygon in (n points, WoW x, y, z) where coordinate axis is >= v (keepAbove) or <= v, written
// to out; it returns the new point count. The cut edges' points are interpolated on all three coordinates.
int clipPlane(const float* in, int n, int axis, float v, bool keepAbove, float* out) {
    int m = 0;
    for (int i = 0; i < n; ++i) {
        const float* a = &in[3 * i];
        const float* b = &in[3 * ((i + 1) % n)];
        const float da = keepAbove ? a[axis] - v : v - a[axis];
        const float db = keepAbove ? b[axis] - v : v - b[axis];
        if (da >= 0) {
            std::memcpy(&out[3 * m++], a, 3 * sizeof(float));
        }
        if ((da >= 0) != (db >= 0)) {
            const float t = da / (da - db);
            for (int k = 0; k < 3; ++k)
                out[3 * m + k] = a[k] + (b[k] - a[k]) * t;
            ++m;
        }
    }
    return m;
}

// area2D is the area of the polygon's (x, y) projection.
float area2D(const float* p, int n) {
    float a = 0;
    for (int i = 0; i < n; ++i) {
        const float* u = &p[3 * i];
        const float* w = &p[3 * ((i + 1) % n)];
        a += u[0] * w[1] - w[0] * u[1];
    }
    return a < 0 ? -a / 2 : a / 2;
}
}  // namespace

// The polygons whose part inside box = {x0, y0, z0, x1, y1, z1} (WoW, x0 <= x1, ...) covers at least share of their (x, y) area
// get flag added to their flags, in every loaded tile. The part inside is the polygon clipped by the box's six planes (its corners'
// heights interpolated along its edges), so a box that crosses a polygon without holding a corner counts, and a corner that dips
// into a box does not take a whole corridor polygon with it. Returns how many polygons it marked.
extern "C" int nd_mark_box(void* h, const float* box, unsigned short flag, float share) {
    Nav* n = (Nav*)h;
    if (!n || !n->mesh)
        return -1;
    dtNavMesh* mesh = n->mesh;
    int marked = 0;
    // A clip by six planes adds at most one point per plane.
    float bufA[3 * (DT_VERTS_PER_POLYGON + 8)], bufB[3 * (DT_VERTS_PER_POLYGON + 8)];
    for (int ti = 0; ti < mesh->getMaxTiles(); ++ti) {
        const dtMeshTile* t = ((const dtNavMesh*)mesh)->getTile(ti);
        if (!t || !t->header)
            continue;
        if (t->header->bmax[2] < box[0] || t->header->bmin[2] > box[3] || t->header->bmax[0] < box[1] ||
            t->header->bmin[0] > box[4])
            continue;
        const dtPolyRef base = mesh->getPolyRefBase(t);
        for (int pi = 0; pi < t->header->polyCount; ++pi) {
            const dtPoly* p = &t->polys[pi];
            if (p->getType() != DT_POLYTYPE_GROUND || p->vertCount < 3)
                continue;
            int m = p->vertCount;
            for (int k = 0; k < m; ++k)
                toWow(&t->verts[p->verts[k] * 3], &bufA[3 * k]);
            const float whole = area2D(bufA, m);
            if (whole <= 0)
                continue;
            float* cur = bufA;
            float* nxt = bufB;
            for (int axis = 0; axis < 3 && m > 0; ++axis) {
                m = clipPlane(cur, m, axis, box[axis], true, nxt);
                std::swap(cur, nxt);
                if (m == 0)
                    break;
                m = clipPlane(cur, m, axis, box[axis + 3], false, nxt);
                std::swap(cur, nxt);
            }
            if (m < 3 || area2D(cur, m) < share * whole)
                continue;
            if (dtStatusSucceed(mesh->setPolyFlags(base | (dtPolyRef)pi, p->flags | flag)))
                ++marked;
        }
    }
    return marked;
}

extern "C" int nd_raycast(void* h, const float* start, const float* end, unsigned short include,
                          unsigned short exclude, float* t) {
    Nav* n = (Nav*)h;
    if (!n || !n->mesh || !n->query || !t)
        return -3;
    *t = 0;
    dtQueryFilter f = makeFilter(include, exclude);
    float s[3], e[3], sc[3], sdist = 0, normal[3] = {0, 0, 0};
    toDt(start, s);
    toDt(end, e);
    dtPolyRef sref = findWalkPoly(n, s, f, sc, &sdist);
    if (!sref)
        return -1;
    // The ray runs from the floor point under start; Detour reads only the horizontal part of end.
    const int maxPath = 256;
    dtPolyRef visited[maxPath];
    int visitedCount = 0;
    float hit = 0;
    if (dtStatusFailed(n->query->raycast(sref, sc, e, &f, &hit, normal, visited, &visitedCount, maxPath)))
        return -3;
    *t = hit;
    return 0;
}

extern "C" int nd_find_path(void* h, const float* start, const float* end, unsigned short include,
                            unsigned short exclude, float* out, int max_points, int* count, float* goal) {
    Nav* n = (Nav*)h;
    *count = 0;
    dtQueryFilter f = makeFilter(include, exclude);
    float s[3], e[3], sc[3], ec[3], sdist = 0, edist = 0;
    toDt(start, s);
    toDt(end, e);
    dtPolyRef sref = findWalkPoly(n, s, f, sc, &sdist);
    if (!sref)
        return -1;
    dtPolyRef eref = findWalkPoly(n, e, f, ec, &edist);
    if (!eref)
        return -2;
    toWow(ec, goal);
    // The path runs between the points on the floor (findNearestPoly's closest points on
    // the detail surface), not the asked ones: findStraightPath keeps an end inside its
    // polygon as it is, height and all, and a walk to a point yards above or below the
    // floor trips the anticheat's z speed check. BuildPolyPath's rule stays: a goal over
    // 7 yd from the mesh makes the path incomplete.
    int result = edist > 7.0f ? 2 : 0;
    dtPolyRef polys[MAX_POLYS];
    int np = 0;
    dtStatus st = n->query->findPath(sref, eref, sc, ec, &f, polys, &np, MAX_POLYS);
    if (dtStatusFailed(st) || np == 0)
        return -3;
    if (polys[np - 1] != eref || dtStatusDetail(st, DT_PARTIAL_RESULT))
        result = 1;
    int npts = 0;
    if (dtStatusFailed(n->query->findStraightPath(sc, ec, polys, np, out, nullptr, nullptr, &npts, max_points)) ||
        npts < 1)
        return -3;
    for (int i = 0; i < npts; ++i) {
        float d[3];
        dtVcopy(d, &out[i * 3]);
        toWow(d, &out[i * 3]);
    }
    *count = npts;
    return result;
}

// ---- The Forever client's corner route: PathGenerator::GetPolyByLocation's search boxes, the bot
// player's 512-poly budget, the far-from-poly rule, then Detour's straight path. ----

const int ROUTE_MAX_POLYS = 512;   // PathGenerator.h MAX_PATH_LENGTH (a bot player)
const int ROUTE_MAX_POINTS = 512;  // PathGenerator.h MAX_POINT_PATH_LENGTH
const float FAR_FROM_POLY = 7.0f;  // PathGenerator.cpp:569

// PathGenerator::PreferPolyAtHeight (PathGenerator.cpp:392-424): of the polygons the point stands
// over, take the one whose surface is nearest in height. A unit on a ledge two yards above a lava
// floor must not be put on the lava.
static dtPolyRef preferPolyAtHeight(dtNavMeshQuery* q, const float* point, const float* extents,
                                    dtPolyRef nearestRef, float* nearestPoint, const dtQueryFilter& f) {
    bool overPoly = false;
    float onPoly[3];
    if (dtStatusFailed(q->closestPointOnPoly(nearestRef, point, onPoly, &overPoly)) || !overPoly)
        return nearestRef;
    float bestHeight = fabsf(point[1] - onPoly[1]);
    dtPolyRef polys[128];
    int polyCount = 0;
    if (dtStatusFailed(q->queryPolygons(point, extents, &f, polys, &polyCount, 128)))
        return nearestRef;
    dtPolyRef bestRef = nearestRef;
    for (int i = 0; i < polyCount; ++i) {
        if (polys[i] == nearestRef)
            continue;
        float candidate[3];
        bool candidateOver = false;
        if (dtStatusFailed(q->closestPointOnPoly(polys[i], point, candidate, &candidateOver)) ||
            !candidateOver)
            continue;
        float height = fabsf(point[1] - candidate[1]);
        if (height < bestHeight) {
            bestHeight = height;
            bestRef = polys[i];
            dtVcopy(nearestPoint, candidate);
        }
    }
    return bestRef;
}

// PathGenerator::GetPolyByLocation (PathGenerator.cpp:425-493) without the old-path lookup this
// client has none of: a 3 x 5 x 3 yd box, then 3 x 50 x 3 yd. FLT_MAX when neither finds a polygon.
static dtPolyRef polyByLocation(dtNavMeshQuery* q, const float* point, const dtQueryFilter& f, float* closest,
                                float* dist) {
    const float ext[3] = {3.0f, 5.0f, 3.0f};
    dtPolyRef ref = 0;
    if (dtStatusSucceed(q->findNearestPoly(point, ext, &f, &ref, closest)) && ref) {
        ref = preferPolyAtHeight(q, point, ext, ref, closest, f);
        *dist = dtVdist(closest, point);
        return ref;
    }
    const float wide[3] = {3.0f, 50.0f, 3.0f};
    if (dtStatusSucceed(q->findNearestPoly(point, wide, &f, &ref, closest)) && ref) {
        ref = preferPolyAtHeight(q, point, wide, ref, closest, f);
        *dist = dtVdist(closest, point);
        return ref;
    }
    *dist = FLT_MAX;
    return 0;
}

extern "C" int nd_route(void* h, const float* start, const float* end, unsigned short include,
                        unsigned short exclude, float* out, int max_points, int* count,
                        float* snapped_start, float* snapped_end, unsigned* kind, unsigned short* flags,
                        float* sdist, float* edist) {
    Nav* n = (Nav*)h;
    if (!n || !n->route)
        return -1;
    if (max_points > ROUTE_MAX_POINTS)
        max_points = ROUTE_MAX_POINTS;
    *count = 0;
    *kind = 2;  // none
    *flags = 0;
    *sdist = *edist = FLT_MAX;
    dtQueryFilter f = makeFilter(include, exclude);
    float s[3], e[3], sc[3], ec[3];
    toDt(start, s);
    toDt(end, e);
    dtPolyRef sref = polyByLocation(n->route, s, f, sc, sdist);
    dtPolyRef eref = polyByLocation(n->route, e, f, ec, edist);
    if (!sref) {
        toWow(sc, snapped_start);
        toWow(ec, snapped_end);
        return -1;
    }
    if (!eref) {
        toWow(sc, snapped_start);
        toWow(ec, snapped_end);
        return -2;
    }
    toWow(sc, snapped_start);
    bool farStart = *sdist > FAR_FROM_POLY;
    bool farEnd = *edist > FAR_FROM_POLY;
    if (farEnd) {
        // PathGenerator.cpp:604-623: the route ends on the goal polygon, not the asked point, and the
        // answer is incomplete.
        float clamped[3];
        if (dtStatusSucceed(n->route->closestPointOnPoly(eref, e, clamped, nullptr)))
            dtVcopy(ec, clamped);
        *edist = dtVdist(ec, e);
    }
    toWow(ec, snapped_end);

    dtPolyRef polys[ROUTE_MAX_POLYS];
    int np = 0;
    dtStatus st = n->route->findPath(sref, eref, sc, ec, &f, polys, &np, ROUTE_MAX_POLYS);
    if (dtStatusFailed(st) || np == 0)
        return 0;  // the server's NOPATH: the polygons resolved, the corridor did not

    *kind = (polys[np - 1] == eref && !dtStatusDetail(st, DT_PARTIAL_RESULT) && !farStart && !farEnd) ? 0 : 1;
    for (int i = 0; i < np; ++i) {
        unsigned short pf = 0;
        if (dtStatusSucceed(n->mesh->getPolyFlags(polys[i], &pf)))
            *flags |= pf;
    }
    int npts = 0;
    if (dtStatusFailed(n->route->findStraightPath(sc, ec, polys, np, out, nullptr, nullptr, &npts, max_points)) ||
        npts < 1) {
        *kind = 2;
        return 0;
    }
    // PathGenerator::BuildPointPath marks the answer incomplete when the point budget is hit
    // (PathGenerator.cpp:960-988).
    if (npts >= max_points)
        *kind = 1;
    for (int i = 0; i < npts; ++i) {
        float d[3];
        dtVcopy(d, &out[i * 3]);
        toWow(d, &out[i * 3]);
    }
    *count = npts;
    return 0;
}
// ---- The server's own path query: PathInfo::BuildPolyPath + findSmoothPath (core
// PathFinder.cpp:597-916), copied from specs/plancheck-vs-server-path/repro.cpp, which
// is itself line-for-line from the core. ----

// True when a lies within r (horizontally) and h (vertically) of b, in Detour (y, z, x) order.
static bool inRangeYZX(const float* a, const float* b, float r, float h) {
    float dx = b[0] - a[0], dy = b[1] - a[1], dz = b[2] - a[2];
    return dx * dx + dz * dz < r * r && fabsf(dy) < h;
}

// PathFinder.cpp fixupCorridor.
static uint32_t fixupCorridor(dtPolyRef* path, uint32_t npath, uint32_t maxPath, const dtPolyRef* visited,
                              uint32_t nvisited) {
    int fp = -1, fv = -1;
    for (int i = npath - 1; i >= 0; --i) {
        bool found = false;
        for (int j = nvisited - 1; j >= 0; --j) {
            if (path[i] == visited[j]) {
                fp = i;
                fv = j;
                found = true;
            }
        }
        if (found)
            break;
    }
    if (fp == -1 || fv == -1)
        return npath;
    uint32_t req = nvisited - fv, orig = uint32_t(fp + 1) < npath ? fp + 1 : npath,
             size = npath > orig ? npath - orig : 0;
    // Keep the copy inside the buffer: req + size never exceeds maxPath, and the
    // subtraction cannot underflow (the bound -Wstringop-overflow asked for; the
    // query passes maxPath = SERVER_MAX_POLYS for a polys buffer of that size).
    if (req > maxPath)
        req = maxPath;
    size = dtMin(size, maxPath - req);
    if (size)
        memmove(path + req, path + orig, size * sizeof(dtPolyRef));
    for (uint32_t i = 0; i < req; ++i)
        path[i] = visited[(nvisited - 1) - i];
    return req + size;
}

// PathFinder.cpp fixupShortcuts.
static int fixupShortcuts(dtPolyRef* path, int npath, dtNavMeshQuery* q) {
    if (npath < 3)
        return npath;
    dtPolyRef neis[16];
    int nn = 0;
    const dtMeshTile* t = 0;
    const dtPoly* p = 0;
    if (dtStatusFailed(q->getAttachedNavMesh()->getTileAndPolyByRef(path[0], &t, &p)))
        return npath;
    for (unsigned k = p->firstLink; k != DT_NULL_LINK; k = t->links[k].next) {
        if (t->links[k].ref && nn < 16)
            neis[nn++] = t->links[k].ref;
    }
    int cut = 0;
    for (int i = dtMin(6, npath) - 1; i > 1 && cut == 0; i--) {
        for (int j = 0; j < nn; j++) {
            if (path[i] == neis[j]) {
                cut = i;
                break;
            }
        }
    }
    if (cut > 1) {
        int off = cut - 1;
        npath -= off;
        for (int i = 1; i < npath; i++)
            path[i] = path[i + off];
    }
    return npath;
}

// PathFinder.cpp getSteerTarget (named steer in the spec's repro.cpp).
static bool steer(dtNavMeshQuery* q, const float* sp, const float* ep, const dtPolyRef* path, uint32_t n,
                  float* pos, unsigned char& fl, dtPolyRef& ref) {
    float sp3[9];
    unsigned char f3[3];
    dtPolyRef r3[3];
    int ns = 0;
    if (dtStatusFailed(q->findStraightPath(sp, ep, path, n, sp3, f3, r3, &ns, 3)) || !ns)
        return false;
    int i = 0;
    while (i < ns) {
        if ((f3[i] & DT_STRAIGHTPATH_OFFMESH_CONNECTION) || !inRangeYZX(&sp3[i * 3], sp, SMOOTH_PATH_SLOP, 1000.0f))
            break;
        i++;
    }
    if (i >= ns)
        return false;
    dtVcopy(pos, &sp3[i * 3]);
    pos[1] = sp[1];
    fl = f3[i];
    ref = r3[i];
    return true;
}

// PathFinder.cpp findSmoothPath (named smooth in the spec's repro.cpp).
static dtStatus smooth(dtNavMeshQuery* q, const dtQueryFilter& f, const float* sp, const float* ep,
                       const dtPolyRef* pp, uint32_t pn, float* out, int* on, uint32_t maxS,
                       uint32_t maxPoly) {
    *on = 0;
    uint32_t ns = 0;
    dtPolyRef polys[SERVER_MAX_POLYS];
    for (uint32_t i = 0; i < pn && i < SERVER_MAX_POLYS; ++i)
        polys[i] = pp[i];
    uint32_t np = pn;
    float it[3], tg[3];
    if (dtStatusFailed(q->closestPointOnPolyBoundary(polys[0], sp, it)))
        return DT_FAILURE;
    if (dtStatusFailed(q->closestPointOnPolyBoundary(polys[np - 1], ep, tg)))
        return DT_FAILURE;
    dtVcopy(&out[ns * 3], it);
    ns++;
    while (np && ns < maxS) {
        float st[3];
        unsigned char sf;
        dtPolyRef sr = 0;
        if (!steer(q, it, tg, polys, np, st, sf, sr))
            break;
        bool eop = sf & DT_STRAIGHTPATH_END, om = sf & DT_STRAIGHTPATH_OFFMESH_CONNECTION;
        float d[3];
        dtVsub(d, st, it);
        float len = sqrtf(dtVdot(d, d));
        float step = SMOOTH_PATH_STEP_SIZE;
        if ((eop || om) && len < step)
            len = 1.0f;
        else if (len < step * 4)
            len = step / len;
        else
            len = step * 4 / len;
        float mt[3];
        dtVmad(mt, it, d, len);
        float res[3];
        dtPolyRef vis[16];
        int nv = 0;
        if (dtStatusFailed(q->moveAlongSurface(polys[0], it, mt, &f, res, vis, &nv, 16)))
            return DT_FAILURE;
        np = fixupCorridor(polys, np, maxPoly, vis, nv);
        np = fixupShortcuts(polys, np, q);
        q->getPolyHeight(polys[0], res, &res[1]);
        res[1] += 0.5f;
        dtVcopy(it, res);
        if (eop && inRangeYZX(it, st, SMOOTH_PATH_SLOP, 1.0f)) {
            if (dtStatusSucceed(q->getPolyHeight(polys[0], tg, &tg[1]))) {
                tg[1] += 0.5f;
                dtVcopy(it, tg);
            }
            if (ns < maxS) {
                dtVcopy(&out[ns * 3], it);
                ns++;
            }
            break;
        } else if (om && inRangeYZX(it, st, SMOOTH_PATH_SLOP, 1.0f)) {
            dtPolyRef prev = 0, pr = polys[0];
            uint32_t npos = 0;
            while (npos < np && pr != sr) {
                prev = pr;
                pr = polys[npos];
                npos++;
            }
            for (uint32_t i = npos; i < np; ++i)
                polys[i - npos] = polys[i];
            np -= npos;
            float s2[3], e2[3];
            if (dtStatusSucceed(q->getAttachedNavMesh()->getOffMeshConnectionPolyEndPoints(prev, pr, s2, e2))) {
                if (ns < maxS) {
                    dtVcopy(&out[ns * 3], s2);
                    ns++;
                }
                dtVcopy(it, e2);
                if (dtStatusFailed(q->getPolyHeight(polys[0], it, &it[1])))
                    return DT_FAILURE;
                it[1] += 0.2f;
            }
        }
        if (ns < maxS) {
            dtVcopy(&out[ns * 3], it);
            ns++;
        }
    }
    *on = ns;
    return ns < 256 ? DT_SUCCESS : DT_FAILURE;
}

// PathInfo::FindWalkPoly on the server query (extents 5/10/5 and the +3 rule, PathFinder.cpp:160-175).
static dtPolyRef serverWalkPoly(Nav* n, const float* p, const dtQueryFilter& f, float* closest, float* dist) {
    const float ext[3] = {5.0f, 10.0f, 5.0f};
    dtPolyRef ref = 0;
    if (dtStatusFailed(n->server->findNearestPoly(p, ext, &f, &ref, closest)) || !ref)
        return 0;
    if (closest[1] > p[1] + 3.0f)
        return 0;
    *dist = dtVdist(closest, p);
    return ref;
}

// nd_server_path: the server's exact query and verdict inputs (PathInfo::BuildPolyPath +
// findSmoothPath, PathFinder.cpp:240-265, :384-392, :405-452, :915), with the server's
// filter (include ground|water, exclude 0; PathFinder.cpp:547-566). start and end are WoW
// (x, y, z); out takes up to max_points points in the same order; actual_end starts as end
// and ends as the last smooth point (what the run leader walks to); type is one of
// PT_NORMAL/PT_INCOMPLETE/PT_NOPATH; start_dist/end_dist are the asked point's distance
// to its walk poly (0 when there is none). 0 done, -1 for a null handle.
extern "C" int nd_server_path(void* h, const float* start, const float* end, float* out, int max_points,
                              int* count, float* actual_end, unsigned* type, float* start_dist,
                              float* end_dist) {
    Nav* n = (Nav*)h;
    if (!n || !n->server)
        return -1;
    *count = 0;
    *type = PT_NOPATH;
    *start_dist = 0;
    *end_dist = 0;
    // The 1.12 core's PathFinder filter: NAV_GROUND 0x01 | NAV_WATER 0x08, nothing excluded (MoveMapSharedDefines.h
    // NavTerrain, PathFinder.cpp:547-566). This query replays the 1.12 server only (Planner.ServerPath); the Forever
    // route takes its filter from the caller (nd_route), because 0x08 is magma/slime in Forever's bits.
    const unsigned short MANGOS_INCLUDE = 0x01 | 0x08;
    dtQueryFilter f = makeFilter(MANGOS_INCLUDE, 0);
    float s[3], e[3], sc[3], ec[3], sdist = 0, edist = 0;
    toDt(start, s);
    toDt(end, e);
    toWow(e, actual_end);
    dtPolyRef sref = serverWalkPoly(n, s, f, sc, &sdist);
    dtPolyRef eref = serverWalkPoly(n, e, f, ec, &edist);
    *start_dist = sdist;
    *end_dist = edist;
    if (!sref || !eref) {
        *type = PT_NOPATH;
        return 0;
    }
    // BuildPolyPath's rule stays: a goal over 7 yd from the mesh clamps the end to the
    // poly boundary and starts incomplete (PathFinder.cpp:240-265; swimming is not modelled).
    unsigned incomplete = 0;
    if (sdist > 7.0f || edist > 7.0f) {
        float cp[3];
        if (dtStatusSucceed(n->server->closestPointOnPolyBoundary(eref, e, cp))) {
            dtVcopy(e, cp);
            toWow(cp, actual_end);
        }
        incomplete = PT_INCOMPLETE;
    }
    // The raw asked start and end, not the floor points (PathFinder.cpp:384-392).
    dtPolyRef polys[SERVER_MAX_POLYS];
    int np = 0;
    dtStatus st = n->server->findPath(sref, eref, s, e, &f, polys, &np, SERVER_MAX_POLYS);
    if (!np || dtStatusFailed(st)) {
        *type = PT_NOPATH;
        return 0;
    }
    *type = (polys[np - 1] == eref && !incomplete) ? PT_NORMAL : PT_INCOMPLETE;
    float pts[SERVER_MAX_POINTS * 3];
    int nsmooth = 0;
    dtStatus r = smooth(n->server, f, s, e, polys, np, pts, &nsmooth, SERVER_MAX_POINTS, SERVER_MAX_POLYS);
    if (nsmooth < 2 || dtStatusFailed(r)) {
        *type = PT_NOPATH;
        *count = 0;
        return 0;
    }
    int nout = nsmooth < max_points ? nsmooth : max_points;
    for (int i = 0; i < nout; ++i) {
        float d[3];
        dtVcopy(d, &pts[i * 3]);
        toWow(d, &out[i * 3]);
    }
    *count = nout;
    toWow(&pts[(nsmooth - 1) * 3], actual_end);
    return 0;
}

// ---- ForeverCore's server query: CalculatePathImpl -> BuildPolyPath -> BuildPointPath for ONE fresh
// query (PathGenerator.cpp:287-347, :495-902, :905-1133, :1471-1748). A grounded
// walker: no previous corridor, no raycast, no straight path, no flying/swimming/falling case, no liquid
// route check, and the map's force flags are empty. NormalizePath (terrain height) is not ported: Z stays
// the mesh Z. GPL core, ported like the 1.12 query above, not copied verbatim. ----

namespace {
const int FC_MAX_POLYS = 512;         // PathGenerator.h MAX_PATH_LENGTH (a bot player)
const int FC_MAX_POINTS = 512;        // PathGenerator.h MAX_POINT_PATH_LENGTH
const int FC_DEFAULT_POLYS = 74;      // PathGenerator.h DEFAULT_PATH_LENGTH (a real player or a creature)
const int FC_DEFAULT_POINTS = 74;     // PathGenerator.h DEFAULT_POINT_PATH_LENGTH
const float FC_SMOOTH_STEP = 4.0f;    // PathGenerator.h SMOOTH_PATH_STEP_SIZE
const float FC_SMOOTH_SLOP = 0.3f;    // PathGenerator.h SMOOTH_PATH_SLOP
const float FC_FAR_FROM_POLY = 7.0f;  // PathGenerator.cpp:569
const int FC_STEER_POINTS = 8;        // PathGenerator.cpp:1438
const unsigned FC_PT_NORMAL = 0x01;          // PathGenerator.h PATHFIND_NORMAL
const unsigned FC_PT_SHORTCUT = 0x02;        // PATHFIND_SHORTCUT
const unsigned FC_PT_INCOMPLETE = 0x04;      // PATHFIND_INCOMPLETE
const unsigned FC_PT_NOPATH = 0x08;          // PATHFIND_NOPATH
const unsigned FC_PT_NOT_USING_PATH = 0x10;  // PATHFIND_NOT_USING_PATH
const unsigned FC_PT_FARFROMPOLY_START = 0x40;  // PATHFIND_FARFROMPOLY_START
const unsigned FC_PT_FARFROMPOLY_END = 0x80;    // PATHFIND_FARFROMPOLY_END
const int FC_AREA_MAGMA_SLIME = 8;   // MMapDefines.h NAV_AREA_MAGMA_SLIME
const float FC_HAZARD_LIQUID_COST = 10.0f;  // PathGenerator.cpp:1264 kHazardLiquidCost

// dtQueryFilterTC::ComputeSlopeMultiplier (dtQueryFilterTC.cpp:171-197): the Y-delta over the
// horizontal distance, 1.0 for a flat or vertical segment, clamped to 1..2.
float fcSlopeMultiplier(const float* pa, const float* pb, float coefficient) {
    const float dx = pb[0] - pa[0], dy = pb[1] - pa[1], dz = pb[2] - pa[2];
    const float horiz = sqrtf(dx * dx + dz * dz);
    if (horiz < 1e-6f)
        return 1.0f;
    const float slopeDeg = atanf(fabsf(dy) / horiz) * (180.0f / 3.14159265358979323846f);
    float factor = 1.0f + slopeDeg * coefficient / 100.0f;
    if (factor > 2.0f)
        factor = 2.0f;
    if (factor < 1.0f)
        factor = 1.0f;
    return factor;
}

// dtQueryFilterTC::getCost (dtQueryFilterTC.cpp:201-223): dist * areaCost * slope. PathGenerator's player
// branch sets the magma/slime area to kHazardLiquidCost, 10.0 (PathGenerator.cpp:1258-1265): a path for a
// player keeps out of lava where ground goes round, which matters in the lava dungeons. Every caller of this
// entry is a player (a bot player or a real player: only the budgets differ), so both get that override;
// road costs stay 1.0 unless Pathfinding.PreferRoads is on (out of scope; a dungeon disables the road bonus
// anyway, PathGenerator.cpp:1284-1322), and the pet liquid cost is a creature rule.
class FcFilter : public dtQueryFilter {
public:
    explicit FcFilter(float slope) : _slope(slope) {
        setAreaCost(FC_AREA_MAGMA_SLIME, FC_HAZARD_LIQUID_COST);
    }
    float getCost(const float* pa, const float* pb, dtPolyRef, const dtMeshTile*, const dtPoly*,
                  dtPolyRef, const dtMeshTile*, const dtPoly* curPoly, dtPolyRef, const dtMeshTile*,
                  const dtPoly*) const override {
        return dtVdist(pa, pb) * getAreaCost(curPoly->getArea()) * fcSlopeMultiplier(pa, pb, _slope);
    }

private:
    float _slope;
};

// PathGenerator::CorridorSurfaceFilter (PathGenerator.cpp:86-110): the base filter plus the corridor's
// polygons, so moveAlongSurface cannot stray to the floor beside the corridor.
class FcCorridorFilter : public dtQueryFilter {
public:
    FcCorridorFilter(const dtQueryFilter& base, const dtPolyRef* polys, uint32_t& count)
        : _base(base), _polys(polys), _count(count) {}
    bool passFilter(dtPolyRef ref, const dtMeshTile* tile, const dtPoly* poly) const override {
        if (!_base.passFilter(ref, tile, poly))
            return false;
        for (uint32_t i = 0; i < _count; ++i)
            if (_polys[i] == ref)
                return true;
        return false;
    }
    float getCost(const float* pa, const float* pb, dtPolyRef prevRef, const dtMeshTile* prevTile,
                  const dtPoly* prevPoly, dtPolyRef curRef, const dtMeshTile* curTile, const dtPoly* curPoly,
                  dtPolyRef nextRef, const dtMeshTile* nextTile, const dtPoly* nextPoly) const override {
        return _base.getCost(pa, pb, prevRef, prevTile, prevPoly, curRef, curTile, curPoly, nextRef, nextTile,
                             nextPoly);
    }

private:
    const dtQueryFilter& _base;
    const dtPolyRef* _polys;
    uint32_t& _count;
};

// PathGenerator::HaveTile (PathGenerator.cpp:1370-1384).
bool haveTile(dtNavMesh* mesh, const float* p) {
    if (!mesh)
        return false;
    int tx = -1, ty = -1;
    mesh->calcTileLoc(p, &tx, &ty);
    if (tx < 0 || ty < 0)
        return false;
    return mesh->getTileAt(tx, ty, 0) != nullptr;
}

// PathGenerator::BuildShortcut (PathGenerator.cpp:1187-1203): the asked start and the current actual end,
// with no Z normalization.
void fcShortcut(const float* startPoint, const float* actualEnd, float* out, int maxPoints, int* count) {
    int n = 0;
    if (n < maxPoints) {
        toWow(startPoint, &out[n * 3]);
        n++;
    }
    if (n < maxPoints) {
        toWow(actualEnd, &out[n * 3]);
        n++;
    }
    *count = n;
}

// PathGenerator::RemoveNearCoincidentPathPoints (PathGenerator.cpp:1163-1185): drop an interior point closer
// than 0.1 yd to the one before it, keep the start and the destination, leave a 2-point path alone.
void removeNearCoincident(float* pts, int& count) {
    if (count <= 2)
        return;
    int kept = 1;
    for (int i = 1; i < count; ++i) {
        const bool isLast = i + 1 == count;
        if (!isLast) {
            float d[3];
            dtVsub(d, &pts[i * 3], &pts[(kept - 1) * 3]);
            if (dtVdot(d, d) < 0.01f)
                continue;
        }
        if (kept != i)
            dtVcopy(&pts[kept * 3], &pts[i * 3]);
        ++kept;
    }
    if (kept >= 3) {
        float d[3];
        dtVsub(d, &pts[(kept - 1) * 3], &pts[(kept - 2) * 3]);
        if (dtVdot(d, d) < 0.01f) {
            dtVcopy(&pts[(kept - 2) * 3], &pts[(kept - 1) * 3]);
            --kept;
        }
    }
    count = kept;
}

// PathGenerator::GetSteerTarget (PathGenerator.cpp:1431-1469), including the height it started from.
bool fcSteer(dtNavMeshQuery* q, const float* startPos, const float* endPos, float minTargetDist,
             const dtPolyRef* path, uint32_t pathSize, float* steerPos, unsigned char& steerPosFlag,
             dtPolyRef& steerPosRef, float& steerPosHeight) {
    float steerPath[FC_STEER_POINTS * 3];
    unsigned char steerPathFlags[FC_STEER_POINTS];
    dtPolyRef steerPathPolys[FC_STEER_POINTS];
    int nsteerPath = 0;
    dtStatus st = q->findStraightPath(startPos, endPos, path, (int)pathSize, steerPath, steerPathFlags,
                                     steerPathPolys, &nsteerPath, FC_STEER_POINTS);
    if (!nsteerPath || dtStatusFailed(st))
        return false;
    int ns = 0;
    while (ns < nsteerPath) {
        if ((steerPathFlags[ns] & DT_STRAIGHTPATH_OFFMESH_CONNECTION) ||
            !inRangeYZX(&steerPath[ns * 3], startPos, minTargetDist, 1000.0f))
            break;
        ns++;
    }
    if (ns >= nsteerPath)
        return false;
    dtVcopy(steerPos, &steerPath[ns * 3]);
    steerPosHeight = steerPos[1];
    steerPos[1] = startPos[1];  // keep the step's own height
    steerPosFlag = steerPathFlags[ns];
    steerPosRef = steerPathPolys[ns];
    return true;
}

// PathGenerator::FindSmoothPath (PathGenerator.cpp:1471-1748). maxPath is the poly budget (the FC core
// passes _polyPathLimit to FixupCorridor), maxSmoothPathSize the point budget. The partial-keep rules are
// the source's: a budget-exhausted walk with more than 16 yd of net progress is trimmed by one point and
// returned as DT_SUCCESS (PathGenerator.cpp:1698-1727); a mid-corridor surface failure with the same
// progress is returned as DT_SUCCESS|DT_PARTIAL_RESULT (PathGenerator.cpp:1739-1748).
dtStatus fcSmooth(dtNavMeshQuery* q, const dtQueryFilter& f, const float* startPos, const float* endPos,
                  const dtPolyRef* polyPath, uint32_t polyPathSize, float* smoothPath, int* smoothPathSize,
                  uint32_t maxSmoothPathSize, uint32_t maxPath) {
    *smoothPathSize = 0;
    uint32_t ns = 0;
    bool reachedEnd = false, surfaceFail = false, sawOffMesh = false;
    dtPolyRef polys[FC_MAX_POLYS];
    for (uint32_t i = 0; i < polyPathSize && i < FC_MAX_POLYS; ++i)
        polys[i] = polyPath[i];
    uint32_t np = polyPathSize < FC_MAX_POLYS ? polyPathSize : FC_MAX_POLYS;
    float iterPos[3], targetPos[3];
    if (polyPathSize > 1) {
        if (dtStatusFailed(q->closestPointOnPolyBoundary(polys[0], startPos, iterPos)))
            return DT_FAILURE;
        if (dtStatusFailed(q->closestPointOnPolyBoundary(polys[np - 1], endPos, targetPos)))
            return DT_FAILURE;
    } else {
        dtVcopy(iterPos, startPos);
        dtVcopy(targetPos, endPos);
    }
    dtVcopy(&smoothPath[0], iterPos);
    ns++;
    FcCorridorFilter surfaceFilter(f, polys, np);
    while (np && ns < maxSmoothPathSize) {
        float steerPos[3];
        unsigned char steerPosFlag = 0;
        dtPolyRef steerPosRef = 0;
        float steerPosHeight = 0.0f;
        if (!fcSteer(q, iterPos, targetPos, FC_SMOOTH_SLOP, polys, np, steerPos, steerPosFlag, steerPosRef,
                     steerPosHeight))
            break;
        const bool endOfPath = (steerPosFlag & DT_STRAIGHTPATH_END) != 0;
        const bool offMeshConnection = (steerPosFlag & DT_STRAIGHTPATH_OFFMESH_CONNECTION) != 0;
        float delta[3];
        dtVsub(delta, steerPos, iterPos);
        float len = sqrtf(dtVdot(delta, delta));
        if (len < FC_SMOOTH_STEP)
            len = 1.0f;
        else
            len = FC_SMOOTH_STEP / len;
        float moveTgt[3];
        dtVmad(moveTgt, iterPos, delta, len);
        float result[3];
        dtPolyRef visited[16];
        uint32_t nvisited = 0;
        if (dtStatusFailed(q->moveAlongSurface(polys[0], iterPos, moveTgt, &surfaceFilter, result, visited,
                                               (int*)&nvisited, 16))) {
            if (sawOffMesh)
                return DT_FAILURE;
            surfaceFail = true;
            break;
        }
        np = fixupCorridor(polys, np, maxPath, visited, nvisited);
        if (dtStatusFailed(q->getPolyHeight(polys[0], result, &result[1]))) {
            // The source logs the miss and keeps the moved point (PathGenerator.cpp:1578-1579).
        }
        result[1] += 0.5f;
        dtVcopy(iterPos, result);
        const float linkStart[3] = {steerPos[0], steerPosHeight, steerPos[2]};
        if (endOfPath && inRangeYZX(iterPos, steerPos, FC_SMOOTH_SLOP, 1.0f)) {
            reachedEnd = true;
            dtVcopy(iterPos, targetPos);
            if (ns < maxSmoothPathSize) {
                dtVcopy(&smoothPath[ns * 3], iterPos);
                ns++;
            }
            break;
        } else if (offMeshConnection && inRangeYZX(iterPos, linkStart, FC_SMOOTH_SLOP, 1.0f)) {
            sawOffMesh = true;
            dtPolyRef prevRef = 0, polyRef = polys[0];
            uint32_t npos = 0;
            while (npos < np && polyRef != steerPosRef) {
                prevRef = polyRef;
                polyRef = polys[npos];
                npos++;
            }
            for (uint32_t i = npos; i < np; ++i)
                polys[i - npos] = polys[i];
            np -= npos;
            float connectionStart[3], connectionEnd[3];
            if (dtStatusSucceed(q->getAttachedNavMesh()->getOffMeshConnectionPolyEndPoints(
                    prevRef, polyRef, connectionStart, connectionEnd))) {
                if (ns < maxSmoothPathSize) {
                    dtVcopy(&smoothPath[ns * 3], connectionStart);
                    ns++;
                }
                dtVcopy(iterPos, connectionEnd);
                if (dtStatusFailed(q->getPolyHeight(polys[0], iterPos, &iterPos[1])))
                    q->closestPointOnPolyBoundary(polys[0], iterPos, iterPos);
                iterPos[1] += 0.5f;
            }
        } else if (!endOfPath && !offMeshConnection && steerPosRef != 0 && steerPosRef != polys[0]) {
            // PathGenerator.cpp:1656-1687: the walk slid along the edge into the next corridor polygon.
            uint32_t back = ns;
            const uint32_t lowest = ns > 6 ? ns - 6 : 0;
            while (back > lowest && !inRangeYZX(&smoothPath[(back - 1) * 3], iterPos, FC_SMOOTH_SLOP, 1000.0f))
                --back;
            uint32_t ahead = 1;
            while (ahead < np && polys[ahead] != steerPosRef)
                ++ahead;
            if (back > lowest && ahead < np) {
                for (uint32_t i = ahead; i < np; ++i)
                    polys[i - ahead] = polys[i];
                np -= ahead;
                float onPoly[3];
                if (dtStatusSucceed(q->closestPointOnPoly(polys[0], iterPos, onPoly, nullptr))) {
                    dtVcopy(iterPos, onPoly);
                    iterPos[1] += 0.5f;
                }
                ns = back;
            }
        }
        if (ns < maxSmoothPathSize) {
            dtVcopy(&smoothPath[ns * 3], iterPos);
            ns++;
        }
    }
    *smoothPathSize = (int)ns;
    if (ns >= maxSmoothPathSize) {
        float disp[3];
        dtVsub(disp, iterPos, smoothPath);
        const float minProgress = 4.0f * FC_SMOOTH_STEP;
        if (dtVdot(disp, disp) > minProgress * minProgress) {
            *smoothPathSize = (int)ns - 1;
            return DT_SUCCESS;
        }
        return DT_FAILURE;
    }
    if (surfaceFail && !reachedEnd && ns >= 2) {
        float disp[3];
        dtVsub(disp, iterPos, smoothPath);
        const float minProgress = 4.0f * FC_SMOOTH_STEP;
        if (dtVdot(disp, disp) > minProgress * minProgress)
            return DT_SUCCESS | DT_PARTIAL_RESULT;
    }
    return DT_SUCCESS;
}

// PathGenerator::BuildPointPath (PathGenerator.cpp:905-1133) without NormalizePath (no terrain heights
// offline). Fills out (WoW), actualEnd (Detour) and the type bits through the pointer.
void fcBuildPointPath(dtNavMeshQuery* q, const dtQueryFilter& f, uint32_t polyLimit, const dtPolyRef* polyPath,
                      uint32_t polyLen, const float* startPoint, const float* endPoint, uint32_t pointLimit,
                      unsigned& pathType, float* actualEnd, float* out, int maxPoints, int* count,
                      int* polyCount) {
    float pts[FC_MAX_POINTS * 3];
    int pointCount = 0;
    const dtStatus st = fcSmooth(q, f, startPoint, endPoint, polyPath, polyLen, pts, &pointCount,
                                 pointLimit, polyLimit);
    *polyCount = (int)polyLen;
    if (polyLen == 1 && pointCount == 1) {
        // PathGenerator.cpp:943-950: the smooth walk stood still in a one-polygon corridor.
        dtVcopy(&pts[3], endPoint);
        pointCount++;
    } else if (pointCount < 2 || dtStatusFailed(st)) {
        // PathGenerator.cpp:951-962: BuildShortcut (type SHORTCUT) then NOPATH.
        pathType = FC_PT_SHORTCUT | FC_PT_NOPATH;
        fcShortcut(startPoint, actualEnd, out, maxPoints, count);
        *polyCount = 0;
        return;
    } else if ((uint32_t)pointCount >= pointLimit || dtStatusDetail(st, DT_PARTIAL_RESULT)) {
        // PathGenerator.cpp:960-988: keep the truncated corridor and flag it INCOMPLETE.
        pathType |= FC_PT_INCOMPLETE;
    }
    // The special case and both success branches end the same way (PathGenerator.cpp:990-1000).
    removeNearCoincident(pts, pointCount);
    dtVcopy(actualEnd, &pts[(pointCount - 1) * 3]);
    int n = pointCount < maxPoints ? pointCount : maxPoints;
    for (int i = 0; i < n; ++i)
        toWow(&pts[i * 3], &out[i * 3]);
    *count = n;
}

void fcAddFarFlags(unsigned& type, bool startFar, bool endFar) {
    if (startFar)
        type |= FC_PT_FARFROMPOLY_START;
    if (endFar)
        type |= FC_PT_FARFROMPOLY_END;
}
}  // namespace

extern "C" int nd_forever_server_path(void* h, const float* start, const float* end, float slope,
                                      int bot_player, float* out, int max_points, int* count,
                                      float* actual_end, unsigned* type, int* poly_count, float* start_dist,
                                      float* end_dist) {
    Nav* n = (Nav*)h;
    if (!n || !n->route)
        return -1;
    *count = 0;
    *type = FC_PT_NOPATH;
    *poly_count = 0;
    *start_dist = *end_dist = 0;
    const uint32_t polyLimit = bot_player ? FC_MAX_POLYS : FC_DEFAULT_POLYS;
    const uint32_t pointLimit = bot_player ? FC_MAX_POINTS : FC_DEFAULT_POINTS;
    // PathGenerator::CreateFilter's player branch plus UpdateFilter with no map force flags and
    // _avoidWater false (PathGenerator.cpp:1205-1352): ground, steep, water, magma/slime and road, nothing
    // excluded, and the magma/slime area at kHazardLiquidCost (10.0). The same flags as
    // navmesh.Format.ServerPlayerFilter.
    FcFilter f(slope);
    f.setIncludeFlags(0x01 | 0x02 | 0x04 | 0x08 | 0x10);
    f.setExcludeFlags(0);
    float startPoint[3], endPoint[3], actualEnd[3];
    toDt(start, startPoint);
    toDt(end, endPoint);
    dtVcopy(actualEnd, endPoint);
    toWow(actualEnd, actual_end);

    // CalculatePathImpl (PathGenerator.cpp:311-317): a missing start or goal tile is NOT_USING_PATH.
    if (!haveTile(n->mesh, startPoint) || !haveTile(n->mesh, endPoint)) {
        fcShortcut(startPoint, actualEnd, out, max_points, count);
        *type = FC_PT_NORMAL | FC_PT_NOT_USING_PATH;
        return 0;
    }

    // BuildPolyPath (PathGenerator.cpp:495-902): GetPolyByLocation twice, then the far-from-poly clamp.
    float distStart = FLT_MAX, distEnd = FLT_MAX, nearest[3];
    dtPolyRef startPoly = polyByLocation(n->route, startPoint, f, nearest, &distStart);
    dtPolyRef endPoly = polyByLocation(n->route, endPoint, f, nearest, &distEnd);
    if (startPoly)
        *start_dist = distStart;
    if (endPoly)
        *end_dist = distEnd;
    if (!startPoly || !endPoly) {
        // A grounded walker is neither flying nor entering water: NOPATH with the 2-point shortcut.
        fcShortcut(startPoint, actualEnd, out, max_points, count);
        *type = FC_PT_NOPATH;
        return 0;
    }
    bool startFar = distStart > FC_FAR_FROM_POLY;
    bool endFar = distEnd > FC_FAR_FROM_POLY;
    unsigned pathType = FC_PT_NORMAL;
    if (startFar || endFar) {
        // PathGenerator.cpp:604-623: clamp the goal to its polygon's surface and start incomplete.
        float clamped[3];
        if (dtStatusSucceed(n->route->closestPointOnPoly(endPoly, endPoint, clamped, nullptr))) {
            dtVcopy(endPoint, clamped);
            dtVcopy(actualEnd, clamped);
            toWow(actualEnd, actual_end);
        }
        pathType = FC_PT_INCOMPLETE;
        fcAddFarFlags(pathType, startFar, endFar);
    }

    if (startPoly == endPoly) {
        // PathGenerator.cpp:629-646: a one-polygon corridor.
        dtPolyRef polys[1] = {startPoly};
        if (startFar || endFar) {
            pathType = FC_PT_INCOMPLETE;
            fcAddFarFlags(pathType, startFar, endFar);
        } else {
            pathType = FC_PT_NORMAL;
        }
        fcBuildPointPath(n->route, f, polyLimit, polys, 1, startPoint, endPoint, pointLimit, pathType,
                         actualEnd, out, max_points, count, poly_count);
    } else {
        // PathGenerator.cpp:774-873, the fresh-query branch: findPath with the polygon budget.
        dtPolyRef polys[FC_MAX_POLYS];
        int np = 0;
        dtStatus st = n->route->findPath(startPoly, endPoly, startPoint, endPoint, &f, polys, &np,
                                         (int)polyLimit);
        if (!np || dtStatusFailed(st)) {
            fcShortcut(startPoint, actualEnd, out, max_points, count);
            *type = FC_PT_NOPATH;
            return 0;
        }
        if (polys[np - 1] == endPoly && !(pathType & FC_PT_INCOMPLETE))
            pathType = FC_PT_NORMAL;
        else
            pathType = FC_PT_INCOMPLETE;
        fcAddFarFlags(pathType, startFar, endFar);
        fcBuildPointPath(n->route, f, polyLimit, polys, (uint32_t)np, startPoint, endPoint, pointLimit,
                         pathType, actualEnd, out, max_points, count, poly_count);
    }
    *type = pathType;
    toWow(actualEnd, actual_end);
    return 0;
}
