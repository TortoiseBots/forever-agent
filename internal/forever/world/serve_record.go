package world

// `forever serve --record DIR`: one trace of a serving session, so an open-world session can be drawn offline with
// `forever run-map`. The recorder runs beside the session goroutine and posts each read to it, so every read of the
// session's fields happens on the goroutine that owns them (no new lock, no new lock order: the map_snapshot
// recorder's pattern).
//
// The record holds the character's own positions. It is a private file, like the capture dir: written outside any
// repository and never shared.

import (
	"context"
	"fmt"
	"math"
	"os"
	"sync"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/trace"
)

const (
	// ServeRecordEvery is how often the record samples the session: one frame per second.
	ServeRecordEvery = time.Second
	// ServeRecordYd is how far a hostile must be from the character to be left out of a frame.
	ServeRecordYd = 100.0
	// ServeRecordMaxFrames bounds one record: a day at one frame a second.
	ServeRecordMaxFrames = 86400
	// TraceSourceServeRecord is the header's source word for a serve record.
	TraceSourceServeRecord = "forever_serve_map"
)

// CheckRecordDir refuses a record folder inside a git work tree, like a capture: a record holds the character's
// positions, so it is a private file written outside any repository.
func CheckRecordDir(path string) error { return repoRefusal(path, "record") }

// recordRead is one read of the session the recorder writes as a frame.
type recordRead struct {
	mapID uint32
	self  trace.Self
	mobs  []trace.Mob
	infos []trace.MobInfo
}

// serveRecordRecorder writes a serving session's trace. It is started once per daemon (so a reconnect continues the
// same record), reads the model on its own ticker through the session goroutine, and stops at its frame cap or when
// the daemon stops.
type serveRecordRecorder struct {
	st    *serveState
	w     *trace.Writer
	start time.Time
	every time.Duration
	max   int

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once

	mu      sync.Mutex
	frames  int
	written int
	lastMap uint32
	haveMap bool
	capped  bool
	closed  bool
}

// newServeRecordRecorder starts the recorder with the daemon's own timings.
func newServeRecordRecorder(dir string, st *serveState, start time.Time) (*serveRecordRecorder, error) {
	return newServeRecordRecorderAt(dir, st, start, ServeRecordEvery, ServeRecordMaxFrames)
}

// newServeRecordRecorderAt is newServeRecordRecorder with the interval and cap the tests shorten. The run id is the
// start time stamp, so the record's file name says when the session began.
func newServeRecordRecorderAt(dir string, st *serveState, start time.Time, every time.Duration, max int) (*serveRecordRecorder, error) {
	if every <= 0 {
		every = ServeRecordEvery
	}
	if max <= 0 {
		max = ServeRecordMaxFrames
	}
	runID := "serve-" + start.UTC().Format("20060102T150405Z")
	// A record holds positions and is private: its folder is created for its owner only and the trace file itself
	// is opened 0600.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("record: %w", err)
	}
	w, err := trace.Open(trace.Options{Dir: dir, RunID: runID, FrameEvery: every, Src: trace.Producer, Perm: 0o600})
	if err != nil {
		return nil, fmt.Errorf("record: %w", err)
	}
	r := &serveRecordRecorder{st: st, w: w, start: start, every: every, max: max, done: make(chan struct{})}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	go r.run()
	return r, nil
}

// path is the record's file.
func (r *serveRecordRecorder) path() string { return r.w.Path() }

// framesWritten is how many frames the recorder wrote.
func (r *serveRecordRecorder) framesWritten() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.frames
}

// stoppedByCap reports whether the frame cap ended the record.
func (r *serveRecordRecorder) stoppedByCap() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.capped
}

// run is the recorder's one goroutine: a sample now (the header and the first frame), then one a tick.
func (r *serveRecordRecorder) run() {
	defer close(r.done)
	if !r.sample(time.Now()) {
		return
	}
	t := time.NewTicker(r.every)
	defer t.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.stDone():
			return
		case now := <-t.C:
			if !r.sample(now) {
				return
			}
		}
	}
}

// stDone is the serve state's own end (nil for a recorder built without one, which then ends only with stop).
func (r *serveRecordRecorder) stDone() <-chan struct{} {
	if r.st == nil {
		return nil
	}
	return r.st.done
}

// stop ends the recorder and closes its record with an end row. It is safe to call more than once.
func (r *serveRecordRecorder) stop() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		r.cancel()
		<-r.done
		r.mu.Lock()
		defer r.mu.Unlock()
		r.finishLocked("stopped", false)
	})
}

// sample reads the session and writes the header, a map change or one frame; false ends the recorder.
func (r *serveRecordRecorder) sample(now time.Time) bool {
	read, ok := r.frame(now)
	if !ok {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	if r.frames >= r.max {
		r.finishLocked("frame_cap", true)
		return false
	}
	ms := r.ms(now)
	if !r.haveMap {
		r.w.Header(trace.Header{Source: TraceSourceServeRecord, Mode: "serve", Start: r.start, Map: read.mapID, Caps: []string{}})
		r.haveMap, r.lastMap = true, read.mapID
	} else if read.mapID != r.lastMap {
		r.w.Event(ms, "map_change", map[string]any{"from": r.lastMap, "to": read.mapID})
		r.lastMap = read.mapID
	}
	for _, m := range read.infos {
		r.w.Mob(ms, m)
	}
	if r.w.Frame(trace.Frame{Via: "session", Envelope: trace.Envelope{T: ms}, Self: &read.self, Mobs: read.mobs}) {
		r.written++
	}
	r.frames++
	// A failed write or the writer's own size bound ends the record: nothing more can be persisted, and the log
	// says what happened with the count that really reached the file.
	if err := r.w.Err(); err != nil {
		r.finishLocked("write_error", false)
		return false
	}
	if r.w.Truncated() {
		r.finishLocked("size_cap", false)
		return false
	}
	return true
}

// ms is the time since the record started, in the trace's unit.
func (r *serveRecordRecorder) ms(now time.Time) int64 {
	if now.Before(r.start) {
		return 0
	}
	return now.Sub(r.start).Milliseconds()
}

// finishLocked closes the record: an end row, the log line and the writer. The caller holds the lock.
func (r *serveRecordRecorder) finishLocked(reason string, capped bool) {
	if r.closed {
		return
	}
	r.closed = true
	r.capped = capped
	if r.haveMap {
		r.w.End(trace.End{
			Envelope: trace.Envelope{T: r.ms(time.Now())},
			Reason:   reason,
			Seconds:  time.Since(r.start).Seconds(),
			Ended:    time.Now(),
			Counters: map[string]any{},
		})
	}
	// The end row and the close are writes too: a disk that filled here leaves a record without its closing
	// record, and the log must say so instead of reporting a normal stop.
	err := r.w.Err()
	if cerr := r.w.Close(); err == nil {
		err = cerr
	}
	if r.st == nil {
		return
	}
	if err != nil {
		r.st.opts.logf("record: %d frames written, the record's end failed: %v", r.written, err)
		return
	}
	switch {
	case capped:
		r.st.opts.logf("record: %d frames written, the cap reached; the record closed", r.written)
	case reason == "size_cap":
		r.st.opts.logf("record: %d frames written, the size bound stopped the record", r.written)
	default:
		r.st.opts.logf("record: %d frames written", r.written)
	}
}

// frame asks the session goroutine for what the record writes at now.
func (r *serveRecordRecorder) frame(now time.Time) (recordRead, bool) {
	if r.st == nil {
		return recordRead{}, false
	}
	var out recordRead
	var ok bool
	_, err := r.st.callDead(r.ctx, func(s *session) (any, error) {
		out, ok = s.serveRecordFrame(now)
		return nil, nil
	})
	if err != nil {
		return recordRead{}, false
	}
	return out, ok
}

// serveRecordFrame is what the record writes at one moment: the character's position and map, and the hostiles in
// view within ServeRecordYd (their entry, position, health percent and whether they are dead).
func (s *session) serveRecordFrame(now time.Time) (recordRead, bool) {
	if s.world == nil || !s.selfSeen {
		return recordRead{}, false
	}
	mapID := s.world.MapID()
	self := s.selfOrMover()
	px, py, pz := s.report.Position[0], s.report.Position[1], s.report.Position[2]
	if s.mover != nil {
		px, py, pz, _ = s.mover.Position()
	}
	alive := true
	if o, ok := s.world.Object(self); ok {
		if s.mover == nil {
			px, py, pz = o.Position(now)
		}
		alive = !o.Dead && (o.Info.MaxHealth == 0 || o.Info.Health > 0)
	}
	read := recordRead{
		mapID: mapID,
		self:  trace.Self{X: px, Y: py, Z: pz, Map: mapID, Alive: alive},
	}
	// The hostile filter is the model's faction lookup, asked once per template here (the session caches the DB
	// answers): a template the server cannot name is left out instead of guessed. A unit outside the record's reach
	// never pays the lookup.
	hostile := map[int32]bool{}
	for _, o := range s.world.Units(px, py, pz) {
		if !o.Info.HasUnit || o.GUID == self || o.GUID.Type() == wire.TypePlayer {
			continue
		}
		ux, uy, uz := o.Position(now)
		if math.Hypot(float64(ux-px), float64(uy-py)) > ServeRecordYd {
			continue
		}
		tmpl := o.Info.FactionTemplate
		h, seen := hostile[tmpl]
		if !seen {
			h, _ = s.hostileToSelf(tmpl)
			hostile[tmpl] = h
		}
		if !h {
			continue
		}
		pct := 0
		if o.Info.MaxHealth > 0 {
			pct = int(max(o.Info.Health, 0) * 100 / o.Info.MaxHealth)
		}
		if o.Dead {
			pct = 0
		}
		g := o.GUID.String()
		read.infos = append(read.infos, trace.MobInfo{G: g, Entry: uint32(max(o.Info.Entry, 0))})
		read.mobs = append(read.mobs, trace.Mob{
			G: g, HPPct: pct, X: ux, Y: uy, Z: uz, Combat: o.InCombat,
		})
	}
	return read, true
}
