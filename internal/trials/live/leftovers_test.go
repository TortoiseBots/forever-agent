package live

// The leftovers listing: the bench records name the item ids and instance
// GUIDs the bench created, the serve's own dump names what the character holds
// now, and a record that cannot be read is an error (nothing is ever assumed
// absent).

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command"
	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// leftoverRPC answers the serve calls a listing makes from one canned value per
// method, decoded into the caller's out value the way the real transport does.
type leftoverRPC struct {
	answers map[string]any
	errs    map[string]error
}

func (r leftoverRPC) Call(_ context.Context, method string, _, out any, _ time.Duration) error {
	if err := r.errs[method]; err != nil {
		return err
	}
	answer, ok := r.answers[method]
	if !ok {
		return errors.New("leftoverRPC: no answer for " + method)
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func writeLeftoverRecords(t *testing.T, dir, server, character string) {
	t.Helper()
	g := &grantFile{path: filepath.Join(dir, "character-grants-"+server+"-"+character+".json")}
	if err := g.add([]ItemGrant{
		{Server: server, Character: character, Item: 7720, GUID: "12345", Units: 1, Baseline: 0, Trial: "priest-holy-heal-latency", Run: "r1"},
		{Server: server, Character: character, Item: 9390, GUID: "23456", Units: 2, Baseline: 1},
	}); err != nil {
		t.Fatalf("write grants: %v", err)
	}
	if err := g.add([]ItemGrant{
		{Server: server, Character: character, Item: 9391, Units: 1, Grant: 99, Pending: true},
	}); err != nil {
		t.Fatalf("write pending: %v", err)
	}
	gear := playerGearState{Server: server, Player: character, Moves: []playerGearMove{
		{Slot: 4, Entry: 9404, GUID: "34567", Kind: "equipped"},
	}}
	if err := gear.save(filepath.Join(dir, "player-gear-"+server+"-"+character+".json")); err != nil {
		t.Fatalf("write gear record: %v", err)
	}
}

func TestListLeftoversReadsTheBenchRecords(t *testing.T) {
	dir := t.TempDir()
	writeLeftoverRecords(t, dir, "srv", "Bnpri")
	rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	var journal, pending, gear int
	for _, row := range rows {
		switch row.Source {
		case "journal":
			journal++
			if row.Item == 7720 && (row.GUID != "12345" || row.Units != 1 || row.Trial != "priest-holy-heal-latency" || row.Run != "r1") {
				t.Fatalf("journal row %+v", row)
			}
		case "pending":
			pending++
			if row.Item != 9391 || row.Units != 1 {
				t.Fatalf("pending row %+v", row)
			}
		case "player_gear":
			gear++
			if row.Item != 9404 || row.GUID != "34567" || row.Kind != "equipped" || row.Slot == nil || *row.Slot != 4 {
				t.Fatalf("player gear row %+v", row)
			}
		}
	}
	if journal != 2 || pending != 1 || gear != 1 {
		t.Fatalf("journal %d, pending %d, player gear %d; rows %+v", journal, pending, gear, rows)
	}
	for _, row := range rows {
		if row.Source != "journal" || row.Item != 7720 {
			continue
		}
		want := "leftover character=bnpri source=journal item=7720 guid=12345 units=1 baseline=0 trial=priest-holy-heal-latency run=r1"
		if got := LeftoverLine(row); got != want {
			t.Fatalf("line %q, want %q", got, want)
		}
	}
	for _, row := range rows {
		if row.Source != "pending" {
			continue
		}
		want := "leftover character=bnpri source=pending item=9391 grant=99 units=1 baseline=0"
		if got := LeftoverLine(row); got != want {
			t.Fatalf("line %q, want %q", got, want)
		}
	}
	if got := LeftoverLine(LeftoverRow{Character: "bnpri", Source: "note", Text: "a b"}); got != "leftover character=bnpri source=note text=a%20b" {
		t.Fatalf("note line %q", got)
	}
}

func TestListLeftoversFailsOnUnreadableJournal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "character-grants-srv-bnpri.json")
	if err := writeFileTest(path, "not json"); err != nil {
		t.Fatal(err)
	}
	if _, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir}); err == nil {
		t.Fatal("an unreadable journal was read as an empty one")
	}
}

// TestListLeftoversReadsTheOlderJournalBeforeItsAdoption proves a state dir the current release has not migrated
// yet is still listed: the character's own journal does not exist, the older release's slot-keyed file holds its
// records, and the listing names them (with a note naming the older file) instead of reporting nothing left.
func TestListLeftoversReadsTheOlderJournalBeforeItsAdoption(t *testing.T) {
	dir := t.TempDir()
	legacy := &grantFile{path: filepath.Join(dir, "items-grants-srv-Aplayer.json")}
	if err := legacy.add([]ItemGrant{
		{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0},
		{Server: "srv", Character: "Dru", Item: 7000, GUID: "999", Units: 1, Baseline: 0},
	}); err != nil {
		t.Fatalf("write the older journal: %v", err)
	}
	rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	var journal int
	noted := false
	for _, row := range rows {
		switch row.Source {
		case "journal":
			journal++
			if row.Item != 7720 || row.GUID != "12345" || row.Units != 1 {
				t.Fatalf("older journal row %+v", row)
			}
		case "note":
			if strings.Contains(row.Text, "older item grant journal") {
				noted = true
			}
		}
	}
	if journal != 1 || !noted {
		t.Fatalf("journal rows %d, note %v; rows %+v", journal, noted, rows)
	}
}

// TestListLeftoversFailsOnUnreadableOlderJournal proves an older journal that cannot be read fails the listing the
// same way the character's own does: its leftovers cannot be proved absent.
func TestListLeftoversFailsOnUnreadableOlderJournal(t *testing.T) {
	dir := t.TempDir()
	if err := writeFileTest(filepath.Join(dir, "items-grants-srv-Aplayer.json"), "not json"); err != nil {
		t.Fatal(err)
	}
	if _, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir}); err == nil {
		t.Fatal("an unreadable older journal was read as nothing left")
	}
}

// TestListLeftoversReadsALegacyJournalUnderAnotherServerSpelling proves an older release's journal is found when its
// file name spells the server in another case: the records compare the server case-insensitively, so a
// case-sensitive name prefix would report nothing left for a character whose only record is there.
func TestListLeftoversReadsALegacyJournalUnderAnotherServerSpelling(t *testing.T) {
	dir := t.TempDir()
	rec := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0}
	if err := (&grantFile{path: filepath.Join(dir, "items-grants-SRV-Aplayer.json")}).add([]ItemGrant{rec}); err != nil {
		t.Fatalf("write the older journal: %v", err)
	}
	rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	journal := 0
	for _, row := range rows {
		if row.Source == "journal" && row.Item == 7720 {
			journal++
		}
	}
	if journal != 1 {
		t.Fatalf("journal rows %d, want 1; rows %+v", journal, rows)
	}
}

// TestListLeftoversKeepsALegacyRecordMovedAfterItsSnapshot proves discovery and the merge of an older journal are
// one snapshot: an adoption that moves the record out of the older file after the pass read it can no longer leave
// both copies out of the pass, which an earlier empty pass would have accepted as an empty listing.
func TestListLeftoversKeepsALegacyRecordMovedAfterItsSnapshot(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "items-grants-srv-Aplayer.json")
	target := filepath.Join(dir, "character-grants-srv-Bnpri.json")
	legacy := &grantFile{path: legacyPath}
	rec := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0}
	leftoverBetweenPasses = func(pass int) {
		if pass != 1 {
			return
		}
		if err := legacy.add([]ItemGrant{rec}); err != nil {
			t.Fatalf("an older writer's record between the passes: %v", err)
		}
	}
	leftoverAfterJournalRead = func(path string) {
		if path != legacyPath {
			return
		}
		// The adoption finishes after this pass read the older journal: the character's journal is written first,
		// the older record removed last.
		if err := (&grantFile{path: target}).add([]ItemGrant{rec}); err != nil {
			t.Fatalf("the adoption's write: %v", err)
		}
		if err := legacy.store(nil); err != nil {
			t.Fatalf("the adoption's cleanup: %v", err)
		}
	}
	t.Cleanup(func() {
		leftoverBetweenPasses = nil
		leftoverAfterJournalRead = nil
	})
	rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	journal := 0
	for _, row := range rows {
		if row.Source == "journal" && row.Item == 7720 {
			journal++
		}
	}
	if journal != 1 {
		t.Fatalf("journal rows %d, want 1; rows %+v", journal, rows)
	}
}

// adoptionBetweenReads writes one record into target after the listing's first pass and removes it from the older
// journal then, the way a run start's adoption does (the new journal is written first, the old record removed
// last). The record is the same in both files.
func adoptionBetweenReads(t *testing.T, dir, target string) {
	t.Helper()
	legacy := &grantFile{path: filepath.Join(dir, "items-grants-srv-Aplayer.json")}
	rec := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0}
	if err := legacy.add([]ItemGrant{rec}); err != nil {
		t.Fatalf("write the older journal: %v", err)
	}
	leftoverBetweenPasses = func(pass int) {
		if pass != 1 {
			return
		}
		if err := (&grantFile{path: target}).add([]ItemGrant{rec}); err != nil {
			t.Fatalf("the adoption's write: %v", err)
		}
		if err := legacy.store(nil); err != nil {
			t.Fatalf("the adoption's cleanup: %v", err)
		}
	}
	t.Cleanup(func() { leftoverBetweenPasses = nil })
}

// assertOneJournalRow lists the character and fails unless the older journal's record is listed exactly once.
func assertOneJournalRow(t *testing.T, dir string) {
	t.Helper()
	rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	journal := 0
	for _, row := range rows {
		if row.Source == "journal" && row.Item == 7720 {
			journal++
		}
	}
	if journal != 1 {
		t.Fatalf("journal rows %d, want 1; rows %+v", journal, rows)
	}
}

// TestListLeftoversFollowsAnAdoptionBetweenItsReads proves a record an adoption moves between the listing's reads
// is still listed: the older file is emptied while the character's journal is written.
func TestListLeftoversFollowsAnAdoptionBetweenItsReads(t *testing.T) {
	dir := t.TempDir()
	adoptionBetweenReads(t, dir, filepath.Join(dir, "character-grants-srv-bnpri.json"))
	assertOneJournalRow(t, dir)
}

// TestListLeftoversFollowsAnAdoptionUnderAnotherSpelling proves the listing resolves the character's journal again
// each pass: the adoption writes it under the slots file's spelling while the caller spelled the name in another
// case, and the record is still listed once.
func TestListLeftoversFollowsAnAdoptionUnderAnotherSpelling(t *testing.T) {
	dir := t.TempDir()
	adoptionBetweenReads(t, dir, filepath.Join(dir, "character-grants-srv-Bnpri.json"))
	assertOneJournalRow(t, dir)
}

// TestListLeftoversReadsAnEmptiedJournalBesideAPopulatedSpelling proves an emptied journal under the caller's
// spelling does not shadow a populated copy under another spelling: every copy is read and the populated one's
// record is listed, with a note naming them.
func TestListLeftoversReadsAnEmptiedJournalBesideAPopulatedSpelling(t *testing.T) {
	dir := t.TempDir()
	if err := (&grantFile{path: filepath.Join(dir, "character-grants-srv-bnpri.json")}).store(nil); err != nil {
		t.Fatalf("write the emptied journal: %v", err)
	}
	rec := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0}
	if err := (&grantFile{path: filepath.Join(dir, "character-grants-srv-Bnpri.json")}).add([]ItemGrant{rec}); err != nil {
		t.Fatalf("write the populated journal: %v", err)
	}
	rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	journal, noted := 0, false
	for _, row := range rows {
		if row.Source == "journal" && row.Item == 7720 {
			journal++
		}
		if row.Source == "note" && strings.Contains(row.Text, "more than one spelling") {
			noted = true
		}
	}
	if journal != 1 || !noted {
		t.Fatalf("journal rows %d, note %v; rows %+v", journal, noted, rows)
	}
}

// TestListLeftoversListsARecordInBothJournalsOnce proves an interrupted adoption that left a record in both
// journals is one row, not two.
func TestListLeftoversListsARecordInBothJournalsOnce(t *testing.T) {
	dir := t.TempDir()
	rec := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0}
	if err := (&grantFile{path: filepath.Join(dir, "character-grants-srv-Bnpri.json")}).add([]ItemGrant{rec}); err != nil {
		t.Fatalf("write the character's journal: %v", err)
	}
	if err := (&grantFile{path: filepath.Join(dir, "items-grants-srv-Aplayer.json")}).add([]ItemGrant{rec}); err != nil {
		t.Fatalf("write the older journal: %v", err)
	}
	rows, err := ListLeftovers(context.Background(), "Bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	journal := 0
	for _, row := range rows {
		if row.Source == "journal" && row.Item == 7720 {
			journal++
		}
	}
	if journal != 1 {
		t.Fatalf("journal rows %d, want 1; rows %+v", journal, rows)
	}
}

// TestListLeftoversRefusesJournalsThatKeepChanging proves a listing whose journals change on every read is refused
// with ErrListingIncomplete instead of presenting a moving state as the leftovers.
func TestListLeftoversRefusesJournalsThatKeepChanging(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "character-grants-srv-Bnpri.json")
	leftoverBetweenPasses = func(pass int) {
		rec := ItemGrant{Server: "srv", Character: "Bnpri", Item: uint32(8000 + pass),
			GUID: strconv.Itoa(50000 + pass), Units: 1, Baseline: 0}
		if err := (&grantFile{path: target}).add([]ItemGrant{rec}); err != nil {
			t.Fatalf("a write between the reads: %v", err)
		}
	}
	t.Cleanup(func() { leftoverBetweenPasses = nil })
	rows, err := ListLeftovers(context.Background(), "Bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if !errors.Is(err, ErrListingIncomplete) {
		t.Fatalf("err %v, want ErrListingIncomplete", err)
	}
	if len(rows) != 0 {
		t.Fatalf("rows %+v, want none from an incomplete listing", rows)
	}
}

// TestListLeftoversRefusesARestorationStateChangingBetweenPasses proves the stability check covers the
// restoration state the merge refuses: two passes that differ only in the worn flag or the undo order are not a
// quiet journal, so the listing is refused instead of accepting one of the two states.
func TestListLeftoversRefusesARestorationStateChangingBetweenPasses(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "character-grants-srv-Bnpri.json")
	rec := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0,
		Worn: true, EquipSlot: 1, Seq: 1}
	file := &grantFile{path: target}
	if err := file.store([]ItemGrant{rec}); err != nil {
		t.Fatalf("write the journal: %v", err)
	}
	leftoverBetweenPasses = func(int) {
		rec.Worn = !rec.Worn
		rec.Seq++
		if err := file.store([]ItemGrant{rec}); err != nil {
			t.Fatalf("change the restoration state between the reads: %v", err)
		}
	}
	t.Cleanup(func() { leftoverBetweenPasses = nil })
	rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if !errors.Is(err, ErrListingIncomplete) {
		t.Fatalf("err %v (rows %+v), want ErrListingIncomplete", err, rows)
	}
}

// TestListLeftoversSeesAGiveAnsweredInsideAPass proves a give sent between the listing's passes and answered after
// the next pass's confirmed read is never reported as nothing left: a pass derives its confirmed grants and its
// unresolved pending records from ONE journal read, so an answer cannot fall between two reads and leave an
// occupied journal looking unchanged and empty. (Refusing the change as incomplete is safe too.)
func TestListLeftoversSeesAGiveAnsweredInsideAPass(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "character-grants-srv-Bnpri.json")
	pending := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, Units: 1, Baseline: 0, Grant: 777}
	grant := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0,
		Grant: 778, PendingRef: 777}
	leftoverBetweenPasses = func(pass int) {
		if pass != 1 {
			return
		}
		if err := (&grantFile{path: target}).beginPending(pending); err != nil {
			t.Fatalf("the give's pending write: %v", err)
		}
	}
	leftoverAfterJournalRead = func(string) {
		file := &grantFile{path: target}
		wait, err := file.pendingFor("srv", "Bnpri")
		if err != nil {
			t.Fatalf("read the pending record: %v", err)
		}
		if len(wait) == 0 {
			return
		}
		if err := file.resolvePending(wait[0], []ItemGrant{grant}); err != nil {
			t.Fatalf("the give's answer: %v", err)
		}
	}
	t.Cleanup(func() {
		leftoverBetweenPasses = nil
		leftoverAfterJournalRead = nil
	})
	rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if errors.Is(err, ErrListingIncomplete) {
		return
	}
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	for _, row := range rows {
		if row.Item == 7720 && (row.Source == "journal" || row.Source == "pending") {
			return
		}
	}
	t.Fatalf("a give answered while the listing read was reported as nothing left: rows %+v", rows)
}

// TestListLeftoversMergesOneInstanceAcrossGuidSpellings proves two journals that name one item instance in
// different valid GUID spellings list it once: the merge uses the live matcher's instance identity (the GUID's
// counter), not the GUID text.
func TestListLeftoversMergesOneInstanceAcrossGuidSpellings(t *testing.T) {
	base := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0}
	hex := base
	hex.GUID = "0x00000000000000000000000000003039"
	writeCopies := func(t *testing.T, character, older ItemGrant) string {
		t.Helper()
		dir := t.TempDir()
		if err := (&grantFile{path: filepath.Join(dir, "character-grants-srv-Bnpri.json")}).add([]ItemGrant{character}); err != nil {
			t.Fatalf("write the character's journal: %v", err)
		}
		if err := (&grantFile{path: filepath.Join(dir, "items-grants-srv-Aplayer.json")}).add([]ItemGrant{older}); err != nil {
			t.Fatalf("write the older journal: %v", err)
		}
		return dir
	}
	t.Run("one instance lists once", func(t *testing.T) {
		dir := writeCopies(t, base, hex)
		rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
		if err != nil {
			t.Fatalf("ListLeftovers: %v", err)
		}
		journal := 0
		for _, row := range rows {
			if row.Source == "journal" && row.Item == 7720 {
				journal++
			}
		}
		if journal != 1 {
			t.Fatalf("journal rows %d, want 1 (one instance in two GUID spellings); rows %+v", journal, rows)
		}
	})
	// The same two spellings with a copy that carries a different restoration state are the conflict adoption
	// refuses (TestConflictingLegacyRestoreStateFailsClosed): keeping one of them would hide which gear the clear
	// must restore, so the listing is incomplete whichever journal is read first.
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
		for _, decimalFirst := range []bool{true, false} {
			name := tc.name + ", decimal copy in the character's journal"
			if !decimalFirst {
				name = tc.name + ", hexadecimal copy in the character's journal"
			}
			t.Run(name, func(t *testing.T) {
				kit := hex
				tc.mutate(&kit)
				character, older := base, kit
				if !decimalFirst {
					character, older = kit, base
				}
				dir := writeCopies(t, character, older)
				rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
				if !errors.Is(err, ErrListingIncomplete) {
					t.Fatalf("err %v (rows %+v), want ErrListingIncomplete", err, rows)
				}
			})
		}
	}
}

// TestListLeftoversRefusesOneInstanceWithDisagreeingRecords proves two journals that name one instance (its GUID's
// counter is equal) but disagree on the item id, the units or the baseline are neither two rows nor a guess: no
// row can say what the clear would delete, so the listing is refused as incomplete.
func TestListLeftoversRefusesOneInstanceWithDisagreeingRecords(t *testing.T) {
	base := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0}
	item := base
	item.Item = 7721
	units := base
	units.Units = 2
	baseline := base
	baseline.Baseline = 3
	cases := []struct {
		name string
		rec  ItemGrant
	}{
		{"item", item},
		{"units", units},
		{"baseline", baseline},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := (&grantFile{path: filepath.Join(dir, "character-grants-srv-Bnpri.json")}).add([]ItemGrant{base}); err != nil {
				t.Fatalf("write the character's journal: %v", err)
			}
			other := tc.rec
			other.GUID = "0x00000000000000000000000000003039"
			if err := (&grantFile{path: filepath.Join(dir, "items-grants-srv-Aplayer.json")}).add([]ItemGrant{other}); err != nil {
				t.Fatalf("write the older journal: %v", err)
			}
			rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
			if !errors.Is(err, ErrListingIncomplete) {
				t.Fatalf("err %v (rows %+v), want ErrListingIncomplete", err, rows)
			}
		})
	}
}

// TestListLeftoversRefusesOneInstanceWithConflictingAttribution proves two records of one instance (one in decimal
// and one in full hexadecimal GUID) that name different non-empty trials or runs are refused as incomplete: the
// merge must not silently attribute the instance to whichever record it read first.
func TestListLeftoversRefusesOneInstanceWithConflictingAttribution(t *testing.T) {
	base := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0,
		Trial: "t1", Run: "r1"}
	trial := base
	trial.Trial = "t2"
	run := base
	run.Run = "r2"
	cases := []struct {
		name string
		rec  ItemGrant
	}{
		{"trial", trial},
		{"run", run},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := (&grantFile{path: filepath.Join(dir, "character-grants-srv-Bnpri.json")}).add([]ItemGrant{base}); err != nil {
				t.Fatalf("write the character's journal: %v", err)
			}
			other := tc.rec
			other.GUID = "0x00000000000000000000000000003039"
			if err := (&grantFile{path: filepath.Join(dir, "items-grants-srv-Aplayer.json")}).add([]ItemGrant{other}); err != nil {
				t.Fatalf("write the older journal: %v", err)
			}
			rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
			if !errors.Is(err, ErrListingIncomplete) {
				t.Fatalf("err %v (rows %+v), want ErrListingIncomplete", err, rows)
			}
		})
	}
}

// TestListLeftoversKeepsThePresentAttribution proves a missing (legacy) trial or run merges with the present one:
// the record that names them wins, so the listing does not lose the attribution to whichever file it read first.
func TestListLeftoversKeepsThePresentAttribution(t *testing.T) {
	dir := t.TempDir()
	bare := ItemGrant{Server: "srv", Character: "Bnpri", Item: 7720, GUID: "12345", Units: 1, Baseline: 0}
	named := bare
	named.GUID = "0x00000000000000000000000000003039"
	named.Trial, named.Run = "t1", "r1"
	// The character's journal is read first and names no trial or run; the older journal's copy names them.
	if err := (&grantFile{path: filepath.Join(dir, "character-grants-srv-Bnpri.json")}).add([]ItemGrant{bare}); err != nil {
		t.Fatalf("write the character's journal: %v", err)
	}
	if err := (&grantFile{path: filepath.Join(dir, "items-grants-srv-Aplayer.json")}).add([]ItemGrant{named}); err != nil {
		t.Fatalf("write the older journal: %v", err)
	}
	rows, err := ListLeftovers(context.Background(), "bnpri", LeftoverOptions{Server: "srv", StateDir: dir})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	journal := 0
	for _, row := range rows {
		if row.Source != "journal" || row.Item != 7720 {
			continue
		}
		journal++
		if row.Trial != "t1" || row.Run != "r1" {
			t.Fatalf("row %+v, want the present trial and run", row)
		}
	}
	if journal != 1 {
		t.Fatalf("journal rows %d, want 1; rows %+v", journal, rows)
	}
}

func TestListLeftoversReadsTheServesOwnDump(t *testing.T) {
	dir := t.TempDir()
	writeLeftoverRecords(t, dir, "srv", "agentone")
	rpc := leftoverRPC{answers: map[string]any{
		"inv": map[string]any{"known": true, "stale": false, "items": []map[string]any{
			{"guid": "0x00000000000000000000000000003039", "container": 255, "slot": 15, "entry": 7720, "count": 1, "placed": true, "unconfirmed": false},
			{"guid": "0x0000000000000000000000000001869F", "container": 30, "slot": 3, "entry": 118, "count": 5, "placed": true, "unconfirmed": false},
		}},
	}}
	rows, err := ListLeftovers(context.Background(), "Agentone", LeftoverOptions{Server: "srv", StateDir: dir,
		Client: NewClient(rpc), Self: "Agentone"})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	inInventory := 0
	for _, row := range rows {
		switch {
		case row.Source == "inventory":
			inInventory++
			if strings.EqualFold(row.GUID, "0x0000000000000000000000000001869F") &&
				(row.Container != 30 || row.Slot == nil || *row.Slot != 3 || row.Count != 5 || row.Placed == nil || !*row.Placed) {
				t.Fatalf("inventory row %+v", row)
			}
		case row.Source == "journal" && row.Item == 7720:
			if row.Live != "worn" || row.Slot == nil || *row.Slot != 15 {
				t.Fatalf("a journal instance the serve's dump names in an equipment slot is %q at %v, want worn at 15", row.Live, row.Slot)
			}
		}
	}
	if inInventory != 2 {
		t.Fatalf("%d inventory rows, want 2", inInventory)
	}
}

func TestListLeftoversNamesAStaleDump(t *testing.T) {
	dir := t.TempDir()
	rpc := leftoverRPC{answers: map[string]any{
		"inv": map[string]any{"known": true, "stale": true, "stale_reason": "an unconfirmed move was dropped"},
	}}
	rows, err := ListLeftovers(context.Background(), "Agentone", LeftoverOptions{Server: "srv", StateDir: dir,
		Client: NewClient(rpc), Self: "Agentone"})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.Source == "note" && strings.Contains(row.Text, "inventory is stale") {
			found = true
		}
	}
	if !found {
		t.Fatalf("rows %+v, want a note naming the stale inventory", rows)
	}
}

func TestLeftoverNamesUsesTheSlotsFile(t *testing.T) {
	sf := &SlotsFile{Forever: map[string]ServerExt{"srv": {Player: "Agentone", BotPool: map[string][]string{
		"priest": {"Bnpri"}, "mage": {"Bnmag"},
	}}}}
	got := LeftoverNames(sf, "srv", nil)
	want := []string{"Agentone", "Bnmag", "Bnpri"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("names %v, want %v", got, want)
	}
	if got := LeftoverNames(sf, "srv", []string{"bnmag"}); len(got) != 1 || got[0] != "bnmag" {
		t.Fatalf("named set %v", got)
	}
}

// TestLeftoverLineWritesAWornJournalRowsSlot proves the documented form holds for a journal instance the live reads
// place on an equipment slot: the row carries slot=, including slot 0, and the JSON row keeps it too.
func TestLeftoverLineWritesAWornJournalRowsSlot(t *testing.T) {
	slot := 0
	row := LeftoverRow{Character: "bnpri", Source: "journal", Item: 9404, GUID: "34567", Live: "worn", Slot: &slot}
	want := "leftover character=bnpri source=journal item=9404 guid=34567 slot=0 units=0 baseline=0 live=worn"
	if got := LeftoverLine(row); got != want {
		t.Fatalf("line %q, want %q", got, want)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"slot":0`) {
		t.Fatalf("the JSON row lost its slot 0: %s", raw)
	}
}

// failingTB is a module client whose reads never answer: a listing's gear read fails while its serve read succeeds.
type failingTB struct{}

func (failingTB) Run(context.Context, string, command.Options) (*command.Reply, error) {
	return nil, errors.New("the module did not answer")
}

// TestListLeftoversReportsAnUnplacedDumpRowAsUnknown proves a journal instance the serve's dump holds without a slot
// (an unconfirmed own move) is never reported live=bag: whether it is worn or in a bag is not known.
func TestListLeftoversReportsAnUnplacedDumpRowAsUnknown(t *testing.T) {
	dir := t.TempDir()
	writeLeftoverRecords(t, dir, "srv", "agentone")
	rpc := leftoverRPC{answers: map[string]any{
		"inv": map[string]any{"known": true, "stale": false, "items": []map[string]any{
			{"guid": "0x00000000000000000000000000003039", "container": 255, "slot": 255, "entry": 7720, "count": 1, "placed": false, "unconfirmed": true},
		}},
	}}
	rows, err := ListLeftovers(context.Background(), "Agentone", LeftoverOptions{Server: "srv", StateDir: dir,
		Client: NewClient(rpc), TB: tbcmd.NewClient(failingTB{}), Self: "Agentone"})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.Source != "journal" || row.Item != 7720 {
			continue
		}
		found = true
		if row.Live != "unknown" {
			t.Fatalf("a dump row with no slot is %q, want unknown: %+v", row.Live, row)
		}
	}
	if !found {
		t.Fatalf("rows %+v, want the journal row of item 7720", rows)
	}
}

// TestListLeftoversTreatsAnUnconfirmedDumpRowAsUnknown proves the tracker's predicted destination (placed and still
// awaiting the server's confirmation) is never reported as worn or in a bag: the server has not applied the move.
func TestListLeftoversTreatsAnUnconfirmedDumpRowAsUnknown(t *testing.T) {
	dir := t.TempDir()
	writeLeftoverRecords(t, dir, "srv", "agentone")
	rpc := leftoverRPC{answers: map[string]any{
		"inv": map[string]any{"known": true, "stale": false, "items": []map[string]any{
			{"guid": "0x00000000000000000000000000003039", "container": 255, "slot": 15, "entry": 7720, "count": 1, "placed": true, "unconfirmed": true},
		}},
	}}
	rows, err := ListLeftovers(context.Background(), "Agentone", LeftoverOptions{Server: "srv", StateDir: dir,
		Client: NewClient(rpc), TB: tbcmd.NewClient(failingTB{}), Self: "Agentone"})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.Source != "journal" || row.Item != 7720 {
			continue
		}
		found = true
		if row.Live != "unknown" {
			t.Fatalf("a dump row awaiting confirmation is %q, want unknown: %+v", row.Live, row)
		}
		if row.Slot != nil {
			t.Fatalf("a dump row awaiting confirmation carries slot %d, want none: %+v", *row.Slot, row)
		}
	}
	if !found {
		t.Fatalf("rows %+v, want the journal row of item 7720", rows)
	}
}

// gearRunner answers the module's `.tb gear show` with the given wire lines, filling in the run's token.
type gearRunner struct{ lines []string }

func (g gearRunner) Run(_ context.Context, _ string, o command.Options) (*command.Reply, error) {
	rep := &command.Reply{Token: o.Token, Complete: true}
	for _, raw := range g.lines {
		raw = strings.ReplaceAll(raw, "#T", "#"+o.Token)
		ln := command.ParseReplyLine(raw)
		rep.Raw = append(rep.Raw, raw)
		rep.Lines = append(rep.Lines, ln)
		if command.IsEndKind(ln.Kind) {
			rep.End = ln.Kind
			rep.RawEnd = raw
		}
	}
	return rep, nil
}

// TestListLeftoversDoesNotProveAbsenceFromAGuidlessGearRead proves a worn-slot read that names no instance GUID (an
// older module's answer) never turns a grant's instance into live=absent: it could be the worn one, so the row
// stays unmarked and a note names the limitation.
func TestListLeftoversDoesNotProveAbsenceFromAGuidlessGearRead(t *testing.T) {
	dir := t.TempDir()
	writeLeftoverRecords(t, dir, "srv", "Agentone")
	rpc := leftoverRPC{answers: map[string]any{
		"inv": map[string]any{"known": true, "stale": false, "items": []map[string]any{}},
	}}
	tb := tbcmd.NewClient(gearRunner{lines: []string{
		"gear-begin #T",
		"gear bot=Agentone slot=4 item=7720 ilvl=40 score=0 res=0,0,0,0,0,0 #T",
		"gear-end count=1 records=1 target=Agentone bots=1 #T",
	}})
	rows, err := ListLeftovers(context.Background(), "Agentone", LeftoverOptions{Server: "srv", StateDir: dir,
		Client: NewClient(rpc), TB: tb, Self: "Agentone"})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	journal, notes := 0, 0
	for _, row := range rows {
		if row.Source == "journal" {
			journal++
			if row.Live != "" {
				t.Fatalf("a gear read without instance GUIDs claims %q for %+v", row.Live, row)
			}
		}
		if row.Source == "note" && strings.Contains(row.Text, "instance GUID") {
			notes++
		}
	}
	if journal != 2 || notes != 1 {
		t.Fatalf("journal rows %d, notes %d; rows %+v", journal, notes, rows)
	}
}

// TestListLeftoversDoesNotTrustAServeSlotOverTheGearRead proves a complete `.tb gear show` is authoritative for
// worn slots: an instance the serve's dump still shows in an equipment slot (the tracker keeps an old row after a
// server-side move) but the gear read does not name is live=unknown, never live=worn, with a note naming the
// disagreement.
func TestListLeftoversDoesNotTrustAServeSlotOverTheGearRead(t *testing.T) {
	dir := t.TempDir()
	writeLeftoverRecords(t, dir, "srv", "Agentone")
	rpc := leftoverRPC{answers: map[string]any{
		"inv": map[string]any{"known": true, "stale": false, "items": []map[string]any{
			{"guid": "0x00000000000000000000000000003039", "container": 255, "slot": 15, "entry": 7720, "count": 1, "placed": true, "unconfirmed": false},
		}},
	}}
	tb := tbcmd.NewClient(gearRunner{lines: []string{
		"gear-begin #T",
		"gear bot=Agentone slot=4 item=9404 guid=34567 ilvl=40 score=0 res=0,0,0,0,0,0 #T",
		"gear-end count=1 records=1 target=Agentone bots=1 #T",
	}})
	rows, err := ListLeftovers(context.Background(), "Agentone", LeftoverOptions{Server: "srv", StateDir: dir,
		Client: NewClient(rpc), TB: tb, Self: "Agentone"})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	found, notes := false, 0
	for _, row := range rows {
		if row.Source == "journal" && row.Item == 7720 {
			found = true
			if row.Live != "unknown" {
				t.Fatalf("an instance the gear read does not name but the dump still equips is %q, want unknown: %+v", row.Live, row)
			}
			if row.Slot != nil {
				t.Fatalf("an instance with a disagreed place carries slot %d, want none: %+v", *row.Slot, row)
			}
		}
		if row.Source == "note" && strings.Contains(row.Text, "disagree") {
			notes++
		}
	}
	if !found || notes != 1 {
		t.Fatalf("found %v, notes %d; rows %+v", found, notes, rows)
	}
}

// writeFileTest writes a test file.
func writeFileTest(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}

// TestLeftoverStableKeyDistinguishesAttributions proves the pass key separates trials and runs that contain the
// key's own separators: two record sets that differ only in where a "|" falls must not compare equal and hide a
// changed attribution between two passes.
func TestLeftoverStableKeyDistinguishesAttributions(t *testing.T) {
	mk := func(trial, run string) leftoverPass {
		return leftoverPass{grants: []ItemGrant{{Item: 7720, GUID: "12345", Units: 1, Baseline: 0,
			Trial: trial, Run: run}}}
	}
	if leftoverStableKey(mk("a|b", "c")) == leftoverStableKey(mk("a", "b|c")) {
		t.Fatal("two different attributions produced the same stability key")
	}
}
