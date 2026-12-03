package world

// The keep-alive of every long-running session, not only the serving daemon's: the core closes the realm socket of
// a session that sends nothing for SocketTimeOutTimeActive (WorldSession::Update) while it is logged into the world,
// and that socket's own read deadline is the same 60 s. A one-shot run's waits (a walk, a cast, an act step's wait)
// sent nothing, so a run that only waited ended with ErrLinkLost after the server's kick. Both tests fail on the code
// before the fix: the first counts no ping during a long wait, the second loses the link to the fake's kick.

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

// TestWaitPastTheServersIdleKickKeepsTheLinkAlive: the fake closes the realm socket when no client frame arrives for
// idleKick, the way WorldSession::Update closes an idle session's realm socket. The run only waits (an act step's
// wait, the shape of a player run's wait for a cast, a walk or a recovery), so its only traffic is the keep-alive.
func TestWaitPastTheServersIdleKickKeepsTheLinkAlive(t *testing.T) {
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
		t.Fatalf("the run ended after %s: the wait never reached the %s idle kick, so it proves nothing", elapsed, f.idleKick)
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
