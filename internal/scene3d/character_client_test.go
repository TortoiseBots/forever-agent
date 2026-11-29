package scene3d

import (
	"os"
	"testing"

	"github.com/pjerra/forever-agent/internal/casc"
)

// TestExportCharacterClient builds a dressed orc from the owner's own client and the server's dbc folder. It is
// skipped unless both are set:
//
//	FOREVER_SCENE3D_CLIENT  the CASC install folder (holding .build.info)
//	FOREVER_SCENE3D_DB2     the server's dbc/<locale> folder
//	FOREVER_SCENE3D_CDN=1   fetch files the install lacks from the build's CDN (the real skins)
func TestExportCharacterClient(t *testing.T) {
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
	cat, err := OpenCharacterCatalog(db2Dir)
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	spec := CharacterSpec{
		Race: 2, Gender: 0, Class: 1,
		Customizations: []CharacterCustomization{{OptionID: 19, ChoiceID: 353}, {OptionID: 22, ChoiceID: 415}},
		Items: []CharacterItem{
			{Slot: "head", DisplayID: 31260},
			{Slot: "shoulder", DisplayID: 31024},
			{Slot: "chest", DisplayID: 31021},
			{Slot: "legs", DisplayID: 31023},
			{Slot: "feet", DisplayID: 31025},
			{Slot: "hands", DisplayID: 31022},
			{Slot: "mainhand", DisplayID: 23904},
		},
	}
	dir := t.TempDir()
	path, err := ExportCharacter(st, cat, spec, dir)
	if err != nil {
		t.Fatalf("ExportCharacter: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	g := miniReadTestGLB(t, data)
	if len(g.doc.Skins) != 1 || len(g.doc.Skins[0].Joints) == 0 {
		t.Error("no skin")
	}
	if miniTestFindClip(g.doc, "Stand") == nil {
		t.Error("no Stand clip")
	}
	if n := miniTriangles(g.doc); n > characterMaxTriangles {
		t.Errorf("%d triangles, over the %d cap", n, characterMaxTriangles)
	}
	if os.Getenv("FOREVER_SCENE3D_CDN") == "1" && len(g.doc.Images) == 0 {
		t.Error("no embedded texture with the CDN fallback on")
	}
	if len(g.doc.Images) < 2 {
		t.Errorf("%d embedded textures, want the composed skin, the hair and the gear", len(g.doc.Images))
	}
	t.Logf("%s: %d bytes, %d joints, %d triangles, %d textures", path, len(data), len(g.doc.Skins[0].Joints), miniTriangles(g.doc), len(g.doc.Images))
}
