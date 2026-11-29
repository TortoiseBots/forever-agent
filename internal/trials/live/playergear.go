package live

// playergear.go: the bench's own record of the moves it made on the trial
// player's equipment.
//
// The player's kit is worn through the test kit's `.tb equip <item id>` (the
// module's own swap, confirmed inside the server: it reads the slot back and
// answers result=equipped with the slot). What the bench cannot read is the
// player's equipment after a move: the core answers an equipment change with
// an ActivePlayerData update this client does not decode, so an own move
// leaves the equipment snapshot guessing, then pending, for the session. A
// snapshot read is therefore the proof only of the gear a login created; the
// gear this bench itself put on is remembered here instead.
//
// The record holds what the bench put on the character (the kit entries) and
// whether it took the off-hand piece off, under the server and the character
// name, in the state dir the item grants live in. It is written after every
// move that the module's own answer confirmed, so a killed run does not repeat
// a move that already landed (a repeat would make a second copy and leave it in
// the bags). A kit entry whose snapshot row a later login proves worn is
// dropped from the record: the server's own word wins over the record.
//
// This is a record of the bench's actions, not a snapshot: a human who moves
// the character's gear between runs makes it stale, and the row says so by
// naming the record instead of the snapshot.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// playerGearState is one character's equipment as this bench left it.
type playerGearState struct {
	Server string  `json:"server"`
	Player string  `json:"player"`
	Level  int64   `json:"level,omitempty"`
	Worn   []int64 `json:"worn,omitempty"`
	// OffHandEmpty is true when the bench took the off-hand piece off: the
	// snapshot then shows no row for slot 16 and cannot prove it empty, so
	// this record stands in for the server's word until a login shows it.
	OffHandEmpty bool   `json:"off_hand_empty,omitempty"`
	At           string `json:"at,omitempty"`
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

// worn reports whether this bench put the entry on the character.
func (st playerGearState) worn(entry int64) bool {
	for _, e := range st.Worn {
		if e == entry {
			return true
		}
	}
	return false
}

// addWorn records one entry the module confirmed worn, once.
func (st *playerGearState) addWorn(entry int64) {
	if st.worn(entry) {
		return
	}
	st.Worn = append(st.Worn, entry)
	sort.Slice(st.Worn, func(i, j int) bool { return st.Worn[i] < st.Worn[j] })
}

// dropWorn forgets one entry (the bench took it off again).
func (st *playerGearState) dropWorn(entry int64) {
	out := st.Worn[:0]
	for _, e := range st.Worn {
		if e != entry {
			out = append(out, e)
		}
	}
	st.Worn = out
}
