package world

// What a serving session does between calls: it keeps the realm socket alive and learns the names of the players
// that come into view. Both are things a real client does without being asked, and a daemon that sits idle for
// minutes needs both.

import (
	"time"

	"github.com/pjerra/forever-agent/internal/forever/driver"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// keepAliveEvery is how often a session pings the realm socket. Once the login burst is over the server sends
// nothing more on that socket (its time syncs go on the instance socket), and every read of the realm socket is
// armed with a 60 s deadline (worldconn frames.go, defaultIOTimeout): a read that gets no packet for 60 s fails,
// and the reader marks the link dead ("reading a frame header: i/o timeout"). The ping's own value is the answer it
// draws: the core's CMSG_PING handler (WorldSocket::HandlePing) never refreshes the session's idle timer, so a ping
// is not what stops the SocketTimeOutTimeActive kick (the instance socket's time sync answer, sent every ~10 s, does
// that); the SMSG_PONG is what puts a packet back on our realm socket inside the read deadline. The real client
// pings every 30 s, and the core drops a socket that pings faster than every 27 s (WorldSocket::HandlePing), so
// this is the real schedule and no faster. Every long-running session sends it, not only the serving daemon: a
// run's waits call it from nextExceptCtx. It is a variable so a test can shorten it.
var keepAliveEvery = 30 * time.Second

// keepAlivePing sends the realm socket's ping when its turn has come; the pong it draws is the traffic that keeps
// the socket's read inside its deadline. A failed send is not handled here: a dead link is seen by the loop on its
// next pass. The first wait pings at once: the socket has been quiet since the login, so waiting one interval for
// the first ping would spend half of the read deadline first. A session with only the tests' fake transport (no
// socket, so no deadline) keeps the old schedule of one interval, so handler tests send no ping of their own.
func (s *session) keepAlivePing() {
	now := time.Now()
	if s.realmPingAt.IsZero() {
		if s.realm == nil && s.fightSender == nil {
			return
		}
		if s.realm == nil {
			s.realmPingAt = now.Add(keepAliveEvery)
			return
		}
	} else if now.Before(s.realmPingAt) {
		return
	}
	s.realmPingAt = now.Add(keepAliveEvery)
	// The realm socket's ping has its own serials, in the upper half of the number space, so its pong is never taken
	// for the instance socket's (whose serial and send time drive the latency).
	if s.realmPingSerial == 0 {
		s.realmPingSerial = realmPingSerialBase
	}
	s.realmPingSerial++
	if err := s.sendOn(sideRealm, wire.CMSGPing, BuildPing(s.realmPingSerial, uint32(s.report.Latency.Milliseconds()))); err != nil {
		return
	}
	s.report.Pings++
}

// realmPingSerialBase is where the realm socket's ping serials start (the instance socket's count up from 1).
const realmPingSerialBase uint32 = 1 << 31

// serveAskNames asks the server for the names of the players in view that this client does not have, once per
// backoff and never waiting for the answer (the packet handler applies it). The login asks once for everyone then in
// view; without this a player who arrives later keeps an empty name, so a follow cannot find its leader.
func (s *session) serveAskNames() {
	s.askVisibleNames(driver.Vec3{s.MoverX(), s.MoverY(), s.MoverZ()})
}

// serveIdleTick is the serve loop's work between calls. The loop passes here every 50 ms, so the scan for unnamed
// players runs on a timer (dungeonNameAskGap, the least time between two queries anyway), not on every pass; a
// lookup that misses a name asks at once (serveAskNames) without waiting for it.
func (s *session) serveIdleTick() {
	s.keepAlivePing()
	now := s.Now()
	if !now.Before(s.cooldownScanAt) {
		s.cooldownScanAt = now.Add(time.Second)
		s.expireCooldowns(now)
	}
	if now.Before(s.nameScanAt) {
		return
	}
	s.nameScanAt = now.Add(dungeonNameAskGap)
	s.serveAskNames()
}
