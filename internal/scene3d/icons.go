package scene3d

// Spell icons for the 3D view's cast markers. The client's own spell icon is a BLP named by SpellMisc's
// SpellIconFileDataID; the page wants a small PNG per spell id, so the export decodes the BLP once and writes
// icons/<spellId>.png (64 px) beside the map folders. Nothing is fetched from the network: a FileDataID the user's
// install does not hold is skipped and counted, never copied from elsewhere.

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"os"
	"path/filepath"

	"github.com/pjerra/forever-agent/internal/blp"
	"github.com/pjerra/forever-agent/internal/casc"
	"github.com/pjerra/forever-agent/internal/db2"
)

const (
	// spellMiscLayout and spellMiscFields are the server build's SpellMisc.db2 header (the same table the daemon
	// queries): 16 fields, layout hash 0x434B3607.
	spellMiscLayout uint32 = 0x434B3607
	spellMiscFields        = 16
	// spellMiscIconField is SpellIconFileDataID in that layout. Pinned by reading the rows of a known spell and
	// checking which column is a BLP FileDataID in the user's client (the core's DB2Metadata holds the name; this
	// package cannot import the server's C++ metadata).
	spellMiscIconField = 10
	// iconSide is the icon's pixel side: a 64 px icon reads at 40 yd and keeps 32k icons to a few hundred MB.
	iconSide = 64
)

// IconsOptions is one icon export: the client install, the server's dbc folder, and what to write.
type IconsOptions struct {
	Install  string
	Product  string
	DB2Dir   string
	OutDir   string   // <OutDir>/icons/<spellId>.png
	SpellIDs []uint32 // explicit spells
	All      bool     // every SpellMisc row with a locally installed icon (--icons all-cast)
}

// IconsSummary says what the run wrote.
type IconsSummary struct {
	Directory string
	Written   int // new PNGs
	Kept      int // an existing non-empty PNG was left alone
	Missing   int // the spell has no icon or the client does not hold it
	Failed    int // a readable icon that could not be decoded or written
	Errors    []string
}

// spellIcon is one row the exporter needs: the spell id and its icon FileDataID.
type spellIcon struct {
	Spell uint32
	Icon  uint32
}

// iconSource is the part of the client storage the icon export reads.
type iconSource interface {
	ReadFileDataID(id uint32) ([]byte, error)
}

// RunIcons reads SpellMisc from the server's dbc folder, decodes each spell's icon from the user's client and
// writes it under <OutDir>/icons. It is idempotent: an existing non-empty PNG is kept.
func RunIcons(o IconsOptions) (IconsSummary, error) {
	sum := IconsSummary{Directory: filepath.Join(o.OutDir, "icons")}
	rows, err := spellIcons(o.DB2Dir, o.SpellIDs, o.All)
	if err != nil {
		return sum, err
	}
	st, err := casc.Open(o.Install, o.Product)
	if err != nil {
		return sum, err
	}
	defer st.Close()
	return exportIcons(st, rows, sum.Directory)
}

// spellIcons reads the SpellMisc rows for ids (or every row when all is true). A spell the table does not hold is
// skipped: the caller's list may name an id the server's DB2 subset lacks.
func spellIcons(db2Dir string, ids []uint32, all bool) ([]spellIcon, error) {
	f, err := db2.Open(filepath.Join(db2Dir, "SpellMisc.db2"))
	if err != nil {
		return nil, err
	}
	if err := f.CheckLayout("SpellMisc.db2", spellMiscLayout, spellMiscFields); err != nil {
		return nil, err
	}
	rows, _, err := f.Rows()
	if err != nil {
		return nil, err
	}
	want := make(map[uint32]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	var out []spellIcon
	for _, r := range rows {
		if !all && !want[r.ID] {
			continue
		}
		icon, err := f.Uint(r, spellMiscIconField)
		if err != nil || icon == 0 || icon > 1<<32-1 {
			out = append(out, spellIcon{Spell: r.ID})
			continue
		}
		out = append(out, spellIcon{Spell: r.ID, Icon: uint32(icon)})
	}
	return out, nil
}

// exportIcons writes one PNG per row. A row without an icon, or one whose FileDataID the client does not hold, is
// counted missing and does not stop the run; a decode or write error is collected too, so one bad icon never
// hides the rest.
func exportIcons(src iconSource, rows []spellIcon, dir string) (IconsSummary, error) {
	sum := IconsSummary{Directory: dir}
	if len(rows) == 0 {
		return sum, errors.New("scene3d: no spell icons to export")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return sum, err
	}
	decoded := make(map[uint32][]byte, 64) // one decode per icon file: many spells share one icon
	for _, r := range rows {
		if r.Icon == 0 {
			sum.Missing++
			continue
		}
		path := filepath.Join(dir, fmt.Sprintf("%d.png", r.Spell))
		if st, err := os.Stat(path); err == nil && st.Size() > 0 {
			sum.Kept++
			continue
		}
		pngBytes, ok := decoded[r.Icon]
		if !ok {
			blp, err := src.ReadFileDataID(r.Icon)
			if err != nil {
				if errors.Is(err, casc.ErrNotFound) {
					sum.Missing++
				} else {
					sum.Failed++
					sum.Errors = append(sum.Errors, fmt.Sprintf("spell %d icon FileDataID %d: %v", r.Spell, r.Icon, err))
				}
				continue
			}
			pngBytes, err = iconPNG(blp)
			if err != nil {
				sum.Failed++
				sum.Errors = append(sum.Errors, fmt.Sprintf("spell %d icon FileDataID %d: %v", r.Spell, r.Icon, err))
				continue
			}
			decoded[r.Icon] = pngBytes
		}
		if err := writePNG(path, pngBytes); err != nil {
			sum.Failed++
			sum.Errors = append(sum.Errors, fmt.Sprintf("spell %d: %v", r.Spell, err))
			continue
		}
		sum.Written++
	}
	return sum, nil
}

// iconPNG decodes a spell icon BLP and returns a PNG of at most iconSide pixels a side.
func iconPNG(data []byte) ([]byte, error) {
	img, err := blp.Decode(data)
	if err != nil {
		return nil, err
	}
	img = shrink(img, iconSide)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writePNG writes b to path through a temporary file in the same folder, so a reader never sees a half PNG.
func writePNG(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".png-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
