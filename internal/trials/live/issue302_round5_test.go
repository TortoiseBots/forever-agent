package live

// issue302_round5_test.go: bench round 5 of Forever #302. The module's
// `.tb removeitem <character> guid <instance>` destroys one exact instance
// wherever it lies, worn or in the bags. That is what the clear now uses: the
// bot's own item-push poll re-equips a piece the moment an `.tb unequip` puts
// it in the bags, so the old unequip-then-remove path removed nothing and left
// the bench's copy worn (17 SKIPs of the 12-01 sweep). A module without the
// instance form still gets the old path, but its teardown is never claimed
// proved.

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestClearByInstanceBeatsTheBotsReEquip: the fake bot puts the piece straight
// back on after an unequip (the item-push poll). The instance form destroys the
// worn copy in place, and the reply and the gear read are in the run ledger.
func TestClearByInstanceBeatsTheBotsReEquip(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.itemSlot[7720] = 0 // a head piece: `.tb additem` wears it
	bags.reEquipAfterUnequip = true
	if _, err := prov.giveItem(context.Background(), "Bheal", "Whitemane's Chapeau", 7720, 1); err != nil {
		t.Fatal(err)
	}
	if got := bags.wornAt(0); got != 7720 {
		t.Fatalf("the fake must wear the given piece, slot 0 holds %d", got)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if !ok {
		t.Fatalf("the instance form must clear the worn piece even when the bot re-equips: %q", ev)
	}
	if got := bags.count(7720); got != 0 {
		t.Fatalf("the worn copy must be destroyed, the character carries %d", got)
	}
	rm := bags.seen(".tb removeitem")
	if len(rm) != 1 || !strings.Contains(rm[0], " guid ") {
		t.Fatalf("the clear must use the instance form once, saw %v", rm)
	}
	if got := bags.seen(".tb unequip"); len(got) != 0 {
		t.Fatalf("no unequip may precede the instance removal, saw %v", got)
	}
	if rows := prov.Ledger.OfKind("removeitem"); len(rows) != 1 || !strings.Contains(strOf(rows[0]["reply"]), "removed=1") {
		t.Fatalf("the removal's reply must be ledgered, saw %v", rows)
	}
	if rows := prov.Ledger.OfKind("gear"); len(rows) == 0 {
		t.Fatal("the gear read that proves the instance gone must be ledgered")
	}
}

// TestClearWithoutTheGuidFormFallsBackAndNeverClaimsSuccess: a module without
// the instance form answers the guid form with its typed error record (`error
// code=bad-id cmd=removeitem msg=guid`). The old path still takes the copy
// back, but the teardown is reported unproven and the reason names the missing
// form, so a run can never treat it as proved.
func TestClearWithoutTheGuidFormFallsBackAndNeverClaimsSuccess(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.itemSlot[7720] = 0
	bags.unknownRemoveItemGuid = true
	if _, err := prov.giveItem(context.Background(), "Bheal", "Whitemane's Chapeau", 7720, 1); err != nil {
		t.Fatal(err)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok {
		t.Fatalf("a fallback without the instance form must never claim success: %q", ev)
	}
	if !strings.Contains(ev, "UNPROVEN") {
		t.Fatalf("the reason must say the teardown is unproven: %q", ev)
	}
	if got := bags.count(7720); got != 0 {
		t.Fatalf("the fallback should still take the piece back, the character carries %d", got)
	}
	if got := bags.seen(".tb removeitem Bheal guid"); len(got) != 1 {
		t.Fatalf("the instance form must be tried once, saw %v", got)
	}
}

// TestTheOldPathFailsWhenTheBotReEquips: the same re-equip race with the
// instance form unavailable reproduces the sweep's failure: the unequip is
// undone and the bag-only removal removes nothing, so the copy stays carried
// and the clear fails. This is the bug the instance form fixes.
func TestTheOldPathFailsWhenTheBotReEquips(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.itemSlot[7720] = 0
	bags.unknownRemoveItemGuid = true
	bags.reEquipAfterUnequip = true
	if _, err := prov.giveItem(context.Background(), "Bheal", "Whitemane's Chapeau", 7720, 1); err != nil {
		t.Fatal(err)
	}
	ev, ok := prov.ClearGiven(context.Background(), "Bheal")
	if ok {
		t.Fatalf("the old path must not claim the re-equipped piece cleared: %q", ev)
	}
	if got := bags.wornAt(0); got != 7720 {
		t.Fatalf("the re-equipped copy must still be worn, slot0=%d", got)
	}
	// The fallback's bag-only removal is what the re-equip beat: it must have
	// answered that it removed no unit, the difference from the instance form's
	// clear (TestClearByInstanceBeatsTheBotsReEquip, where the copy is destroyed
	// in place and nothing is removed by id).
	if !strings.Contains(ev, "the module removed no unit of the 1 the give sent") {
		t.Fatalf("the old path's bag-only removal must find nothing after the re-equip: %q", ev)
	}
	if got := bags.seen(".tb removeitem Bheal guid"); len(got) != 1 {
		t.Fatalf("the instance form must be tried once before the fallback, saw %v", got)
	}
	if got := bags.seen(".tb removeitem Bheal 7720"); len(got) != 1 {
		t.Fatalf("the fallback must send the id form exactly once, saw %v", got)
	}
}

// TestBringHireTracksItsStatePositionAndNamesTheLastDistance: while a hire is
// awaited, its own `.tb state` position is logged once a second, and a hire
// the 100-yard unit read never shows still ends its repeat INVALID with the
// distance its own state last named (the 94-98 yd INVALIDs of #302).
func TestBringHireTracksItsStatePositionAndNamesTheLastDistance(t *testing.T) {
	h, d := hireHarness(t, -1, -1) // neither hire is in the unit read
	h.rep.Player = "Atank"
	stamp := func(tok string, lines ...string) []string {
		out := make([]string, len(lines))
		for i, l := range lines {
			out[i] = strings.ReplaceAll(l, " #T", " #"+tok)
		}
		return out
	}
	h.fake.botFn = func(raw string) []string {
		line, tok := raw, ""
		if i := strings.LastIndex(raw, " #"); i >= 0 {
			line, tok = raw[:i], raw[i+2:]
		}
		fields := strings.Fields(line)
		switch {
		case len(fields) >= 3 && fields[0] == ".tb" && fields[1] == "tele":
			name := fields[2]
			return stamp(tok,
				"tele-begin #T",
				"tele bot="+name+" status=started map=0 pos=-11926,-1283,85 #T",
				"tele-end count=1 records=1 target="+name+" bots=1 started=1 refused=0 #T",
			)
		case len(fields) >= 3 && fields[0] == ".tb" && fields[1] == "state":
			name := fields[2]
			return stamp(tok,
				"state-begin #T",
				"state bot="+name+" role=healer rolesrc=forced class=priest level=40 hp=1500 hpmax=1500 hppct=100 "+
					"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no mv=follow "+
					"stuck= engine=yes pos=-11926,-1188,85 map=0 inst=0 dl=self dm=2.4 "+
					"ord=7:ok lastorder=follow co=heal nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 "+
					"eating=no drinking=no resting=no rest_why= #T",
				"state-end count=1 records=1 resting=0 ready=yes target= #T",
			)
		}
		return nil
	}
	h.sit.Now = jumpClock(20 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	why := d.bringHire(ctx, "Bmage")
	if !strings.Contains(why, "Bmage") || !strings.Contains(why, "last seen at 95.0 yd by its own state read") {
		t.Fatalf("the INVALID reason must name the last state distance: %q", why)
	}
	found := false
	for _, m := range h.marks.Rows() {
		if strOf(m["kind"]) != "hire_position" || strOf(m["bot"]) != "Bmage" {
			continue
		}
		found = true
		if d, _ := m["distance"].(float64); d != 95 {
			t.Fatalf("the position mark must carry the arena distance, got %v", m)
		}
	}
	if !found {
		t.Fatal("no hire_position mark: the hire's own position was never logged")
	}
}

// TestEarlierBaggedRecordWithoutTheGuidFormFallsBack: the run start finds an
// earlier give's recorded instance in the bags (nothing worn) on a module
// without the instance form. The id form still removes the units the record
// proves, and the run start reports the clear unproven instead of claiming it.
func TestEarlierBaggedRecordWithoutTheGuidFormFallsBack(t *testing.T) {
	prov, _, bags := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.Run = "run-b"
	bags.set(1708, 20)
	seedEarlierGrant(t, prov.GrantPath, map[string]any{
		"server": "test2", "character": "Bheal", "item": 1708, "guid": "1",
		"units": 20, "baseline": 0, "grant": 7031})
	bags.unknownRemoveItemGuid = true
	err := prov.benchStart(context.Background(), "Bheal", []uint32{1708})
	if err == nil || !strings.Contains(err.Error(), "UNPROVEN") {
		t.Fatalf("the run start must report the fallback unproven: %v", err)
	}
	if got := bags.count(1708); got != 0 {
		t.Fatalf("the fallback must still remove the record's units, bags=%d", got)
	}
}
