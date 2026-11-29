package scene3d

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pjerra/forever-agent/internal/casc"
	"github.com/pjerra/forever-agent/internal/db2"
)

// Miniatures are the units of the 3D view: one skinned GLB per creature display, with the bind pose, the skeleton
// and the named clips Stand, Walk, Run, Attack, SpellCast, Death and Dead. Unlike the static doodad export they
// carry bones and animation; the export still reads only the user's own client.

const (
	miniMaxTriangles = 15000 // a creature above this is not a miniature; the export refuses it

	miniVertexSize   = m2VertexSize
	miniBoneSize     = 88
	miniSequenceSize = 64

	miniOffFlags      = 16
	miniOffSequences  = 28
	miniOffBones      = 44
	miniOffVertices   = 60
	miniOffTextures   = 80
	miniOffReplace    = 104
	miniOffMaterials  = 112
	miniOffBoneCombos = 120
	miniOffTexLookup  = 128
	miniOffAttach     = 240 // the M2Attachment array, after the collision arrays
	miniAttachSize    = 40  // id, bone, position and the attached-animation track
)

// MiniDisplay is one row of CreatureDisplayInfo resolved to the model file and its replaceable textures.
type MiniDisplay struct {
	ID        uint32
	ModelFDID uint32
	Textures  [4]uint32
}

// MiniCatalog resolves creature display ids from the server's extracted DB2 tables. The client's own copies of
// these hotfix tables are encrypted in the local CASC install, so the export reads the server's dbc/<locale>.
type MiniCatalog struct {
	displays map[uint32]MiniDisplay
	models   map[uint32]uint32    // CreatureModelData id to the model's FileDataID
	races    map[[2]uint32]uint32 // race/gender to the ChrModel display id
}

// The DB2 layouts this exporter reads (DB2Metadata.h of the core build the server's dbc folder came from).
const (
	miniDisplayFields  = 28
	miniDisplayLayout  = 0x7275F5F6
	miniModelFields    = 34
	miniModelLayout    = 0x0F5449F8
	miniChrModelFields = 17
	miniChrModelLayout = 0x03FAB755
)

// MiniRace is one playable race/gender base model resolved from ChrModel and CreatureDisplayInfo.
type MiniRace struct {
	RaceID    uint32
	Gender    uint32
	DisplayID uint32
	ModelFDID uint32
	Textures  [4]uint32
}

// miniClassicRace is the classic base model of each vanilla race/gender, used when the ChrModel display is a
// modern .skel model (the client's playable-race models since Legion). A client that no longer ships the file
// reports ErrNotFound; the caller moves on.
// miniClassicRaceTextures is the default skin (type 1) and hair (type 6) texture of each classic base model,
// the same one the character creation screen opens with (skin colour 0, face/hair style 0). The modern HD textures
// do not fit the classic UV layout, so they are the baked classic textures.
type miniRaceTexture struct{ skin, hair uint32 }

var miniClassicRaceTextures = map[[2]uint32]miniRaceTexture{
	{1, 0}:  {120191, 119899}, // human male
	{1, 1}:  {119887, 119899},
	{2, 0}:  {121459, 121279}, // orc male
	{2, 1}:  {121268, 121279},
	{3, 0}:  {118551, 118345}, // dwarf male
	{3, 1}:  {118334, 118345},
	{4, 0}:  {120964, 120781}, // night elf male
	{4, 1}:  {120772, 120781},
	{5, 0}:  {121895, 121747}, // undead male
	{5, 1}:  {121741, 121747},
	{6, 0}:  {122265, 122291}, // tauren male
	{6, 1}:  {122032, 122291},
	{7, 0}:  {119235, 119150}, // gnome male
	{7, 1}:  {119144, 119150},
	{8, 0}:  {122654, 122550}, // troll male
	{8, 1}:  {122535, 122550},
	{9, 0}:  {119377, 320948}, // goblin male
	{9, 1}:  {397049, 320948},
	{10, 0}: {117383, 117158}, // blood elf male
	{10, 1}: {117142, 117158},
	{11, 0}: {118018, 117714}, // draenei male
	{11, 1}: {117702, 117714},
	{12, 0}: {319456, 319450}, // worgen male
	{12, 1}: {400694, 319450},
}

var miniClassicRace = map[[2]uint32]uint32{
	{1, 0}: 119940, {1, 1}: 119563, // human
	{2, 0}: 121287, {2, 1}: 121087, // orc
	{3, 0}: 118355, {3, 1}: 118135, // dwarf
	{4, 0}: 120791, {4, 1}: 120590, // night elf
	{5, 0}: 121768, {5, 1}: 121608, // undead
	{6, 0}: 122055, {6, 1}: 121961, // tauren
	{7, 0}: 119159, {7, 1}: 119063, // gnome
	{8, 0}: 122560, {8, 1}: 122414, // troll
	{9, 0}: 119376, {9, 1}: 119369, // goblin
	{10, 0}: 117170, {10, 1}: 116921, // blood elf
	{11, 0}: 117721, {11, 1}: 117437, // draenei
	{12, 0}: 307454, {12, 1}: 307453, // worgen
}

// OpenMiniCatalog reads CreatureDisplayInfo.db2 and CreatureModelData.db2 from dir (the server's dbc/<locale>).
func OpenMiniCatalog(dir string) (*MiniCatalog, error) {
	open := func(name string) (*db2.File, error) {
		path, ok := miniFindFile(dir, name)
		if !ok {
			return nil, fmt.Errorf("%s is not in %s (the server's extracted dbc/<locale> folder names creature displays)", name, dir)
		}
		f, err := db2.Open(path)
		if err != nil {
			return nil, err
		}
		return f, nil
	}
	c := &MiniCatalog{displays: map[uint32]MiniDisplay{}, models: map[uint32]uint32{}, races: map[[2]uint32]uint32{}}
	models, err := open("CreatureModelData.db2")
	if err != nil {
		return nil, err
	}
	if err := models.CheckLayout("CreatureModelData.db2", miniModelLayout, miniModelFields); err != nil {
		return nil, err
	}
	modelRows, _, err := models.Rows()
	if err != nil {
		return nil, err
	}
	for _, r := range modelRows {
		fdid, err := models.Uint(r, 2) // FileDataID
		if err != nil || fdid == 0 {
			continue
		}
		c.models[r.ID] = uint32(fdid)
	}
	displays, err := open("CreatureDisplayInfo.db2")
	if err != nil {
		return nil, err
	}
	if err := displays.CheckLayout("CreatureDisplayInfo.db2", miniDisplayLayout, miniDisplayFields); err != nil {
		return nil, err
	}
	displayRows, _, err := displays.Rows()
	if err != nil {
		return nil, err
	}
	for _, r := range displayRows {
		model, err := displays.Uint(r, 1) // ModelID
		if err != nil {
			continue
		}
		d := MiniDisplay{ID: r.ID, ModelFDID: c.models[uint32(model)]}
		variations, err := displays.Uints(r, 27) // TextureVariationFileDataID[4]
		if err == nil {
			for i := range d.Textures {
				if i < len(variations) && int32(variations[i]) > 0 {
					d.Textures[i] = variations[i]
				}
			}
		}
		c.displays[r.ID] = d
	}
	// ChrModel is only needed for player-race minis; a dbc folder without it still serves creatures.
	if chr, err := open("ChrModel.db2"); err == nil && chr.CheckLayout("ChrModel.db2", miniChrModelLayout, miniChrModelFields) == nil {
		if chrRows, _, err := chr.Rows(); err == nil {
			for _, r := range chrRows {
				sex, err := chr.Uint(r, 3)
				if err != nil || sex > 1 {
					continue
				}
				display, err := chr.Uint(r, 4)
				if err != nil {
					continue
				}
				// ChrModelID is race * 2 - 1 + gender: human male 1, human female 2, orc male 3, ...
				race := (r.ID + 1 - uint32(sex)) / 2
				if race*2-1+uint32(sex) == r.ID {
					c.races[[2]uint32{race, uint32(sex)}] = uint32(display)
				}
			}
		}
	}
	return c, nil
}

// Display returns one creature display, and whether the table has it.
func (c *MiniCatalog) Display(id uint32) (MiniDisplay, bool) {
	d, ok := c.displays[id]
	return d, ok
}

// Race returns the base model of one playable race and gender (0 male, 1 female), and whether ChrModel has it.
func (c *MiniCatalog) Race(raceID, gender uint32) (MiniRace, bool) {
	if gender > 1 {
		return MiniRace{}, false
	}
	displayID, ok := c.races[[2]uint32{raceID, gender}]
	if !ok {
		return MiniRace{}, false
	}
	d, ok := c.displays[displayID]
	if !ok {
		return MiniRace{}, false
	}
	return MiniRace{RaceID: raceID, Gender: gender, DisplayID: displayID, ModelFDID: d.ModelFDID, Textures: d.Textures}, true
}

// ExportMini writes minis/<displayID>.glb for one creature display: the model the display names, with its texture
// variations applied. outDir is the map's asset folder (the one holding index.json); an existing file is kept.
func ExportMini(st *casc.Storage, cat *MiniCatalog, displayID uint32, outDir string) error {
	return exportDisplayMini(st, cat, displayID, outDir)
}

func exportDisplayMini(src miniSource, cat *MiniCatalog, displayID uint32, outDir string) error {
	d, ok := cat.Display(displayID)
	if !ok {
		return fmt.Errorf("scene3d: display %d is not in CreatureDisplayInfo.db2", displayID)
	}
	if d.ModelFDID == 0 {
		return fmt.Errorf("scene3d: display %d names no model in CreatureModelData.db2", displayID)
	}
	byType := map[int]uint32{}
	for i, fdid := range d.Textures {
		if fdid != 0 {
			byType[11+i] = fdid
		}
	}
	return exportMiniModelTypes(src, d.ModelFDID, byType, fmt.Sprintf("%d", displayID), outDir, nil, true)
}

// ExportMiniModel writes minis/<name>.glb for one model FileDataID, with up to four replaceable textures. It is
// the underlying export of ExportMini and the race fallback; an existing file is kept.
func ExportMiniModel(st *casc.Storage, modelFDID uint32, textures [4]uint32, name, outDir string) error {
	return exportMiniModel(st, modelFDID, textures, name, outDir)
}

// ExportRaceMini writes minis/race-<raceID>-<gender>.glb for one playable race and gender (0 male, 1 female):
// the base model the ChrModel display names, or the classic base model when that is a modern .skel model. The
// default skin and geoset composition is not built; the model's own hardcoded textures are embedded and its
// replaceable ones stay neutral.
func ExportRaceMini(st *casc.Storage, cat *MiniCatalog, raceID, gender uint32, outDir string) error {
	return exportRaceMini(st, cat, raceID, gender, outDir)
}

func exportRaceMini(src miniSource, cat *MiniCatalog, raceID, gender uint32, outDir string) error {
	r, ok := cat.Race(raceID, gender)
	if !ok {
		return fmt.Errorf("scene3d: race %d gender %d is not in ChrModel.db2", raceID, gender)
	}
	name := fmt.Sprintf("race-%d-%d", raceID, gender)
	// The modern ChrModel display is a .skel or reordered model whose bind pose only assembles through the
	// skeleton; until that is read, the classic base model of the same race is the faithful animated miniature.
	if fdid, ok := miniClassicRace[[2]uint32{raceID, gender}]; ok {
		tr := miniClassicRaceTextures[[2]uint32{raceID, gender}]
		byType := map[int]uint32{}
		if tr.skin != 0 {
			byType[1] = tr.skin
		}
		if tr.hair != 0 {
			byType[6] = tr.hair
		}
		return exportMiniModelTypes(src, fdid, byType, name, outDir, nil, true)
	}
	body := func(id uint16) bool { return id < 100 }
	return exportMiniModelFiltered(src, r.ModelFDID, r.Textures, name, outDir, body)
}

// miniSource is the read side of the client, so tests can feed synthetic files.
type miniSource interface {
	ReadFileDataID(id uint32) ([]byte, error)
}

// miniAsset is one parsed model: the mesh, its skeleton and the named clips.
type miniAsset struct {
	mesh    *m2Mesh
	bones   []miniBone
	joints  [][4]uint16
	weights [][4]float32
	clips   []miniClip
	// attachmentBone maps an M2 attachment id (a helm, a shoulder, a hand) to the bone it follows, and
	// attachmentPos is where that point sits in the model's bind pose (scene frame).
	attachmentBone map[uint16]int
	attachmentPos  map[uint16][3]float32
}

type miniBone struct {
	parent int
	pivot  [3]float32   // scene frame
	tracks [3]miniTrack // translation, rotation, scale
}

type miniTrack struct {
	interp     uint16
	global     uint16
	timeCount  uint32
	timeOff    uint32
	valueCount uint32
	valueOff   uint32
}

type miniClip struct {
	name     string
	duration float32
	channels []miniChannel
}

type miniChannel struct {
	node   int    // bone node
	path   string // translation, rotation, scale
	times  []float32
	values []float32
}

type miniSequence struct {
	id        uint16
	variation uint16
	duration  uint32
	flags     uint32
	aliasNext uint16
}

var miniClipSpecs = []struct {
	name string
	ids  []uint16
}{
	{"Stand", []uint16{0}},
	{"Walk", []uint16{4}},
	{"Run", []uint16{5}},
	{"Attack", []uint16{17, 16}}, // 1H, then unarmed
	{"SpellCast", []uint16{53, 54, 32}},
	{"Death", []uint16{1}},
	{"Dead", []uint16{6}},
}

func exportMiniModel(src miniSource, modelFDID uint32, textures [4]uint32, name, outDir string) error {
	return exportMiniModelFiltered(src, modelFDID, textures, name, outDir, nil)
}

// exportMiniModelFiltered is exportMiniModel with a geoset filter: only skin sections whose mesh part id passes
// are drawn. Race characters use it to keep the body alone.
func exportMiniModelFiltered(src miniSource, modelFDID uint32, textures [4]uint32, name, outDir string, keep func(uint16) bool) error {
	byType := map[int]uint32{}
	for i, fdid := range textures {
		if fdid != 0 {
			byType[11+i] = fdid
		}
	}
	return exportMiniModelTypes(src, modelFDID, byType, name, outDir, keep, false)
}

// exportMiniModelTypes writes a mini with replaceable textures chosen by M2 texture type (1 skin, 6 hair,
// 11..13 monster skins). defaults keeps a character's naked body: body parts, one hair/facial variant and the
// "none" variant of each clothing group.
func exportMiniModelTypes(src miniSource, modelFDID uint32, texturesByType map[int]uint32, name, outDir string, keep func(uint16) bool, defaults bool) error {
	if modelFDID == 0 {
		return errors.New("scene3d: mini model file id 0")
	}
	out := filepath.Join(outDir, "minis", name+".glb")
	if fi, err := os.Stat(out); err == nil && fi.Mode().IsRegular() {
		return nil
	}
	data, err := src.ReadFileDataID(modelFDID)
	if err != nil {
		return fmt.Errorf("scene3d: mini model %d: %w", modelFDID, err)
	}
	asset, err := miniParse(src, data, texturesByType, keep, defaults)
	if err != nil {
		return fmt.Errorf("scene3d: mini model %d: %w", modelFDID, err)
	}
	triangles := 0
	for _, d := range asset.mesh.drawables {
		triangles += len(d.indices) / 3
	}
	if triangles > miniMaxTriangles {
		return fmt.Errorf("scene3d: mini model %d: %d triangles, more than the %d a miniature may have", modelFDID, triangles, miniMaxTriangles)
	}
	glb, err := miniBuildGLB(src, asset)
	if err != nil {
		return fmt.Errorf("scene3d: mini model %d: %w", modelFDID, err)
	}
	if err := m2WriteFile(out, glb); err != nil {
		return fmt.Errorf("scene3d: mini model %d: %w", modelFDID, err)
	}
	return nil
}

// miniParse reads the standard MD20 layout (version 272/274 without the 0x200000 reordering). A model whose
// skeleton lives in a .skel file is refused with a clear error rather than misread.
func miniParse(src miniSource, data []byte, texturesByType map[int]uint32, keep func(uint16) bool, defaults bool) (*miniAsset, error) {
	chunks, err := miniChunks(data)
	if err != nil {
		return nil, err
	}
	body := chunks["MD21"]
	if body == nil && len(data) >= 4 && string(data[:4]) == "MD20" {
		body = data
	}
	if body == nil {
		return nil, errors.New("no MD21 chunk")
	}
	if chunks["SKID"] != nil {
		return nil, errMiniSkeleton
	}
	if len(body) < m2HeaderSize {
		return nil, fmt.Errorf("the model body is %d bytes, shorter than the %d byte header", len(body), m2HeaderSize)
	}
	le := binary.LittleEndian
	nVertices, offVertices := le.Uint32(body[miniOffVertices:]), le.Uint32(body[miniOffVertices+4:])
	nBones, offBones := le.Uint32(body[miniOffBones:]), le.Uint32(body[miniOffBones+4:])
	nSeq, offSeq := le.Uint32(body[miniOffSequences:]), le.Uint32(body[miniOffSequences+4:])
	nTex, offTex := le.Uint32(body[miniOffTextures:]), le.Uint32(body[miniOffTextures+4:])
	nMat, offMat := le.Uint32(body[miniOffMaterials:]), le.Uint32(body[miniOffMaterials+4:])
	nReplace, offReplace := le.Uint32(body[miniOffReplace:]), le.Uint32(body[miniOffReplace+4:])
	nBoneCombos, offBoneCombos := le.Uint32(body[miniOffBoneCombos:]), le.Uint32(body[miniOffBoneCombos+4:])
	nLookup, offLookup := le.Uint32(body[miniOffTexLookup:]), le.Uint32(body[miniOffTexLookup+4:])
	nLoops, offLoops := le.Uint32(body[20:]), le.Uint32(body[24:])
	for _, r := range []struct {
		off, count uint32
		stride     int
		what       string
	}{
		{offVertices, nVertices, miniVertexSize, "vertex"},
		{offBones, nBones, miniBoneSize, "bone"},
		{offSeq, nSeq, miniSequenceSize, "sequence"},
		{offTex, nTex, m2TextureSize, "texture"},
		{offMat, nMat, m2MaterialSize, "material"},
		{offReplace, nReplace, 2, "replaceable texture"},
		{offBoneCombos, nBoneCombos, 2, "bone combo"},
		{offLookup, nLookup, 2, "texture lookup"},
		{offLoops, nLoops, 4, "global loop"},
	} {
		if !m2Fits(r.off, r.count, r.stride, len(body)) {
			return nil, fmt.Errorf("the %s array (%d x %d) leaves the %d byte model", r.what, r.count, r.stride, len(body))
		}
	}
	if nBones == 0 {
		return nil, errors.New("the model has no bones")
	}
	if nBones > 65535 {
		return nil, fmt.Errorf("%d bones; a GLB skin has at most 65535", nBones)
	}

	a := &miniAsset{
		mesh:    &m2Mesh{positions: make([]float32, 0, nVertices*3), normals: make([]float32, 0, nVertices*3), uvs: make([]float32, 0, nVertices*2)},
		joints:  make([][4]uint16, nVertices),
		weights: make([][4]float32, nVertices),
	}
	for i := uint32(0); i < nVertices; i++ {
		v := body[offVertices+i*miniVertexSize:]
		x, y, z := m2Float(v[0:]), m2Float(v[4:]), m2Float(v[8:])
		nx, ny, nz := m2Float(v[20:]), m2Float(v[24:]), m2Float(v[28:])
		u, w := m2Float(v[32:]), m2Float(v[36:])
		a.mesh.positions = append(a.mesh.positions, x, z, -y)
		n := m2Unit(m2Vec3{nx, nz, -ny})
		a.mesh.normals = append(a.mesh.normals, n.x, n.y, n.z)
		a.mesh.uvs = append(a.mesh.uvs, u, w)
		// The vertex's bone indices index the model's bone array directly; the weights are unsigned bytes.
		var sum int
		for k := 0; k < 4; k++ {
			b := int(v[16+k])
			if b >= int(nBones) || v[12+k] == 0 {
				continue
			}
			a.joints[i][k] = uint16(b)
			a.weights[i][k] = float32(v[12+k])
			sum += int(v[12+k])
		}
		if sum == 0 {
			a.joints[i] = [4]uint16{}
			a.weights[i] = [4]float32{1, 0, 0, 0}
			continue
		}
		for k := range 4 {
			a.weights[i][k] /= float32(sum)
		}
	}

	textures := make([]uint32, nTex)
	for i := range textures {
		textures[i] = le.Uint32(body[offTex+uint32(i)*m2TextureSize:])
	}
	materials := make([]m2MaterialInfo, nMat)
	for i := range materials {
		m := body[offMat+uint32(i)*m2MaterialSize:]
		materials[i] = m2MaterialInfo{flags: le.Uint16(m[0:]), blending: le.Uint16(m[2:])}
	}
	lookup := make([]uint16, nLookup)
	for i := range lookup {
		lookup[i] = le.Uint16(body[offLookup+uint32(i)*2:])
	}
	// The replaceable-texture lookup maps a texture type to the texture array index. CreatureDisplayInfo's
	// variations are the monster skins 1..3, texture types 11..13.
	replace := make([]int, nReplace)
	for i := range replace {
		replace[i] = int(int16(le.Uint16(body[offReplace+uint32(i)*2:])))
	}
	override := map[uint32]uint32{}
	for typ, fdid := range texturesByType {
		if fdid != 0 && typ >= 0 && typ < len(replace) && replace[typ] >= 0 {
			override[uint32(replace[typ])] = fdid
		}
	}

	a.bones = make([]miniBone, nBones)
	for i := uint32(0); i < nBones; i++ {
		b := body[offBones+i*miniBoneSize:]
		bone := miniBone{parent: int(int16(le.Uint16(b[8:])))}
		bone.pivot = [3]float32{m2Float(b[76:]), m2Float(b[84:]), -m2Float(b[80:])}
		bone.tracks[0] = miniTrackAt(le, b[16:])
		bone.tracks[1] = miniTrackAt(le, b[36:])
		bone.tracks[2] = miniTrackAt(le, b[56:])
		for k := range bone.tracks {
			t := &bone.tracks[k]
			if !m2Fits(t.timeOff, t.timeCount, 8, len(body)) || !m2Fits(t.valueOff, t.valueCount, 8, len(body)) {
				return nil, fmt.Errorf("bone %d track %d leaves the %d byte model", i, k, len(body))
			}
		}
		if bone.parent >= int(nBones) {
			bone.parent = -1
		}
		a.bones[i] = bone
	}
	a.attachmentBone = map[uint16]int{}
	a.attachmentPos = map[uint16][3]float32{}
	if len(body) >= miniOffAttach+8 {
		nAttach, offAttach := le.Uint32(body[miniOffAttach:]), le.Uint32(body[miniOffAttach+4:])
		if m2Fits(offAttach, nAttach, miniAttachSize, len(body)) {
			for i := range nAttach {
				b := body[offAttach+i*miniAttachSize:]
				id, bone := le.Uint16(b[0:]), uint32(le.Uint16(b[4:]))
				if bone < nBones {
					if _, dup := a.attachmentBone[id]; !dup {
						a.attachmentBone[id] = int(bone)
						a.attachmentPos[id] = [3]float32{m2Float(b[8:]), m2Float(b[16:]), -m2Float(b[12:])}
					}
				}
			}
		}
	}
	sequences := make([]miniSequence, nSeq)
	for i := range sequences {
		s := body[offSeq+uint32(i)*miniSequenceSize:]
		sequences[i] = miniSequence{
			id: le.Uint16(s[0:]), variation: le.Uint16(s[2:]), duration: le.Uint32(s[4:]),
			flags: le.Uint32(s[12:]), aliasNext: le.Uint16(s[62:]),
		}
	}
	afid := map[miniAnimKey]uint32{}
	if c := chunks["AFID"]; c != nil {
		for i := 0; i+8 <= len(c); i += 8 {
			key := miniAnimKey{le.Uint16(c[i:]), le.Uint16(c[i+2:])}
			if fdid := le.Uint32(c[i+4:]); fdid != 0 {
				afid[key] = fdid
			}
		}
	}
	if len(chunks["SFID"]) < 4 {
		return nil, errors.New("no skin file (the SFID chunk is missing or empty)")
	}
	skinFDID := le.Uint32(chunks["SFID"])
	if skinFDID == 0 {
		return nil, errors.New("no skin file (the SFID chunk names none)")
	}
	skin, err := src.ReadFileDataID(skinFDID)
	if err != nil {
		return nil, fmt.Errorf("skin %d: %w", skinFDID, err)
	}
	if err := miniAddSkin(a, skin, int(nVertices), materials, textures, lookup, override, chunks["TXID"], keep, defaults); err != nil {
		return nil, fmt.Errorf("skin %d: %w", skinFDID, err)
	}
	if len(a.mesh.drawables) == 0 {
		return nil, ErrNoGeometry
	}
	miniCompactVertices(a)
	miniCompactBones(a)
	loops := make([]float32, nLoops)
	for i := range loops {
		loops[i] = float32(le.Uint32(body[offLoops+uint32(i)*4:])) / 1000
	}
	a.clips = a.buildClips(src, body, sequences, afid, loops)
	return a, nil
}

type miniAnimKey struct{ id, variation uint16 }

// errMiniSkeleton is a model whose bones and animations live in a .skel file (the modern character models).
var errMiniSkeleton = errors.New("the model's skeleton is in a .skel file, which the miniature export does not read")

func miniTrackAt(le binary.ByteOrder, b []byte) miniTrack {
	return miniTrack{
		interp: le.Uint16(b[0:]), global: le.Uint16(b[2:]),
		timeCount: le.Uint32(b[4:]), timeOff: le.Uint32(b[8:]),
		valueCount: le.Uint32(b[12:]), valueOff: le.Uint32(b[16:]),
	}
}

// miniChunks splits a chunked M2 into its top-level chunks, keeping the first of each name.
func miniChunks(data []byte) (map[string][]byte, error) {
	if len(data) < 4 || string(data[:4]) == "MD20" {
		return map[string][]byte{}, nil
	}
	le := binary.LittleEndian
	out := map[string][]byte{}
	for pos := 0; pos+8 <= len(data); {
		magic := string(data[pos : pos+4])
		size := uint64(le.Uint32(data[pos+4:]))
		start := pos + 8
		if uint64(start)+size > uint64(len(data)) {
			return nil, fmt.Errorf("the %s chunk (%d bytes) is cut at the end of the %d byte file", magic, size, len(data))
		}
		if _, dup := out[magic]; !dup {
			out[magic] = data[start : start+int(size)]
		}
		pos = start + int(size)
	}
	return out, nil
}

// miniAddSkin reads the LOD 0 sections and batches, and the material/texture of each, as the static doodad export
// does, with the display's texture variations applied over the model's replaceable textures.
func miniAddSkin(a *miniAsset, skin []byte, vertices int, materials []m2MaterialInfo, textures []uint32, lookup []uint16, override map[uint32]uint32, txid []byte, keep func(uint16) bool, defaults bool) error {
	if len(skin) < 4 || string(skin[:4]) != "SKIN" {
		return errors.New("not a SKIN file")
	}
	if len(skin) < m2SkinHeaderSize {
		return fmt.Errorf("the %d byte header is cut", len(skin))
	}
	le := binary.LittleEndian
	arr := func(field int) (count, off uint32) {
		return le.Uint32(skin[field:]), le.Uint32(skin[field+4:])
	}
	nVLookup, offVLookup := arr(4)
	nIndex, offIndex := arr(12)
	nSection, offSection := arr(28)
	nBatch, offBatch := arr(36)
	if !m2Fits(offVLookup, nVLookup, 2, len(skin)) || !m2Fits(offIndex, nIndex, 2, len(skin)) ||
		!m2Fits(offSection, nSection, m2SkinSectionSize, len(skin)) || !m2Fits(offBatch, nBatch, m2SkinBatchSize, len(skin)) {
		return errors.New("a skin array leaves the file")
	}
	vlookup := func(i uint16) (uint32, bool) {
		if uint32(i) >= nVLookup {
			return 0, false
		}
		v := le.Uint16(skin[offVLookup+uint32(i)*2:])
		if int(v) >= vertices {
			return 0, false
		}
		return uint32(v), true
	}
	done := make([]bool, nSection)
	var defaultParts map[uint16]bool
	if defaults {
		defaultParts = miniDefaultParts(skin[offSection:], nSection)
	}
	for b := uint32(0); b < nBatch; b++ {
		batch := skin[offBatch+b*m2SkinBatchSize:]
		sectionIndex := le.Uint16(batch[4:])
		if uint32(sectionIndex) >= nSection || done[sectionIndex] {
			continue
		}
		section := skin[offSection+uint32(sectionIndex)*m2SkinSectionSize:]
		if le.Uint16(section[2:]) != 0 {
			continue
		}
		part := le.Uint16(section[0:])
		if keep != nil && !keep(part) {
			continue
		}
		if defaultParts != nil && !defaultParts[part] {
			continue
		}
		indexStart, indexCount := uint32(le.Uint16(section[8:])), uint32(le.Uint16(section[10:]))
		if uint64(indexStart)+uint64(indexCount) > uint64(nIndex) {
			continue
		}
		indices := make([]uint32, 0, indexCount)
		for i := uint32(0); i+2 < indexCount; i += 3 {
			var tri [3]uint32
			ok := true
			for k := range tri {
				local := le.Uint16(skin[offIndex+(indexStart+i+uint32(k))*2:])
				v, valid := vlookup(local)
				if !valid {
					ok = false
					break
				}
				tri[k] = v
			}
			if ok {
				indices = append(indices, tri[0], tri[1], tri[2])
			}
		}
		if len(indices) == 0 {
			continue
		}
		mat := m2MaterialInfo{}
		if int(le.Uint16(batch[10:])) < len(materials) {
			mat = materials[le.Uint16(batch[10:])]
		}
		mat.texture = miniBatchTexture(batch, textures, lookup, override, txid)
		done[sectionIndex] = true
		a.mesh.drawables = append(a.mesh.drawables, m2Drawable{indices: indices, material: mat})
	}
	return nil
}

// miniDefaultParts returns the mesh part ids a naked character shows: every body part, the first hair/facial
// variant of each 100..399 group, and the "none" variant (xx01) of each clothing group. A character model carries
// every customization patch as its own section; drawing them all dresses the body in flat cloth.
func miniDefaultParts(sections []byte, count uint32) map[uint16]bool {
	first := map[uint16]uint16{}
	for i := range count {
		s := sections[i*m2SkinSectionSize:]
		if binary.LittleEndian.Uint16(s[2:]) != 0 {
			continue
		}
		part := binary.LittleEndian.Uint16(s[0:])
		if part >= 100 && part < 400 {
			group := part / 100 * 100
			if have, ok := first[group]; !ok || part < have {
				first[group] = part
			}
		}
	}
	keep := make(map[uint16]bool)
	for i := range count {
		s := sections[i*m2SkinSectionSize:]
		if binary.LittleEndian.Uint16(s[2:]) != 0 {
			continue
		}
		part := binary.LittleEndian.Uint16(s[0:])
		switch {
		case part < 100:
			keep[part] = true
		case part < 400:
			keep[first[part/100*100]] = true
		case part%100 == 1:
			keep[part] = true
		}
	}
	return keep
}

// miniBatchTexture resolves a batch's base texture: a display variation first, then a hardcoded type 0 texture
// from TXID. A replaceable texture without a variation stays neutral.
func miniBatchTexture(batch []byte, textures []uint32, lookup []uint16, override map[uint32]uint32, txid []byte) uint32 {
	if binary.LittleEndian.Uint16(batch[14:]) == 0 {
		return 0
	}
	combo := int(binary.LittleEndian.Uint16(batch[16:]))
	index := combo
	if len(lookup) > 0 {
		if combo >= len(lookup) {
			return 0
		}
		index = int(lookup[combo])
	}
	if index < 0 || index >= len(textures) {
		return 0
	}
	if fdid, ok := override[uint32(index)]; ok {
		return fdid
	}
	if textures[index] != 0 {
		return 0
	}
	if (index+1)*4 > len(txid) {
		return 0
	}
	return binary.LittleEndian.Uint32(txid[index*4:])
}

// miniCompactVertices drops the vertices the drawn triangles do not use. A character model carries every
// customization geoset as vertices; the body-only miniature would otherwise embed hundreds of thousands of them.
func miniCompactVertices(a *miniAsset) {
	used := make([]bool, len(a.joints))
	for _, d := range a.mesh.drawables {
		for _, vi := range d.indices {
			if int(vi) < len(used) {
				used[vi] = true
			}
		}
	}
	remap := make([]int, len(used))
	next := 0
	for i, u := range used {
		remap[i] = -1
		if u {
			remap[i] = next
			next++
		}
	}
	if next == 0 {
		return
	}
	positions := make([]float32, 0, next*3)
	normals := make([]float32, 0, next*3)
	uvs := make([]float32, 0, next*2)
	joints := make([][4]uint16, 0, next)
	weights := make([][4]float32, 0, next)
	for i, u := range used {
		if !u {
			continue
		}
		positions = append(positions, a.mesh.positions[i*3:i*3+3]...)
		normals = append(normals, a.mesh.normals[i*3:i*3+3]...)
		uvs = append(uvs, a.mesh.uvs[i*2:i*2+2]...)
		joints = append(joints, a.joints[i])
		weights = append(weights, a.weights[i])
	}
	for di := range a.mesh.drawables {
		indices := a.mesh.drawables[di].indices
		for k, vi := range indices {
			if int(vi) < len(remap) && remap[vi] >= 0 {
				indices[k] = uint32(remap[vi])
			}
		}
	}
	a.mesh.positions, a.mesh.normals, a.mesh.uvs = positions, normals, uvs
	a.joints, a.weights = joints, weights
}

// miniCompactBones drops the bones the drawn triangles do not use, and keeps their ancestors so the hierarchy
// still places them. A character model carries hundreds of face and finger bones the body mini does not draw;
// without this, the skeleton and every clip would be an order of magnitude larger.
func miniCompactBones(a *miniAsset) {
	used := make([]bool, len(a.bones))
	for _, d := range a.mesh.drawables {
		for _, vi := range d.indices {
			if int(vi) >= len(a.weights) {
				continue
			}
			for k := range 4 {
				if a.weights[vi][k] > 0 && int(a.joints[vi][k]) < len(used) {
					used[a.joints[vi][k]] = true
				}
			}
		}
	}
	for _, b := range a.attachmentBone {
		if b >= 0 && b < len(used) {
			used[b] = true
		}
	}
	for i := range used {
		if !used[i] {
			continue
		}
		for p := a.bones[i].parent; p >= 0 && p < len(a.bones) && !used[p]; p = a.bones[p].parent {
			used[p] = true
		}
	}
	remap := make([]int, len(a.bones))
	for i := range remap {
		remap[i] = -1
	}
	next := 0
	for i, u := range used {
		if u {
			remap[i] = next
			next++
		}
	}
	if next == 0 {
		return
	}
	bones := make([]miniBone, next)
	for i, u := range used {
		if !u {
			continue
		}
		b := a.bones[i]
		if b.parent >= 0 && b.parent < len(remap) {
			b.parent = remap[b.parent]
		} else {
			b.parent = -1
		}
		bones[remap[i]] = b
	}
	for vi := range a.joints {
		var sum float32
		for k := range 4 {
			j := int(a.joints[vi][k])
			if j < len(remap) && remap[j] >= 0 && a.weights[vi][k] > 0 {
				a.joints[vi][k] = uint16(remap[j])
				sum += a.weights[vi][k]
			} else {
				a.joints[vi][k] = 0
				a.weights[vi][k] = 0
			}
		}
		if sum == 0 {
			a.weights[vi] = [4]float32{1, 0, 0, 0}
			continue
		}
		for k := range 4 {
			a.weights[vi][k] /= sum
		}
	}
	a.bones = bones
	for id, b := range a.attachmentBone {
		if b >= 0 && b < len(remap) && remap[b] >= 0 {
			a.attachmentBone[id] = remap[b]
		} else {
			delete(a.attachmentBone, id)
		}
	}
}

// buildClips samples the named animations. A sequence's data is inline (flags 0x20) or in the .anim file named by
// AFID; aliases (flags 0x40) are followed to the sequence that carries the data. A model without a Dead sequence
// gets a Dead clip holding the last pose of its Death animation.
func (a *miniAsset) buildClips(src miniSource, body []byte, sequences []miniSequence, afid map[miniAnimKey]uint32, loops []float32) []miniClip {
	cache := map[uint32][]byte{}
	var clips []miniClip
	for _, spec := range miniClipSpecs {
		index := -1
		for _, id := range spec.ids {
			if index = miniFindSequence(sequences, id); index >= 0 {
				break
			}
		}
		if index < 0 {
			continue
		}
		dataIndex, err := miniDataSequence(sequences, index)
		if err != nil {
			continue
		}
		block, err := miniAnimBlock(src, body, sequences[dataIndex], afid, cache)
		if err != nil || block == nil {
			continue
		}
		clip := a.buildClip(spec.name, sequences[index].duration, dataIndex, body, block, loops)
		if len(clip.channels) > 0 {
			clips = append(clips, clip)
		}
	}
	if !miniHasClip(clips, "Dead") {
		for _, c := range clips {
			if c.name != "Death" {
				continue
			}
			dead := miniClip{name: "Dead"}
			for _, ch := range c.channels {
				width := miniPathWidth(ch.path)
				if len(ch.values) < width {
					continue
				}
				last := append([]float32(nil), ch.values[len(ch.values)-width:]...)
				dead.channels = append(dead.channels, miniChannel{
					node: ch.node, path: ch.path, times: []float32{0}, values: last,
				})
			}
			if len(dead.channels) > 0 {
				clips = append(clips, dead)
			}
			break
		}
	}
	return clips
}

func miniHasClip(clips []miniClip, name string) bool {
	for _, c := range clips {
		if c.name == name {
			return true
		}
	}
	return false
}

// miniFindSequence returns the index of the first variation of id, preferring variation 0.
func miniFindSequence(sequences []miniSequence, id uint16) int {
	first := -1
	for i, s := range sequences {
		if s.id != id {
			continue
		}
		if s.variation == 0 {
			return i
		}
		if first < 0 {
			first = i
		}
	}
	return first
}

// miniDataSequence follows a sequence's alias chain to the one that carries the animation data.
func miniDataSequence(sequences []miniSequence, index int) (int, error) {
	seen := map[int]bool{}
	for i := 0; i < 64; i++ {
		if index < 0 || index >= len(sequences) {
			return -1, errors.New("alias leaves the sequence table")
		}
		if seen[index] {
			return -1, errors.New("alias loop")
		}
		seen[index] = true
		s := sequences[index]
		if s.flags&0x40 == 0 {
			return index, nil
		}
		next := int(s.aliasNext)
		if next == index {
			return index, nil
		}
		index = next
	}
	return -1, errors.New("alias chain is too long")
}

// miniAnimBlock returns the data block a sequence's track offsets are relative to: the MD20 body for an inline
// sequence, else the .anim file's AFM2 body (or the whole file for an unchunked one).
func miniAnimBlock(src miniSource, body []byte, seq miniSequence, afid map[miniAnimKey]uint32, cache map[uint32][]byte) ([]byte, error) {
	if seq.flags&0x20 != 0 {
		return body, nil
	}
	fdid, ok := afid[miniAnimKey{seq.id, seq.variation}]
	if !ok {
		return nil, nil
	}
	if b, ok := cache[fdid]; ok {
		return b, nil
	}
	data, err := src.ReadFileDataID(fdid)
	if err != nil {
		return nil, err
	}
	if len(data) >= 8 && string(data[:4]) == "AFM2" {
		size := int(binary.LittleEndian.Uint32(data[4:]))
		if 8+size > len(data) {
			return nil, fmt.Errorf("the AFM2 chunk of animation %d is cut", fdid)
		}
		data = data[8 : 8+size]
	}
	cache[fdid] = data
	return data, nil
}

// buildClip samples one sequence's bone tracks at the union of their key times and emits the local node
// transforms. Sampling, rather than emitting the raw tracks, is what lets a bone's pivot compensation follow its
// rotating or scaling siblings on their own timestamps.
func (a *miniAsset) buildClip(name string, duration uint32, seqIndex int, body, block []byte, loops []float32) miniClip {
	clip := miniClip{name: name, duration: float32(duration) / 1000}
	if seqIndex < 0 || duration == 0 {
		return clip
	}
	for boneIndex := range a.bones {
		keys := [3]miniKeys{
			miniReadTrack(body, block, a.bones[boneIndex].tracks[0], 0, seqIndex, loops),
			miniReadTrack(body, block, a.bones[boneIndex].tracks[1], 1, seqIndex, loops),
			miniReadTrack(body, block, a.bones[boneIndex].tracks[2], 2, seqIndex, loops),
		}
		if keys[0].empty() && keys[1].empty() && keys[2].empty() {
			continue
		}
		times := miniUnionTimes(keys, clip.duration)
		if maxSamples := int(clip.duration*20) + 1; maxSamples >= 2 && len(times) > maxSamples {
			// A miniature is a few pixels tall; 20 samples a second keeps the motion without the authored
			// per-frame density that makes a character clip tens of megabytes.
			times = make([]float32, maxSamples)
			for i := range times {
				times[i] = clip.duration * float32(i) / float32(maxSamples-1)
			}
		}
		for _, path := range [3]struct {
			name string
			kind int
		}{{"translation", 0}, {"rotation", 1}, {"scale", 2}} {
			width := miniPathWidth(path.name)
			values := make([]float32, 0, len(times)*width)
			for _, t := range times {
				tr := keys[0].vec3(t, [3]float32{})
				quat := keys[1].quat(t)
				sc := keys[2].vec3(t, [3]float32{1, 1, 1})
				localT, localR, localS := miniLocalTransform(a.bones[boneIndex].pivot, tr, quat, sc)
				switch path.name {
				case "translation":
					values = append(values, localT[0], localT[1], localT[2])
				case "rotation":
					values = append(values, localR[0], localR[1], localR[2], localR[3])
				case "scale":
					values = append(values, localS[0], localS[1], localS[2])
				}
			}
			if miniConstantDefault(path.name, values) {
				continue
			}
			chTimes, chValues := miniCollapse(path.name, times, values)
			clip.channels = append(clip.channels, miniChannel{
				node: boneIndex, path: path.name, times: chTimes, values: chValues,
			})
		}
	}
	return clip
}

func miniPathWidth(path string) int {
	if path == "rotation" {
		return 4
	}
	return 3
}

// miniKeys is one track's keys for one sequence, in the scene frame for the given kind.
type miniKeys struct {
	times  []float32
	values []float32
	width  int
	step   bool
	loop   float32 // the global sequence's length in seconds; 0 for a per-sequence track
}

func (k miniKeys) empty() bool { return len(k.times) == 0 }

// miniReadTrack reads one track's key times and values for one sequence. kind is 0 translation, 1 rotation, 2
// scale. Values are converted to the scene frame: translation and rotation turn (x, y, z) into (x, z, -y), scale
// swaps y and z.
func miniReadTrack(body, block []byte, t miniTrack, kind, seqIndex int, loops []float32) miniKeys {
	le := binary.LittleEndian
	out := miniKeys{width: 3, step: t.interp == 0}
	index := seqIndex
	if t.global != 0xFFFF {
		// A global sequence is one track that loops on its own clock, unrelated to the clip.
		if int(t.global) >= len(loops) {
			return out
		}
		index = 0
		out.loop = loops[t.global]
	}
	if index >= int(t.timeCount) || index >= int(t.valueCount) {
		return out
	}
	at := int(t.timeOff) + index*8
	if at+8 > len(body) {
		return out
	}
	nTimes, offTimes := le.Uint32(body[at:]), le.Uint32(body[at+4:])
	at = int(t.valueOff) + index*8
	if at+8 > len(body) {
		return out
	}
	nValues, offValues := le.Uint32(body[at:]), le.Uint32(body[at+4:])
	if nTimes == 0 || nValues == 0 {
		return out
	}
	stride := 12
	if kind == 1 {
		stride = 8
		out.width = 4
	}
	// A global sequence is always active and lives in the model body, not in the clip's .anim file.
	data := block
	if t.global != 0xFFFF {
		data = body
	}
	if !m2Fits(offTimes, nTimes, 4, len(data)) || !m2Fits(offValues, nValues, stride, len(data)) {
		return out
	}
	n := min(nTimes, nValues)
	out.times = make([]float32, n)
	for i := uint32(0); i < n; i++ {
		out.times[i] = float32(le.Uint32(data[offTimes+i*4:])) / 1000
	}
	out.values = make([]float32, 0, int(n)*out.width)
	for i := uint32(0); i < n; i++ {
		switch kind {
		case 1:
			// Four uint16 biased to [-1,1]; the quaternion's vector part turns with the frame.
			x := float64(le.Uint16(data[offValues+i*8:]))/32767.5 - 1
			y := float64(le.Uint16(data[offValues+i*8+2:]))/32767.5 - 1
			z := float64(le.Uint16(data[offValues+i*8+4:]))/32767.5 - 1
			w := float64(le.Uint16(data[offValues+i*8+6:]))/32767.5 - 1
			q := miniNormalizeQuat([4]float32{float32(x), float32(z), float32(-y), float32(w)})
			out.values = append(out.values, q[0], q[1], q[2], q[3])
		case 2:
			base := int(offValues + i*12)
			out.values = append(out.values, m2Float(data[base:]), m2Float(data[base+8:]), m2Float(data[base+4:]))
		default:
			base := int(offValues + i*12)
			out.values = append(out.values, m2Float(data[base:]), m2Float(data[base+8:]), -m2Float(data[base+4:]))
		}
	}
	return out
}

func (k miniKeys) wrap(t float32) float32 {
	if k.loop > 0 {
		return float32(math.Mod(float64(t), float64(k.loop)))
	}
	return t
}

func (k miniKeys) vec3(t float32, def [3]float32) [3]float32 {
	if len(k.times) == 0 || k.width != 3 {
		return def
	}
	t = k.wrap(t)
	i := sort.Search(len(k.times), func(i int) bool { return k.times[i] > t }) - 1
	if i < 0 {
		i = 0
	}
	at := func(idx int) [3]float32 {
		base := idx * 3
		if idx < 0 || idx >= len(k.times) || base+3 > len(k.values) {
			return def
		}
		return [3]float32{k.values[base], k.values[base+1], k.values[base+2]}
	}
	a := at(i)
	if k.step || i+1 >= len(k.times) {
		return a
	}
	b := at(i + 1)
	t0, t1 := k.times[i], k.times[i+1]
	if t1 <= t0 {
		return a
	}
	u := (t - t0) / (t1 - t0)
	return [3]float32{a[0] + (b[0]-a[0])*u, a[1] + (b[1]-a[1])*u, a[2] + (b[2]-a[2])*u}
}

func (k miniKeys) quat(t float32) [4]float32 {
	identity := [4]float32{0, 0, 0, 1}
	if len(k.times) == 0 || k.width != 4 {
		return identity
	}
	t = k.wrap(t)
	i := sort.Search(len(k.times), func(i int) bool { return k.times[i] > t }) - 1
	if i < 0 {
		i = 0
	}
	at := func(idx int) [4]float32 {
		base := idx * 4
		if idx < 0 || idx >= len(k.times) || base+4 > len(k.values) {
			return identity
		}
		return [4]float32{k.values[base], k.values[base+1], k.values[base+2], k.values[base+3]}
	}
	a := at(i)
	if k.step || i+1 >= len(k.times) {
		return a
	}
	b := at(i + 1)
	t0, t1 := k.times[i], k.times[i+1]
	if t1 <= t0 {
		return a
	}
	return miniSlerp(a, b, (t-t0)/(t1-t0))
}

// miniUnionTimes is the union of the three tracks' key times plus the clip's start and end.
func miniUnionTimes(keys [3]miniKeys, duration float32) []float32 {
	set := map[float32]bool{0: true}
	set[duration] = true
	for _, k := range keys {
		for _, t := range k.times {
			if t >= 0 && t <= duration {
				set[t] = true
			}
		}
	}
	out := make([]float32, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// miniLocalTransform is the M2 bone formula T(pivot+translation) * R * S * T(-pivot), decomposed into the
// translation, rotation and scale a glTF node stores.
func miniLocalTransform(pivot, translation [3]float32, q [4]float32, scale [3]float32) (t [3]float32, r [4]float32, s [3]float32) {
	scaled := [3]float32{pivot[0] * scale[0], pivot[1] * scale[1], pivot[2] * scale[2]}
	rotated := miniRotate(q, scaled)
	for k := range 3 {
		t[k] = translation[k] + pivot[k] - rotated[k]
	}
	return t, q, scale
}

func miniRotate(q [4]float32, v [3]float32) [3]float32 {
	x, y, z, w := q[0], q[1], q[2], q[3]
	cx := y*v[2] - z*v[1] + w*v[0]
	cy := z*v[0] - x*v[2] + w*v[1]
	cz := x*v[1] - y*v[0] + w*v[2]
	return [3]float32{
		v[0] + 2*(y*cz-z*cy),
		v[1] + 2*(z*cx-x*cz),
		v[2] + 2*(x*cy-y*cx),
	}
}

func miniSlerp(a, b [4]float32, t float32) [4]float32 {
	dot := a[0]*b[0] + a[1]*b[1] + a[2]*b[2] + a[3]*b[3]
	if dot < 0 {
		b = [4]float32{-b[0], -b[1], -b[2], -b[3]}
		dot = -dot
	}
	if dot > 0.9995 {
		return miniNormalizeQuat([4]float32{
			a[0] + (b[0]-a[0])*t, a[1] + (b[1]-a[1])*t,
			a[2] + (b[2]-a[2])*t, a[3] + (b[3]-a[3])*t,
		})
	}
	theta := math.Acos(math.Min(1, float64(dot)))
	sin := math.Sin(theta)
	wa := float32(math.Sin((1-float64(t))*theta) / sin)
	wb := float32(math.Sin(float64(t)*theta) / sin)
	return miniNormalizeQuat([4]float32{a[0]*wa + b[0]*wb, a[1]*wa + b[1]*wb, a[2]*wa + b[2]*wb, a[3]*wa + b[3]*wb})
}

func miniNormalizeQuat(q [4]float32) [4]float32 {
	l := math.Sqrt(float64(q[0]*q[0] + q[1]*q[1] + q[2]*q[2] + q[3]*q[3]))
	if l < 1e-9 || math.IsNaN(l) {
		return [4]float32{0, 0, 0, 1}
	}
	return [4]float32{float32(float64(q[0]) / l), float32(float64(q[1]) / l), float32(float64(q[2]) / l), float32(float64(q[3]) / l)}
}

// miniConstantDefault reports whether a channel's values equal the node's identity rest value.
func miniConstantDefault(path string, values []float32) bool {
	if len(values) == 0 {
		return true
	}
	width := miniPathWidth(path)
	first := values[:width]
	for i := width; i+width <= len(values); i += width {
		for k := range width {
			if math.Abs(float64(values[i+k]-first[k])) > 1e-5 {
				return false
			}
		}
	}
	switch path {
	case "translation":
		return math.Abs(float64(first[0])) < 1e-5 && math.Abs(float64(first[1])) < 1e-5 && math.Abs(float64(first[2])) < 1e-5
	case "rotation":
		return math.Abs(float64(first[0])) < 1e-5 && math.Abs(float64(first[1])) < 1e-5 &&
			math.Abs(float64(first[2])) < 1e-5 && math.Abs(math.Abs(float64(first[3]))-1) < 1e-5
	case "scale":
		return math.Abs(float64(first[0]-1)) < 1e-5 && math.Abs(float64(first[1]-1)) < 1e-5 && math.Abs(float64(first[2]-1)) < 1e-5
	}
	return false
}

// miniCollapse turns a constant run of samples into a single key, keeping authored timing for moving channels.
func miniCollapse(path string, times, values []float32) ([]float32, []float32) {
	width := miniPathWidth(path)
	if len(values) < width {
		return times, values
	}
	first := values[:width]
	constant := true
	for i := width; i+width <= len(values); i += width {
		for k := range width {
			if math.Abs(float64(values[i+k]-first[k])) > 1e-5 {
				constant = false
				break
			}
		}
	}
	if constant {
		return []float32{times[0]}, append([]float32(nil), first...)
	}
	return times, values
}

// miniFindFile finds name in dir, matching the case-insensitively named files of the server's dbc folder.
func miniFindFile(dir, name string) (string, bool) {
	p := filepath.Join(dir, name)
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p, true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(e.Name(), name) {
			return filepath.Join(dir, e.Name()), true
		}
	}
	return "", false
}
