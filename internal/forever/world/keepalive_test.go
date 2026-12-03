package world

// The keep-alive of every long-running session, not only the serving daemon's: once the login burst is over the
// realm socket carries no server packet, and the client's own 60 s read deadline (worldconn frames.go) ends the
// reader when none arrives for that long. The ping's pong is that traffic; the core's CMSG_PING handler never
// refreshes its own idle timer, so it is not what keeps the server's session open. A one-shot run's waits (a walk, a
// cast, an act step's wait) sent nothing, so a run that only waited lost its link to the read deadline. Both tests
// fail on the code before the fix: the first counts no ping during a long wait, the second ends at the fake's silent
// socket.

import (
	"context"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// TestLongWaitPingsTheRealmOnSchedule: a wait that spans the keep-alive's turn pings on the real client's schedule
// and still runs for its whole window. The walk's WaitUntil is the run's ordinary long wait; the ping's wake is not
// the wait's end, which a run would read as a failed walk or a finished settle.
func TestLongWaitPingsTheRealmOnSchedule(t *testing.T) {
	old := keepAliveEvery
	keepAliveEvery = 25 * time.Millisecond
	defer func() { keepAliveEvery = old }()
	s, rec, _ := nameTestSession(t)
	start := time.Now()
	if err := s.WaitUntil(context.Background(), start.Add(200*time.Millisecond)); err != nil {
		t.Fatalf("WaitUntil: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < 190*time.Millisecond {
		t.Fatalf("the wait ended after %s, before its own 200 ms window (a ping's wake ended it)", elapsed)
	}
	if n := countCore(rec.cores(), wire.CMSGPing); n < 6 {
		t.Fatalf("%d keep-alive ping(s) in a 200 ms wait at 25 ms each, want at least 6", n)
	}
	if s.realmPingSerial == 0 || s.realmPingSerial < realmPingSerialBase {
		t.Fatalf("the keep-alive used serial %d, not the realm socket's own range", s.realmPingSerial)
	}
}

// TestQueuedEventsDoNotStarveTheKeepAlive: a wait hands back an already queued packet before it looks for a link
// death, so the keep-alive's turn has to be checked before that hand-back as well. A run whose event queue stays
// populated (a busy fight) must still ping the realm socket on schedule, or its realm reader hits the 60 s read
// deadline while the instance socket is busy.
func TestQueuedEventsDoNotStarveTheKeepAlive(t *testing.T) {
	s, rec, _ := nameTestSession(t)
	s.realmPingAt = time.Now().Add(-time.Second) // its turn has passed
	s.events <- event{side: sideInstance}
	if _, err := s.nextCtx(context.Background(), "the queued packet", time.Second); err != nil {
		t.Fatalf("nextCtx: %v", err)
	}
	if n := countCore(rec.cores(), wire.CMSGPing); n != 1 {
		t.Fatalf("%d keep-alive ping(s) while a packet was queued, want 1", n)
	}
}

// TestFirstWaitPingsTheRealmAtOnce: the realm socket has been quiet since the login, so the first pass of a wait
// sends the ping at once instead of waiting a whole interval: at the real 30 s schedule a 60 s read deadline would
// otherwise spend its first 30 s without traffic. The interval is an hour here, so the only ping this test can see
// is that first one.
func TestFirstWaitPingsTheRealmAtOnce(t *testing.T) {
	old := keepAliveEvery
	keepAliveEvery = time.Hour
	defer func() { keepAliveEvery = old }()
	f := newFakeServer(t)
	defer f.close()
	f.wg.Add(1)
	go f.serveRealm()

	opts := Options{
		Address:         f.realmListener.Addr().String(),
		RealmID:         70,
		RealmAddress:    0x46010046,
		RealmJoinTicket: []byte(`{"gameAccount":"000#0","platform":5728622,"type":5730135,"clientArch":7878196}`),
		ClientSecret:    f.keyData[:32],
		JoinSecret:      f.keyData[32:],
		ClientBuild:     70707,
		RealmBuild:      70707,
		Character:       "XXXXXX",
		Settle:          10 * time.Millisecond,
		Deadline:        15 * time.Second,
		BuildAuthKey:    f.buildKey[:],
		Act:             []ActStep{{Verb: "wait", Args: map[string]string{"dur": "1s"}}},
		Logf:            func(string, ...any) {},
	}
	done := make(chan error, 1)
	var report *Report
	go func() {
		var err error
		report, err = Enter(t.Context(), opts)
		done <- err
	}()
	pinged := false
	for deadline := time.Now().Add(3 * time.Second); !pinged && time.Now().Before(deadline); {
		f.mu.Lock()
		for _, w := range f.realmWire {
			if w == fakeCMSGPing {
				pinged = true
				break
			}
		}
		f.mu.Unlock()
		if !pinged {
			time.Sleep(10 * time.Millisecond)
		}
	}
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not end after its 1 s wait")
	}
	if !pinged {
		t.Fatal("the first wait did not ping the realm socket at once")
	}
	if err != nil {
		t.Fatalf("Enter: %v", err)
	}
	if report == nil || report.Pings == 0 {
		t.Fatalf("the report counts no ping: %+v", report)
	}
	f.wait(t)
}

// TestWaitPastASilentRealmKeepsTheLinkAlive: the fake ends the realm socket when no client frame arrives for
// idleKick, so the socket goes silent the way a read deadline does when no server packet comes. The run only waits
// (an act step's wait, the shape of a player run's wait for a cast, a walk or a recovery), so its only traffic is
// the keep-alive.
func TestWaitPastASilentRealmKeepsTheLinkAlive(t *testing.T) {
	old := keepAliveEvery
	keepAliveEvery = 50 * time.Millisecond
	defer func() { keepAliveEvery = old }()
	f := newFakeServer(t)
	f.idleKick = 250 * time.Millisecond
	defer f.close()
	f.wg.Add(1)
	go f.serveRealm()

	opts := Options{
		Address:         f.realmListener.Addr().String(),
		RealmID:         70,
		RealmAddress:    0x46010046,
		RealmJoinTicket: []byte(`{"gameAccount":"000#0","platform":5728622,"type":5730135,"clientArch":7878196}`),
		ClientSecret:    f.keyData[:32],
		JoinSecret:      f.keyData[32:],
		ClientBuild:     70707,
		RealmBuild:      70707,
		Character:       "XXXXXX",
		Settle:          10 * time.Millisecond,
		Deadline:        15 * time.Second,
		BuildAuthKey:    f.buildKey[:],
		Act:             []ActStep{{Verb: "wait", Args: map[string]string{"dur": "1s"}}},
		Logf:            func(string, ...any) {},
	}
	start := time.Now()
	report, err := Enter(t.Context(), opts)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("the run lost its link during a wait that only the keep-alive covered: %v", err)
	}
	if elapsed < 3*f.idleKick {
		t.Fatalf("the run ended after %s: the wait never reached the fake's %s silence, so it proves nothing", elapsed, f.idleKick)
	}
	if report == nil || report.LinkLost {
		t.Fatalf("the report names a lost link: %+v", report)
	}
	if !report.LogoutComplete {
		t.Fatalf("the run did not log out cleanly after the wait: %+v", report)
	}
	if report.Pings == 0 {
		t.Fatal("no keep-alive ping was sent during the wait")
	}
	f.wait(t)
}
