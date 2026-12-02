package live

// issue347_fix7_test.go: PR #347 round 7, the bench round 6c test4 failure.
//
// Every trial of the sweep ended INVALID with "the gear check could not run:
// undid 18-19 of 20 player gear moves": the last player-gear undo steps (the
// unequip/removeitem of the kit pieces on the player, and the `.tb gear
// <character> show` reads) answered "cancelled: the call was aborted and the
// connection is closed". The teardown spent its one budget (or the session
// that answers those calls was already gone) and then read the aborted calls
// as failed attempts, so the kit stayed on the player.
//
// These tests model the slot client: an aborted call carries the same line the
// client prints and reaches no decision. A cancelled call must never count as
// an attempt at a move (it is retried on a fresh bounded teardown context),
// the player's record must be settled before the hire work that can outlive
// the session, and a session that answers nothing must end the trial INVALID
// with "teardown connection lost" and stop the sweep.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// abortedCallError is the serve client's line for a call that ended before a
// reply because its context was cancelled or the connection was closed
// (slot client). The outcome of such a call is unknown: it is no answer at all.
type abortedCallError struct{}

func (abortedCallError) Error() string {
	return "cancelled: the call was aborted and the connection is closed"
}

func (abortedCallError) Unwrap() error { return context.Canceled }

// closingSession is the slot's connection as the gear record sees it: it can
// answer aborted calls for a bounded number of sends, close for good on a
// named RPC read, or refuse the item sends the whole time.
type closingSession struct {
	mu sync.Mutex
	// abortLeft is how many calls still answer aborted before the connection
	// answers again (a session that came back).
	abortLeft int
	// closed makes every call answer aborted (the session is gone).
	closed bool
	// tripAfterRemoveitems trips abortLeft once that many `.tb removeitem`
	// sends have gone out: the point the live teardown's budget ran out.
	tripAfterRemoveitems int
	// closeOnMethod closes the session for good on that RPC method (the hire
	// teardown's own first read).
	closeOnMethod string
	// abortRemoveitem answers every item removal aborted (a dead session the
	// gear read still serves, so the bounded retry is what is tested).
	abortRemoveitem bool
	// closeOnRemoveitem closes the session for good on the first item removal
	// send: the move may have reached the server and the read after it cannot.
	closeOnRemoveitem bool
	// gone, when set, is the answer of every call: the client's own end of
	// the session (a typed disconnect), never a transport abort.
	gone error

	removeitems int
	aborts      int
}

// bot answers a `.tb` line: nil means send it.
func (c *closingSession) bot(line string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	isRemove := strings.HasPrefix(line, ".tb removeitem")
	if isRemove {
		c.removeitems++
		if c.tripAfterRemoveitems > 0 && c.removeitems == c.tripAfterRemoveitems {
			// The point the live teardown's spent budget aborted the record's
			// next call: the follow-up read of the move that was just sent
			// reaches no decision, and the session answers again after it.
			c.abortLeft = 1
		}
		if c.closeOnRemoveitem && c.removeitems == 1 {
			c.closed = true
		}
	}
	if c.gone != nil {
		c.aborts++
		return c.gone
	}
	if c.closed || (c.abortRemoveitem && isRemove) {
		c.aborts++
		return abortedCallError{}
	}
	if c.abortLeft > 0 {
		c.abortLeft--
		c.aborts++
		return abortedCallError{}
	}
	return nil
}

// rpc answers a serve RPC: nil means send it.
func (c *closingSession) rpc(method string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gone != nil {
		c.aborts++
		return c.gone
	}
	if c.closed {
		c.aborts++
		return abortedCallError{}
	}
	if c.closeOnMethod != "" && method == c.closeOnMethod {
		c.closed = true
		c.aborts++
		return abortedCallError{}
	}
	if c.abortLeft > 0 {
		c.abortLeft--
		c.aborts++
		return abortedCallError{}
	}
	return nil
}

// sessionRPC is the serve surface over a closing session.
type sessionRPC struct {
	s     *closingSession
	inner RPC
}

func (r sessionRPC) Call(ctx context.Context, method string, params, out any, timeout time.Duration) error {
	if err := r.s.rpc(method); err != nil {
		return err
	}
	return r.inner.Call(ctx, method, params, out, timeout)
}

// abortingSession wires the session into the world's `.tb` runner and the
// repeat's serve client: every read and every move of the gear record goes
// through it.
func abortingSession(gw *playerGearWorld, s *LiveSetup, rep *Repeat, sess *closingSession) {
	innerBot := gw.sf.runner.bot
	gw.sf.runner.bot = func(ctx context.Context, line string, waitMS, maxLines int) (BotResult, error) {
		if err := sess.bot(line); err != nil {
			return BotResult{}, err
		}
		return innerBot(ctx, line, waitMS, maxLines)
	}
	cl := NewClient(sessionRPC{s: sess, inner: gw.f.rpc()})
	s.Client = cl
	rep.Client = cl
}

// kitMovesRecord is a player gear record of n "given" kit copies, each in the
// bags by its own instance, with the pre-trial snapshot set to the character's
// current worn gear (nothing here): the undo removes every copy and the proof
// then runs and clears the snapshot.
func kitMovesRecord(t *testing.T, gw *playerGearWorld, s *LiveSetup, rep *Repeat, n int) (string, *playerGearState) {
	t.Helper()
	path := s.PlayerGearPath
	rep.PlayerGearPath = path
	rep.Player = gw.sfPlayer()
	st := playerGearState{Server: "test2", Player: gw.sfPlayer(), SnapshotSet: true,
		Snapshot: map[string]playerGearPiece{}}
	for i := 0; i < n; i++ {
		entry := int32(9000 + i)
		guid := gw.putBag(entry, 1)
		st.Moves = append(st.Moves, playerGearMove{Slot: i, Entry: int64(entry), GUID: guid, Kind: "given", Units: 1})
	}
	if err := st.save(path); err != nil {
		t.Fatalf("save the gear record: %v", err)
	}
	return path, &st
}

// The live case: the undo sends of the last moves are cancelled while the
// record is being settled. A cancelled call reached no decision, so it is no
// attempt at the move: the same move is retried on a fresh bounded teardown
// context, all 20 moves are undone and the proof runs.
func TestPlayerGearUndoRetriesAnAbortedCall(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	path, st := kitMovesRecord(t, gw, s, rep, 20)
	// The 18th move's own verification read is the call the spent budget
	// aborted; the connection then answers again (a live session the retry
	// reaches).
	sess := &closingSession{tripAfterRemoveitems: 18}
	abortingSession(gw, s, rep, sess)
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, diff := recoverPlayerGear(context.Background(), io, path, st)
	if !ok || diff != "" {
		t.Fatalf("every move must be undone after an aborted call (aborts=%d): %q ok=%v diff=%q", sess.aborts, ev, ok, diff)
	}
	if strings.Contains(ev, "undid 1") || !strings.Contains(ev, "undid 20 of 20") {
		t.Fatalf("the record must be settled move by move: %q", ev)
	}
	if strings.Contains(strings.ToLower(ev), "connection is closed") {
		t.Fatalf("an aborted call must not become the restore's result: %q", ev)
	}
	if len(st.Moves) != 0 {
		t.Fatalf("no move may stay on the record: %+v", st.Moves)
	}
	if st.SnapshotSet {
		t.Fatal("the proof must run and clear the settled snapshot")
	}
	rec, err := loadPlayerGear(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Moves) != 0 || rec.SnapshotSet {
		t.Fatalf("the settled record must be on disk: %+v", rec)
	}
	for i := range 20 {
		if got := gw.bagUnits(int32(9000 + i)); got != 0 {
			t.Fatalf("the kit copy of item %d must be gone, bags hold %d", 9000+i, got)
		}
	}
	if retries := rep.Ledger.OfKind("player_gear_retry"); len(retries) == 0 {
		t.Fatal("the retried send must be on the ledger")
	}
}

// The connection is really gone: the item sends answer aborted every time. The
// move is retried a bounded number of times, never marked as attempted, and
// the restore then says the teardown lost the connection, which makes the
// trial INVALID with that reason and stops the sweep.
func TestPlayerGearUndoLostSessionStopsTheSweep(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	path, st := kitMovesRecord(t, gw, s, rep, 20)
	sess := &closingSession{abortRemoveitem: true}
	abortingSession(gw, s, rep, sess)
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, diff := recoverPlayerGear(context.Background(), io, path, st)
	if ok || diff != "" {
		t.Fatalf("a dead session must not report the record settled: %q ok=%v diff=%q", ev, ok, diff)
	}
	if !strings.Contains(ev, "teardown connection lost") {
		t.Fatalf("the lost session must be named: %q", ev)
	}
	if len(st.Moves) != 20 {
		t.Fatalf("an undone copy would leave the record; none may be undone here: %d", len(st.Moves))
	}
	if sess.removeitems != undoAttempts {
		t.Fatalf("the dead session must be retried a bounded %d times, sent %d", undoAttempts, sess.removeitems)
	}
	// The trial teardown turns that evidence into INVALID + a gear failure, so
	// the next trial of the character never starts on the kit.
	r := &Runner{Client: rep.Client, Ledger: rep.Ledger, Server: "test2",
		TeardownPoll: time.Millisecond, TeardownTimeout: 2 * time.Second, LogoutWait: 5 * time.Millisecond}
	r.tbRunner = gw.sf.runner
	problems, blocked := r.trialTeardownWith(context.Background(), rep, "t")
	joined := strings.Join(problems, "; ")
	if !strings.Contains(joined, "teardown connection lost") {
		t.Fatalf("the trial must report the lost teardown connection: %v", problems)
	}
	if _, named := blocked["Atank"]; !named {
		t.Fatalf("the player must be blocked for its next trial: %v", blocked)
	}
	if _, gearFailed := r.gearScoreReason(); !gearFailed {
		t.Fatal("a lost teardown connection must stop the sweep like a gear failure")
	}
	if err := r.teardownUnproven("t", nil, problems, blocked); err == nil {
		t.Fatal("the trial must not return a clean result after a lost connection")
	} else if td, ok := err.(*TeardownUnproven); !ok || !td.Gear {
		t.Fatalf("the sweep stops on the gear failure, got %T %v", err, err)
	}
}

// The order: the bench's own session answers the last player-gear undo steps.
// When the hire teardown's first read already loses the connection, the
// player's record must still be settled (it runs first), and the hire work
// that could not run is reported on its own character.
func TestPlayerGearRestoreRunsBeforeTheHireTeardown(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	path, _ := kitMovesRecord(t, gw, s, rep, 20)
	rep.Guids.Bot = gHire
	rep.BotName = "Bheal"
	proveHireSessions(t, gw.sf, rep, "test2", "Atank", "Bheal")
	sess := &closingSession{closeOnMethod: "party"}
	abortingSession(gw, s, rep, sess)
	r := &Runner{Client: rep.Client, Ledger: rep.Ledger, Server: "test2", Account: "slot-acct",
		TeardownPoll: time.Millisecond, TeardownTimeout: 2 * time.Second, LogoutWait: 5 * time.Millisecond}
	r.tbRunner = gw.sf.runner
	problems, _ := r.trialTeardownWith(context.Background(), rep, "t")
	rec, err := loadPlayerGear(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Moves) != 0 || rec.SnapshotSet {
		t.Fatalf("the player's record must be settled before the hire work dies: %+v (%v)", rec, problems)
	}
	for i := range 20 {
		if got := gw.bagUnits(int32(9000 + i)); got != 0 {
			t.Fatalf("the kit copy of item %d must be gone, bags hold %d", 9000+i, got)
		}
	}
	for _, p := range problems {
		if strings.Contains(p, "player gear") {
			t.Fatalf("the player's gear was settled first and must not be reported: %v", problems)
		}
	}
	found := false
	for _, p := range problems {
		if strings.Contains(p, "Bheal") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the hire work that lost the session must be reported: %v", problems)
	}
}

// The move's call is aborted and the worn read after it fails too: the server
// may already hold the move, so replaying it on the pre-abort state could push
// a piece from a position the server no longer holds. The move is sent once,
// the session is reported lost and the record stays for a later run.
func TestPlayerGearUndoDoesNotReplayAMoveWithoutALiveRead(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	path, st := kitMovesRecord(t, gw, s, rep, 20)
	sess := &closingSession{closeOnRemoveitem: true}
	abortingSession(gw, s, rep, sess)
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, diff := recoverPlayerGear(context.Background(), io, path, st)
	if ok || diff != "" {
		t.Fatalf("a move without a live read must not be reported settled: %q ok=%v diff=%q", ev, ok, diff)
	}
	if !strings.Contains(ev, "teardown connection lost") {
		t.Fatalf("the lost session must be named: %q", ev)
	}
	if sess.removeitems != 1 {
		t.Fatalf("the ambiguous move must not be replayed on the old state (sent %d times)", sess.removeitems)
	}
	rec, err := loadPlayerGear(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Moves) != 20 {
		t.Fatalf("the unsettled move must stay on the record: %d", len(rec.Moves))
	}
	if len(rep.Ledger.OfKind("player_gear_retry")) != 0 {
		t.Fatal("a move without a live read is no retry")
	}
}

// The session answers its own end (the client's typed -32002 disconnect)
// instead of a transport abort. That is the same lost connection: the read
// proves nothing, the restore says so, and the trial teardown must invalidate
// the trial and stop the sweep on the gear failure, not continue to the next
// trial on a character that still wears the kit.
func TestPlayerGearUndoDisconnectAnswerStopsTheSweep(t *testing.T) {
	gw := newPlayerGearWorld(t)
	s, rep := gearSetup(gw)
	path, st := kitMovesRecord(t, gw, s, rep, 20)
	sess := &closingSession{gone: errDisconnected(errors.New("rpc error -32002: session ended"))}
	abortingSession(gw, s, rep, sess)
	io := s.playerGearIOOf(rep, "Atank")
	ev, ok, diff := recoverPlayerGear(context.Background(), io, path, st)
	if ok || diff != "" {
		t.Fatalf("a session that ended must not report the record settled: %q ok=%v diff=%q", ev, ok, diff)
	}
	if !strings.Contains(ev, "teardown connection lost") || !strings.Contains(ev, "session ended") {
		t.Fatalf("the ended session must be named with its own answer: %q", ev)
	}
	if len(st.Moves) != 20 {
		t.Fatalf("nothing may be undone on a dead session: %d", len(st.Moves))
	}
	r := &Runner{Client: rep.Client, Ledger: rep.Ledger, Server: "test2",
		TeardownPoll: time.Millisecond, TeardownTimeout: 2 * time.Second, LogoutWait: 5 * time.Millisecond}
	r.tbRunner = gw.sf.runner
	problems, blocked := r.trialTeardownWith(context.Background(), rep, "t")
	joined := strings.Join(problems, "; ")
	if !strings.Contains(joined, "teardown connection lost") {
		t.Fatalf("the trial must report the lost teardown connection: %v", problems)
	}
	if _, named := blocked["Atank"]; !named {
		t.Fatalf("the player must be blocked for its next trial: %v", blocked)
	}
	if _, gearFailed := r.gearScoreReason(); !gearFailed {
		t.Fatal("a disconnect answer must stop the sweep like a gear failure")
	}
	err := r.teardownUnproven("t", nil, problems, blocked)
	td, isTD := err.(*TeardownUnproven)
	if !isTD || !td.Gear {
		t.Fatalf("the sweep stops on the gear failure, got %T %v", err, err)
	}
}
