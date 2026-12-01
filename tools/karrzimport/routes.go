package main

// Reading Karrz's route rows. The data is one or more SQL migrations whose playerbot_dungeon_routes rows are written in
// three shapes, all of which appear in the branch: one-line and multi-line INSERTs with a column list (with or without
// the `{SHARED}.` prefix or backticks), DELETE statements that reset a map, and UPDATE statements that patch one seq.
// Only rows of our map and difficulty 0 matter; every other statement in a migration is ignored.

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/dungeon"
)

// crumb is one route row after the migrations are applied.
type crumb struct {
	Seq     int
	P       dungeon.Point
	File    string // the migration that last wrote the row (for the provenance note)
	Dropped string // why the crumb is not used, when it is not
}

// route is the map's rows after every statement of every file, in seq order.
type route struct {
	Map  uint32
	rows []crumb
}

// keepSeq narrows the rows to an inclusive seq range.
func (r *route) keepSeq(s seqRange) {
	out := r.rows[:0]
	for _, c := range r.rows {
		if c.Seq >= s.from && c.Seq <= s.to {
			out = append(out, c)
		}
	}
	r.rows = out
}

// parseRouteFiles reads the files in the order given and applies their statements in order.
func parseRouteFiles(files []string, mapID uint32) (*route, error) {
	r := &route{Map: mapID}
	byKey := map[int]crumb{}
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		from := baseName(path)
		for _, stmt := range splitSQLStatements(stripSQLComments(string(b))) {
			t := strings.TrimSpace(stmt)
			if t == "" || !strings.Contains(strings.ToLower(t), "playerbot_dungeon_routes") {
				continue
			}
			switch keyword(t) {
			case "insert":
				if err := insertRows(t, mapID, from, byKey); err != nil {
					return nil, fmt.Errorf("%s: %w", from, err)
				}
			case "delete":
				if err := deleteRows(t, mapID, byKey); err != nil {
					return nil, fmt.Errorf("%s: %w", from, err)
				}
			case "update":
				if err := updateRows(t, mapID, from, byKey); err != nil {
					return nil, fmt.Errorf("%s: %w", from, err)
				}
			}
		}
	}
	r.rows = make([]crumb, 0, len(byKey))
	for _, c := range byKey {
		r.rows = append(r.rows, c)
	}
	sort.Slice(r.rows, func(i, j int) bool { return r.rows[i].Seq < r.rows[j].Seq })
	return r, nil
}

func keyword(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, " \t\r\n("); i >= 0 {
		s = s[:i]
	}
	return strings.ToLower(s)
}

// insertRows adds the tuples of `INSERT INTO ... playerbot_dungeon_routes (cols) VALUES (...),(...)`. Without a column
// list the rows are the table's six columns in their declaration order.
func insertRows(stmt string, mapID uint32, file string, byKey map[int]crumb) error {
	low := strings.ToLower(stmt)
	vi := indexWord(low, "values")
	if vi < 0 {
		return fmt.Errorf("INSERT without VALUES")
	}
	cols := []string{"map_id", "difficulty", "seq", "position_x", "position_y", "position_z"}
	if open := strings.Index(stmt[:vi], "("); open >= 0 {
		close := strings.Index(stmt[open:], ")")
		if close < 0 {
			return fmt.Errorf("INSERT column list has no closing parenthesis")
		}
		cols = nil
		for _, c := range splitTop(stmt[open+1:open+close], ',') {
			cols = append(cols, strings.Trim(strings.TrimSpace(c), "`\""))
		}
	}
	idx := map[string]int{}
	for i, c := range cols {
		idx[strings.ToLower(c)] = i
	}
	for _, need := range []string{"map_id", "seq", "position_x", "position_y", "position_z"} {
		if _, ok := idx[need]; !ok {
			return fmt.Errorf("INSERT has no %s column", need)
		}
	}
	diffIdx, hasDiff := idx["difficulty"]
	body := stmt[vi+len("values"):]
	for _, tuple := range splitTuples(body) {
		vals := splitTop(tuple, ',')
		get := func(i int) string {
			if i < 0 || i >= len(vals) {
				return ""
			}
			return strings.TrimSpace(vals[i])
		}
		m, err := parseInt(get(idx["map_id"]))
		if err != nil {
			return fmt.Errorf("map_id %q: %w", get(idx["map_id"]), err)
		}
		if uint32(m) != mapID {
			continue
		}
		diff := 0
		if hasDiff {
			if diff, err = parseInt(get(diffIdx)); err != nil {
				return fmt.Errorf("difficulty %q: %w", get(diffIdx), err)
			}
		}
		if diff != 0 {
			continue
		}
		seq, err := parseInt(get(idx["seq"]))
		if err != nil {
			return fmt.Errorf("seq %q: %w", get(idx["seq"]), err)
		}
		x, err := parseFloat(get(idx["position_x"]))
		if err != nil {
			return fmt.Errorf("position_x of seq %d: %w", seq, err)
		}
		y, err := parseFloat(get(idx["position_y"]))
		if err != nil {
			return fmt.Errorf("position_y of seq %d: %w", seq, err)
		}
		z, err := parseFloat(get(idx["position_z"]))
		if err != nil {
			return fmt.Errorf("position_z of seq %d: %w", seq, err)
		}
		byKey[seq] = crumb{Seq: seq, P: dungeon.Point{X: float32(x), Y: float32(y), Z: float32(z)}, File: file}
	}
	return nil
}

// deleteRows applies `DELETE FROM ... WHERE map_id ...`: a map-level delete clears everything read before it.
func deleteRows(stmt string, mapID uint32, byKey map[int]crumb) error {
	where, ok := whereClause(stmt)
	if !ok {
		return fmt.Errorf("DELETE from playerbot_dungeon_routes has no WHERE map_id")
	}
	maps, hasMap, diff, hasDiff, err := whereValues(where)
	if err != nil {
		return err
	}
	if !hasMap {
		return fmt.Errorf("DELETE from playerbot_dungeon_routes has no map_id condition")
	}
	if !maps[mapID] {
		return nil
	}
	for seq := range byKey {
		if !hasDiff || diff == 0 {
			delete(byKey, seq)
		}
	}
	return nil
}

// updateRows applies `UPDATE ... SET position_* ... WHERE map_id ... AND seq ...`.
func updateRows(stmt string, mapID uint32, file string, byKey map[int]crumb) error {
	set, ok := setClause(stmt)
	if !ok {
		return fmt.Errorf("UPDATE playerbot_dungeon_routes has no SET")
	}
	where, ok := whereClause(stmt)
	if !ok {
		return fmt.Errorf("UPDATE playerbot_dungeon_routes has no WHERE map_id")
	}
	maps, hasMap, diff, hasDiff, err := whereValues(where)
	if err != nil {
		return err
	}
	if !hasMap || !maps[mapID] {
		return nil
	}
	if hasDiff && diff != 0 {
		return nil
	}
	seqs, hasSeq, err := whereSeqs(where)
	if err != nil {
		return err
	}
	assign := map[string]float64{}
	for _, a := range splitTop(set, ',') {
		eq := strings.IndexByte(a, '=')
		if eq < 0 {
			return fmt.Errorf("UPDATE: SET %q is not column = value", strings.TrimSpace(a))
		}
		col := strings.ToLower(strings.Trim(strings.TrimSpace(a[:eq]), "`"))
		v, err := parseFloat(a[eq+1:])
		if err != nil {
			return fmt.Errorf("UPDATE %s: %w", col, err)
		}
		assign[col] = v
	}
	for seq, c := range byKey {
		if hasSeq && !seqs[seq] {
			continue
		}
		if v, ok := assign["position_x"]; ok {
			c.P.X = float32(v)
		}
		if v, ok := assign["position_y"]; ok {
			c.P.Y = float32(v)
		}
		if v, ok := assign["position_z"]; ok {
			c.P.Z = float32(v)
		}
		c.File = file
		byKey[seq] = c
	}
	return nil
}

// whereValues reads the map_id and difficulty conditions of a WHERE clause.
func whereValues(where string) (maps map[uint32]bool, hasMap bool, difficulty int, hasDiff bool, err error) {
	maps = map[uint32]bool{}
	low := strings.ToLower(where)
	if i := indexWord(low, "map_id"); i >= 0 {
		hasMap = true
		rest := strings.TrimSpace(where[i+len("map_id"):])
		restLow := strings.ToLower(rest)
		switch {
		case strings.HasPrefix(restLow, "="):
			n, e := parseInt(scalarToken(rest[1:]))
			if e != nil {
				return nil, true, 0, false, fmt.Errorf("WHERE map_id: %w", e)
			}
			maps[uint32(n)] = true
		case strings.HasPrefix(restLow, "in"):
			open := strings.Index(rest, "(")
			close := strings.Index(rest, ")")
			if open < 0 || close < open {
				return nil, true, 0, false, fmt.Errorf("WHERE map_id IN has no list")
			}
			for _, v := range strings.Split(rest[open+1:close], ",") {
				n, e := parseInt(v)
				if e != nil {
					return nil, true, 0, false, fmt.Errorf("WHERE map_id IN: %w", e)
				}
				maps[uint32(n)] = true
			}
		default:
			return nil, true, 0, false, fmt.Errorf("WHERE map_id condition is not = or IN")
		}
	}
	if i := indexWord(low, "difficulty"); i >= 0 {
		rest := strings.TrimSpace(where[i+len("difficulty"):])
		if strings.HasPrefix(rest, "=") {
			n, e := parseInt(scalarToken(rest[1:]))
			if e != nil {
				return nil, hasMap, 0, false, fmt.Errorf("WHERE difficulty: %w", e)
			}
			difficulty, hasDiff = n, true
		}
	}
	return maps, hasMap, difficulty, hasDiff, nil
}

// whereSeqs reads a `seq = N` or `seq IN (...)` condition.
func whereSeqs(where string) (map[int]bool, bool, error) {
	low := strings.ToLower(where)
	i := indexWord(low, "seq")
	if i < 0 {
		return nil, false, nil
	}
	rest := strings.TrimSpace(where[i+len("seq"):])
	restLow := strings.ToLower(rest)
	out := map[int]bool{}
	switch {
	case strings.HasPrefix(restLow, "="):
		n, err := parseInt(scalarToken(rest[1:]))
		if err != nil {
			return nil, false, fmt.Errorf("WHERE seq: %w", err)
		}
		out[n] = true
	case strings.HasPrefix(restLow, "in"):
		open := strings.Index(rest, "(")
		close := strings.Index(rest, ")")
		if open < 0 || close < open {
			return nil, false, fmt.Errorf("WHERE seq IN has no list")
		}
		for _, v := range strings.Split(rest[open+1:close], ",") {
			n, err := parseInt(v)
			if err != nil {
				return nil, false, fmt.Errorf("WHERE seq IN: %w", err)
			}
			out[n] = true
		}
	}
	return out, true, nil
}

func setClause(stmt string) (string, bool) {
	low := strings.ToLower(stmt)
	i := indexWord(low, "set")
	if i < 0 {
		return "", false
	}
	rest := stmt[i+len("set"):]
	if j := indexWord(strings.ToLower(rest), "where"); j >= 0 {
		return rest[:j], true
	}
	return rest, true
}

func whereClause(stmt string) (string, bool) {
	low := strings.ToLower(stmt)
	i := indexWord(low, "where")
	if i < 0 {
		return "", false
	}
	return stmt[i+len("where"):], true
}

// indexWord finds a keyword that starts at the string start or after a non-identifier character, ignoring quotes
// (the statements are already comment-free; the quotes here are the table and identifier quoting).
func indexWord(low, word string) int {
	for from := 0; ; {
		i := strings.Index(low[from:], word)
		if i < 0 {
			return -1
		}
		i += from
		before := i == 0 || !isIdent(low[i-1])
		after := i+len(word) == len(low) || !isIdent(low[i+len(word)])
		if before && after {
			return i
		}
		from = i + 1
	}
}

func isIdent(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

// scalarToken is the value up to the next space, comma or closing parenthesis.
func scalarToken(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, " \t\r\n,)"); i >= 0 {
		s = s[:i]
	}
	return s
}

func parseInt(s string) (int, error) {
	s = strings.TrimSpace(strings.Trim(s, "`\""))
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%q is not a whole number", s)
	}
	return v, nil
}

func parseFloat(s string) (float64, error) {
	s = strings.TrimSpace(strings.Trim(s, "`\""))
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	return v, nil
}

// splitTop splits s at sep characters that are not inside parentheses, braces, brackets or quotes.
func splitTop(s string, sep byte) []string {
	var out []string
	depth := 0
	var quote byte
	start := 0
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
		case '\'', '"', '`':
			quote = c
		case '(', '{', '[':
			depth++
		case ')', '}', ']':
			depth--
		case sep:
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

// splitTuples returns the top-level `(...)` groups of a VALUES body.
func splitTuples(s string) []string {
	var out []string
	depth := 0
	var quote byte
	start := -1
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
		case '\'', '"', '`':
			quote = c
		case '(':
			if depth == 0 {
				start = i + 1
			}
			depth++
		case ')':
			depth--
			if depth == 0 && start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
		}
	}
	return out
}

// splitSQLStatements splits on semicolons outside quotes and comments (comments are already stripped).
func splitSQLStatements(s string) []string {
	var out []string
	var quote byte
	start := 0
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
		case '\'', '"', '`':
			quote = c
		case ';':
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

// stripSQLComments removes `-- ...` and `/* ... */` comments outside quotes (MySQL's # comment too).
func stripSQLComments(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			b.WriteByte(c)
			if c == '\\' && i+1 < len(s) {
				i++
				b.WriteByte(s[i])
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch {
		case c == '\'' || c == '"' || c == '`':
			quote = c
			b.WriteByte(c)
		case c == '-' && i+1 < len(s) && s[i+1] == '-':
			for i < len(s) && s[i] != '\n' {
				i++
			}
			b.WriteByte('\n')
		case c == '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
			b.WriteByte('\n')
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			i += 2
			for i+1 < len(s) && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			i++
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// dist3 is the 3-D distance between two plan points.
func dist3(a, b dungeon.Point) float64 {
	dx, dy, dz := float64(a.X-b.X), float64(a.Y-b.Y), float64(a.Z-b.Z)
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}
