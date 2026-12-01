// Package main is tools/karrzimport: the one converter from Karrz's dungeon data to our plan format.
//
// Karrz's ForeverCore branch `forever-bots` carries, per classic dungeon, a route (playerbot_dungeon_routes rows in a SQL
// migration) and per-mob tactics (DungeonTacticsData_<dungeon>.cpp). This tool reads that data, walks it on the
// ForeverCore v16 tiles, and writes the two things our plans can carry: the leg walk points (`via`) where our own route
// does not walk, and the plan's cc_priority, kill_first, fleers and per-boss tactics.kill_first lists. It never moves a
// pull group, a boss, an approach point, a step, a hold, a gossip, a door, a patrol or an event.
//
// The source data is GPL-2.0 and is used with Karrz's permission. It is read from outside this repository and is never
// committed: this file and its tests carry only the grammar, and the tests use synthetic fixtures.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/worldspawn"
)

// defaultSourceCommit is the ForeverCore commit the data was read at (owner decision 2026-12-01).
const defaultSourceCommit = "b441bf74e0"

const usage = "usage: karrzimport --plan dungeons/<name>.json --routes FILE [--routes FILE ...] [--map N] [--seq A-B] " +
	"[--tactics FILE] [--spawns DIR|FILE] [--mmaps DIR]... [--parent MAP=PARENT]... [--out FILE] [--report FILE] " +
	"[--dry-run] [--source-commit SHA]"

// config is one run's arguments.
type config struct {
	planPath     string
	routeFiles   []string
	mapID        uint32
	mapSet       bool
	seq          *seqRange
	tacticsPath  string
	spawnsPath   string
	mmapsDir     string
	parents      parents
	outPath      string
	reportPath   string
	dryRun       bool
	sourceCommit string
}

// seqRange is --seq A-B, inclusive, in the route's seq numbers.
type seqRange struct {
	from, to int
}

func (r seqRange) String() string { return fmt.Sprintf("%d-%d", r.from, r.to) }

// parents is --parent MAP=PARENT, repeatable: the v16 tile set's parent-map rule, as plan-check takes it.
type parents map[uint32]uint32

func (p parents) String() string {
	if len(p) == 0 {
		return ""
	}
	out := make([]string, 0, len(p))
	for m, par := range p {
		out = append(out, fmt.Sprintf("%d=%d", m, par))
	}
	return strings.Join(out, ",")
}

func (p *parents) Set(s string) error {
	eq := strings.IndexByte(s, '=')
	if eq <= 0 || eq == len(s)-1 {
		return fmt.Errorf("--parent takes MAP=PARENT, not %q", s)
	}
	m, err := strconv.ParseUint(s[:eq], 10, 32)
	if err != nil {
		return fmt.Errorf("--parent: %q is not a map id", s[:eq])
	}
	par, err := strconv.ParseUint(s[eq+1:], 10, 32)
	if err != nil {
		return fmt.Errorf("--parent: %q is not a map id", s[eq+1:])
	}
	if *p == nil {
		*p = parents{}
	}
	(*p)[uint32(m)] = uint32(par)
	return nil
}

// stringList collects a repeatable flag's values in the order given.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, " ") }

func (l *stringList) Set(s string) error {
	*l = append(*l, s)
	return nil
}

// routeFilesFlag is --routes: one or more files, in the order given. The flag may be repeated.
type routeFilesFlag struct{ list *[]string }

func (f routeFilesFlag) String() string { return strings.Join(*f.list, " ") }

func (f routeFilesFlag) Set(s string) error {
	*f.list = append(*f.list, s)
	return nil
}

// parseArgs reads the command line into c.
func parseArgs(args []string, stderr io.Writer) (*config, error) {
	c := &config{sourceCommit: defaultSourceCommit}
	fs := flag.NewFlagSet("karrzimport", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&c.planPath, "plan", "", "the plan JSON to update")
	fs.Var(routeFilesFlag{&c.routeFiles}, "routes", "the route SQL file; repeat in migration order")
	fs.Func("map", "the map id (default: the plan's)", func(s string) error {
		v, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			return fmt.Errorf("--map: %q is not a map id", s)
		}
		c.mapID, c.mapSet = uint32(v), true
		return nil
	})
	fs.Func("seq", "the route seq range to use (A-B); default: the chain nearest the plan's entrance", func(s string) error {
		r, err := parseSeq(s)
		if err != nil {
			return err
		}
		c.seq = &r
		return nil
	})
	fs.StringVar(&c.tacticsPath, "tactics", "", "the DungeonTacticsData_<dungeon>.cpp file")
	fs.StringVar(&c.spawnsPath, "spawns", "", "the map's ForeverCore world export folder (or a TSV spawn list)")
	fs.StringVar(&c.mmapsDir, "mmaps", "", "the ForeverCore v16 tiles; needed to judge and write walk changes")
	fs.Var(&c.parents, "parent", "with --mmaps: MAP=PARENT (repeatable)")
	fs.StringVar(&c.outPath, "out", "", "where to write the plan (default: in place)")
	fs.StringVar(&c.reportPath, "report", "", "a markdown report path (a .json report is written beside it)")
	fs.BoolVar(&c.dryRun, "dry-run", false, "write the report but not the plan")
	fs.StringVar(&c.sourceCommit, "source-commit", defaultSourceCommit, "the source commit named in the plan note")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	switch {
	case c.planPath == "":
		return nil, errors.New("--plan is required")
	case len(c.routeFiles) == 0:
		return nil, errors.New("--routes is required (at least one route SQL file)")
	case strings.TrimSpace(c.sourceCommit) == "":
		return nil, errors.New("--source-commit is empty")
	case len(c.parents) > 0 && c.mmapsDir == "":
		return nil, errors.New("--parent is the tile set's parent-map rule and needs --mmaps")
	}
	return c, nil
}

func parseSeq(s string) (seqRange, error) {
	parts := strings.SplitN(strings.TrimSpace(s), "-", 2)
	if len(parts) != 2 {
		return seqRange{}, fmt.Errorf("--seq takes A-B, not %q", s)
	}
	from, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return seqRange{}, fmt.Errorf("--seq: %q is not a number", parts[0])
	}
	to, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return seqRange{}, fmt.Errorf("--seq: %q is not a number", parts[1])
	}
	if from < 0 || to < from {
		return seqRange{}, fmt.Errorf("--seq: want A-B with A >= 0 and B >= A, not %q", s)
	}
	return seqRange{from: from, to: to}, nil
}

// run is one whole conversion. It returns the report it wrote (or would write).
func run(c *config) (*report, error) {
	p, err := dungeon.Load(c.planPath)
	if err != nil {
		return nil, fmt.Errorf("plan: %w", err)
	}
	// The plan's map decides the routes, the spawns and the tiles: an override that differs would audit the plan
	// against another dungeon's map. --map only names the plan's own map.
	if c.mapSet && c.mapID != p.Map {
		return nil, fmt.Errorf("--map %d is not the plan's map %d: the routes, spawns and tiles are the plan's map", c.mapID, p.Map)
	}
	c.mapID = p.Map
	if c.outPath == "" {
		c.outPath = c.planPath
	}
	route, err := parseRouteFiles(c.routeFiles, c.mapID)
	if err != nil {
		return nil, err
	}
	if c.seq != nil {
		route.keepSeq(*c.seq)
	}
	if len(route.rows) == 0 {
		return nil, fmt.Errorf("no playerbot_dungeon_routes rows for map %d in %s", c.mapID, strings.Join(c.routeFiles, ", "))
	}
	var tac *tacticsFile
	if c.tacticsPath != "" {
		tac, err = parseTacticsFile(c.tacticsPath)
		if err != nil {
			return nil, err
		}
	}

	rep := &report{
		Plan:         p.Name,
		Map:          c.mapID,
		SourceCommit: c.sourceCommit,
		RouteFiles:   baseNames(c.routeFiles),
		RouteRows:    len(route.rows),
		TacticsPath:  baseName(c.tacticsPath),
		DryRun:       c.dryRun,
	}
	if tac != nil {
		rep.TacticsMobs = len(tac.mobs)
	}
	if c.seq != nil {
		rep.Seq = c.seq.String()
	}

	// 1. The route chain: split at jumps, pick the wing, then judge every hop on the tiles.
	chain := newChain(route, p.Entrance)
	rep.Chain = chain.summary()
	var walker walkRouter
	if c.mmapsDir == "" {
		chain.notes = append(chain.notes, "walk changes refused: --mmaps was not given, so no leg's walk was judged or written")
	}
	if c.mmapsDir != "" {
		planner := navmesh.NewForeverPlanner(c.mmapsDir, c.parents)
		defer planner.Close()
		walker = planner
		// A planner that cannot answer a crumb's floor or hop is not a walk that failed: the chain was not judged,
		// so nothing may be written from it.
		if err := chain.checkHops(planner, c.mapID); err != nil {
			return nil, fmt.Errorf("route hops: %w", err)
		}
		rep.Chain = chain.summary()
	}

	// 2. Spawn audit: drop Turtle-only units, remove empty groups, lose a boss with no spawn, flag rows for a hand
	// re-anchor. It never moves anything.
	var spawns *worldspawn.World
	if c.spawnsPath != "" {
		spawns, err = loadSpawns(c.spawnsPath, c.mapID)
		if err != nil {
			return nil, fmt.Errorf("spawns: %w", err)
		}
		if len(spawns.Spawns) == 0 {
			// An object-only TSV would look like a map where every creature is Turtle-only: never let that prune a plan.
			return nil, fmt.Errorf("spawns: %s has no creature rows for map %d; refusing to audit", c.spawnsPath, c.mapID)
		}
	}
	var summons map[uint32]bool
	if tac != nil {
		summons = tac.summonEntries()
	}

	// 3. The data merge, in the brief's order: spawns prune the plan's content, then the walk replaces a failing leg,
	// then the lists are appended.
	audit := auditSpawns(p, spawns, summons)
	rep.SpawnAudit = audit.report
	legWalk(p, chain, walker, c.mapID, rep, audit.folded)
	if tac != nil {
		rep.Tactics = mergeTactics(p, tac, audit.index)
		rep.Tactics.Credit = tacticsCredit(tac.path)
	}

	// 4. Provenance: only what this run derived. Without --mmaps no route point was judged or written, and without
	// --tactics no list was merged, so the note never claims either, and a run that derived nothing leaves the plan's
	// notes alone.
	var derived []string
	if c.mmapsDir != "" {
		derived = append(derived, "route points")
	}
	if c.tacticsPath != "" {
		derived = append(derived, "tactics lists")
	}
	var used []string
	if c.mmapsDir != "" {
		used = append(used, baseNames(c.routeFiles)...)
	}
	if c.tacticsPath != "" {
		used = append(used, baseName(c.tacticsPath))
	}
	rep.Provenance = setProvenance(p, derived, used, c.sourceCommit)
	rep.Commands = nextCommands(p, c)

	// 5. Write the plan, validate the bytes, and write the report. A report path that aliases an input or the plan
	// would overwrite the very file the run is about; refuse it before anything is written.
	if err := checkOutputs(c); err != nil {
		return nil, err
	}
	out, err := dungeon.Marshal(p)
	if err != nil {
		return nil, err
	}
	if err := validatePlan(out); err != nil {
		return nil, fmt.Errorf("the written plan does not load: %w", err)
	}
	if !c.dryRun {
		old, readErr := os.ReadFile(c.outPath)
		if readErr != nil || string(old) != string(out) {
			if err := writeFileAtomic(c.outPath, out); err != nil {
				return nil, err
			}
		}
	}
	if c.reportPath != "" {
		if err := writeReport(c.reportPath, rep); err != nil {
			return nil, err
		}
	}
	return rep, nil
}

// writeFileAtomic replaces path with b through a temporary file in the same directory, then renames it into place:
// an interrupted or failed write leaves the previous file as it was. The plan defaults to being rewritten in place,
// so a truncated original would otherwise be gone for good.
func writeFileAtomic(path string, b []byte) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // a no-op after a successful rename
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// validatePlan loads the plan bytes, so the loader judges exactly what is written.
func validatePlan(b []byte) error {
	_, err := dungeon.Parse("karrzimport output", b)
	return err
}

func baseName(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Base(p)
}

func baseNames(ps []string) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, baseName(p))
	}
	return out
}

func main() {
	c, err := parseArgs(os.Args[1:], os.Stderr)
	if err == nil {
		var rep *report
		rep, err = run(c)
		if err == nil {
			fmt.Fprintln(os.Stdout, rep.summary())
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "karrzimport:", err)
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
}

// checkOutputs refuses a report destination that aliases an input or the plan. The JSON report sits beside the
// markdown one (foo.md -> foo.json), so a plan named foo.json would otherwise be replaced by the report, even in a
// dry run.
func checkOutputs(c *config) error {
	if c.reportPath == "" {
		return nil
	}
	md := canonicalPath(c.reportPath)
	js := canonicalPath(reportJSONPath(c.reportPath))
	if md == js {
		return fmt.Errorf("--report %s: the markdown and JSON report paths are the same file", c.reportPath)
	}
	protected := []string{c.planPath, c.outPath, c.tacticsPath}
	protected = append(protected, c.routeFiles...)
	protected = append(protected, spawnInputFiles(c.spawnsPath, c.mapID)...)
	for _, p := range protected {
		if p == "" {
			continue
		}
		cp := canonicalPath(p)
		if md == cp || js == cp || sameFile(c.reportPath, p) || sameFile(reportJSONPath(c.reportPath), p) {
			return fmt.Errorf("--report %s: its JSON report (%s) would overwrite %s; choose another report path", c.reportPath, reportJSONPath(c.reportPath), p)
		}
	}
	return nil
}

// spawnInputFiles lists every file loadSpawns reads for spec: the TSV itself, or the export folder's files.
func spawnInputFiles(spec string, mapID uint32) []string {
	if spec == "" {
		return nil
	}
	st, err := os.Stat(spec)
	if err != nil {
		return nil
	}
	if !st.IsDir() {
		return []string{spec}
	}
	dir := ""
	switch {
	case hasCreatures(filepath.Join(spec, fmt.Sprintf("map%d", mapID))):
		dir = filepath.Join(spec, fmt.Sprintf("map%d", mapID))
	case hasCreatures(spec):
		dir = spec
	default:
		return nil
	}
	out := make([]string, 0, 7)
	for _, name := range []string{"creatures.tsv", "gameobjects.tsv", "groups.tsv", "movement.tsv", "movement_template.tsv", "entrances.tsv", "portals.tsv"} {
		out = append(out, filepath.Join(dir, name))
	}
	return out
}

// sameFile reports whether two paths name the same file on disk (a hard link or a path spelled another way).
func sameFile(a, b string) bool {
	sa, errA := os.Stat(a)
	sb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(sa, sb)
}

// canonicalPath is the absolute path with symlinks resolved when the file exists.
func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	return abs
}
