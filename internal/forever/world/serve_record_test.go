package world

// The serve record (serve --record): the session's own positions, map and the hostiles in view, written through the
// handler-boundary fake so every read happens the way a live serve's does (a call posted to the session goroutine).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/trace"
)

// recordNear is the hostile the record must keep (within ServeRecordYd of the character) and recordFar the one it
// must leave out.
var (
	recordNear = wire.GUID{Low: 0x2100, High: uint64(1) << 58}
	recordFar  = wire.GUID{Low: 0x2101, High: uint64(1) << 58}
)

// newRecordSession is the map session with the character on foot (no mover: its position comes from the world
// model the fake applies) and two hostiles inside the record's reach plus one far outside it.
func newRecordSession(t *testing.T) (*session, *dbFake) {
	t.Helper()
	s, fake := newMapSession(t)
	s.mover = nil
	mapPutUnit(s, recordNear, objects.Info{Entry: 299, FactionTemplate: 29, Health: 30, MaxHealth: 80, Level: 5}, 1010, 2000, 50)
	mapPutUnit(s, recordFar, objects.Info{Entry: 300, FactionTemplate: 29, Health: 100, MaxHealth: 100, Level: 5}, 1300, 2000, 50)
	return s, fake
}

// recordServeState is the serve loop a recorder reads through: the calls it posts run on the session goroutine.
func recordServeState(t *testing.T, s *session) *serveState {
	t.Helper()
	st := &serveState{calls: make(chan *serveCall, 8), done: make(chan struct{})}
	st.session.Store(s)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		for {
			select {
			case c := <-st.calls:
				st.run(c)
			case <-st.done:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(st.done)
		<-loopDone
	})
	return st
}

// TestServeRecordWritesFramesMobsAndMapChange: a session that moves and sees two hostiles in reach writes a header
// with the map at the start, a frame a tick with the character's position and map, only the hostiles within
// ServeRecordYd, their entry in the registry, and a map_change event when the map changes.
func TestServeRecordWritesFramesMobsAndMapChange(t *testing.T) {
	s, _ := newRecordSession(t)
	answerFactions(t, s)
	st := recordServeState(t, s)
	dir := t.TempDir()
	start := time.Unix(1700000000, 0)
	rec, err := newServeRecordRecorderAt(dir, st, start, 10*time.Millisecond, ServeRecordMaxFrames)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.stop()

	// The character walks: the model carries the movement, as an update the session applied would.
	mapPutUnit(s, mapSelf, objects.Info{FactionTemplate: 3}, 1040, 2000, 50)
	if !waitFrames(rec, 2) {
		t.Fatal("no frame a tick was written")
	}
	// One area change: the model resets for the new map and the character is placed there.
	s.world.ResetForMap(390)
	mapPutUnit(s, mapSelf, objects.Info{FactionTemplate: 3}, 500, 600, 50)
	if !waitFrames(rec, 4) {
		t.Fatal("no frame after the map change")
	}
	rec.stop()

	f, err := trace.Read(rec.path())
	if err != nil {
		t.Fatalf("the record: %v", err)
	}
	fi, err := os.Stat(rec.path())
	if err != nil {
		t.Fatalf("the record file: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("the record's mode is %v, want 0600: it holds positions", perm)
	}
	if f.Header.Map != 389 {
		t.Fatalf("header map %d, want the map at the start (389)", f.Header.Map)
	}
	if f.Header.IntervalMS != 10 {
		t.Fatalf("header interval %d ms, want the recorder's 10", f.Header.IntervalMS)
	}
	if len(f.Frames) < 2 {
		t.Fatalf("%d frames, want at least 2", len(f.Frames))
	}
	first := f.Frames[0]
	if first.Self == nil || first.Self.Map != 389 {
		t.Fatalf("first frame self %+v, want map 389", first.Self)
	}
	var near, far bool
	for _, m := range first.Mobs {
		switch m.G {
		case recordNear.String():
			near = true
			if m.HPPct != 37 { // 30 of 80
				t.Fatalf("near mob hp %d%%, want 37", m.HPPct)
			}
		case recordFar.String():
			far = true
		}
	}
	if !near {
		t.Fatalf("the hostile within %v yd is not in the frame: %+v", ServeRecordYd, first.Mobs)
	}
	if far {
		t.Fatalf("the hostile %v yd away is in the frame", 300)
	}
	if info, ok := f.Mobs[recordNear.String()]; !ok || info.Entry != 299 {
		t.Fatalf("the near mob's registry record: %+v (%v), want entry 299", info, ok)
	}
	var changes []trace.Event
	for _, ev := range f.Events {
		if ev.Ev == "map_change" {
			changes = append(changes, ev)
		}
	}
	if len(changes) != 1 {
		t.Fatalf("%d map_change events, want 1: %+v", len(changes), f.Events)
	}
	if from, _ := changes[0].D["from"].(float64); from != 389 {
		t.Fatalf("map_change from %v, want 389", changes[0].D["from"])
	}
	if to, _ := changes[0].D["to"].(float64); to != 390 {
		t.Fatalf("map_change to %v, want 390", changes[0].D["to"])
	}
	var later *trace.Frame
	for i := range f.Frames {
		if f.Frames[i].Self != nil && f.Frames[i].Self.Map == 390 {
			later = &f.Frames[i]
			break
		}
	}
	if later == nil {
		t.Fatal("no frame carries the new map")
	}
}

// TestServeRecordStopsAtTheFrameCap: past ServeRecordMaxFrames the recorder writes nothing more, closes the record
// with an end record and logs one line.
func TestServeRecordStopsAtTheFrameCap(t *testing.T) {
	s, _ := newRecordSession(t)
	answerFactions(t, s)
	st := recordServeState(t, s)
	var lines []string
	st.opts.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	dir := t.TempDir()
	rec, err := newServeRecordRecorderAt(dir, st, time.Unix(1700000000, 0), 5*time.Millisecond, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.stop()

	deadline := time.Now().Add(5 * time.Second)
	for !rec.stoppedByCap() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !rec.stoppedByCap() {
		t.Fatal("the recorder did not stop at its frame cap")
	}
	rec.stop()

	f, err := trace.Read(rec.path())
	if err != nil {
		t.Fatalf("the record: %v", err)
	}
	if len(f.Frames) != 3 {
		t.Fatalf("%d frames, want the cap's 3", len(f.Frames))
	}
	if f.End == nil || f.End.Reason != "frame_cap" {
		t.Fatalf("end record %+v, want reason frame_cap", f.End)
	}
	if len(lines) == 0 || !strings.Contains(strings.Join(lines, "\n"), "record") {
		t.Fatalf("the cap logged no line: %v", lines)
	}
}

// TestCheckRecordDirFollowsSymlinkedAncestors: the writer follows a symlink when it creates the folder, so the
// repository guard resolves the existing part of the path: a new folder beneath a link into a checkout is refused.
func TestCheckRecordDirFollowsSymlinkedAncestors(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	err := CheckRecordDir(filepath.Join(link, "new", "dir"))
	if err == nil || !strings.Contains(err.Error(), "git work tree") {
		t.Fatalf("a record beneath a symlink into a work tree was accepted: %v", err)
	}
	if err := CheckRecordDir(filepath.Join(t.TempDir(), "record")); err != nil {
		t.Fatalf("a record outside a repository was refused: %v", err)
	}
}

// waitFrames waits a short while for the recorder to hold n frames.
func waitFrames(rec *serveRecordRecorder, n int) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rec.framesWritten() >= n {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}
