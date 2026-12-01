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
	"errors"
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

// leftoverGrantPaths is every grant journal of the character in the state dir, whatever its spelling. The journal
// is named after the character as its writer spelled it, and an emptied journal stays on disk as the adoption's
// marker, so an exact-name file with no records must not shadow a populated copy written under another spelling:
// every case-insensitive match is read (merged by record identity), and more than one is reported.
func leftoverGrantPaths(o LeftoverOptions, character string) ([]string, error) {
	dir := leftoverStateDir(o)
	want := "character-grants-" + safeName(o.Server) + "-" + safeName(character) + ".json"
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{filepath.Join(dir, want)}, nil
		}
		return nil, fmt.Errorf("the state dir cannot be listed, so the character's grant journal cannot be resolved: %w", err)
	}
	var out []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.EqualFold(entry.Name(), want) {
			out = append(out, filepath.Join(dir, entry.Name()))
		}
	}
	if len(out) == 0 {
		out = append(out, filepath.Join(dir, want))
	}
	sort.Strings(out)
	return out, nil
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
	// A run start's adoption of an older journal moves records from the older file into the character's own
	// journal (written first, removed from the older file last), and each file is named by the spelling its writer
	// used. One read can therefore see neither copy (the move between its two reads) and can miss a file the
	// adoption wrote under another spelling. Every pass resolves the character's journal again and reads both
	// namespaces; only two consecutive passes with the same records are listed, and a state that keeps changing is
	// refused instead of guessed.
	pass, err := readStableLeftovers(o, name)
	if err != nil {
		if errors.Is(err, ErrListingIncomplete) {
			return rows, fmt.Errorf("%s: %w", name, err)
		}
		return rows, fmt.Errorf("%s: item grants unreadable: %w", name, err)
	}
	grants, pending := pass.grants, pass.pending
	if len(pass.grantFiles) > 1 {
		rows = append(rows, LeftoverRow{Character: name, Source: "note",
			Text: "the character's grant journal exists under more than one spelling; every copy was read: " +
				strings.Join(pass.grantFiles, ", ")})
	}
	if len(pass.legacy) > 0 {
		rows = append(rows, LeftoverRow{Character: name, Source: "note",
			Text: "the bench records of this character are still in an older item grant journal the next run start moves: " +
				strings.Join(pass.legacy, ", ")})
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
	gearDisagreements := 0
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
					if it.Unconfirmed {
						// The tracker's own move is still awaiting the server's confirmation: its slot is the
						// predicted destination, not a server fact, so neither worn nor bag is proved.
						unknownAt = true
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
			case unknownAt:
				rows[i].Live = "unknown"
			case wornAt >= 0:
				if gearRead {
					// The worn-slot read names every worn instance and does not name this one, yet the serve's
					// inventory still places it in an equipment slot: the two reads disagree (the serve keeps an
					// old row after a server-side move), so neither worn nor bag is proved.
					rows[i].Live = "unknown"
					gearDisagreements++
				} else {
					rows[i].Live, rows[i].Slot = "worn", new(wornAt)
				}
			case foundBag:
				rows[i].Live = "bag"
			case gearRead:
				rows[i].Live = "absent"
			}
		}
	}
	if gearDisagreements > 0 {
		rows = append(rows, LeftoverRow{Character: name, Source: "note",
			Text: fmt.Sprintf("the module's worn-slot read and the serve's inventory disagree on %d instance(s) "+
				"in an equipment slot; their place is not reported", gearDisagreements)})
	}
	return rows, nil
}

// ErrListingIncomplete reports a listing the journals cannot prove: they kept changing while they were read, or
// two records of one item instance disagree. The rows it would print are not "what is left", so a caller must not
// clean from them.
var ErrListingIncomplete = errors.New("the item grant journals do not prove one stable listing")

// leftoverReads bounds one listing: two consecutive passes with the same records prove the journals were quiet
// long enough to list, and a state still changing on the third read is refused.
const leftoverReads = 3

// leftoverBetweenPasses is nil outside tests: it runs after a pass that was not yet proved stable, so a test can
// move a journal between the listing's reads.
var leftoverBetweenPasses func(pass int)

// leftoverAfterJournalRead is nil outside tests: it runs inside a pass right after a journal's one read and before
// the read's records are merged, so a test can move a give between a read and the read that would have to see it.
var leftoverAfterJournalRead func(path string)

// leftoverPass is one read of both journal namespaces, merged by record identity.
type leftoverPass struct {
	grants  []ItemGrant
	pending []ItemGrant
	// legacy names the older release's journals that hold records for the character.
	legacy []string
	// grantFiles names every spelling of the character's own journal that was read.
	grantFiles []string
}

// readStableLeftovers reads both namespaces until two consecutive passes see the same records, at most
// leftoverReads times. A pass that cannot be read is an error; journals still changing when the reads run out are
// ErrListingIncomplete, because a listing must never present a moving state as the leftovers.
func readStableLeftovers(o LeftoverOptions, name string) (leftoverPass, error) {
	var last leftoverPass
	prev := ""
	for pass := 1; pass <= leftoverReads; pass++ {
		got, err := readLeftoverPass(o, name)
		if err != nil {
			return got, err
		}
		key := leftoverStableKey(got)
		if pass > 1 && key == prev {
			return got, nil
		}
		last, prev = got, key
		if leftoverBetweenPasses != nil {
			leftoverBetweenPasses(pass)
		}
	}
	return last, fmt.Errorf("%w: they still changed after %d reads", ErrListingIncomplete, leftoverReads)
}

// readLeftoverPass resolves the character's journal path afresh (an adoption may have written it under another
// spelling), reads it together with every older journal that holds records for the character, and merges them: a
// record an adoption copied into both namespaces is one record (mergeLeftoverGrants), never two rows, and its
// different GUID spellings are one instance.
func readLeftoverPass(o LeftoverOptions, name string) (leftoverPass, error) {
	var out leftoverPass
	paths, err := leftoverGrantPaths(o, name)
	if err != nil {
		return out, err
	}
	out.grantFiles = paths
	for _, path := range paths {
		if err := addLeftoverGrants(&out, path, o.Server, name); err != nil {
			return out, err
		}
	}
	legacy, err := legacyLeftoverJournals(o, name)
	if err != nil {
		return out, err
	}
	for _, journal := range legacy {
		out.legacy = append(out.legacy, journal.path)
		if out.grants, err = mergeLeftoverGrants(out.grants, journal.grants); err != nil {
			return out, err
		}
		out.pending = appendUniqueLeftover(out.pending, journal.pending)
	}
	return out, nil
}

// addLeftoverGrants reads one journal file's records of the character into the
// pass from ONE read: the confirmed grants and the unresolved pending records
// come from the same snapshot, so a give that resolves while the listing reads
// can never be seen as neither (its pending record removed after the confirmed
// read, its confirmed records written after that read).
func addLeftoverGrants(out *leftoverPass, path, server, name string) error {
	file := &grantFile{path: path}
	got, wait, err := file.snapshotFor(server, name)
	if err != nil {
		return err
	}
	if leftoverAfterJournalRead != nil {
		leftoverAfterJournalRead(path)
	}
	if out.grants, err = mergeLeftoverGrants(out.grants, got); err != nil {
		return err
	}
	out.pending = appendUniqueLeftover(out.pending, wait)
	return nil
}

// appendUniqueLeftover appends the pending records the pass does not already hold; sameGrant names one by its
// grant id.
func appendUniqueLeftover(have, add []ItemGrant) []ItemGrant {
	for _, rec := range add {
		known := false
		for _, old := range have {
			if sameGrant(old, rec) {
				known = true
				break
			}
		}
		if !known {
			have = append(have, rec)
		}
	}
	return have
}

// leftoverInstance is one confirmed record's identity: the low 40 bits of its
// GUID (instanceCounter), the same identity the live matcher compares a journal
// record with an inventory instance by, so a decimal and a full hexadecimal
// spelling of one GUID are one identity. A GUID that names no counter keeps its
// lower-cased text and item id, so it is only equal to the same record.
type leftoverInstance struct {
	counter   uint64
	byCounter bool
	item      uint32
	guid      string
}

// leftoverInstanceOf is the identity of one confirmed record.
func leftoverInstanceOf(rec ItemGrant) leftoverInstance {
	if counter, ok := instanceCounter(rec.GUID); ok {
		return leftoverInstance{counter: counter, byCounter: true}
	}
	return leftoverInstance{item: rec.Item, guid: strings.ToLower(strings.TrimSpace(rec.GUID))}
}

// sameLeftoverInstance reports whether two confirmed records name one instance.
func sameLeftoverInstance(a, b leftoverInstance) bool {
	if a.byCounter || b.byCounter {
		return a.byCounter && b.byCounter && a.counter == b.counter
	}
	return a.item == b.item && a.guid == b.guid
}

// mergeLeftoverGrants appends the confirmed grants the pass does not already
// hold, one row per instance: a record whose GUID is another spelling of an
// instance already held is that instance, never a second grant. Records of one
// instance that disagree on the item id, the units or the baseline cannot be
// told what the clear would delete; a copy that carries a different restoration
// state would hide what the teardown must undo, and two non-empty but different
// trials or runs cannot be told which run left it, so either disagreement
// refuses the pass as incomplete. A missing trial or run (a legacy record) takes
// the present attribution.
func mergeLeftoverGrants(have, add []ItemGrant) ([]ItemGrant, error) {
	for _, rec := range add {
		key := leftoverInstanceOf(rec)
		known := false
		for i := range have {
			old := have[i]
			if !sameLeftoverInstance(leftoverInstanceOf(old), key) {
				continue
			}
			known = true
			if old.Item != rec.Item || old.Units != rec.Units || old.Baseline != rec.Baseline {
				return have, fmt.Errorf("%w: instance %s is recorded as item %d (%d unit(s), baseline %d) and item %d (%d unit(s), baseline %d)",
					ErrListingIncomplete, rec.GUID, old.Item, old.Units, old.Baseline, rec.Item, rec.Units, rec.Baseline)
			}
			if !sameRestoreState(old, rec) {
				return have, fmt.Errorf("%w: instance %s is recorded with different restoration state (worn %t/%t, equip slot %d/%d, equip pending %t/%t, displaced %q/%q, displaced offhand %q/%q, seq %d/%d, grant %d/%d, pending ref %d/%d)",
					ErrListingIncomplete, rec.GUID, old.Worn, rec.Worn, old.EquipSlot, rec.EquipSlot,
					old.EquipPending, rec.EquipPending, old.Displaced, rec.Displaced, old.DisplacedOffhand,
					rec.DisplacedOffhand, old.Seq, rec.Seq, old.Grant, rec.Grant, old.PendingRef, rec.PendingRef)
			}
			if old.Trial != "" && rec.Trial != "" && old.Trial != rec.Trial {
				return have, fmt.Errorf("%w: instance %s is attributed to trial %q and %q",
					ErrListingIncomplete, rec.GUID, old.Trial, rec.Trial)
			}
			if old.Run != "" && rec.Run != "" && old.Run != rec.Run {
				return have, fmt.Errorf("%w: instance %s is attributed to run %q and %q",
					ErrListingIncomplete, rec.GUID, old.Run, rec.Run)
			}
			if old.Trial == "" {
				have[i].Trial = rec.Trial
			}
			if old.Run == "" {
				have[i].Run = rec.Run
			}
			break
		}
		if !known {
			have = append(have, rec)
		}
	}
	return have, nil
}

// leftoverStableKey is a pass's record set in an order-independent form: equal keys mean the two passes saw the
// same instances, field for field, whatever GUID spelling each journal used. A confirmed record is keyed by the
// instance identity the merge and the live matcher use, not by the GUID text. Each free-text field is quoted, so a
// separator inside a trial or a run cannot make two different record sets compare equal. The restoration state is
// part of the key: the merge refuses two copies that disagree on it, so a pass that changed it between reads is not
// a quiet pass either.
func leftoverStableKey(p leftoverPass) string {
	keys := make([]string, 0, len(p.grants)+len(p.pending))
	for _, g := range p.grants {
		inst := leftoverInstanceOf(g)
		id := "counter=" + strconv.FormatUint(inst.counter, 10)
		if !inst.byCounter {
			id = "item=" + strconv.FormatUint(uint64(inst.item), 10) + "|guid=" + strconv.Quote(inst.guid)
		}
		keys = append(keys, "g|"+id+"|"+strconv.FormatUint(uint64(g.Item), 10)+"|"+strconv.Itoa(g.Units)+
			"|"+strconv.Itoa(g.Baseline)+"|"+strconv.Quote(g.Trial)+"|"+strconv.Quote(g.Run)+
			"|"+strconv.FormatBool(g.Worn)+"|"+strconv.Itoa(g.EquipSlot)+"|"+strconv.FormatBool(g.EquipPending)+
			"|"+strconv.Quote(g.Displaced)+"|"+strconv.Quote(g.DisplacedOffhand)+
			"|"+strconv.FormatUint(g.Seq, 10)+"|"+strconv.FormatUint(g.Grant, 10)+
			"|"+strconv.FormatUint(g.PendingRef, 10))
	}
	for _, q := range p.pending {
		keys = append(keys, "p|"+strconv.FormatUint(q.Grant, 10)+"|"+strconv.FormatUint(uint64(q.Item), 10)+
			"|"+strconv.Itoa(q.Units)+"|"+strconv.Itoa(q.Baseline)+"|"+strconv.Quote(q.Trial)+"|"+strconv.Quote(q.Run))
	}
	sort.Strings(keys)
	return strings.Join(keys, "\n")
}

// legacyLeftoverJournal is one older release's journal that holds records for the character, with the records one
// read of it named: discovery and the merge see the same snapshot, so an adoption that moves a record between two
// reads of the file cannot leave both copies out of the pass.
type legacyLeftoverJournal struct {
	path    string
	grants  []ItemGrant
	pending []ItemGrant
}

// legacyLeftoverJournals is the read-only half of the run start's adoption (adoptLegacyJournal): the older
// release's items-grants-<server>-*.json journals that hold records for this character. The character's own
// journal is what adoption writes into, so its prefix is never read here. Each candidate is read ONCE and its
// confirmed and unresolved pending records are returned with its path, so a file discovery names cannot lose the
// records a second read no longer finds. A file that cannot be read is an error: its leftovers cannot be proved
// absent, and a listing must never read a failed read as "nothing left".
func legacyLeftoverJournals(o LeftoverOptions, character string) ([]legacyLeftoverJournal, error) {
	dir := leftoverStateDir(o)
	entries, derr := os.ReadDir(dir)
	if derr != nil && !os.IsNotExist(derr) {
		return nil, fmt.Errorf("the state dir cannot be listed, so the older item grant journals cannot be ruled out: %w", derr)
	}
	// The server is compared case-insensitively in the records and by the callers, and a config may spell it another
	// way than the older release that wrote the file name; the prefix is matched the same way, or a case-sensitive
	// filesystem would silently skip the only journal that holds this character's records.
	prefix := strings.ToLower("items-grants-" + safeName(o.Server) + "-")
	var out []legacyLeftoverJournal
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(strings.ToLower(name), prefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		grants, pending, err := (&grantFile{path: path}).snapshotFor(o.Server, character)
		if err != nil {
			return nil, fmt.Errorf("an older item grant journal cannot be read, so its leftovers cannot be proved absent: %w", err)
		}
		if leftoverAfterJournalRead != nil {
			leftoverAfterJournalRead(path)
		}
		if len(grants) == 0 && len(pending) == 0 {
			continue
		}
		out = append(out, legacyLeftoverJournal{path: path, grants: grants, pending: pending})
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
