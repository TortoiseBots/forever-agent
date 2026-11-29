package scene3d

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/pjerra/forever-agent/internal/casc"
)

// TestExportM2Client exports two real doodads from the owner's install. It needs the client and is skipped otherwise:
//
//	FOREVER_SCENE3D_CLIENT  the CASC install folder (holding .build.info)
//
// The FileDataIDs are the tent and cart models of the client's gameobject display table; a build that no longer
// names them is logged, not failed, because the test's point is that a real model parses and writes a valid GLB.
func TestExportM2Client(t *testing.T) {
	install := os.Getenv("FOREVER_SCENE3D_CLIENT")
	if install == "" {
		t.Skip("FOREVER_SCENE3D_CLIENT is not set")
	}
	st, err := casc.Open(install, "wowf")
	if err != nil {
		t.Fatalf("open %s: %v", install, err)
	}
	defer st.Close()
	dir := t.TempDir()
	exported := 0
	for _, fdid := range []uint32{201127, 190657} {
		switch err := ExportM2(st, fdid, dir); {
		case errors.Is(err, casc.ErrNotFound):
			t.Logf("M2 %d is not installed in this build", fdid)
			continue
		case err != nil:
			t.Errorf("ExportM2 %d: %v", fdid, err)
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "m2", fmt.Sprintf("%d.glb", fdid)))
		if err != nil {
			t.Errorf("M2 %d: %v", fdid, err)
			continue
		}
		g := m2ReadTestGLB(t, data)
		if len(g.doc.Meshes[0].Primitives) == 0 {
			t.Errorf("M2 %d: no primitive", fdid)
		}
		exported++
		t.Logf("M2 %d: %d bytes, %d primitives, %d materials, %d images", fdid, len(data),
			len(g.doc.Meshes[0].Primitives), len(g.doc.Materials), len(g.doc.Images))
	}
	if exported == 0 {
		t.Log("no test model is installed in this build")
	}
}
