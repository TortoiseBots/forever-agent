package scene3d

import (
	"encoding/binary"
	"math"

	"github.com/pjerra/forever-agent/internal/casc"
)

// The tests build their ADT, WDT and placement bytes in memory: no client file is ever committed, and a fixture is
// small enough to read in the test that uses it.

// chunkBytes wraps body with the on-disk chunk header: the id byte-reversed, then the little-endian size.
func chunkBytes(id string, body []byte) []byte {
	out := make([]byte, 8+len(body))
	out[0], out[1], out[2], out[3] = id[3], id[2], id[1], id[0]
	binary.LittleEndian.PutUint32(out[4:], uint32(len(body)))
	copy(out[8:], body)
	return out
}

func putF32(b []byte, at int, v float32) { binary.LittleEndian.PutUint32(b[at:], math.Float32bits(v)) }

// mcvtBytes is a 145-float MCVT from the 9 x 9 corner heights and the 8 x 8 centre heights.
func mcvtBytes(corners [81]float32, centres [64]float32) []byte {
	out := make([]byte, 145*4)
	for y := range 9 {
		for x := range 9 {
			putF32(out, (y*17+x)*4, corners[y*9+x])
		}
	}
	for y := range 8 {
		for x := range 8 {
			putF32(out, (y*17+9+x)*4, centres[y*8+x])
		}
	}
	return out
}

// mcnkBytes is one MCNK body: the 128-byte header, then MCVT. Boundary corners get the same height on both sides, so
// a flat field reads as flat.
func mcnkBytes(ix, iy int, worldX, worldY, baseZ float64, flags uint32, holes uint16, highHoles uint64, corners [81]float32, centres [64]float32) []byte {
	body := make([]byte, 128)
	binary.LittleEndian.PutUint32(body[0:], flags)
	binary.LittleEndian.PutUint32(body[4:], uint32(ix))
	binary.LittleEndian.PutUint32(body[8:], uint32(iy))
	binary.LittleEndian.PutUint64(body[20:], highHoles)
	binary.LittleEndian.PutUint16(body[60:], holes)
	putF32(body, 104, float32(worldX))
	putF32(body, 108, float32(worldY))
	putF32(body, 112, float32(baseZ))
	return append(body, chunkBytes("MCVT", mcvtBytes(corners, centres))...)
}

// flatGrid returns the corner and centre grids of a chunk whose heights are all h (relative to the chunk's base).
func flatGrid(h float32) (corners [81]float32, centres [64]float32) {
	for i := range corners {
		corners[i] = h
	}
	for i := range centres {
		centres[i] = h
	}
	return corners, centres
}

// adtBytes is a root ADT of the given MCNK bodies.
func adtBytes(mcnks ...[]byte) []byte {
	out := chunkBytes("MVER", []byte{18, 0, 0, 0})
	out = append(out, chunkBytes("MHDR", make([]byte, 64))...)
	for _, m := range mcnks {
		out = append(out, chunkBytes("MCNK", m)...)
	}
	return out
}

// mddfRecord is one 36-byte MDDF: name, unique id, position, degrees, scale (a multiplier, stored per 1024), flags.
func mddfRecord(name, unique uint32, pos, rot [3]float64, scale float64, flags uint16) []byte {
	b := make([]byte, 36)
	binary.LittleEndian.PutUint32(b[0:], name)
	binary.LittleEndian.PutUint32(b[4:], unique)
	for i := range 3 {
		putF32(b, 8+i*4, float32(pos[i]))
		putF32(b, 20+i*4, float32(rot[i]))
	}
	binary.LittleEndian.PutUint16(b[32:], uint16(scale*1024))
	binary.LittleEndian.PutUint16(b[34:], flags)
	return b
}

// modfRecord is one 64-byte MODF.
func modfRecord(name, unique uint32, pos, rot [3]float64, flags, doodadSet, nameSet uint16, scale float64) []byte {
	b := make([]byte, 64)
	binary.LittleEndian.PutUint32(b[0:], name)
	binary.LittleEndian.PutUint32(b[4:], unique)
	for i := range 3 {
		putF32(b, 8+i*4, float32(pos[i]))
		putF32(b, 20+i*4, float32(rot[i]))
	}
	binary.LittleEndian.PutUint16(b[56:], flags)
	binary.LittleEndian.PutUint16(b[58:], doodadSet)
	binary.LittleEndian.PutUint16(b[60:], nameSet)
	binary.LittleEndian.PutUint16(b[62:], uint16(scale*1024))
	return b
}

// obj0Bytes is an _obj0 ADT with the given MDDF and MODF records.
func obj0Bytes(mddf, modf []byte) []byte {
	out := chunkBytes("MVER", []byte{18, 0, 0, 0})
	if len(mddf) > 0 {
		out = append(out, chunkBytes("MDDF", mddf)...)
	}
	if len(modf) > 0 {
		out = append(out, chunkBytes("MODF", modf)...)
	}
	return out
}

// wdtBytes is a WDT with the given MAID table and MODF body.
func wdtBytes(maid, modf []byte) []byte {
	out := chunkBytes("MVER", []byte{18, 0, 0, 0})
	out = append(out, chunkBytes("MPHD", make([]byte, 32))...)
	if maid != nil {
		out = append(out, chunkBytes("MAID", maid)...)
	}
	if modf != nil {
		out = append(out, chunkBytes("MODF", modf)...)
	}
	return out
}

// maidTable is an all-zero 64 x 64 x 8 FileDataID table.
func maidTable() []byte { return make([]byte, maidSize) }

// setMAID writes one tile's part FileDataID into the table.
func setMAID(maid []byte, t [2]int, part int, id uint32) {
	at := (t[0]*maidGrid + t[1]) * maidPerTile * 4
	binary.LittleEndian.PutUint32(maid[at+part*4:], id)
}

// fakeSource is the client side of a run in tests: the bytes it holds, and ErrNotFound for the rest.
type fakeSource map[uint32][]byte

func (f fakeSource) ReadFileDataID(id uint32) ([]byte, error) {
	b, ok := f[id]
	if !ok {
		return nil, casc.ErrNotFound
	}
	return b, nil
}
