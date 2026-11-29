package scene3d

import (
	"encoding/binary"
	"fmt"
)

// The client writes a chunk's four-character id byte-reversed on disk: MVER is stored as "REVM", MCNK as "KCNM".
// walkChunks reverses the id back, so the rest of the package names the chunks the way the file-format documents do.
// Sizes stay little-endian and are trusted at the top level (a chunk that runs past the buffer is refused).
func walkChunks(b []byte, fn func(id string, body []byte) error) error {
	for off := 0; off+8 <= len(b); {
		size := int(binary.LittleEndian.Uint32(b[off+4:]))
		if size < 0 || off+8+size > len(b) {
			return fmt.Errorf("chunk %q at %#x claims %d bytes past the end of a %d-byte buffer", chunkID(b[off:]), off, size, len(b))
		}
		if err := fn(chunkID(b[off:]), b[off+8:off+8+size]); err != nil {
			return err
		}
		off += 8 + size
	}
	return nil
}

// chunkID returns the canonical id of a chunk header: the four on-disk bytes in reverse.
func chunkID(h []byte) string {
	if len(h) < 4 {
		return ""
	}
	return string([]byte{h[3], h[2], h[1], h[0]})
}

// findSubChunk returns the body of the first id chunk inside an MCNK body. The sub-chunks of an MCNK do not all sit
// at a fixed offset (the root ADT's MCNK starts with a 128-byte header, the split files' MCNKs omit it, and the
// presence and order of MCVT, MCCV, MCNR and MCSE differ), so the id is searched byte by byte and only the size
// that follows a matching id is trusted. A match whose size runs past the body is not the chunk.
func findSubChunk(body []byte, id string) ([]byte, bool) {
	want := []byte{id[3], id[2], id[1], id[0]}
	for i := 0; i+8 <= len(body); i++ {
		if body[i] != want[0] || body[i+1] != want[1] || body[i+2] != want[2] || body[i+3] != want[3] {
			continue
		}
		size := int(binary.LittleEndian.Uint32(body[i+4:]))
		if size < 0 || i+8+size > len(body) {
			continue
		}
		return body[i+8 : i+8+size], true
	}
	return nil, false
}

// errShortChunk is a chunk whose body is smaller than its fixed fields.
func errShortChunk(id string, got, need int) error {
	return fmt.Errorf("%s body is %d bytes; its fields need %d", id, got, need)
}
