package main

// forever path-parity: replay a plan's hops on a running ForeverCore server and compare the server's own
// `.mmap path` answer with the offline replay of the same query (Planner.ForeverServerPath). One running
// `forever serve` slot is driven over its own JSON-RPC socket: `.gm on` (the GM guard refuses a non-GM account),
// the party bot of the session's bound commander moved to each hop's start, the GM teleported to the hop's end,
// the bot selected, `.mmap path` sent, and its answer parsed. The server prints the exact endpoints it queried
// with (StartPosition, EndPosition), so the offline query is asked that same hop and never a re-read one.
//
// The tool is a diagnostic: GM lines and the module's own move order are setup, and every hop is reported even
// when the server refuses it. A hop the run does not path (a direct waypoint, a `check_skip`, a `gm_cross`, a
// hop inside the run leader's arrival radius) is recorded as skipped, never queried.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/dungeon"
	"github.com/pjerra/forever-agent/internal/forever/chat"
	"github.com/pjerra/forever-agent/internal/forever/serveclient"
	"github.com/pjerra/forever-agent/internal/navmesh"
	"github.com/pjerra/forever-agent/internal/planexport"
)

const pathParityUsage = "usage: forever-agent forever path-parity --slot DIR --navmesh DIR --out FILE (--plan FILE | --hop 'X,Y,Z>X,Y,Z' [--map N]...) [--parent MAP=PARENT[,..]] [--bot NAME] [--slope-coefficient F] [--arrive YD] [--move-timeout DURATION] [--max-minutes N]"

// The pass's waits; variables so the tests shorten them.
var (
	pathParityOnlineWait     = 60 * time.Second
	pathParityTeleportWait   = 10 * time.Second
	pathParityTeleportSettle = 500 * time.Millisecond
	pathParitySelectWait     = 3 * time.Second
	pathParityPoll           = 200 * time.Millisecond
)

const (
	// pathParityStandYd is how close the GM's status must show it to a teleport's point.
	pathParityStandYd = 2.0
	// pathParityWalkArriveYd is the Forever player-led walker's arrival radius (driver PlayArriveYd, the
	// planexport walk check's walkArriveYd): inside it the run plans no path and the party stays where it was.
	pathParityWalkArriveYd = 2.0
	// pathParityDriftYd bounds how far an endpoint may stand from the plan's point and still be that hop: a live
	// sample farther away (another floor at the same XY, a fall off the point) is recorded as not run, never
	// compared. It is the parity's own Z allowance (the offline replay has no terrain height normalization).
	pathParityDriftYd = 3.0
	// pathParityTeleportAttempts is how often a `.go xyz` is sent: the core drops one that arrives while the
	// previous teleport is settling (Player::TeleportTo returns false in silence).
	pathParityTeleportAttempts = 2
)

// The verdicts of one hop. "pass" and "fail" are the comparison; "skipped" is a hop the run does not path, and
// "not_run" is a hop the live side could not sample (the bot did not arrive, the session refused, the server's
// answer was not the command's).
const (
	pathParityPass    = "pass"
	pathParityFail    = "fail"
	pathParitySkipped = "skipped"
	pathParityNotRun  = "not_run"
)

// pathParityClient is the part of the serve client the pass uses; the tests inject a fake.
type pathParityClient interface {
	Status(ctx context.Context) (serveclient.Status, error)
	Unit(ctx context.Context, guid, name string) (serveclient.Unit, error)
	GM(ctx context.Context, text string) (serveclient.Command, error)
	Commander(ctx context.Context, p serveclient.CommanderParams) (serveclient.CommanderResult, error)
	Target(ctx context.Context, guid serveclient.GUID, name string) (serveclient.Unit, error)
	Bot(ctx context.Context, line string, wait time.Duration) (serveclient.Command, error)
}

// pathParityPlanner is the offline replay; *navmesh.Planner implements it and the tests inject a fake.
type pathParityPlanner interface {
	ForeverServerPath(mapID uint32, from, to navmesh.Vec3, o navmesh.ForeverPathOptions) (navmesh.ServerPath, error)
	Close()
}

var (
	pathParityOpen = func(dir string) (pathParityClient, error) {
		return serveclient.Open(dir)
	}
	pathParityOpenPlanner = func(dir string, parents map[uint32]uint32) pathParityPlanner {
		return navmesh.NewForeverPlanner(dir, parents)
	}
)

// pathParityHopSpec is one hop the pass will sample: the plan's two points and why the run does or does not plan
// a path there.
type pathParityHopSpec struct {
	From, To dungeon.Point
	Leg      int
	Part     string
	Hop      string // path, direct, check_skip, gm_cross, list
	// Skip is non-empty for a hop the run does not path: the record's reason, and the hop is never sampled.
	Skip string
}

// pathParityPlanHops lists a plan's walk hops in the order a player-led Forever run walks them
// (planexport.ForeverWalkPoints), with the run's own exemptions: a point within the run leader's arrival radius
// gets no order, and a direct, check_skip or gm_cross point is not planned. A computed stand the run does not need
// (the line to the pack is shorter than the standoff) is not a hop, exactly as the walk check reads it.
func pathParityPlanHops(p *dungeon.Plan) []pathParityHopSpec {
	cur := p.Entrance
	var out []pathParityHopSpec
	for _, w := range planexport.ForeverWalkPoints(p) {
		at := w.Point
		if w.Computed {
			st, ok := dungeon.DefaultLookPoint(cur, w.Pack)
			if !ok {
				continue
			}
			at = st
		}
		spec := pathParityHopSpec{From: cur, To: at, Leg: w.Leg, Part: w.Part, Hop: "path"}
		switch w.Hop {
		case planexport.WalkDirect:
			spec.Hop, spec.Skip = "direct", "a direct waypoint: the run walks the straight line and plans no path"
		case planexport.WalkSkip:
			spec.Hop, spec.Skip = "check_skip", "the plan marks the hop check_skip"
		case planexport.WalkGM:
			spec.Hop, spec.Skip = "gm_cross", "a gm_cross hop: the party is moved, not walked"
		}
		if spec.Skip == "" && pathParityDist3(cur, at) <= pathParityWalkArriveYd {
			// Inside the walker's arrival radius the run plans no path and the party stays where it was, so the
			// chain does not move (the walk check reads the same rule).
			spec.Skip = fmt.Sprintf("inside the walker's arrival radius (%.0f yd): no path is planned and the party stays", pathParityWalkArriveYd)
			out = append(out, spec)
			continue
		}
		out = append(out, spec)
		// The party stands at the point: a direct line, a check_skip walk and a GM move all end there.
		cur = at
	}
	return out
}

// pathParityListHops reads the explicit --hop list.
func pathParityListHops(values []string) ([]pathParityHopSpec, error) {
	out := make([]pathParityHopSpec, 0, len(values))
	for i, v := range values {
		fromArg, toArg, ok := strings.Cut(v, ">")
		if !ok {
			return nil, fmt.Errorf("--hop %q: want X,Y,Z>X,Y,Z", v)
		}
		from, err := parseXYZ(fromArg)
		if err != nil {
			return nil, fmt.Errorf("--hop %q: from: %w", v, err)
		}
		to, err := parseXYZ(toArg)
		if err != nil {
			return nil, fmt.Errorf("--hop %q: to: %w", v, err)
		}
		out = append(out, pathParityHopSpec{
			From: dungeon.Point{X: from[0], Y: from[1], Z: from[2]},
			To:   dungeon.Point{X: to[0], Y: to[1], Z: to[2]},
			Part: fmt.Sprintf("hop %d", i+1),
			Hop:  "list",
		})
	}
	return out, nil
}

// pathParityVec is a point in the record.
type pathParityVec struct {
	X float32 `json:"x"`
	Y float32 `json:"y"`
	Z float32 `json:"z"`
}

func pathParityVecOf(v navmesh.Vec3) pathParityVec { return pathParityVec{X: v[0], Y: v[1], Z: v[2]} }

func pathParityVecOfPoint(p dungeon.Point) pathParityVec {
	return pathParityVec{X: p.X, Y: p.Y, Z: p.Z}
}

// pathParityPath is one side of a hop's comparison.
type pathParityPath struct {
	Type      uint32        `json:"type"`
	TypeBits  []string      `json:"type_bits"`
	Points    int           `json:"points"`
	ActualEnd pathParityVec `json:"actual_end"`
}

// pathParityServer is the server's answer, with the endpoints it printed.
type pathParityServer struct {
	pathParityPath
	Start    pathParityVec `json:"start"`
	End      pathParityVec `json:"end"`
	Result   bool          `json:"result"`
	Building string        `json:"building"`
}

// pathParityHop is one hop of the record.
type pathParityHop struct {
	Index    int            `json:"index"`
	Leg      int            `json:"leg"`
	Part     string         `json:"part,omitempty"`
	Hop      string         `json:"hop"`
	PlanFrom *pathParityVec `json:"plan_from,omitempty"`
	PlanTo   *pathParityVec `json:"plan_to,omitempty"`
	// StartDriftXY is the server's query start from the plan's `from`, in XY yards; EndDriftXY and EndDriftZ are
	// the same for the asked end. They say how faithfully the live hop sampled the plan's hop.
	StartDriftXY float64           `json:"start_drift_xy_yd,omitempty"`
	StartDriftZ  float64           `json:"start_drift_z_yd,omitempty"`
	EndDriftXY   float64           `json:"end_drift_xy_yd,omitempty"`
	EndDriftZ    float64           `json:"end_drift_z_yd,omitempty"`
	Server       *pathParityServer `json:"server,omitempty"`
	Offline      *pathParityPath   `json:"offline,omitempty"`
	Delta        *pathParityDelta  `json:"delta,omitempty"`
	Verdict      string            `json:"verdict"`
	Reasons      []string          `json:"reasons,omitempty"`
}

// pathParityThresholds is the acceptance of issue #313's live row.
type pathParityThresholds struct {
	TypeBits    string  `json:"type_bits"`
	PointsSlack int     `json:"points_slack"`
	EndXYYd     float64 `json:"end_xy_yd"`
	EndZYd      float64 `json:"end_z_yd"`
}

// pathParitySummary counts the hops and says whether the pass proved the acceptance.
type pathParitySummary struct {
	Hops       int                  `json:"hops"`
	Queried    int                  `json:"queried"`
	Passed     int                  `json:"passed"`
	Failed     int                  `json:"failed"`
	Skipped    int                  `json:"skipped"`
	NotRun     int                  `json:"not_run"`
	Thresholds pathParityThresholds `json:"thresholds"`
	Pass       bool                 `json:"pass"`
}

// pathParityRecord is the file `--out` gets.
type pathParityRecord struct {
	V                int               `json:"v"`
	Map              uint32            `json:"map"`
	Plan             string            `json:"plan,omitempty"`
	SlopeCoefficient float32           `json:"slope_coefficient"`
	SourceBudgets    string            `json:"source_budgets"`
	Hops             []pathParityHop   `json:"hops"`
	Summary          pathParitySummary `json:"summary"`
	Notes            []string          `json:"notes,omitempty"`
}

// pathParityRun is one pass over the hops.
type pathParityRun struct {
	c         pathParityClient
	planner   pathParityPlanner
	mapID     uint32
	botWanted string
	bot       string
	slope     float64
	arrive    float64
	moveBy    time.Duration
	logf      func(string, ...any)
}

// foreverPathParityCmd is the CLI entry point.
func foreverPathParityCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("forever path-parity", flag.ContinueOnError)
	fs.SetOutput(stderr)
	slot := fs.String("slot", "", "serve slot dir of the running GM session to drive")
	navmeshDir := fs.String("navmesh", "", "Forever mmaps folder (MMMM.mmap and MMMM_XX_YY.mmtile files); required")
	out := fs.String("out", "", "parity record file (JSON); required")
	planPath := fs.String("plan", "", "a plan JSON file: its walk hops are sampled")
	var hopList stringList
	fs.Var(&hopList, "hop", "an explicit hop X,Y,Z>X,Y,Z (repeatable; needs --map)")
	theMap := fs.Uint("map", 0, "the map id of the --hop list")
	var parents foreverParents
	fs.Var(&parents, "parent", "the server's parent-map rule, MAP=PARENT (repeatable)")
	bot := fs.String("bot", "", "the party bot to stand at each hop's start (default: the bound card's lead)")
	slope := fs.Float64("slope-coefficient", 0, "the server's Pathfinding.SlopeCoefficient (0 disables the slope cost)")
	arrive := fs.Float64("arrive", 2.0, "how near (XY yd) the bot must stand to a hop's start")
	moveTimeout := fs.Duration("move-timeout", 60*time.Second, "how long one bot move may take")
	maxMinutes := fs.Int("max-minutes", 0, "stop the pass after this many minutes (0: no ceiling)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case fs.NArg() != 0:
		fmt.Fprintln(stderr, pathParityUsage)
		return exitUsage
	case *slot == "" || *navmeshDir == "" || *out == "":
		fmt.Fprintln(stderr, "forever path-parity: --slot, --navmesh and --out are required")
		fmt.Fprintln(stderr, pathParityUsage)
		return exitUsage
	case *planPath == "" && len(hopList) == 0:
		fmt.Fprintln(stderr, "forever path-parity: give --plan or --hop")
		fmt.Fprintln(stderr, pathParityUsage)
		return exitUsage
	case *planPath != "" && len(hopList) > 0:
		fmt.Fprintln(stderr, "forever path-parity: --plan and --hop are exclusive")
		return exitUsage
	case *planPath != "" && set["map"]:
		fmt.Fprintln(stderr, "forever path-parity: --map is the --hop list's map; the plan gives its own")
		return exitUsage
	case len(hopList) > 0 && !set["map"]:
		fmt.Fprintln(stderr, "forever path-parity: --hop needs --map")
		return exitUsage
	case !(*slope >= 0 && *slope <= 10): // also refuses NaN
		fmt.Fprintf(stderr, "forever path-parity: --slope-coefficient %g is outside 0..10\n", *slope)
		return exitUsage
	case *arrive <= 0 || *arrive > 20:
		fmt.Fprintf(stderr, "forever path-parity: --arrive %g is outside 0..20 yd\n", *arrive)
		return exitUsage
	case *moveTimeout <= 0 || *moveTimeout > 10*time.Minute:
		fmt.Fprintln(stderr, "forever path-parity: --move-timeout is 1s to 10m")
		return exitUsage
	case *maxMinutes < 0:
		fmt.Fprintln(stderr, "forever path-parity: --max-minutes must not be negative")
		return exitUsage
	}

	var (
		specs    []pathParityHopSpec
		mapID    uint32
		planName string
	)
	if *planPath != "" {
		p, err := dungeon.Load(*planPath)
		if err != nil {
			fmt.Fprintf(stderr, "forever path-parity: %v\n", err)
			return exitUsage
		}
		mapID, planName = p.Map, p.Name
		specs = pathParityPlanHops(p)
	} else {
		mapID = uint32(*theMap)
		parsed, err := pathParityListHops(hopList)
		if err != nil {
			fmt.Fprintf(stderr, "forever path-parity: %v\n", err)
			return exitUsage
		}
		specs = parsed
	}
	if len(specs) == 0 {
		fmt.Fprintln(stderr, "forever path-parity: the plan has no walk hop to sample")
		return exitUsage
	}

	client, err := pathParityOpen(*slot)
	if err != nil {
		fmt.Fprintf(stderr, "forever path-parity: %v\n", err)
		return exitWorld
	}
	planner := pathParityOpenPlanner(*navmeshDir, parents)
	defer planner.Close()

	if *maxMinutes > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*maxMinutes)*time.Minute)
		defer cancel()
	}
	rec := pathParityRecord{
		V:                1,
		Map:              mapID,
		Plan:             planName,
		SlopeCoefficient: float32(*slope),
		SourceBudgets:    "bot",
		Summary: pathParitySummary{Thresholds: pathParityThresholds{
			TypeBits:    "equal",
			PointsSlack: pathParityPointsSlack,
			EndXYYd:     pathParityEndXYYd,
			EndZYd:      pathParityEndZYd,
		}},
	}
	run := &pathParityRun{c: client, planner: planner, mapID: mapID, botWanted: *bot, slope: *slope, arrive: *arrive, moveBy: *moveTimeout,
		logf: func(format string, a ...any) { fmt.Fprintf(stdout, format+"\n", a...) }}
	fatal := run.run(ctx, specs, &rec)
	ceiling := *maxMinutes > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded)
	if fatal != nil && !ceiling {
		fmt.Fprintf(stderr, "forever path-parity: %v\n", fatal)
		return exitWorld
	}
	if ceiling {
		rec.Notes = append(rec.Notes, fmt.Sprintf("the --max-minutes ceiling of %d min stopped the pass", *maxMinutes))
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "forever path-parity: record: %v\n", err)
		return exitWorld
	}
	if err := os.WriteFile(*out, append(raw, '\n'), 0o644); err != nil {
		fmt.Fprintf(stderr, "forever path-parity: record: %v\n", err)
		return exitWorld
	}
	fmt.Fprintf(stdout, "path-parity: %d hop(s): %d pass, %d fail, %d skipped, %d not run\n", rec.Summary.Hops,
		rec.Summary.Passed, rec.Summary.Failed, rec.Summary.Skipped, rec.Summary.NotRun)
	if rec.Summary.Pass {
		fmt.Fprintln(stdout, "path-parity: PASS")
	} else {
		fmt.Fprintln(stdout, "path-parity: FAIL")
	}
	fmt.Fprintf(stdout, "path-parity: record %s\n", *out)
	if rec.Summary.Pass {
		return exitOK
	}
	return 1
}

// run is the pass: the session's preconditions, then one hop at a time. A nil return means the record holds the
// pass's outcome; an error is a setup refusal (no GM, the wrong map, no bound party), before any hop is sampled.
func (r *pathParityRun) run(ctx context.Context, specs []pathParityHopSpec, rec *pathParityRecord) error {
	if err := r.waitOnline(ctx); err != nil {
		return err
	}
	st, err := r.c.Status(ctx)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	if st.Map != r.mapID {
		return fmt.Errorf("the serve session is on map %d, the plan on map %d: enter the instance first", st.Map, r.mapID)
	}
	if st.Dead || st.Ghost {
		return errors.New("the serve session's character is dead or a ghost")
	}
	if err := r.confirmGM(ctx); err != nil {
		return err
	}
	if err := r.bindBot(ctx); err != nil {
		return err
	}
	for i, spec := range specs {
		hop := pathParityHop{Index: i + 1, Leg: spec.Leg, Part: spec.Part, Hop: spec.Hop,
			PlanFrom: new(pathParityVecOfPoint(spec.From)), PlanTo: new(pathParityVecOfPoint(spec.To))}
		switch {
		case spec.Skip != "":
			hop.Verdict, hop.Reasons = pathParitySkipped, []string{spec.Skip}
			r.logf("path-parity: hop %d %s: skipped (%s)", hop.Index, pathParityHopName(hop), spec.Skip)
			if spec.Hop != "path" && ctx.Err() == nil {
				// A direct line, a check_skip walk and a gm_cross are the run's own live transitions: the bot is
				// placed across them here, or the hops behind the crossing would be sampled from the wrong side.
				if err := r.crossHop(ctx, spec); err != nil {
					why := fmt.Sprintf("the crossing at hop %d could not be placed", hop.Index)
					rec.Notes = append(rec.Notes, why+": "+err.Error())
					hop.Reasons = append(hop.Reasons, why)
					rec.Hops = append(rec.Hops, hop)
					pathParityFillNotRun(rec, specs[i+1:], i+2, why)
					pathParityTally(rec)
					return nil
				}
			}
		case ctx.Err() != nil:
			hop.Verdict, hop.Reasons = pathParityNotRun, []string{"the pass's time ceiling was reached before this hop"}
		default:
			err := r.queryHop(ctx, spec, &hop)
			if err == nil {
				r.logf("path-parity: hop %d %s: %s (type 0x%x/0x%x, %d/%d point(s), end %.1f yd XY, %.1f yd Z)",
					hop.Index, pathParityHopName(hop), hop.Verdict, hop.Server.Type, hop.Offline.Type,
					hop.Server.Points, hop.Offline.Points, hop.Delta.EndXY, hop.Delta.EndZ)
			} else if errors.Is(err, serveclient.ErrDisconnected) || errors.Is(err, serveclient.ErrReconnecting) {
				hop.Verdict, hop.Reasons = pathParityNotRun, []string{err.Error()}
				rec.Notes = append(rec.Notes, "the session was lost at hop "+fmt.Sprint(hop.Index)+": "+err.Error())
				rec.Hops = append(rec.Hops, hop)
				pathParityFillNotRun(rec, specs[i+1:], i+2, "the session was lost before this hop")
				pathParityTally(rec)
				return nil
			} else {
				hop.Verdict, hop.Reasons = pathParityNotRun, []string{err.Error()}
				r.logf("path-parity: hop %d %s: not run (%s)", hop.Index, pathParityHopName(hop), err)
			}
		}
		rec.Hops = append(rec.Hops, hop)
	}
	pathParityTally(rec)
	return nil
}

// crossHop places the bot across a hop the run does not path: a straight `direct` move for a direct waypoint, the
// module's walked move for a check_skip hop, and the summon for a gm_cross. The GM stands at the crossing's end
// first, which is where the next sampled hop starts.
func (r *pathParityRun) crossHop(ctx context.Context, spec pathParityHopSpec) error {
	if err := r.standAt(ctx, spec.To); err != nil {
		return err
	}
	switch spec.Hop {
	case "direct":
		_, err := r.moveBot(ctx, spec.To, true)
		return err
	case "check_skip":
		_, err := r.moveBot(ctx, spec.To, false)
		return err
	case "gm_cross":
		return r.summonBot(ctx, spec.To)
	}
	return nil
}

// pathParityFillNotRun records the hops a stopped pass never reached.
func pathParityFillNotRun(rec *pathParityRecord, rest []pathParityHopSpec, first int, why string) {
	for i, spec := range rest {
		index := first + i
		rec.Hops = append(rec.Hops, pathParityHop{Index: index, Leg: spec.Leg, Part: spec.Part, Hop: spec.Hop,
			PlanFrom: new(pathParityVecOfPoint(spec.From)), PlanTo: new(pathParityVecOfPoint(spec.To)),
			Verdict: pathParityNotRun, Reasons: []string{why}})
	}
}

func pathParityHopName(h pathParityHop) string {
	if h.Part == "" {
		return fmt.Sprintf("leg %d", h.Leg)
	}
	return fmt.Sprintf("leg %d %s", h.Leg, h.Part)
}

// pathParityTally fills the summary from the hops recorded so far.
func pathParityTally(rec *pathParityRecord) {
	s := pathParitySummary{Thresholds: rec.Summary.Thresholds}
	for _, h := range rec.Hops {
		s.Hops++
		switch h.Verdict {
		case pathParityPass:
			s.Queried++
			s.Passed++
		case pathParityFail:
			s.Queried++
			s.Failed++
		case pathParitySkipped:
			s.Skipped++
		case pathParityNotRun:
			s.NotRun++
		}
	}
	s.Pass = s.Queried > 0 && s.Failed == 0 && s.NotRun == 0
	rec.Summary = s
}

// waitOnline waits for the session to be in the world.
func (r *pathParityRun) waitOnline(ctx context.Context) error {
	deadline := time.Now().Add(pathParityOnlineWait)
	for {
		st, err := r.c.Status(ctx)
		if err == nil && st.State == "online" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the session is not in the world after %s (state %q)", pathParityOnlineWait, st.State)
		}
		if err := pathParitySleep(ctx, pathParityPoll); err != nil {
			return err
		}
	}
}

// confirmGM turns GM mode on, which is the pass's first GM line: the daemon's guard probes the account's
// permission first, so a non-GM session is refused here, in the guard's own words, and nothing else is sent.
func (r *pathParityRun) confirmGM(ctx context.Context) error {
	cmd, err := r.c.GM(ctx, ".gm on")
	if err != nil {
		if strings.Contains(err.Error(), "not a GM") {
			return fmt.Errorf("the serve session is not a GM session: %w", err)
		}
		return fmt.Errorf(".gm on: %w", err)
	}
	for _, line := range cmd.Lines {
		if strings.Contains(strings.ToLower(line), "gm mode is on") {
			return nil
		}
	}
	return fmt.Errorf(".gm on: the server did not confirm GM mode (lines %q)", cmd.Lines)
}

// bindBot reads the session's bound commander card and names the bot the hops are sampled with.
func (r *pathParityRun) bindBot(ctx context.Context) error {
	cm, err := r.c.Commander(ctx, serveclient.CommanderParams{Op: "status"})
	if err != nil {
		return fmt.Errorf("the serve session has no readable bound bot party (commander status: %w)", err)
	}
	if len(cm.Cards) == 0 {
		return errors.New("the serve session commands no bot party: bind one first (the module's master/party bind), then run again")
	}
	if len(cm.Cards) > 1 {
		// The module's `.tb cmd` names no lead on the wire: it acts on the caller's own binding, one party. A
		// session that commands more than one lead cannot say which party a move goes to, so a hop's bot could not
		// be placed on its own party.
		return fmt.Errorf("the serve session commands %d bound leads: path-parity needs one bound bot party (the module's cmd move acts on its own binding)", len(cm.Cards))
	}
	want := strings.TrimSpace(r.botWanted)
	if want == "" {
		want = cm.Cards[0].Lead
		if strings.TrimSpace(want) == "" {
			return errors.New("the session's bound card names no lead: --bot names the bot to stand at each hop")
		}
	}
	norm, err := chat.NormaliseName(want)
	if err != nil {
		return fmt.Errorf("--bot: %w", err)
	}
	if !pathParityCardHas(cm.Cards, norm) {
		return errors.New("--bot is not a member of the session's bound bot party")
	}
	r.bot = norm
	return nil
}

// pathParityCardHas reports whether a bound card holds a bot by that normalised name.
func pathParityCardHas(cards []serveclient.CommanderCard, name string) bool {
	for _, c := range cards {
		if strings.EqualFold(c.Lead, name) {
			return true
		}
		for _, m := range c.Members {
			if strings.EqualFold(m.Bot, name) {
				return true
			}
		}
	}
	return false
}

// queryHop samples one hop: the bot moved to its start, the GM to its end, the bot selected, `.mmap path` sent,
// its answer parsed, the offline replay of the printed endpoints run, and the two compared.
func (r *pathParityRun) queryHop(ctx context.Context, spec pathParityHopSpec, hop *pathParityHop) error {
	if err := r.standAt(ctx, spec.From); err != nil {
		return fmt.Errorf("move the GM to the hop start: %w", err)
	}
	bot, err := r.placeBot(ctx, spec.From)
	if err != nil {
		return err
	}
	if err := r.selectBot(ctx, bot); err != nil {
		return err
	}
	if err := r.standAt(ctx, spec.To); err != nil {
		return fmt.Errorf("move the GM to the hop end: %w", err)
	}
	cmd, err := r.c.GM(ctx, ".mmap path")
	if err != nil {
		return fmt.Errorf(".mmap path: %w", err)
	}
	ans, err := parseMmapPathAnswer(cmd.Lines)
	if err != nil {
		return fmt.Errorf("the server's .mmap path answer: %w", err)
	}
	if !strings.EqualFold(ans.Target, r.bot) {
		return errors.New("the server queried another unit than the selected bot: the selection did not stick")
	}
	if ans.Building != "SmoothPath" {
		return fmt.Errorf("the server built a %s, not the smooth path", ans.Building)
	}
	sp, err := r.planner.ForeverServerPath(r.mapID, ans.Start, ans.End, navmesh.ForeverPathOptions{SlopeCoefficient: float32(r.slope)})
	if err != nil {
		return fmt.Errorf("the offline replay: %w", err)
	}
	delta := pathParityCompare(ans, sp)
	reasons := pathParityReasons(delta)
	hop.StartDriftXY = pathParityDist2DVec(ans.Start, spec.From)
	hop.StartDriftZ = math.Abs(float64(ans.Start[2] - spec.From.Z))
	hop.EndDriftXY = pathParityDist2D(ans.End[0], ans.End[1], spec.To.X, spec.To.Y)
	hop.EndDriftZ = math.Abs(float64(ans.End[2] - spec.To.Z))
	hop.Server = &pathParityServer{
		pathParityPath: pathParityPath{Type: ans.Type, TypeBits: navmesh.PathTypeNames(ans.Type), Points: ans.Points,
			ActualEnd: pathParityVecOf(ans.ActualEnd)},
		Start: pathParityVecOf(ans.Start), End: pathParityVecOf(ans.End), Result: ans.Result, Building: ans.Building,
	}
	hop.Offline = &pathParityPath{Type: sp.Type, TypeBits: navmesh.PathTypeNames(sp.Type), Points: len(sp.Points),
		ActualEnd: pathParityVecOf(sp.ActualEnd)}
	hop.Delta = &delta
	// The endpoints must be the plan's hop before the two answers say anything about it: a sample on another
	// floor, or one that fell off its point, is not run, never a pass.
	drift := pathParityDriftReasons(*hop)
	switch {
	case len(drift) > 0:
		hop.Verdict, hop.Reasons = pathParityNotRun, drift
	case len(reasons) > 0:
		hop.Verdict, hop.Reasons = pathParityFail, reasons
	default:
		hop.Verdict, hop.Reasons = pathParityPass, nil
	}
	return nil
}

// pathParityDriftReasons names the endpoints that stand farther than pathParityDriftYd from the plan's points.
func pathParityDriftReasons(h pathParityHop) []string {
	var out []string
	if h.StartDriftXY > pathParityDriftYd+pathParityEpsilon || h.StartDriftZ > pathParityDriftYd+pathParityEpsilon {
		out = append(out, fmt.Sprintf("the server's start stands %.1f yd XY and %.1f yd Z from the plan's point (%.0f yd allowed): another floor?",
			h.StartDriftXY, h.StartDriftZ, pathParityDriftYd))
	}
	if h.EndDriftXY > pathParityDriftYd+pathParityEpsilon || h.EndDriftZ > pathParityDriftYd+pathParityEpsilon {
		out = append(out, fmt.Sprintf("the server's asked end stands %.1f yd XY and %.1f yd Z from the plan's point (%.0f yd allowed): another floor?",
			h.EndDriftXY, h.EndDriftZ, pathParityDriftYd))
	}
	return out
}

// standAt teleports the GM to a point of the session's own map and waits for the status to show the landing. A
// line the serve did not confirm is sent once more after the settle: the core drops a teleport that arrives while
// the previous one is still settling.
func (r *pathParityRun) standAt(ctx context.Context, p dungeon.Point) error {
	line := fmt.Sprintf(".go xyz %s %s %s", foreverNum(p.X), foreverNum(p.Y), foreverNum(p.Z))
	var last error
	for attempt := 1; attempt <= pathParityTeleportAttempts; attempt++ {
		last = r.standOnce(ctx, line, p)
		if last == nil || !strings.Contains(last.Error(), "the teleport is not confirmed") || attempt == pathParityTeleportAttempts {
			return last
		}
		if err := pathParitySleep(ctx, pathParityTeleportSettle); err != nil {
			return last
		}
	}
	return last
}

func (r *pathParityRun) standOnce(ctx context.Context, line string, p dungeon.Point) error {
	if _, err := r.c.GM(ctx, line); err != nil {
		return fmt.Errorf("%s: %w", line, err)
	}
	deadline := time.Now().Add(pathParityTeleportWait)
	for {
		st, err := r.c.Status(ctx)
		if err != nil {
			return fmt.Errorf("status after %s: %w", line, err)
		}
		if st.Map == r.mapID && pathParityDist2D(st.X, st.Y, p.X, p.Y) <= pathParityStandYd && !st.Falling {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the teleport is not confirmed: %s did not land within %s (the status is at %.1f %.1f on map %d)",
				line, pathParityTeleportWait, st.X, st.Y, st.Map)
		}
		if err := pathParitySleep(ctx, pathParityPoll); err != nil {
			return err
		}
	}
}

// placeBot puts the session's bot at a point with the module's own walked move order.
func (r *pathParityRun) placeBot(ctx context.Context, p dungeon.Point) (serveclient.Unit, error) {
	return r.moveBot(ctx, p, false)
}

// moveBot moves the bot to a point with the module's own party order: a walked move, or the straight `direct`
// line the plan's direct waypoints use. It returns the unit it read there.
func (r *pathParityRun) moveBot(ctx context.Context, p dungeon.Point, direct bool) (serveclient.Unit, error) {
	if u, ok, err := r.botAt(ctx, p); err != nil {
		return serveclient.Unit{}, err
	} else if u.Dead {
		return serveclient.Unit{}, errors.New("the bot is dead: a dead unit has no path query")
	} else if ok {
		return u, nil
	}
	args := []string{foreverNum(p.X), foreverNum(p.Y), foreverNum(p.Z)}
	if direct {
		args = append(args, "direct")
	}
	if _, err := r.c.Commander(ctx, serveclient.CommanderParams{Op: "cmd", Verb: "move", Args: args}); err != nil {
		return serveclient.Unit{}, fmt.Errorf("the bot could not be moved to the point: %w", err)
	}
	return r.waitBotAt(ctx, p)
}

// summonBot brings the bot to the GM's position with the module's own summon (the gm_cross transition: the
// commander stands at the point and summons the bot there).
func (r *pathParityRun) summonBot(ctx context.Context, p dungeon.Point) error {
	cmd, err := r.c.Bot(ctx, ".bot summon "+r.bot, 0)
	if err != nil {
		return fmt.Errorf("the summon line: %w", err)
	}
	for _, line := range cmd.Lines {
		low := strings.ToLower(line)
		if strings.Contains(low, "can't be summoned") || strings.Contains(low, "no bot") {
			// The module's line names the bot; the record keeps the refusal, never the name.
			return errors.New("the module refused the summon")
		}
	}
	if _, err := r.waitBotAt(ctx, p); err != nil {
		return err
	}
	return nil
}

// waitBotAt waits for the bot to stand steady at a point, on its floor: within --arrive in XY and within
// pathParityDriftYd in Z (a bot on another floor at the same XY is not there).
func (r *pathParityRun) waitBotAt(ctx context.Context, p dungeon.Point) (serveclient.Unit, error) {
	deadline := time.Now().Add(r.moveBy)
	var last *serveclient.Unit
	for {
		u, err := r.c.Unit(ctx, "", r.bot)
		if err == nil {
			if u.Dead {
				return serveclient.Unit{}, errors.New("the bot is dead: a dead unit has no path query")
			}
			if pathParityBotAt(u, p, r.arrive) {
				if last != nil && pathParityDist2D(last.X, last.Y, u.X, u.Y) <= 0.2 && math.Abs(float64(last.Z-u.Z)) <= 0.05 {
					return u, nil
				}
			}
			last = &u
		}
		if time.Now().After(deadline) {
			if last != nil {
				return serveclient.Unit{}, fmt.Errorf("the bot stopped %.1f yd from the point in XY and %.1f yd in Z after %s (within %.1f yd XY and %.0f yd Z wanted)",
					pathParityDist2D(last.X, last.Y, p.X, p.Y), math.Abs(float64(last.Z-p.Z)), r.moveBy, r.arrive, pathParityDriftYd)
			}
			return serveclient.Unit{}, fmt.Errorf("the bot did not come into view at the point within %s", r.moveBy)
		}
		if err := pathParitySleep(ctx, pathParityPoll); err != nil {
			return serveclient.Unit{}, err
		}
	}
}

// botAt reads the bot once and says whether it stands steady at the point, on its floor.
func (r *pathParityRun) botAt(ctx context.Context, p dungeon.Point) (serveclient.Unit, bool, error) {
	u, err := r.c.Unit(ctx, "", r.bot)
	if err != nil {
		return serveclient.Unit{}, false, nil // not in view yet: nothing to say
	}
	if !pathParityBotAt(u, p, r.arrive) {
		return u, false, nil
	}
	if err := pathParitySleep(ctx, pathParityPoll); err != nil {
		return serveclient.Unit{}, false, err
	}
	again, err := r.c.Unit(ctx, "", r.bot)
	if err != nil || !pathParityBotAt(again, p, r.arrive) ||
		pathParityDist2D(again.X, again.Y, u.X, u.Y) > 0.2 || math.Abs(float64(again.Z-u.Z)) > 0.05 {
		return serveclient.Unit{}, false, nil
	}
	return again, true, nil
}

// pathParityBotAt says the bot stands at the point in XY and on its floor.
func pathParityBotAt(u serveclient.Unit, p dungeon.Point, arrive float64) bool {
	return pathParityDist2D(u.X, u.Y, p.X, p.Y) <= arrive && math.Abs(float64(u.Z-p.Z)) <= pathParityDriftYd
}

// selectBot selects the bot and waits for the server's own echo of the selection (the character's target field),
// so the `.mmap path` line behind it cannot act on the unit the server had before.
func (r *pathParityRun) selectBot(ctx context.Context, bot serveclient.Unit) error {
	st, err := r.c.Status(ctx)
	if err != nil {
		return fmt.Errorf("status before the selection: %w", err)
	}
	if _, err := r.c.Target(ctx, bot.GUID, bot.Name); err != nil {
		return fmt.Errorf("select the bot: %w", err)
	}
	deadline := time.Now().Add(pathParitySelectWait)
	for {
		u, err := r.c.Unit(ctx, string(st.GUID), "")
		if err == nil && strings.EqualFold(string(u.Target), string(bot.GUID)) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the selection did not confirm within %s", pathParitySelectWait)
		}
		if err := pathParitySleep(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}

// pathParitySleep waits, or ends early with the context's error.
func pathParitySleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func pathParityDist2D(ax, ay, bx, by float32) float64 {
	return math.Hypot(float64(ax-bx), float64(ay-by))
}

func pathParityDist2DVec(v navmesh.Vec3, p dungeon.Point) float64 {
	return pathParityDist2D(v[0], v[1], p.X, p.Y)
}

func pathParityDist3(a, b dungeon.Point) float64 {
	dx := float64(a.X - b.X)
	dy := float64(a.Y - b.Y)
	dz := float64(a.Z - b.Z)
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}
