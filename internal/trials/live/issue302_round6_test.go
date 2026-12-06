package live

// issue302_round6_test.go: bench round 6 of Forever #302, the INVALID causes of the 12-01 sweep that the setup
// owns: a shield kit worn over the hire's own two-hander, a hire the client's unit model never saw at the
// teleport, a level read that only looked at that same 60-yard unit list, a summon proven ready after the pull
// instead of where it was made, and a debuff re-apply the core reports as a refresh.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// The paladin's shield kits now name the one-handed main hand they are paired
// with (9359, Wirt's Third Leg: a mace the class can wear), and the wearer
// equips that piece by its own instance BEFORE the shield. The hire's own
// two-hander is displaced, not removed, and the teardown puts it back. The
// kit is passed shield-first: the order is the bench's, not the JSON's.
func TestShieldKitWearsItsOneHandedPairingAndPutsTheOwnTwoHanderBack(t *testing.T) {
	for _, tc := range []struct {
		level  int
		shield uint32
	}{{40, 9404}, {50, 11631}} {
		t.Run("level-"+itoa(tc.level), func(t *testing.T) {
			prov, _, bags := bagProv(t)
			kit := botGearKit("paladin", "blue", tc.level)
			if len(kit) == 0 {
				t.Fatalf("no paladin blue kit for level %d", tc.level)
			}
			main, off := false, false
			for _, item := range kit {
				bags.itemSlot[item.Entry] = kitSlotIndex(item.Slot)
				switch kitSlotIndex(item.Slot) {
				case 15:
					main = true
				case 16:
					off = true
				}
			}
			if !main || !off {
				t.Fatalf("the level %d kit must name a main hand and its off hand: %+v", tc.level, kit)
			}
			// The shield first, so only the bench's own order can save it.
			for i, j := 0, len(kit)-1; i < j; i, j = i+1, j-1 {
				kit[i], kit[j] = kit[j], kit[i]
			}
			bags.setWorn(15, 999) // the hire's own two-hander
			bags.twoHandWorn = true
			own := itemGUID(t, bags, 999)
			row, err := prov.wearKit(context.Background(), BotSpec{Class: "paladin", Gear: "blue", Level: tc.level}, "Bheal", kit)
			if err != nil {
				t.Fatal(err)
			}
			if !rowOK(row) {
				t.Fatalf("the shield's pairing must be worn: %v", row)
			}
			grants, gerr := prov.grants().forCharacter("test2", "Bheal")
			if gerr != nil {
				t.Fatal(gerr)
			}
			recorded := false
			for _, g := range grants {
				if g.Item != 9359 {
					continue
				}
				recorded = true
				if !g.Worn || g.EquipSlot != 16 || g.Displaced != own {
					t.Fatalf("the one-hander's record must name slot 15 and the hire's own two-hander %s: %+v", own, g)
				}
			}
			if !recorded {
				t.Fatalf("the one-hander's grant is not recorded: %+v", grants)
			}
			if got := bags.wornAt(15); got != 9359 {
				t.Fatalf("the kit's one-hander must be worn in slot 15, got %d", got)
			}
			if got := bags.wornAt(16); got != tc.shield {
				t.Fatalf("the shield must be worn in slot 16, got %d", got)
			}
			ok, notes := prov.restoreKitWear(context.Background(), "Bheal")
			if !ok {
				t.Fatalf("the teardown must put the hire's own two-hander back: %v", notes)
			}
			if got := bags.wornAt(15); got != 999 {
				t.Fatalf("the hire's own two-hander must be worn again, slot 15 holds %d", got)
			}
			if got := bags.wornAt(16); got != 0 {
				t.Fatalf("the shield must be gone from slot 16, holds %d", got)
			}
			if n := bags.count(9359); n != 0 {
				t.Fatalf("the bench's one-hander must be destroyed, the character carries %d", n)
			}
			if n := bags.count(tc.shield); n != 0 {
				t.Fatalf("the bench's shield must be destroyed, the character carries %d", n)
			}
		})
	}
}

// A kit that still names no one-handed pairing stays a kit-data failure: the
// bench never takes off a piece it did not give, and the reason names the
// core's own refusal.
func TestShieldKitWithoutItsPairingIsStillAKitDataInvalid(t *testing.T) {
	prov, _, bags := bagProv(t)
	bags.itemSlot[9404] = kitSlotIndex("off_hand")
	bags.setWorn(15, 999) // the hire's own two-hander
	bags.twoHandWorn = true
	row, err := prov.wearKit(context.Background(), BotSpec{Class: "paladin", Gear: "blue", Level: 40}, "Bheal",
		[]botKitItem{{Entry: 9404, Name: "Olaf's All Purpose Shield", Slot: "off_hand"}})
	if err != nil {
		t.Fatalf("a kit-data refusal is a row, not a stop of the sweep: %v", err)
	}
	if row == nil || rowOK(row) {
		t.Fatalf("the shield must not pass while a two-hander is worn: %v", row)
	}
	ev := rowEvidence(row)
	if !strings.Contains(ev, "kit data") || !strings.Contains(ev, "EQUIP_ERR_2HANDED_EQUIPPED") {
		t.Fatalf("the row must name the kit-data cause: %q", ev)
	}
	if got := bags.wornAt(15); got != 999 {
		t.Fatalf("the hire's own two-hander must stay worn, slot15=%d", got)
	}
}

// The hire is held where its teleport put it (the module's own stay order)
// and its arrival is proved from its own `.tb state` position: the client's
// unit model can keep naming the position it had before the teleport, and the
// hire's state said 0.06 yd while the units read said 86 yd (AFTER-13 trials
// 1, 20, 21).
func TestBringHireHoldsItAndProvesArrivalByItsOwnStatePosition(t *testing.T) {
	h, d := hireHarness(t, -1, 3) // Bmage is never in the client's unit model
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
		if len(fields) < 2 || fields[0] != ".tb" {
			return nil
		}
		switch fields[1] {
		case "tele":
			name := fields[2]
			return stamp(tok,
				"tele-begin #T",
				"tele bot="+name+" status=started map=0 pos=-11926,-1283,85 #T",
				"tele-end count=1 records=1 target="+name+" bots=1 started=1 refused=0 #T",
			)
		case "order":
			name := fields[2]
			return stamp(tok,
				"order-begin #T",
				"order bot="+name+" verb=stay status=queued #T",
				"order-end verb=stay target="+name+" count=1 records=1 queued=1 refused=0 #T",
			)
		case "state":
			name := fields[2]
			return stamp(tok,
				"state-begin #T",
				"state bot="+name+" role=healer rolesrc=forced class=priest level=40 hp=1500 hpmax=1500 hppct=100 "+
					"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no mv=stay "+
					"stuck= engine=yes pos=-11926,-1283,85 map=0 inst=0 dl=self dm=0.4 "+
					"ord=7:ok lastorder=stay co=heal nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 "+
					"eating=no drinking=no resting=no rest_why= #T",
				"state-end count=1 records=1 resting=0 ready=yes target= #T",
			)
		}
		return nil
	}
	h.sit.Now = jumpClock(700 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	why := d.bringHire(ctx, "Bmage")
	if why != "" {
		t.Fatalf("a hire its own state proves in the arena must be brought: %s (holds %v)", why, h.marks.Kinds("hire_hold"))
	}
	found := false
	for _, m := range h.marks.Rows() {
		if strOf(m["kind"]) == "hire_brought" && strOf(m["bot"]) == "Bmage" {
			found = true
			if strOf(m["source"]) != "state" {
				t.Fatalf("the arrival proof must say it read the hire's state: %v", m)
			}
			if dist, _ := m["distance"].(float64); dist > 10 {
				t.Fatalf("a state distance over 10 yd is no arrival: %v", m)
			}
		}
	}
	if !found {
		t.Fatal("no hire_brought mark for the hire the units read never showed")
	}
	// The hold goes out after the teleport, before the hire is measured.
	var teleAt, stayAt = -1, -1
	for i, line := range h.fake.botLines() {
		switch {
		case strings.HasPrefix(line, ".tb tele Bmage "):
			teleAt = i
		case strings.HasPrefix(line, ".tb order Bmage "):
			stayAt = i
		}
	}
	if teleAt < 0 || stayAt < 0 || stayAt < teleAt {
		t.Fatalf("the hire must be told to stay after its teleport: tele=%d stay=%d (%v)", teleAt, stayAt, h.fake.botLines())
	}
}

// An order report that queued nothing for the hire is no acceptance: a hire's
// state sample is no arrival proof without a hold the module confirmed.
func TestHoldHireNeedsAQueuedStayForTheHire(t *testing.T) {
	h, _ := hireHarness(t, 3, 3)
	tb := tbcmd.NewClient(NewTBRunner(h.rep.Client))
	h.fake.botFn = func(raw string) []string {
		line, tok := raw, ""
		if i := strings.LastIndex(raw, " #"); i >= 0 {
			line, tok = raw[:i], raw[i+2:]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != ".tb" || fields[1] != "order" {
			return nil
		}
		return []string{"order-begin #" + tok,
			"order-end verb=stay target=" + fields[2] + " count=0 records=0 queued=0 refused=0 #" + tok}
	}
	if holdHire(context.Background(), tb, h.rep, h.sit, "Bmage") {
		t.Fatal("an empty order report must not count as an accepted stay")
	}
	if marks := h.marks.Kinds("hire_hold"); len(marks) != 1 || boolOf(marks[0]["ok"]) {
		t.Fatalf("the hold mark must say the order was not accepted: %v", marks)
	}
}

// A state position from an earlier pass is no proof for this one: a hire
// observed in the arena while a slower hire was still away, then on another
// map (or with an unreadable state) when the slower hire arrives, must not
// let the repeat start.
func TestHireArrivalNeedsTheSamePassStateProof(t *testing.T) {
	h, d := hireHarness(t, -1, 50) // Bmage is never in the client's unit model; Bheal starts far off
	h.rep.Player = "Atank"
	stamp := func(tok string, lines ...string) []string {
		out := make([]string, len(lines))
		for i, l := range lines {
			out[i] = strings.ReplaceAll(l, " #T", " #"+tok)
		}
		return out
	}
	stateReads := map[string]int{}
	h.fake.botFn = func(raw string) []string {
		line, tok := raw, ""
		if i := strings.LastIndex(raw, " #"); i >= 0 {
			line, tok = raw[:i], raw[i+2:]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != ".tb" {
			return nil
		}
		switch fields[1] {
		case "tele":
			name := fields[2]
			return stamp(tok, "tele-begin #T",
				"tele bot="+name+" status=started map=0 pos=-11926,-1283,85 #T",
				"tele-end count=1 records=1 target="+name+" bots=1 started=1 refused=0 #T")
		case "order":
			name := fields[2]
			return stamp(tok, "order-begin #T",
				"order bot="+name+" verb=stay status=queued #T",
				"order-end verb=stay target="+name+" count=1 records=1 queued=1 refused=0 #T")
		case "state":
			name := fields[2]
			stateReads[name]++
			mapID := 0
			pos := "-11926,-1283,85"
			if name == "Bmage" && stateReads[name] > 1 {
				mapID = 1 // the hire left the arena's map between passes
			}
			if name == "Bheal" {
				pos = "-12800,-400,85" // the slower hire is still away
			}
			return stamp(tok, "state-begin #T",
				"state bot="+name+" role=healer rolesrc=forced class=priest level=40 hp=1500 hpmax=1500 hppct=100 "+
					"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no mv=stay "+
					"stuck= engine=yes pos="+pos+" map="+itoa(mapID)+" inst=0 dl=self dm=0.4 "+
					"ord=7:ok lastorder=stay co=heal nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 "+
					"eating=no drinking=no resting=no rest_why= #T",
				"state-end count=1 records=1 resting=0 ready=yes target= #T")
		}
		return nil
	}
	unitsCalls := 0
	h.fake.hook = func(method string, _ map[string]any) {
		if method != "units" {
			return
		}
		unitsCalls++
		if unitsCalls >= 2 { // the slower hire walks in after the first pass
			h.world.mu.Lock()
			h.world.mobs[other128]["distance"] = 3
			h.world.mu.Unlock()
		}
	}
	h.sit.Now = jumpClock(20 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	why := d.bringHire(ctx, "Bmage")
	if why == "" {
		t.Fatal("a hire whose state left the arena's map must not ride on an earlier pass")
	}
	if !strings.Contains(why, "Bmage") {
		t.Fatalf("the INVALID reason must name the hire that left: %q", why)
	}
}

// When one hire's arrival needs the server state, every hire is checked
// against the arena with it: a cached unit row that still says near cannot
// stand in for a hire the server now places far away.
func TestHireMixedProofNeedsTheCurrentStateForEveryHire(t *testing.T) {
	h, d := hireHarness(t, 1, -1) // Bmage's cached unit row says 1 yd; Bheal is not in the unit model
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
		if len(fields) < 2 || fields[0] != ".tb" {
			return nil
		}
		switch fields[1] {
		case "tele":
			name := fields[2]
			return stamp(tok, "tele-begin #T",
				"tele bot="+name+" status=started map=0 pos=-11926,-1283,85 #T",
				"tele-end count=1 records=1 target="+name+" bots=1 started=1 refused=0 #T")
		case "order":
			name := fields[2]
			return stamp(tok, "order-begin #T",
				"order bot="+name+" verb=stay status=queued #T",
				"order-end verb=stay target="+name+" count=1 records=1 queued=1 refused=0 #T")
		case "state":
			name := fields[2]
			pos := "-11926,-1283,85"
			if name == "Bmage" {
				pos = "-12800,-400,85" // the server has this hire far from the arena
			}
			return stamp(tok, "state-begin #T",
				"state bot="+name+" role=healer rolesrc=forced class=priest level=40 hp=1500 hpmax=1500 hppct=100 "+
					"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no mv=stay "+
					"stuck= engine=yes pos="+pos+" map=0 inst=0 dl=self dm=0.4 "+
					"ord=7:ok lastorder=stay co=heal nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 "+
					"eating=no drinking=no resting=no rest_why= #T",
				"state-end count=1 records=1 resting=0 ready=yes target= #T")
		}
		return nil
	}
	h.sit.Now = jumpClock(20 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	why := d.bringHire(ctx, "Bmage")
	if why == "" {
		t.Fatal("a cached unit position must not pass while the server places that hire far away")
	}
	if !strings.Contains(why, "Bmage") {
		t.Fatalf("the INVALID reason must name the hire the server places far away: %q", why)
	}
}

// A hire provisioned far from the player has no row in the 60-yard unit read;
// the module's own `.tb state` record carries its level, and that record is
// the read-back (AFTER-13 trials 3 and 4).
func TestBotLevelFallsBackToTheModulesStateRecord(t *testing.T) {
	s, f := newSetupFake(t)
	f.units = []map[string]any{{"guid": "0x0000000000000009", "name": "", "type": "player", "level": 12}}
	partyN(s, 6, "Atank", "Bheal")
	s.scriptTB(".tb state", "state-begin #T",
		"state bot=Bheal role=healer rolesrc=forced class=priest level=40 hp=1500 hpmax=1500 hppct=100 "+
			"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no mv=stay "+
			"stuck= engine=yes pos=1.0,2.0,3.0 map=0 inst=0 dl=self dm=2.4 ord=7:ok lastorder=stay "+
			"co=heal nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 eating=no drinking=no "+
			"resting=no rest_why= #T",
		"state-end count=1 records=1 resting=0 ready=yes target= #T")
	row := levelProv(s).ensureLevel(context.Background(), BotSpec{Level: 40}, "Bheal")
	if row == nil || !rowOK(row) {
		t.Fatalf("the state record's level must pass the row: %v", row)
	}
	if got := int(intOf(row["value"])); got != 40 {
		t.Fatalf("the row must carry the level the state named, got %v", row["value"])
	}
}

// The summon's readiness is read where it stands, before the pull: a summon
// the trial's own bots kill while the pull is set up was alive and in the
// level window when it was made, and the fight's own read stamps the row
// (AFTER-13 trial 2: 0/1 alive after the pull).
func TestMobsReadyKeepsTheSummonTimeProof(t *testing.T) {
	f := newFakeServe(t)
	const mob = "0x00000000000000aa"
	f.units = []map[string]any{{"guid": mob, "name": "Summon", "type": "unit", "level": 40, "dead": false}}
	rep := &Repeat{Client: NewClient(f.rpc())}
	tr := &tankRun{r: rep, summoned: []string{mob}}
	row := tr.mobsReadyRow(context.Background(), [2]int{39, 41}, false)
	if boolOf(row["ok"]) {
		t.Fatalf("a summon with no fight is not ready: %v", row)
	}
	if got, _ := row["value"].([]any); len(got) != 1 {
		t.Fatalf("the summon standing in the window must be named: %v", row)
	}
	// A fight on a summon this row never proved ready (an out-of-window
	// refill) must not stamp it.
	other := tr.mobsReadyRow(context.Background(), [2]int{39, 41}, false)
	if foughtReady(other, map[string]bool{"0x00000000000000bb": true}) {
		t.Fatalf("another summon's fight must not stamp this readiness row: %v", other)
	}
	if !foughtReady(other, map[string]bool{"0x00000000000000bb": true, mob: true}) {
		t.Fatalf("the ready summon joining the same fight must stamp it: %v", other)
	}
	// The fight's own read is stale by the time it is asked: the mob died.
	f.mu.Lock()
	f.units = []map[string]any{{"guid": mob, "name": "Summon", "type": "unit", "level": 40, "dead": true}}
	f.mu.Unlock()
	if late := tr.mobsReadyRow(context.Background(), [2]int{39, 41}, true); boolOf(late["ok"]) {
		t.Fatalf("the old post-pull read must fail on the dead summon: %v", late)
	}
	if !foughtReady(row, map[string]bool{mob: true}) {
		t.Fatalf("the fight must stamp the summon-time proof: %v", row)
	}
	if ev := strOf(row["evidence"]); !strings.Contains(ev, "the pull put the summons in combat") {
		t.Fatalf("the stamped row must name the fight: %q", ev)
	}
}

// A re-apply of a debuff already on is a refresh row: the collector accepts
// it as the fresh landing, past its cursor only (a stale refresh proves
// nothing).
func TestAuraOnSinceAcceptsARefreshedAura(t *testing.T) {
	const target = "0x0000000000000001"
	now := time.Now()
	c := &Collector{
		raw:   []map[string]any{{"kind": "aura_refreshed", "seq": 5, "spell_id": 770, "target_guid": target}},
		rawAt: []time.Time{now},
	}
	if !c.AuraOnSince(4, 770, target, now.Add(-time.Second)) {
		t.Fatal("a fresh aura_refreshed row is the landing")
	}
	if c.AuraOnSince(5, 770, target, now.Add(-time.Second)) {
		t.Fatal("a row at the cursor is not fresh")
	}
	if c.AuraOnSince(4, 770, "0x0000000000000002", now.Add(-time.Second)) {
		t.Fatal("another unit's refresh is not this target's")
	}
	if c.AuraOnSince(4, 770, target, now.Add(time.Second)) {
		t.Fatal("a row taken before the apply cannot prove it")
	}
}

// The units proof does not outrank the hire's own state: when every hire has
// a nearby cached unit row, a state read that places one hire outside the
// arena (15 yd) still fails the pass. The near row would otherwise emit
// hire_brought and start the trial without that hire.
func TestHireNearUnitsRowDoesNotOutrankItsOwnStateOutsideTheArena(t *testing.T) {
	h, d := hireHarness(t, 1, 3) // both cached unit rows say inside 10 yd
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
		if len(fields) < 3 || fields[0] != ".tb" {
			return nil
		}
		switch fields[1] {
		case "tele":
			name := fields[2]
			return stamp(tok, "tele-begin #T",
				"tele bot="+name+" status=started map=0 pos=-11926,-1283,85 #T",
				"tele-end count=1 records=1 target="+name+" bots=1 started=1 refused=0 #T")
		case "order":
			name := fields[2]
			return stamp(tok, "order-begin #T",
				"order bot="+name+" verb=stay status=queued #T",
				"order-end verb=stay target="+name+" count=1 records=1 queued=1 refused=0 #T")
		case "state":
			name := fields[2]
			pos := "-11926,-1283,85"
			if name == "Bmage" {
				pos = "-11911,-1283,85" // the server has this hire 15 yd from the arena
			}
			return stamp(tok, "state-begin #T",
				"state bot="+name+" role=healer rolesrc=forced class=priest level=40 hp=1500 hpmax=1500 hppct=100 "+
					"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no mv=stay "+
					"stuck= engine=yes pos="+pos+" map=0 inst=0 dl=self dm=0.4 "+
					"ord=7:ok lastorder=stay co=heal nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 "+
					"eating=no drinking=no resting=no rest_why= #T",
				"state-end count=1 records=1 resting=0 ready=yes target= #T")
		}
		return nil
	}
	h.sit.Now = jumpClock(20 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	why := d.bringHire(ctx, "Bmage")
	if why == "" {
		t.Fatal("a state 15 yd out must fail the pass even when every unit row says near")
	}
	if !strings.Contains(why, "Bmage") || strings.Contains(why, "Bheal") {
		t.Fatalf("the reason must name only the hire its state places outside: %q", why)
	}
	for _, m := range h.marks.Rows() {
		if strOf(m["kind"]) == "hire_brought" && strOf(m["bot"]) == "Bmage" {
			t.Fatalf("the near unit row must not mark the hire arrived against its own state: %v", m)
		}
	}
}

// A hire whose own state names another map fails the pass even with a near
// unit row, and the stop reason says both maps instead of citing a stale
// same-map distance.
func TestHireOnAnotherMapNamesBothMapsInTheStopReason(t *testing.T) {
	h, d := hireHarness(t, 1, 3) // both cached unit rows say inside 10 yd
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
		if len(fields) < 3 || fields[0] != ".tb" {
			return nil
		}
		switch fields[1] {
		case "tele":
			name := fields[2]
			return stamp(tok, "tele-begin #T",
				"tele bot="+name+" status=started map=0 pos=-11926,-1283,85 #T",
				"tele-end count=1 records=1 target="+name+" bots=1 started=1 refused=0 #T")
		case "order":
			name := fields[2]
			return stamp(tok, "order-begin #T",
				"order bot="+name+" verb=stay status=queued #T",
				"order-end verb=stay target="+name+" count=1 records=1 queued=1 refused=0 #T")
		case "state":
			name := fields[2]
			mapID := 0
			if name == "Bmage" {
				mapID = 1 // the server has this hire on another map
			}
			return stamp(tok, "state-begin #T",
				"state bot="+name+" role=healer rolesrc=forced class=priest level=40 hp=1500 hpmax=1500 hppct=100 "+
					"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no mv=stay "+
					"stuck= engine=yes pos=-11926,-1283,85 map="+itoa(mapID)+" inst=0 dl=self dm=0.4 "+
					"ord=7:ok lastorder=stay co=heal nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 "+
					"eating=no drinking=no resting=no rest_why= #T",
				"state-end count=1 records=1 resting=0 ready=yes target= #T")
		}
		return nil
	}
	h.sit.Now = jumpClock(20 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	why := d.bringHire(ctx, "Bmage")
	if why == "" {
		t.Fatal("a hire on another map must fail the pass even when every unit row says near")
	}
	if !strings.Contains(why, "Bmage") || !strings.Contains(why, "map 1") || !strings.Contains(why, "map 0") {
		t.Fatalf("the reason must name the hire and both maps: %q", why)
	}
}

// The stop reason keeps the last readable state map across a failed poll: a
// hire seen on another map, then unreadable and missing from the unit list at
// the deadline, names both maps instead of claiming its state named nothing.
func TestHireStopReasonKeepsTheLastReadableMap(t *testing.T) {
	h, d := hireHarness(t, -1, 3) // Bmage is never in the unit model
	h.rep.Player = "Atank"
	stamp := func(tok string, lines ...string) []string {
		out := make([]string, len(lines))
		for i, l := range lines {
			out[i] = strings.ReplaceAll(l, " #T", " #"+tok)
		}
		return out
	}
	stateReads := map[string]int{}
	h.fake.botFn = func(raw string) []string {
		line, tok := raw, ""
		if i := strings.LastIndex(raw, " #"); i >= 0 {
			line, tok = raw[:i], raw[i+2:]
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != ".tb" {
			return nil
		}
		switch fields[1] {
		case "tele":
			name := fields[2]
			return stamp(tok, "tele-begin #T",
				"tele bot="+name+" status=started map=0 pos=-11926,-1283,85 #T",
				"tele-end count=1 records=1 target="+name+" bots=1 started=1 refused=0 #T")
		case "order":
			name := fields[2]
			return stamp(tok, "order-begin #T",
				"order bot="+name+" verb=stay status=queued #T",
				"order-end verb=stay target="+name+" count=1 records=1 queued=1 refused=0 #T")
		case "state":
			name := fields[2]
			stateReads[name]++
			if stateReads[name] > 1 {
				return nil // the poll that times out cannot read the state
			}
			mapID := 0
			if name == "Bmage" {
				mapID = 1
			}
			return stamp(tok, "state-begin #T",
				"state bot="+name+" role=healer rolesrc=forced class=priest level=40 hp=1500 hpmax=1500 hppct=100 "+
					"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no mv=stay "+
					"stuck= engine=yes pos=-11926,-1283,85 map="+itoa(mapID)+" inst=0 dl=self dm=0.4 "+
					"ord=7:ok lastorder=stay co=heal nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 "+
					"eating=no drinking=no resting=no rest_why= #T",
				"state-end count=1 records=1 resting=0 ready=yes target= #T")
		}
		return nil
	}
	h.sit.Now = jumpClock(20 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	why := d.bringHire(ctx, "Bmage")
	if why == "" {
		t.Fatal("a hire its last readable state placed on another map must not time out unexplained")
	}
	if !strings.Contains(why, "Bmage") || !strings.Contains(why, "map 1") || !strings.Contains(why, "map 0") {
		t.Fatalf("the reason must keep the last readable map and name both: %q", why)
	}
	if !strings.Contains(why, "last readable state") || !strings.Contains(why, "final state read was unavailable") {
		t.Fatalf("a saved map must be labelled as the last readable one: %q", why)
	}
}
