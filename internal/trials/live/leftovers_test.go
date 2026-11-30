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
	"strings"
	"testing"
	"time"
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
			if row.Item != 9404 || row.GUID != "34567" || row.Kind != "equipped" || row.Slot != 4 {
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
				(row.Container != 30 || row.Slot != 3 || row.Count != 5 || row.Placed == nil || !*row.Placed) {
				t.Fatalf("inventory row %+v", row)
			}
		case row.Source == "journal" && row.Item == 7720:
			if row.Live != "worn" || row.Slot != 15 {
				t.Fatalf("a journal instance the serve's dump names in an equipment slot is %q at %d, want worn at 15", row.Live, row.Slot)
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

// writeFileTest writes a test file.
func writeFileTest(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}
