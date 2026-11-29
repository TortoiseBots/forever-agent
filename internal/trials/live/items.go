package live

// items.go: the items a trial gives a hire are taken back again.
//
// The rule (Forever #278): the bench deletes ONLY item instances (item GUIDs)
// it created itself and recorded at grant time. Never by entry, never by
// stack count, and never a stack whose GUID it did not create. A stack the
// bench topped up is reduced only by the count it added, and only while the
// server shows the same GUID; anything uncertain is left in place and
// reported. The module's removeitem destroys the whole instance the GUID
// names and has no count-limited form, so an instance that no longer holds
// exactly the units the give put there is never deleted: it is reported and
// left for a human, which is the rule's "uncertain" case, never a guess.
//
// One rule: a copy is deleted only when the server's own answer names it, as
// the item instance it created, and only on the character it went to. The
// proof is a grant record, a file under the state dir so it survives a killed
// run: one line per copy the server named, holding the item's instance GUID,
// its id, the count the give put there, and the character. Nothing else is
// ever deleted: not a copy the hire carried before the trial, not one that
// merged into the hire's own stack, not one the server did not name. An id
// with no grant is the hire's.
//
// A give is recorded at grant time, from the give's own answer: setup sends
// `.tb additem` and the module answers `additem bot= item= created=<guid;...>`,
// naming every item instance that very give created on that character. Those
// GUIDs, and only those, are recorded. Before the send, a pending record
// (trial, character, item, the count about to be granted) is written; the
// answer and the post-give scan then replace it, in one write, with the
// grants they proved. A give whose answer is lost, or a process that dies
// after the send, leaves the pending record behind: the next run sends no
// give to that character and says why, because the copies that give may have
// created cannot be named. Inventory differences are never evidence: a copy
// that appears between two scans may have been looted, mailed or traded in,
// and a scan cannot say what created it. A give whose answer names no created
// instance (a module without the record, a merged stack) records nothing and
// is reported: those copies are never the trial's to delete. Counts, entries
// and slots are never taken as provenance either, and a grant's count is the
// number of units the bench itself granted, not a number a later scan shows.
//
// The clear deletes each recorded GUID with `.tb removeitem <character> guid
// <guid>`, one copy at a time, only on the character the record names. A worn
// copy is first moved to the bags with `.tb unequip <character> guid <guid>`,
// which the module checks against the instance in the slot at the moment of
// the move; nothing is ever unequipped by slot, because the slot can hold a
// replacement copy of the same item by then. A module that cannot unequip by
// instance leaves the worn copy worn, the grant pending, and the clear
// reports it. A deletion that the module refuses, or whose read-back cannot
// prove the GUID gone, is reported and left in place: the clear never
// retries it, never deletes another copy in its place, and never restores a
// budget. A recorded GUID the hire no longer holds is retired: the copy is
// gone.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	Item      uint32 `json:"item"`
	GUID      string `json:"guid"`
	Count     int    `json:"count,omitempty"`
	Grant     uint64 `json:"grant,omitempty"`
	// PendingRef is the Grant id of the pending record this grant resolved:
	// while the pending record is still in the file, its ref proves it was
	// answered and must not block a later give. A pending record itself
	// carries Pending and no GUID: it says a give was sent and its answer
	// was never recorded, so no copy may be deleted on its word.
	PendingRef uint64 `json:"pending_ref,omitempty"`
	Pending    bool   `json:"pending,omitempty"`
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

// GrantPathFor is the item grant file of a player's trials on one server:
// <state dir>/items-grants-<server>-<player>.json, beside the arena locks.
// The server is in the name: the same character name on two servers must not
// share grants.
func GrantPathFor(server, player string) string {
	safe := func(in string) string {
		return strings.Map(func(r rune) rune {
			if r == '/' || r == '\\' || r == 0 || r == ':' {
				return '_'
			}
			return r
		}, in)
	}
	return filepath.Join(ArenaStateDir(), "items-grants-"+safe(server)+"-"+safe(player)+".json")
}

// load reads the grant file. A missing file is no grants; an unreadable file,
// or one that is not a valid list of grants, is an error, never an empty
// list: an empty list would read as "nothing was ever given" and a clear
// could not report the copies it leaves behind.
func (g *grantFile) load() ([]ItemGrant, error) {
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
		if rec.Pending {
			if rec.Grant == 0 || strings.TrimSpace(rec.GUID) != "" {
				return nil, fmt.Errorf("%s: record %d is a pending grant without its grant id or with an item guid", g.path, i+1)
			}
			out = append(out, rec)
			continue
		}
		if guid, err := tbcmd.ItemGUID(rec.GUID); err != nil {
			return nil, fmt.Errorf("%s: record %d: %w", g.path, i+1, err)
		} else if guid != rec.GUID {
			rec.GUID = guid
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
	if len(list) == 0 {
		if err := os.Remove(g.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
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
// The rule (Forever #278): the check writes a probe record and reads it back.
// Storing the loaded list again would pass on an empty journal without
// writing anything (store only removes a missing file), so a directory that
// cannot be written went unnoticed until after the server had mutated the
// inventory. The probe is stored through the same temporary file and rename
// add() uses, read back from the file, and then removed again; an empty
// journal counts as written only after that round trip.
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
// twice. A real grant that does not name its server, character, item and
// 32-hex GUID is refused here, and so is a pending record without its grant
// id or with an item GUID: the file must never hold a record its own loader
// rejects.
func (g *grantFile) add(grants []ItemGrant) error {
	if len(grants) == 0 {
		return nil
	}
	if err := validateGrants(grants); err != nil {
		return err
	}
	for i, n := range grants {
		if n.Pending {
			continue
		}
		if guid, err := tbcmd.ItemGUID(n.GUID); err == nil {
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
		if _, err := tbcmd.ItemGUID(n.GUID); err != nil {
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
	grantMu.Lock()
	defer grantMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	list, err := g.load()
	if err != nil {
		return nil, err
	}
	refs := g.resolvedRefs(list)
	var out []ItemGrant
	for _, rec := range list {
		if rec.Pending && !refs[rec.Grant] &&
			strings.EqualFold(rec.Server, server) && strings.EqualFold(rec.Character, character) {
			out = append(out, rec)
		}
	}
	return out, nil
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
		if guid, err := tbcmd.ItemGUID(n.GUID); err == nil {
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
	grantMu.Lock()
	defer grantMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	list, err := g.load()
	if err != nil {
		return nil, err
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
	var out []ItemGrant
	for _, rec := range list {
		if rec.Pending {
			continue
		}
		if strings.EqualFold(rec.Server, server) && strings.EqualFold(rec.Character, character) {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (p *Provisioner) grants() *grantFile {
	p.markOnce.Do(func() {
		p.grantLog = &grantFile{path: p.GrantPath}
		p.sessionLog = &sessionFile{path: p.SessionPath}
	})
	return p.grantLog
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

// itemInstances reads the item instances the server says the character holds
// (the `ItemScan` record's instances= list): each copy's own GUID, its place
// and its count. ok is false when the answer cannot be read or names no
// instance list: the module cannot say which copies are there, so nothing may
// be recorded or deleted on that answer.
func (p *Provisioner) itemInstances(ctx context.Context, character string, item uint32) ([]tbcmd.ItemInstance, string, bool) {
	tctx, cancel := p.ctxOf(ctx)
	rep, err := p.TB.ItemScan(tctx, character, item)
	cancel()
	if err != nil {
		return nil, fmt.Sprintf("item %d: UNVERIFIED (itemscan %s: %v)", item, character, err), false
	}
	for _, r := range rep.Results {
		if r.Item != item {
			continue
		}
		if !r.Exists {
			return nil, fmt.Sprintf("item %d: UNVERIFIED (itemscan %s: the server holds no such item)", item, character), false
		}
		if !r.HasInstances {
			return nil, fmt.Sprintf("item %d: UNVERIFIED (itemscan %s named no item instance list, so no copy's GUID is known)", item, character), false
		}
		return r.Instances, "", true
	}
	return nil, fmt.Sprintf("item %d: UNVERIFIED (itemscan %s held no record for it)", item, character), false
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
			rec.Item, rec.Count, trial, rec.Grant))
	}
	return strings.Join(parts, "; ")
}

// pendingGrantIn reports whether evidence names an unresolved pending grant.
func pendingGrantIn(evidence string) bool {
	return strings.Contains(evidence, "unresolved pending grant")
}

// giveItem sends one `.tb additem` and records the item instances the
// module's answer says that give created (created=), on the character the
// answer names, before the next server call.
//
// Three things are proved before the give: the grant journal can be written (a
// give whose GUIDs no durable record can hold is a copy nothing could ever
// take back, so nothing is given); the character's journal holds no unresolved
// pending grant (an earlier give there was sent and never recorded, so its
// copies are unknown and the trial SKIPs instead of giving again blindly); and
// the module can list its copies by GUID (a module that cannot say which
// instances exist can never prove a later deletion).
//
// The pending record is written BEFORE `.tb additem` and resolved in one write
// after the post-give scan: the record of the copies the give created and the
// removal of the pending record go together, so a crash leaves the pending
// record the next run must stop on. A give the module applied whose answer
// names no created instance, or whose answer is lost, is an *UnrecordedGrant,
// and its pending record stays: no scan, count or inventory difference ever
// stands in for that answer, and the trial and the sweep stop on it.
//
// A grant's Count is the number of units the bench itself granted, never a
// number a later scan showed: a loot or a mail can merge into the new stack
// between the give and any read, and those units are not the bench's. The
// count is recorded when the reply names one created instance; a reply that
// names several (the core split the grant) records no count. A created stack
// that also took units merged into a copy the hire already carried shows a
// different count, so the clear leaves it and reports it.
func (p *Provisioner) giveItem(ctx context.Context, bot string, item uint32, count uint32) ([]string, error) {
	if count == 0 {
		count = 1
	}
	if err := p.grants().writable(); err != nil {
		return nil, fmt.Errorf("nothing given: the item grant journal cannot be written, so a copy this give created could not be recorded for cleanup: %w", err)
	}
	if pending, perr := p.grants().pendingFor(p.Server, bot); perr != nil {
		return nil, fmt.Errorf("nothing given: the item grant journal cannot be read, so an unresolved pending grant cannot be ruled out: %w", perr)
	} else if len(pending) > 0 {
		return nil, &PendingGrant{Character: bot, Grants: pending}
	}
	if _, note, ok := p.itemInstances(ctx, bot, item); !ok {
		return nil, fmt.Errorf("nothing given: %s", note)
	}
	pending := ItemGrant{Server: p.Server, Character: bot, CharGUID: p.charGUID(bot), Trial: p.Trial,
		Item: item, Count: int(count), Grant: nextGrant()}
	if berr := p.grants().beginPending(pending); berr != nil {
		return nil, fmt.Errorf("nothing given: the pending grant record cannot be written, so a give this run applies could not be accounted for after a crash: %w", berr)
	}
	pending.Pending = true
	tctx, cancel := p.ctxOf(ctx)
	res, lines, err := p.TB.AddItemInstances(tctx, bot, item, count)
	cancel()
	if err != nil {
		if tbcmd.IsRefusal(err) {
			// The module refused the give: nothing was created, so the
			// pending record must not block the next give.
			if derr := p.grants().dropPending(pending); derr != nil {
				return lines, fmt.Errorf("the give was refused, but its pending grant record cannot be removed, so the next give to %s would be blocked: %w", bot, derr)
			}
			return lines, err
		}
		// A lost or malformed answer: whatever the give may have done, no
		// answer named its copies, so the pending record stays and the next
		// run must not give blindly.
		return lines, &UnrecordedGrant{Item: item, Character: bot, Cause: err,
			Why: "the answer was lost or unreadable (" + trimReason(err.Error()) + "); the pending grant record for " + bot + " stays"}
	}
	// The post-give scan: the created GUIDs must be shown by the server on
	// that character before their records can replace the pending one.
	now, note, ok := p.itemInstances(ctx, bot, item)
	if !ok {
		return lines, &UnrecordedGrant{Item: item, Character: bot,
			Why: "the instances the give created cannot be read back (" + note + "); the pending grant record for " + bot + " stays"}
	}
	if !res.HasCreated {
		return lines, &UnrecordedGrant{Item: item, Character: bot,
			Why: "the additem answer named no created item instance list, so no copy's GUID is known; the pending grant record for " + bot + " stays"}
	}
	if len(res.Created) == 0 {
		if derr := p.grants().dropPending(pending); derr != nil {
			return lines, fmt.Errorf("the give merged into a copy the hire carried, but its pending grant record cannot be removed, so the next give to %s would be blocked: %w", bot, derr)
		}
		return lines, fmt.Errorf("the give of item %d on %s created no item instance of its own (merged into a copy the hire carried): nothing recorded, nothing will be deleted", item, bot)
	}
	held := make(map[string]tbcmd.ItemInstance, len(now))
	for _, inst := range now {
		held[inst.GUID] = inst
	}
	// A reply with one created GUID names the one instance this give made:
	// the count the bench granted is recorded for it, never a number a later
	// scan shows. A reply with several created GUIDs (the core split the
	// grant) cannot be attributed per instance from the reply, so it records
	// no count (0), and the clear leaves those instances in place and reports
	// them.
	granted := 0
	if len(res.Created) == 1 {
		granted = int(count)
	}
	grants := make([]ItemGrant, 0, len(res.Created))
	for _, guid := range res.Created {
		if _, found := held[guid]; !found {
			return lines, &UnrecordedGrant{Item: item, Character: bot,
				Why: "the item instance the server named as created (guid " + guid + ") is not in the list the server showed after the give, so the units it holds are unknown; the pending grant record for " + bot + " stays"}
		}
		grants = append(grants, ItemGrant{Server: p.Server, Character: bot, CharGUID: p.charGUID(bot),
			Trial: p.Trial, Item: item, GUID: guid, Count: granted, Grant: nextGrant()})
	}
	if aerr := p.grants().resolvePending(pending, grants); aerr != nil {
		return lines, &UnrecordedGrant{Item: item, Character: bot, Cause: aerr,
			Why: fmt.Sprintf("the %d item instance(s) the server named were not written to the grant file; this run keeps them in memory for its teardown, but no later run can clear them", len(grants))}
	}
	return lines, nil
}

// ClearGiven deletes every item instance a trial recorded for character, and
// only those: each grant is one GUID the server named at grant time, deleted
// on that exact character. A worn copy is unequipped first, by its own GUID
// (the module checks the slot still holds that instance). A recorded copy the character no longer holds is
// retired (it is gone). A deletion the module refuses, or one whose read-back
// cannot prove the GUID gone, is reported and left in place: it is not
// retried, no other copy is deleted in its place, and the grant stays for the
// next run. The evidence is one line; ok is false when any recorded copy
// could not be proved handled.
func (p *Provisioner) ClearGiven(ctx context.Context, character string) (string, bool) {
	pending, perr := p.grants().pendingFor(p.Server, character)
	if perr != nil {
		return "item grants unreadable: " + perr.Error(), false
	}
	grants, err := p.grants().forCharacter(p.Server, character)
	if err != nil {
		return "item grants unreadable: " + err.Error(), false
	}
	allOK := true
	var notes []string
	if len(pending) > 0 {
		// A give was sent and never recorded: no GUID can be named for the
		// copies it may have created, so the record stays for a human and the
		// clear cannot certify these bags.
		allOK = false
		notes = append(notes, "an unresolved pending grant blocks the clear ("+describePending(pending)+"): no copy of it can be named, so it is left in place")
	}
	if len(grants) == 0 {
		if len(notes) == 0 {
			return "no items to clear", true
		}
		return formatClearSummary(0, notes), false
	}
	// One pass per item: the server's instance list is read once for the ids
	// that batch, and every recorded GUID is deleted on its own.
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
		instances, note, ok := p.itemInstances(ctx, character, item)
		if !ok {
			allOK = false
			notes = append(notes, note)
			continue
		}
		held := map[string]tbcmd.ItemInstance{}
		for _, inst := range instances {
			held[inst.GUID] = inst
		}
		for _, grant := range itemGrants {
			inst, present := held[grant.GUID]
			if !present {
				// The copy is gone: nothing to delete, the grant is settled.
				settled = append(settled, grant)
				continue
			}
			// Rule 2: the whole instance is the bench's only while it still
			// holds exactly the units the give put there. A stack that grew
			// (a loot or a mail merged into it) or shrank (a unit was used)
			// since the grant may hold units the bench did not create, and
			// the module's removal destroys the whole instance: leave it and
			// report it. An older grant with no count proves nothing either.
			if grant.Count <= 0 || inst.Count != grant.Count {
				allOK = false
				notes = append(notes, fmt.Sprintf("item %d (item guid %s): the server shows %d unit(s) where the bench put %d there; the instance may hold units the bench did not create, so it is left in place",
					item, grant.GUID, inst.Count, grant.Count))
				continue
			}
			if inst.Worn {
				// A worn copy goes to the bags first, by its own GUID: the
				// module checks the instance in the slot when it moves it, so
				// a replacement copy of the same item is never touched. A
				// module that refuses (or cannot unequip by instance) leaves
				// the copy worn and the grant pending.
				tctx, cancel := p.ctxOf(ctx)
				ures, _, uerr := p.TB.UnequipItemInstance(tctx, character, grant.GUID)
				cancel()
				p.Ledger.Add(map[string]any{"kind": "unequip", "bot": character, "item_id": item,
					"item_guid": grant.GUID, "moved": ures.Moved, "error": errText(uerr)})
				if uerr != nil {
					allOK = false
					notes = append(notes, fmt.Sprintf("item %d (item guid %s): unequip by instance refused: %s; left worn",
						item, grant.GUID, tbErrText(uerr, nil)))
					continue
				}
				if ures.Moved != 1 {
					allOK = false
					notes = append(notes, fmt.Sprintf("item %d (item guid %s): the module moved no copy out of its slot; left worn", item, grant.GUID))
					continue
				}
				now, note, ok := p.itemInstances(ctx, character, item)
				if !ok {
					allOK = false
					notes = append(notes, note+"; the unequipped copy is left in place")
					continue
				}
				moved := tbcmd.ItemInstance{}
				for _, cur := range now {
					if cur.GUID == grant.GUID {
						moved = cur
						break
					}
				}
				if moved.GUID == "" || moved.Worn {
					allOK = false
					notes = append(notes, fmt.Sprintf("item %d (item guid %s): the unequip did not put the copy into the bags; left in place",
						item, grant.GUID))
					continue
				}
				if moved.Count != grant.Count {
					allOK = false
					notes = append(notes, fmt.Sprintf("item %d (item guid %s): the server shows %d unit(s) after the unequip where the bench put %d there; the instance may hold units the bench did not create, so it is left in place",
						item, grant.GUID, moved.Count, grant.Count))
					continue
				}
			}
			res, _, rerr := p.TB.RemoveItemInstance(ctx, character, grant.GUID)
			if rerr != nil {
				allOK = false
				notes = append(notes, fmt.Sprintf("item %d (item guid %s): remove refused: %s; left in place", item, grant.GUID, tbErrText(rerr, nil)))
				continue
			}
			if res.Removed != 1 {
				allOK = false
				notes = append(notes, fmt.Sprintf("item %d (item guid %s): the module removed no copy; left in place", item, grant.GUID))
				continue
			}
			// The answer is not the proof: the instance list must no longer
			// hold the GUID. An unreadable read-back leaves the copy in place.
			now, note, ok := p.itemInstances(ctx, character, item)
			if !ok {
				allOK = false
				notes = append(notes, note+fmt.Sprintf("; item guid %s: the removal is UNVERIFIED and the copy is left in place", grant.GUID))
				continue
			}
			still := false
			for _, cur := range now {
				if cur.GUID == grant.GUID {
					still = true
					break
				}
			}
			if still {
				allOK = false
				notes = append(notes, fmt.Sprintf("item %d (item guid %s): UNVERIFIED (the module answered removed=1 but the copy is still held)", item, grant.GUID))
				continue
			}
			settled = append(settled, grant)
			cleared++
		}
	}
	if err := p.grants().retire(settled); err != nil {
		allOK = false
		notes = append(notes, "item grants not retired: "+err.Error())
	}
	return formatClearSummary(cleared, notes), allOK
}

// isBagsFull reports the module's "bags full" refusal.
func isBagsFull(err error, lines []string) bool {
	text := strings.ToLower(strings.Join(lines, "\n"))
	if err != nil {
		text += " " + strings.ToLower(err.Error())
	}
	return strings.Contains(text, "bags full") || strings.Contains(text, "bags are full")
}

// noInstanceList reports the module's missing capability: `.tb itemscan`
// answered no instances= list, so no copy's GUID can be known. A server gap
// (needs=bot_items), never a defect of the trial.
func noInstanceList(evidence string) bool {
	return strings.Contains(evidence, "named no item instance list") ||
		strings.Contains(evidence, "named no created item instance list")
}

// itemsGiveRow is the bot_items row for a refused additem: a full bag that
// clearing did not free is SKIPPED with the reason, any other refusal is a
// plain failed row. A module that cannot name item instances is a server gap
// (SKIPPED needs=bot_items), never a trial failure. An unresolved pending
// grant in the journal is SKIPPED too: no give went out, and the bags are left
// to a human rather than given into blindly.
func itemsGiveRow(bot, item string, ids any, err error, lines []string, clearEvidence string, clearOK bool) map[string]any {
	if isBagsFull(err, lines) {
		return rowOf("bot_items", false, ids, fmt.Sprintf(
			"SKIPPED needs=bot_bag_space: .tb additem %s %s: bags full (clearing recorded items: %s)", bot, item, clearEvidence))
	}
	text := tbErrText(err, lines)
	if _, pending := asPendingGrant(err); pending {
		return rowOf("bot_items", false, ids, "SKIPPED needs=bot_items: "+text)
	}
	if _, unrecorded := asUnrecordedGrant(err); unrecorded {
		// Not a SKIP: the copy may be on the hire, so the trial stops.
		return rowOf("bot_items", false, ids, "STOP: "+text)
	}
	if noInstanceList(text) {
		return rowOf("bot_items", false, ids, "SKIPPED needs=bot_items: module/core gap — "+text)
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
