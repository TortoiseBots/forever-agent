package main

// Reading Karrz's route rows. The data is one or more SQL migrations whose playerbot_dungeon_routes rows are written in
// three shapes, all of which appear in the branch: one-line and multi-line INSERTs with a column list (with or without
// the `{SHARED}.` prefix or backticks), DELETE statements that reset a map, and UPDATE statements that patch one seq.
// Only rows of our map and difficulty 0 matter. A dump's LOCK/UNLOCK TABLES wrapper is skipped; any other statement
// that names the route table is refused, never skipped, so a file that says more than this tool reads cannot be taken
// for a complete one.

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
			if t == "" {
				continue
			}
			kind := keyword(t)
			// Dispatch on the table the statement actually writes or reads: a longer name (a backup table) or a
			// mention inside a literal is not this table's rows.
			onTable := strings.EqualFold(statementTable(kind, t), routeTableName)
			switch kind {
			case "insert":
				if !onTable {
					continue
				}
				if err := insertRows(t, mapID, from, byKey); err != nil {
					return nil, fmt.Errorf("%s: %w", from, err)
				}
			case "delete":
				if !onTable {
					continue
				}
				if err := deleteRows(t, mapID, byKey); err != nil {
					return nil, fmt.Errorf("%s: %w", from, err)
				}
			case "update":
				if !onTable {
					continue
				}
				if err := updateRows(t, mapID, from, byKey); err != nil {
					return nil, fmt.Errorf("%s: %w", from, err)
				}
			case "lock", "unlock":
				// A dump's table-lock wrapper changes no row: it is skipped. Everything else unknown is refused
				// below.
			case "replace", "truncate", "create", "alter", "drop":
				// A statement that would change the rows this tool reads is refused rather than skipped.
				if !onTable {
					continue
				}
				return nil, fmt.Errorf("%s: %s statement on %s is not read (this tool reads INSERT, DELETE and UPDATE): refusing it rather than skipping it",
					from, kind, routeTableName)
			default:
				// An unknown kind is refused when it names the route table as a whole identifier, so a write this
				// tool cannot read never goes unnoticed.
				if !namesRouteTable(t) {
					continue
				}
				return nil, fmt.Errorf("%s: %s statement on %s is not read (this tool reads INSERT, DELETE and UPDATE): refusing it rather than skipping it",
					from, kind, routeTableName)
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

// routeTableName is the one table this tool reads.
const routeTableName = "playerbot_dungeon_routes"

// statementTable is the table a statement writes or reads: the identifier after INTO, FROM, UPDATE, TABLE or TABLES,
// with a schema prefix and quoting removed. "" when the statement names no table this reader can see.
func statementTable(kind, stmt string) string {
	low := strings.ToLower(stmt)
	after := func(word string) string {
		if i := indexWord(low, word); i >= 0 {
			return stmt[i+len(word):]
		}
		return ""
	}
	switch kind {
	case "insert", "replace":
		if name := tableName(after("into")); name != "" {
			return name
		}
		// MySQL also takes the table straight after the keyword: INSERT [modifiers] table ... (INTO optional).
		return tableName(after(kind))
	case "delete":
		return tableName(after("from"))
	case "update":
		return tableName(after("update"))
	case "lock":
		return tableName(after("tables"))
	case "truncate":
		if name := tableName(after("table")); name != "" {
			return name
		}
		return tableName(after("truncate"))
	case "create", "alter", "drop":
		return tableName(after("table"))
	}
	return ""
}

// tableName reads a possibly schema-qualified table name at the start of s and returns its last component, without
// quoting; "" when there is none.
func tableName(s string) string {
	s = strings.TrimSpace(s)
	for range 4 {
		name, rest := readIdent(s) // `{SHARED}.` and a quoted schema read as identifiers too
		if name == "" {
			return ""
		}
		switch strings.ToLower(name) {
		case "if", "not", "exists", "low_priority", "ignore", "quick", "delayed", "high_priority":
			s = strings.TrimSpace(rest)
			continue
		}
		rest = strings.TrimSpace(rest)
		if strings.HasPrefix(rest, ".") {
			s = strings.TrimSpace(rest[1:])
			continue
		}
		return name
	}
	return ""
}

// readIdent reads one SQL identifier at the start of s (spaces skipped): a backtick- or quote-quoted name, a
// `{SCHEMA}` placeholder, or a bare name, and returns it with the rest of the statement.
func readIdent(s string) (name, rest string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	switch s[0] {
	case '{':
		if i := strings.IndexByte(s, '}'); i >= 0 {
			return s[1:i], s[i+1:]
		}
		return "", s
	case '`', '"', '\'':
		q := s[0]
		if i := strings.IndexByte(s[1:], q); i >= 0 {
			return s[1 : 1+i], s[2+i:]
		}
		return "", s
	}
	i := 0
	for i < len(s) && isIdent(s[i]) {
		i++
	}
	return s[:i], s[i:]
}

// namesRouteTable says s names the route table as a whole identifier: not a longer name such as a backup table, and
// not inside a quoted literal.
func namesRouteTable(s string) bool {
	low := strings.ToLower(s)
	for from := 0; ; {
		i := strings.Index(low[from:], routeTableName)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(routeTableName)
		if (i == 0 || !isIdent(low[i-1])) && (end == len(low) || !isIdent(low[end])) {
			return true
		}
		from = i + 1
	}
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
	// A suffix after the tuple list (ON DUPLICATE KEY UPDATE, ON CONFLICT, ...) changes which value wins; this reader
	// does not replay it, so the statement is refused rather than read as a plain insert.
	if tail := strings.TrimSpace(afterTuples(body)); tail != "" {
		return fmt.Errorf("INSERT: %q follows the VALUES tuples; an upsert clause is not read", tail)
	}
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

// whereFilter is the supported WHERE conditions of a route statement: map_id, difficulty and seq, each with = or
// IN. A condition on another column is refused rather than silently ignored.
type whereFilter struct {
	hasMap, hasSeq, hasDiff bool
	maps                    map[uint32]bool
	seqs                    map[int]bool
	diff                    int
	impossible              bool
}

func (f whereFilter) mapMatches(m uint32) bool { return !f.hasMap || f.maps[m] }
func (f whereFilter) seqMatches(s int) bool    { return !f.hasSeq || f.seqs[s] }
func (f whereFilter) diffMatches(d int) bool   { return !f.hasDiff || f.diff == d }

// deleteRows applies `DELETE FROM ... WHERE map_id ...`: a map-level delete clears everything read before it.
func deleteRows(stmt string, mapID uint32, byKey map[int]crumb) error {
	where, ok := whereClause(stmt)
	if !ok {
		return fmt.Errorf("DELETE from playerbot_dungeon_routes has no WHERE map_id")
	}
	f, err := parseWhere(where)
	if err != nil {
		return err
	}
	if !f.hasMap {
		return fmt.Errorf("DELETE from playerbot_dungeon_routes has no map_id condition")
	}
	if !f.mapMatches(mapID) || f.impossible {
		return nil
	}
	for seq := range byKey {
		if f.seqMatches(seq) && f.diffMatches(0) {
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
	f, err := parseWhere(where)
	if err != nil {
		return err
	}
	if !f.hasMap {
		return fmt.Errorf("UPDATE playerbot_dungeon_routes has no map_id condition")
	}
	// The SET columns are judged before the WHERE filter: a key change on a row outside the selection now can bring
	// the row into it (a difficulty 1 row moved to 0), so skipping the statement unfiltered would silently read less
	// than the file says.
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
		switch col {
		case "position_x", "position_y", "position_z":
			assign[col] = v
		default:
			// A key change (seq, map_id, difficulty) cannot be replayed by a reader that keys its rows by seq: refuse
			// it rather than leave the row where it was and credit the file for a move it never made.
			return fmt.Errorf("UPDATE SET %s: this tool reads position_x, position_y and position_z, so a key it cannot replay is refused", col)
		}
	}
	if !f.mapMatches(mapID) || f.impossible || !f.diffMatches(0) {
		return nil
	}
	for seq, c := range byKey {
		if !f.seqMatches(seq) {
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

// parseWhere reads the WHERE clause of a route statement.
func parseWhere(where string) (whereFilter, error) {
	f := whereFilter{}
	for _, cond := range splitWhereAnd(where) {
		cond = strings.TrimSpace(cond)
		if cond == "" {
			continue
		}
		low := strings.ToLower(cond)
		colEnd := -1
		inOp := false
		if i := indexWord(low, "in"); i >= 0 {
			colEnd, inOp = i, true
		} else if i := strings.IndexByte(cond, '='); i >= 0 {
			colEnd = i
		}
		if colEnd < 0 {
			return f, fmt.Errorf("WHERE condition %q has neither = nor IN", cond)
		}
		col := strings.ToLower(strings.Trim(strings.TrimSpace(cond[:colEnd]), "`"))
		rest := cond[colEnd:]
		var values []int
		if inOp {
			open := strings.IndexByte(rest, '(')
			close := strings.IndexByte(rest, ')')
			if open < 0 || close < open {
				return f, fmt.Errorf("WHERE %s IN has no list", col)
			}
			if extra := strings.TrimSpace(rest[close+1:]); extra != "" {
				return f, fmt.Errorf("WHERE %s: unexpected %q after the list (only AND-joined map_id, seq and difficulty predicates are read)", col, extra)
			}
			for _, v := range strings.Split(rest[open+1:close], ",") {
				n, err := parseInt(v)
				if err != nil {
					return f, fmt.Errorf("WHERE %s IN: %w", col, err)
				}
				values = append(values, n)
			}
		} else {
			eq := strings.IndexByte(rest, '=')
			raw := rest[eq+1:]
			n, err := parseInt(scalarToken(raw))
			if err != nil {
				return f, fmt.Errorf("WHERE %s: %w", col, err)
			}
			if extra := trailingScalar(raw); extra != "" {
				return f, fmt.Errorf("WHERE %s: unexpected %q after the value (only AND-joined map_id, seq and difficulty predicates are read)", col, extra)
			}
			values = []int{n}
		}
		if len(values) == 0 {
			return f, fmt.Errorf("WHERE %s has an empty list", col)
		}
		switch col {
		case "map_id":
			set := map[uint32]bool{}
			for _, v := range values {
				set[uint32(v)] = true
			}
			if f.hasMap {
				for m := range f.maps {
					if !set[m] {
						delete(f.maps, m)
					}
				}
			} else {
				f.maps, f.hasMap = set, true
			}
		case "seq":
			set := map[int]bool{}
			for _, v := range values {
				set[v] = true
			}
			if f.hasSeq {
				for sq := range f.seqs {
					if !set[sq] {
						delete(f.seqs, sq)
					}
				}
			} else {
				f.seqs, f.hasSeq = set, true
			}
		case "difficulty":
			if len(values) != 1 {
				return f, fmt.Errorf("WHERE difficulty IN takes one value")
			}
			if f.hasDiff && f.diff != values[0] {
				f.impossible = true
			}
			f.diff, f.hasDiff = values[0], true
		default:
			return f, fmt.Errorf("WHERE column %q is not one this tool reads (map_id, seq, difficulty)", col)
		}
	}
	return f, nil
}

// splitWhereAnd splits a WHERE clause on the AND keyword outside quotes and parentheses.
func splitWhereAnd(s string) []string {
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
		case '(':
			depth++
		case ')':
			depth--
		case 'a', 'A':
			if depth == 0 && wordAt(s, i, "and") {
				out = append(out, s[start:i])
				i += len("and") - 1
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

// wordAt says word (lowercase) starts at i with identifier boundaries (case-insensitive on the text).
func wordAt(s string, i int, word string) bool {
	if i+len(word) > len(s) {
		return false
	}
	if !strings.EqualFold(s[i:i+len(word)], word) {
		return false
	}
	before := i == 0 || !isIdent(s[i-1])
	after := i+len(word) == len(s) || !isIdent(s[i+len(word)])
	return before && after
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

// trailingScalar is whatever follows the first scalar token, trimmed.
func trailingScalar(raw string) string {
	s := strings.TrimSpace(raw)
	i := strings.IndexAny(s, " \t\r\n,)")
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(s[i:])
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

// afterTuples returns what follows the last top-level `(...)` group of s.
func afterTuples(s string) string {
	depth := 0
	var quote byte
	end := -1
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
			depth++
		case ')':
			depth--
			if depth == 0 {
				end = i + 1
			}
		}
	}
	if end < 0 {
		return s
	}
	return s[end:]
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

// stripSQLComments removes `-- ...`, `// ...`, `# ...` and `/* ... */` comments outside quotes. It serves both the SQL
// migrations and the C++ tactics tables.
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
		case c == '/' && i+1 < len(s) && s[i+1] == '/':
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
