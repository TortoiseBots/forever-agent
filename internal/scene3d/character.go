package scene3d

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pjerra/forever-agent/internal/blp"
	"github.com/pjerra/forever-agent/internal/casc"
	"github.com/pjerra/forever-agent/internal/db2"
)

// A dressed character is the race/gender base model the race minis use, with the character's skin and hair
// colours, the geosets its customizations and gear switch on, the item region textures composited into the
// skin atlas, and the helm, shoulder and weapon models at the M2 attachment points. The classic base model is
// used because the modern character models keep their skeleton in a .skel file, which the miniature export
// cannot read; the classic textures are the ones that fit that model.

const (
	characterMaxTriangles = 30000
	characterTextureSide  = 512
	characterSlotBake     = "characters"
)

// CharacterSpec is the JSON a viewer sends for one dressed character.
type CharacterSpec struct {
	Race           uint32                   `json:"race"`
	Gender         uint32                   `json:"gender"`
	Class          uint32                   `json:"class,omitempty"`
	Customizations []CharacterCustomization `json:"customizations,omitempty"`
	Items          []CharacterItem          `json:"items,omitempty"`
}

// CharacterCustomization is one ChrCustomizationChoice: the option it belongs to and the choice id.
type CharacterCustomization struct {
	OptionID uint32 `json:"optionId"`
	ChoiceID uint32 `json:"choiceId"`
}

// CharacterItem is one equipped item. DisplayID is an ItemDisplayInfo id; ItemAppearanceID is an ItemAppearance
// id and is resolved to the display when DisplayID is 0. Slot says where the item is worn (head, shoulder,
// chest, waist, legs, feet, wrist, hands, back, tabard, mainhand, offhand, shield, ranged).
type CharacterItem struct {
	Slot             string `json:"slot"`
	DisplayID        uint32 `json:"displayId,omitempty"`
	ItemAppearanceID uint32 `json:"itemAppearanceId,omitempty"`
}

// CharacterCatalog is the DB2 side of the dressed-character export: the race catalog the minis already use
// plus the item, customization and component-texture tables. Every table is optional at open time; a table the
// installed dbc folder lacks makes the features that need it unavailable instead of failing the whole export.
type CharacterCatalog struct {
	*MiniCatalog

	displays      map[uint32]characterDisplay
	appearances   map[uint32]uint32 // ItemAppearance id -> ItemDisplayInfo id
	appearTypes   map[uint32]uint32 // ItemAppearance id -> DisplayType
	regions       map[uint32][]characterRegion
	textures      map[uint32][]characterTexture // MaterialResourcesID -> the TextureFileData rows
	components    map[uint32]characterComponent
	modelFDIDs    map[uint32]uint32 // ModelResourcesID -> FileDataID
	sections      map[uint32][]characterSection
	layouts       map[uint32][2]uint32 // layout id -> width, height
	choices       map[uint32]characterChoice
	optionNames   map[uint32]string
	optionChoices map[uint32][]uint32
	elements      map[uint32][]characterElement // choice id -> its elements
	geosets       map[uint32]characterGeoset
}

type characterDisplay struct {
	GeosetGroup    [6]int32
	ModelResources [2]uint32
	ModelMaterials [2]uint32
}

type characterRegion struct {
	Section             uint32
	MaterialResourcesID uint32
}

type characterTexture struct {
	FileDataID uint32
	UsageType  uint32
}

type characterComponent struct {
	GenderIndex uint32
	ClassID     uint32
	RaceID      uint32
}

type characterSection struct {
	Type   uint32
	X      uint32
	Y      uint32
	Width  uint32
	Height uint32
}

type characterChoice struct {
	OptionID uint32
	Swatch   uint32
}

type characterElement struct {
	GeosetID   uint32
	MaterialID uint32
}

type characterGeoset struct {
	Type     uint32
	GeosetID uint32
	Modifier int32
}

// The DB2 field counts and layout hashes this exporter reads (the client build 1.60.1.71139 and the server's
// extracted dbc folder from the same build).
const (
	charDisplayFields    = 16
	charDisplayLayout    = 0x9F3AB8A9
	charRegionFields     = 2
	charRegionLayout     = 0xAA462C0E
	charAppearFields     = 5
	charAppearLayout     = 0x481C4281
	charTextureFields    = 3
	charTextureLayout    = 0xBD7C74C2
	charCompFields       = 3
	charCompLayout       = 0xB32B030A
	charModelFileFields  = 5
	charModelFileLayout  = 0x2AE4E788
	charSectionFields    = 7
	charSectionLayout    = 0x2173BA71
	charLayoutFieldCount = 2
	charLayoutFields     = 0x0B9AF134
	charChoiceFields     = 11
	charChoiceLayout     = 0x9559C358
	charOptionFields     = 13
	charOptionLayout     = 0xDCC2A86E
	charElementFields    = 13
	charElementLayout    = 0x6483C37E
	charGeosetFields     = 3
	charGeosetLayout     = 0xBF55F2FB
)

// OpenCharacterCatalog reads the tables the dressed-character export needs from the server's dbc/<locale>
// folder. The race tables are the miniature catalog's; an item or customization table the folder lacks leaves
// that feature empty, and the export reports what it could not resolve.
func OpenCharacterCatalog(dir string) (*CharacterCatalog, error) {
	mini, err := OpenMiniCatalog(dir)
	if err != nil {
		return nil, err
	}
	c := &CharacterCatalog{
		MiniCatalog:   mini,
		displays:      map[uint32]characterDisplay{},
		appearances:   map[uint32]uint32{},
		appearTypes:   map[uint32]uint32{},
		regions:       map[uint32][]characterRegion{},
		textures:      map[uint32][]characterTexture{},
		components:    map[uint32]characterComponent{},
		modelFDIDs:    map[uint32]uint32{},
		sections:      map[uint32][]characterSection{},
		layouts:       map[uint32][2]uint32{},
		choices:       map[uint32]characterChoice{},
		optionNames:   map[uint32]string{},
		optionChoices: map[uint32][]uint32{},
		elements:      map[uint32][]characterElement{},
		geosets:       map[uint32]characterGeoset{},
	}
	open := func(name string) (*db2.File, bool) {
		path, ok := miniFindFile(dir, name)
		if !ok {
			return nil, false
		}
		f, err := db2.Open(path)
		if err != nil {
			return nil, false
		}
		return f, true
	}
	if f, ok := open("TextureFileData.db2"); ok && f.CheckLayout("TextureFileData.db2", charTextureLayout, charTextureFields) == nil {
		c.loadTextures(f)
	}
	if f, ok := open("ComponentTextureFileData.db2"); ok && f.CheckLayout("ComponentTextureFileData.db2", charCompLayout, charCompFields) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				v := make([]uint64, 3)
				for i := range 3 {
					v[i], _ = f.Uint(r, i)
				}
				c.components[r.ID] = characterComponent{GenderIndex: uint32(v[0]), ClassID: uint32(v[1]), RaceID: uint32(v[2])}
			}
		}
	}
	if f, ok := open("ItemDisplayInfoMaterialRes.db2"); ok && f.CheckLayout("ItemDisplayInfoMaterialRes.db2", charRegionLayout, charRegionFields) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				section, _ := f.Uint(r, 0)
				mat, _ := f.Uint(r, 1)
				c.regions[r.Parent] = append(c.regions[r.Parent], characterRegion{Section: uint32(section), MaterialResourcesID: uint32(mat)})
			}
		}
	}
	if f, ok := open("ItemDisplayInfo.db2"); ok && f.CheckLayout("ItemDisplayInfo.db2", charDisplayLayout, charDisplayFields) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				c.displays[r.ID] = readCharacterDisplay(f, r)
			}
		}
	}
	if f, ok := open("ItemAppearance.db2"); ok && f.CheckLayout("ItemAppearance.db2", charAppearLayout, charAppearFields) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				display, _ := f.Uint(r, 1)
				typ, _ := f.Uint(r, 0)
				c.appearances[r.ID] = uint32(display)
				c.appearTypes[r.ID] = uint32(typ)
			}
		}
	}
	if f, ok := open("ModelFileData.db2"); ok && f.CheckLayout("ModelFileData.db2", charModelFileLayout, charModelFileFields) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				c.modelFDIDs[r.Parent] = r.ID
			}
		}
	}
	if f, ok := open("CharComponentTextureLayouts.db2"); ok && f.CheckLayout("CharComponentTextureLayouts.db2", charLayoutFields, charLayoutFieldCount) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				w, _ := f.Uint(r, 0)
				h, _ := f.Uint(r, 1)
				c.layouts[r.ID] = [2]uint32{uint32(w), uint32(h)}
			}
		}
	}
	if f, ok := open("CharComponentTextureSections.db2"); ok && f.CheckLayout("CharComponentTextureSections.db2", charSectionLayout, charSectionFields) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				v := make([]uint64, 7)
				for i := range 7 {
					v[i], _ = f.Uint(r, i)
				}
				c.sections[r.Parent] = append(c.sections[r.Parent], characterSection{
					Type: uint32(v[1]), X: uint32(v[2]), Y: uint32(v[3]),
					Width: uint32(v[4]), Height: uint32(v[5]),
				})
			}
		}
	}
	if f, ok := open("ChrCustomizationChoice.db2"); ok && f.CheckLayout("ChrCustomizationChoice.db2", charChoiceLayout, charChoiceFields) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				option, _ := f.Uint(r, 2)
				swatch, _ := f.Uint(r, 10)
				c.choices[r.ID] = characterChoice{OptionID: uint32(option), Swatch: uint32(swatch)}
			}
		}
	}
	if f, ok := open("ChrCustomizationOption.db2"); ok && f.CheckLayout("ChrCustomizationOption.db2", charOptionLayout, charOptionFields) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				name, _ := f.String(r, 0)
				id, _ := f.Uint(r, 1)
				c.optionNames[uint32(id)] = name
			}
		}
	}
	if f, ok := open("ChrCustomizationElement.db2"); ok && f.CheckLayout("ChrCustomizationElement.db2", charElementLayout, charElementFields) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				choice, _ := f.Uint(r, 0)
				geoset, _ := f.Uint(r, 2)
				mat, _ := f.Uint(r, 4)
				c.elements[uint32(choice)] = append(c.elements[uint32(choice)], characterElement{GeosetID: uint32(geoset), MaterialID: uint32(mat)})
			}
		}
	}
	if f, ok := open("ChrCustomizationGeoset.db2"); ok && f.CheckLayout("ChrCustomizationGeoset.db2", charGeosetLayout, charGeosetFields) == nil {
		if rows, _, err := f.Rows(); err == nil {
			for _, r := range rows {
				typ, _ := f.Uint(r, 0)
				id, _ := f.Uint(r, 1)
				mod, _ := f.Int(r, 2)
				c.geosets[r.ID] = characterGeoset{Type: uint32(typ), GeosetID: uint32(id), Modifier: int32(mod)}
			}
		}
	}
	for choiceID, ch := range c.choices {
		c.optionChoices[ch.OptionID] = append(c.optionChoices[ch.OptionID], choiceID)
	}
	for _, ids := range c.optionChoices {
		slices.Sort(ids)
	}
	return c, nil
}

func mustUint(f *db2.File, r db2.Row, field int) uint64 {
	v, _ := f.Uint(r, field)
	return v
}

func readCharacterDisplay(f *db2.File, r db2.Row) characterDisplay {
	var d characterDisplay
	groups, _ := f.Uints(r, 13)
	for i := range d.GeosetGroup {
		if i < len(groups) {
			d.GeosetGroup[i] = int32(groups[i])
		}
	}
	res, _ := f.Uints(r, 10)
	for i := range d.ModelResources {
		if i < len(res) {
			d.ModelResources[i] = res[i]
		}
	}
	mats, _ := f.Uints(r, 11)
	for i := range d.ModelMaterials {
		if i < len(mats) {
			d.ModelMaterials[i] = mats[i]
		}
	}
	return d
}

func (c *CharacterCatalog) loadTextures(f *db2.File) {
	rows, _, err := f.Rows()
	if err != nil {
		return
	}
	for _, r := range rows {
		usage, _ := f.Uint(r, 1)
		c.textures[r.Parent] = append(c.textures[r.Parent], characterTexture{FileDataID: r.ID, UsageType: uint32(usage)})
	}
}

// Display resolves an ItemDisplayInfo id.
func (c *CharacterCatalog) Display(id uint32) (characterDisplay, bool) {
	d, ok := c.displays[id]
	return d, ok
}

// Appearance resolves an ItemAppearance id to its ItemDisplayInfo id.
func (c *CharacterCatalog) Appearance(id uint32) (uint32, bool) {
	d, ok := c.appearances[id]
	return d, ok
}

// ModelFileID resolves a ModelFileData ModelResourcesID to the model's FileDataID.
func (c *CharacterCatalog) ModelFileID(resourcesID uint32) (uint32, bool) {
	id, ok := c.modelFDIDs[resourcesID]
	return id, ok
}

// textureFDID picks the texture FileDataID of one MaterialResourcesID for a race, gender and class. The
// ComponentTextureFileData rows tag the duplicates (male/female, class, race); a texture with no row is the
// generic one.
func (c *CharacterCatalog) textureFDID(matRes, raceID, gender, classID uint32) (uint32, bool) {
	list := c.textures[matRes]
	if len(list) == 0 {
		return 0, false
	}
	if len(list) == 1 {
		return list[0].FileDataID, true
	}
	type candidate struct {
		fdid uint32
		info characterComponent
		has  bool
	}
	cands := make([]candidate, 0, len(list))
	anyTag := false
	for _, t := range list {
		if t.UsageType != 0 && t.UsageType != 3 {
			continue
		}
		info, ok := c.components[t.FileDataID]
		cands = append(cands, candidate{fdid: t.FileDataID, info: info, has: ok})
		anyTag = anyTag || ok
	}
	if len(cands) == 0 {
		return 0, false
	}
	if !anyTag {
		return cands[0].fdid, true
	}
	sortCandidates := func(a, b candidate) int {
		ga, gb := 2, 2 // generic
		if a.has && a.info.GenderIndex == gender {
			ga = 0
		} else if a.has && a.info.GenderIndex == 3 {
			ga = 1
		}
		if b.has && b.info.GenderIndex == gender {
			gb = 0
		} else if b.has && b.info.GenderIndex == 3 {
			gb = 1
		}
		if ga != gb {
			return ga - gb
		}
		ca, cb := 1, 1
		if a.has && classID != 0 && a.info.ClassID == classID {
			ca = 0
		}
		if b.has && classID != 0 && b.info.ClassID == classID {
			cb = 0
		}
		if ca != cb {
			return ca - cb
		}
		ra, rb := 1, 1
		if a.has && a.info.RaceID == raceID {
			ra = 0
		}
		if b.has && b.info.RaceID == raceID {
			rb = 0
		}
		return ra - rb
	}
	slices.SortFunc(cands, sortCandidates)
	// A tagged entry of the opposite definite gender is never chosen; a generic (untagged) one is the fallback.
	for _, cand := range cands {
		if !cand.has {
			return cand.fdid, true
		}
		if cand.info.GenderIndex == gender || cand.info.GenderIndex == 3 {
			return cand.fdid, true
		}
	}
	return 0, false
}

// characterSource answers reads from the client, keeping what it has read and serving the character textures
// composed in memory under two ids the model cannot name itself.
type characterSource struct {
	base  miniSource
	cache map[uint32][]byte
	files map[uint32][]byte
}

func (s *characterSource) ReadFileDataID(id uint32) ([]byte, error) {
	if b, ok := s.files[id]; ok {
		return b, nil
	}
	if b, ok := s.cache[id]; ok {
		return b, nil
	}
	b, err := s.base.ReadFileDataID(id)
	if err != nil {
		return nil, err
	}
	s.cache[id] = b
	return b, nil
}

const (
	characterSkinTexture = ^uint32(0) - 1 // a synthetic id for the composed skin atlas
	characterHairTexture = ^uint32(0) - 2 // a synthetic id for the tinted hair atlas
)

// ExportCharacter writes a dressed character as <outDir>/characters/<hash>.glb and returns the path. The spec
// is the viewer's JSON; the hash is of that spec, so the same character is built once.
func ExportCharacter(st *casc.Storage, cat *CharacterCatalog, spec CharacterSpec, outDir string) (string, error) {
	return exportCharacter(st, cat, spec, outDir)
}

func exportCharacter(base miniSource, cat *CharacterCatalog, spec CharacterSpec, outDir string) (string, error) {
	if spec.Gender > 1 {
		return "", fmt.Errorf("scene3d: character gender %d is not 0 or 1", spec.Gender)
	}
	hash, err := CharacterHash(spec)
	if err != nil {
		return "", err
	}
	out := filepath.Join(outDir, characterSlotBake, hash+".glb")
	if fi, err := os.Stat(out); err == nil && fi.Mode().IsRegular() {
		return out, nil
	}
	key := [2]uint32{spec.Race, spec.Gender}
	modelFDID, ok := miniClassicRace[key]
	if !ok {
		return "", fmt.Errorf("scene3d: race %d gender %d has no classic base model", spec.Race, spec.Gender)
	}
	tr := miniClassicRaceTextures[key]
	if tr.skin == 0 {
		return "", fmt.Errorf("scene3d: race %d gender %d has no classic skin texture", spec.Race, spec.Gender)
	}
	src := &characterSource{base: base, cache: map[uint32][]byte{}, files: map[uint32][]byte{}}

	dress := newCharacterDress()
	dress.hide[7] = true // earrings and other head extras are not items
	var regionDraws []characterRegionDraw
	var attachments []characterAttach
	skinTint := [3]float32{1, 1, 1}
	hairTint := [3]float32{1, 1, 1}

	for _, cust := range spec.Customizations {
		ch, ok := cat.choices[cust.ChoiceID]
		if !ok {
			return "", fmt.Errorf("scene3d: customization choice %d is not in ChrCustomizationChoice.db2", cust.ChoiceID)
		}
		name := strings.ToLower(cat.optionNames[ch.OptionID])
		switch {
		case strings.Contains(name, "skin") && strings.Contains(name, "color"):
			if def := cat.defaultChoice(ch.OptionID); def != 0 && def != cust.ChoiceID {
				skinTint = characterTint(cat.choices[def].Swatch, ch.Swatch)
			}
		case strings.Contains(name, "hair") && strings.Contains(name, "color"):
			if def := cat.defaultChoice(ch.OptionID); def != 0 && def != cust.ChoiceID {
				hairTint = characterTint(cat.choices[def].Swatch, ch.Swatch)
			}
		}
		for _, el := range cat.elements[cust.ChoiceID] {
			geo, ok := cat.geosets[el.GeosetID]
			if !ok {
				continue
			}
			// The classic model's hair, facial-hair and earring groups are 1xx, 2xx and 3xx. A modern
			// body-part choice (type 0) belongs to the HD model and has no classic geoset.
			if geo.Type >= 1 && geo.Type <= 3 && geo.GeosetID > 0 {
				dress.set(uint16(geo.Type), int32(geo.GeosetID))
			}
		}
	}

	for _, item := range spec.Items {
		slot := characterSlot(item.Slot)
		displayID := item.DisplayID
		if displayID == 0 {
			if item.ItemAppearanceID == 0 {
				return "", errors.New("scene3d: an item has neither displayId nor itemAppearanceId")
			}
			id, ok := cat.Appearance(item.ItemAppearanceID)
			if !ok {
				return "", fmt.Errorf("scene3d: item appearance %d is not in ItemAppearance.db2", item.ItemAppearanceID)
			}
			displayID = id
			if slot == "" {
				slot = characterSlotForType(cat.appearTypes[item.ItemAppearanceID])
			}
		}
		if slot == "" {
			return "", fmt.Errorf("scene3d: item display %d has no slot", displayID)
		}
		d, ok := cat.Display(displayID)
		if !ok {
			return "", fmt.Errorf("scene3d: item display %d is not in ItemDisplayInfo.db2", displayID)
		}
		dress.item(slot, d)
		for _, r := range cat.regions[displayID] {
			fdid, ok := cat.textureFDID(r.MaterialResourcesID, spec.Race, spec.Gender, spec.Class)
			if !ok {
				continue
			}
			regionDraws = append(regionDraws, characterRegionDraw{Section: r.Section, FDID: fdid})
		}
		attachments = append(attachments, characterItemAttachments(slot, d)...)
	}

	skin, err := characterSkinTexturePNG(src, cat, tr.skin, skinTint, regionDraws)
	if err != nil {
		return "", err
	}
	hair, err := characterHairTexturePNG(src, tr.hair, hairTint)
	if err != nil {
		return "", err
	}
	src.files[characterSkinTexture] = skin
	src.files[characterHairTexture] = hair

	modelData, err := src.ReadFileDataID(modelFDID)
	if err != nil {
		return "", fmt.Errorf("scene3d: character model %d: %w", modelFDID, err)
	}
	first, err := characterFirstVariants(src, modelData)
	if err != nil {
		return "", err
	}
	asset, err := miniParse(src, modelData, map[int]uint32{1: characterSkinTexture, 6: characterHairTexture}, dress.keep(first), false)
	if err != nil {
		return "", fmt.Errorf("scene3d: character model %d: %w", modelFDID, err)
	}
	if n := characterTriangles(asset); n > characterMaxTriangles {
		return "", fmt.Errorf("scene3d: character model %d: %d triangles, more than the %d a character may have", modelFDID, n, characterMaxTriangles)
	}

	if len(attachments) > 0 {
		stand := characterStandGlobals(asset)
		for _, at := range attachments {
			bone, ok := asset.attachmentBone[at.attachment]
			if !ok {
				return "", fmt.Errorf("scene3d: race %d gender %d has no attachment %d for its %s", spec.Race, spec.Gender, at.attachment, at.slot)
			}
			global, ok := stand[bone]
			if !ok {
				return "", fmt.Errorf("scene3d: attachment %d has no Stand pose", at.attachment)
			}
			itemFDID, ok := cat.ModelFileID(at.model)
			if !ok {
				return "", fmt.Errorf("scene3d: item model %d is not in ModelFileData.db2", at.model)
			}
			data, err := src.ReadFileDataID(itemFDID)
			if err != nil {
				return "", fmt.Errorf("scene3d: item model %d: %w", itemFDID, err)
			}
			mesh, err := m2Parse(src, data)
			if err != nil || mesh == nil {
				return "", fmt.Errorf("scene3d: item model %d: %w", itemFDID, err)
			}
			if tex, ok := cat.textureFDID(at.material, spec.Race, spec.Gender, spec.Class); ok {
				for i := range mesh.drawables {
					mesh.drawables[i].material.texture = tex
				}
			}
			offset := asset.attachmentPos[at.attachment]
			if offset == [3]float32{} {
				if parent := asset.bones[bone].parent; parent >= 0 && parent < len(asset.bones) {
					offset = asset.bones[parent].pivot
				}
			}
			characterAttachMesh(asset, mesh, global, offset, at.mirror, at.upright)
		}
	}
	if n := characterTriangles(asset); n > characterMaxTriangles {
		return "", fmt.Errorf("scene3d: race %d gender %d with its gear is %d triangles, more than the %d a character may have", spec.Race, spec.Gender, n, characterMaxTriangles)
	}
	glb, err := miniBuildGLB(src, asset)
	if err != nil {
		return "", fmt.Errorf("scene3d: character: %w", err)
	}
	if err := m2WriteFile(out, glb); err != nil {
		return "", err
	}
	return out, nil
}

// CharacterHash is the file name (without .glb) of a spec: the first 16 bytes of the SHA-256 of its canonical
// JSON, so two viewers asking for the same character share one file.
func CharacterHash(spec CharacterSpec) (string, error) {
	canon, err := jsonCanonical(spec)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:])[:32], nil
}

func characterTriangles(a *miniAsset) int {
	n := 0
	for _, d := range a.mesh.drawables {
		n += len(d.indices) / 3
	}
	return n
}

// defaultChoice is the lowest choice id of an option, the character-creation default for the classic tables.
func (c *CharacterCatalog) defaultChoice(optionID uint32) uint32 {
	ids := c.optionChoices[optionID]
	if len(ids) == 0 {
		return 0
	}
	return ids[0]
}

// characterSlot normalises the slot names a viewer may send.
func characterSlot(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	switch s {
	case "head", "helm", "helmet":
		return "head"
	case "shoulder", "shoulders":
		return "shoulder"
	case "chest", "chestpiece", "robe":
		return "chest"
	case "shirt":
		return "shirt"
	case "waist", "belt":
		return "waist"
	case "legs", "leg", "pants":
		return "legs"
	case "feet", "foot", "boots":
		return "feet"
	case "wrist", "wrists", "bracers":
		return "wrist"
	case "hands", "hand", "gloves":
		return "hands"
	case "back", "cloak", "cape":
		return "back"
	case "tabard":
		return "tabard"
	case "mainhand", "mainhandweapon", "main":
		return "mainhand"
	case "offhand", "offhandweapon", "off":
		return "offhand"
	case "shield":
		return "shield"
	case "ranged", "bow", "gun", "crossbow":
		return "ranged"
	}
	return ""
}

func characterSlotForType(t uint32) string {
	switch t {
	case 0:
		return "head"
	case 1:
		return "shoulder"
	case 2:
		return "shirt"
	case 3:
		return "chest"
	case 4:
		return "waist"
	case 5:
		return "legs"
	case 6:
		return "feet"
	case 7:
		return "wrist"
	case 8:
		return "hands"
	case 9:
		return "back"
	case 10:
		return "tabard"
	case 11:
		return "mainhand"
	case 12:
		return "offhand"
	case 13:
		return "shield"
	case 14:
		return "ranged"
	}
	return ""
}

// characterDress is the geoset set the body is built with: a group is either switched to a variant (1..), hidden
// (0), or left at the naked default.
type characterDress struct {
	variants map[uint16]uint16
	hide     map[uint16]bool
}

func newCharacterDress() *characterDress {
	return &characterDress{variants: map[uint16]uint16{}, hide: map[uint16]bool{}}
}

func (d *characterDress) set(group uint16, variant int32) {
	if group == 0 {
		return
	}
	if variant <= 0 {
		d.variants[group] = 0
		return
	}
	d.variants[group] = uint16(variant)
}

func (d *characterDress) keep(first map[uint16]uint16) func(uint16) bool {
	return func(part uint16) bool {
		if part < 100 {
			return true
		}
		group := part / 100
		if d.hide[group] {
			return false
		}
		if v, ok := d.variants[group]; ok {
			return v > 0 && part == group*100+v
		}
		if group < 4 {
			return part == first[group]
		}
		return part%100 == 1
	}
}

// item applies the geoset groups one item switches on. The classic models carry the chest sleeve, glove, boot,
// leg, robe, tabard, cloak and belt groups; the mapping is the one the game uses for those slots.
func (d *characterDress) item(slot string, disp characterDisplay) {
	g := disp.GeosetGroup
	switch slot {
	case "head":
		d.hide[1] = true
		d.hide[2] = true
	case "chest", "shirt":
		if g[0] > 1 {
			d.set(8, g[0])
		}
		if g[1] > 1 {
			d.set(10, g[1])
		}
		if g[2] > 0 {
			// The 13xx group's variant 1 is the model's default skirt; a robe item uses the long
			// skirt (variant 2) when the model has one.
			d.set(13, 2)
			d.set(11, 0)
			d.set(18, 0)
		}
	case "waist":
		if g[0] > 1 {
			d.set(18, g[0])
		}
	case "legs":
		if g[0] > 1 {
			d.set(11, g[0])
		}
		if g[1] > 1 {
			d.set(9, g[1])
		}
		if g[2] > 1 {
			d.set(13, g[2])
		}
	case "feet":
		if g[0] > 0 {
			d.set(5, g[0])
		}
		if g[1] > 0 {
			d.set(20, g[1])
		}
	case "hands":
		if g[0] > 0 {
			d.set(4, g[0])
		}
		if g[1] > 0 {
			d.set(23, g[1])
		}
	case "back":
		if g[0] > 0 {
			d.set(15, g[0])
		}
	case "tabard":
		if g[0] > 0 {
			d.set(12, g[0])
		}
	}
}

type characterRegionDraw struct {
	Section uint32
	FDID    uint32
}

type characterAttach struct {
	attachment uint16
	slot       string
	model      uint32
	material   uint32
	mirror     bool
	upright    bool // a held weapon: its long axis is model +x, turn it upright at the grip
}

func characterItemAttachments(slot string, d characterDisplay) []characterAttach {
	var out []characterAttach
	add := func(id uint16, modelIndex, matIndex int, mirror bool) {
		if modelIndex < 0 || modelIndex > 1 {
			return
		}
		if d.ModelResources[modelIndex] == 0 {
			return
		}
		var mat uint32
		if matIndex >= 0 && matIndex <= 1 {
			mat = d.ModelMaterials[matIndex]
		}
		out = append(out, characterAttach{attachment: id, slot: slot, model: d.ModelResources[modelIndex], material: mat, mirror: mirror})
	}
	switch slot {
	case "head":
		add(11, 0, 0, false)
	case "shoulder":
		left, right := d.ModelResources[0], d.ModelResources[1]
		if left == 0 {
			left = right
		}
		if right == 0 {
			right = left
		}
		if left != 0 {
			out = append(out, characterAttach{attachment: 6, slot: slot, model: left, material: d.ModelMaterials[0]})
		}
		if right != 0 {
			out = append(out, characterAttach{attachment: 5, slot: slot, model: right, material: d.ModelMaterials[1], mirror: left == right})
		}
	case "mainhand":
		add(1, 0, 0, false)
		for i := range out {
			out[i].upright = true
		}
	case "offhand", "ranged":
		add(2, 0, 0, false)
		for i := range out {
			out[i].upright = true
		}
	case "shield":
		add(0, 0, 0, false)
	}
	return out
}

func jsonCanonical(v any) ([]byte, error) { return json.Marshal(v) }

// characterTint is the per-channel factor that turns the default swatch into the chosen one. A missing or black
// swatch leaves the baked art alone.
func characterTint(def, selected uint32) [3]float32 {
	tint := [3]float32{1, 1, 1}
	if def>>24 == 0 || selected>>24 == 0 {
		return tint
	}
	for i := range 3 {
		shift := uint(16 - 8*i)
		d := float32((def >> shift) & 0xff)
		s := float32((selected >> shift) & 0xff)
		if d < 1 || s < 1 {
			continue
		}
		r := s / d
		tint[i] = min(max(r, 0.4), 2.2)
	}
	return tint
}

func characterSkinTexturePNG(src miniSource, cat *CharacterCatalog, fdid uint32, tint [3]float32, regions []characterRegionDraw) ([]byte, error) {
	img, err := characterImage(src, fdid)
	if err != nil {
		return nil, err
	}
	side := characterTextureSide
	img = characterScale(img, side, side)
	characterTintImage(img, tint)
	layout := [2]uint32{1024, 1024}
	if l, ok := cat.layouts[1]; ok && l[0] != 0 && l[1] != 0 {
		layout = l
	}
	byType := map[uint32]characterSection{}
	for _, s := range cat.sections[1] {
		if _, dup := byType[s.Type]; !dup {
			byType[s.Type] = s
		}
	}
	for _, r := range regions {
		sec, ok := byType[r.Section]
		if !ok || sec.Width == 0 || sec.Height == 0 {
			continue
		}
		sprite, err := characterImage(src, r.FDID)
		if err != nil {
			continue
		}
		x := int(sec.X * uint32(side) / layout[0])
		y := int(sec.Y * uint32(side) / layout[1])
		w := int(sec.Width * uint32(side) / layout[0])
		h := int(sec.Height * uint32(side) / layout[1])
		if w <= 0 || h <= 0 {
			continue
		}
		characterBlit(img, characterScale(sprite, w, h), x, y)
	}
	return characterPNG(img)
}

func characterHairTexturePNG(src miniSource, fdid uint32, tint [3]float32) ([]byte, error) {
	if fdid == 0 {
		return nil, nil
	}
	img, err := characterImage(src, fdid)
	if err != nil {
		return nil, err
	}
	img = characterScale(img, min(img.Rect.Dx(), characterTextureSide), min(img.Rect.Dy(), characterTextureSide))
	characterTintImage(img, tint)
	return characterPNG(img)
}

func characterImage(src miniSource, fdid uint32) (*image.NRGBA, error) {
	data, err := src.ReadFileDataID(fdid)
	if err != nil {
		return nil, fmt.Errorf("scene3d: texture %d: %w", fdid, err)
	}
	img, err := blp.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("scene3d: texture %d: %w", fdid, err)
	}
	return img, nil
}

// characterScale resamples img to w x h with a bilinear filter. A character atlas is viewed at a few pixels a
// body part, so a plain filter is enough.
func characterScale(img *image.NRGBA, w, h int) *image.NRGBA {
	if w <= 0 || h <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, 1, 1))
	}
	srcW, srcH := img.Rect.Dx(), img.Rect.Dy()
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	if srcW == w && srcH == h {
		copy(out.Pix, img.Pix)
		return out
	}
	for y := range h {
		fy := (float64(y)+0.5)*float64(srcH)/float64(h) - 0.5
		y0 := int(math.Floor(fy))
		ty := float32(fy - float64(y0))
		if y0 < 0 {
			y0, ty = 0, 0
		}
		y1 := min(y0+1, srcH-1)
		for x := range w {
			fx := (float64(x)+0.5)*float64(srcW)/float64(w) - 0.5
			x0 := int(math.Floor(fx))
			tx := float32(fx - float64(x0))
			if x0 < 0 {
				x0, tx = 0, 0
			}
			x1 := min(x0+1, srcW-1)
			var c [4]float32
			for k := range 4 {
				p00 := float32(img.Pix[img.PixOffset(x0, y0)+k])
				p10 := float32(img.Pix[img.PixOffset(x1, y0)+k])
				p01 := float32(img.Pix[img.PixOffset(x0, y1)+k])
				p11 := float32(img.Pix[img.PixOffset(x1, y1)+k])
				top := p00 + (p10-p00)*tx
				bot := p01 + (p11-p01)*tx
				c[k] = top + (bot-top)*ty
			}
			o := out.PixOffset(x, y)
			out.Pix[o] = uint8(c[0] + 0.5)
			out.Pix[o+1] = uint8(c[1] + 0.5)
			out.Pix[o+2] = uint8(c[2] + 0.5)
			out.Pix[o+3] = uint8(c[3] + 0.5)
		}
	}
	return out
}

func characterTintImage(img *image.NRGBA, tint [3]float32) {
	if tint == [3]float32{1, 1, 1} {
		return
	}
	for i := 0; i < len(img.Pix); i += 4 {
		for k := range 3 {
			v := float32(img.Pix[i+k]) * tint[k]
			img.Pix[i+k] = uint8(min(v, 255))
		}
	}
}

// characterBlit alpha-composites src over dst at x, y.
func characterBlit(dst, src *image.NRGBA, x, y int) {
	b := dst.Bounds()
	sb := src.Bounds()
	for sy := range sb.Dy() {
		dy := y + sy
		if dy < b.Min.Y || dy >= b.Max.Y {
			continue
		}
		for sx := range sb.Dx() {
			dx := x + sx
			if dx < b.Min.X || dx >= b.Max.X {
				continue
			}
			s := src.Pix[src.PixOffset(sb.Min.X+sx, sb.Min.Y+sy):]
			o := dst.PixOffset(dx, dy)
			a := float32(s[3]) / 255
			if a == 0 {
				continue
			}
			for k := range 3 {
				dst.Pix[o+k] = uint8(float32(s[k])*a + float32(dst.Pix[o+k])*(1-a) + 0.5)
			}
			dst.Pix[o+3] = 255
		}
	}
}

func characterPNG(img *image.NRGBA) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// characterFirstVariants is the lowest variant of each 1xx..3xx group in the skin, the naked default the
// miniature exporter uses.
func characterFirstVariants(src miniSource, modelData []byte) (map[uint16]uint16, error) {
	chunks, err := miniChunks(modelData)
	if err != nil {
		return nil, err
	}
	if len(chunks["SFID"]) < 4 {
		return nil, errors.New("scene3d: character model has no skin file")
	}
	skinFDID := binary.LittleEndian.Uint32(chunks["SFID"])
	skin, err := src.ReadFileDataID(skinFDID)
	if err != nil {
		return nil, fmt.Errorf("scene3d: character skin %d: %w", skinFDID, err)
	}
	if len(skin) < m2SkinHeaderSize {
		return nil, errors.New("scene3d: character skin is cut")
	}
	le := binary.LittleEndian
	nSection, offSection := le.Uint32(skin[28:]), le.Uint32(skin[32:])
	if !m2Fits(offSection, nSection, m2SkinSectionSize, len(skin)) {
		return nil, errors.New("scene3d: character skin sections leave the file")
	}
	first := map[uint16]uint16{}
	for i := range nSection {
		s := skin[offSection+i*m2SkinSectionSize:]
		if le.Uint16(s[2:]) != 0 {
			continue
		}
		part := le.Uint16(s[0:])
		if part < 100 || part >= 400 {
			continue
		}
		group := part / 100 * 100
		if have, ok := first[group]; !ok || part < have {
			first[group] = part
		}
	}
	return first, nil
}

func characterMatIdentity() [16]float32 {
	return [16]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1}
}

func characterMatMul(a, b [16]float32) [16]float32 {
	var m [16]float32
	for r := range 4 {
		for c := range 4 {
			var v float32
			for k := range 4 {
				v += a[r*4+k] * b[k*4+c]
			}
			m[r*4+c] = v
		}
	}
	return m
}

func characterMatPoint(m [16]float32, p [3]float32) [3]float32 {
	return [3]float32{
		m[0]*p[0] + m[1]*p[1] + m[2]*p[2] + m[3],
		m[4]*p[0] + m[5]*p[1] + m[6]*p[2] + m[7],
		m[8]*p[0] + m[9]*p[1] + m[10]*p[2] + m[11],
	}
}

func characterMatVector(m [16]float32, p [3]float32) [3]float32 {
	return [3]float32{
		m[0]*p[0] + m[1]*p[1] + m[2]*p[2],
		m[4]*p[0] + m[5]*p[1] + m[6]*p[2],
		m[8]*p[0] + m[9]*p[1] + m[10]*p[2],
	}
}

func characterMatTRS(t [3]float32, q [4]float32, s [3]float32) [16]float32 {
	x, y, z, w := q[0], q[1], q[2], q[3]
	return [16]float32{
		(1 - 2*(y*y+z*z)) * s[0], (2*x*y - 2*z*w) * s[0], (2*x*z + 2*y*w) * s[0], t[0],
		(2*x*y + 2*z*w) * s[1], (1 - 2*(x*x+z*z)) * s[1], (2*y*z - 2*x*w) * s[1], t[1],
		(2*x*z - 2*y*w) * s[2], (2*y*z + 2*x*w) * s[2], (1 - 2*(x*x+y*y)) * s[2], t[2],
		0, 0, 0, 1,
	}
}

// characterStandGlobals is each bone's world matrix in the Stand clip at its first key. A character model's
// bind pose is already laid out in model space, so that matrix is what places an attached helm or weapon where
// the game shows it while the character stands.
func characterStandGlobals(a *miniAsset) map[int][16]float32 {
	var stand *miniClip
	for i := range a.clips {
		if a.clips[i].name == "Stand" {
			stand = &a.clips[i]
			break
		}
	}
	if stand == nil {
		return nil
	}
	channel := func(node int, path string) []float32 {
		for _, ch := range stand.channels {
			if ch.node == node && ch.path == path && len(ch.values) >= 3 {
				return ch.values
			}
		}
		return nil
	}
	local := func(bone int) [16]float32 {
		t := [3]float32{}
		if v := channel(bone, "translation"); len(v) >= 3 {
			t = [3]float32{v[0], v[1], v[2]}
		}
		q := [4]float32{0, 0, 0, 1}
		if v := channel(bone, "rotation"); len(v) >= 4 {
			q = miniNormalizeQuat([4]float32{v[0], v[1], v[2], v[3]})
		}
		s := [3]float32{1, 1, 1}
		if v := channel(bone, "scale"); len(v) >= 3 {
			s = [3]float32{v[0], v[1], v[2]}
		}
		return characterMatTRS(t, q, s)
	}
	cache := make(map[int][16]float32, len(a.bones))
	visiting := make(map[int]bool, len(a.bones))
	var global func(int) [16]float32
	global = func(bone int) [16]float32 {
		if m, ok := cache[bone]; ok {
			return m
		}
		if bone < 0 || bone >= len(a.bones) || visiting[bone] {
			return characterMatIdentity()
		}
		visiting[bone] = true
		m := local(bone)
		if p := a.bones[bone].parent; p >= 0 && p < len(a.bones) {
			m = characterMatMul(global(p), m)
		}
		visiting[bone] = false
		cache[bone] = m
		return m
	}
	for i := range a.bones {
		global(i)
	}
	return cache
}

// characterAttachMesh adds a static item model to a character. The model's vertices are placed by the
// attachment frame and skinned to one new bone that no clip moves, so the helm, shoulder pad or weapon stays
// where the stand pose put it.
func characterAttachMesh(a *miniAsset, mesh *m2Mesh, global [16]float32, offset [3]float32, mirror, upright bool) {
	if len(mesh.positions) == 0 || len(mesh.drawables) == 0 {
		return
	}
	bone := len(a.bones)
	a.bones = append(a.bones, miniBone{parent: -1})
	base := len(a.joints)
	verts := len(mesh.positions) / 3
	positions := make([]float32, 0, verts*3)
	normals := make([]float32, 0, verts*3)
	for i := range verts {
		p := [3]float32{mesh.positions[i*3], mesh.positions[i*3+1], mesh.positions[i*3+2]}
		n := [3]float32{mesh.normals[i*3], mesh.normals[i*3+1], mesh.normals[i*3+2]}
		if upright {
			// Model space is x forward, y up, z lateral; a held weapon is authored along +x, so a
			// quarter turn about the lateral axis stands it up in the grip.
			p[0], p[1] = -p[1], p[0]
			n[0], n[1] = -n[1], n[0]
		}
		if mirror {
			p[2] = -p[2]
			n[2] = -n[2]
		}
		p[0] += offset[0]
		p[1] += offset[1]
		p[2] += offset[2]
		p = characterMatPoint(global, p)
		n = characterMatVector(global, n)
		positions = append(positions, p[0], p[1], p[2])
		normals = append(normals, n[0], n[1], n[2])
	}
	a.mesh.positions = append(a.mesh.positions, positions...)
	a.mesh.normals = append(a.mesh.normals, normals...)
	a.mesh.uvs = append(a.mesh.uvs, mesh.uvs...)
	for range verts {
		a.joints = append(a.joints, [4]uint16{uint16(bone)})
		a.weights = append(a.weights, [4]float32{1})
	}
	for _, d := range mesh.drawables {
		indices := make([]uint32, len(d.indices))
		for i, idx := range d.indices {
			indices[i] = idx + uint32(base)
		}
		if mirror {
			for i := 0; i+2 < len(indices); i += 3 {
				indices[i+1], indices[i+2] = indices[i+2], indices[i+1]
			}
		}
		a.mesh.drawables = append(a.mesh.drawables, m2Drawable{indices: indices, material: d.material})
	}
}
