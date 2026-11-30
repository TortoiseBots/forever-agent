package live

// leftovers.go: the read-only listing of what the bench left on its characters.
//
// The run-start gate stops a give on a bench character whose bags hold copies
// no record proves (PollutedBaseline). The lead cleans such a character by
// hand, so this listing names what there is to clean without touching the
// server:
//
//   - the character's item grant journal (character-grants-<server>-<character>.json)
//     names every item id and instance GUID the bench itself created, with the
//     trial, run and baseline of that give, and the pending records whose give
//     was sent but never answered;
//   - the player gear record (player-gear-<server>-<character>.json) names the
//     item ids and GUIDs of the equipment moves the bench made on the player;
//   - when a serve is given (--dir), the serve's own `inv` dump of the
//     character it runs lists every item it holds — equipment and bags, item
//     id, instance GUID, container/slot and count — and the module's read-only
//     `.tb gear <character> show` lists every worn slot with its instance; the
//     module's `.tb itemscan` adds the carried count of each journal item id.
//
// A bot's BAGS have no read-out on this tree: `inv` answers only for the
// character the serve runs, and `.tb gear show` names worn slots only. A copy
// in a bot's bags that no journal record names therefore cannot be listed;
// the row says so instead of guessing.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// LeftoverOptions is what a listing reads. Client and TB are optional: without
// them only the bench's own records are read. Server is required for the record
// names. StateDir overrides ArenaStateDir (tests, a run with its own state dir).
type LeftoverOptions struct {
	Server   string
	StateDir string
	Client   *Client
	TB       *tbcmd.Client
	// Self is the character the serve runs (status), so its `inv` dump is asked
	// for that character only.
	Self string
}

// LeftoverRow is one line of the listing: one item instance, one carried
// count, or one note naming a read that failed or cannot be made.
type LeftoverRow struct {
	Character string `json:"character"`
	// Source is journal, pending, player_gear, inventory, worn, carried or note.
	Source      string `json:"source"`
	Item        uint32 `json:"item,omitempty"`
	GUID        string `json:"guid,omitempty"`
	Units       int    `json:"units,omitempty"`
	Baseline    int    `json:"baseline,omitempty"`
	Grant       uint64 `json:"grant,omitempty"`
	Trial       string `json:"trial,omitempty"`
	Run         string `json:"run,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Container   int    `json:"container,omitempty"`
	Slot        *int   `json:"slot,omitempty"`
	Count       uint32 `json:"count,omitempty"`
	Placed      *bool  `json:"placed,omitempty"`
	Unconfirmed bool   `json:"unconfirmed,omitempty"`
	// Live names the state a journal instance is in when a live read proved it:
	// worn, bag, or absent. Empty when no live read names it.
	Live string `json:"live,omitempty"`
	Text string `json:"text,omitempty"`
}

// leftoverStateDir is the directory the record names live in.
func leftoverStateDir(o LeftoverOptions) string {
	if strings.TrimSpace(o.StateDir) != "" {
		return o.StateDir
	}
	return ArenaStateDir()
}

// leftoverGrantPath is GrantPathFor with the options' state dir, resolved to
// the spelling the file really has (the records are named after the character
// as the slots file spells it, and a caller may name it in any case).
func leftoverGrantPath(o LeftoverOptions, character string) string {
	return leftoverRecordPath(leftoverStateDir(o), "character-grants-", o.Server, character)
}

// leftoverGearPath is playerGearPath with the options' state dir, resolved the
// same way.
func leftoverGearPath(o LeftoverOptions, character string) string {
	return leftoverRecordPath(leftoverStateDir(o), "player-gear-", o.Server, character)
}

// leftoverRecordPath is <dir>/<prefix><server>-<character>.json, or the one
// existing entry of the directory that differs from it only in case. The
// bench writes the character as the slots file spells it, and a caller (or the
// slots file's own lower-case set) may not spell it the same way.
func leftoverRecordPath(dir, prefix, server, character string) string {
	want := prefix + safeName(server) + "-" + safeName(character) + ".json"
	path := filepath.Join(dir, want)
	if _, err := os.Stat(path); err == nil || !os.IsNotExist(err) {
		return path
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return path
	}
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(e.Name(), want) {
			return filepath.Join(dir, e.Name())
		}
	}
	return path
}

// ListLeftovers lists one bench character's bench items, read-only. A journal
// that cannot be read is an error (nothing may be assumed absent); a live read
// that fails is a note row, because the records above are still the answer.
func ListLeftovers(ctx context.Context, character string, o LeftoverOptions) ([]LeftoverRow, error) {
	name := strings.TrimSpace(character)
	if name == "" {
		return nil, fmt.Errorf("leftovers: an empty character name")
	}
	rows := []LeftoverRow{}
	target := &grantFile{path: leftoverGrantPath(o, name)}
	read := func(g *grantFile) ([]ItemGrant, []ItemGrant, error) {
		got, err := g.forCharacter(o.Server, name)
		if err != nil {
			return nil, nil, err
		}
		wait, err := g.pendingFor(o.Server, name)
		if err != nil {
			return nil, nil, err
		}
		return got, wait, nil
	}
	grants, pending, err := read(target)
	if err != nil {
		return rows, fmt.Errorf("%s: item grants unreadable: %w", name, err)
	}
	// The character's own journal is written by the first run since the journal key became the character. Until
	// then the older release's slot-keyed journal still holds this character's records, and a listing that reads
	// only the missing file would call the character clean while its items are unrecorded.
	//
	// A run start's adoption writes the character's journal BEFORE it removes the records from the older file.
	// The older files are therefore read first and the character's journal is read again after them: whichever
	// side of the move the two reads fall on, every record is in one of them. When the re-read finds records, the
	// adoption has run and they are that same set, so only the re-read is listed (a record is never listed twice).
	if len(grants)+len(pending) == 0 {
		if _, serr := os.Stat(target.path); os.IsNotExist(serr) {
			legacy, lerr := legacyLeftoverJournals(leftoverStateDir(o), o.Server, name)
			if lerr != nil {
				return rows, fmt.Errorf("%s: item grants unreadable: %w", name, lerr)
			}
			if len(legacy) > 0 {
				var oldGrants, oldPending []ItemGrant
				for _, path := range legacy {
					got, wait, rerr := read(&grantFile{path: path})
					if rerr != nil {
						return rows, fmt.Errorf("%s: item grants unreadable: %w", name, rerr)
					}
					oldGrants = append(oldGrants, got...)
					oldPending = append(oldPending, wait...)
				}
				later, laterPending, rerr := read(target)
				if rerr != nil {
					return rows, fmt.Errorf("%s: item grants unreadable: %w", name, rerr)
				}
				if len(later)+len(laterPending) > 0 {
					grants, pending = later, laterPending
				} else {
					grants, pending = oldGrants, oldPending
					rows = append(rows, LeftoverRow{Character: name, Source: "note",
						Text: "the bench records of this character are still in an older item grant journal the next run start moves: " +
							strings.Join(legacy, ", ")})
				}
			}
		}
	}
	for _, g := range grants {
		rows = append(rows, LeftoverRow{Character: name, Source: "journal", Item: g.Item, GUID: g.GUID,
			Units: g.Units, Baseline: g.Baseline, Trial: g.Trial, Run: g.Run})
	}
	for _, p := range pending {
		rows = append(rows, LeftoverRow{Character: name, Source: "pending", Item: p.Item, Units: p.Units,
			Baseline: p.Baseline, Grant: p.Grant, Trial: p.Trial, Run: p.Run})
	}
	gear, err := loadPlayerGear(leftoverGearPath(o, name))
	if err != nil {
		return rows, fmt.Errorf("%s: the player gear record is unreadable: %w", name, err)
	}
	for _, mv := range gear.Moves {
		rows = append(rows, LeftoverRow{Character: name, Source: "player_gear", Item: uint32(mv.Entry),
			GUID: mv.GUID, Kind: mv.Kind, Slot: new(mv.Slot), Units: mv.Units, Baseline: mv.Baseline})
	}
	if len(grants) == 0 && len(pending) == 0 && len(gear.Moves) == 0 {
		rows = append(rows, LeftoverRow{Character: name, Source: "note",
			Text: "the bench records name no item on this character"})
	}
	if o.Client == nil && o.TB == nil {
		return rows, nil
	}
	// Live reads: the serve's own dump of its character, then the module's
	// read-only worn-slot list and carried counts.
	var inv *InvSnapshot
	worn := map[uint64]int{}
	var gearRead bool
	if o.TB != nil {
		if rep, gerr := o.TB.GearShow(ctx, name); gerr != nil {
			rows = append(rows, LeftoverRow{Character: name, Source: "note",
				Text: "the module's gear read failed: " + trimReason(gerr.Error())})
		} else {
			// An older module answers each worn slot without the instance GUID. That reply still names the item in
			// the slot, but it cannot prove that a grant's own instance is not the worn one: only a reply that names
			// every worn instance makes an instance's absence a fact.
			gearRead = true
			unproved := 0
			for _, slot := range rep.Slots {
				if key, ok := instanceCounter(slot.GUID); ok {
					worn[key] = slot.Slot
				} else {
					gearRead = false
					unproved++
				}
				rows = append(rows, LeftoverRow{Character: name, Source: "worn", Item: slot.Item,
					GUID: slot.GUID, Slot: new(slot.Slot)})
			}
			if len(rep.Slots) == 0 {
				rows = append(rows, LeftoverRow{Character: name, Source: "note",
					Text: "the module's gear read reports no worn item"})
			}
			if unproved > 0 {
				rows = append(rows, LeftoverRow{Character: name, Source: "note",
					Text: fmt.Sprintf("the module's gear read names no instance GUID for %d worn slot(s), "+
						"so an instance it does not name is not reported absent", unproved)})
			}
		}
	}
	if o.Client != nil && strings.EqualFold(strings.TrimSpace(o.Self), name) {
		snap, ierr := o.Client.Inv(ctx)
		if ierr != nil {
			rows = append(rows, LeftoverRow{Character: name, Source: "note",
				Text: "the serve's inventory read failed: " + trimReason(ierr.Error())})
		} else if !snap.Known || snap.Stale {
			why := "inventory not known yet"
			if snap.Stale {
				why = "inventory is stale (" + strings.TrimSpace(snap.StaleReason) + ")"
			}
			rows = append(rows, LeftoverRow{Character: name, Source: "note",
				Text: "the serve's inventory is not a usable dump: " + why})
		} else {
			inv = &snap
			for _, it := range snap.Items {
				placed := it.Placed
				rows = append(rows, LeftoverRow{Character: name, Source: "inventory", Item: uint32(it.Entry),
					GUID: it.GUID, Container: it.Container, Slot: new(it.Slot), Count: it.Count,
					Placed: &placed, Unconfirmed: it.Unconfirmed})
			}
		}
	}
	if o.TB != nil && !strings.EqualFold(strings.TrimSpace(o.Self), name) {
		ids := journalItems(grants, pending)
		for start := 0; start < len(ids); start += 40 {
			end := start + 40
			if end > len(ids) {
				end = len(ids)
			}
			batch := ids[start:end]
			rep, ierr := o.TB.ItemScan(ctx, name, batch...)
			if ierr != nil {
				rows = append(rows, LeftoverRow{Character: name, Source: "note",
					Text: fmt.Sprintf("the carried counts of %d item id(s) cannot be read (.tb itemscan: %s)",
						len(batch), trimReason(ierr.Error()))})
				break
			}
			for _, res := range rep.Results {
				if !res.Exists || !res.HasInv {
					continue
				}
				rows = append(rows, LeftoverRow{Character: name, Source: "carried", Item: res.Item,
					Count: uint32(res.Inv)})
			}
		}
	}
	// Resolve each journal instance from the live reads, where they prove it.
	for i := range rows {
		if rows[i].Source != "journal" || rows[i].GUID == "" {
			continue
		}
		key, keyOK := instanceCounter(rows[i].GUID)
		if keyOK {
			if slot, ok := worn[key]; ok {
				rows[i].Live, rows[i].Slot = "worn", new(slot)
				continue
			}
		}
		if inv != nil {
			wornAt, foundBag, unknownAt := -1, false, false
			if keyOK {
				for _, it := range inv.Items {
					if k, ok := instanceCounter(it.GUID); !ok || k != key {
						continue
					}
					if slot, worn := wornSlot(it); worn {
						wornAt = slot
					} else if it.Placed {
						foundBag = true
					} else {
						// The dump holds the instance but cannot place it (an own move the server has not
						// confirmed): whether it is worn or in a bag is not known, and a bag would be a guess.
						unknownAt = true
					}
				}
			}
			switch {
			case wornAt >= 0:
				rows[i].Live, rows[i].Slot = "worn", new(wornAt)
			case foundBag:
				rows[i].Live = "bag"
			case unknownAt:
				rows[i].Live = "unknown"
			case gearRead:
				rows[i].Live = "absent"
			}
		}
	}
	return rows, nil
}

// legacyLeftoverJournals is the read-only half of the run start's adoption (adoptLegacyJournal): the older
// release's items-grants-<server>-*.json journals that hold records for this character. The character's own
// journal is what adoption writes into, so its prefix is never read here. A file that cannot be read is an error:
// its leftovers cannot be proved absent, and a listing must never read a failed read as "nothing left".
func legacyLeftoverJournals(dir, server, character string) ([]string, error) {
	entries, derr := os.ReadDir(dir)
	if derr != nil && !os.IsNotExist(derr) {
		return nil, fmt.Errorf("the state dir cannot be listed, so the older item grant journals cannot be ruled out: %w", derr)
	}
	prefix := "items-grants-" + safeName(server) + "-"
	var out []string
	for _, entry := range entries {
		if name := entry.Name(); !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		list, err := (&grantFile{path: path}).load()
		if err != nil {
			return nil, fmt.Errorf("an older item grant journal cannot be read, so its leftovers cannot be proved absent: %w", err)
		}
		for _, rec := range list {
			if strings.EqualFold(rec.Server, server) && strings.EqualFold(rec.Character, character) {
				out = append(out, path)
				break
			}
		}
	}
	return out, nil
}

// instanceCounter is an item instance's counter: the low 10 hex digits
// (ObjectGuid::GetCounter) as a number. It reads both forms the tree sees: the
// module's low-part text (tbcmd.ItemInstanceGUID: decimal, or hex with an
// optional 0x) and the serve's 32-hex GUID text. Two numbers that name the same
// counter name the same instance.
func instanceCounter(s string) (uint64, bool) {
	const counterMask = (uint64(1) << 40) - 1
	t := strings.TrimSpace(s)
	if t == "" {
		return 0, false
	}
	if len(t) <= 20 {
		digits := true
		for _, r := range t {
			if r < '0' || r > '9' {
				digits = false
				break
			}
		}
		if digits {
			n, err := strconv.ParseUint(t, 10, 64)
			if err != nil {
				return 0, false
			}
			return n & counterMask, true
		}
	}
	hex := strings.TrimPrefix(strings.TrimPrefix(t, "0x"), "0X")
	if hex == "" || len(hex) > 32 {
		return 0, false
	}
	for _, r := range hex {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return 0, false
		}
	}
	if len(hex) > 10 {
		hex = hex[len(hex)-10:]
	}
	n, err := strconv.ParseUint(hex, 16, 64)
	if err != nil {
		return 0, false
	}
	return n & counterMask, true
}

// journalItems is every item id the records name, sorted and without repeats.
func journalItems(grants, pending []ItemGrant) []uint32 {
	seen := map[uint32]bool{}
	var out []uint32
	add := func(item uint32) {
		if item != 0 && !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	for _, g := range grants {
		add(g.Item)
	}
	for _, p := range pending {
		add(p.Item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// LeftoverLine renders one row in the documented `leftover ...` form: one
// space-separated record, its free text percent-encoded so a space never splits
// a value.
func LeftoverLine(row LeftoverRow) string {
	parts := []string{"leftover", "character=" + leftField(row.Character), "source=" + leftField(row.Source)}
	add := func(key, value string) {
		if value != "" {
			parts = append(parts, key+"="+leftField(value))
		}
	}
	if row.Item != 0 {
		add("item", strconv.FormatUint(uint64(row.Item), 10))
	}
	add("guid", row.GUID)
	add("kind", row.Kind)
	if row.Slot != nil {
		add("slot", strconv.Itoa(*row.Slot))
	}
	if row.Source == "inventory" {
		add("container", strconv.Itoa(row.Container))
		if row.Placed != nil {
			add("placed", yesNo(*row.Placed))
		}
		add("count", strconv.FormatUint(uint64(row.Count), 10))
		add("unconfirmed", yesNo(row.Unconfirmed))
	}
	if row.Source == "journal" || row.Source == "pending" || row.Source == "player_gear" {
		if row.Source == "pending" {
			add("grant", strconv.FormatUint(row.Grant, 10))
		}
		if row.Units != 0 || row.Source != "player_gear" {
			add("units", strconv.Itoa(row.Units))
		}
		if row.Baseline != 0 || row.Source != "player_gear" {
			add("baseline", strconv.Itoa(row.Baseline))
		}
	}
	if row.Source == "carried" {
		add("inv", strconv.FormatUint(uint64(row.Count), 10))
	}
	add("trial", row.Trial)
	add("run", row.Run)
	add("live", row.Live)
	add("text", row.Text)
	return strings.Join(parts, " ")
}

// yesNo is the module grammar's boolean word.
func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// leftField percent-encodes the bytes a space-separated field cannot hold, the
// same way the module's reply grammar encodes a value.
func leftField(in string) string {
	if in == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range in {
		switch {
		case r == ' ':
			b.WriteString("%20")
		case r == '%':
			b.WriteString("%25")
		case r == '=':
			b.WriteString("%3D")
		case r == '|':
			b.WriteString("%7C")
		case r < 0x20:
			fmt.Fprintf(&b, "%%%02X", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// LeftoverNames is the character set a listing covers: the names the caller
// gave, or every bench character of the slots file, each in the spelling the
// slots file uses (that is the spelling of its record files). Names are
// deduplicated case-insensitively and sorted case-insensitively.
func LeftoverNames(sf *SlotsFile, server string, names []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		v := strings.TrimSpace(name)
		key := strings.ToLower(v)
		if v != "" && !seen[key] {
			seen[key] = true
			out = append(out, v)
		}
	}
	for _, name := range names {
		add(name)
	}
	if len(out) == 0 && sf != nil {
		for _, srv := range sf.Servers {
			if !strings.EqualFold(srv.Name, server) {
				continue
			}
			for _, slot := range srv.Slots {
				add(slot.Character)
				for _, other := range slot.OtherCharacters {
					add(other)
				}
			}
		}
		for key, ext := range sf.Forever {
			if !strings.EqualFold(key, server) {
				continue
			}
			add(ext.Player)
			for _, pool := range ext.BotPool {
				for _, name := range pool {
					add(name)
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	return out
}

// LeftoverDirExists is a small read-only check the command uses to say whether
// the state directory exists at all (an absent one is no records, not an error).
func LeftoverDirExists(dir string) bool {
	fi, err := os.Stat(dir)
	return err == nil && fi.IsDir()
}
