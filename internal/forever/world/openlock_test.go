package world

// G1-1: a locked chest or node is opened by casting a lock-opening spell at it, the way the client does
// (SpellEffects.cpp EffectOpenLock calls GameObject::Use). The failing case first is
// TestServeOpenObjectCastsTheNamedSpellAtTheObject, which the old refusal of spell_id failed. The known spells come
// from the Forever spell data's own names (the ids are never a list carried over from another server), and the open
// tries the next one when the lock names a type this spell does not open (SPELL_FAILED_BAD_TARGETS) or the
// character's lock skill is short (SPELL_FAILED_LOW_CASTLEVEL).

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/foreverspells"
)

// openingWorld is a loot world with a spell table of its own: three generic Opening spells, one "Opening - No
// Text" and one unrelated spell, so the tests prove the names are read from the data.
func openingWorld(t *testing.T) *lootWorld {
	t.Helper()
	table, err := foreverspells.Parse(strings.NewReader(
		"# forever-spells v1 source=TEST\n"+
			"id\tname\tclass\tskill_line\trank\tlevel\trecovery_ms\tcategory_recovery_ms\tcategory\tgcd_ms\tgcd_category\tmechanic\tdispel\tattr0\n"),
		strings.NewReader(
			"# forever-spell-names v1 source=TEST\n"+
				"id\tname\n"+
				"1804\tPick Lock\n"+
				"3365\tOpening\n"+
				"6477\tOpening\n"+
				"6478\tOpening\n"+
				"9999\tFireball\n"+
				"22810\tOpening - No Text\n"))
	if err != nil {
		t.Fatalf("the test spell table: %v", err)
	}
	l := newLootWorld(t)
	l.s.opts.spellTable = table
	return l
}

// learn fills the session's spell book with the ids, as SMSG_SEND_KNOWN_SPELLS does at login.
func learn(t *testing.T, l *lootWorld, ids ...int32) {
	t.Helper()
	dispatchSpellPacket(t, l.s, wire.SMSGSendKnownSpells, r5KnownPayload(ids, nil))
}

func TestServeOpenObjectCastsTheNamedSpellAtTheObject(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 6477)
	l.chest(lootChest, lootIDChest, 2, 0, twoItems()...)
	res, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest), SpellID: 6477})
	if err != nil || !res.OK || res.Window == nil {
		t.Fatalf("open_object: %+v %v", res, err)
	}
	if len(l.casts) != 1 || l.casts[0].spell != 6477 || l.casts[0].flags != 0x800 || l.casts[0].target != lootChest {
		t.Fatalf("casts %+v", l.casts)
	}
	if l.count(wire.CMSGGameObjUse) != 0 || l.count(wire.CMSGGameObjReportUse) != 0 {
		t.Fatal("a spell open also sent the use packet")
	}
}

func TestServeOpenObjectLockedChestCastsTheRoguesPickLock(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 1804)
	l.lockedChest(lootChest, lootIDChest, 2, 0, twoItems()...)
	res, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest)})
	if err != nil || !res.OK || res.Window == nil {
		t.Fatalf("open_object: %+v %v", res, err)
	}
	if len(l.casts) != 1 || l.casts[0].spell != 1804 || l.casts[0].flags != 0x800 || l.casts[0].target != lootChest {
		t.Fatalf("casts %+v", l.casts)
	}
	if l.count(wire.CMSGGameObjUse) != 0 {
		t.Fatal("a locked chest was opened with the use packet")
	}
}

// TestOpenCastWaitsOutTheQuarantineOfASpellItGaveUpOn: a cast that drew no answer is abandoned, and its late packets
// must not be read as the next open's. The next cast of that spell waits the quarantine window out (fight.go).
func TestOpenCastWaitsOutTheQuarantineOfASpellItGaveUpOn(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 6477)
	l.lockedChest(lootChest, lootIDChest, 2, 0, twoItems()...)
	l.onCast = func(*lootWorld, int32, wire.GUID) {} // the server never answers
	res, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest)})
	if err != nil || res.OK {
		t.Fatalf("a cast with no answer: %+v %v", res, err)
	}
	firstEnd := l.now
	until, ok := l.s.fight.quarantinedUntil(6477, firstEnd)
	if !ok {
		t.Fatal("the abandoned spell is not quarantined")
	}
	l.onCast = nil
	if res, err = l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest)}); err != nil || !res.OK {
		t.Fatalf("the second open: %+v %v", res, err)
	}
	var sentAt time.Time
	for _, p := range l.sent {
		if p.core == wire.CMSGCastSpell {
			sentAt = p.at
		}
	}
	if sentAt.Before(until) {
		t.Fatalf("the spell was sent at %v, inside its quarantine until %v", sentAt.Sub(firstEnd), until.Sub(firstEnd))
	}
}

func TestServeOpenObjectRefusesAKnownSpellThatDoesNotOpenLocks(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 9999) // Fireball: known, but not a lock-opening spell
	l.lockedChest(lootChest, lootIDChest, 2, 0)
	if _, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest), SpellID: 9999}); err == nil || !strings.Contains(err.Error(), "not one that opens locks") {
		t.Fatalf("a known non-opening spell answered %v", err)
	}
	if len(l.sent) != 0 {
		t.Fatalf("%d packet(s) sent", len(l.sent))
	}
}

// TestServeOpenObjectRefusesAnUnlearnedSpellOnALockedObject: the object create data carries no lock id, so an
// unlearned spell cannot be verified against this object's lock; it is refused before any packet (fail closed),
// even though the core would cast an object's own lock spell without the book.
func TestServeOpenObjectRefusesAnUnlearnedSpellOnALockedObject(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 6477)
	l.lockedChest(lootChest, lootIDChest, 2, 0)
	if _, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest), SpellID: 1804}); err == nil || !strings.Contains(err.Error(), "knows") {
		t.Fatalf("an unlearned spell answered %v", err)
	}
	if len(l.sent) != 0 {
		t.Fatalf("%d packet(s) sent", len(l.sent))
	}
}

// TestCastOpenAtDoesNotSendOnAnEndedContext: a caller whose deadline already ended gets no packet.
func TestCastOpenAtDoesNotSendOnAnEndedContext(t *testing.T) {
	l := openingWorld(t)
	l.lockedChest(lootChest, lootIDChest, 2, 0)
	o, ok := l.s.world.Object(lootChest)
	if !ok {
		t.Fatal("the chest is not in the model")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := l.s.castOpenAt(ctx, o, 6477, func() bool { return false })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("castOpenAt answered %v", err)
	}
	if len(l.sent) != 0 {
		t.Fatalf("%d packet(s) sent", len(l.sent))
	}
}

// TestCastOpenAtCancelsWhenTheContextEndsMidCast: an open cast the caller gave up on is canceled, and the call
// waits out its bounded cleanup, instead of leaving the core to finish the cast alone.
func TestCastOpenAtCancelsWhenTheContextEndsMidCast(t *testing.T) {
	l := openingWorld(t)
	l.lockedChest(lootChest, lootIDChest, 2, 0)
	o, ok := l.s.world.Object(lootChest)
	if !ok {
		t.Fatal("the chest is not in the model")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sctx, scancel := context.WithCancel(context.Background())
	l.s.ctx = sctx
	l.onCast = func(*lootWorld, int32, wire.GUID) {
		// The caller and the session both end while the cast is still running: the cleanup write must not ride
		// either context.
		scancel()
		cancel()
	}
	err := l.s.castOpenAt(ctx, o, 6477, func() bool { return false })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("castOpenAt answered %v", err)
	}
	if l.count(wire.CMSGCancelCast) != 1 {
		t.Fatalf("%d cancel packet(s)", l.count(wire.CMSGCancelCast))
	}
}

// TestOpenCastIgnoresAnUnrelatedLootWindow: another owner's window must not end the cast wait, or the cast would
// be forgotten while the core still runs it.
func TestOpenCastIgnoresAnUnrelatedLootWindow(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 6477)
	l.lockedChest(lootChest, lootIDChest, 2, 0)
	other := wire.GUID{Low: 0x7777, High: uint64(objects.TypeGameObject) << 58}
	l.onCast = func(f *lootWorld, _ int32, _ wire.GUID) {
		f.deliver(wire.SMSGLootResponse, fakeLootWindow(other, lootIDChest, 0, 0, nil))
	}
	res, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest)})
	if err != nil || res.OK {
		t.Fatalf("an unrelated window ended the open: %+v %v", res, err)
	}
	if l.count(wire.CMSGCancelCast) != 1 {
		t.Fatalf("%d cancel packet(s)", l.count(wire.CMSGCancelCast))
	}
}

// TestOpenCastHonoursTheEndedContextBeforeTheFallbackUse: a refusal that lands as the caller's deadline ends must
// not reach the use fallback, which would act on the object after the method reported the timeout.
func TestOpenCastHonoursTheEndedContextBeforeTheFallbackUse(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 6477)
	l.lockedChest(lootChest, lootIDChest, 2, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l.onCast = func(f *lootWorld, spell int32, _ wire.GUID) {
		f.server(wire.SMSGCastFailed, buildCastFailed(wire.EmptyGUID, spell, 13))
		cancel()
	}
	res, err := l.s.serveOpenObject(ctx, serveOpenObjectParams{GUID: GUID(lootChest)})
	if res.OK {
		t.Fatalf("the open reported success after the deadline: %+v %v", res, err)
	}
	if n := l.count(wire.CMSGGameObjUse) + l.count(wire.CMSGGameObjReportUse); n != 0 {
		t.Fatalf("%d use packet(s) sent after the deadline", n)
	}
}

func TestServeOpenObjectRefusesAnUnknownSpellWithoutAPacket(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 6477)
	l.chest(lootChest, lootIDChest, 2, 0)
	if _, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest), SpellID: 9999}); err == nil || !strings.Contains(err.Error(), "knows") {
		t.Fatalf("an unknown spell answered %v", err)
	}
	if len(l.sent) != 0 {
		t.Fatalf("%d packet(s) sent", len(l.sent))
	}
}

func TestServeOpenObjectLockedChestRetriesTheKnownOpeningSpells(t *testing.T) {
	l := openingWorld(t)
	// The book order is not the data's: the open tries the named spells ascending.
	learn(t, l, 6478, 9999, 6477, 3365)
	l.castFail = map[int32]int32{3365: 13, 6477: 73} // bad targets, low cast level
	l.lockedChest(lootChest, lootIDChest, 2, 0, twoItems()...)
	res, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest)})
	if err != nil || !res.OK || res.Window == nil || len(res.Window.Items) != 2 {
		t.Fatalf("open_object: %+v %v", res, err)
	}
	var spells []int32
	for _, c := range l.casts {
		spells = append(spells, c.spell)
	}
	if !slices.Equal(spells, []int32{3365, 6477, 6478}) {
		t.Fatalf("casts %v", spells)
	}
	if l.count(wire.CMSGGameObjUse) != 0 {
		t.Fatal("a locked chest was opened with the use packet")
	}
}

func TestServeOpenObjectLockedChestReportsTheRefusals(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 6477, 6478)
	l.castFail = map[int32]int32{6477: 13}
	l.lockedChest(lootChest, lootIDChest, 2, 0)
	res, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest), SpellID: 6477})
	if err != nil {
		t.Fatalf("a refused cast was an RPC error: %v", err)
	}
	if res.OK || res.Event == nil || res.Event.Text == "" {
		t.Fatalf("answer %+v", res)
	}
	if !strings.Contains(res.Event.Text, "bad targets") {
		t.Fatalf("event text %q", res.Event.Text)
	}
	if l.s.methodLoot != nil {
		t.Fatal("a refused open held a window")
	}
	if l.count(wire.CMSGGameObjUse) != 0 {
		t.Fatal("a named spell fell back to the use packet")
	}
}

func TestServeOpenObjectLockedChestFallsBackToTheUsePacket(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 6477, 6478)
	l.castFail = map[int32]int32{6477: 13, 6478: 73}
	l.lockedChest(lootChest, lootIDChest, 2, 0, twoItems()...)
	res, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest)})
	if err != nil || !res.OK || res.Window == nil || len(res.Window.Items) != 2 {
		t.Fatalf("open_object: %+v %v", res, err)
	}
	if len(l.casts) != 2 || l.count(wire.CMSGGameObjUse) != 1 {
		t.Fatalf("casts %+v, use packets %d", l.casts, l.count(wire.CMSGGameObjUse))
	}
	if !strings.Contains(strings.Join(l.lines, "\n"), "using it") {
		t.Fatalf("no fallback log line: %q", l.lines)
	}
}

func TestServeOpenObjectLockedChestWithoutAnOpeningSpellUsesTheObject(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 9999)
	l.lockedChest(lootChest, lootIDChest, 2, 0, twoItems()...)
	res, err := l.s.serveOpenObject(context.Background(), serveOpenObjectParams{GUID: GUID(lootChest)})
	if err != nil || !res.OK || res.Window == nil {
		t.Fatalf("open_object: %+v %v", res, err)
	}
	if len(l.casts) != 0 || l.count(wire.CMSGGameObjUse) != 1 {
		t.Fatalf("casts %+v, use packets %d", l.casts, l.count(wire.CMSGGameObjUse))
	}
}

// TestLootTargetCastsAtALockedObjectForThePlanObjectSteps: the plan's loot_object and use_object ports both read a
// window through lootTarget, so a locked object is opened there the same way.
func TestLootTargetCastsAtALockedObjectForThePlanObjectSteps(t *testing.T) {
	l := openingWorld(t)
	learn(t, l, 6477)
	l.lockedChest(lootChest, lootIDChest, 2, 0, twoItems()...)
	o, ok := l.s.world.Object(lootChest)
	if !ok {
		t.Fatal("the chest is not in the model")
	}
	release, err := l.s.lootTarget(context.Background(), o)
	defer release()
	if err != nil {
		t.Fatalf("lootTarget: %v", err)
	}
	if len(l.casts) != 1 || l.casts[0].spell != 6477 || l.s.loot.window == nil {
		t.Fatalf("casts %+v window %+v", l.casts, l.s.loot.window)
	}
}
