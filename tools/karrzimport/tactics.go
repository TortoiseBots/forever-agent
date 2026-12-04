package main

// Reading Karrz's per-dungeon tactics tables. The tables are C++ arrays:
//
//	constexpr MobTactic kMobs_<d>[] = {
//	    // entry, name, level_min, level_max, rank, type, unit_class, spawns, flags, flee_hp, cc, priority,
//	    // mechanic_immune, school_immune, spells, spell_count, summons, summon_count, note
//	    { 4283, "Scarlet Sentry", 30, 31, 1, 7, 1, 2, Mob::Flees, 15, Cc::Polymorph, 1, 0x0u, 0x0u, nullptr, 0,
//	      nullptr, 0, "flees at 15% health" },
//	};
//
// Only five of those fields are used: entry, name, flags (Boss, Flees, CcPriority), priority and the summons array.
// The tool never reads spell rows, interrupts or dispels: those are the bot module's rows (TBF #730), not plan fields.
//
// The not-fight-add list is reused as data from TortoiseBots' own converter, forever/tools/karrz_tactics_convert.py
// (GPL-2.0, used with permission): a summon that is not a fight add is never written into a plan's boss tactics.

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/tactics"
)

// mobTactic is one kMobs_* row, reduced to what a plan carries.
type mobTactic struct {
	Entry    uint32
	Name     string
	Boss     bool
	Flees    bool
	CC       bool
	Priority int
	Summons  []uint32
}

// tacticsFile is one DungeonTacticsData_<dungeon>.cpp.
type tacticsFile struct {
	path    string
	mobs    []mobTactic
	summons map[string][]uint32 // array name -> entries
}

// summonEntries is every creature entry any mob of the table summons. A boss with no map spawn may still be summoned
// by one of these, so the spawn audit must not call it Turtle-only.
func (t *tacticsFile) summonEntries() map[uint32]bool {
	out := map[uint32]bool{}
	for _, m := range t.mobs {
		for _, e := range m.Summons {
			out[e] = true
		}
	}
	return out
}

var arrayStart = regexp.MustCompile(`constexpr\s+[\w:]+\s+(k\w+)\[\]\s*=\s*\{`)

// parseTacticsFile reads kMobs_* and kSummons_* arrays. Comments are stripped first, string and character literals
// respected, so a name with a comma or a brace is safe.
func parseTacticsFile(path string) (*tacticsFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	src := stripSQLComments(string(b))
	t := &tacticsFile{path: path, summons: map[string][]uint32{}}
	for _, a := range cppArrays(src) {
		switch {
		case strings.HasPrefix(a.name, "kSummons_"):
			t.summons[a.name] = parseUint32s(a.body)
		case strings.HasPrefix(a.name, "kMobs_"):
			mobs, err := parseMobs(a.body, t.summons)
			if err != nil {
				return nil, fmt.Errorf("%s: %s: %w", baseName(path), a.name, err)
			}
			t.mobs = append(t.mobs, mobs...)
		}
	}
	if len(t.mobs) == 0 {
		return nil, fmt.Errorf("%s: no kMobs_* rows", baseName(path))
	}
	return t, nil
}

type cppArray struct {
	name string
	body string
}

// cppArrays finds every `constexpr <type> kName[] = { ... };` and returns its body.
func cppArrays(s string) []cppArray {
	var out []cppArray
	for _, m := range arrayStart.FindAllStringSubmatchIndex(s, -1) {
		name := s[m[2]:m[3]]
		open := m[1] - 1
		depth := 0
		var quote byte
		end := -1
		for i := open; i < len(s); i++ {
			c := s[i]
			if quote != 0 {
				if c == '\\' {
					i++
					continue
				}
				if c == quote {
					quote = 0
				}
				continue
			}
			switch c {
			case '\'', '"':
				quote = c
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					end = i
				}
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 {
			continue
		}
		out = append(out, cppArray{name: name, body: s[open+1 : end]})
	}
	return out
}

// parseMobs reads the tuple rows of a kMobs_* body.
func parseMobs(body string, summons map[string][]uint32) ([]mobTactic, error) {
	var out []mobTactic
	for _, row := range braceGroups(body) {
		fields := splitTop(row, ',')
		if len(fields) < 18 {
			return nil, fmt.Errorf("row %q: %d fields, want at least 18", row, len(fields))
		}
		entry, err := parseUint32(fields[0])
		if err != nil {
			return nil, fmt.Errorf("entry %q: %w", strings.TrimSpace(fields[0]), err)
		}
		priority, err := strconv.Atoi(strings.TrimSpace(fields[11]))
		if err != nil {
			return nil, fmt.Errorf("entry %d priority %q: %w", entry, strings.TrimSpace(fields[11]), err)
		}
		m := mobTactic{Entry: entry, Name: unquoteCpp(fields[1]), Priority: priority}
		for _, f := range strings.Split(fields[8], "|") {
			switch strings.TrimSpace(f) {
			case "Mob::Boss":
				m.Boss = true
			case "Mob::Flees":
				m.Flees = true
			case "Mob::CcPriority":
				m.CC = true
			}
		}
		arrayName := strings.TrimSpace(fields[16])
		count, err := strconv.Atoi(strings.TrimSpace(fields[17]))
		if err != nil {
			return nil, fmt.Errorf("entry %d summon_count %q: %w", entry, strings.TrimSpace(fields[17]), err)
		}
		if count > 0 {
			if arrayName == "" || arrayName == "nullptr" {
				return nil, fmt.Errorf("entry %d says %d summons but names no array", entry, count)
			}
			list, ok := summons[arrayName]
			if !ok {
				return nil, fmt.Errorf("entry %d names %s, which the file does not define", entry, arrayName)
			}
			m.Summons = list
		}
		out = append(out, m)
	}
	return out, nil
}

// braceGroups returns the bodies of the top-level `{...}` groups of s, without their braces. A row of a kMobs_* array
// is one such group; nested braces (none in the source today) are kept inside the body.
func braceGroups(s string) []string {
	var out []string
	depth := 0
	start := -1
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '{':
			if depth == 0 {
				start = i + 1
			}
			depth++
		case '}':
			depth--
			if depth == 0 && start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
		}
	}
	return out
}

func parseUint32s(body string) []uint32 {
	var out []uint32
	for _, f := range strings.FieldsFunc(body, func(r rune) bool {
		return r == ',' || r == '{' || r == '}' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		n, err := strconv.ParseUint(strings.TrimRight(f, "uUlL"), 10, 32)
		if err == nil {
			out = append(out, uint32(n))
		}
	}
	return out
}

func parseUint32(s string) (uint32, error) {
	s = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(s), "uUlL"))
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	return uint32(v), nil
}

func unquoteCpp(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.ReplaceAll(strings.ReplaceAll(s[1:len(s)-1], `\"`, `"`), `\\`, `\`)
	}
	return s
}

// notFightAdds are summon entries the source table lists for a boss but that never join his fight. The reasons are the
// ones TortoiseBots' converter (forever/tools/karrz_tactics_convert.py, GPL-2.0, used with permission) gives.
var notFightAdds = map[[3]uint32]string{
	{33, 4274, 4275}: "Arugal's intro cameo (trigger, not an add)",
	{33, 4274, 4627}: "the Voidwalkers spawn from the gate script after Fenrus dies, so a row under him never fires",
	{48, 4829, 6729}: "Morridune, a quest NPC, does not join the fight",
}

// tacticsMerge is what mergeTactics changed, for the report.
type tacticsMerge struct {
	CCPriority []uint32
	KillFirst  []uint32
	Fleers     []uint32
	Boss       []bossTacticsAdd
	Skipped    []tacticsSkip
	Credit     string
}

type bossTacticsAdd struct {
	Leg   int
	Boss  uint32
	Added []uint32
}

type tacticsSkip struct {
	Entry  uint32
	List   string
	Reason string
}

// censusNonFleers reads the plan's own census notes for the entries they say do not flee. The plan's census is the
// owner's count of the wing and wins over the source's Flees flag: a source row that says Flees for an entry the
// census says does not flee is a conflict, and the tool keeps ours.
//
// The wording it reads is the census line's own: the entries immediately before "does not flee" or "do not flee"
// (4295 4303 4540 do not flee), back to the previous punctuation.
func censusNonFleers(p *dungeon.Plan) map[uint32]bool {
	out := map[uint32]bool{}
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	for _, n := range p.Notes {
		low := strings.ToLower(n)
		for _, phrase := range []string{"does not flee", "do not flee"} {
			for off := 0; ; {
				i := strings.Index(low[off:], phrase)
				if i < 0 {
					break
				}
				i += off
				j := i
				for j > 0 && (low[j-1] == ' ' || low[j-1] == '\t') {
					j--
				}
				for j > 0 && digit(low[j-1]) {
					k := j
					for k > 0 && digit(low[k-1]) {
						k--
					}
					if e, err := strconv.ParseUint(low[k:j], 10, 32); err == nil {
						out[uint32(e)] = true
					}
					j = k
					for j > 0 && (low[j-1] == ' ' || low[j-1] == '\t') {
						j--
					}
				}
				off = i + len(phrase)
				if off >= len(low) {
					break
				}
			}
		}
	}
	return out
}

// mergeTactics appends the plan-wide lists and each boss's summon kill_first. Existing entries keep their place, new
// ones are appended once, and an entry with no spawn on the map is skipped (a summoned entry excepted: it has none by
// definition).
//
// The tool writes cc_priority, kill_first and fleers only: it never writes cc_always. The plan format refuses an entry
// in both kill_first and cc_priority unless cc_always names it too, so where the source flags one entry both ways
// (crowd-control priority and kill priority 4 or more) kill_first takes it and cc_priority leaves it out. Where the
// source's CC entry is already the plan's own kill_first (or its kill entry is already the plan's own cc_priority),
// the plan's list wins, nothing is added, and the report says "conflict: kept ours".
func mergeTactics(p *dungeon.Plan, t *tacticsFile, spawns *spawnIndex) tacticsMerge {
	var out tacticsMerge
	spawned := func(e uint32) bool { return spawns == nil || spawns.has(e) }

	var cc, kill, fleers []uint32
	for _, m := range t.mobs {
		if m.Boss {
			continue
		}
		if m.CC {
			cc = append(cc, m.Entry)
		}
		if m.Priority >= 4 {
			kill = append(kill, m.Entry)
		}
		if m.Flees {
			fleers = append(fleers, m.Entry)
		}
	}
	// Highest priority first, ties in table order: the plan's kill_first is best-first.
	sortByPriority(kill, t.mobs)

	// killAdd is what this merge would add to kill_first: an entry it will carry is not also written into
	// cc_priority, since the pair would need the cc_always this tool never writes.
	killAdd := map[uint32]bool{}
	for _, e := range kill {
		if !containsEntry(p.KillFirst, e) && spawned(e) {
			killAdd[e] = true
		}
	}
	out.CCPriority = appendMissing(&p.CCPriority, cc, "cc_priority", spawned, func(e uint32) string {
		// A plan's own cc_always makes an overlap legal, but copying a CC flag into a list that already kills the
		// entry first must not depend on which run added the kill entry: the first and the second run would
		// disagree.
		if containsEntry(p.KillFirst, e) {
			return "conflict: kept ours (the plan's kill_first already has it)"
		}
		if killAdd[e] {
			return "conflict: also in kill_first, so cc_priority was not written (this tool never writes cc_always)"
		}
		return ""
	}, &out.Skipped)
	// The plan's own cc_priority likewise wins over a source kill entry: adding it would put it in both lists.
	out.KillFirst = appendMissing(&p.KillFirst, kill, "kill_first", spawned, func(e uint32) string {
		if containsEntry(p.CCPriority, e) && !containsEntry(p.CCAlways, e) {
			return "conflict: kept ours (the plan's cc_priority already has it)"
		}
		return ""
	}, &out.Skipped)
	// A census that says an entry does not flee is the plan's own decision, like a list entry: the source's Flees
	// flag does not override it.
	nonFleers := censusNonFleers(p)
	out.Fleers = appendMissing(&p.Fleers, fleers, "fleers", spawned, func(e uint32) string {
		if nonFleers[e] {
			return "conflict: kept ours (the plan's census says it does not flee)"
		}
		return ""
	}, &out.Skipped)

	for li := range p.Legs {
		b := p.Legs[li].Boss
		if b == nil {
			continue
		}
		var want []uint32
		for _, m := range t.mobs {
			if !m.Boss || m.Entry != b.Entry {
				continue
			}
			for _, e := range m.Summons {
				if why, skip := notFightAdds[[3]uint32{p.Map, b.Entry, e}]; skip {
					out.Skipped = append(out.Skipped, tacticsSkip{Entry: e, List: "tactics.kill_first", Reason: why})
					continue
				}
				want = append(want, e)
			}
		}
		if len(want) == 0 {
			continue
		}
		// The plan's own never_target wins: the loader refuses an entry in both lists, and the plan's decision not to
		// touch a unit is deliberate.
		var carries []uint32
		for _, e := range want {
			if b.Tactics != nil && containsEntry(b.Tactics.NeverTarget, e) {
				out.Skipped = append(out.Skipped, tacticsSkip{Entry: e, List: "tactics.kill_first", Reason: "conflict: kept ours (the boss tactics' never_target has it)"})
				continue
			}
			carries = append(carries, e)
		}
		if len(carries) == 0 {
			continue
		}
		if b.Tactics == nil {
			b.Tactics = &tactics.Tactics{}
		}
		added := appendUnique(&b.Tactics.KillFirst, carries)
		if len(added) > 0 {
			out.Boss = append(out.Boss, bossTacticsAdd{Leg: li, Boss: b.Entry, Added: added})
		}
	}
	return out
}

// sortByPriority orders entries by their table priority, highest first; a stable pass keeps table order on ties.
func sortByPriority(entries []uint32, mobs []mobTactic) {
	prio := map[uint32]int{}
	for _, m := range mobs {
		prio[m.Entry] = m.Priority
	}
	// Insertion sort: the lists are a few entries and stability is the point.
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && prio[entries[j]] > prio[entries[j-1]]; j-- {
			entries[j], entries[j-1] = entries[j-1], entries[j]
		}
	}
}

// appendMissing appends entries not already in *dst, skipping entries with no spawn (when spawned is non-nil) and
// entries blocked returns a reason for (the plan format's list conflicts), and records what it skipped.
func appendMissing(dst *[]uint32, add []uint32, list string, spawned func(uint32) bool, blocked func(uint32) string, skipped *[]tacticsSkip) []uint32 {
	var added []uint32
	for _, e := range add {
		if containsEntry(*dst, e) || containsEntry(added, e) {
			continue
		}
		if spawned != nil && !spawned(e) {
			*skipped = append(*skipped, tacticsSkip{Entry: e, List: list, Reason: "no spawn of the entry on the map"})
			continue
		}
		if blocked != nil {
			if why := blocked(e); why != "" {
				*skipped = append(*skipped, tacticsSkip{Entry: e, List: list, Reason: why})
				continue
			}
		}
		added = append(added, e)
	}
	*dst = append(*dst, added...)
	return added
}

func appendUnique(dst *[]uint32, add []uint32) []uint32 {
	var added []uint32
	for _, e := range add {
		if containsEntry(*dst, e) || containsEntry(added, e) {
			continue
		}
		added = append(added, e)
	}
	*dst = append(*dst, added...)
	return added
}

func containsEntry(list []uint32, e uint32) bool {
	for _, v := range list {
		if v == e {
			return true
		}
	}
	return false
}

// tacticsCredit is the comment the report shows for the not-fight-add data.
func tacticsCredit(path string) string {
	return "Not-fight adds and their reasons: forever/tools/karrz_tactics_convert.py (GPL-2.0, used with permission)"
}
