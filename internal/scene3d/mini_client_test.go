package scene3d

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/pjerra/forever-agent/internal/casc"
)

// TestExportMiniClient exports real minis from the owner's client. It is skipped unless both are set:
//
//	FOREVER_SCENE3D_CLIENT  the CASC install folder (holding .build.info)
//	FOREVER_SCENE3D_DB2     the server's dbc/<locale> folder (CreatureDisplayInfo, CreatureModelData, ChrModel)
//	FOREVER_SCENE3D_CDN=1   fetch files the install lacks from the build's CDN (the real skins)
//
// The displays are a boar, an orc grunt and a Ragefire Rockjaw trogg; the race is the human male base model.
func TestExportMiniClient(t *testing.T) {
	install := os.Getenv("FOREVER_SCENE3D_CLIENT")
	db2Dir := os.Getenv("FOREVER_SCENE3D_DB2")
	if install == "" || db2Dir == "" {
		t.Skip("FOREVER_SCENE3D_CLIENT / FOREVER_SCENE3D_DB2 are not set")
	}
	options := casc.CDNOptions{Disabled: true}
	if os.Getenv("FOREVER_SCENE3D_CDN") == "1" {
		options = casc.DefaultCDNOptions()
	}
	st, err := casc.OpenWithOptions(install, "wowf", options)
	if err != nil {
		t.Fatalf("open %s: %v", install, err)
	}
	defer st.Close()
	cat, err := OpenMiniCatalog(db2Dir)
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	dir := t.TempDir()
	for _, display := range []uint32{193, 112, 606} {
		if err := ExportMini(st, cat, display, dir); err != nil {
			if errors.Is(err, casc.ErrNotFound) {
				t.Logf("display %d: a file is not installed in this build", display)
				continue
			}
			t.Errorf("display %d: %v", display, err)
			continue
		}
		checkMiniFile(t, filepath.Join(dir, "minis", fmt.Sprintf("%d.glb", display)), display)
	}
	if err := ExportRaceMini(st, cat, 1, 0, dir); err != nil {
		t.Errorf("human male race: %v", err)
	} else {
		checkMiniFile(t, filepath.Join(dir, "minis", "race-1-0.glb"), 0)
	}
}

func checkMiniFile(t *testing.T, path string, what uint32) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("%d: %v", what, err)
		return
	}
	g := miniReadTestGLB(t, data)
	if len(g.doc.Skins) != 1 || len(g.doc.Skins[0].Joints) == 0 {
		t.Errorf("%d: no skin", what)
	}
	names := make([]string, 0, len(g.doc.Animations))
	for _, a := range g.doc.Animations {
		names = append(names, a.Name)
	}
	if miniTestFindClip(g.doc, "Stand") == nil {
		t.Errorf("%d: no Stand clip (have %v)", what, names)
	}
	if os.Getenv("FOREVER_SCENE3D_CDN") == "1" && len(g.doc.Images) == 0 {
		t.Errorf("%d: no embedded texture with the CDN fallback on", what)
	}
	t.Logf("%d: %d bytes, %d joints, %d triangles, clips %v", what, len(data),
		len(g.doc.Skins[0].Joints), miniTriangles(g.doc), names)
}

func miniTriangles(doc miniTestDoc) int {
	n := 0
	for _, p := range doc.Meshes[0].Primitives {
		n += doc.Accessors[p.Indices].Count / 3
	}
	return n
}
