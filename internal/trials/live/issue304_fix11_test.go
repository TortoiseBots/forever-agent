package live

// issue304_fix11_test.go: round 11 of PR #304. The older-release journal is
// adopted when a character's own journal is opened first. If an older file
// cannot be read, or its records cannot be moved, the new journal must not
// read as empty: the run start fails closed and the trial is refused instead
// of treating leftovers as the hire's own.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// legacyGrantPathFor is the journal an older release wrote for one key (the
// slot player running a trial): <state dir>/items-grants-<server>-<key>.json.
// Adoption reads that namespace only; nothing writes one any more.
func legacyGrantPathFor(server, key string) string {
	return filepath.Join(ArenaStateDir(), "items-grants-"+safeName(server)+"-"+safeName(key)+".json")
}

// TestUnreadableLegacyJournalFailsClosed: an older journal that cannot be
// read may hold records for this character. The character's journal must not
// read as "nothing was ever given"; the run start returns the error and the
// existing baseline refusal keeps the trial off the character.
func TestUnreadableLegacyJournalFailsClosed(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	legacy := legacyGrantPathFor("test2", "Aplayer")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("{not a journal"), 0o644); err != nil {
		t.Fatal(err)
	}
	prov := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	if _, _, err := prov.clearEarlierRun(context.Background(), "Dru"); err == nil {
		t.Fatal("the run start must fail closed when an older journal cannot be read")
	}
	if reason := prov.startBench(context.Background(), "Dru"); !strings.Contains(reason, "cannot be proved") {
		t.Fatalf("the trial must be refused with the existing baseline reason, got %q", reason)
	}
	if err := prov.grantsFor("Dru").writable(); err == nil {
		t.Fatal("the give's write check must not pass on an unproven journal")
	}
}

// TestUnmovedLegacyJournalFailsClosed: the records of an older journal that
// cannot be moved to the character's own journal are still leftovers. The
// journal is not created empty and the run start refuses the character.
func TestUnmovedLegacyJournalFailsClosed(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	legacy := legacyGrantPathFor("test2", "Aplayer")
	rec := ItemGrant{Server: "test2", Character: "Dru", Item: 9420,
		GUID: "00000000000000000000000000000009", Units: 1, Baseline: 0, Grant: 9001}
	if err := (&grantFile{path: legacy}).add([]ItemGrant{rec}); err != nil {
		t.Fatal(err)
	}
	// The journal's store writes <journal>.tmp first; a directory there makes
	// the move fail whatever the account can write.
	target := GrantPathFor("test2", "Dru")
	if err := os.MkdirAll(target+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	prov := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	if _, _, err := prov.clearEarlierRun(context.Background(), "Dru"); err == nil {
		t.Fatal("the run start must fail closed when an older journal's records cannot be moved")
	}
	if _, serr := os.Stat(target); !os.IsNotExist(serr) {
		t.Fatalf("a journal that could not be adopted must not be created, stat err=%v", serr)
	}
	if reason := prov.startBench(context.Background(), "Dru"); !strings.Contains(reason, "cannot be proved") {
		t.Fatalf("the trial must be refused with the existing baseline reason, got %q", reason)
	}
}

// TestLegacyJournalCleanupFailureIsNotImportedTwice: the records move to the
// character's journal before they leave the older one. When the older file
// cannot be rewritten, the adoption has not finished: the run start fails
// closed, and the duplicate the older file still holds must never be imported
// again after the character's journal was consumed and emptied.
func TestLegacyJournalCleanupFailureIsNotImportedTwice(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	legacy := legacyGrantPathFor("test2", "Aplayer")
	rec := ItemGrant{Server: "test2", Character: "Dru", Item: 9420,
		GUID: "00000000000000000000000000000009", Units: 1, Baseline: 0, Grant: 9001}
	if err := (&grantFile{path: legacy}).add([]ItemGrant{rec}); err != nil {
		t.Fatal(err)
	}
	// The older journal's own store writes <journal>.tmp first; a directory
	// there makes its rewrite fail while the character's journal is writable.
	if err := os.MkdirAll(legacy+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	prov := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	if _, _, err := prov.clearEarlierRun(context.Background(), "Dru"); err == nil {
		t.Fatal("the run start must fail closed when the older journal cannot be cleaned")
	}
	target := GrantPathFor("test2", "Dru")
	if err := (&grantFile{path: target}).retire([]ItemGrant{rec}); err != nil {
		t.Fatal(err)
	}
	next := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	if got, err := next.grantsFor("Dru").forCharacter("test2", "Dru"); err != nil || len(got) != 0 {
		t.Fatalf("a consumed grant must not be imported again from the older journal: %v %+v", err, got)
	}
}

// TestOneMigratedLegacyKeyDoesNotSkipAnotherCharactersAdoption: freeing one
// older journal of its records must not make that key look like a character's
// own, already-migrated journal. Aplayer's old journal holds only Dru's
// record; after Dru's adoption a later run hiring Aplayer must still find
// Aplayer's record in another older journal.
func TestOneMigratedLegacyKeyDoesNotSkipAnotherCharactersAdoption(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dru := ItemGrant{Server: "test2", Character: "Dru", Item: 9420,
		GUID: "00000000000000000000000000000009", Units: 1, Baseline: 0, Grant: 9001}
	if err := (&grantFile{path: legacyGrantPathFor("test2", "Aplayer")}).add([]ItemGrant{dru}); err != nil {
		t.Fatal(err)
	}
	ap := ItemGrant{Server: "test2", Character: "Aplayer", Item: 9421,
		GUID: "0000000000000000000000000000000a", Units: 1, Baseline: 0, Grant: 9002}
	if err := (&grantFile{path: legacyGrantPathFor("test2", "Bplayer")}).add([]ItemGrant{ap}); err != nil {
		t.Fatal(err)
	}
	prov := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	if got, err := prov.grantsFor("Dru").forCharacter("test2", "Dru"); err != nil || len(got) != 1 {
		t.Fatalf("Dru's adoption must move its own record: %v %+v", err, got)
	}
	next := &Provisioner{Server: "test2", Player: "Cplayer", GrantPerCharacter: true}
	got, err := next.grantsFor("Aplayer").forCharacter("test2", "Aplayer")
	if err != nil || len(got) != 1 || got[0].GUID != ap.GUID {
		t.Fatalf("a later hire of Aplayer must still adopt its record from the older journal: %v %+v", err, got)
	}
}

// TestUnlistableLegacyDirectoryFailsClosed: a state dir that denies listing
// but still allows exact-name access must not read as "no older journals".
// The run start refuses the character, and once the dir can be listed again a
// fresh run adopts the records.
func TestUnlistableLegacyDirectoryFailsClosed(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := ArenaStateDir()
	rec := ItemGrant{Server: "test2", Character: "Dru", Item: 9420,
		GUID: "00000000000000000000000000000009", Units: 1, Baseline: 0, Grant: 9001}
	if err := (&grantFile{path: legacyGrantPathFor("test2", "Aplayer")}).add([]ItemGrant{rec}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o311); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	prov := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	if _, _, err := prov.clearEarlierRun(context.Background(), "Dru"); err == nil {
		t.Fatal("the run start must fail closed when the state dir cannot be listed")
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	next := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	if got, err := next.grantsFor("Dru").forCharacter("test2", "Dru"); err != nil || len(got) != 1 {
		t.Fatalf("a fresh run must adopt the records once the dir can be listed: %v %+v", err, got)
	}
}

// TestExtraWithAnUnprovenBaselineIsNotPresent: a bench extra whose run start
// cannot prove its bags (here: an earlier record that names no units) is not
// a present hire. Its bot_items SKIP is a refused baseline, not the benign
// "the overlay has no kit for this class" SKIP, so a trial that needs
// extra_bots_present must end SKIPPED instead of scoring on an inventory the
// bench cannot account for.
func TestExtraWithAnUnprovenBaselineIsNotPresent(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s, f := newSetupFake(t)
	f.units = []map[string]any{
		{"guid": "0x0000000000000004", "name": "Dru", "type": "player", "level": 60,
			"health": 3000, "max_health": 3000, "power": 2000, "max_power": 2000,
			"in_combat": false, "auras": []any{}, "casting": nil, "target": ""},
	}
	tok := "#T"
	s.scriptTB(".tb login", "TortoiseBots: Dru is logging in.")
	s.scriptTB(".tb engine", "TortoiseBots: engine on.")
	state := "state bot=Dru role=dps rolesrc=forced class=priest level=60 hp=3000 hpmax=3000 hppct=100 " +
		"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no " +
		"mv=follow stuck= engine=yes pos=1.0,2.0,3.0 map=0 inst=0 dl=self dm=2.4 ord=7:ok lastorder=stay " +
		"co= nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 eating=no drinking=no " +
		"resting=no rest_why= " + tok
	s.scriptTB(".tb state", "state-begin "+tok, state,
		"state-end count=1 records=1 resting=0 ready=yes target= "+tok)
	s.scriptTB(".tb role Dru dps", "role-begin "+tok,
		"role bot=Dru role=dps seq=7 status=queued "+tok,
		"role-end role=dps target=Dru count=1 records=1 queued=1 "+tok)
	partyN(s, 4, "Atank", "Dru")
	journal := GrantPathFor("test2", "Dru")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	seedEarlierGrant(t, journal, map[string]any{
		"server": "test2", "character": "Dru", "item": 1708, "guid": "1", "grant": 7003})
	trial := map[string]any{"extra_bots": []any{map[string]any{
		"class": "priest", "role": "dps", "level": float64(60), "gear": "blue", "items": []any{},
	}}}
	prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner),
		Guard:  NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester}),
		Ledger: NewLedger(""), Player: "Atank", Pool: map[string][]string{"priest": {"Dru"}},
		Server: "test2", GrantPerCharacter: true, Baseline: NewRunBaseline(), Run: "run-b",
		OnBench: func(name string) bool { return strings.EqualFold(name, "Dru") }}
	_, rows, err := prov.ProvisionExtras(context.Background(), trial, map[string]any{"player": gTester}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var present map[string]any
	for _, r := range rows {
		if strOf(r["id"]) == "extra_bots_present" {
			present = r
		}
	}
	if present == nil {
		t.Fatalf("no extra_bots_present row: %v", rows)
	}
	if rowOK(present) {
		t.Fatalf("an unproven baseline must not count as a present hire: %v", present)
	}
	if ev := rowEvidence(present); !strings.Contains(ev, "polluted baseline") {
		t.Fatalf("the presence row must name the refused baseline: %q", ev)
	}
}

// TestExtraWithAMissingKitStillProvesItsBaseline: the overlay's missing kit is
// a SKIP, but only after the bench character's run start proved what an
// earlier run left. A missing kit must not skip that proof and leave an
// unprovable baseline standing.
func TestExtraWithAMissingKitStillProvesItsBaseline(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s, f := newSetupFake(t)
	f.units = []map[string]any{
		{"guid": "0x0000000000000004", "name": "Dru", "type": "player", "level": 60,
			"health": 3000, "max_health": 3000, "power": 2000, "max_power": 2000,
			"in_combat": false, "auras": []any{}, "casting": nil, "target": ""},
	}
	tok := "#T"
	s.scriptTB(".tb login", "TortoiseBots: Dru is logging in.")
	s.scriptTB(".tb engine", "TortoiseBots: engine on.")
	state := "state bot=Dru role=dps rolesrc=forced class=hunter level=60 hp=3000 hpmax=3000 hppct=100 " +
		"power=mana pw=2000 pwmax=2000 st=non-combat incombat=no tgt= tgtentry= tgthp= victim= hold=no " +
		"mv=follow stuck= engine=yes pos=1.0,2.0,3.0 map=0 inst=0 dl=self dm=2.4 ord=7:ok lastorder=stay " +
		"co= nc= cast_queued=0 cast_delivered=0 cast_dropped=0 cast_pending=0 eating=no drinking=no " +
		"resting=no rest_why= " + tok
	s.scriptTB(".tb state", "state-begin "+tok, state,
		"state-end count=1 records=1 resting=0 ready=yes target= "+tok)
	s.scriptTB(".tb role Dru dps", "role-begin "+tok,
		"role bot=Dru role=dps seq=7 status=queued "+tok,
		"role-end role=dps target=Dru count=1 records=1 queued=1 "+tok)
	partyN(s, 4, "Atank", "Dru")
	journal := GrantPathFor("test2", "Dru")
	if err := os.MkdirAll(filepath.Dir(journal), 0o755); err != nil {
		t.Fatal(err)
	}
	seedEarlierGrant(t, journal, map[string]any{
		"server": "test2", "character": "Dru", "item": 1708, "guid": "1", "grant": 7003})
	trial := map[string]any{"extra_bots": []any{map[string]any{
		"class": "hunter", "role": "dps", "level": float64(60), "gear": "blue", "items": []any{},
	}}}
	prov := &Provisioner{Client: s.runner.client, TB: tbcmd.NewClient(s.runner),
		Guard:  NewGuard(s.runner.client, GuardOptions{PlayerGUID: gTester}),
		Ledger: NewLedger(""), Player: "Atank", Pool: map[string][]string{"hunter": {"Dru"}},
		Server: "test2", GrantPerCharacter: true, Baseline: NewRunBaseline(), Run: "run-b",
		OnBench: func(name string) bool { return strings.EqualFold(name, "Dru") }}
	_, rows, err := prov.ProvisionExtras(context.Background(), trial, map[string]any{"player": gTester}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var present map[string]any
	for _, r := range rows {
		if strOf(r["id"]) == "extra_bots_present" {
			present = r
		}
	}
	if present == nil {
		t.Fatalf("no extra_bots_present row: %v", rows)
	}
	if rowOK(present) {
		t.Fatalf("a missing kit must not hide an unproven baseline: %v", present)
	}
	if ev := rowEvidence(present); !strings.Contains(ev, "polluted baseline") {
		t.Fatalf("the presence row must name the refused baseline: %q", ev)
	}
}

// TestUnreadableJournalSkipsTheItemStep: the normal setup path reads the
// journal in ClearGiven before the run start, and that read is the one an
// unproven older journal fails. It must be a SKIP for the needs system, not a
// setup failure: a trial that needs bot_items ends SKIPPED.
func TestUnreadableJournalSkipsTheItemStep(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	prov, _, _ := bagProv(t)
	benchGrants(prov, "Bheal")
	prov.GrantPerCharacter = true
	legacy := legacyGrantPathFor("test2", "Aplayer")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("{not a journal"), 0o644); err != nil {
		t.Fatal(err)
	}
	row, gerr := prov.ensureBotGear(context.Background(), BotSpec{Class: "priest",
		Items: []TrialItem{{Name: "Sweet Nectar", Count: 20}}}, "Bheal")
	if gerr != nil {
		t.Fatalf("an unreadable journal is a SKIP, not a stop of the sweep: %v", gerr)
	}
	if row == nil || skippedIn(rowEvidence(row)) != "bot_items" {
		t.Fatalf("the item row must be SKIPPED needs=bot_items: %v", row)
	}
	if ev := rowEvidence(row); !strings.Contains(ev, "item grants unreadable") {
		t.Fatalf("the SKIP must name the unreadable journal: %q", ev)
	}
}

// TestConflictingLegacyCopiesFailClosed: two older journals hold one item
// instance with different non-empty trials, so adopting one as the record of
// the other would misattribute the item and hide the disagreement from the
// leftovers listing. Adoption leaves both journals untouched and fails the
// character's journal closed.
func TestConflictingLegacyCopiesFailClosed(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	first := legacyGrantPathFor("test2", "Aplayer")
	second := legacyGrantPathFor("test2", "Bplayer")
	base := ItemGrant{Server: "test2", Character: "Dru", Item: 9420,
		GUID: "00000000000000000000000000000009", Units: 1, Baseline: 0, Trial: "t1", Run: "r1"}
	other := base
	other.Trial, other.Run = "t2", "r2"
	if err := (&grantFile{path: first}).add([]ItemGrant{base}); err != nil {
		t.Fatal(err)
	}
	if err := (&grantFile{path: second}).add([]ItemGrant{other}); err != nil {
		t.Fatal(err)
	}
	prov := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	if _, err := prov.grantsFor("Dru").forCharacter("test2", "Dru"); err == nil {
		t.Fatal("conflicting older copies of one instance must not be adopted as one")
	}
	if _, serr := os.Stat(GrantPathFor("test2", "Dru")); !os.IsNotExist(serr) {
		t.Fatalf("a conflicting adoption must not create the journal, stat err=%v", serr)
	}
	for _, path := range []string{first, second} {
		left, lerr := (&grantFile{path: path}).forCharacter("test2", "Dru")
		if lerr != nil || len(left) != 1 {
			t.Fatalf("the older journal must keep its copy: %v %+v", lerr, left)
		}
	}
}

// TestAdoptionKeepsThePresentAttribution: the older journals' two copies of
// one instance name the same item, units and baseline, but only one names the
// trial and run. Adoption persists the present attribution instead of keeping
// the copy that read first and dropping the other.
func TestAdoptionKeepsThePresentAttribution(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	first := legacyGrantPathFor("test2", "Aplayer")
	second := legacyGrantPathFor("test2", "Bplayer")
	bare := ItemGrant{Server: "test2", Character: "Dru", Item: 9420,
		GUID: "00000000000000000000000000000009", Units: 1, Baseline: 0}
	named := bare
	named.Trial, named.Run = "t1", "r1"
	if err := (&grantFile{path: first}).add([]ItemGrant{bare}); err != nil {
		t.Fatal(err)
	}
	if err := (&grantFile{path: second}).add([]ItemGrant{named}); err != nil {
		t.Fatal(err)
	}
	prov := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	got, err := prov.grantsFor("Dru").forCharacter("test2", "Dru")
	if err != nil {
		t.Fatalf("the upgrade must adopt the records: %v", err)
	}
	if len(got) != 1 || got[0].Trial != "t1" || got[0].Run != "r1" {
		t.Fatalf("the adopted record must keep the present attribution: %+v", got)
	}
}

// TestConflictingLegacyRestoreStateFailsClosed: two older journals name one
// instance under two GUID spellings and agree on the give, but only one copy
// carries the kit's restoration state or the give link the clear counts by.
// Adoption keeping the first copy would erase that data (the character's own
// gear stays displaced, or the give is counted twice), so the disagreement is
// a conflict like an item or baseline mismatch: both journals keep every record
// and the character's journal fails closed.
func TestConflictingLegacyRestoreStateFailsClosed(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ItemGrant)
	}{
		{"displaced state", func(g *ItemGrant) {
			g.Worn, g.EquipSlot = true, 1
			g.Displaced, g.DisplacedOffhand = "0x11", "0x12"
			g.Seq = 7
		}},
		{"give link", func(g *ItemGrant) { g.PendingRef = 777 }},
	}
	for _, tc := range cases {
		for _, kitFirst := range []bool{true, false} {
			name := tc.name + ", kit copy in the first journal"
			if !kitFirst {
				name = tc.name + ", kit copy in the second journal"
			}
			t.Run(name, func(t *testing.T) {
				t.Setenv("XDG_STATE_HOME", t.TempDir())
				first := legacyGrantPathFor("test2", "Aplayer")
				second := legacyGrantPathFor("test2", "Bplayer")
				plain := ItemGrant{Server: "test2", Character: "Dru", Item: 9420,
					GUID: "9", Units: 1, Baseline: 0, Trial: "t1", Run: "r1"}
				kit := plain
				kit.GUID = "0x9"
				tc.mutate(&kit)
				a, b := plain, kit
				if kitFirst {
					a, b = kit, plain
				}
				if err := (&grantFile{path: first}).add([]ItemGrant{a}); err != nil {
					t.Fatal(err)
				}
				if err := (&grantFile{path: second}).add([]ItemGrant{b}); err != nil {
					t.Fatal(err)
				}
				prov := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
				if _, err := prov.grantsFor("Dru").forCharacter("test2", "Dru"); err == nil {
					t.Fatal("copies that disagree on the restore state must not be adopted as one")
				}
				if _, serr := os.Stat(GrantPathFor("test2", "Dru")); !os.IsNotExist(serr) {
					t.Fatalf("a conflicting adoption must not create the journal, stat err=%v", serr)
				}
				for _, path := range []string{first, second} {
					left, lerr := (&grantFile{path: path}).forCharacter("test2", "Dru")
					if lerr != nil || len(left) != 1 {
						t.Fatalf("the older journal must keep its copy: %v %+v", lerr, left)
					}
				}
			})
		}
	}
}

// TestAdoptionCollapsesIdenticalRestoreState: the same instance under two
// spellings with the same restoration state is one record, and adoption keeps
// its worn, slot, displaced and order data.
func TestAdoptionCollapsesIdenticalRestoreState(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	first := legacyGrantPathFor("test2", "Aplayer")
	second := legacyGrantPathFor("test2", "Bplayer")
	a := ItemGrant{Server: "test2", Character: "Dru", Item: 9420, GUID: "9",
		Units: 1, Baseline: 0, Trial: "t1", Run: "r1",
		Worn: true, EquipSlot: 2, Displaced: "0x11", DisplacedOffhand: "0x12", Seq: 7}
	b := a
	b.GUID = "0x9"
	if err := (&grantFile{path: first}).add([]ItemGrant{a}); err != nil {
		t.Fatal(err)
	}
	if err := (&grantFile{path: second}).add([]ItemGrant{b}); err != nil {
		t.Fatal(err)
	}
	prov := &Provisioner{Server: "test2", Player: "Bplayer", GrantPerCharacter: true}
	got, err := prov.grantsFor("Dru").forCharacter("test2", "Dru")
	if err != nil {
		t.Fatalf("one instance with one restoration state must be adopted: %v", err)
	}
	if len(got) != 1 || !got[0].Worn || got[0].EquipSlot != 2 || got[0].Displaced != "0x11" ||
		got[0].DisplacedOffhand != "0x12" || got[0].Seq != 7 {
		t.Fatalf("the adopted record must keep its restoration state: %+v", got)
	}
}
