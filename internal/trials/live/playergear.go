package live

// playergear.go: the bench's own record of the moves it made on the trial
// player's equipment, and what it takes to undo them.
//
// The player's kit is worn through the serve's own equip call (a bag item into
// a named slot) and the server's equipment is read back with the test kit's
// read-only `.tb gear <character> show`, which reports the item in every
// occupied slot from the server's own Player. Neither read is the client's
// `equipment` snapshot: the client now reads the InvSlots behind an equipment
// change's PlayerData block, so the snapshot learns a moved item a moment
// after the server's answer, but a snapshot row is still the client's word and
// is never the proof the bench acts on; an empty snapshot row never proves a
// slot empty either.
//
// The record is an undo list, not a snapshot: one entry per move the bench
// made (a piece it gave into the bags at a zero baseline, the kit piece it put
// on a slot, the piece it took off, the off-hand a two-hander displaced),
// oldest first. The trial teardown undoes the moves newest first: a piece the
// bench gave is removed by the units the give sent, a kit piece it put on is
// taken off by its own instance GUID (`.tb unequip <character> guid
// <instance>`), and a piece the character already wore is put back on. A copy
// the bench did not create is never removed: only a "given" move's units are,
// and only while the bags hold exactly them.
//
// A kit piece is given through the GM's `.additem`, which stores through
// CanStoreNewItem and StoreNewItem and never equips (cs_misc.cpp
// HandleAddItemCommand): the piece lands in the bags with a placed instance
// the inventory read names, whatever its slot holds, and the serve's equip
// puts exactly that instance on. An empty slot is therefore given into like a
// taken one.
//
// The record also remembers the instance the bench last saw in each slot
// (`known`). A later run of the same session cannot read it from the snapshot
// any more (the client lost the slot after the first move), so the record is
// what lets the next move name the piece it must take off. A slot the bench
// emptied is marked known-empty, so a stale snapshot row never fills it in.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// playerGearPiece names one item instance on the player.
type playerGearPiece struct {
	Slot  int    `json:"slot"`
	Entry int64  `json:"entry"`
	GUID  string `json:"guid,omitempty"`
}

// instanceKey is the bench's one spelling of an item instance: the module's
// own decimal counter (tbcmd.ItemInstanceGUID). The client's equipment
// snapshot names the full GUID text (0xc01180000000000000000000000000a) and
// the module's gear read names the same instance's low part (10); comparing
// the texts directly made every worn slot read as a different instance, so
// every player-gear trial would fail its snapshot proof and stop the sweep.
// A text neither form reads is kept lower-cased, so it can still only equal
// itself, and the zero guid is "" so it never stands for a worn piece.
func instanceKey(s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return ""
	}
	if v, err := tbcmd.ItemInstanceGUID(t); err == nil {
		if v == "0" {
			return ""
		}
		return v
	}
	return canonGUID(t)
}

// gearLanding is where the server put a piece it moved off the body: the
// module's own unequip answer names its container (255 for the player's own
// slot array, 30-33 for a worn bag) and the slot inside it, in the same form
// the serve's bag/slot position takes. The put-back uses it for a piece the
// client's inventory cannot place; it lives only in this process, so a later
// run never swaps a position the server may have reused.
type gearLanding struct {
	Bag  int `json:"bag"`
	Slot int `json:"slot"`
}

// playerGearMove is one move this bench made on the player's equipment.
// Kind is "given" (the bench created Entry into the bags, Units of it, at
// Baseline carried; its GUID is the instance the inventory read named),
// "equipped" (the bench moved Entry into Slot), or "unequipped" (the bench
// took the character's own piece out of Slot). Only a "given" move has units
// to remove: a copy the bench did not create is never removed.
type playerGearMove struct {
	Slot     int    `json:"slot"`
	Entry    int64  `json:"entry"`
	GUID     string `json:"guid,omitempty"`
	Kind     string `json:"kind"`
	Units    int    `json:"units,omitempty"`
	Baseline int    `json:"baseline,omitempty"`
	At       string `json:"at,omitempty"`
}

// playerGearState is the bench's record of one character's equipment on one
// server.
type playerGearState struct {
	Server string           `json:"server"`
	Player string           `json:"player"`
	Level  int64            `json:"level,omitempty"`
	Moves  []playerGearMove `json:"moves,omitempty"`
	// Known is the instance this bench last saw in a slot (from the login
	// snapshot, a give) or the marker that it emptied the slot (Entry 0). It
	// is not cleared by a restore: the login snapshot cannot see the bench's
	// own moves, so this is the only read that can name the piece a later
	// trial must move.
	Known map[string]playerGearPiece `json:"known,omitempty"`
	// Snapshot is the worn gear this trial found (slot -> instance), read
	// from the server before its first player move and kept until the
	// teardown proves every slot back. SnapshotSet separates an empty
	// snapshot (a character wearing nothing) from no trial in progress.
	Snapshot       map[string]playerGearPiece `json:"snapshot,omitempty"`
	SnapshotSet    bool                       `json:"snapshot_set,omitempty"`
	SnapshotTrial  string                     `json:"snapshot_trial,omitempty"`
	SnapshotRepeat int                        `json:"snapshot_repeat,omitempty"`
	// SnapshotRun is the run that took the snapshot (the runner's run
	// stamp). A later repeat of the same run continues the snapshot; a new
	// run of the same trial, or another trial, restores this record first.
	SnapshotRun string `json:"snapshot_run,omitempty"`
	At          string `json:"at,omitempty"`
}

// playerGearPath is the record file of one server's character.
func playerGearPath(server, player string) string {
	safe := func(in string) string {
		return strings.Map(func(r rune) rune {
			if r == '/' || r == '\\' || r == 0 || r == ':' {
				return '_'
			}
			return r
		}, in)
	}
	return filepath.Join(ArenaStateDir(), "player-gear-"+safe(server)+"-"+safe(player)+".json")
}

// loadPlayerGear reads the record. A missing file is an empty record; an
// unreadable one is an error, never "nothing was moved": that would repeat a
// move that already landed.
func loadPlayerGear(path string) (playerGearState, error) {
	var st playerGearState
	if strings.TrimSpace(path) == "" {
		return st, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return st, fmt.Errorf("%s: %w", path, err)
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("%s: %w", path, err)
	}
	return st, nil
}

// save writes the record in one rename, so a crash leaves the old one whole.
func (st playerGearState) save(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	st.At = time.Now().UTC().Format(time.RFC3339)
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func slotKey(slot int) string { return strconv.Itoa(slot) }

// knownPiece is the instance the bench last saw in one slot. ok is true when
// the bench has a definite answer; Entry 0 means it emptied the slot itself.
func (st playerGearState) knownPiece(slot int) (playerGearPiece, bool) {
	p, ok := st.Known[slotKey(slot)]
	return p, ok
}

// setKnown records the instance the bench put in a slot (or saw there).
func (st *playerGearState) setKnown(p playerGearPiece) {
	if st.Known == nil {
		st.Known = map[string]playerGearPiece{}
	}
	p.GUID = instanceKey(p.GUID)
	st.Known[slotKey(p.Slot)] = p
}

// clearKnown marks that the bench emptied a slot: no piece is known there, and
// a stale snapshot row may not fill it in.
func (st *playerGearState) clearKnown(slot int) {
	st.setKnown(playerGearPiece{Slot: slot})
}

// newestMove is the last move on one slot, if any.
func (st playerGearState) newestMove(slot int) (playerGearMove, bool) {
	for i := len(st.Moves) - 1; i >= 0; i-- {
		if st.Moves[i].Slot == slot {
			return st.Moves[i], true
		}
	}
	return playerGearMove{}, false
}

// addMove appends one move, oldest first.
func (st *playerGearState) addMove(mv playerGearMove) {
	mv.At = time.Now().UTC().Format(time.RFC3339)
	mv.GUID = instanceKey(mv.GUID)
	st.Moves = append(st.Moves, mv)
}

// givenMove finds this bench's unresolved "given" move of one kit piece: a
// give whose answer was lost left the move without its instance, and only
// that instance lets the teardown remove the copy (playergear.go).
func (st playerGearState) givenMove(slot int, entry int64) (int, bool) {
	for i := len(st.Moves) - 1; i >= 0; i-- {
		mv := st.Moves[i]
		if mv.Kind == "given" && mv.Slot == slot && mv.Entry == entry && strings.TrimSpace(mv.GUID) == "" {
			return i, true
		}
	}
	return 0, false
}

// insertMoveAt puts a move before another one: a two-hander that displaces the
// off-hand must be undone after the off-hand is put back, i.e. the
// displacement has to come first in the list.
func (st *playerGearState) insertMoveAt(idx int, mv playerGearMove) {
	mv.At = time.Now().UTC().Format(time.RFC3339)
	mv.GUID = instanceKey(mv.GUID)
	if idx < 0 || idx > len(st.Moves) {
		st.Moves = append(st.Moves, mv)
		return
	}
	st.Moves = append(st.Moves[:idx], append([]playerGearMove{mv}, st.Moves[idx:]...)...)
}

// seedKnown fills the slots the bench has no answer for from the client's
// login snapshot. Only a server-confirmed row counts (never an unconfirmed
// move, never a pending slot), and a slot the bench already knows is left
// alone: a stale snapshot row is no newer word than the bench's own move.
func (st *playerGearState) seedKnown(eq EquipmentSnapshot) {
	for _, row := range eq.Slots {
		if row.Unconfirmed || eq.pending(row.Slot) || strings.TrimSpace(row.GUID) == "" {
			continue
		}
		if _, ok := st.knownPiece(row.Slot); ok {
			continue
		}
		st.setKnown(playerGearPiece{Slot: row.Slot, Entry: int64(row.ItemEntry), GUID: row.GUID})
	}
}

// setSnapshot records the worn gear this trial found, before its first move.
func (st *playerGearState) setSnapshot(pieces map[int]playerGearPiece, trial string, repeat int, run string) {
	snap := make(map[string]playerGearPiece, len(pieces))
	for slot, p := range pieces {
		p.Slot = slot
		p.GUID = instanceKey(p.GUID)
		snap[slotKey(slot)] = p
	}
	st.Snapshot = snap
	st.SnapshotSet = true
	st.SnapshotTrial = trial
	st.SnapshotRepeat = repeat
	st.SnapshotRun = run
}

// snapshotPiece is the instance the pre-trial read had in one slot.
func (st playerGearState) snapshotPiece(slot int) (playerGearPiece, bool) {
	if !st.SnapshotSet {
		return playerGearPiece{}, false
	}
	p, ok := st.Snapshot[slotKey(slot)]
	return p, ok
}

// clearSnapshot ends the trial's gear check: the slots are proved back.
func (st *playerGearState) clearSnapshot() {
	st.Snapshot = nil
	st.SnapshotSet = false
	st.SnapshotTrial = ""
	st.SnapshotRepeat = 0
	st.SnapshotRun = ""
}

// sameMove reports whether two recorded moves name the same action, so a
// retried setup reuses the record written before the first attempt instead of
// adding a second undo for one move.
func sameMove(a, b playerGearMove) bool {
	return a.Kind == b.Kind && a.Slot == b.Slot && a.Entry == b.Entry && a.Units == b.Units &&
		instanceKey(a.GUID) == instanceKey(b.GUID)
}

// hasMove reports whether the record already holds this move.
func (st playerGearState) hasMove(want playerGearMove) bool {
	for _, mv := range st.Moves {
		if sameMove(mv, want) {
			return true
		}
	}
	return false
}

// dropMove removes the newest record of this move (a move that was recorded
// before the send and then provably did not happen). It reports whether one
// was found.
func (st *playerGearState) dropMove(want playerGearMove) bool {
	for i := len(st.Moves) - 1; i >= 0; i-- {
		if sameMove(st.Moves[i], want) {
			st.Moves = append(st.Moves[:i], st.Moves[i+1:]...)
			return true
		}
	}
	return false
}

// gearLandings is where the module's own unequip answers said the pieces the
// bench took off went, for this run only: a landing lives in memory until the
// process ends, so a later run can never swap a position the server has reused
// since. The put-back uses it only for a twin slot (the module's instance form
// wears the exact copy everywhere else).
type gearLandings struct {
	mu sync.Mutex
	at map[string]gearLanding
}

func newGearLandings() *gearLandings { return &gearLandings{at: map[string]gearLanding{}} }

func landingKey(guid string, slot int) string {
	return instanceKey(guid) + "/" + strconv.Itoa(slot)
}

// set records where one instance went.
func (g *gearLandings) set(guid string, slot int, landing *gearLanding) {
	if g == nil || landing == nil || instanceKey(guid) == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.at == nil {
		g.at = map[string]gearLanding{}
	}
	g.at[landingKey(guid, slot)] = *landing
}

// get is the landing one instance has, when this run recorded one.
func (g *gearLandings) get(guid string, slot int) *gearLanding {
	if g == nil || instanceKey(guid) == "" {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	l, ok := g.at[landingKey(guid, slot)]
	if !ok {
		return nil
	}
	return &l
}

// ---- the module and serve reads/moves the record needs ----

// playerGearIO is one character's gear handles: the session client (inv,
// equipment, the serve's equip), the test kit client (gear show, unequip,
// removeitem) and the bench's ledger.
type playerGearIO struct {
	Client *Client
	TB     *tbcmd.Client
	Player string
	Ledger *Ledger
	// Reason is why the bench makes the next move; it goes on the move's
	// ledger line so an unequip or an equip is never logged with no reason.
	Reason string
	// EmptyDst makes the next equip refuse when its destination slot holds a
	// piece: a repair never pushes an occupant into the bags.
	EmptyDst bool
	Wait     time.Duration
	Poll     time.Duration
	Timeout  time.Duration
	// Landings is this run's in-memory record of where the module's own
	// unequip answers put the pieces it took off (nil when the caller keeps
	// none: the put-back then uses the module's instance form).
	Landings *gearLandings
	// Step, when set, mints the fresh bounded context of one teardown step.
	// The teardown sets it so the record's work never runs on a context an
	// earlier move (or the trial's own connection) already spent; a caller
	// without one keeps the context it was given.
	Step func() (context.Context, context.CancelFunc)
	// Revive, when set, raises the bench's own character with the GM's own
	// `.revive` and proves it alive by a fresh status read. force sends the
	// command even when the status read says alive (the module answered
	// player_dead, so its word outranks a stale flag). The put-back is refused
	// while the character is dead (EQUIP_ERR_PLAYER_DEAD), so the record is
	// settled only after this ran. nil means no revive is available.
	Revive func(ctx context.Context, force bool) error
	// Guard ends the player's own fight with `.combatstop` when a gear step
	// is refused in combat (leaveCombat, endFight). CombatWait bounds the
	// wait for the player to leave combat before one step (0 means 60 s).
	Guard      *Guard
	CombatWait time.Duration
	// gone is the last call whose answer was the session being gone (an
	// aborted call or a typed disconnect): it proves nothing about the gear,
	// so the restore says the session is lost instead of reporting the failed
	// read as a difference.
	gone error
}

// stepCtx is the context of one teardown step: a fresh bounded one when the
// teardown supplies the factory, the caller's own otherwise.
func (io *playerGearIO) stepCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if io.Step != nil {
		return io.Step()
	}
	return ctx, func() {}
}

// recordGone keeps the last call whose answer was the session being gone. A
// read that got one proves nothing about the gear, so its caller must not read
// the failure as a worn difference or an unproved slot.
func (io *playerGearIO) recordGone(err error) error {
	if SessionLost(err) {
		io.gone = err
	}
	return err
}

// takeGone clears and returns the last lost-session answer since the previous
// check, so one that was retried successfully is never read onto a later,
// unrelated failure.
func (io *playerGearIO) takeGone() error {
	err := io.gone
	io.gone = nil
	return err
}

// recordLanding keeps where the module's unequip answer put one instance.
func (io *playerGearIO) recordLanding(guid string, slot int, landing *gearLanding) {
	io.Landings.set(guid, slot, landing)
}

// landingFor is where this run's module answer put one instance (nil when none).
func (io *playerGearIO) landingFor(guid string, slot int) *gearLanding {
	return io.Landings.get(guid, slot)
}

func (io *playerGearIO) waitVal() time.Duration {
	if io.Wait > 0 {
		return io.Wait
	}
	return 2 * time.Second
}

func (io *playerGearIO) pollVal() time.Duration {
	if io.Poll > 0 {
		return io.Poll
	}
	return 100 * time.Millisecond
}

func (io *playerGearIO) timeoutVal() time.Duration {
	if io.Timeout > 0 {
		return io.Timeout
	}
	return 20 * time.Second
}

func (io *playerGearIO) ctxOf(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, io.timeoutVal())
}

// expectOwnItemMove tells the serve that the command about to go out changes this character's own items on the
// server (the `.tb` move or the GM `.additem`): its ActivePlayerData update is that command's own, so the client must
// not mark its inventory stale for it (Client.ExpectItemChange). Best effort: an older serve has no such method, and
// every read the bench acts on is the server's own.
func (io *playerGearIO) expectOwnItemMove(ctx context.Context) {
	if io.Client == nil {
		return
	}
	_ = io.Client.ExpectItemChange(ctx)
}

func (io *playerGearIO) log(row map[string]any) {
	if io.Ledger != nil {
		io.Ledger.Add(row)
	}
}

// gear is the module's own read of the worn slots: slot -> item id. It is the
// server's word, never the client's snapshot.
func (io *playerGearIO) gear(ctx context.Context) (map[int]int64, error) {
	tctx, cancel := io.ctxOf(ctx)
	defer cancel()
	rep, err := io.TB.GearShow(tctx, io.Player)
	if err != nil {
		return nil, fmt.Errorf(".tb gear %s show: %w", io.Player, io.recordGone(err))
	}
	worn := make(map[int]int64, len(rep.Slots))
	for _, slot := range rep.Slots {
		worn[slot.Slot] = int64(slot.Item)
	}
	return worn, nil
}

// wornPieces is the module's own worn read as slot -> piece: the item in the
// slot and the instance the same read names (empty when the module does not
// name one). Every piece the bench takes off or puts back is named from this
// fresh server read, never from a remembered instance.
func (io *playerGearIO) wornPieces(ctx context.Context) (map[int]playerGearPiece, error) {
	slots, err := io.gearSlots(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int]playerGearPiece, len(slots))
	for slot, rec := range slots {
		if rec.Item == 0 {
			continue
		}
		out[slot] = playerGearPiece{Slot: slot, Entry: int64(rec.Item), GUID: instanceKey(rec.GUID)}
	}
	return out, nil
}

// wornEntries is one wornPieces read as slot -> item id, for the comparisons
// that name a slot's item rather than its instance.
func wornEntries(pieces map[int]playerGearPiece) map[int]int64 {
	out := make(map[int]int64, len(pieces))
	for slot, p := range pieces {
		out[slot] = p.Entry
	}
	return out
}

// gearSlots is the module's own worn read with the instance each slot names
// (when the module's answer carries one). The pre-trial snapshot and its proof
// use it: the record's own copy of an instance is compared by GUID, not by
// item id.
func (io *playerGearIO) gearSlots(ctx context.Context) (map[int]tbcmd.GearSlot, error) {
	tctx, cancel := io.ctxOf(ctx)
	defer cancel()
	rep, err := io.TB.GearShow(tctx, io.Player)
	if err != nil {
		return nil, fmt.Errorf(".tb gear %s show: %w", io.Player, io.recordGone(err))
	}
	slots := make(map[int]tbcmd.GearSlot, len(rep.Slots))
	for _, slot := range rep.Slots {
		slots[slot.Slot] = slot
	}
	return slots, nil
}

// whyOr is the reason a move is logged with: the module's own when it gives
// one, the bench's otherwise.
func whyOr(module, bench string) string {
	if strings.TrimSpace(module) != "" {
		return module
	}
	return bench
}

// waitGear polls the module's gear read until the named slots hold the named
// entries and the absent slots are empty.
func (io *playerGearIO) waitGear(ctx context.Context, present map[int]int64, absent map[int]bool) error {
	deadline := time.Now().Add(io.waitVal())
	var last string
	for {
		worn, err := io.gear(ctx)
		if err == nil {
			ok := true
			for slot, entry := range present {
				if worn[slot] != entry {
					ok = false
					last = fmt.Sprintf("slot %d holds item %d, not %d", slot, worn[slot], entry)
					break
				}
			}
			if ok {
				for slot := range absent {
					if worn[slot] != 0 {
						ok = false
						last = fmt.Sprintf("slot %d still holds item %d", slot, worn[slot])
						break
					}
				}
			}
			if ok {
				return nil
			}
		} else {
			last = err.Error()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("the module's gear read does not show the move after %s: %s", io.waitVal(), last)
		}
		sleepCtx(ctx, io.pollVal())
	}
}

// items is the inventory read, refusing an unknown or stale one (its
// positions may be wrong, and every move below is by instance or by position).
func (io *playerGearIO) items(ctx context.Context) ([]InvItem, error) {
	tctx, cancel := io.ctxOf(ctx)
	defer cancel()
	inv, err := io.Client.Inv(tctx)
	if err != nil {
		return nil, fmt.Errorf("inventory read: %w", io.recordGone(err))
	}
	if !inv.Known {
		return nil, fmt.Errorf("inventory not known yet (own create has not arrived)")
	}
	if inv.Stale {
		return nil, fmt.Errorf("inventory is stale (%s)", strings.TrimSpace(inv.StaleReason))
	}
	return inv.Items, nil
}

// wornSlot reports the equipment slot of a worn row ("" otherwise). The
// player's own container is 255 and its equipment slots are 0..18.
func wornSlot(it InvItem) (int, bool) {
	if it.Container == 255 && it.Slot >= 0 && it.Slot <= 18 {
		return it.Slot, true
	}
	return 0, false
}

// bagUnits is how many units of an entry the bags hold, and bagGUIDs their
// instances.
func bagUnits(items []InvItem, entry int64) int {
	n := 0
	for _, it := range items {
		if _, worn := wornSlot(it); worn {
			continue
		}
		if it.Entry == int32(entry) {
			n += int(it.Count)
		}
	}
	return n
}

func hasBagGUID(items []InvItem, guid string) bool {
	want := instanceKey(guid)
	if want == "" {
		return false
	}
	for _, it := range items {
		if _, worn := wornSlot(it); worn {
			continue
		}
		if instanceKey(it.GUID) == want {
			return true
		}
	}
	return false
}

// placedBagRow finds the placed, server-confirmed bag row of one instance (or
// of one entry when guid is empty). It polls to the wait: a row that just
// arrived may not carry its position yet.
func (io *playerGearIO) placedBagRow(ctx context.Context, entry int64, guid string) (InvItem, error) {
	deadline := time.Now().Add(io.waitVal())
	want := instanceKey(guid)
	var last string
	for {
		items, err := io.items(ctx)
		if err == nil {
			found := 0
			var row InvItem
			for _, it := range items {
				if _, worn := wornSlot(it); worn {
					continue
				}
				if it.Entry != int32(entry) {
					continue
				}
				if want != "" && instanceKey(it.GUID) != want {
					continue
				}
				if !it.Placed || it.Unconfirmed || strings.TrimSpace(it.GUID) == "" {
					continue
				}
				found++
				row = it
			}
			if found == 1 {
				return row, nil
			}
			last = fmt.Sprintf("%d placed bag row(s) of item %d", found, entry)
		} else {
			last = err.Error()
		}
		if !time.Now().Before(deadline) {
			return InvItem{}, fmt.Errorf("no confirmed bag position for item %d after %s (%s)", entry, io.waitVal(), last)
		}
		sleepCtx(ctx, io.pollVal())
	}
}

// waitBagGUID polls until the bags name one instance.
func (io *playerGearIO) waitBagGUID(ctx context.Context, guid string) error {
	deadline := time.Now().Add(io.waitVal())
	var last string
	for {
		items, err := io.items(ctx)
		if err == nil {
			if hasBagGUID(items, guid) {
				return nil
			}
			last = "no bag row names the instance"
		} else {
			last = err.Error()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("instance %s is not in the bags after %s (%s)", guid, io.waitVal(), last)
		}
		sleepCtx(ctx, io.pollVal())
	}
}

var errPlayerDeadAtSetup = errors.New("player dead at setup")

// equip moves one known bag instance into its slot and reads the module's gear
// back: the module's read is the proof, never the snapshot. The row the client's
// inventory places is moved through the serve's equip by its own bag position
// (so neither another copy of the item nor an unrelated worn slot is touched).
// When the client cannot place the instance, this run's landing (the module's
// own unequip answer, bag/slot) is used, and the serve builds the swap from
// that server-named position; the landing lives only in this process, so a
// position is never taken from a record a later run wrote. The returned
// instance is the one the server moved: when it is not the recorded copy, the
// caller records the moved instance and fails, so the teardown still undoes the
// move it did make.
func (io *playerGearIO) equip(ctx context.Context, p playerGearPiece, landing *gearLanding) (moved string, sent bool, err error) {
	p.GUID = instanceKey(p.GUID)
	if p.GUID == "" {
		return "", false, fmt.Errorf("item %d has no recorded instance", p.Entry)
	}
	if io.Revive != nil {
		if revErr := io.Revive(ctx, false); revErr != nil {
			return "", false, revErr
		}
	}
	// The core refuses an armor or shield change in a fight, so the player
	// leaves combat first (leaveCombat), and a refusal as in combat ends it
	// once and sends the move again.
	if why := io.leaveCombat(ctx); why != "" {
		return "", false, fmt.Errorf("the move is not sent: %s", why)
	}
	row, berr := io.placedBagRow(ctx, p.Entry, p.GUID)
	if berr == nil {
		// The row's own position, not just the entry: a second copy of the item
		// in the bags must never be the one the serve moves.
		res, rerr := io.equipWithRetry(ctx, func() (EquippedRow, error) {
			return io.equipSlotAt(ctx, p, row)
		})
		return io.equipDone(ctx, p, res, rerr, "client row")
	}
	if landing == nil || !io.landingFree(ctx, p, landing) {
		return "", false, berr
	}
	return io.equipAtLanding(ctx, p, landing)
}

// equipWithRetry runs one equip call and retries once on combat or player_dead
// refusals after ending combat or reviving the player.
func (io *playerGearIO) equipWithRetry(ctx context.Context, send func() (EquippedRow, error)) (EquippedRow, error) {
	res, rerr := send()
	if rerr == nil {
		return res, nil
	}
	if botCombatRefusal(rerr) && io.endFight(ctx) == "" {
		res, rerr = send()
		if rerr == nil {
			return res, nil
		}
	}
	if isPlayerDeadErr(rerr) {
		if io.Revive == nil {
			return res, fmt.Errorf("%w: %v", errPlayerDeadAtSetup, rerr)
		}
		if revErr := io.Revive(ctx, true); revErr != nil {
			return res, revErr
		}
		if why := io.leaveCombat(ctx); why != "" {
			return res, fmt.Errorf("the move is not sent: %s", why)
		}
		res, rerr = send()
		if isPlayerDeadErr(rerr) {
			return res, fmt.Errorf("%w: %v", errPlayerDeadAtSetup, rerr)
		}
	}
	return res, rerr
}

// equipSlotAt is one serve equip of the bag row the client read.
func (io *playerGearIO) equipSlotAt(ctx context.Context, p playerGearPiece, row InvItem) (EquippedRow, error) {
	tctx, cancel := io.ctxOf(ctx)
	defer cancel()
	return io.Client.EquipSlotAt(tctx, int32(p.Entry), row.Container, row.Slot, p.Slot, row.GUID, io.EmptyDst)
}

// equipAtLanding moves a bag row the SERVER's own answer named (a module
// unequip's bag=/slot=) into p.Slot through the serve's equip, for a piece the
// client's inventory cannot place. The serve checks the position and the
// instance again before it sends the swap. equip has already left combat.
func (io *playerGearIO) equipAtLanding(ctx context.Context, p playerGearPiece, landing *gearLanding) (moved string, sent bool, err error) {
	res, rerr := io.equipWithRetry(ctx, func() (EquippedRow, error) {
		return io.equipServerPos(ctx, p, landing)
	})
	return io.equipDone(ctx, p, res, rerr, fmt.Sprintf("module position %d/%d", landing.Bag, landing.Slot))
}

// equipServerPos is one serve equip of the bag position the module's answer named.
func (io *playerGearIO) equipServerPos(ctx context.Context, p playerGearPiece, landing *gearLanding) (EquippedRow, error) {
	tctx, cancel := io.ctxOf(ctx)
	defer cancel()
	return io.Client.EquipServerPos(tctx, int32(p.Entry), landing.Bag, landing.Slot, p.Slot, p.GUID, io.EmptyDst)
}

// combatWaitVal bounds the wait for the player to leave combat before one gear
// step: 60 s, or CombatWait when a test sets it.
func (io *playerGearIO) combatWaitVal() time.Duration {
	if io.CombatWait > 0 {
		return io.CombatWait
	}
	return 60 * time.Second
}

// leaveCombat is the player's gear steps' fight rule, the same as the hires'
// (leaveCombatBench): a status that reads in combat is polled for up to
// combatWaitVal, and then the fight is ended with `.combatstop` (endFight). ""
// when the status reads out of combat or cannot be read (no proof of a fight:
// the step's own answer decides), else the reason the fight is still on.
func (io *playerGearIO) leaveCombat(ctx context.Context) string {
	if io.Client == nil {
		return ""
	}
	st, err := io.Client.StatusOf(ctx)
	if err != nil || !st.InCombat {
		return ""
	}
	// The fight ends by its cause first, not by the wait (fightcause.go). The
	// status read above is the pass's own row: `status` is never read twice for
	// one fight end.
	removeFightCausesWith(ctx, io.Client, io.Guard, &st)
	deadline := time.Now().Add(io.combatWaitVal())
	for time.Now().Before(deadline) {
		sleepCtx(ctx, io.pollVal())
		st, err = io.Client.StatusOf(ctx)
		if err != nil || !st.InCombat {
			return ""
		}
	}
	return endOwnFight(ctx, io.Client, io.Guard, st, io.combatWaitVal(), io.pollVal())
}

// endFight ends the player's own fight after a gear step was refused as in
// combat: one `.combatstop` through the guard and a fresh status read
// (endOwnFight). "" means the status reads out of combat afterwards.
func (io *playerGearIO) endFight(ctx context.Context) string {
	if io.Client == nil {
		return "no client, so the fight cannot be read or ended"
	}
	st, err := io.Client.StatusOf(ctx)
	if err != nil {
		return "the status cannot be read: " + err.Error()
	}
	return endOwnFight(ctx, io.Client, io.Guard, st, io.combatWaitVal(), io.pollVal())
}

// equipDone records and proves one serve equip answer: the move's instance must
// be the recorded copy, and the module's gear read must show it in p.Slot.
func (io *playerGearIO) equipDone(ctx context.Context, p playerGearPiece, res EquippedRow, rerr error, source string) (moved string, sent bool, err error) {
	// A daemon answer (any RPC code) means the move was refused or made;
	// only a transport failure leaves the dispatch unknown.
	if _, answered := codeOf(rerr); rerr == nil || !answered {
		sent = true
	}
	moved = instanceKey(res.GUID)
	io.log(map[string]any{"kind": "equip", "player": io.Player, "item": p.Entry,
		"slot": res.Slot, "item_guid": p.GUID, "moved": moved, "source": source, "why": io.Reason, "error": errText(rerr)})
	if rerr != nil {
		return moved, sent, fmt.Errorf("equip item %d into slot %d: %w", p.Entry, p.Slot, rerr)
	}
	if moved == "" {
		return "", true, fmt.Errorf("equip item %d into slot %d answered no item instance", p.Entry, p.Slot)
	}
	if moved != instanceKey(p.GUID) {
		return moved, true, fmt.Errorf("equip item %d into slot %d moved instance %s, not the recorded %s", p.Entry, p.Slot, moved, p.GUID)
	}
	if err := io.waitWorn(ctx, p.Slot, p.Entry, p.GUID); err != nil {
		return moved, true, err
	}
	return moved, true, nil
}

// waitWorn polls the module's gear read until the named slot holds the named
// instance (or, from a module that names no instance, the named entry). The
// serve's own answer can echo the instance the caller asked for; only the
// module's read of the worn slots says which copy the server really holds.
func (io *playerGearIO) waitWorn(ctx context.Context, slot int, entry int64, guid string) error {
	deadline := time.Now().Add(io.waitVal())
	want := instanceKey(guid)
	var last string
	for {
		worn, err := io.wornPieces(ctx)
		if err == nil {
			cur, ok := worn[slot]
			switch {
			case ok && cur.Entry == entry && (instanceKey(cur.GUID) == "" || instanceKey(cur.GUID) == want):
				return nil
			case ok:
				last = fmt.Sprintf("slot %d holds item %d (instance %q), not item %d (instance %s)", slot, cur.Entry, cur.GUID, entry, want)
			default:
				last = fmt.Sprintf("slot %d is empty", slot)
			}
		} else {
			last = err.Error()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("the module's gear read does not show instance %s (item %d) in slot %d after %s: %s",
				want, entry, slot, io.waitVal(), last)
		}
		sleepCtx(ctx, io.pollVal())
	}
}

// landingFree reports whether a landing the module named can still be used: a
// client read that places ANOTHER instance at that position means the server
// reused it, and the swap would move a piece the bench did not prove. A read
// that fails or cannot place the row leaves the module's word standing (it is
// the server's own answer, and the serve checks the position again).
func (io *playerGearIO) landingFree(ctx context.Context, p playerGearPiece, landing *gearLanding) bool {
	items, err := io.items(ctx)
	if err != nil {
		return true
	}
	want := instanceKey(p.GUID)
	for _, it := range items {
		if !it.Placed || it.Container != landing.Bag || it.Slot != landing.Slot {
			continue
		}
		if instanceKey(it.GUID) != want {
			return false
		}
	}
	return true
}

// unequip takes one known worn instance off by its own GUID and proves it in
// the bags. moved is false when the module answers not-worn (the instance is
// not the one on the body); that is a report, not an error. landing is where
// the module's own answer said the piece went (nil when it named no position),
// for a put-back the client's inventory cannot place.
func (io *playerGearIO) unequip(ctx context.Context, p playerGearPiece) (moved bool, why string, landing *gearLanding, err error) {
	p.GUID = instanceKey(p.GUID)
	if p.GUID == "" {
		return false, "", nil, fmt.Errorf("item %d has no recorded instance", p.Entry)
	}
	if io.Revive != nil {
		if revErr := io.Revive(ctx, false); revErr != nil {
			return false, "", nil, revErr
		}
	}
	if why := io.leaveCombat(ctx); why != "" {
		return false, "", nil, fmt.Errorf("the unequip is not sent: %s", why)
	}
	tctx, cancel := io.ctxOf(ctx)
	io.expectOwnItemMove(tctx)
	res, lines, err := io.TB.UnequipItemInstance(tctx, io.Player, p.GUID)
	cancel()
	if botCombatRefusal(err, res.Why, strings.Join(lines, " ")) && io.endFight(ctx) == "" {
		// The fight ended: the unequip is sent once more (one retry). Its
		// lines are not read again: the refusal test already ran.
		tctx, cancel = io.ctxOf(ctx)
		io.expectOwnItemMove(tctx)
		res, lines, err = io.TB.UnequipItemInstance(tctx, io.Player, p.GUID)
		cancel()
	}
	if isPlayerDeadErr(err) || strings.Contains(strings.ToLower(res.Why), "player_dead") || strings.Contains(strings.ToLower(res.Why), "player dead") {
		if io.Revive == nil {
			return false, "", nil, fmt.Errorf("%w: %s", errPlayerDeadAtSetup, res.Why)
		}
		if revErr := io.Revive(ctx, true); revErr != nil {
			return false, "", nil, revErr
		}
		if why := io.leaveCombat(ctx); why != "" {
			return false, "", nil, fmt.Errorf("the unequip is not sent: %s", why)
		}
		tctx, cancel = io.ctxOf(ctx)
		io.expectOwnItemMove(tctx)
		res, _, err = io.TB.UnequipItemInstance(tctx, io.Player, p.GUID)
		cancel()
		if isPlayerDeadErr(err) || strings.Contains(strings.ToLower(res.Why), "player_dead") || strings.Contains(strings.ToLower(res.Why), "player dead") {
			return false, "", nil, fmt.Errorf("%w: %s", errPlayerDeadAtSetup, res.Why)
		}
	}
	io.log(map[string]any{"kind": "unequip", "player": io.Player, "item_id": p.Entry,
		"item_guid": p.GUID, "result": res.Result, "bag": res.Bag, "slot": res.Slot,
		"why": whyOr(res.Why, io.Reason), "bench_why": io.Reason, "error": errText(err)})
	if err != nil {
		return false, "", nil, fmt.Errorf("unequip instance %s of item %d: %w", p.GUID, p.Entry, err)
	}
	if !res.Moved() {
		why := res.Why
		if why == "" {
			why = res.Result
		}
		if why == "not-worn" {
			return false, why, nil, nil
		}
		return false, why, nil, fmt.Errorf("the module did not take instance %s off (item %d): %s", p.GUID, p.Entry, why)
	}
	if res.HasPos {
		landing = &gearLanding{Bag: res.Bag, Slot: res.Slot}
	}
	if err := io.waitBagGUID(ctx, p.GUID); err != nil {
		return true, "", landing, err
	}
	return true, "", landing, nil
}

// give creates one unit of an item on the player through the GM's own
// `.additem` (the test kit's own additem is bot-only) and returns the
// instance the inventory read names for it. The caller has proved a zero
// baseline, so that new bag row is the give's own.
func (io *playerGearIO) give(ctx context.Context, guard *Guard, self string, entry int64) (string, error) {
	if guard == nil || self == "" {
		return "", fmt.Errorf("no GM guard or player guid to give item %d", entry)
	}
	gctx, cancel := io.ctxOf(ctx)
	io.expectOwnItemMove(gctx)
	err := guard.Send(gctx, "additem", TargetSelf, self, fmt.Sprint(entry), "1")
	cancel()
	io.log(map[string]any{"kind": "additem", "player": io.Player, "item_id": entry, "count": 1, "why": io.Reason, "error": errText(err)})
	if err != nil {
		return "", fmt.Errorf(".additem %d: %w", entry, err)
	}
	deadline := time.Now().Add(io.waitVal())
	var last string
	for {
		items, ierr := io.items(ctx)
		if ierr == nil {
			var found []InvItem
			for _, it := range items {
				if _, worn := wornSlot(it); worn {
					continue
				}
				if it.Entry != int32(entry) || !it.Placed || it.Unconfirmed || strings.TrimSpace(it.GUID) == "" {
					continue
				}
				found = append(found, it)
			}
			if len(found) == 1 {
				return instanceKey(found[0].GUID), nil
			}
			last = fmt.Sprintf("%d placed bag row(s) of item %d", len(found), entry)
		} else {
			last = ierr.Error()
		}
		if !time.Now().Before(deadline) {
			return "", fmt.Errorf("the give of item %d is not proved placed after %s (%s)", entry, io.waitVal(), last)
		}
		sleepCtx(ctx, io.pollVal())
	}
}

// removeUnits destroys the one instance a give created, wherever it lies
// (worn or in the bags), through the module's instance form
// `.tb removeitem <character> guid <instance>`. The id form counts units, so
// a stack that also holds a copy this bench did not create (a loot, a mail,
// a later give) can never prove the give's own unit is the one removed; the
// instance form names it. The removal is always sent: the module's answer
// (destroyed, or no-such-item) is the proof the instance is gone, never a
// read that merely omits it. A module without the instance form falls back to
// the old rule: no occupied slot may hold the item, and the bags must hold
// exactly the give's units AND the give's instance.
func (io *playerGearIO) removeUnits(ctx context.Context, entry int64, units int, guid string) (int, error) {
	if units <= 0 {
		return 0, fmt.Errorf("item %d: the give recorded no units", entry)
	}
	if strings.TrimSpace(guid) == "" {
		return 0, fmt.Errorf("item %d: the record names no given instance, so no copy can be proved the give's", entry)
	}
	want := instanceKey(guid)
	// The removal is sent whatever the reads show: an instance the reads do
	// not name may still be worn (a module that omits guid= on an occupied
	// row), and retiring a live grant on that absence is how a copy is lost.
	// The module's own answer says whether the instance was destroyed or is
	// not held at all.
	if why := io.leaveCombat(ctx); why != "" {
		return 0, fmt.Errorf("the removal is not sent: %s", why)
	}
	tctx, cancel := io.ctxOf(ctx)
	io.expectOwnItemMove(tctx)
	res, raws, rerr := io.TB.RemoveItemInstance(tctx, io.Player, want)
	cancel()
	if botCombatRefusal(rerr, strings.Join(raws, " ")) && io.endFight(ctx) == "" {
		// The fight ended: the removal is sent once more (one retry).
		tctx, cancel = io.ctxOf(ctx)
		io.expectOwnItemMove(tctx)
		res, raws, rerr = io.TB.RemoveItemInstance(tctx, io.Player, want)
		cancel()
	}
	io.log(map[string]any{"kind": "removeitem", "player": io.Player, "item_id": entry,
		"item_guid": want, "reply": firstLines(raws), "removed": res.Removed, "left": res.Left,
		"from": res.From, "why": io.Reason, "error": errText(rerr)})
	if errors.Is(rerr, tbcmd.ErrRemoveItemInstanceUnsupported) {
		// The fallback removes from the bags by item id, so a worn copy of
		// the same item cannot be told from the give's: leave the record.
		if slots, serr := io.gearSlots(ctx); serr == nil {
			for slot, s := range slots {
				if int64(s.Item) == entry {
					return 0, fmt.Errorf("item %d (instance %s): the module has no instance form, and slot %d holds item %d, so the given copy cannot be told from it; left in place",
						entry, want, slot, entry)
				}
			}
		}
		return io.removeUnitsByID(ctx, entry, units, guid)
	}
	if rerr != nil {
		if tbcmd.IsRefusal(rerr) && strings.Contains(strings.ToLower(rerr.Error()), "no-such-item") {
			return 0, nil // the module does not hold it: the copy is gone
		}
		return 0, fmt.Errorf("removeitem guid %s (item %d): %w", want, entry, rerr)
	}
	if res.Removed <= 0 {
		return 0, fmt.Errorf("the module removed no unit of item %d instance %s", entry, want)
	}
	items2, ierr := io.items(ctx)
	if ierr != nil {
		return res.Removed, fmt.Errorf("the removal of item %d is UNVERIFIED: %w", entry, ierr)
	}
	if hasBagGUID(items2, want) {
		return res.Removed, fmt.Errorf("the removal of item %d is UNVERIFIED: the given instance %s is still in the bags", entry, want)
	}
	if slots, serr := io.gearSlots(ctx); serr == nil {
		if _, still := wornSlotByGUID(slots, want); still {
			return res.Removed, fmt.Errorf("the removal of item %d is UNVERIFIED: the module removed it but the gear read still shows instance %s worn", entry, want)
		}
		// An occupied row of the same item that names no instance could still
		// be the give's copy: the answer alone is no proof it is gone.
		for slot, s := range slots {
			if int64(s.Item) == entry && strings.TrimSpace(s.GUID) == "" {
				return res.Removed, fmt.Errorf("the removal of item %d is UNVERIFIED: slot %d holds item %d and names no instance, so the given copy cannot be proved gone", entry, slot, entry)
			}
		}
	}
	return res.Removed, nil
}

// removeUnitsByID removes exactly the units a give sent from the bags, for a
// module whose `.tb removeitem` has no instance form. It removes only while
// the bags hold exactly those units AND the instance the give created: any
// other count may hide units the bench did not create, and a stack that no
// longer holds the give's own GUID may be a different copy of the same item,
// so nothing is removed in either case.
func (io *playerGearIO) removeUnitsByID(ctx context.Context, entry int64, units int, guid string) (int, error) {
	if units <= 0 {
		return 0, fmt.Errorf("item %d: the give recorded no units", entry)
	}
	if strings.TrimSpace(guid) == "" {
		return 0, fmt.Errorf("item %d: the record names no given instance, so no copy can be proved the give's", entry)
	}
	items, err := io.items(ctx)
	if err != nil {
		return 0, err
	}
	have := bagUnits(items, entry)
	if have == 0 {
		return 0, nil
	}
	if have != units {
		return 0, fmt.Errorf("the bags hold %d unit(s) of item %d where the give put %d; left in place", have, entry, units)
	}
	if !hasBagGUID(items, guid) {
		return 0, fmt.Errorf("the bags hold %d unit(s) of item %d but not the instance %s the give created; left in place", have, entry, instanceKey(guid))
	}
	tctx, cancel := io.ctxOf(ctx)
	io.expectOwnItemMove(tctx)
	res, raws, rerr := io.TB.RemoveItemByID(tctx, io.Player, uint32(entry), uint32(units))
	cancel()
	io.log(map[string]any{"kind": "removeitem", "player": io.Player, "item_id": entry,
		"reply": firstLines(raws), "removed": res.Removed, "left": res.Left, "why": io.Reason, "error": errText(rerr)})
	if rerr != nil {
		return 0, fmt.Errorf("removeitem %d: %w", entry, rerr)
	}
	if res.Removed != units {
		return res.Removed, fmt.Errorf("the module removed %d unit(s) of item %d where %d had to go", res.Removed, entry, units)
	}
	items2, err := io.items(ctx)
	if err != nil {
		return res.Removed, fmt.Errorf("the removal of item %d is UNVERIFIED: %w", entry, err)
	}
	if left := bagUnits(items2, entry); left != 0 {
		return res.Removed, fmt.Errorf("the removal of item %d is UNVERIFIED: the bags still hold %d unit(s)", entry, left)
	}
	if hasBagGUID(items2, guid) {
		return res.Removed, fmt.Errorf("the removal of item %d is UNVERIFIED: the given instance %s is still in the bags", entry, instanceKey(guid))
	}
	return res.Removed, nil
}

// wornPieceSlot is the slot one instance is worn in, by the bench's one
// instance form (instanceKey), and the piece the gear read named there.
func wornPieceSlot(worn map[int]playerGearPiece, guid string) (int, playerGearPiece, bool) {
	want := instanceKey(guid)
	if want == "" {
		return 0, playerGearPiece{}, false
	}
	for slot, p := range worn {
		if p.Entry != 0 && instanceKey(p.GUID) == want {
			return slot, p, true
		}
	}
	return 0, playerGearPiece{}, false
}

// undoMove undoes one recorded move, naming the INSTANCE every move carries:
// the server may put a piece into its twin slot (a ring can go into either
// finger), and the same entry in the journaled slot may be another copy of
// the item, so an entry alone never proves a move undone or a place right.
// The gear read is re-taken by the caller after each move.
func (io *playerGearIO) undoMove(ctx context.Context, st *playerGearState, mv playerGearMove, worn map[int]playerGearPiece) error {
	switch mv.Kind {
	case "unequipped":
		// The bench took this piece off; put the same instance back into the
		// slot the record names.
		p := playerGearPiece{Slot: mv.Slot, Entry: mv.Entry, GUID: mv.GUID}
		if strings.TrimSpace(p.GUID) == "" {
			return fmt.Errorf("slot %d: the record names no instance of item %d", mv.Slot, mv.Entry)
		}
		putBack := io.landingFor(p.GUID, mv.Slot)
		if slot, cur, found := wornPieceSlot(worn, p.GUID); found {
			if slot == mv.Slot {
				st.setKnown(p)
				return nil
			}
			// The server left the instance in a twin slot: take it off there
			// and put it into its own, never leave it where the record did
			// not move it.
			io.Reason = fmt.Sprintf("teardown: move instance %s from slot %d back to slot %d", instanceKey(p.GUID), slot, mv.Slot)
			moved, why, landing, err := io.unequip(ctx, playerGearPiece{Slot: slot, Entry: cur.Entry, GUID: p.GUID})
			if err != nil {
				return fmt.Errorf("take instance %s off slot %d: %w", instanceKey(p.GUID), slot, err)
			}
			if !moved {
				return fmt.Errorf("slot %d wears item %d but the module did not take instance %s off (%s); left in place",
					slot, cur.Entry, instanceKey(p.GUID), why)
			}
			if landing != nil {
				// This unequip's own answer is the freshest server position.
				putBack = landing
			}
			delete(worn, slot)
		}
		if cur, ok := worn[mv.Slot]; ok && cur.Entry != 0 {
			// The slot holds another copy of the item: it is not the instance
			// this move took off, and it is never pushed into the bags.
			return fmt.Errorf("slot %d holds item %d (instance %s), not the %d (instance %s) this bench took off; left in place",
				mv.Slot, cur.Entry, cur.GUID, p.Entry, instanceKey(p.GUID))
		}
		if _, _, err := io.equip(ctx, p, putBack); err != nil {
			return fmt.Errorf("put item %d back in slot %d: %w", mv.Entry, mv.Slot, err)
		}
		st.setKnown(p)
		return nil
	case "equipped":
		// The bench moved this instance to its slot from the bags; the move
		// is undone when the instance is not worn anywhere. The gear read
		// names the body, so the instance is found wherever the server left
		// it (its own slot, or a twin slot it chose), and only that instance
		// is taken off.
		p := playerGearPiece{Slot: mv.Slot, Entry: mv.Entry, GUID: mv.GUID}
		if strings.TrimSpace(p.GUID) == "" {
			// An older record named no instance: the entry in the named slot
			// is all it names.
			if cur, ok := worn[mv.Slot]; ok && cur.Entry != 0 {
				if cur.Entry != mv.Entry {
					return fmt.Errorf("slot %d holds item %d, not the kit piece %d; left in place", mv.Slot, cur.Entry, mv.Entry)
				}
				moved, why, _, err := io.unequip(ctx, cur)
				if err != nil {
					return fmt.Errorf("take item %d off slot %d: %w", mv.Entry, mv.Slot, err)
				}
				if !moved {
					return fmt.Errorf("slot %d shows item %d but the module did not take it off (%s); left in place", mv.Slot, mv.Entry, why)
				}
			}
			st.clearKnown(mv.Slot)
			return nil
		}
		if slot, cur, found := wornPieceSlot(worn, p.GUID); found {
			moved, why, _, err := io.unequip(ctx, playerGearPiece{Slot: slot, Entry: cur.Entry, GUID: p.GUID})
			if err != nil {
				return fmt.Errorf("take item %d off slot %d: %w", cur.Entry, slot, err)
			}
			if !moved {
				return fmt.Errorf("slot %d shows item %d but the recorded instance %s is not worn (%s); left in place",
					slot, cur.Entry, p.GUID, why)
			}
			delete(worn, slot)
		}
		st.clearKnown(mv.Slot)
		return nil
	case "given":
		// The bench created this instance in the bags; destroy it by its own
		// instance wherever it lies now (a failed equip undo may have left it
		// on the body). Only the recorded instance is ever removed.
		if _, err := io.removeUnits(ctx, mv.Entry, mv.Units, mv.GUID); err != nil {
			return fmt.Errorf("remove the given item %d: %w", mv.Entry, err)
		}
		return nil
	default:
		return fmt.Errorf("unknown player gear move %q on slot %d", mv.Kind, mv.Slot)
	}
}

// playerGearRecorded reports whether the gear record names at least one move
// or an unfinished trial snapshot (an unreadable record counts: fail closed,
// the verdict says the character may be changed).
func playerGearRecorded(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	st, err := loadPlayerGear(path)
	if err != nil {
		return true
	}
	return len(st.Moves) > 0 || st.SnapshotSet
}

// playerGearRestore is one restore's outcome. Lost is set when the serve
// session went away during the restore: an undo or a read ended because its
// connection closed (or its context was spent) and the bounded retries got no
// answer either, so the record was not settled and only a live session can
// finish it.
type playerGearRestore struct {
	Evidence string
	OK       bool
	Diff     string
	Lost     error
	// Dead is set when the character is dead and could not be revived: the
	// record (moves and snapshot) is kept untouched and the next trial's
	// setup replays it after its own revive, so the character is not blocked.
	Dead bool
}

// undoAttempts bounds how often one move's undo is sent when every call comes
// back aborted: the server may hold either side of the move after an aborted
// call, so the moves are safe to repeat, but a session that answers nothing
// must not hold the teardown.
const undoAttempts = 3

// restorePlayerGear is the teardown's restore and gear check over the player
// record. teardown mints the fresh bounded context of each step: the update to
// the record may take longer than one teardown budget, and the trial's own
// cancellation must not reach these calls. It returns the evidence line,
// whether the record was settled, the difference reason when a worn slot still
// does not match the pre-trial snapshot (the trial is INVALID and the sweep
// stops), and the lost session when no undo could be answered at all.
func restorePlayerGear(ctx context.Context, rep *Repeat, tb *tbcmd.Client, path, player string,
	teardown func(context.Context) (context.Context, context.CancelFunc)) playerGearRestore {
	if strings.TrimSpace(player) == "" {
		return playerGearRestore{Evidence: "the player's name is unknown, so the gear record cannot be named"}
	}
	if strings.TrimSpace(path) == "" {
		return playerGearRestore{Evidence: "the player gear record's path is unknown"}
	}
	st, err := loadPlayerGear(path)
	if err != nil {
		return playerGearRestore{Evidence: "the player gear record is unreadable: " + err.Error()}
	}
	io := &playerGearIO{Client: rep.Client, TB: tb, Player: player, Ledger: rep.Ledger, Landings: rep.gearLandings(), Guard: rep.Guard}
	io.Revive = playerRevive(rep.Client, rep.Guard, rep.Ledger, player, 0, 0)
	if teardown != nil {
		io.Step = func() (context.Context, context.CancelFunc) { return teardown(ctx) }
	}
	return recoverPlayerGearResult(ctx, io, path, &st)
}

// recoverPlayerGear undoes every move this bench recorded on the player's
// equipment, newest first, and then proves every slot of the trial's pre-trial
// snapshot back: a piece the record lost is worn again from the bags by its
// own instance, and a slot that still differs is the trial's gear failure.
// Moves and the snapshot stay in the record when they cannot be proved
// undone, so a later run can retry; a copy the bench did not create is never
// removed.
func recoverPlayerGear(ctx context.Context, io *playerGearIO, path string, st *playerGearState) (string, bool, string) {
	res := recoverPlayerGearResult(ctx, io, path, st)
	return res.Evidence, res.OK, res.Diff
}

// recoverPlayerGearResult is recoverPlayerGear with the lost session kept
// apart from an unproved record: the caller must stop a sweep on the first and
// only report the second.
func recoverPlayerGearResult(ctx context.Context, io *playerGearIO, path string, st *playerGearState) playerGearRestore {
	if len(st.Moves) == 0 && !st.SnapshotSet {
		return playerGearRestore{Evidence: "no player gear move to restore", OK: true}
	}
	if why := io.ensureAlive(ctx); why != "" {
		// The put-back would be refused player_dead on every move. Nothing
		// was moved: the record stays as it is for the next setup to replay.
		return playerGearRestore{Evidence: why, Dead: true}
	}
	total := len(st.Moves)
	undone := 0
	var problems []string
	if total > 0 {
		io.gone = nil
		worn, err := io.wornPiecesStep(ctx)
		if err != nil {
			if lost := io.takeGone(); lost != nil {
				return playerGearRestore{Evidence: "teardown connection lost: " + err.Error(), Lost: lost}
			}
			return playerGearRestore{Evidence: "the module's gear read failed: " + err.Error()}
		}
		// dependent is set once an ordered undo fails: a "unequipped" move
		// older in the list often builds on the one that failed (put the
		// off-hand back only after the two-hander is off), so it waits for a
		// later run. A "given" copy is the bench's own by its instance and an
		// "equipped" copy belongs back in the bags whatever else failed, so
		// both are still undone: stopping at the first failure is what left
		// the round-6b kit copies in the bags.
		dependent := false
		for i := len(st.Moves) - 1; i >= 0; i-- {
			mv := st.Moves[i]
			if dependent && mv.Kind == "unequipped" {
				continue
			}
			io.Reason = fmt.Sprintf("teardown: undo the %s of item %d in slot %d", mv.Kind, mv.Entry, mv.Slot)
			if uerr := io.undoMoveStep(ctx, st, mv, worn); uerr != nil {
				if SessionLost(uerr) {
					// Every bounded retry came back aborted: the session is
					// not answering, so the record cannot be settled here. The
					// move stays in the record for a live session's next run.
					parts := []string{fmt.Sprintf("undid %d of %d player gear move(s)", undone, total),
						"teardown connection lost: " + uerr.Error()}
					parts = append(parts, problems...)
					return playerGearRestore{Evidence: strings.Join(parts, "; "), Lost: uerr}
				}
				problems = append(problems, uerr.Error())
				dependent = true
				continue
			}
			st.Moves = append(st.Moves[:i], st.Moves[i+1:]...)
			undone++
			if serr := st.save(path); serr != nil {
				problems = append(problems, "the player gear record cannot be written: "+serr.Error())
				break
			}
			io.gone = nil
			if worn, err = io.wornPiecesStep(ctx); err != nil {
				if lost := io.takeGone(); lost != nil {
					parts := []string{fmt.Sprintf("undid %d of %d player gear move(s)", undone, total),
						"teardown connection lost: " + err.Error()}
					parts = append(parts, problems...)
					return playerGearRestore{Evidence: strings.Join(parts, "; "), Lost: lost}
				}
				problems = append(problems, "the gear read after an undone move failed: "+err.Error())
				break
			}
		}
	}
	parts := []string{fmt.Sprintf("undid %d of %d player gear move(s)", undone, total)}
	if len(problems) > 0 {
		parts = append(parts, problems...)
	}
	io.gone = nil
	proofCtx, cancelProof := io.stepCtx(ctx)
	diff, proved, unproved := io.proveSnapshotWith(proofCtx, st, len(problems) == 0)
	cancelProof()
	if lost := io.takeGone(); lost != nil && diff == "" && !proved {
		// The proof's own reads reached no decision: a slot is not named as a
		// difference, and the session is gone rather than the gear changed.
		parts = append(parts, "teardown connection lost: "+lost.Error())
		return playerGearRestore{Evidence: strings.Join(parts, "; "), Lost: lost}
	}
	if diff != "" {
		// A proved difference always wins over a slot that could not be
		// read: the trial is INVALID and the sweep stops, whatever else is
		// unproved.
		parts = append(parts, "the pre-trial gear is not back: "+diff)
		if unproved != "" {
			parts = append(parts, unproved)
		}
		return playerGearRestore{Evidence: strings.Join(parts, "; "), Diff: diff}
	}
	if unproved != "" {
		parts = append(parts, unproved)
		return playerGearRestore{Evidence: strings.Join(parts, "; ")}
	}
	if !proved {
		parts = append(parts, "the pre-trial gear could not be proved back")
		return playerGearRestore{Evidence: strings.Join(parts, "; ")}
	}
	if len(problems) > 0 {
		return playerGearRestore{Evidence: strings.Join(parts, "; ")}
	}
	if st.SnapshotSet {
		st.clearSnapshot()
		if serr := st.save(path); serr != nil {
			parts = append(parts, "the player gear record cannot be written: "+serr.Error())
			return playerGearRestore{Evidence: strings.Join(parts, "; ")}
		}
	}
	return playerGearRestore{Evidence: strings.Join(parts, "; "), OK: true}
}

// wornPiecesStep is the worn read of one step: a fresh bounded context, so a
// budget an earlier move spent cannot abort it before the call goes out.
func (io *playerGearIO) wornPiecesStep(ctx context.Context) (map[int]playerGearPiece, error) {
	stepCtx, cancel := io.stepCtx(ctx)
	defer cancel()
	return io.wornPieces(stepCtx)
}

// undoMoveStep runs one move's undo, sending it again on a fresh bounded
// context when a call was aborted before an answer — but only after the worn
// state was read again. An aborted call reached no decision: the server may
// have applied the move, so the pre-abort map can name an empty destination
// the move already filled, and a blind retry could push a piece from a
// position the server no longer holds. When the read after the abort fails
// too, the state is unknown and the move is not sent again: the caller reports
// the lost session and leaves the record for a live session's next run.
func (io *playerGearIO) undoMoveStep(ctx context.Context, st *playerGearState, mv playerGearMove, worn map[int]playerGearPiece) error {
	var last error
	revived := false
	for attempt := 1; attempt <= undoAttempts; attempt++ {
		stepCtx, cancel := io.stepCtx(ctx)
		uerr := io.undoMove(stepCtx, st, mv, worn)
		cancel()
		if uerr == nil {
			io.takeGone()
			return nil
		}
		last = uerr
		if !revived && !errors.Is(uerr, errPlayerDeadAtSetup) && isPlayerDeadErr(uerr) && io.Revive != nil {
			// The module says the character is dead although the status read
			// did not: raise it (forced) and send the move again on a fresh
			// worn read. This does not use up an attempt.
			revived = true
			rctx, rcancel := io.stepCtx(ctx)
			rerr := io.Revive(rctx, true)
			rcancel()
			if rerr != nil {
				return fmt.Errorf("%s; the revive failed: %w", uerr.Error(), rerr)
			}
			if next, nerr := io.wornPiecesStep(ctx); nerr == nil {
				worn = next
			}
			attempt--
			continue
		}
		if !CallAborted(uerr) || attempt == undoAttempts {
			return uerr
		}
		next, rerr := io.wornPiecesStep(ctx)
		if rerr != nil {
			if lost := io.takeGone(); lost != nil {
				return lost
			}
			return uerr
		}
		worn = next
		io.log(map[string]any{"kind": "player_gear_retry", "player": io.Player, "item_id": mv.Entry,
			"slot": mv.Slot, "move": mv.Kind, "attempt": attempt, "why": io.Reason, "error": errText(uerr)})
	}
	return last
}

// proveSnapshot compares the server's worn gear with the trial's pre-trial
// snapshot (slot -> instance) and puts a missing piece back from the bags by
// its own instance. It returns the difference lines (slot and instance), and
// whether the snapshot exists at all; unproved names a read that could not
// decide the question. A slot is never emptied to fit a piece. When the
// module's gear read names no instance for an occupied slot, only a confirmed
// client equipment row may name the worn copy: absence from the bags proves
// nothing (the original may be gone while another copy of the same item is
// worn), so without that row the slot is unproved and the snapshot is kept.
func (io *playerGearIO) proveSnapshot(ctx context.Context, st *playerGearState) (diff string, proved bool, unproved string) {
	return io.proveSnapshotWith(ctx, st, true)
}

// proveSnapshotWith is proveSnapshot with repair turned off when an ordered
// undo failed: the state is then not the one the record was written against,
// and a repair equip could push out a piece nothing names.
func (io *playerGearIO) proveSnapshotWith(ctx context.Context, st *playerGearState, repair bool) (diff string, proved bool, unproved string) {
	if !st.SnapshotSet {
		return "", true, ""
	}
	slots, err := io.gearSlots(ctx)
	if err != nil {
		return "", false, "the gear read that must prove the pre-trial gear failed: " + err.Error()
	}
	// Only a repair needs the bags; the worn slots are the server's own word
	// and are compared even when the inventory read fails.
	var items []InvItem
	if repair {
		got, ierr := io.items(ctx)
		if ierr != nil {
			repair = false
		} else {
			items = got
		}
	}
	// Repair first: a snapshot slot that is empty (or wears another copy of
	// the same item) and whose instance is in the bags gets that instance
	// back. A slot holding a different item is never emptied.
	pre := slots
	attempted := map[int]bool{}
	for slot := 0; slot <= 18 && repair; slot++ {
		want, had := st.snapshotPiece(slot)
		if !had || strings.TrimSpace(want.GUID) == "" {
			continue
		}
		got := slots[slot]
		if got.GUID != "" {
			continue // same or different instance: the compare below says which
		}
		if other, found := wornSlotByGUID(slots, want.GUID); found && other != slot {
			// The server left the snapshot's instance in a twin slot (a ring
			// can go into either finger): put it back into the slot the
			// pre-trial read had it in, never accept the twin place. The
			// instance is the snapshot's own, so taking it off moves nothing
			// the snapshot does not name.
			if got.Item != 0 && int64(got.Item) != want.Entry {
				continue // an unrelated piece holds the slot; never push it out
			}
			io.Reason = fmt.Sprintf("teardown: move the pre-trial instance %s from slot %d back to slot %d", want.GUID, other, slot)
			took, _, landing, uerr := io.unequip(ctx, playerGearPiece{Slot: other, Entry: int64(slots[other].Item), GUID: want.GUID})
			attempted[slot] = true
			if uerr != nil {
				continue // the compare below names the slot that still differs
			}
			if !took {
				continue
			}
			io.EmptyDst = true
			moved, sent, eerr := io.equip(ctx, want, landing)
			io.EmptyDst = false
			attempted[slot] = attempted[slot] || sent
			if eerr != nil {
				if moved != "" && moved != instanceKey(want.GUID) {
					return "", false, fmt.Sprintf("the repair of slot %d moved instance %s, not the pre-trial %s", slot, moved, want.GUID)
				}
				continue
			}
			continue
		}
		if slot == 15 {
			if cur, occupied := slots[16]; occupied {
				want16, expected := st.snapshotPiece(16)
				if !expected || instanceKey(cur.GUID) != instanceKey(want16.GUID) {
					// A two-hander put back here releases the off hand, and
					// that piece is not one the snapshot accounts for: never
					// force it into the bags.
					continue
				}
			}
		}
		if got.Item != 0 && int64(got.Item) != want.Entry {
			continue // an unrelated piece holds the slot; never push it out
		}
		if !hasBagGUID(items, want.GUID) {
			continue // nothing to put back (the compare below names it)
		}
		io.Reason = fmt.Sprintf("teardown: put the pre-trial instance %s back in slot %d", want.GUID, slot)
		io.EmptyDst = true
		moved, sent, eerr := io.equip(ctx, want, io.landingFor(want.GUID, slot))
		io.EmptyDst = false
		attempted[slot] = sent
		if eerr != nil {
			if moved != "" && moved != instanceKey(want.GUID) {
				// The repair moved another copy: keep the record for a
				// later run instead of reporting the slot back.
				return "", false, fmt.Sprintf("the repair of slot %d moved instance %s, not the pre-trial %s", slot, moved, want.GUID)
			}
			continue // the compare below names the slot that still differs
		}
	}
	anySent := false
	for _, v := range attempted {
		anySent = anySent || v
	}
	if anySent {
		next, rerr := io.gearSlots(ctx)
		if rerr != nil {
			// The first read's differences in slots no repair touched still
			// stand; a slot a repair may have changed is unproved.
			d, u := snapshotCompare(*st, pre, EquipmentSnapshot{}, nil, attempted)
			for slot := 0; slot <= 18; slot++ {
				if attempted[slot] {
					u = append(u, fmt.Sprintf("slot %d: the repair could not be proved", slot))
				}
			}
			u = append(u, "the gear read after putting a pre-trial piece back failed: "+rerr.Error())
			return strings.Join(d, "; "), false, strings.Join(u, "; ")
		}
		slots = next
	}
	// A repaired slot may now be occupied by a piece the module's read does
	// not name, so the client rows are read only after every repair attempt.
	needEquip := false
	for slot := 0; slot <= 18; slot++ {
		want, had := st.snapshotPiece(slot)
		if !had || strings.TrimSpace(want.GUID) == "" {
			continue
		}
		if got := slots[slot]; got.Item != 0 && got.GUID == "" {
			needEquip = true
		}
	}
	var eq EquipmentSnapshot
	var eqErr error
	if needEquip {
		if io.Client == nil {
			eqErr = fmt.Errorf("no client equipment read can name it")
		} else if eq, eqErr = io.Client.Equipment(ctx); eqErr != nil {
			eqErr = fmt.Errorf("the client equipment read failed: %w", eqErr)
		}
	}
	diffs, unprovedSlots := snapshotCompare(*st, slots, eq, eqErr, nil)
	if len(unprovedSlots) > 0 {
		return strings.Join(diffs, "; "), false, strings.Join(unprovedSlots, "; ")
	}
	return strings.Join(diffs, "; "), len(diffs) == 0, ""

}

// snapshotCompare names the slots whose worn piece differs from the snapshot
// (diffs) and the slots only a client row could name (unproved). skip holds
// the slots a repair already changed.
func snapshotCompare(st playerGearState, slots map[int]tbcmd.GearSlot, eq EquipmentSnapshot, eqErr error, skip map[int]bool) (diffs, unproved []string) {
	for slot := 0; slot <= 18; slot++ {
		if skip[slot] {
			continue
		}
		want, had := st.snapshotPiece(slot)
		got := slots[slot]
		if !had {
			if got.Item != 0 {
				diffs = append(diffs, fmt.Sprintf("slot %d: the pre-trial read had the slot empty, the gear shows item %d", slot, got.Item))
			}
			continue
		}
		if got.Item == 0 {
			diffs = append(diffs, fmt.Sprintf("slot %d: instance %s (item %d) is not worn", slot, want.GUID, want.Entry))
			continue
		}
		if int64(got.Item) != want.Entry {
			diffs = append(diffs, fmt.Sprintf("slot %d: the gear shows item %d where the pre-trial read had item %d (instance %s)",
				slot, got.Item, want.Entry, want.GUID))
			continue
		}
		if got.GUID != "" {
			if instanceKey(got.GUID) != instanceKey(want.GUID) {
				diffs = append(diffs, fmt.Sprintf("slot %d: instance %s is worn where the pre-trial read had instance %s",
					slot, got.GUID, want.GUID))
			}
			continue
		}
		// The module's gear line names no instance: only the client's own
		// confirmed equipment row can name the worn copy. A row the bench's
		// move left unconfirmed or pending, or a missing row, is unproved.
		guid, confirmed := equipRowGUID(eq, slot, want.Entry)
		if !confirmed {
			why := "no confirmed equipment row names the worn copy"
			if eqErr != nil {
				why = eqErr.Error()
			}
			unproved = append(unproved, fmt.Sprintf(
				"slot %d: the module's gear read names no instance and %s (item %d)",
				slot, why, want.Entry))
			continue
		}
		if instanceKey(guid) != instanceKey(want.GUID) {
			diffs = append(diffs, fmt.Sprintf("slot %d: instance %s is worn where the pre-trial read had instance %s",
				slot, guid, want.GUID))
		}
	}
	return diffs, unproved
}

// equipRowGUID is the instance a slot wears according to the client's own
// equipment read, only when that row is the server's word: a row an own move
// left unconfirmed, a pending slot, or a row for another item proves nothing.
func equipRowGUID(eq EquipmentSnapshot, slot int, entry int64) (string, bool) {
	for _, row := range eq.Slots {
		if row.Slot != slot || row.Unconfirmed || eq.pending(slot) ||
			int64(row.ItemEntry) != entry || strings.TrimSpace(row.GUID) == "" {
			continue
		}
		return row.GUID, true
	}
	return "", false
}

// isPlayerDeadErr reports the module's refusal of a move on a dead character
// (EQUIP_ERR_PLAYER_DEAD, error code player_dead).
func isPlayerDeadErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error() + " " + tbErrText(err, nil))
	return strings.Contains(low, "player_dead") || strings.Contains(low, "player dead")
}

// ensureAlive revives the bench's own character when a fresh status read
// names it dead, before the record's put-back. It returns "" when the
// character is alive (or no revive is wired), else the reason it is still
// dead.
func (io *playerGearIO) ensureAlive(ctx context.Context) string {
	if io.Revive == nil {
		return ""
	}
	rctx, cancel := io.stepCtx(ctx)
	defer cancel()
	if err := io.Revive(rctx, false); err != nil {
		return "the player " + io.Player + " is dead and cannot be revived (" + err.Error() +
			"); the gear record is kept and the next trial's setup puts the gear back"
	}
	return ""
}

// playerRevive builds the revive of the bench's own character: a status read,
// then (when it reads dead, or force is set) the GM's own `.revive` through
// the guard, then a bounded wait until the status reads alive. nil when there
// is no client or guard to do it with.
func playerRevive(cl *Client, g *Guard, ledger *Ledger, name string, wait, poll time.Duration) func(context.Context, bool) error {
	if cl == nil || g == nil {
		return nil
	}
	if wait <= 0 {
		wait = 6 * time.Second
	}
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	return func(ctx context.Context, force bool) error {
		if ctx == nil {
			ctx = context.Background()
		}
		st, err, _ := statusReadWithRetry(ctx, cl)
		if err != nil {
			// An unread status proves nothing about death: the put-back goes
			// on and its own answers (player_dead, a lost session) decide.
			return nil
		}
		if !st.Dead && !force {
			return nil
		}
		if serr := g.Send(ctx, "revive", TargetSelf, st.GUID); serr != nil {
			return fmt.Errorf(".revive: %w", serr)
		}
		deadline := time.Now().Add(wait)
		finish := func(rerr error, timedOut bool) error {
			if rerr == nil {
				if ledger != nil {
					ledger.Add(map[string]any{"kind": "player_revived", "player": name, "ok": false,
						"evidence": name + " is still dead after .revive"})
				}
				return fmt.Errorf("%w: still dead after .revive", errPlayerDeadAtSetup)
			}
			if ledger != nil {
				ledger.Add(map[string]any{"kind": "player_revived", "player": name, "ok": false,
					"evidence": name + " status after .revive: " + rerr.Error()})
			}
			if timedOut {
				return errors.New(statusReadTimeoutReason)
			}
			return fmt.Errorf("status after .revive: %w", rerr)
		}
		var last Status
		known := false
		for {
			now, rerr, timedOut := statusReadWithRetryUntil(ctx, cl, deadline)
			if rerr == nil {
				last, known = now, true
				if !now.Dead {
					if ledger != nil {
						ledger.Add(map[string]any{"kind": "player_revived", "player": name, "ok": true,
							"evidence": name + " is alive after .revive, before the gear put-back"})
					}
					return nil
				}
			}
			if cerr := ctx.Err(); cerr != nil {
				return fmt.Errorf("the revive cannot be proved: %w", cerr)
			}
			if !time.Now().Before(deadline) {
				// A read the deadline cut cannot undo the death the last
				// answer proved: after the cap that is the persistent death,
				// not a timeout.
				if known && last.Dead && timedOut {
					return finish(nil, false)
				}
				return finish(rerr, timedOut)
			}
			sleepPoll(ctx, poll, deadline)
			if cerr := ctx.Err(); cerr != nil {
				return fmt.Errorf("the revive cannot be proved: %w", cerr)
			}
			if !time.Now().Before(deadline) {
				if known && last.Dead && timedOut {
					return finish(nil, false)
				}
				return finish(rerr, timedOut)
			}
		}
	}
}
