package live

// items.go: the items a trial gives a hire are taken back again.
//
// The rule (Forever #278): the bench deletes ONLY item instances the module's
// own answer says its give created, and only on the character it went to.
// Never by entry, never by a count another player's copy could satisfy, never
// a copy that appears between two reads. The proof is a grant record, a file
// under the state dir so it survives a killed run: one line per instance the
// answer named, holding the item's id, the instance the module names, the
// units the give sent, the carried count just before it, and the character.
//
// A give is recorded at grant time, from the give's own answer: setup sends
// `.tb additem` and the module answers its own line
// `TortoiseBots: <character> now has <count> of item <id>. created=<low
// part>[;<low part>...]`, naming every item instance that very give created on
// that character (and its refused "the item was not stored" line names none).
// Those instances, and only those, are recorded. Before the send, a pending
// record (trial, character, item, the units about to be granted) is written;
// the answer then replaces it, in one write, with the grants it proved. A give
// whose answer is lost, or a process that dies after the send, leaves the
// pending record behind: the next run sends no give to that character and says
// why, because the copies that give may have created cannot be named. A
// pending record whose item the character no longer carries has nothing left
// to name or remove, so the clear retires it; one whose item is still carried
// stays and is reported. Inventory differences are never evidence: a copy that
// appears between two reads may have been looted, mailed or traded in, and a
// read cannot say what created it. A give whose answer names no created
// instance records nothing and is reported: those copies are never the
// trial's to delete.
//
// `.tb itemscan` names the carried count (inv=), never the instances, so the
// carried count is what makes the cleanup provable: a give is made only when
// the character carries none of the item (itemscan inv= 0), and the clear
// acts only while the count is exactly what the give put there. A lower count
// means the hire used units, a higher one that a loot or a mail added units:
// neither can be told apart from a whole stack (three used and one looted
// reads the same), so any other count is left in place and reported. Each
// recorded instance is destroyed by its own GUID with `.tb removeitem
// <character> guid <instance>`, wherever it lies: an unequip would put a worn
// piece in the bags, where the bot's own item-push poll re-equips it, and a
// bag-only removal would then take nothing (Forever #302). Only units no
// recorded instance names (a merged stack, a loot after the give) are removed
// by item id with `.tb removeitem <character> <item id> <count>`, and only at
// a zero baseline while the count proves them the bench's. A module without
// the guid form falls back to the old unequip-then-remove path, and its
// teardown is reported unproven, never claimed. A count that changed, a
// refusal, or a read-back that cannot prove the count gone leaves the item in
// place and reports it: the clear never retries, never deletes another copy in
// its place, and never restores a budget. A recorded instance the character no
// longer holds (a count of 0) is retired: the copy is gone.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// ItemGrant is one item instance a trial gave a character: the GUID the
// server named for it, the item it is, who received it, and the number of
// units the bench itself granted. The count is never a number a later read
// showed: a loot or a mail can merge into the new stack between the give and
// any read. It is recorded when the reply names one created instance; a split
// give (several created GUIDs) records no count. A created stack that took
// part of the grant merged into an existing copy shows a different count, so
// the clear leaves it in place and reports it.
// The clear deletes the instance only while the server still shows exactly
// the recorded count, because a stack that grew or shrank since may hold
// units the bench never created.
type ItemGrant struct {
	Server    string `json:"server"`
	Character string `json:"character"`
	CharGUID  string `json:"char_guid,omitempty"`
	Trial     string `json:"trial,omitempty"`
	// Repeat is the repeat index the trial was running: with Trial it says
	// which run sent a give, alongside the grant id that identifies it.
	Repeat int `json:"repeat,omitempty"`
	// Run names the run (one runner's one trial) that wrote this record. It
	// is what the teardown's settleItem matches, so it never retires another
	// run's record; a record with no run stamp is an earlier run's.
	Run  string `json:"run,omitempty"`
	Item uint32 `json:"item"`
	GUID string `json:"guid"`
	// Units is the number of units the bench itself sent in this give; it is
	// the same on every instance record of that one give. Baseline is the
	// count the character carried just before the give: a give is only made
	// when that is 0, so every copy of the item on the character afterwards is
	// one this give created. A legacy record (Units 0) proves nothing and is
	// never acted on.
	Units    int    `json:"units,omitempty"`
	Baseline int    `json:"baseline,omitempty"`
	Grant    uint64 `json:"grant,omitempty"`
	// PendingRef is the Grant id of the pending record this grant resolved:
	// while the pending record is still in the file, its ref proves it was
	// answered and must not block a later give. A pending record itself
	// carries Pending and no GUID: it says a give was sent and its answer
	// was never recorded, so no copy may be deleted on its word.
	PendingRef uint64 `json:"pending_ref,omitempty"`
	Pending    bool   `json:"pending,omitempty"`
	// Worn is set when this give's own instance was put on the character
	// (by the give itself or by `.tb equip guid`); the teardown takes it off
	// by this GUID. Displaced is the instance of the piece the bench's copy
	// pushed into the bags (the hire's own), re-equipped at the teardown;
	// DisplacedOffhand is a second piece a two-hander released. EquipSlot is
	// the equipment slot the bench's copy went into, stored one above the
	// slot number so 0 means "not recorded" (the head slot is 0).
	Worn             bool   `json:"worn,omitempty"`
	Displaced        string `json:"displaced,omitempty"`
	DisplacedOffhand string `json:"displaced_offhand,omitempty"`
	EquipSlot        int    `json:"equip_slot,omitempty"`
	// Seq is the order of the kit move that put this instance on: a repeat
	// each provisions again over the copy the repeat before had just worn,
	// so the teardown must undo the largest Seq first and the smallest last.
	Seq uint64 `json:"seq,omitempty"`
	// EquipPending marks a `.tb equip guid` the bench sent whose answer was
	// never applied. Worn, EquipSlot and the displaced pieces are the gear
	// read taken just BEFORE the send, so the teardown can still restore the
	// hire's own piece when the answer was lost; the teardown resolves it
	// from a fresh `.tb gear show` first.
	EquipPending bool `json:"equip_pending,omitempty"`
	// GearBefore is the worn gear read just before the give (slot number ->
	// instance GUID). It is the fallback the restore uses when the read AFTER
	// the give was lost, or when the process died before the teardown ran: the
	// copy is found on a fresh gear read and the piece it pushed out is named
	// here, so no crash can strand a character's own item in the bags.
	GearBefore map[string]string `json:"gear_before,omitempty"`
}

// sameGrant reports whether two records are the same stored grant. A pending
// record has no GUID: its Grant id is its identity.
func sameGrant(a, b ItemGrant) bool {
	if a.Pending || b.Pending {
		return a.Pending && b.Pending && a.Grant != 0 && a.Grant == b.Grant &&
			strings.EqualFold(a.Server, b.Server) && strings.EqualFold(a.Character, b.Character)
	}
	return strings.EqualFold(a.Server, b.Server) && strings.EqualFold(a.Character, b.Character) &&
		a.Item == b.Item && strings.EqualFold(a.GUID, b.GUID)
}

// sameRestoreState reports whether two stored copies of one instance carry the
// same restoration state: every field restoreKitWear reads to undo the kit move
// (worn, slot, displaced pieces, pending equip, undo order) plus the pending
// grant the clear counts the give by. Adoption keeps one copy, so a difference
// here must be a conflict; folding it away would leave the character's own gear
// displaced or let the clear delete units the bench never gave.
func sameRestoreState(a, b ItemGrant) bool {
	return a.Worn == b.Worn && a.EquipSlot == b.EquipSlot && a.EquipPending == b.EquipPending &&
		a.Displaced == b.Displaced && a.DisplacedOffhand == b.DisplacedOffhand &&
		a.Seq == b.Seq && a.Grant == b.Grant && a.PendingRef == b.PendingRef &&
		gearBeforeKey(a.GearBefore) == gearBeforeKey(b.GearBefore)
}

// gearBeforeKey is one record's pre-give worn gear in a stable form, for the
// journal's adoption comparison (a map is not comparable and Go's JSON map
// order is not the file's).
func gearBeforeKey(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for slot := range m {
		keys = append(keys, slot)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, slot := range keys {
		b.WriteString(slot)
		b.WriteByte('=')
		b.WriteString(canonGUID(m[slot]))
		b.WriteByte(';')
	}
	return b.String()
}

// gearBeforeAt names the pre-give instance of one slot ("" when absent).
func gearBeforeAt(m map[string]string, slot int) string {
	return canonGUID(m[strconv.Itoa(slot)])
}

// gearBeforeOf renders the worn slots read before a give for the journal.
func gearBeforeOf(slots map[int]tbcmd.GearSlot) map[string]string {
	if len(slots) == 0 {
		return nil
	}
	out := make(map[string]string, len(slots))
	for slot, s := range slots {
		if guid := canonGUID(s.GUID); guid != "" {
			out[strconv.Itoa(slot)] = guid
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// grantFile is the item grants of one player's trials on one server.
type grantFile struct {
	path string
	mu   sync.Mutex
	mem  []ItemGrant // used when path is empty
	// live holds the grants this process confirmed from the server's own
	// answer whose write to the file failed. The copies are on the hire and
	// their GUIDs are known, so the teardown must still be able to delete
	// exactly them; the file is retried by the next clean write.
	live []ItemGrant
	// unproven is set when an older release's journal could not be read or
	// its records could not be moved into this one: the records may still be
	// there, so this journal cannot prove that an earlier run left nothing.
	// Every read and write fails closed until a human resolves it.
	unproven error
}

// journalProbe marks the record the write check stores and reads back. It is
// never a real grant: load drops it, so a crash between the probe's write and
// its removal leaves nothing a clear would act on.
const journalProbe = "bench-journal-probe"

// probeGrant is the record the write check writes: a valid record under the
// probe's own server and character, with the lowest GUID.
var probeGrant = ItemGrant{Server: journalProbe, Character: journalProbe, Item: 1,
	GUID: "00000000000000000000000000000001"}

// isProbe reports whether a record is the write check's own.
func isProbe(rec ItemGrant) bool {
	return strings.EqualFold(rec.Server, journalProbe) && strings.EqualFold(rec.Character, journalProbe)
}

var grantMu sync.Mutex // one process, one file: serialise read-modify-write

var grantSeq atomic.Uint64

// nextGrant is a serial unique in the process: two grants of the same item
// never share an identity beyond their own GUIDs.
func nextGrant() uint64 {
	return uint64(time.Now().UnixNano())<<8 | (grantSeq.Add(1) & 0xff)
}

var runSeq atomic.Uint64

// newRunID names one run: the wall clock at its start and a process counter,
// so two runs never share a stamp (a later process's clock has moved on). A
// grant record carries it, and only its own run may settle it.
func newRunID() string {
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), runSeq.Add(1))
}

// safeName is one path component of a journal's name: a name the state dir
// cannot hold as a file name is folded to underscores.
func safeName(in string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == 0 || r == ':' {
			return '_'
		}
		return r
	}, in)
}

// GrantPathFor is the item grant journal of one bench character on one
// server: <state dir>/character-grants-<server>-<character>.json, beside the
// arena locks. The key is the CHARACTER the items are on, not the slot player
// running the trial: a pool bot is shared by every slot player of the server,
// so its records must be visible to any of their next run starts (items.go).
// The server is in the name: the same character name on two servers must not
// share grants. The prefix differs from the older release's
// items-grants-<server>-<key>.json on purpose: no file that older release
// wrote can be mistaken for a character's own journal, so an emptied one is
// never read as "already migrated" (adoptLegacyJournal).
func GrantPathFor(server, character string) string {
	return filepath.Join(ArenaStateDir(), "character-grants-"+safeName(server)+"-"+safeName(character)+".json")
}

// grantHasKitMove reports whether a grant record carries a kit move the teardown
// must undo: its copy was worn, it displaced a piece (or an off-hand), or its
// pre-give worn slots are the only evidence of what it displaced.
func grantHasKitMove(g ItemGrant) bool {
	return g.Worn || strings.TrimSpace(g.Displaced) != "" || strings.TrimSpace(g.DisplacedOffhand) != "" ||
		len(g.GearBefore) > 0
}

// load reads the grant file. A missing file is no grants; an unreadable file,
// or one that is not a valid list of grants, is an error, never an empty
// list: an empty list would read as "nothing was ever given" and a clear
// could not report the copies it leaves behind.
func (g *grantFile) load() ([]ItemGrant, error) {
	if g.unproven != nil {
		return nil, g.unproven
	}
	if g.path == "" {
		return append([]ItemGrant(nil), g.mem...), nil
	}
	raw, err := os.ReadFile(g.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("%s: %w", g.path, err)
	}
	var rawList []ItemGrant
	if err := json.Unmarshal(raw, &rawList); err != nil {
		return nil, fmt.Errorf("%s: %w", g.path, err)
	}
	out := make([]ItemGrant, 0, len(rawList))
	for i, rec := range rawList {
		if isProbe(rec) {
			// The write check's own record, left by a crash between its write
			// and its removal: no grant, nothing to clear.
			continue
		}
		if rec.Item == 0 || strings.TrimSpace(rec.Server) == "" || strings.TrimSpace(rec.Character) == "" {
			return nil, fmt.Errorf("%s: record %d names no server, character or item", g.path, i+1)
		}
		if rec.Baseline < 0 {
			// A baseline is the carried count read before a give; a negative
			// count names no state a character can have, so no unit above it
			// can be proved the bench's.
			return nil, fmt.Errorf("%s: record %d names a negative baseline", g.path, i+1)
		}
		if rec.Pending {
			if rec.Grant == 0 || strings.TrimSpace(rec.GUID) != "" {
				return nil, fmt.Errorf("%s: record %d is a pending grant without its grant id or with an item guid", g.path, i+1)
			}
			out = append(out, rec)
			continue
		}
		// A record that names no instance but carries a kit move (the copy
		// worn, or the pieces it displaced or would displace) is kept: the
		// restore reports it as a kit copy it cannot prove off instead of the
		// whole journal failing to load and hiding every other record. A
		// record with neither an instance nor kit state is corrupt: nothing
		// it names could ever be acted on or proved.
		//
		// Validation only: the record keeps the form the give's answer named
		// (the module's counter), so a read followed by a write leaves the
		// file byte for byte as it was.
		if _, err := tbcmd.ItemInstanceGUID(rec.GUID); err != nil {
			if !grantHasKitMove(rec) {
				return nil, fmt.Errorf("%s: record %d: %w", g.path, i+1, err)
			}
		}
		out = append(out, rec)
	}
	return out, nil
}

func (g *grantFile) store(list []ItemGrant) error {
	if g.path == "" {
		g.mem = append([]ItemGrant(nil), list...)
		return nil
	}
	// An emptied journal stays as an empty list instead of being removed: the
	// file's existence is what says this key's older-release journal was
	// adopted, and a copy an older file failed to drop must never be imported
	// a second time (adoptLegacyJournal).
	if err := os.MkdirAll(filepath.Dir(g.path), 0o755); err != nil {
		return err
	}
	raw, _ := json.Marshal(list)
	tmp := g.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, g.path)
}

// writable proves the journal can take a record before anything is given: a
// state dir that cannot be made, an unreadable journal, or a file that cannot
// be replaced stops the trial with nothing created. A give the server applies
// is only the trial's to take back when its GUIDs were recorded, so no give
// may happen without a durable place to put them.
//
// The rule (Forever #278): the check writes a probe record and reads it back,
// so a directory that cannot be written does not go unnoticed until after the
// server had mutated the inventory. The probe is stored through the same
// temporary file and rename add() uses, read back from the file, and then
// removed again; an empty journal counts as written only after that round
// trip.
func (g *grantFile) writable() error {
	if g.path == "" {
		return nil // in memory: the grant lives as long as this process
	}
	grantMu.Lock()
	defer grantMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	list, err := g.load()
	if err != nil {
		return err
	}
	withProbe := append(append([]ItemGrant(nil), list...), probeGrant)
	if err := g.store(withProbe); err != nil {
		return err
	}
	raw, rerr := os.ReadFile(g.path)
	if rerr != nil {
		_ = g.store(list)
		return fmt.Errorf("%s: the write check's record cannot be read back: %w", g.path, rerr)
	}
	var back []ItemGrant
	if uerr := json.Unmarshal(raw, &back); uerr != nil {
		_ = g.store(list)
		return fmt.Errorf("%s: the write check's record cannot be read back: %w", g.path, uerr)
	}
	found := false
	for _, rec := range back {
		if isProbe(rec) && strings.EqualFold(rec.GUID, probeGrant.GUID) {
			found = true
			break
		}
	}
	if !found {
		_ = g.store(list)
		return fmt.Errorf("%s: the write check's record did not survive the write", g.path)
	}
	if err := g.store(list); err != nil {
		return fmt.Errorf("%s: the write check's record cannot be removed again: %w", g.path, err)
	}
	return nil
}

// add records grants in one write; a record already stored (same server,
// character, item and GUID, or the same pending grant id) is not written
// twice. A real grant that does not name its server, character, item and the
// instance's own id is refused here, and so is a pending record without its grant
// id or with an item GUID: the file must never hold a record its own loader
// rejects.
func (g *grantFile) add(grants []ItemGrant) error {
	if len(grants) == 0 {
		return nil
	}
	if err := validateGrants(grants); err != nil {
		return err
	}
	grantMu.Lock()
	defer grantMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	list, err := g.load()
	if err != nil {
		return err
	}
	var added []ItemGrant
	for _, n := range grants {
		known := false
		for _, have := range list {
			if sameGrant(have, n) {
				known = true
				break
			}
		}
		if !known {
			list = append(list, n)
			added = append(added, n)
		}
	}
	if err := g.store(list); err != nil {
		// The server created these instances and named them; the copy of the
		// records in memory is still exact, so the teardown can delete those
		// GUIDs even though the file cannot hold them now.
		for _, n := range added {
			known := false
			for _, have := range g.live {
				if sameGrant(have, n) {
					known = true
					break
				}
			}
			if !known {
				g.live = append(g.live, n)
			}
		}
		return err
	}
	return nil
}

// validateGrants refuses a record the loader would reject: a real grant needs
// its server, character, item and 32-hex GUID; a pending record needs its
// grant id and no GUID.
func validateGrants(grants []ItemGrant) error {
	for i, n := range grants {
		if strings.TrimSpace(n.Server) == "" || strings.TrimSpace(n.Character) == "" || n.Item == 0 {
			return fmt.Errorf("grant %d names no server, character or item", i+1)
		}
		if n.Pending {
			if n.Grant == 0 || strings.TrimSpace(n.GUID) != "" {
				return fmt.Errorf("pending grant %d needs its grant id and no item guid", i+1)
			}
			continue
		}
		if _, err := tbcmd.ItemInstanceGUID(n.GUID); err != nil {
			return fmt.Errorf("grant %d: %w", i+1, err)
		}
	}
	return nil
}

// resolvedRefs is the set of pending grant ids this journal already answered:
// every real grant carries the id of the pending record its give replaced.
// The file's grants and the ones this process confirmed but could not write
// both count, so a journal whose final write failed does not block the clear
// that follows.
func (g *grantFile) resolvedRefs(list []ItemGrant) map[uint64]bool {
	refs := map[uint64]bool{}
	mark := func(rec ItemGrant) {
		if !rec.Pending && rec.PendingRef != 0 {
			refs[rec.PendingRef] = true
		}
	}
	for _, rec := range list {
		mark(rec)
	}
	for _, rec := range g.live {
		mark(rec)
	}
	return refs
}

// pendingFor lists the unresolved pending grants of one character on one
// server: records whose give was sent and whose answer was never recorded.
// Those bags hold copies no grant names, so no give may go there again before
// a human resolves the record.
func (g *grantFile) pendingFor(server, character string) ([]ItemGrant, error) {
	_, pending, err := g.snapshotFor(server, character)
	return pending, err
}

// beginPending writes the record of a give BEFORE `.tb additem` is sent: the
// trial, character, item and the count the bench is about to grant, under a
// grant id the reply's own records carry back. A give whose answer is lost or
// whose process dies leaves it behind, so the next run finds an unresolved
// pending record instead of an inventory it cannot account for.
func (g *grantFile) beginPending(rec ItemGrant) error {
	rec.Pending = true
	rec.GUID = ""
	if rec.Grant == 0 {
		return fmt.Errorf("a pending grant record needs its grant id")
	}
	return g.add([]ItemGrant{rec})
}

// adopt moves older-journal records into this journal in one write. A record
// of an instance already stored is not written twice, under the same identity
// the leftovers listing merges by (a pending record by its grant id, a
// confirmed one by its GUID's counter), and a missing trial or run takes the
// present attribution of the other copy, so the move does not erase what the
// listing would report. A record that disagrees with the stored one on the
// item id, the units, the baseline, a non-empty trial or run, or the kit's
// restoration state (sameRestoreState) is not adopted: it is returned and
// nothing is written, so both journals keep every record and the caller can
// fail the reading closed instead of hiding the conflict.
func (g *grantFile) adopt(records []ItemGrant) (conflicts []ItemGrant, err error) {
	if len(records) == 0 {
		return nil, nil
	}
	if err := validateGrants(records); err != nil {
		return nil, err
	}
	grantMu.Lock()
	defer grantMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	list, err := g.load()
	if err != nil {
		return nil, err
	}
	changed := false
	for _, rec := range records {
		known := false
		for i := range list {
			have := list[i]
			if rec.Pending || have.Pending {
				if sameGrant(have, rec) {
					known = true
					break
				}
				continue
			}
			if !strings.EqualFold(have.Server, rec.Server) || !strings.EqualFold(have.Character, rec.Character) ||
				!sameLeftoverInstance(leftoverInstanceOf(have), leftoverInstanceOf(rec)) {
				continue
			}
			known = true
			if have.Item != rec.Item || have.Units != rec.Units || have.Baseline != rec.Baseline ||
				(have.Trial != "" && rec.Trial != "" && have.Trial != rec.Trial) ||
				(have.Run != "" && rec.Run != "" && have.Run != rec.Run) ||
				!sameRestoreState(have, rec) {
				conflicts = append(conflicts, rec)
				break
			}
			if list[i].Trial == "" && rec.Trial != "" {
				list[i].Trial = rec.Trial
				changed = true
			}
			if list[i].Run == "" && rec.Run != "" {
				list[i].Run = rec.Run
				changed = true
			}
			break
		}
		if !known {
			list = append(list, rec)
			changed = true
		}
	}
	if len(conflicts) > 0 {
		// Nothing is written: the older journals keep every record, this journal is not created from a
		// conflicting state, and the caller fails its reads closed. The leftovers listing reports the conflict.
		return conflicts, nil
	}
	if changed {
		if err := g.store(list); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// resolvePending replaces one pending record with the grants the give's own
// answer and the post-give scan proved, in ONE write: a crash leaves either
// the pending record (nothing clearable) or the grants (all clearable), never
// both and never neither. The grants carry the pending record's id, so a
// pending record still in the file after a failed write is known answered.
func (g *grantFile) resolvePending(pending ItemGrant, grants []ItemGrant) error {
	if !pending.Pending || pending.Grant == 0 {
		return fmt.Errorf("resolvePending needs the pending record's grant id")
	}
	if len(grants) == 0 {
		return fmt.Errorf("resolvePending needs at least one grant")
	}
	for i := range grants {
		grants[i].PendingRef = pending.Grant
	}
	if err := validateGrants(grants); err != nil {
		return err
	}
	for i, n := range grants {
		if guid, err := tbcmd.ItemInstanceGUID(n.GUID); err == nil {
			grants[i].GUID = guid
		}
	}
	grantMu.Lock()
	defer grantMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	list, err := g.load()
	if err != nil {
		return err
	}
	kept := list[:0]
	for _, have := range list {
		if sameGrant(have, pending) {
			continue
		}
		kept = append(kept, have)
	}
	var added []ItemGrant
	for _, n := range grants {
		known := false
		for _, have := range kept {
			if sameGrant(have, n) {
				known = true
				break
			}
		}
		if !known {
			kept = append(kept, n)
			added = append(added, n)
		}
	}
	if err := g.store(kept); err != nil {
		// The server named these instances; their records stay in memory so
		// this run's teardown can still delete exactly them. The pending
		// record keeps its refs in them: pendingFor reads this list too.
		for _, n := range added {
			known := false
			for _, have := range g.live {
				if sameGrant(have, n) {
					known = true
					break
				}
			}
			if !known {
				g.live = append(g.live, n)
			}
		}
		return err
	}
	return nil
}

// dropPending removes one pending record after a give the module refused or
// one that created no instance of its own: nothing the bench could delete
// exists, so the record must not block the next give.
func (g *grantFile) dropPending(pending ItemGrant) error {
	if !pending.Pending || pending.Grant == 0 {
		return fmt.Errorf("dropPending needs the pending record's grant id")
	}
	grantMu.Lock()
	defer grantMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	list, err := g.load()
	if err != nil {
		return err
	}
	kept := list[:0]
	for _, have := range list {
		if sameGrant(have, pending) {
			continue
		}
		kept = append(kept, have)
	}
	return g.store(kept)
}

// retire removes the settled grants in one write. A record that changed since
// it was read is left in place. A pending record whose id one of the settled
// grants carries is removed with it: the give it marked is answered, and its
// copies are handled.
func (g *grantFile) retire(settled []ItemGrant) error {
	if len(settled) == 0 {
		return nil
	}
	refs := map[uint64]bool{}
	for _, s := range settled {
		if s.PendingRef != 0 {
			refs[s.PendingRef] = true
		}
	}
	grantMu.Lock()
	defer grantMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	list, err := g.load()
	if err != nil {
		return err
	}
	keep := list[:0]
	for _, have := range list {
		drop := false
		if have.Pending {
			drop = refs[have.Grant]
		} else {
			for _, s := range settled {
				if sameGrant(have, s) {
					drop = true
					break
				}
			}
		}
		if !drop {
			keep = append(keep, have)
		}
	}
	if err := g.store(keep); err != nil {
		return err
	}
	keepLive := g.live[:0]
	for _, have := range g.live {
		drop := false
		for _, s := range settled {
			if sameGrant(have, s) {
				drop = true
				break
			}
		}
		if !drop {
			keepLive = append(keepLive, have)
		}
	}
	g.live = keepLive
	return nil
}

// forCharacter lists one character's grants on one server, the file's and the
// ones this process confirmed but could not write. The clear must never read
// an unreadable file as "nothing to clear", so the error is returned, not
// swallowed.
func (g *grantFile) forCharacter(server, character string) ([]ItemGrant, error) {
	confirmed, _, err := g.snapshotFor(server, character)
	return confirmed, err
}

// snapshotFor lists one character's confirmed grants and its unresolved
// pending records from ONE read of the journal, the file's and the ones this
// process confirmed but could not write. Two reads would each be valid yet
// miss a give the server answered between them — the confirmed read before its
// records were written, the pending read after its pending record was removed
// — so a caller that compares record sets would see an occupied journal as an
// unchanged, empty one. The clear must never read an unreadable file as
// "nothing to clear", so the error is returned, not swallowed.
func (g *grantFile) snapshotFor(server, character string) (confirmed, pending []ItemGrant, err error) {
	grantMu.Lock()
	defer grantMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	list, err := g.load()
	if err != nil {
		return nil, nil, err
	}
	for _, rec := range g.live {
		known := false
		for _, have := range list {
			if sameGrant(have, rec) {
				known = true
				break
			}
		}
		if !known {
			list = append(list, rec)
		}
	}
	refs := g.resolvedRefs(list)
	for _, rec := range list {
		if !strings.EqualFold(rec.Server, server) || !strings.EqualFold(rec.Character, character) {
			continue
		}
		if rec.Pending {
			if !refs[rec.Grant] {
				pending = append(pending, rec)
			}
			continue
		}
		confirmed = append(confirmed, rec)
	}
	return confirmed, pending, nil
}

func (p *Provisioner) initFiles() {
	p.markOnce.Do(func() {
		p.grantLog = &grantFile{path: p.GrantPath}
		p.sessionLog = &sessionFile{path: p.SessionPath}
	})
}

// grants is this run's single journal: GrantPath, or memory when it is empty.
// Only a provisioner outside GrantPerCharacter mode reads it.
func (p *Provisioner) grants() *grantFile {
	p.initFiles()
	return p.grantLog
}

// grantsFor is the item-grant journal of one character. The bench's run is
// keyed by the character the items are on, never by the slot player: a pool
// bot is shared by every slot player of the server, so a crashed run's
// kit/pending records on it must be visible to the next player's run start
// instead of being adopted as that run's baseline (items.go, rule 3). A
// provisioner with GrantPath set keeps one file for every character (the
// tests' and a caller's pinned journal). An older release's journal is adopted
// the first time the character's is opened; when that fails the journal stays
// unproven and every read of it fails closed.
func (p *Provisioner) grantsFor(character string) *grantFile {
	if !p.GrantPerCharacter {
		return p.grants()
	}
	key := strings.ToLower(strings.TrimSpace(character))
	if key == "" {
		return p.grants()
	}
	p.grantMu.Lock()
	defer p.grantMu.Unlock()
	if p.grantLogs == nil {
		p.grantLogs = map[string]*grantFile{}
	}
	if g, ok := p.grantLogs[key]; ok {
		return g
	}
	g := &grantFile{path: GrantPathFor(p.Server, character)}
	if _, serr := os.Stat(g.path); os.IsNotExist(serr) {
		g.unproven = p.adoptLegacyJournal(character)
	}
	p.grantLogs[key] = g
	return g
}

// adoptLegacyJournal moves the records an older release wrote under the slot
// player's journal key into the character's own journal. Before the key became
// the character (a pool bot must be visible to every slot player of the
// server), a crashed run's records for a hire sat in the slot player's file;
// without the move, the hire's new journal reads empty and the leftovers are
// adopted as the next run's baseline. Every older file is read before any
// record is moved and the records move in one write, so the move is
// add-then-remove without a half-moved journal in between: a crash after the
// write leaves a duplicate (which the journal's own add dedups) instead of a
// lost record, and nothing is written when a file cannot be read. A record of
// one instance that the older journals report differently (item id, units,
// baseline or a non-empty trial or run) is not adopted: nothing is written,
// both journals keep every record, and the run start fails closed so the
// leftovers listing can report the disagreement. An older journal that cannot
// be read, whose records cannot be moved, or from which the moved records
// cannot be removed returns an error: its records may still be there, so the
// character's journal must fail closed instead of reading empty
// (grantFile.unproven). A copy left behind that way is never imported a
// second time: the character's journal keeps existing after it is emptied
// (store), and its name is not one the older release wrote. It only runs the
// first time the character's journal is opened.
func (p *Provisioner) adoptLegacyJournal(character string) error {
	target := filepath.Clean(GrantPathFor(p.Server, character))
	// Only the older release's namespace is read: the character's own journal
	// has a different prefix, so no legacy file is ever a target (GrantPathFor).
	// The state dir may deny listing while it still allows exact-name access,
	// and filepath.Glob would read that as "no older journals"; only a missing
	// directory is an empty set, any other listing error fails closed.
	entries, derr := os.ReadDir(ArenaStateDir())
	if derr != nil && !os.IsNotExist(derr) {
		return fmt.Errorf("the state dir cannot be listed, so the older item grant journals cannot be ruled out: %w", derr)
	}
	prefix := "items-grants-" + safeName(p.Server) + "-"
	var matches []string
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".json") {
			matches = append(matches, filepath.Join(ArenaStateDir(), name))
		}
	}
	type move struct {
		path string
		kept []ItemGrant
	}
	var moves []move
	var records []ItemGrant
	for _, path := range matches {
		src := &grantFile{path: path}
		list, lerr := src.load()
		if lerr != nil {
			p.migrationNote(character, path, "unreadable", lerr)
			return fmt.Errorf("an older item grant journal cannot be read, so its leftovers cannot be proved absent: %w", lerr)
		}
		var moved, kept []ItemGrant
		for _, rec := range list {
			if strings.EqualFold(rec.Server, p.Server) && strings.EqualFold(rec.Character, character) {
				moved = append(moved, rec)
				continue
			}
			kept = append(kept, rec)
		}
		if len(moved) == 0 {
			continue
		}
		moves = append(moves, move{path: path, kept: kept})
		records = append(records, moved...)
	}
	if len(records) == 0 {
		return nil
	}
	conflicts, aerr := (&grantFile{path: target}).adopt(records)
	if aerr != nil {
		for _, m := range moves {
			p.migrationNote(character, m.path, "not moved", aerr)
		}
		return fmt.Errorf("the records of an older item grant journal cannot be moved into %s: %w", target, aerr)
	}
	if len(conflicts) > 0 {
		// The same instance is reported differently by two older journals. Adopting one would misattribute the
		// item and hide the disagreement; both journals keep every record, the character's journal is not created,
		// and the run start refuses it until the leftovers listing's INCOMPLETE report is resolved.
		cerr := fmt.Errorf("the older item grant journals disagree about %d record(s) of %s; both journals keep every record", len(conflicts), character)
		for _, m := range moves {
			p.migrationNote(character, m.path, "not moved: a conflicting copy", cerr)
		}
		return cerr
	}
	var cleanup error
	for _, m := range moves {
		if serr := (&grantFile{path: m.path}).store(m.kept); serr != nil {
			p.migrationNote(character, m.path, "moved but not removed from the older journal", serr)
			if cleanup == nil {
				cleanup = fmt.Errorf("the records of an older item grant journal were moved but cannot be removed from it: %w", serr)
			}
		}
	}
	return cleanup
}

func (p *Provisioner) migrationNote(character, path, what string, err error) {
	if p.Ledger == nil {
		return
	}
	p.Ledger.Add(map[string]any{"kind": "journal_migration", "bot": character, "journal": path,
		"what": what, "error": errText(err)})
}

// retireGrants retires records from the journal each record names, one write
// per character's journal (grantsFor).
func (p *Provisioner) retireGrants(settled []ItemGrant) error {
	if len(settled) == 0 {
		return nil
	}
	byCharacter := map[string][]ItemGrant{}
	for _, rec := range settled {
		key := strings.ToLower(strings.TrimSpace(rec.Character))
		byCharacter[key] = append(byCharacter[key], rec)
	}
	for _, recs := range byCharacter {
		if err := p.grantsFor(recs[0].Character).retire(recs); err != nil {
			return err
		}
	}
	return nil
}

// markKit records the kit state of one give's own instance: whether it is
// worn, and the piece it displaced (bagged) when it was put on. slot is the
// equipment slot the copy went into, or -1 to keep the one already recorded.
// A record that cannot be written leaves the in-memory copy changed, which is
// what this run's teardown reads; the error is still returned so the caller
// can fail closed.
func (g *grantFile) markKit(server, character string, item uint32, guid string, worn bool, slot int, displaced, offhand string) error {
	if strings.TrimSpace(guid) == "" {
		return fmt.Errorf("the kit record needs the worn instance's GUID")
	}
	apply := func(rec *ItemGrant) bool {
		if !strings.EqualFold(rec.Server, server) || !strings.EqualFold(rec.Character, character) ||
			rec.Item != item || !strings.EqualFold(rec.GUID, guid) {
			return false
		}
		if worn && !rec.Worn {
			// A new move: its place in the undo order is now.
			rec.Seq = nextSeq()
		}
		rec.Worn = worn
		rec.EquipPending = false
		if slot >= 0 {
			rec.EquipSlot = slot + 1
		}
		rec.Displaced = displaced
		rec.DisplacedOffhand = offhand
		return true
	}
	return g.updateKit(server, character, item, guid, apply)
}

// markKitWorn records that a give put this instance on, keeping the restore
// record the give itself wrote: Displaced, DisplacedOffhand and Seq are what
// the teardown undoes, and a caller that only re-states the slot must never
// clear them (round 6: the kit's worn branch did, and the hire's own two-hander
// stayed in the bags).
func (g *grantFile) markKitWorn(server, character string, item uint32, guid string, slot int) error {
	if strings.TrimSpace(guid) == "" {
		return fmt.Errorf("the kit record needs the worn instance's GUID")
	}
	return g.updateKit(server, character, item, guid, func(rec *ItemGrant) bool {
		if !strings.EqualFold(rec.Server, server) || !strings.EqualFold(rec.Character, character) ||
			rec.Item != item || !strings.EqualFold(rec.GUID, guid) {
			return false
		}
		if !rec.Worn {
			rec.Seq = nextSeq()
		}
		rec.Worn = true
		rec.EquipPending = false
		if slot >= 0 {
			rec.EquipSlot = slot + 1
		}
		return true
	})
}

// clearGearBefore drops a record's pre-give worn slots once the restore has
// acted on them (or proved the give displaced nothing).
func (g *grantFile) clearGearBefore(server, character string, item uint32, guid string) error {
	return g.updateKit(server, character, item, guid, func(rec *ItemGrant) bool {
		if !strings.EqualFold(rec.Server, server) || !strings.EqualFold(rec.Character, character) ||
			rec.Item != item || !strings.EqualFold(rec.GUID, guid) {
			return false
		}
		rec.GearBefore = nil
		return true
	})
}

// giveWear is one give's worn-gear reads: the slots before it was sent and
// after it landed. A read that failed is not proof of nothing (beforeOK,
// afterOK false), and the caller says so rather than guessing.
type giveWear struct {
	before, after     map[int]tbcmd.GearSlot
	beforeOK, afterOK bool
}

// readGearForGive reads the worn slots around a give. An unreadable read is
// recorded on the ledger and returned as not ok: the caller must not treat it
// as "nothing moved".
func (p *Provisioner) readGearForGive(ctx context.Context, bot string) (map[int]tbcmd.GearSlot, bool) {
	if p.TB == nil {
		return nil, false
	}
	slots, err := p.gearSlots(ctx, bot)
	if err != nil {
		if p.Ledger != nil {
			p.Ledger.Add(map[string]any{"kind": "gear_unreadable", "bot": bot,
				"why": "the worn gear the give was to be measured against cannot be read: " + tbErrText(err, nil)})
		}
		return nil, false
	}
	return slots, true
}

// recordGiveWear records the piece a give's own auto-equip displaced. The
// before-read's instance in the slot the give's copy now wears is the
// original; a two-hander also releases the off-hand piece. The record is
// written BEFORE giveItem returns, so no later step can give into a bag whose
// displaced original the journal does not name. A give whose copy stayed in
// the bags displaced nothing.
func (p *Provisioner) recordGiveWear(ctx context.Context, bot string, item uint32, created []string,
	wear giveWear) error {
	if len(created) == 0 || !wear.afterOK {
		return nil
	}
	createdSet := map[string]bool{}
	for _, guid := range created {
		createdSet[canonGUID(guid)] = true
	}
	now := make(map[string]bool, len(wear.after))
	for _, s := range wear.after {
		if g := canonGUID(s.GUID); g != "" {
			now[g] = true
		}
	}
	for _, guid := range created {
		slot, worn := wornSlotByGUID(wear.after, guid)
		if !worn {
			continue
		}
		displaced, offhand := "", ""
		takeDisplaced := func(candidate tbcmd.GearSlot) bool {
			guid := canonGUID(candidate.GUID)
			if guid == "" || createdSet[guid] || now[guid] {
				return false
			}
			return true
		}
		if wear.beforeOK {
			if old, ok := wear.before[slot]; ok && takeDisplaced(old) {
				displaced = canonGUID(old.GUID)
			}
			if old, ok := wear.before[16]; ok && slot != 16 && takeDisplaced(old) {
				offhand = canonGUID(old.GUID)
			}
		}
		if displaced == "" && p.GearBefore != nil {
			// The before-read failed: the trial's own pre-trial snapshot still
			// names the piece that occupied this slot before the bench
			// touched anything, and it is the original when it is not worn
			// now.
			if old, ok := p.GearBefore[strings.ToLower(strings.TrimSpace(bot))][slot]; ok && takeDisplaced(old) {
				displaced = canonGUID(old.GUID)
			}
		}
		if displaced == "" && offhand == "" {
			continue
		}
		if merr := p.grantsFor(bot).markKit(p.Server, bot, item, guid, true, slot, displaced, offhand); merr != nil {
			return fmt.Errorf("item %d (instance %s): the piece it displaced (slot %d, instance %s) cannot be recorded for the teardown: %w",
				item, guid, slot, displaced, merr)
		}
		if p.Ledger != nil {
			p.Ledger.Add(map[string]any{"kind": "give_wear", "bot": bot, "item_id": item,
				"item_guid": guid, "slot": slot, "displaced": displaced, "displaced_offhand": offhand})
		}
	}
	return nil
}

// updateKit applies apply to every stored record of item/guid on character
// and stores the result; a file with no such record is an error.
func (g *grantFile) updateKit(server, character string, item uint32, guid string, apply func(*ItemGrant) bool) error {
	grantMu.Lock()
	defer grantMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	list, err := g.load()
	if err != nil {
		return err
	}
	found := false
	for i := range list {
		if apply(&list[i]) {
			found = true
		}
	}
	for i := range g.live {
		if apply(&g.live[i]) {
			found = true
		}
	}
	if !found {
		return fmt.Errorf("no grant of item %d instance %s on %s is recorded", item, guid, character)
	}
	return g.store(list)
}

// markKitRestored clears the restore record of a displaced piece after a
// fresh gear read proved that piece worn again. mainHand and offhand name the
// pieces the read proved; only those records are cleared, so a sibling piece
// whose own restore was not proved stays recorded for the next run (and for a
// human if it never is).
func (g *grantFile) markKitRestored(server, character string, item uint32, guid string, mainHand, offhand bool) error {
	if strings.TrimSpace(guid) == "" {
		return fmt.Errorf("the kit record needs the worn instance's GUID")
	}
	if !mainHand && !offhand {
		return fmt.Errorf("the kit restore names no displaced piece to clear")
	}
	return g.updateKit(server, character, item, guid, func(rec *ItemGrant) bool {
		if !strings.EqualFold(rec.Server, server) || !strings.EqualFold(rec.Character, character) ||
			rec.Item != item || !strings.EqualFold(rec.GUID, guid) {
			return false
		}
		if mainHand {
			rec.Displaced = ""
		}
		if offhand {
			rec.DisplacedOffhand = ""
		}
		return true
	})
}

// markKitPending records the intended `.tb equip guid` BEFORE it is sent: the
// fresh gear read's slot and displaced pieces, so a lost answer cannot lose
// the hire's own piece. The record is resolved from the answer, or by the
// teardown's fresh gear read (restoreKitWear).
func (g *grantFile) markKitPending(server, character string, item uint32, guid string, slot int, displaced, offhand string) error {
	if strings.TrimSpace(guid) == "" {
		return fmt.Errorf("the kit record needs the worn instance's GUID")
	}
	apply := func(rec *ItemGrant) bool {
		if !strings.EqualFold(rec.Server, server) || !strings.EqualFold(rec.Character, character) ||
			rec.Item != item || !strings.EqualFold(rec.GUID, guid) {
			return false
		}
		rec.Worn = true
		rec.EquipPending = true
		rec.EquipSlot = slot + 1
		rec.Displaced = displaced
		rec.DisplacedOffhand = offhand
		rec.Seq = nextSeq()
		return true
	}
	return g.updateKit(server, character, item, guid, apply)
}

// nextSeq orders kit moves across repeats and runs: the teardown undoes the
// largest first. It uses the same serial as the grant ids, so two processes
// on one journal still never compare equal.
func nextSeq() uint64 { return nextGrant() }

// grantedInstances lists this give's instances of item on character: the
// records this run, trial and repeat wrote. It is how the kit finds the copy
// its own give created when the answer's created= list is not on hand.
func (p *Provisioner) grantedInstances(character string, item uint32) []ItemGrant {
	grants, err := p.grantsFor(character).forCharacter(p.Server, character)
	if err != nil {
		return nil
	}
	run := p.runID()
	var out []ItemGrant
	for _, g := range grants {
		if g.Item == item && g.Run == run && g.Trial == p.Trial && g.Repeat == p.Repeat {
			out = append(out, g)
		}
	}
	return out
}

// setCharGUID remembers a hire's character GUID once the setup read it, so
// every grant of that character records the character beyond its name.
func (p *Provisioner) setCharGUID(name, guid string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	if p.CharGUIDs == nil {
		p.CharGUIDs = map[string]string{}
	}
	g := normGUIDOf(guid)
	p.CharGUIDs[strings.ToLower(name)] = g
	if g != "" && p.OnHireGUID != nil {
		p.OnHireGUID(name, g)
	}
}

func (p *Provisioner) charGUID(name string) string {
	return p.CharGUIDs[strings.ToLower(name)]
}

// itemCount reads the carried count of item on character: the count the
// server itself reads into `.tb itemscan`'s inv= (worn pieces and everything
// in the bags, never the bank). ok is false when the answer cannot be read or
// the server does not hold the item: no count then, so nothing may be given or
// deleted on that answer.
func (p *Provisioner) itemCount(ctx context.Context, character string, item uint32) (int, string, bool) {
	tctx, cancel := p.ctxOf(ctx)
	rep, err := p.TB.ItemScan(tctx, character, item)
	cancel()
	if err != nil {
		return 0, fmt.Sprintf("item %d: UNVERIFIED (itemscan %s: %v)", item, character, err), false
	}
	for _, r := range rep.Results {
		if r.Item != item {
			continue
		}
		if !r.Exists {
			return 0, fmt.Sprintf("item %d: UNVERIFIED (itemscan %s: the server holds no such item)", item, character), false
		}
		if !r.HasInv {
			return 0, fmt.Sprintf("item %d: UNVERIFIED (itemscan %s named no inv= count)", item, character), false
		}
		return r.Inv, "", true
	}
	return 0, fmt.Sprintf("item %d: UNVERIFIED (itemscan %s held no record for it)", item, character), false
}

// UnrecordedGrant is a give whose copies the bench cannot name: the module's
// answer carried no created= instance list, the answer was lost after the
// give was sent, or the record could not be written. The copy may be on the
// hire and no grant names its GUID, so ClearGiven can never prove it gone.
// That is not a trial-level problem: every later trial would give into bags
// the bench cannot certify, so the repeat stops AND the sweep stops.
type UnrecordedGrant struct {
	Item      uint32
	Character string
	Why       string
	Cause     error
}

func (e *UnrecordedGrant) Error() string {
	why := e.Why
	if why == "" {
		why = "no item instance was named or recorded"
	}
	return fmt.Sprintf("the give of item %d on %s cannot be recorded: %s; the copy may be on the hire and no grant names it, so no clear can prove it removed: the trial and the sweep stop", e.Item, e.Character, why)
}

// Unwrap returns the giveaway's own error.
func (e *UnrecordedGrant) Unwrap() error { return e.Cause }

// LeftoversNotCleared is a bench character whose bags still hold items a
// trial gave and the clear could not prove removed. The next trial on that
// character would start on bags the bench cannot account for, so the trial
// does not start and the sweep stops with the reason.
type LeftoversNotCleared struct {
	Character string
	Why       string
}

func (e *LeftoversNotCleared) Error() string {
	return "the items a trial gave " + e.Character + " could not be proved removed: " + e.Why +
		"; the next trial on that character does not start and the sweep stops"
}

// asUnrecordedGrant reports whether err is an *UnrecordedGrant.
func asUnrecordedGrant(err error) (*UnrecordedGrant, bool) {
	var u *UnrecordedGrant
	if errors.As(err, &u) {
		return u, true
	}
	return nil, false
}

// grantFailure is the error a gear row hands back to provisioning: an
// unrecorded grant stops the provisioning (and the sweep), any other failed
// give is only that row's problem.
func grantFailure(err error) error {
	if _, ok := asUnrecordedGrant(err); ok {
		return err
	}
	return nil
}

// CarriedItem is a give refused because the character already carries the
// item: under the module's id-based removal a copy this give added could never
// be told apart from the hire's own, so nothing was given and nothing will be
// deleted. It is a bench gap the trial reports (SKIPPED needs=bot_items), never
// a trial failure.
type CarriedItem struct {
	Item  uint32
	Count int
}

func (e *CarriedItem) Error() string {
	return fmt.Sprintf("nothing given: the character already carries %d of item %d (itemscan inv=), so a copy this give adds could never be told apart from the hire's own; nothing was given and nothing will be deleted", e.Count, e.Item)
}

// PendingGrant is a give the journal still marks unsettled: an `.tb additem`
// for this character was sent and its answer was never recorded (the process
// died, or the send's answer was lost before the record could be resolved).
// The bench cannot say which copies the server created, so it must not give
// into those bags again blindly: the trial SKIPs and names the record for a
// human, and the clear leaves it and reports it.
type PendingGrant struct {
	Character string
	Grants    []ItemGrant
}

func (e *PendingGrant) Error() string {
	return "not given: the item grant journal holds an unresolved pending grant for " +
		e.Character + " (" + describePending(e.Grants) + "): an earlier give was sent and its answer was never recorded, so the bench cannot say which copies the server created; the bags are left to a human and the trial is SKIPPED"
}

// asPendingGrant reports whether err is a *PendingGrant.
func asPendingGrant(err error) (*PendingGrant, bool) {
	var u *PendingGrant
	if errors.As(err, &u) {
		return u, true
	}
	return nil, false
}

// describePending names pending records for the evidence line: item, the
// count the bench granted, the trial that sent the give and the grant id.
func describePending(grants []ItemGrant) string {
	parts := make([]string, 0, len(grants))
	for _, rec := range grants {
		trial := rec.Trial
		if trial == "" {
			trial = "unknown trial"
		}
		parts = append(parts, fmt.Sprintf("item %d, %d unit(s) granted, trial %s, grant %d",
			rec.Item, rec.Units, trial, rec.Grant))
	}
	return strings.Join(parts, "; ")
}

// pendingGrantIn reports whether evidence names an unresolved pending grant.
func pendingGrantIn(evidence string) bool {
	return strings.Contains(evidence, "unresolved pending grant")
}

// grantsUnreadable reports the clear's own "the journal cannot be read"
// failure: an unreadable or unproven grant journal (ClearGiven and
// restoreKitWear prefix it). The bench cannot prove what the character
// carries, so the item row is a SKIP for the needs system, never a setup
// failure.
func grantsUnreadable(evidence string) bool {
	return strings.HasPrefix(evidence, "item grants unreadable: ")
}

// giveItem sends one `.tb additem` and records the item instances the
// module's answer says that give created (created=), on the character the
// answer names, before the next server call.
//
// Three things are proved before the give: the grant journal can be written (a
// give whose instances no durable record can hold is a copy nothing could ever
// take back, so nothing is given); the character's journal holds no unresolved
// pending grant (an earlier give there was sent and never recorded, so its
// copies are unknown and the trial SKIPs instead of giving again blindly); and
// the character carries none of that item already (`.tb itemscan` inv=, the
// count the server reads). That last one is what makes the cleanup provable:
// with a zero baseline every copy of the item on the character afterwards was
// created by this give, so the module's id-based removal takes only the
// bench's units and nothing the hire carried before the trial.
//
// A slots-file character is the exception: it is bench property (baseline.go),
// so a nonzero count is no reason to refuse, and the exact post-give count is
// not required. Before the run's first give to such a character its run start
// runs once (benchStart): the items an earlier run's records name are reset to
// the baseline those records carry (the bench's own units, whatever the count
// reads now), a record that names no units still stops the give with
// "polluted baseline: <character> item <id>", and the carried counts are read
// once for the whole inventory. This give's Baseline is that run-start count,
// never a count read at the give, and the teardown resets the item id to it.
//
// The pending record is written BEFORE `.tb additem` and resolved in one write
// after the give: the record of the instances the answer created and the
// removal of the pending record go together, so a crash leaves the pending
// record the next run must stop on. A give whose answer is lost is an
// *UnrecordedGrant on either rule (on a bench character the teardown's reset
// still settles it); outside the slots file an answer that names no created
// instance is one too. No scan, count or inventory difference stands in for
// that answer: the trial and the sweep stop on it.
//
// A grant's Units is the number of units the bench itself sent, never a number
// a later scan showed: a loot or a mail can merge into the new stack between
// the give and any read, and those units are not the bench's. Outside the slots
// file the clear reads the carried count back and leaves the whole item in
// place when it no longer equals baseline+units.
//
// Every path writes the give's own ledger row, stamped with the pending
// record's grant id (and trial and repeat) once the record exists: the clear
// reads a lost answer back from that row, and only a row carrying this give's
// id may answer it.
func (p *Provisioner) giveItem(ctx context.Context, bot, itemName string, item uint32, count uint32) (lines []string, err error) {
	if count == 0 {
		count = 1
	}
	var pending ItemGrant
	defer func() {
		row := map[string]any{"kind": "additem", "bot": bot, "item": itemName,
			"item_id": item, "count": count, "reply": firstLines(lines)}
		if pending.Grant != 0 {
			row["grant"] = grantStamp(pending.Grant)
			row["trial"] = pending.Trial
			row["repeat"] = pending.Repeat
		}
		if p.Ledger != nil {
			p.Ledger.Add(row)
		}
	}()
	if err := p.grantsFor(bot).writable(); err != nil {
		return nil, fmt.Errorf("nothing given: the item grant journal cannot be written, so an instance this give created could not be recorded for cleanup: %w", err)
	}
	// A bench character's carried items are bench property (baseline.go): the
	// run start clears an earlier run's records and reads its carried counts
	// once, before this run's first give to it, and every give of the run
	// takes its baseline from that read. A character outside the slots file
	// keeps the zero-baseline rule: the count is read here, and only then is
	// a give refused over a stack the hire already carries.
	bench := p.isBench(bot)
	baseline, before := 0, 0
	if bench {
		if err := p.benchStart(ctx, bot, []uint32{item}); err != nil {
			return nil, err
		}
		var primed bool
		baseline, primed = p.runBaseline().At(bot, item)
		if !primed {
			return nil, &PollutedBaseline{Character: bot,
				Why: "the run baseline of " + bot + " was never read; nothing is given"}
		}
	} else {
		var note string
		var ok bool
		before, note, ok = p.itemCount(ctx, bot, item)
		if !ok {
			return nil, fmt.Errorf("nothing given: %s", note)
		}
		baseline = before
		if leftover, perr := p.grantsFor(bot).pendingFor(p.Server, bot); perr != nil {
			return nil, fmt.Errorf("nothing given: the item grant journal cannot be read, so an unresolved pending grant cannot be ruled out: %w", perr)
		} else if len(leftover) > 0 {
			return nil, &PendingGrant{Character: bot, Grants: leftover}
		}
		if before > 0 {
			return nil, &CarriedItem{Item: item, Count: before}
		}
	}
	// The worn gear is read BEFORE the send: an equippable give can put its
	// own copy on and push the piece in that slot into the bags (round 6), so
	// the before-read names what the teardown must put back. It is recorded on
	// the pending record too, which survives a lost answer and a crash.
	wear := giveWear{}
	wear.before, wear.beforeOK = p.readGearForGive(ctx, bot)
	preGear := gearBeforeOf(wear.before)
	if preGear == nil && p.GearBefore != nil {
		preGear = gearBeforeOf(p.GearBefore[strings.ToLower(strings.TrimSpace(bot))])
	}
	pending = ItemGrant{Server: p.Server, Character: bot, CharGUID: p.charGUID(bot), Trial: p.Trial,
		Repeat: p.Repeat, Run: p.runID(), Item: item, Units: int(count), Baseline: baseline, Grant: nextGrant(),
		GearBefore: preGear}
	if berr := p.grantsFor(pending.Character).beginPending(pending); berr != nil {
		return nil, fmt.Errorf("nothing given: the pending grant record cannot be written, so a give this run applies could not be accounted for after a crash: %w", berr)
	}
	pending.Pending = true
	tctx, cancel := p.ctxOf(ctx)
	res, reply, rerr := p.TB.AddItemInstances(tctx, bot, item, count)
	cancel()
	lines, err = reply, rerr
	if err == nil && res.HasCreated && len(res.Created) > 0 {
		wear.after, wear.afterOK = p.readGearForGive(ctx, bot)
	}
	if err != nil {
		if tbcmd.IsRefusal(err) {
			// The module refused the give: nothing was created, so the
			// pending record must not block the next give.
			if derr := p.grantsFor(pending.Character).dropPending(pending); derr != nil {
				return lines, fmt.Errorf("the give was refused, but its pending grant record cannot be removed, so the next give to %s would be blocked: %w", bot, derr)
			}
			return lines, err
		}
		if bench {
			// The answer is lost, but the give may have landed: the teardown
			// resets the item id to the run baseline either way.
			p.runBaseline().MarkGiven(bot, item)
		}
		// A lost or malformed answer: whatever the give may have done, no
		// answer named its copies, so the pending record stays and the next
		// run must not give blindly.
		return lines, &UnrecordedGrant{Item: item, Character: bot, Cause: err,
			Why: "the answer was lost or unreadable (" + trimReason(err.Error()) + "); the pending grant record for " + bot + " stays"}
	}
	if bench {
		// The reset is by item id and count, so a merged give (no created
		// instance) or a module answer that names no instance list is still
		// recorded as this run's: the teardown removes what is above the
		// baseline. The instances are recorded when the answer names them, so
		// a worn copy can be unequipped first.
		p.runBaseline().MarkGiven(bot, item)
		if res.HasCreated && len(res.Created) > 0 {
			grants := make([]ItemGrant, 0, len(res.Created))
			for _, guid := range res.Created {
				grants = append(grants, ItemGrant{Server: p.Server, Character: bot, CharGUID: p.charGUID(bot), Run: p.runID(),
					Trial: p.Trial, Repeat: p.Repeat, Item: item, GUID: guid, Units: int(count), Baseline: baseline, Grant: nextGrant(),
					GearBefore: preGear})
			}
			if aerr := p.grantsFor(pending.Character).resolvePending(pending, grants); aerr != nil {
				return lines, &UnrecordedGrant{Item: item, Character: bot, Cause: aerr,
					Why: fmt.Sprintf("the %d item instance(s) the server named were not written to the grant file; this run keeps them in memory for its teardown, but no later run can clear them", len(grants))}
			}
			if werr := p.recordGiveWear(ctx, bot, item, res.Created, wear); werr != nil {
				return lines, werr
			}
			return lines, nil
		}
		if derr := p.grantsFor(pending.Character).dropPending(pending); derr != nil {
			return lines, fmt.Errorf("the give created no item instance of its own, but its pending grant record cannot be removed: %w", derr)
		}
		return lines, nil
	}
	if !res.HasCreated {
		return lines, &UnrecordedGrant{Item: item, Character: bot,
			Why: "the additem answer named no created item instance list, so no copy's instance is known; the pending grant record for " + bot + " stays"}
	}
	if len(res.Created) == 0 {
		if derr := p.grantsFor(pending.Character).dropPending(pending); derr != nil {
			return lines, fmt.Errorf("the give created no item instance of its own, but its pending grant record cannot be removed, so the next give to %s would be blocked: %w", bot, derr)
		}
		return lines, fmt.Errorf("the give of item %d on %s created no item instance of its own (merged into a copy the hire carried): nothing recorded, nothing will be deleted", item, bot)
	}
	// The carried count must show exactly the units this give sent on top of
	// the baseline. It is a read of the server's own count, not the provenance:
	// the created= list is the provenance. A different count means something
	// else touched the item and the clear may not be able to attribute the
	// units, so the give is recorded (its instances are known) but reported.
	after, anote, aok := p.itemCount(ctx, bot, item)
	if !aok {
		return lines, &UnrecordedGrant{Item: item, Character: bot,
			Why: "the carried count after the give cannot be read back (" + anote + "); the pending grant record for " + bot + " stays"}
	}
	grants := make([]ItemGrant, 0, len(res.Created))
	for _, guid := range res.Created {
		grants = append(grants, ItemGrant{Server: p.Server, Character: bot, CharGUID: p.charGUID(bot), Run: p.runID(),
			Trial: p.Trial, Repeat: p.Repeat, Item: item, GUID: guid, Units: int(count), Baseline: baseline, Grant: nextGrant(),
			GearBefore: preGear})
	}
	if aerr := p.grantsFor(pending.Character).resolvePending(pending, grants); aerr != nil {
		return lines, &UnrecordedGrant{Item: item, Character: bot, Cause: aerr,
			Why: fmt.Sprintf("the %d item instance(s) the server named were not written to the grant file; this run keeps them in memory for its teardown, but no later run can clear them", len(grants))}
	}
	if werr := p.recordGiveWear(ctx, bot, item, res.Created, wear); werr != nil {
		return lines, werr
	}
	if after != before+int(count) {
		return lines, fmt.Errorf("item %d on %s: the carried count reads %d after the give where the bench put %d on top of %d; the created instances are recorded, but the clear will leave the item in place unless the count matches again", item, bot, after, count, before)
	}
	return lines, nil
}

// isBench reports whether character is a slots-file character of this server:
// bench-owned, so the teardown resets its given items to the run baseline.
func (p *Provisioner) isBench(character string) bool {
	return p.OnBench != nil && p.OnBench(character)
}

// runBaseline returns the run baseline, creating it when a caller built the
// provisioner without one.
func (p *Provisioner) runBaseline() *RunBaseline {
	if p.Baseline == nil {
		p.Baseline = NewRunBaseline()
	}
	return p.Baseline
}

// runID is the run stamp this provisioner writes on its grant records. The
// runner names one run per trial; a bare provisioner (the tests) leaves it
// empty, and then its records carry no stamp and match this run's own.
func (p *Provisioner) runID() string { return p.Run }

// PollutedBaseline is a bench character whose run start could not prove its
// bags clean: a record an earlier run left names no units to clear it by (a
// legacy record; Why starts "polluted baseline: <character> item <id>"), or a
// read or removal the start needs failed. Nothing is given into those bags:
// the give's row is SKIPPED needs=bot_items with the reason (the trial that
// needs the character SKIPs; it never runs on a baseline it could not prove).
type PollutedBaseline struct {
	Character string
	Why       string
}

func (e *PollutedBaseline) Error() string { return e.Why }

// asPollutedBaseline reports whether err is a *PollutedBaseline.
func asPollutedBaseline(err error) (*PollutedBaseline, bool) {
	var b *PollutedBaseline
	if errors.As(err, &b) {
		return b, true
	}
	return nil, false
}

// benchStart runs a bench character's run start before the run's first give to
// it: the items an earlier run's records name are reset to the baseline those
// records carry (only a legacy record with no units stays unproven), and the
// carried counts of the item ids about to be given are read as the run
// baseline. The clear runs once per run; the read
// covers each id before its own first give (a later trial's ids are read at
// that trial's start, never after one of their gives). A start that cannot
// prove the bags clean answers *PollutedBaseline and no give goes out.
func (p *Provisioner) benchStart(ctx context.Context, character string, ids []uint32) error {
	b := p.runBaseline()
	if !b.Started(character) {
		b.MarkStart(character, p.startBench(ctx, character))
	}
	if reason := b.StartReason(character); reason != "" {
		return &PollutedBaseline{Character: character, Why: reason}
	}
	missing := b.Unprimed(character, ids)
	if len(missing) == 0 {
		return nil
	}
	carried, note, ok := p.carriedCounts(ctx, character, missing)
	if !ok {
		return &PollutedBaseline{Character: character, Why: note}
	}
	b.Prime(character, carried)
	return nil
}

// startBench is the clear of one bench character's run start. It returns ""
// when its earlier records are settled.
func (p *Provisioner) startBench(ctx context.Context, character string) string {
	unproven, notes, err := p.clearEarlierRun(ctx, character)
	if err != nil {
		return "the run baseline of " + character + " cannot be proved: its item grants cannot be read or cleared: " + err.Error()
	}
	if len(unproven) > 0 {
		items := make([]string, 0, len(unproven))
		for _, item := range unproven {
			items = append(items, strconv.FormatUint(uint64(item), 10))
		}
		reason := "polluted baseline: " + character + " item " + strings.Join(items, ", ")
		if len(notes) > 0 {
			reason += " (" + strings.Join(notes, "; ") + ")"
		}
		return reason
	}
	return ""
}

// clearEarlierRun clears the records an earlier run left on a bench
// character. The character is bench property, so an item id one of those
// records names is the bench's own: its units above the baseline the record
// carries are removed (a used or merged stack cannot hide a unit the bench did
// not create), a worn copy is taken off by its own instance first, and the
// record is retired. Only a record that names no unit count (a legacy record)
// stays unproven and stops the give. It returns the item ids that stayed
// unproven and one note per unproven item (what was refused), for the
// run-start reason.
func (p *Provisioner) clearEarlierRun(ctx context.Context, character string) ([]uint32, []string, error) {
	pending, err := p.grantsFor(character).pendingFor(p.Server, character)
	if err != nil {
		return nil, nil, err
	}
	grants, err := p.grantsFor(character).forCharacter(p.Server, character)
	if err != nil {
		return nil, nil, err
	}
	run := p.runID()
	unproven := []uint32{}
	var notes []string
	seen := map[uint32]bool{}
	mark := func(item uint32) {
		if !seen[item] {
			seen[item] = true
			unproven = append(unproven, item)
		}
	}
	// The sidecar a previous start may have left names pieces whose records
	// it retired before it could prove them back: they join this start's
	// originals, and the file is rewritten (or cleared) only after the proof.
	recPath := gearRecoveryPath(p.Server, character)
	prevRec, prevFound, rerr := loadGearRecovery(recPath)
	if rerr != nil {
		return nil, nil, fmt.Errorf("the earlier gives' gear recovery record cannot be read: %w", rerr)
	}
	if prevFound && (!strings.EqualFold(prevRec.Server, p.Server) || !strings.EqualFold(prevRec.Character, character)) {
		// The file name folds both keys (safeName), so two spellings that
		// differ only in a folded character land on one path. Acting on the
		// other identity's pieces would move a stranger's gear, and retiring
		// the file would destroy the only recovery record it has.
		return nil, nil, fmt.Errorf("the gear recovery record %s names server %q and character %q, not %q and %q: it belongs to another identity and is left where it is",
			recPath, prevRec.Server, prevRec.Character, p.Server, character)
	}
	// An earlier run's kit piece is taken off and its displaced piece put
	// back before any count is read: the run baseline is then the hire's own
	// gear, not the bench's kit.
	if ok, rnotes := p.restoreKitWear(ctx, character); !ok {
		for _, g := range grants {
			if grantHasKitMove(g) {
				mark(g.Item)
			}
		}
		notes = append(notes, rnotes...)
	}
	// The pre-give worn slots the earlier records hold are collected BEFORE
	// their records are retired: the passes below remove the bench's copies,
	// and only then can the instances they pushed out be worn again.
	benchGUIDs := map[string]bool{}
	for _, g := range grants {
		if strings.TrimSpace(g.GUID) != "" {
			benchGUIDs[strings.ToLower(g.GUID)] = true
		}
	}
	type gearOriginal struct {
		item uint32
		slot int
		guid string
	}
	var originals []gearOriginal
	var gearRecords []ItemGrant
	seenOriginal := map[string]bool{}
	for _, piece := range prevRec.Pieces {
		guid := strings.ToLower(strings.TrimSpace(piece.GUID))
		if guid == "" || seenOriginal[guid] {
			continue
		}
		seenOriginal[guid] = true
		originals = append(originals, gearOriginal{item: piece.Item, slot: piece.Slot, guid: guid})
	}
	collectGear := func(recs []ItemGrant) {
		for _, g := range recs {
			if g.Run == run {
				continue
			}
			if len(g.GearBefore) > 0 {
				gearRecords = append(gearRecords, g)
			}
			for key, old := range g.GearBefore {
				guid := strings.ToLower(strings.TrimSpace(old))
				if guid == "" || benchGUIDs[guid] || seenOriginal[guid] {
					continue
				}
				slot, serr := strconv.Atoi(key)
				if serr != nil {
					continue
				}
				seenOriginal[guid] = true
				originals = append(originals, gearOriginal{item: g.Item, slot: slot, guid: guid})
			}
		}
	}
	collectGear(grants)
	collectGear(pending)
	// The records are about to be retired by the item clear: their originals
	// are written to the sidecar FIRST, so a crash between the retirement and
	// the restore cannot lose the only copy.
	if len(originals) > 0 {
		pieces := make([]gearRecoveryPiece, 0, len(originals))
		for _, o := range originals {
			pieces = append(pieces, gearRecoveryPiece{Item: o.item, Slot: o.slot, GUID: o.guid})
		}
		if serr := saveGearRecovery(recPath, gearRecoveryFile{Server: p.Server, Character: character, Pieces: pieces}); serr != nil {
			return nil, nil, fmt.Errorf("the earlier gives' own pieces cannot be recorded before the clear: %w", serr)
		}
	}
	// This run's own records are not an earlier run's: a start runs first, so
	// a record stamped with this run can only come from a caller that gave
	// before its start (never in the runner). A record stamped with an earlier
	// run names an item the bench itself gave on a bench character: every unit
	// of that id above the baseline the record carries is the bench's, whatever
	// the count reads now (a used stack, a merged give, a lost answer). It is
	// reset to that baseline and its records retired; only a record that names
	// no units (a legacy record) stays unproven, and an item no earlier record
	// names is never touched.
	byItem := map[uint32][]ItemGrant{}
	pendingByItem := map[uint32][]ItemGrant{}
	var ids []uint32
	haveID := map[uint32]bool{}
	addID := func(item uint32) {
		if !haveID[item] {
			haveID[item] = true
			ids = append(ids, item)
		}
	}
	for _, pg := range pending {
		if pg.Run == run {
			continue
		}
		pendingByItem[pg.Item] = append(pendingByItem[pg.Item], pg)
		addID(pg.Item)
	}
	for _, g := range grants {
		if g.Run == run {
			continue
		}
		byItem[g.Item] = append(byItem[g.Item], g)
		addID(g.Item)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, item := range ids {
		if seen[item] {
			continue // restoreKitWear left it unproven
		}
		note, ok := p.clearEarlierItem(ctx, character, item, byItem[item], pendingByItem[item])
		if !ok {
			notes = append(notes, note)
			mark(item)
		}
	}
	// The instances the earlier gives pushed out go back by their own GUID,
	// now that their copies are cleared and their slots may be free. A lost
	// answer or a crash is exactly where no confirmed grant names them; the
	// pending record's pre-give map does. A piece that cannot be worn leaves
	// its item unproven, so the run start fails closed instead of starting on
	// the wrong gear.
	restoreFailed := false
	if len(originals) > 0 {
		slots, serr := p.gearSlots(ctx, character)
		if serr != nil {
			restoreFailed = true
			for _, o := range originals {
				mark(o.item)
			}
			notes = append(notes, "the gear read that must prove the earlier gives' own pieces failed: "+tbErrText(serr, nil))
		} else {
			for _, o := range originals {
				if _, worn := wornSlotByGUID(slots, o.guid); worn {
					continue
				}
				if o.slot < 0 {
					// No recorded slot to prove empty: the module's equip by
					// GUID would choose a slot itself and may push out whatever
					// holds it, moving a piece no record named.
					restoreFailed = true
					mark(o.item)
					notes = append(notes, fmt.Sprintf("item %d: the earlier give's own piece %s has no recorded slot, so the bench cannot prove its place is free; nothing is put back",
						o.item, o.guid))
					continue
				}
				if s, occupied := slots[o.slot]; occupied {
					// A piece no earlier give displaced now holds the slot —
					// whether or not the module names its instance: a blind
					// equip would push it out and the sidecar would then be
					// retired with that unrelated piece in the bags.
					restoreFailed = true
					mark(o.item)
					holder := "an instance the module did not name"
					if strings.TrimSpace(s.GUID) != "" {
						holder = "instance " + s.GUID
					}
					notes = append(notes, fmt.Sprintf("item %d: the earlier give's own piece %s belongs in slot %d, which holds %s; nothing is put back",
						o.item, o.guid, o.slot, holder))
					continue
				}
				eres, eerr := p.equipBench(ctx, character, o.guid)
				if p.Ledger != nil {
					p.Ledger.Add(map[string]any{"kind": "gear_restore", "bot": character, "slot": o.slot,
						"item_guid": o.guid, "result": eres.Result, "why": eres.Why, "error": errText(eerr)})
				}
				if eerr != nil || eres.Result != "equipped" {
					restoreFailed = true
					mark(o.item)
					why := eres.Why
					if eerr != nil {
						why = tbErrText(eerr, nil)
					} else if why == "" {
						why = "no reason"
					}
					notes = append(notes, fmt.Sprintf("item %d: the earlier give's own piece %s cannot be worn again: %s",
						o.item, o.guid, why))
					continue
				}
				if eres.HasDisplaced && strings.TrimSpace(eres.Displaced) != "" {
					restoreFailed = true
					mark(o.item)
					notes = append(notes, fmt.Sprintf("item %d: putting the earlier give's own piece %s back pushed instance %s out of its slot (an unrelated piece); the record stays for a human",
						o.item, o.guid, eres.Displaced))
					continue
				}
			}
			after, aerr := p.gearSlots(ctx, character)
			if aerr != nil {
				restoreFailed = true
				for _, o := range originals {
					mark(o.item)
				}
				notes = append(notes, "the gear read that must prove the earlier gives' own pieces are back failed: "+tbErrText(aerr, nil))
			} else {
				for _, o := range originals {
					if _, worn := wornSlotByGUID(after, o.guid); !worn {
						restoreFailed = true
						mark(o.item)
						notes = append(notes, fmt.Sprintf("item %d: the earlier give's own piece %s (slot %d) is not worn after the run start",
							o.item, o.guid, o.slot))
					}
				}
			}
		}
	}
	if restoreFailed {
		// The original is not proved back: the sidecar stays for the next run,
		// and the records that name a pre-give instance are put back in the
		// journal too.
		if len(gearRecords) > 0 {
			if aerr := p.grantsFor(character).add(gearRecords); aerr != nil {
				notes = append(notes, "the earlier gives' pre-give gear notes cannot be kept for the next run: "+aerr.Error())
				for _, g := range gearRecords {
					mark(g.Item)
				}
			}
		}
	} else if len(originals) > 0 {
		// Every recorded original is worn again: the sidecar is settled.
		if rerr := os.Remove(recPath); rerr != nil && !os.IsNotExist(rerr) {
			notes = append(notes, "the earlier gives' gear recovery record cannot be removed: "+rerr.Error())
		}
	}
	return unproven, notes, nil
}

// unequipInstances moves every recorded instance of item to the bags by its
// own GUID; a copy already in the bags answers not-worn and a copy the module
// no longer holds answers no-such-item, both the state wanted. It is false
// when a recorded instance cannot be moved for another reason.
func (p *Provisioner) unequipInstances(ctx context.Context, character string, item uint32, grants []ItemGrant) bool {
	ok := true
	for _, grant := range grants {
		if strings.TrimSpace(grant.GUID) == "" {
			continue
		}
		ures, _, uerr := p.unequipBench(ctx, character, grant.GUID)
		if p.Ledger != nil {
			p.Ledger.Add(map[string]any{"kind": "unequip", "bot": character, "item_id": item,
				"item_guid": grant.GUID, "result": ures.Result, "why": ures.Why, "error": errText(uerr)})
		}
		if uerr != nil {
			return false
		}
		if !ures.Moved() && ures.Why != "not-worn" && ures.Why != "no-such-item" {
			ok = false
		}
	}
	return ok
}

// earlierBaseline is the carried count the earlier run's records name before
// their own gives: the state the character had before the bench touched the
// item. ok is false when any record names no unit count or a negative one (a
// legacy record proves nothing, and it is never retired on another record's
// word), when one record names a negative baseline, or when the records of one
// item do not agree on one baseline: one run reads the baseline once, so
// records that disagree cannot be told what is the bench's.
func earlierBaseline(grants, pending []ItemGrant) (int, bool) {
	low, ok := 0, false
	take := func(g ItemGrant) bool {
		if g.Units <= 0 || g.Baseline < 0 {
			return false
		}
		if !ok {
			low, ok = g.Baseline, true
			return true
		}
		return g.Baseline == low
	}
	for _, g := range grants {
		if !take(g) {
			return 0, false
		}
	}
	for _, g := range pending {
		if !take(g) {
			return 0, false
		}
	}
	return low, ok
}

// earlierUnits is the most units the earlier run's records prove it gave of one
// item: each pending record is one give of its Units, the grant records of one
// give (PendingRef) share one Units and count once, and a legacy grant record
// with no give id is counted once per distinct Units and Baseline pair (an
// under-count is safe: it leaves units rather than deleting a copy the bench
// cannot prove). ok is false when a record names no units, so nothing about how
// many the bench gave can be proved.
func earlierUnits(grants, pending []ItemGrant) (int, bool) {
	total := 0
	byGive := map[uint64]int{}
	legacy := map[[2]int]bool{}
	for _, pg := range pending {
		if pg.Units <= 0 {
			return 0, false
		}
		total += pg.Units
	}
	for _, g := range grants {
		if g.Units <= 0 {
			return 0, false
		}
		if g.PendingRef != 0 {
			if units, ok := byGive[g.PendingRef]; ok {
				if units != g.Units {
					return 0, false
				}
				continue
			}
			byGive[g.PendingRef] = g.Units
			total += g.Units
			continue
		}
		key := [2]int{g.Units, g.Baseline}
		if legacy[key] {
			continue
		}
		legacy[key] = true
		total += g.Units
	}
	return total, total > 0
}

// clearEarlierItem resets one item id an earlier run gave on a bench
// character to the baseline its records carry and retires those records. The
// character is bench property, but the deletion is only as large as the records
// prove: every record must name its units and one baseline, the removal is
// capped at the units those records gave (never "everything above the
// baseline"), and the count is re-read right before it. A stale record or a
// copy looted after the give is left in place and reported. The records' own
// worn copies are destroyed by their GUID first (an unequip would let the
// bot's own re-equip poll undo it); the units that stay above the baseline are
// taken from the bags with the id form, or their recorded bagged instances are
// destroyed by GUID when every unit above the baseline may go. A worn copy no
// record names is not proved the bench's and stays. A read or removal that
// cannot be proved leaves the records and reports the item (unproven); a
// module without the instance form falls back to the old path and is never
// reported proved.
func (p *Provisioner) clearEarlierItem(ctx context.Context, character string, item uint32, grants, pending []ItemGrant) (string, bool) {
	baseline, ok := earlierBaseline(grants, pending)
	if !ok {
		return fmt.Sprintf("item %d: its records name no units, a negative baseline or more than one baseline, so no unit above one baseline can be proved the bench's", item), false
	}
	proven, pok := earlierUnits(grants, pending)
	if !pok {
		return fmt.Sprintf("item %d: its records do not prove how many units the earlier run gave", item), false
	}
	now, note, ok := p.itemCount(ctx, character, item)
	if !ok {
		return note, false
	}
	retire := func(reply string) (string, bool) {
		if err := p.retireEarlier(character, grants, pending); err != nil {
			return fmt.Sprintf("item %d: its records cannot be retired: %s", item, err.Error()), false
		}
		if p.Ledger != nil {
			p.Ledger.Add(map[string]any{"kind": "bench_start_item", "bot": character, "item_id": item,
				"baseline": baseline, "proven": proven, "reply": reply})
		}
		return "", true
	}
	if now == 0 {
		return retire("the item is not carried; the earlier run's records are retired")
	}
	if now <= baseline {
		return retire("nothing above the recorded baseline is carried; the earlier run's records are retired")
	}
	// Destroy the recorded worn copies by their own instance first: the bot's
	// own item-push poll puts an unequipped piece straight back on, so the
	// unequip-then-remove path races it and removes nothing (#302). A worn
	// piece is one unit; the rest of the proven allowance is taken from the
	// bags, still capped at what the records prove.
	removed, unsupported, leftover := 0, false, 0
	named := make([]ItemGrant, 0, len(grants))
	for _, g := range grants {
		if strings.TrimSpace(g.GUID) != "" {
			named = append(named, g)
		}
	}
	var bagged []ItemGrant
	if len(named) > 0 {
		slots, serr := p.gearSlots(ctx, character)
		if serr != nil {
			return fmt.Sprintf("item %d: the gear read that must name the worn copies failed: %s", item, tbErrText(serr, nil)), false
		}
		var worn []ItemGrant
		for _, g := range named {
			if _, isWorn := wornSlotByGUID(slots, g.GUID); isWorn {
				worn = append(worn, g)
			} else {
				bagged = append(bagged, g)
			}
		}
		if len(worn) > 0 {
			n, uns, rok, rnote := p.removeRecordedInstances(ctx, character, item, worn, "the earlier run's give sent")
			switch {
			case uns:
				unsupported = true
			case !rok:
				return fmt.Sprintf("item %d: %s", item, rnote), false
			default:
				removed = n
			}
		}
		if now, note, ok = p.itemCount(ctx, character, item); !ok {
			return note, false
		}
		if now < baseline {
			return fmt.Sprintf("item %d: UNVERIFIED (the destroyed instances left %d unit(s), below the baseline %d)", item, now, baseline), false
		}
		if now == baseline {
			return retire("the earlier run's units are removed down to its baseline and its records retired")
		}
	}
	if unsupported {
		// A module without the instance form can only unequip then remove by
		// id; try that so the bags are as clean as it allows, but the caller
		// must never be told the teardown proved.
		if !p.unequipInstances(ctx, character, item, grants) {
			return fmt.Sprintf("item %d: a recorded instance of the earlier give cannot be moved to the bags", item), false
		}
	}
	allowance := now - baseline
	if left := proven - removed; allowance > left {
		allowance = left
	}
	if allowance <= 0 {
		return fmt.Sprintf("item %d: %d unit(s) above the baseline %d stay and no record proves another unit the bench's; nothing further is removed", item, now-baseline, baseline), false
	}
	maxUnits := 0
	for _, g := range bagged {
		if g.Units > maxUnits {
			maxUnits = g.Units
		}
	}
	baggedDestroyed := false
	if len(bagged) > 0 && !unsupported && allowance == now-baseline && allowance >= maxUnits {
		// Every unit above the baseline may go, and no bagged instance can
		// hold more units than the give sent: destroy the recorded bagged
		// instances too (each is a stack the earlier give created, so none can
		// hold units the records never proved).
		n, uns, rok, rnote := p.removeRecordedInstances(ctx, character, item, bagged, "the earlier run's give sent")
		if uns {
			unsupported = true
		} else if !rok {
			return fmt.Sprintf("item %d: %s", item, rnote), false
		} else {
			removed += n
			after, anote, aok := p.itemCount(ctx, character, item)
			if !aok {
				return anote, false
			}
			if after < baseline {
				return fmt.Sprintf("item %d: UNVERIFIED (the destroyed instances left %d unit(s), below the baseline %d)", item, after, baseline), false
			}
			leftover = after - baseline
			baggedDestroyed = true
		}
	}
	if !baggedDestroyed {
		bags, berr := p.bagUnits(ctx, character, item)
		if berr != "" {
			return fmt.Sprintf("item %d: %s", item, berr), false
		}
		if bags < allowance {
			if note, ok := p.unequipWornOf(ctx, character, item, allowance-bags, grants); !ok {
				return fmt.Sprintf("item %d: %s", item, note), false
			}
		}
		// The removal count comes from a read taken right before it: an unequip
		// does not change the carried count, but a unit the hire uses or loots in
		// the meantime must not be removed. The removal is capped at the units the
		// records prove, so a stale record or a copy that arrived after the give is
		// never deleted.
		removed2, l2, note, ambiguous, rok := p.removeAboveCapped(ctx, character, item, baseline, proven-removed, "the earlier run's give sent")
		removed += removed2
		leftover = l2
		if !rok {
			// A removal that took some units, or whose answer was lost, proves
			// the record's own units may be consumed, but a record kept with its
			// full `proven` count would let a later run remove units this give
			// never created (it would cap at `proven` again and not subtract what
			// already went). Retire the records: the units above the baseline
			// that stay become the next baseline and are never claimed again.
			if removed > 0 || ambiguous {
				if rnote, _ := retire(note); rnote != "" {
					return rnote + "; the units above the baseline that stay are not proved this run's", false
				}
				return note + "; the earlier run's records are retired: the units above the baseline that stay are not proved this run's", false
			}
			return note, false
		}
	}
	var rnote string
	var rok bool
	switch {
	case removed == 0:
		rnote, rok = retire("nothing above the recorded baseline is carried; the earlier run's records are retired")
	case leftover > 0:
		rnote, rok = retire(fmt.Sprintf("%d unit(s) the earlier run's records prove are removed; %d unit(s) above the baseline are not proved the bench's and stay; the earlier run's records are retired", removed, leftover))
	default:
		rnote, rok = retire("the earlier run's units are removed down to its baseline and its records retired")
	}
	if unsupported && rok {
		return rnote + "; UNPROVEN: the module has no `.tb removeitem <character> guid <instance>` form, so the removal is not claimed", false
	}
	return rnote, rok
}

// bagUnits is how many units of item the character's bags hold right now: the
// carried count less the instances the gear read shows worn. err is the
// reason the read cannot prove it ("" is none).
func (p *Provisioner) bagUnits(ctx context.Context, character string, item uint32) (int, string) {
	now, note, ok := p.itemCount(ctx, character, item)
	if !ok {
		return 0, note
	}
	slots, err := p.gearSlots(ctx, character)
	if err != nil {
		return 0, "the gear read that must name the worn copies failed: " + tbErrText(err, nil)
	}
	worn := 0
	for _, s := range slots {
		if int64(s.Item) == int64(item) {
			worn++
		}
	}
	return now - worn, ""
}

// unequipWornOf moves worn copies of item to the bags until the bags hold
// need of them, and only copies a record names: the record's own instance GUID
// is the proof that the worn copy is the bench's. A worn copy no record names
// (a give whose answer was lost names no instance) is never taken off by slot,
// because it may be the character's own. The item id is the earlier record's
// (bench property on this character), so every copy is taken off by its own
// gear-read GUID. It is false with the reason when the recorded worn copies
// cannot cover need.
func (p *Provisioner) unequipWornOf(ctx context.Context, character string, item uint32, need int, grants []ItemGrant) (string, bool) {
	if need <= 0 {
		return "", true
	}
	recorded := map[string]bool{}
	for _, g := range grants {
		if guid := strings.ToLower(strings.TrimSpace(g.GUID)); guid != "" {
			recorded[guid] = true
		}
	}
	slots, err := p.gearSlots(ctx, character)
	if err != nil {
		return "the gear read that must name the worn copies failed: " + tbErrText(err, nil), false
	}
	var at []int
	for slot, s := range slots {
		guid := strings.ToLower(strings.TrimSpace(s.GUID))
		if int64(s.Item) == int64(item) && guid != "" && recorded[guid] {
			at = append(at, slot)
		}
	}
	sort.Ints(at)
	moved := 0
	for _, slot := range at {
		if moved >= need {
			break
		}
		s := slots[slot]
		ures, _, uerr := p.unequipBench(ctx, character, s.GUID)
		if p.Ledger != nil {
			p.Ledger.Add(map[string]any{"kind": "unequip", "bot": character, "item_id": item,
				"item_guid": s.GUID, "result": ures.Result, "why": ures.Why, "error": errText(uerr)})
		}
		if uerr != nil {
			return fmt.Sprintf("the module refused to take item %d off slot %d: %s", item, slot, tbErrText(uerr, nil)), false
		}
		if !ures.Moved() && ures.Why != "not-worn" && ures.Why != "no-such-item" {
			why := ures.Why
			if why == "" {
				why = "no reason"
			}
			return fmt.Sprintf("the module did not take item %d off slot %d (%s)", item, slot, why), false
		}
		moved++
	}
	if moved < need {
		return fmt.Sprintf("the character wears %d recorded copy/copies of item %d, and the bags cannot give the %d unit(s) above its baseline; a worn copy no record names may be the character's own and is not taken off", moved, item, need), false
	}
	return "", true
}

// retireEarlier settles an earlier run's records for one item after its units
// are back at the baseline: the grants and the pending records both go, in
// their own writes.
func (p *Provisioner) retireEarlier(character string, grants, pending []ItemGrant) error {
	if err := p.grantsFor(character).retire(grants); err != nil {
		return err
	}
	for _, pg := range pending {
		if err := p.grantsFor(pg.Character).dropPending(pg); err != nil {
			return err
		}
	}
	return nil
}

// removeItemInstance destroys one recorded item instance wherever it lies,
// worn or in the bags, and proves it: the module's reply is ledgered, and the
// carried count (read before and after) plus a fresh gear read must show it
// gone. It exists because the bot's own item-push poll re-equips a piece the
// moment an `.tb unequip` puts it in the bags, so an unequip followed by a
// bag-only removal races the bot's AI and removes nothing (Forever #302); a
// destroy by instance has no such window.
//
// unsupported reports a module whose `.tb removeitem` has no guid form: the
// caller falls back to the old path and must mark its teardown unproven.
// removed is the unit count the module's answer named (one for a worn piece,
// the whole stack for a bagged one); ok is false when the result is not
// proved, and note then says why.
func (p *Provisioner) removeItemInstance(ctx context.Context, character string, item uint32, guid string, where string) (removed int, unsupported bool, note string, ok bool) {
	before, bnote, bok := p.itemCount(ctx, character, item)
	if !bok {
		return 0, false, bnote, false
	}
	res, raws, err := p.removeBench(ctx, character, guid)
	if p.Ledger != nil {
		p.Ledger.Add(map[string]any{"kind": "removeitem", "bot": character, "item_id": item,
			"item_guid": guid, "reply": firstLines(raws), "removed": res.Removed, "left": res.Left,
			"has_left": res.HasLeft, "from": res.From, "where": where, "error": errText(err)})
	}
	if err != nil {
		if errors.Is(err, tbcmd.ErrRemoveItemInstanceUnsupported) {
			return 0, true, fmt.Sprintf("item %d (instance %s): the module has no `.tb removeitem <character> guid <instance>` form: %s; the teardown is UNPROVEN",
				item, guid, trimReason(err.Error())), false
		}
		if tbcmd.IsRefusal(err) && strings.Contains(strings.ToLower(err.Error()), "no-such-item") {
			// The module does not hold the instance: the copy is already gone,
			// which is the state the removal wanted.
			return 0, false, "", true
		}
		return 0, false, fmt.Sprintf("item %d (instance %s): remove refused: %s; nothing is claimed",
			item, guid, tbErrText(err, raws)), false
	}
	if res.Item != 0 && res.Item != item {
		return 0, false, fmt.Sprintf("item %d (instance %s): the module answered for item %d; nothing is claimed", item, guid, res.Item), false
	}
	if res.Removed <= 0 {
		return 0, false, fmt.Sprintf("item %d (instance %s): the module removed no unit of the instance (%s); nothing is claimed", item, guid, where), false
	}
	after, anote, aok := p.itemCount(ctx, character, item)
	if !aok {
		return res.Removed, false, anote + fmt.Sprintf("; item %d (instance %s): the removal of %d unit(s) is UNVERIFIED", item, guid, res.Removed), false
	}
	if after != before-res.Removed {
		return res.Removed, false, fmt.Sprintf("item %d (instance %s): UNVERIFIED (the module removed %d unit(s) from a count of %d but the character carries %d)",
			item, guid, res.Removed, before, after), false
	}
	slots, serr := p.gearSlots(ctx, character)
	if serr != nil {
		return res.Removed, false, fmt.Sprintf("item %d (instance %s): the gear read that must prove the instance gone failed (%s)",
			item, guid, tbErrText(serr, nil)), false
	}
	if _, worn := wornSlotByGUID(slots, guid); worn {
		return res.Removed, false, fmt.Sprintf("item %d (instance %s): UNVERIFIED (the module removed it but the gear read still shows it worn)", item, guid), false
	}
	return res.Removed, false, "", true
}

// removeRecordedInstances destroys every grant's own instance by its GUID and
// stops at the first answer that cannot be proved. Grants without a GUID name
// no copy and are skipped. unsupported reports the module has no guid form.
func (p *Provisioner) removeRecordedInstances(ctx context.Context, character string, item uint32, grants []ItemGrant, where string) (removed int, unsupported bool, ok bool, note string) {
	for _, g := range grants {
		if strings.TrimSpace(g.GUID) == "" {
			continue
		}
		n, uns, rnote, rok := p.removeItemInstance(ctx, character, item, g.GUID, where)
		if uns {
			return removed, true, false, rnote
		}
		if !rok {
			return removed, false, false, rnote
		}
		removed += n
	}
	return removed, false, true, ""
}

// runGrantsFor lists this run's recorded grants of one item id on character:
// the records clearBench may remove (an earlier run's copy is settled at the
// run start, never here).
func (p *Provisioner) runGrantsFor(character string, item uint32) ([]ItemGrant, error) {
	grants, err := p.grantsFor(character).forCharacter(p.Server, character)
	if err != nil {
		return nil, err
	}
	var out []ItemGrant
	for _, g := range grants {
		if g.Item == item && g.Run == p.runID() {
			out = append(out, g)
		}
	}
	return out, nil
}

// removeAbove removes exactly want units of item above baseline and proves the
// carried count is back at baseline. The count is re-read right before the
// removal: the caller proved the removal against a count, and a unit used or
// looted since then must not be removed, so a changed count removes nothing.
// The note never calls the item "left in place" once any unit was removed: it
// names what the module removed and what stayed. ok is false when the removal
// or its read-back does not prove it.
func (p *Provisioner) removeAbove(ctx context.Context, character string, item uint32, baseline, want int, where string) (string, bool) {
	if want <= 0 {
		return "", true
	}
	fresh, fnote, fok := p.itemCount(ctx, character, item)
	if !fok {
		return fnote, false
	}
	if fresh <= baseline {
		return fmt.Sprintf("item %d: nothing above the baseline %d is carried (%d); nothing was removed", item, baseline, fresh), false
	}
	if fresh != baseline+want {
		return fmt.Sprintf("item %d: the character carries %d unit(s) where the removal was proved against %d (baseline %d + %d); nothing was removed", item, fresh, baseline+want, baseline, want), false
	}
	tctx, cancel := p.ctxOf(ctx)
	res, raws, rerr := p.TB.RemoveItemByID(tctx, character, item, uint32(want))
	cancel()
	if p.Ledger != nil {
		p.Ledger.Add(map[string]any{"kind": "removeitem", "bot": character, "item_id": item,
			"reply": firstLines(raws), "removed": res.Removed, "left": res.Left, "where": where,
			"error": errText(rerr)})
	}
	if rerr != nil {
		return fmt.Sprintf("item %d: remove refused: %s; nothing was removed", item, tbErrText(rerr, nil)), false
	}
	if res.Removed != want {
		if res.Removed <= 0 {
			return fmt.Sprintf("item %d: the module removed no unit of the %d %s; nothing was removed", item, want, where), false
		}
		return fmt.Sprintf("item %d: the module removed %d of the %d unit(s) %s; %d stayed", item, res.Removed, want, where, want-res.Removed), false
	}
	after, anote, aok := p.itemCount(ctx, character, item)
	if !aok {
		return anote + fmt.Sprintf("; item %d: the removal of %d unit(s) is UNVERIFIED and %d unit(s) were removed", item, want, res.Removed), false
	}
	if after != baseline {
		return fmt.Sprintf("item %d: UNVERIFIED (the module removed %d unit(s) but the character carries %d, not the baseline %d)", item, res.Removed, after, baseline), false
	}
	return "", true
}

// removeAboveCapped removes at most proven units of item while the character
// carries more than baseline, and proves the count fell by exactly what the
// module removed. The count is re-read right before the removal, and nothing is
// removed once it is at or below the baseline. It returns how many units went
// and how many stay above the baseline (units no record proves the bench's); ok
// is false when the outcome is not proved. ambiguous reports the case the
// module cannot be told from a lost answer (a transport error): the units may be
// gone, so the caller must retire its records rather than let a later run spend
// the same allowance again.
func (p *Provisioner) removeAboveCapped(ctx context.Context, character string, item uint32, baseline, proven int, where string) (removed, leftover int, note string, ambiguous, ok bool) {
	if proven <= 0 {
		return 0, 0, "", false, true
	}
	fresh, note, ok := p.itemCount(ctx, character, item)
	if !ok {
		return 0, 0, note, false, false
	}
	if fresh <= baseline {
		return 0, 0, "", false, true
	}
	want := fresh - baseline
	if want > proven {
		want = proven
	}
	tctx, cancel := p.ctxOf(ctx)
	res, raws, rerr := p.TB.RemoveItemByID(tctx, character, item, uint32(want))
	cancel()
	if p.Ledger != nil {
		p.Ledger.Add(map[string]any{"kind": "removeitem", "bot": character, "item_id": item,
			"reply": firstLines(raws), "removed": res.Removed, "left": res.Left, "where": where,
			"error": errText(rerr)})
	}
	if rerr != nil {
		if tbcmd.IsRefusal(rerr) {
			return 0, 0, fmt.Sprintf("item %d: remove refused: %s; nothing was removed", item, tbErrText(rerr, nil)), false, false
		}
		return 0, 0, fmt.Sprintf("item %d: the removal's answer was lost (%s), so the %d unit(s) it sent may be gone: nothing further is claimed for it", item, tbErrText(rerr, nil), want), true, false
	}
	if res.Removed != want {
		if res.Removed <= 0 {
			return 0, 0, fmt.Sprintf("item %d: the module removed no unit of the %d %s; nothing was removed", item, want, where), false, false
		}
		return res.Removed, 0, fmt.Sprintf("item %d: the module removed %d of the %d unit(s) %s; %d stayed", item, res.Removed, want, where, want-res.Removed), false, false
	}
	after, anote, aok := p.itemCount(ctx, character, item)
	if !aok {
		return res.Removed, 0, anote + fmt.Sprintf("; item %d: the removal of %d unit(s) is UNVERIFIED", item, res.Removed), false, false
	}
	if after != fresh-res.Removed {
		return res.Removed, 0, fmt.Sprintf("item %d: UNVERIFIED (the module removed %d unit(s) from a count of %d but the character carries %d)", item, res.Removed, fresh, after), false, false
	}
	if after < baseline {
		return res.Removed, 0, fmt.Sprintf("item %d: UNVERIFIED (the removal left %d unit(s), below the baseline %d)", item, after, baseline), false, false
	}
	return res.Removed, after - baseline, "", false, true
}

// carriedCounts reads the carried counts of the run's item ids once, at the
// character's run start: the same `.tb itemscan` inv= count the teardown resets
// against (equipment, bags and the reagent bank), in batches of the command's
// 40-id limit. Reading the whole set here is what keeps a loot or a use
// between two gives from becoming the baseline.
func (p *Provisioner) carriedCounts(ctx context.Context, character string, ids []uint32) (map[uint32]int, string, bool) {
	counts := make(map[uint32]int, len(ids))
	for start := 0; start < len(ids); start += 40 {
		end := start + 40
		if end > len(ids) {
			end = len(ids)
		}
		batch := ids[start:end]
		tctx, cancel := p.ctxOf(ctx)
		rep, err := p.TB.ItemScan(tctx, character, batch...)
		cancel()
		if err != nil {
			return nil, "the run baseline of " + character + " cannot be read (.tb itemscan: " + trimReason(err.Error()) + "); nothing is given", false
		}
		seen := make(map[uint32]bool, len(rep.Results))
		for _, r := range rep.Results {
			if !r.Exists {
				// The server holds no such item: the character carries none,
				// so the baseline is 0. The kit scan or the give names the
				// missing item in its own row.
				counts[r.Item] = 0
				seen[r.Item] = true
				continue
			}
			if !r.HasInv {
				return nil, fmt.Sprintf("the run baseline of %s cannot be read: item %d answered no inv= count", character, r.Item), false
			}
			counts[r.Item] = r.Inv
			seen[r.Item] = true
		}
		for _, item := range batch {
			if !seen[item] {
				return nil, fmt.Sprintf("the run baseline of %s cannot be read: item %d has no itemscan record", character, item), false
			}
		}
	}
	return counts, "", true
}

// pendingFromLedger reads a give's own answer out of this trial's ledger: the
// row the give wrote carries the server's reply even when the journal record
// of it could not be written or read at give time. It names the instances only
// from the row stamped with this pending record's grant id, and only when that
// row's reply names created= copies of the item on the character. A row with
// another grant id is another give's (two trials on one hire give the same item
// in the same shape, so character, item and units cannot tell them apart); a
// pending record with no matching stamped row is not resolved here.
func (p *Provisioner) pendingFromLedger(pg ItemGrant) ([]ItemGrant, bool) {
	if p.Ledger == nil || pg.Grant == 0 {
		return nil, false
	}
	want := grantStamp(pg.Grant)
	var matched []tbcmd.AddItemResult
	seen := map[string]bool{}
	for _, row := range p.Ledger.OfKind("additem") {
		if grantStampOf(row["grant"]) != want {
			continue
		}
		reply, _ := row["reply"].(string)
		for _, line := range strings.Split(reply, " / ") {
			res, ok, err := tbcmd.ParseAddItemAnswer([]string{line})
			if !ok || err != nil {
				continue
			}
			if !strings.EqualFold(res.Bot, pg.Character) || res.Item != pg.Item || len(res.Created) == 0 {
				continue
			}
			// The collector can report the same answer line twice: that is
			// one answer, not an ambiguity.
			key := strings.Join(res.Created, ";")
			if seen[key] {
				continue
			}
			seen[key] = true
			matched = append(matched, res)
		}
	}
	if len(matched) != 1 {
		return nil, false
	}
	grants := make([]ItemGrant, 0, len(matched[0].Created))
	for _, guid := range matched[0].Created {
		grants = append(grants, ItemGrant{Server: pg.Server, Character: pg.Character, CharGUID: pg.CharGUID, Run: pg.Run,
			Trial: pg.Trial, Repeat: pg.Repeat, Item: pg.Item, GUID: guid, Units: pg.Units, Baseline: pg.Baseline, Grant: nextGrant()})
	}
	return grants, true
}

// grantStamp is one grant id as an additem ledger row carries it. The id is a
// uint64 above 2^53, so a JSON number would lose its low bits when the ledger
// is read back; the decimal string form compares exactly.
func grantStamp(id uint64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatUint(id, 10)
}

// grantStampOf reads a ledger row's grant stamp; "" when it carries none.
func grantStampOf(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

// gearSlotKey is one worn slot's identity: the instance's GUID, else the item
// entry from a module that does not name instances.
func gearSlotKey(s tbcmd.GearSlot) string {
	if guid := canonGUID(s.GUID); guid != "" {
		return guid
	}
	if s.Item != 0 {
		return "item:" + fmt.Sprint(s.Item)
	}
	return ""
}

// sameDisplacedPiece reports that a worn slot is the piece a journal record
// names: the same instance, whichever spelling either side uses (the module's
// decimal counter and the full GUID text are one instance through
// instanceKey). An instance is what identifies a piece; the entry the read
// shows belongs to that instance and cannot make another copy match.
func sameDisplacedPiece(s tbcmd.GearSlot, guid string) bool {
	key := instanceKey(guid)
	return key != "" && instanceKey(s.GUID) == key
}

// gearSlotDiff lists the slots whose worn piece differs between the trial's
// pre-trial read and now, in slot order.
func gearSlotDiff(before, now map[int]tbcmd.GearSlot) []int {
	seen := map[int]bool{}
	var slots []int
	for slot := range before {
		seen[slot] = true
		slots = append(slots, slot)
	}
	for slot := range now {
		if !seen[slot] {
			slots = append(slots, slot)
		}
	}
	sort.Ints(slots)
	var out []int
	for _, slot := range slots {
		b, bok := before[slot]
		n, nok := now[slot]
		if gearSlotKey(b) != gearSlotKey(n) || !bok || !nok {
			out = append(out, slot)
		}
	}
	return out
}

// gearSlotsSummary renders slot -> instance for the ledger (empty is "").
func gearSlotsSummary(slots map[int]tbcmd.GearSlot) string {
	keys := make([]int, 0, len(slots))
	for slot := range slots {
		keys = append(keys, slot)
	}
	sort.Ints(keys)
	parts := make([]string, 0, len(keys))
	for _, slot := range keys {
		parts = append(parts, fmt.Sprintf("%d=%s", slot, gearSlotKey(slots[slot])))
	}
	return strings.Join(parts, " ")
}

// gearRecoveryPiece is one of a character's own pieces an earlier give
// displaced, kept durably while its journal record may be retired before a
// fresh gear read proves it worn again.
type gearRecoveryPiece struct {
	Item uint32 `json:"item"`
	Slot int    `json:"slot"`
	GUID string `json:"guid"`
}

// gearRecoveryFile is the sidecar a run start writes before it retires the
// records of an earlier give: the pieces those records' pre-give gear names.
// It outlives a crash between the item clear and the restore, so the next run
// still knows what to wear again.
type gearRecoveryFile struct {
	Server    string              `json:"server"`
	Character string              `json:"character"`
	Pieces    []gearRecoveryPiece `json:"pieces"`
}

// gearRecoveryPath is the sidecar's file, in the bench's state directory
// (ArenaStateDir), whatever --grants names: the recovery must outlive the
// journal path a run was given.
func gearRecoveryPath(server, character string) string {
	return filepath.Join(ArenaStateDir(), "gear-recovery-"+safeName(server)+"-"+safeName(character)+".json")
}

// loadGearRecovery reads the sidecar; found is false when there is none and
// the error is returned (not swallowed) when it exists but cannot be read: a
// recovery record that cannot be read must stop the run start.
func loadGearRecovery(path string) (rec gearRecoveryFile, found bool, err error) {
	raw, rerr := os.ReadFile(path)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return rec, false, nil
		}
		return rec, false, fmt.Errorf("%s: %w", path, rerr)
	}
	if uerr := json.Unmarshal(raw, &rec); uerr != nil {
		return rec, false, fmt.Errorf("%s: %w", path, uerr)
	}
	return rec, true, nil
}

// saveGearRecovery writes the sidecar in one rename, so a crash leaves the
// previous file whole.
func saveGearRecovery(path string, rec gearRecoveryFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// snapshotGearBeforeGive records the character's worn gear ONCE, before the
// trial's first item give, as the slot -> instance map the teardown proves the
// character's own gear back against. A read that fails fails the bot_items row
// closed: without it the teardown could not tell a restored character from one
// left empty (round 6). The first repeat's read is the trial's, never a later
// repeat's (which would already see the kit on).
func (p *Provisioner) snapshotGearBeforeGive(ctx context.Context, name string) map[string]any {
	key := strings.ToLower(strings.TrimSpace(name))
	if p.GearBefore == nil {
		p.GearBefore = map[string]map[int]tbcmd.GearSlot{}
	}
	if _, ok := p.GearBefore[key]; ok {
		return nil
	}
	slots, err := p.gearSlots(ctx, name)
	if err != nil {
		return rowOf("bot_items", false, nil, ".tb gear "+name+" show before the items: "+tbErrText(err, nil)+
			"; the trial's pre-trial gear cannot be recorded, so the teardown could not prove the character's own gear put back")
	}
	for _, slot := range slots {
		if slot.Item != 0 && strings.TrimSpace(slot.GUID) == "" {
			// Two copies of one entry are not distinguishable by the entry:
			// without the instance the teardown could call a replacement
			// copy the character's own and let the swap through.
			return rowOf("bot_items", false, nil, fmt.Sprintf(
				".tb gear %s show before the items: slot %d holds item %d with no instance, so the trial's pre-trial gear cannot be recorded and the teardown could not prove the character's own copy back",
				name, slot.Slot, slot.Item))
		}
	}
	p.GearBefore[key] = slots
	if p.Ledger != nil {
		p.Ledger.Add(map[string]any{"kind": "gear_before", "bot": name, "reply": gearSlotsSummary(slots)})
	}
	return nil
}

// restoreTrialGear is the teardown's last gear check: every slot of the
// trial's pre-trial snapshot must wear the same instance again. The pieces the
// kit journals did not restore (a lost record, a give the journal never saw)
// are put back here by their own instance. repair is false when the ordered
// undo failed: the snapshot pass then only reads and compares, because an
// equip could push out a piece the guarded undo deliberately left alone.
// When a slot still differs, ok is
// false and the evidence names the slot and the instance: the trial is INVALID
// and the sweep stops, because the next fight would start on a character whose
// own gear is not back.
func (p *Provisioner) restoreTrialGear(ctx context.Context, character string, before map[int]tbcmd.GearSlot, repair bool) (gearRestore, string) {
	if before == nil {
		// No pre-trial read was taken: nothing to prove. An EMPTY read is a
		// real snapshot (the character wore nothing) and is still checked: a
		// piece the clear left on is a difference.
		return gearRestored, ""
	}
	for slot, b := range before {
		if b.Item != 0 && strings.TrimSpace(b.GUID) == "" {
			return gearUnproved, fmt.Sprintf(
				"slot %d: the pre-trial gear read named no instance of item %d, so the character's own copy cannot be proved back",
				slot, b.Item)
		}
	}
	now, err := p.gearSlots(ctx, character)
	if err != nil {
		return gearUnproved, "the gear read after the teardown failed: " + tbErrText(err, nil)
	}
	diff := gearSlotDiff(before, now)
	if len(diff) == 0 {
		return gearRestored, ""
	}
	if !repair {
		// The ordered undo failed: the first read already proved the
		// difference, and a second read could only lose it.
		return gearMismatch, gearDiffText(before, now, diff)
	}
	repaired := map[int]bool{}
	emptied := map[int]bool{}
	for _, slot := range diff {
		want := canonGUID(before[slot].GUID)
		if want == "" {
			// The pre-trial read had this slot empty and a piece ended up
			// worn there (the bot's own item-push poll wears a bag piece it
			// picked up). Put it back into the bags by its instance: a worn
			// instance is the character's own piece or one of the bench's
			// journaled copies, and neither is ever destroyed here. The fresh
			// read below judges the slot.
			holder, occupied := now[slot]
			if !occupied || holder.Item == 0 || instanceKey(holder.GUID) == "" {
				continue
			}
			emptied[slot] = true
			ures, _, uerr := p.unequipBench(ctx, character, holder.GUID)
			if p.Ledger != nil {
				p.Ledger.Add(map[string]any{"kind": "gear_restore", "bot": character, "slot": slot,
					"item_guid": holder.GUID, "step": "unequip_a_piece_from_an_empty_slot",
					"result": ures.Result, "why": ures.Why, "error": errText(uerr)})
			}
			if uerr == nil && !ures.Moved() {
				// An explicit refusal changed nothing: the slot stays a
				// proved difference for the fallback when the proof read
				// fails. A lost answer keeps the mark: the move may have
				// landed and only the fresh read can tell.
				delete(emptied, slot)
			}
			continue
		}
		if _, worn := wornSlotByGUID(now, want); worn {
			continue
		}
		if s, occupied := now[slot]; occupied && s.Item != 0 {
			// A piece holds the destination the guarded undo did not move:
			// the module's equip names only the instance and may push the
			// holder into the bags with no record, so it is left for a human.
			continue
		}
		if slot >= 10 && slot <= 13 {
			// A ring or trinket item can go into either of two slots, and the
			// module's equip chooses: the destination cannot be proved empty.
			continue
		}
		if slot == 15 {
			if cur, occupied := now[16]; occupied {
				want16, expected := before[16]
				if !expected || gearSlotKey(cur) != gearSlotKey(want16) {
					// A two-hander would release an off hand the snapshot does
					// not name: never force it into the bags.
					continue
				}
			}
		}
		repaired[slot] = true
		eres, eerr := p.equipBench(ctx, character, want)
		if p.Ledger != nil {
			p.Ledger.Add(map[string]any{"kind": "gear_restore", "bot": character, "slot": slot,
				"item_guid": want, "result": eres.Result, "why": eres.Why, "error": errText(eerr)})
		}
		if eerr == nil && eres.Result != "equipped" {
			// An explicit refusal changed nothing: the slot stays a proved
			// difference for the fallback when the proof read fails.
			delete(repaired, slot)
		}
	}
	if len(repaired) == 0 && len(emptied) == 0 {
		// Nothing was sent: the first read's difference stands, and no
		// second read may replace it with an unproved state.
		return gearMismatch, gearDiffText(before, now, diff)
	}
	after, err := p.gearSlots(ctx, character)
	if err != nil {
		var left []int
		for _, slot := range diff {
			if !repaired[slot] && !emptied[slot] {
				left = append(left, slot)
			}
		}
		if len(left) > 0 {
			return gearMismatch, gearDiffText(before, now, left) + "; the gear read after the repair failed: " + tbErrText(err, nil)
		}
		return gearUnproved, "the gear read that must prove the character's own gear is back failed: " + tbErrText(err, nil)
	}
	diff = gearSlotDiff(before, after)
	if len(diff) == 0 {
		return gearRestored, ""
	}
	return gearMismatch, gearDiffText(before, after, diff)
}

// gearDiffText renders the slots that differ for the teardown's evidence.
func gearDiffText(before, after map[int]tbcmd.GearSlot, diff []int) string {
	parts := make([]string, 0, len(diff))
	for _, slot := range diff {
		want := gearSlotKey(before[slot])
		got := "empty"
		if s, ok := after[slot]; ok && gearSlotKey(s) != "" {
			got = gearSlotKey(s)
		}
		if want == "" {
			parts = append(parts, fmt.Sprintf("slot %d: gear shows instance %s, but the pre-trial read had the slot empty", slot, got))
			continue
		}
		parts = append(parts, fmt.Sprintf("slot %d: instance %s is not worn (gear shows %s)", slot, want, got))
	}
	return strings.Join(parts, "; ")
}

// gearRestore is the outcome of the teardown's gear check: the snapshot is
// worn again, a slot is still different (the sweep stops), or a read failed
// and nothing was proved either way (the trial is INVALID, the sweep runs on).
type gearRestore int

const (
	gearRestored gearRestore = iota
	gearMismatch
	gearUnproved
)

// restoreKitWear puts the hire's own gear back before any item reset. The kit
// moves are undone NEWEST first, the exact reverse of the order that put them
// on: a repeat provisions the kit again over the copy the repeat before had
// just worn, so an older-first undo would put an older piece back over a newer
// one and leave the hire's own piece in the bags. Each record is proved by a
// fresh `.tb gear show` BEFORE anything is touched: the bench's copy must be
// the instance worn, and the slot the displaced piece goes back into must hold
// nothing else. A copy that is not worn, a slot an unrelated replacement now
// occupies, or an unreadable gear read leaves that piece alone and reports it,
// never a blind unequip or equip. After the undo the hire's own pieces are read
// again and must be worn, so a restore cannot report success with the original
// still bagged. Each step clears its mark in the journal only after the server
// confirmed it, so a retry after a partial failure never acts on a piece twice.
func (p *Provisioner) restoreKitWear(ctx context.Context, character string) (bool, []string) {
	grants, err := p.grantsFor(character).forCharacter(p.Server, character)
	if err != nil {
		return false, []string{"item grants unreadable: " + err.Error()}
	}
	var kit []ItemGrant
	for _, g := range grants {
		if grantHasKitMove(g) {
			kit = append(kit, g)
		}
	}
	if len(kit) == 0 {
		return true, nil
	}
	kitOrder := func(g ItemGrant) uint64 {
		if g.Seq != 0 {
			return g.Seq
		}
		return g.Grant
	}
	sort.SliceStable(kit, func(i, j int) bool { return kitOrder(kit[i]) > kitOrder(kit[j]) })
	// The hire's own pieces are the displaced instances no record names as a
	// kit copy: those are what the undo must prove worn at the end.
	bench := map[string]bool{}
	for _, g := range grants {
		if strings.TrimSpace(g.GUID) != "" {
			bench[strings.ToLower(g.GUID)] = true
		}
	}
	var originals []string
	seenOriginal := map[string]bool{}
	addOriginal := func(guid string) {
		guid = strings.ToLower(strings.TrimSpace(guid))
		if guid != "" && !bench[guid] && !seenOriginal[guid] {
			seenOriginal[guid] = true
			originals = append(originals, guid)
		}
	}
	for _, g := range kit {
		addOriginal(g.Displaced)
		addOriginal(g.DisplacedOffhand)
		// The pre-give worn slots are the same proof for a record whose
		// displaced piece arrived with a lost read: every own piece they name
		// must be worn again at the end.
		for _, old := range g.GearBefore {
			addOriginal(old)
		}
	}
	ok := true
	var notes []string
	// A record's pre-give worn slots are the only durable evidence of what
	// its give could have displaced; they are cleared only once the whole
	// restore is proved (below), so a crash or a failed proof leaves the
	// next run the note it needs.
	var clearAfter []ItemGrant
	fail := func(format string, args ...any) {
		ok = false
		notes = append(notes, fmt.Sprintf(format, args...))
	}
	for _, g := range kit {
		// A record that names no instance cannot be proved off the body, and
		// no read can look it up: the proof fails with its own note before
		// anything is read or moved for it.
		if instanceKey(g.GUID) == "" {
			fail("item %d: kit copy has no recorded instance, so the restore cannot prove it off", g.Item)
			continue
		}
		slots, serr := p.gearSlots(ctx, character)
		if serr != nil {
			fail("item %d (instance %s): the gear read that must prove what the character wears failed (%s); nothing is touched",
				g.Item, g.GUID, tbErrText(serr, nil))
			continue
		}
		_, isWorn := wornSlotByGUID(slots, g.GUID)
		worn, displaced, offhand := g.Worn, g.Displaced, g.DisplacedOffhand
		if !worn && !g.EquipPending && len(g.GearBefore) > 0 {
			// The read after this give was lost (or the process died before
			// the teardown): the record names the worn slots read just before
			// it. A fresh gear read is the answer — the give's copy worn means
			// it pushed out that slot's pre-give instance; a copy still in the
			// bags displaced nothing.
			slot, found := wornSlotByGUID(slots, g.GUID)
			if !found && displaced == "" && offhand == "" {
				// The copy is not worn, so it displaced nothing; the note
				// still waits for the restore's own proof, because a copy
				// that was equipped and later replaced reads the same here.
				clearAfter = append(clearAfter, g)
				continue
			}
			// A copy already off the body while an earlier pass still owes its
			// displaced piece goes on to that put-back below, into the slot the
			// record's EquipSlot names: a replay after a refused put-back must
			// not drop the piece.
			if found {
				worn = true
				g.EquipSlot = slot + 1
				if displaced == "" {
					if old := gearBeforeAt(g.GearBefore, slot); old != "" && !bench[strings.ToLower(old)] {
						if _, still := wornSlotByGUID(slots, old); !still {
							displaced = old
						}
					}
				}
				if offhand == "" && slot != 16 {
					if old := gearBeforeAt(g.GearBefore, 16); old != "" && !bench[strings.ToLower(old)] {
						if _, still := wornSlotByGUID(slots, old); !still {
							offhand = old
						}
					}
				}
				if merr := p.grantsFor(character).markKit(p.Server, character, g.Item, g.GUID, true, slot, displaced, offhand); merr != nil {
					fail("item %d (instance %s): the resolved give cannot be recorded for the teardown (%s)",
						g.Item, g.GUID, merr)
					continue
				}
			}
		}
		if g.EquipPending {
			// The equip's answer was lost; the server moved the pieces before
			// the answer existed. The fresh gear read is the answer: a piece
			// it still shows worn was never displaced, so that record is
			// cleared. A piece it does not show worn stays recorded, and
			// putBack below proves its own restore by its own gear read.
			if isWorn {
				worn = true
			} else {
				worn = false
				if displaced != "" {
					if _, still := wornSlotByGUID(slots, displaced); still {
						displaced = ""
					}
				}
				if offhand != "" {
					if _, still := wornSlotByGUID(slots, offhand); still {
						offhand = ""
					}
				}
				// The send's outcome is settled (the copy is not worn); only
				// the pieces this read did not prove stay in the record.
				if merr := p.grantsFor(character).markKit(p.Server, character, g.Item, g.GUID, false, -1, displaced, offhand); merr != nil {
					fail("item %d (instance %s): the lost equip did not land but its restore record cannot be settled (%s)",
						g.Item, g.GUID, merr)
					continue
				}
			}
		}
		destSlot := -1
		if g.EquipSlot > 0 {
			destSlot = g.EquipSlot - 1
		}
		if worn {
			slot, found := wornSlotByGUID(slots, g.GUID)
			if !found {
				// The record says the copy went on; the fresh read does not
				// show it worn. It is in the bags (a give whose equip never
				// landed) or already gone, and either way it is the bench's
				// copy: destroy it by its own instance, wherever it lies. This
				// is the round-6b leftover (7921 instance 1580, 9359 instance
				// 1577 in the hire's bags), which made every later trial fail
				// its setup.
				removed, unsupported, rnote, rok := p.removeItemInstance(ctx, character, g.Item, g.GUID,
					"the bench's copy the gear read does not show worn")
				if p.Ledger != nil {
					p.Ledger.Add(map[string]any{"kind": "kit_restore", "bot": character, "item_id": g.Item,
						"item_guid": g.GUID, "step": "remove_the_copy_not_worn", "removed": removed, "ok": rok,
						"error": rnote})
				}
				switch {
				case unsupported:
					// Without the instance form the bags-only removal cannot
					// tell this copy from another of the same item: keep the
					// record for a human.
					fail("item %d (instance %s): the gear read does not show the bench's copy worn and the module has no instance form, so it cannot be proved removed: %s",
						g.Item, g.GUID, rnote)
					continue
				case !rok:
					fail("item %d (instance %s): %s", g.Item, g.GUID, rnote)
					continue
				}
				if merr := p.grantsFor(character).markKit(p.Server, character, g.Item, g.GUID, false, -1, displaced, offhand); merr != nil {
					fail("item %d (instance %s): the copy is gone but its record cannot be settled (%s)", g.Item, g.GUID, merr)
					continue
				}
				worn = false
			}
			if worn {
				destSlot = slot
				if displaced == "" {
					// The read after the give was lost: the pre-give worn slots on
					// the record still name the instance this give's copy pushed
					// out.
					if old := gearBeforeAt(g.GearBefore, destSlot); old != "" && !bench[strings.ToLower(old)] {
						if _, still := wornSlotByGUID(slots, old); !still {
							displaced = old
						}
					}
				}
				if offhand == "" && destSlot != 16 {
					if old := gearBeforeAt(g.GearBefore, 16); old != "" && !bench[strings.ToLower(old)] {
						if _, still := wornSlotByGUID(slots, old); !still {
							offhand = old
						}
					}
				}
				// Destroy the bench's worn copy in place: an unequip would put it
				// in the bags, where the bot's own item-push poll would put it
				// straight back on and the slot would never be free for the
				// displaced piece.
				removed, unsupported, rnote, rok := p.removeItemInstance(ctx, character, g.Item, g.GUID, "the bench's worn kit copy")
				if p.Ledger != nil {
					p.Ledger.Add(map[string]any{"kind": "kit_restore", "bot": character, "item_id": g.Item,
						"item_guid": g.GUID, "step": "remove_instance", "removed": removed, "ok": rok,
						"error": rnote})
				}
				switch {
				case unsupported:
					// A module without the instance form can only unequip, and the
					// bot's own re-equip poll races that move: the copy may be
					// back on before the displaced piece is put back, so the
					// restore is never claimed proved.
					ok = false
					notes = append(notes, "UNPROVEN: "+rnote)
					if !p.unequipOrSwapBenchKit(ctx, character, g, destSlot, displaced, fail, &notes) {
						continue
					}
				case !rok:
					// Never mark proven on a refused remove; still fall back
					// to unequip/swap so the hire's own gear is restored and
					// verified by re-reading the worn list.
					fail("item %d (instance %s): %s", g.Item, g.GUID, rnote)
					if !p.unequipOrSwapBenchKit(ctx, character, g, destSlot, displaced, fail, &notes) {
						continue
					}
				}
				if merr := p.grantsFor(character).markKit(p.Server, character, g.Item, g.GUID, false, -1, displaced, offhand); merr != nil {
					notes = append(notes, fmt.Sprintf("item %d (instance %s): the copy is off but its record cannot be cleared (%s)", g.Item, g.GUID, merr))
				}
				after, aerr := p.gearSlots(ctx, character)
				if aerr != nil {
					fail("item %d: the gear read before the displaced piece goes back failed (%s); nothing is put back", g.Item, tbErrText(aerr, nil))
					continue
				}
				if destSlot >= 0 {
					if s, occupied := after[destSlot]; occupied && strings.TrimSpace(s.GUID) != "" {
						// The bench's copy is gone and something is worn in the
						// slot again: the bot's item-push poll re-wears the
						// hire's own piece the moment the slot frees (smoke 6,
						// 2026-12-04, row 1: slot 4 held instance 18820, the
						// hire's own robe, again). When the slot holds the
						// record's displaced instance, or the pre-give instance
						// of that slot, the own piece is back: the put-back
						// below proves it worn and clears the record. Any other
						// occupant is an unrelated replacement, kept for a
						// human.
						own := displaced
						if own == "" {
							own = gearBeforeAt(g.GearBefore, destSlot)
						}
						if !sameDisplacedPiece(s, own) {
							fail("item %d: slot %d now holds instance %s, which this record never moved; nothing is put back",
								g.Item, destSlot, s.GUID)
							continue
						}
						if displaced == "" {
							displaced = own
						}
					}
				}
				slots = after
			}
		}
		// putBack wears the displaced piece again, but only into a slot this
		// record emptied and only when the module moved no other piece for it.
		putBack := func(what, guid string, slot int) bool {
			if strings.TrimSpace(guid) == "" {
				return true
			}
			if _, worn := wornSlotByGUID(slots, guid); worn {
				return true // already back on (a retry after the journal write failed)
			}
			if slot < 0 {
				// No recorded slot to prove empty: the module's equip-by-guid
				// would put the piece into its natural slot and may push out
				// whatever holds it, moving a piece this record never moved.
				fail("item %d: %s %s has no recorded slot, so the bench cannot prove its place is free; nothing is put back",
					g.Item, what, guid)
				return false
			}
			if s, occupied := slots[slot]; occupied && strings.TrimSpace(s.GUID) != "" {
				fail("item %d: %s %s belongs in slot %d, which holds instance %s; nothing is put back",
					g.Item, what, guid, slot, s.GUID)
				return false
			}
			eres, eerr := p.equipBench(ctx, character, guid)
			if p.Ledger != nil {
				p.Ledger.Add(map[string]any{"kind": "kit_restore", "bot": character, "item_id": g.Item,
					"item_guid": guid, "step": "equip_" + strings.ReplaceAll(what, " ", "_"), "result": eres.Result, "why": eres.Why,
					"error": errText(eerr)})
			}
			if eerr != nil || eres.Result != "equipped" {
				why := ""
				if eerr != nil {
					why = tbErrText(eerr, nil)
				} else if eres.Why != "" {
					why = eres.Why
				} else {
					why = "no reason"
				}
				fail("item %d: %s %s cannot be worn again: %s", g.Item, what, guid, why)
				return false
			}
			if eres.HasDisplaced && strings.TrimSpace(eres.Displaced) != "" {
				fail("item %d: putting %s %s back pushed instance %s out of its slot (an unrelated piece); the record stays for a human",
					g.Item, what, guid, eres.Displaced)
				return false
			}
			read, rerr := p.gearSlots(ctx, character)
			if rerr != nil {
				fail("item %d: the gear read after %s %s went back failed (%s)", g.Item, what, guid, tbErrText(rerr, nil))
				return false
			}
			if _, worn := wornSlotByGUID(read, guid); !worn {
				fail("item %d: %s %s answered equipped but the gear read does not show it worn", g.Item, what, guid)
				return false
			}
			slots = read
			return true
		}
		if displaced != "" && putBack("the displaced piece", displaced, destSlot) {
			if merr := p.grantsFor(character).markKitRestored(p.Server, character, g.Item, g.GUID, true, false); merr != nil {
				notes = append(notes, fmt.Sprintf("item %d (instance %s): the displaced piece is worn but its record cannot be cleared (%s)", g.Item, g.GUID, merr))
			}
		}
		if offhand != "" && putBack("the displaced off-hand", offhand, kitSlotIndex("off_hand")) {
			if merr := p.grantsFor(character).markKitRestored(p.Server, character, g.Item, g.GUID, false, true); merr != nil {
				notes = append(notes, fmt.Sprintf("item %d (instance %s): the off-hand is worn but its record cannot be cleared (%s)", g.Item, g.GUID, merr))
			}
		}
		if len(g.GearBefore) > 0 {
			clearAfter = append(clearAfter, g)
		}
	}
	// The undo is only done when the worn list is re-read and proves the
	// bench's kit items are off and the hire's own pieces are worn again.
	if len(originals) > 0 || len(kit) > 0 {
		slots, serr := p.gearSlots(ctx, character)
		if serr != nil {
			fail("the gear read that must prove the hire's own pieces are worn failed (%s)", tbErrText(serr, nil))
		} else {
			for _, guid := range originals {
				if _, worn := wornSlotByGUID(slots, guid); !worn {
					fail("the hire's own piece %s is not worn after the restore", guid)
				}
			}
			for _, g := range kit {
				if instanceKey(g.GUID) == "" {
					// Already failed before the moves: nothing was read or
					// touched for it, and the note is in the evidence once.
					continue
				}
				if _, worn := wornSlotByGUID(slots, g.GUID); worn {
					fail("item %d (instance %s): still worn after the restore", g.Item, g.GUID)
				}
			}
		}
	}
	// Only now, with the restore proved, does each record's pre-give note go:
	// a failure above keeps it for the next run instead of retiring the only
	// evidence of the slots that give could have changed.
	if ok {
		for _, g := range clearAfter {
			if merr := p.grantsFor(character).clearGearBefore(p.Server, character, g.Item, g.GUID); merr != nil {
				fail("item %d (instance %s): the pre-give gear note cannot be cleared (%s)", g.Item, g.GUID, merr)
			}
		}
	}
	return ok, notes
}

// unequipOrSwapBenchKit moves a worn kit copy off the body when removeitem is
// unsupported or refused: it tries `.tb unequip` first, and if that fails and
// a displaced original piece is recorded, equips the original via the swap path.
func (p *Provisioner) unequipOrSwapBenchKit(ctx context.Context, character string, g ItemGrant, destSlot int, displaced string, fail func(string, ...any), notes *[]string) bool {
	ures, ulines, uerr := p.unequipBench(ctx, character, g.GUID)
	if p.Ledger != nil {
		p.Ledger.Add(map[string]any{"kind": "kit_restore", "bot": character, "item_id": g.Item,
			"item_guid": g.GUID, "step": "unequip", "result": ures.Result, "why": ures.Why,
			"reply": firstLines(ulines), "error": errText(uerr)})
	}
	switch {
	case uerr == nil && ures.Moved():
		return true
	case uerr == nil && ures.Why == "not-worn":
		return true
	case uerr == nil && ures.Why == "no-such-item":
		*notes = append(*notes, fmt.Sprintf("item %d (instance %s): the bench's copy is no longer on the character", g.Item, g.GUID))
		return true
	}
	if strings.TrimSpace(displaced) != "" && destSlot >= 0 {
		// Re-read worn gear first: if an aborted unequip actually landed, or
		// the bot's item-push poll put another piece into destSlot, never
		// swap blindly and displace a piece this record never moved.
		curSlots, cerr := p.gearSlots(ctx, character)
		if cerr == nil {
			if _, kitStillWorn := wornSlotByGUID(curSlots, g.GUID); !kitStillWorn {
				return true
			}
			cur, occ := curSlots[destSlot]
			if occ && sameDisplacedPiece(cur, g.GUID) {
				eres, eerr := p.equipBench(ctx, character, displaced)
				if p.Ledger != nil {
					p.Ledger.Add(map[string]any{"kind": "kit_restore", "bot": character, "item_id": g.Item,
						"item_guid": displaced, "step": "swap_displaced", "result": eres.Result, "why": eres.Why,
						"error": errText(eerr)})
				}
				if eerr == nil && eres.Result == "equipped" {
					if eres.HasDisplaced && strings.TrimSpace(eres.Displaced) != "" &&
						!sameDisplacedPiece(tbcmd.GearSlot{GUID: eres.Displaced}, g.GUID) {
						fail("item %d: swapping %s back displaced instance %s instead of the kit copy %s; left for a human",
							g.Item, displaced, eres.Displaced, g.GUID)
						return false
					}
					if eres.HasDisplacedOffhand && strings.TrimSpace(eres.DisplacedOffhand) != "" {
						fail("item %d: swapping %s back displaced off-hand instance %s; left for a human",
							g.Item, displaced, eres.DisplacedOffhand)
						return false
					}
					after, aerr := p.gearSlots(ctx, character)
					if aerr == nil {
						_, kitStillWorn := wornSlotByGUID(after, g.GUID)
						ownSlot, ownWorn := wornSlotByGUID(after, displaced)
						if !kitStillWorn && ownWorn && ownSlot == destSlot {
							return true
						}
					}
				}
			}
		}
	}
	if uerr != nil {
		fail("item %d (instance %s): the bench's worn copy cannot be unequipped: %s", g.Item, g.GUID, tbErrText(uerr, ulines))
		return false
	}
	why := ures.Why
	if why == "" {
		why = "no reason"
	}
	fail("item %d (instance %s): the module did not take the bench's copy off (%s); left in place", g.Item, g.GUID, why)
	return false
}

// clearGivenReplayed is ClearGiven for a setup's leftover check. When the clear
// fails on the character's own gear (a piece the journal says to put back is
// not worn, or the character is not raised), the journal is replayed once more
// before the setup is declared failed: ClearGiven raises the character first,
// and a second pass puts back what the first could not. A refusal that is not
// the character's gear (a pending give, an unreadable journal) and a character
// that cannot be raised are reported at once, with no second pass.
func (p *Provisioner) clearGivenReplayed(ctx context.Context, name string) (string, bool) {
	ev, ok := p.ClearGiven(ctx, name)
	if ok || !p.isBench(name) || pendingGrantIn(ev) || grantsUnreadable(ev) || notRaisedIn(ev) {
		return ev, ok
	}
	// The replay is a fresh attempt: the stuck mark of the first pass (a fight
	// that could not be ended) is lifted so the replay tries the fight end once
	// more, and marks the character again when it fails again.
	p.clearStuck(name)
	again, okAgain := p.ClearGiven(ctx, name)
	if p.Ledger != nil {
		p.Ledger.Add(map[string]any{"kind": "journal_replay", "bot": name, "ok": okAgain,
			"evidence": again, "first": ev})
	}
	return again, okAgain
}

// notRaisedIn reports the evidence of a bench character that could not be
// raised (ClearGiven's own refusal or a gear step's botNotRaised).
func notRaisedIn(evidence string) bool {
	return strings.Contains(evidence, "cannot be revived")
}

// ClearGiven clears the items a trial gave character and reports one line; ok
// is false when any item could not be proved handled.
//
// Two rules meet here. The bench characters named in the slots file are
// bench-owned accounts on a test server, so whatever they carry is bench
// property. For such a character the clear RESETS: every item id this run gave
// (baseline.go's Given set, marked when the give was sent) goes back to its run
// baseline, the carried count read before the run's first give of that id. It
// destroys the recorded instances by their own GUID, worn or bagged, with the
// module's instance form `.tb removeitem <character> guid <instance>` (an
// unequip would hand a worn piece to the bot's own re-equip poll), then
// removes any remaining units above the baseline by item id; it never goes
// below the baseline and never acts on an item id the run did not give. The
// run baseline replaces the exact-count rule: a used stack (20 given, 9 left)
// and a kit piece whose give displaced the hire's own piece (one bench copy
// worn, one own copy bagged) both return to the baseline; the kit restore runs
// first (restoreKitWear).
//
// A character outside the slots file keeps the exact-count rule: each grant
// names one instance the module's own answer said the give created, and the
// item is cleared only because the character carried none of it before that
// give (baseline 0). The removal destroys each recorded instance by its own
// GUID, worn or bagged; a give that merged into an existing stack (no created
// instance) is removed by item id instead. The count is read back before and
// after; a count that no longer equals baseline+units means units the bench
// did not create may be in there, so the item is left and reported, never
// guessed at. A module without the guid form falls back to unequip then
// id-based removal, and the clear reports unproven. A recorded instance the
// character no longer holds is retired (it is gone). An unanswered pending
// record whose item the character no longer carries is retired (there is
// nothing left to name or remove); one whose give answer this trial's ledger
// kept is recorded from that answer and cleared; one whose item is still
// carried and has no kept answer stays and blocks the clear.
func (p *Provisioner) ClearGiven(ctx context.Context, character string) (string, bool) {
	// A bench character the state reads dead is raised before anything is put
	// back or removed on it. One that cannot be raised keeps every record: no
	// move is sent, and the next setup raises it and replays the journal.
	if p.isBench(character) {
		rctx, rcancel := p.ctxOf(ctx)
		why := p.raiseBench(rctx, character, false)
		rcancel()
		if why != "" {
			return character + " is dead and cannot be revived (" + why + "): its records are kept and nothing is put back or removed", false
		}
	}
	// The hire's own gear goes back before any count changes: the bench's
	// worn copy off by its instance, the piece it displaced back on. A
	// restore that is not proved never stops the clear: every given copy is
	// destroyed by its own instance, which is the bench's whatever the
	// character's own gear does, and a copy left behind here is what made
	// every later trial on the character fail its setup in the round-6b
	// sweep. The restore's notes stay in the evidence, and `restored` still
	// decides whether the clear may be called proved.
	restored, restoreNotes := p.restoreKitWear(ctx, character)
	if p.isBench(character) {
		ev, ok := p.clearBench(ctx, character, restoreNotes, restored)
		return ev, ok && restored
	}
	pending, perr := p.grantsFor(character).pendingFor(p.Server, character)
	if perr != nil {
		return "item grants unreadable: " + perr.Error(), false
	}
	grants, err := p.grantsFor(character).forCharacter(p.Server, character)
	if err != nil {
		return "item grants unreadable: " + err.Error(), false
	}
	allOK := true
	notes := append([]string{}, restoreNotes...)
	if len(pending) > 0 {
		// A pending record says a give was sent and never answered. When the
		// character no longer carries any unit of its item, there is nothing
		// left to take back: the record is retired (it names no copy, and no
		// copy is there). While the item is still carried, no instance can be
		// named for it, so the record stays and the clear cannot certify these
		// bags.
		var keep []ItemGrant
		retired, recovered := 0, 0
		for _, pg := range pending {
			// A give whose answer this trial already saw (the ledger row the
			// give wrote) is resolvable now: the answer names its instances,
			// so the pending record becomes a normal grant this clear handles.
			if gs, ok := p.pendingFromLedger(pg); ok {
				if rerr := p.grantsFor(pg.Character).resolvePending(pg, gs); rerr != nil {
					allOK = false
					notes = append(notes, fmt.Sprintf("item %d: the give's answer is in the ledger but its instances cannot be recorded (%s); the pending record stays", pg.Item, rerr))
					keep = append(keep, pg)
					continue
				}
				recovered++
				continue
			}
			now, _, ok := p.itemCount(ctx, character, pg.Item)
			if ok && now == 0 && pg.Baseline == 0 {
				if derr := p.grantsFor(pg.Character).dropPending(pg); derr != nil {
					allOK = false
					notes = append(notes, "an unanswered pending grant whose item is not carried cannot be retired: "+derr.Error())
					keep = append(keep, pg)
					continue
				}
				retired++
				continue
			}
			keep = append(keep, pg)
		}
		if recovered > 0 {
			notes = append(notes, fmt.Sprintf("recorded %d unresolved pending grant(s) from the give's own answer in the ledger", recovered))
			if g2, gerr := p.grantsFor(character).forCharacter(p.Server, character); gerr == nil {
				grants = g2
			}
		}
		if retired > 0 {
			notes = append(notes, fmt.Sprintf("retired %d unanswered pending grant(s) whose item the character no longer carries", retired))
		}
		pending = keep
		if len(pending) > 0 {
			allOK = false
			notes = append(notes, "an unresolved pending grant blocks the clear ("+describePending(pending)+"): no copy of it can be named, so it is left in place")
		}
	}
	if len(grants) == 0 {
		return formatClearSummary(0, notes), allOK && restored
	}
	// One pass per item: its grants all come from one give (no give is made
	// while the item is carried), so they share Units and Baseline.
	byItem := map[uint32][]ItemGrant{}
	var ids []uint32
	for _, g := range grants {
		if _, ok := byItem[g.Item]; !ok {
			ids = append(ids, g.Item)
		}
		byItem[g.Item] = append(byItem[g.Item], g)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	cleared := 0
	var settled []ItemGrant
	for _, item := range ids {
		itemGrants := byItem[item]
		units, baseline := itemGrants[0].Units, itemGrants[0].Baseline
		consistent := units > 0 && baseline == 0
		for _, g := range itemGrants[1:] {
			if g.Units != units || g.Baseline != baseline {
				consistent = false
			}
		}
		if !consistent {
			allOK = false
			notes = append(notes, fmt.Sprintf("item %d: the records do not name one give with a zero baseline (%d unit(s), baseline %d); left in place", item, units, baseline))
			continue
		}
		now, note, ok := p.itemCount(ctx, character, item)
		if !ok {
			allOK = false
			notes = append(notes, note)
			continue
		}
		if now == 0 {
			// Nothing of the item is carried: every recorded instance is gone.
			settled = append(settled, itemGrants...)
			continue
		}
		// The count proves every unit is the bench's only while it is exactly
		// what the give put there. A lower count means units left the stack
		// (the hire drank a potion); a higher one means units arrived (a
		// loot or a mail). Both can hide units the bench did not create: a
		// stack with three used and one looted reads like a whole one, so it
		// is left in place and reported, never guessed at.
		if now != baseline+units {
			allOK = false
			notes = append(notes, fmt.Sprintf("item %d: the character carries %d unit(s) where the give put %d on top of %d; the count no longer proves every unit is the bench's (units used or added since), so the item is left in place",
				item, now, units, baseline))
			continue
		}
		// Destroy every recorded instance in place, worn or bagged: an
		// unequip would hand the piece to the bot's own re-equip poll, and a
		// bag-only removal would then find nothing (Forever #302).
		named := make([]ItemGrant, 0, len(itemGrants))
		for _, grant := range itemGrants {
			if strings.TrimSpace(grant.GUID) != "" {
				named = append(named, grant)
			}
		}
		if len(named) > 0 {
			removed, unsupported, rok, rnote := p.removeRecordedInstances(ctx, character, item, named, "the give sent")
			if unsupported {
				// A module without the instance form can only unequip then
				// remove by id. Try it so the bags are as clean as the module
				// allows, but never claim the clear proved: the bot's own
				// re-equip poll races the unequip.
				allOK = false
				notes = append(notes, rnote)
				moved := true
				for _, grant := range named {
					ures, _, uerr := p.unequipBench(ctx, character, grant.GUID)
					p.Ledger.Add(map[string]any{"kind": "unequip", "bot": character, "item_id": item,
						"item_guid": grant.GUID, "result": ures.Result, "why": ures.Why, "error": errText(uerr)})
					if uerr != nil {
						allOK, moved = false, false
						notes = append(notes, fmt.Sprintf("item %d (instance %s): unequip by instance refused: %s; left in place",
							item, grant.GUID, tbErrText(uerr, nil)))
						continue
					}
					if !ures.Moved() && ures.Why != "not-worn" {
						allOK, moved = false, false
						why := ures.Why
						if why == "" {
							why = "no reason"
						}
						notes = append(notes, fmt.Sprintf("item %d (instance %s): the module did not move it to the bags (%s); left in place",
							item, grant.GUID, why))
					}
				}
				if !moved {
					continue
				}
				if note, ok := p.removeAbove(ctx, character, item, baseline, units, "the give sent"); !ok {
					allOK = false
					notes = append(notes, note)
					continue
				}
				settled = append(settled, itemGrants...)
				cleared++
				continue
			}
			if !rok {
				allOK = false
				notes = append(notes, rnote)
				continue
			}
			after, anote, aok := p.itemCount(ctx, character, item)
			if !aok {
				allOK = false
				notes = append(notes, anote+fmt.Sprintf("; item %d: the removal of %d unit(s) is UNVERIFIED", item, removed))
				continue
			}
			if after != baseline {
				allOK = false
				notes = append(notes, fmt.Sprintf("item %d: UNVERIFIED (the %d recorded unit(s) are destroyed but the character carries %d, not the baseline %d)",
					item, removed, after, baseline))
				continue
			}
			settled = append(settled, itemGrants...)
			cleared++
			continue
		}
		// No instance named (a merged give): the units can only be in the bags.
		// The answer is not the proof: the carried count must be back at the
		// baseline, and an unreadable read-back leaves the record in place.
		if note, ok := p.removeAbove(ctx, character, item, baseline, units, "the give sent"); !ok {
			allOK = false
			notes = append(notes, note)
			continue
		}
		settled = append(settled, itemGrants...)
		cleared++
	}
	if restored {
		if err := p.retireGrants(settled); err != nil {
			allOK = false
			notes = append(notes, "item grants not retired: "+err.Error())
		}
	} else if len(settled) > 0 {
		// The copies are gone, but the record also carries the piece they
		// displaced, which this restore could not prove back: keep it for the
		// next run (and a human) instead of retiring the only evidence.
		allOK = false
		notes = append(notes, "the item grants stay until the kit restore is proved")
	}
	return formatClearSummary(cleared, notes), allOK && restored
}

// leftoverGrantUnits reports whether character still carries units of an
// item any grant record (or unresolved pending record) names, above that
// record's baseline: the copies a failed clear left behind. A record whose
// units are back at its baseline is settled, even when the same clear could
// not prove the character's own gear restored; an unreadable read or journal
// fails closed.
func (p *Provisioner) leftoverGrantUnits(ctx context.Context, character string) bool {
	grants, err := p.grantsFor(character).forCharacter(p.Server, character)
	if err != nil {
		return true
	}
	pending, perr := p.grantsFor(character).pendingFor(p.Server, character)
	if perr != nil {
		return true
	}
	baseline := map[uint32]int{}
	for item, base := range p.runBaseline().Given(character) {
		baseline[item] = base
	}
	for _, g := range grants {
		if old, ok := baseline[g.Item]; !ok || g.Baseline < old {
			baseline[g.Item] = g.Baseline
		}
	}
	for _, pg := range pending {
		if old, ok := baseline[pg.Item]; !ok || pg.Baseline < old {
			baseline[pg.Item] = pg.Baseline
		}
	}
	for item, base := range baseline {
		now, _, ok := p.itemCount(ctx, character, item)
		if !ok || now > base {
			return true
		}
	}
	return false
}

// clearBench resets every item id this run gave on one bench character to its
// run baseline (see ClearGiven's rule). Only the baseline store's Given set is
// touched: an item id the run did not give, and a character outside the slots
// file (ClearGiven sends those to the exact-count rule), is never acted on.
func (p *Provisioner) clearBench(ctx context.Context, character string, restoreNotes []string, restored bool) (string, bool) {
	given := p.runBaseline().Given(character)
	if len(given) == 0 {
		return formatClearSummary(0, restoreNotes), true
	}
	ids := make([]uint32, 0, len(given))
	for item := range given {
		ids = append(ids, item)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	allOK := true
	cleared, removed := 0, 0
	notes := append([]string{}, restoreNotes...)
	for _, item := range ids {
		baseline := given[item]
		now, note, ok := p.itemCount(ctx, character, item)
		if !ok {
			allOK = false
			notes = append(notes, note)
			continue
		}
		if now > baseline {
			// Destroy this run's recorded instances in place: an unequip would
			// hand a worn piece to the bot's own re-equip poll, and a bag-only
			// removal would then find nothing (#302). A worn copy is one unit,
			// so it always goes first; a bagged instance is destroyed only
			// while the whole give's units may go, because the stack it names
			// could otherwise hold units at or below the run baseline.
			runGrants, gerr := p.runGrantsFor(character, item)
			if gerr != nil {
				allOK = false
				notes = append(notes, "item grants unreadable: "+gerr.Error())
				continue
			}
			named := make([]ItemGrant, 0, len(runGrants))
			for _, grant := range runGrants {
				if strings.TrimSpace(grant.GUID) != "" {
					named = append(named, grant)
				}
			}
			if len(named) > 0 {
				var worn, bagged []ItemGrant
				if slots, serr := p.gearSlots(ctx, character); serr == nil {
					for _, g := range named {
						if _, isWorn := wornSlotByGUID(slots, g.GUID); isWorn {
							worn = append(worn, g)
						} else {
							bagged = append(bagged, g)
						}
					}
				} else {
					bagged = named
				}
				unsupported := false
				unprovenNote := ""
				destroy := func(gs []ItemGrant) (int, bool) {
					if len(gs) == 0 {
						return 0, true
					}
					n, uns, rok, rnote := p.removeRecordedInstances(ctx, character, item, gs, "above the run baseline")
					if uns {
						unsupported, unprovenNote = true, rnote
						return 0, false
					}
					if !rok {
						allOK = false
						notes = append(notes, rnote)
						return 0, false
					}
					return n, true
				}
				if n, rok := destroy(worn); rok {
					removed += n
				} else if !unsupported {
					continue
				}
				if !unsupported {
					now, note, ok = p.itemCount(ctx, character, item)
					if !ok {
						allOK = false
						notes = append(notes, note)
						continue
					}
					allowance := now - baseline
					maxUnits := 0
					for _, g := range bagged {
						if g.Units > maxUnits {
							maxUnits = g.Units
						}
					}
					if len(bagged) > 0 && allowance >= maxUnits {
						if n, rok := destroy(bagged); rok {
							removed += n
						} else if !unsupported {
							continue
						}
					}
				}
				if unsupported {
					// Fall back to the old path so the bags are as clean as
					// the module allows, but never claim it proved.
					if moved, mnotes := p.unequipGrantsOf(ctx, character, item); !moved {
						allOK = false
						notes = append(notes, mnotes...)
						continue
					}
					if note, ok := p.removeAbove(ctx, character, item, baseline, now-baseline, "above the run baseline"); !ok {
						allOK = false
						notes = append(notes, note)
						continue
					}
					removed += now - baseline
					allOK = false
					notes = append(notes, unprovenNote)
				} else {
					after, anote, aok := p.itemCount(ctx, character, item)
					if !aok {
						allOK = false
						notes = append(notes, anote)
						continue
					}
					if after < baseline {
						allOK = false
						notes = append(notes, fmt.Sprintf("item %d: UNVERIFIED (the recorded instances are destroyed but the character carries %d, below the run baseline %d)",
							item, after, baseline))
						continue
					}
					if after > baseline {
						// Units no record names (a loot or a mail that merged
						// after the give) are still bench property here.
						if note, ok := p.removeAbove(ctx, character, item, baseline, after-baseline, "above the run baseline"); !ok {
							allOK = false
							notes = append(notes, note)
							continue
						}
						removed += after - baseline
					}
				}
			} else {
				// No instance named (a merged give): the units can only be
				// in the bags, and `.tb removeitem` takes from the bags.
				want := now - baseline
				if note, ok := p.removeAbove(ctx, character, item, baseline, want, "above the run baseline"); !ok {
					allOK = false
					notes = append(notes, note)
					continue
				}
				removed += want
			}
		}
		// The count is at (or was already at) the run baseline: this run's
		// units are gone. The records go only once the kit restore is proved:
		// they also carry the piece the give displaced, which an unproved
		// restore still has to put back.
		if !restored {
			allOK = false
			notes = append(notes, fmt.Sprintf("item %d: the units are gone but its record stays until the kit restore is proved", item))
			cleared++
			continue
		}
		if err := p.settleItem(character, item); err != nil {
			allOK = false
			notes = append(notes, fmt.Sprintf("item %d: its records cannot be retired: %s", item, err))
			continue
		}
		cleared++
	}
	var parts []string
	if cleared > 0 {
		parts = append(parts, fmt.Sprintf("reset %d item id(s) to the run baseline", cleared))
	}
	if removed > 0 {
		parts = append(parts, fmt.Sprintf("removed %d unit(s) above it", removed))
	}
	parts = append(parts, notes...)
	if len(parts) == 0 {
		parts = append(parts, "no items to clear")
	}
	return strings.Join(parts, "; "), allOK
}

// unequipGrantsOf moves every instance this run recorded for item to the bags
// by its own GUID; a bag copy answers not-worn, which is the state wanted. An
// earlier run's record is never unequipped here: its copy is not this run's to
// move (it should have been settled at the run start). ok is false when the
// module refused a move for any other reason (nothing is removed then).
func (p *Provisioner) unequipGrantsOf(ctx context.Context, character string, item uint32) (bool, []string) {
	grants, err := p.grantsFor(character).forCharacter(p.Server, character)
	if err != nil {
		return false, []string{"item grants unreadable: " + err.Error()}
	}
	ok := true
	var notes []string
	for _, grant := range grants {
		if grant.Item != item || grant.Run != p.runID() || strings.TrimSpace(grant.GUID) == "" {
			continue
		}
		ures, _, uerr := p.unequipBench(ctx, character, grant.GUID)
		if p.Ledger != nil {
			p.Ledger.Add(map[string]any{"kind": "unequip", "bot": character, "item_id": item,
				"item_guid": grant.GUID, "result": ures.Result, "why": ures.Why, "error": errText(uerr)})
		}
		if uerr != nil {
			ok = false
			notes = append(notes, fmt.Sprintf("item %d (instance %s): unequip by instance refused: %s; left in place",
				item, grant.GUID, tbErrText(uerr, nil)))
			continue
		}
		if !ures.Moved() && ures.Why != "not-worn" && ures.Why != "no-such-item" {
			// not-worn: the recorded copy is already in the bags. no-such-item:
			// the module no longer holds it (a replace destroyed it), so there
			// is nothing to unequip; the count reset below still applies.
			ok = false
			why := ures.Why
			if why == "" {
				why = "no reason"
			}
			notes = append(notes, fmt.Sprintf("item %d (instance %s): the module did not move it to the bags (%s); left in place",
				item, grant.GUID, why))
		}
	}
	return ok, notes
}

// settleItem retires this run's grant and pending records of one item id once
// the item is back at its run baseline: they name copies that are either gone
// or part of the baseline, so no later clear may act on them. A record of an
// earlier run is never retired here: it is not this run's to settle, and the
// run start is the only place that may clear it.
func (p *Provisioner) settleItem(character string, item uint32) error {
	run := p.runID()
	grants, err := p.grantsFor(character).forCharacter(p.Server, character)
	if err != nil {
		return err
	}
	var settled []ItemGrant
	for _, grant := range grants {
		if grant.Item == item && grant.Run == run {
			settled = append(settled, grant)
		}
	}
	if err := p.retireGrants(settled); err != nil {
		return err
	}
	pending, err := p.grantsFor(character).pendingFor(p.Server, character)
	if err != nil {
		return err
	}
	for _, pg := range pending {
		if pg.Item == item && pg.Run == run {
			if err := p.grantsFor(pg.Character).dropPending(pg); err != nil {
				return err
			}
		}
	}
	return nil
}

// isBagsFull reports the module's "bags full" refusal.
func isBagsFull(err error, lines []string) bool {
	text := strings.ToLower(strings.Join(lines, "\n"))
	if err != nil {
		text += " " + strings.ToLower(err.Error())
	}
	return strings.Contains(text, "bags full") || strings.Contains(text, "bags are full")
}

// itemsGiveRow is the bot_items row for a refused give: a full bag that
// clearing did not free is SKIPPED with the reason, any other refusal is a
// plain failed row. An unresolved pending grant in the journal is SKIPPED too:
// no give went out, and the bags are left to a human rather than given into
// blindly.
func itemsGiveRow(bot, item string, ids any, err error, lines []string, clearEvidence string, clearOK bool) map[string]any {
	if isBagsFull(err, lines) {
		return rowOf("bot_items", false, ids, fmt.Sprintf(
			"SKIPPED needs=bot_bag_space: .tb additem %s %s: bags full (clearing recorded items: %s)", bot, item, clearEvidence))
	}
	text := tbErrText(err, lines)
	if _, pending := asPendingGrant(err); pending {
		return rowOf("bot_items", false, ids, "SKIPPED needs=bot_items: "+text)
	}
	if _, polluted := asPollutedBaseline(err); polluted {
		// The run start could not prove the character's bags clean: the
		// trial that needs it SKIPs, on bags no give may enter.
		return rowOf("bot_items", false, ids, "SKIPPED needs=bot_items: "+text)
	}
	var carried *CarriedItem
	if errors.As(err, &carried) {
		return rowOf("bot_items", false, ids, "SKIPPED needs=bot_items: "+text)
	}
	if _, unrecorded := asUnrecordedGrant(err); unrecorded {
		// Not a SKIP: the copy may be on the hire, so the trial stops.
		return rowOf("bot_items", false, ids, "STOP: "+text)
	}
	return rowOf("bot_items", false, ids, ".tb additem "+bot+" "+item+": "+text)
}

func formatClearSummary(cleared int, notes []string) string {
	var parts []string
	if cleared > 0 {
		parts = append(parts, fmt.Sprintf("cleared %d recorded item instance(s)", cleared))
	}
	parts = append(parts, notes...)
	if len(parts) == 0 {
		parts = append(parts, "no items to clear")
	}
	return strings.Join(parts, "; ")
}
