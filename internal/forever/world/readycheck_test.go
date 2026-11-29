package world

// #288: the leader's ready-check start and the answers in the event stream. The packets go through handleParty, the
// same dispatch the socket's frames take, and the rows are read from the session's event log.

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/forever/party"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/forever/worldconn"
)

var (
	readyTestParty     = wire.GUID{Low: 0x1122, High: 0x0800000000000000}
	readyTestInitiator = wire.GUID{Low: 0x3344, High: 0x0100000000000000}
)

func readyStartedPayload() []byte { return readyStartedPayloadAt(0) }

// readyStartedPayloadAt is the same start for a group whose roster carried the given party index
// (Group::StartReadyCheck writes GetGroupCategory(), Group.cpp:1488-1493).
func readyStartedPayloadAt(index byte) []byte {
	return []byte{
		index,                        // the party index
		0x03, 0x80, 0x22, 0x11, 0x08, // the party GUID
		0x03, 0x80, 0x44, 0x33, 0x01, // the initiator
		0x50, 0x46, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // 18,000 ms
	}
}

func readyResponsePayload(ready bool) []byte {
	// The two packed GUIDs this test uses are the fixed five-byte forms from party's packet tests.
	p := []byte{
		0x03, 0x80, 0x22, 0x11, 0x08, // the party GUID
		0x03, 0x80, 0x44, 0x33, 0x01, // the answering player
		0x00, // not ready
	}
	if ready {
		p[len(p)-1] = 0x80
	}
	return p
}

// TestReadyCheckPacketsReachTheEventStream feeds the start, one ready answer and the finish through handleParty and
// checks the three party rows and the model's state.
func TestReadyCheckPacketsReachTheEventStream(t *testing.T) {
	s := newSession(Options{Logf: func(string, ...any) {}}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	s.initChat()
	s.party.SelfGUID = readyTestInitiator

	for _, p := range []worldconn.Packet{
		{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()},
		{Core: wire.SMSGReadyCheckResponse, Payload: readyResponsePayload(true)},
		{Core: wire.SMSGReadyCheckCompleted, Payload: []byte{0x00, 0x03, 0x80, 0x22, 0x11, 0x08}},
	} {
		if err := s.handleParty(p); err != nil {
			t.Fatalf("%s: %v", wire.ServerName(p.Core), err)
		}
	}

	rows, _, _, _ := s.EventLog().Since(0, 10)
	if len(rows) != 3 {
		t.Fatalf("%d event rows, want 3", len(rows))
	}
	for i, want := range []string{"ready_check_started", "ready_check_response", "ready_check_completed"} {
		if rows[i].Kind != events.KindParty {
			t.Errorf("row %d kind %q, want %q", i, rows[i].Kind, events.KindParty)
		}
		if got := rows[i].Data["state"]; got != want {
			t.Errorf("row %d state %v, want %q", i, got, want)
		}
	}
	if got := rows[0].Data["duration_ms"]; got != int64(18000) {
		t.Errorf("started duration_ms %v, want 18000", got)
	}
	if rows[0].SourceGUID != eventGUID(readyTestInitiator) {
		t.Errorf("started source %q, want the initiator", rows[0].SourceGUID)
	}
	if got := rows[1].Data["ready"]; got != true {
		t.Errorf("response ready %v, want true", got)
	}
	if rows[1].SourceGUID != eventGUID(readyTestInitiator) {
		t.Errorf("response source %q, want the answering player", rows[1].SourceGUID)
	}
	if got := rows[2].Data["ready"]; got != 1 || rows[2].Data["not_ready"] != 0 {
		t.Errorf("completed answers %v ready %v, want 1/0", rows[2].Data["ready"], rows[2].Data["not_ready"])
	}

	rc := s.party.ReadyCheck
	if rc == nil || rc.Active || !rc.Complete || rc.Duration != 18*time.Second {
		t.Fatalf("model ready check %+v", rc)
	}
}

// TestReadyCheckFinishBeforeTheStart: the core broadcasts a one-member check's finish before the started packet
// (Group.cpp:1484-1493). The command's own request ties the finish to the start it asked for, so the rows keep
// their order and the returned check ends as finished.
func TestReadyCheckFinishBeforeTheStart(t *testing.T) {
	s := newSession(Options{Logf: func(string, ...any) {}}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	s.initChat()
	s.party.SelfGUID = readyTestInitiator
	s.party.InParty = true
	s.party.RosterValid = true
	s.party.LeaderGUID = readyTestInitiator
	s.party.PartyGUID = readyTestParty
	s.party.Index = 0
	s.party.Order = []wire.GUID{readyTestInitiator}
	s.party.Members[readyTestInitiator] = &party.Member{GUID: readyTestInitiator, Name: "Leader", Connected: true}
	s.fightSender = &talkFake{t: t, send: func(uint32, []byte) error {
		// The core's packets follow the request: the finish ends the one-member check, then the start goes out.
		s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckCompleted, Payload: []byte{0x00, 0x03, 0x80, 0x22, 0x11, 0x08}}}
		s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
		return nil
	}}
	start, err := s.readyCheck(context.Background())
	if err != nil {
		t.Fatalf("readyCheck: %v", err)
	}
	rows, _, _, _ := s.EventLog().Since(0, 10)
	if len(rows) != 2 || rows[0].Data["state"] != "ready_check_completed" || rows[1].Data["state"] != "ready_check_started" {
		t.Fatalf("rows: %+v", rows)
	}
	if start == nil || start.Active || !start.Complete {
		t.Fatalf("the finish did not survive the late start: %+v", start)
	}
	if rc := s.party.ReadyCheckOf(readyTestParty); rc != start {
		t.Fatalf("the party's check is not the returned start: %+v", rc)
	}
}

// TestReadyCheckMalformedIsCounted: a malformed ready-check packet is a counted parse error, never an error that
// ends the session.
func TestReadyCheckMalformedIsCounted(t *testing.T) {
	s := newSession(Options{}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	if err := s.handleParty(worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: []byte{0x00, 0x03}}); err != nil {
		t.Fatalf("malformed start: %v", err)
	}
	if err := s.handleParty(worldconn.Packet{Core: wire.SMSGReadyCheckResponse, Payload: []byte{0x03}}); err != nil {
		t.Fatalf("malformed response: %v", err)
	}
	if s.report.ParseErrors != 2 {
		t.Fatalf("parse errors %d, want 2", s.report.ParseErrors)
	}
}

// TestReadyCheckSendsTheLeaderStart sends the command through the session's send path and checks the wire opcode
// and payload byte for byte: CMSG_DO_READY_CHECK with the optional party index present (0x80) and the roster's group
// category, then the core's broadcast start answered from the packet queue.
func TestReadyCheckSendsTheLeaderStart(t *testing.T) {
	s := newSession(Options{Logf: func(string, ...any) {}}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	s.initChat()
	s.party.SelfGUID = readyTestInitiator
	s.party.InParty = true
	s.party.RosterValid = true
	s.party.LeaderGUID = readyTestInitiator
	s.party.PartyGUID = readyTestParty
	s.party.Index = 1 // GROUP_CATEGORY_INSTANCE: the index the roster carried
	peer := wire.GUID{Low: 0x5566, High: 0x0800000000000000}
	s.party.Order = []wire.GUID{readyTestInitiator, peer}
	s.party.Members[readyTestInitiator] = &party.Member{GUID: readyTestInitiator, Name: "Leader", Connected: true}
	s.party.Members[peer] = &party.Member{GUID: peer, Name: "Mate", Connected: true}
	var sentCore uint32
	var sent []byte
	s.fightSender = &talkFake{t: t, send: func(core uint32, payload []byte) error {
		sentCore, sent = core, append([]byte(nil), payload...)
		// The core's broadcast start follows the request.
		s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayloadAt(1)}}
		return nil
	}}
	if _, err := s.readyCheck(context.Background()); err != nil {
		t.Fatalf("readyCheck: %v", err)
	}
	if sentCore != wire.CMSGDoReadyCheck {
		t.Fatalf("sent core 0x%06X, want 0x%06X (CMSG_DO_READY_CHECK)", sentCore, wire.CMSGDoReadyCheck)
	}
	if want := []byte{0x80, 0x01}; !bytes.Equal(sent, want) {
		t.Fatalf("sent % X, want % X", sent, want)
	}
	if rc := s.party.ReadyCheck; rc == nil || !rc.Active || rc.Initiator != readyTestInitiator {
		t.Fatalf("the start was not applied: %+v", rc)
	}
	// An answer from a GUID outside party.Members is dropped by the roster bound, while a member's answer is kept.
	unknownResp := []byte{0x03, 0x80, 0x22, 0x11, 0x08, 0x03, 0x80, 0x99, 0x99, 0x08, 0x80}
	if err := s.handleParty(worldconn.Packet{Core: wire.SMSGReadyCheckResponse, Payload: unknownResp}); err != nil {
		t.Fatalf("unknown response: %v", err)
	}
	if len(s.party.ReadyCheck.Answers) != 0 {
		t.Fatalf("an answer outside party.Members entered the check: %+v", s.party.ReadyCheck.Answers)
	}
	peerResp := []byte{0x03, 0x80, 0x22, 0x11, 0x08, 0x03, 0x80, 0x66, 0x55, 0x08, 0x80}
	if err := s.handleParty(worldconn.Packet{Core: wire.SMSGReadyCheckResponse, Payload: peerResp}); err != nil {
		t.Fatalf("peer response: %v", err)
	}
	if got, ok := s.party.ReadyCheck.Answers[peer]; !ok || !got {
		t.Fatalf("the roster member's answer was not recorded: %+v", s.party.ReadyCheck.Answers)
	}
}

// TestReadyCheckLateStartIsNotConfirmed: the core answers a start it refuses with nothing (Group.cpp:1474-1475).
// When the wait ends without a start, readyCheck retires its request; a start that arrives later is that request's
// check in the party model's start order, but no caller waits on it any more, so it carries no request number. The
// check is recorded as the running one, and the packets that arrived while the call waited are its own pre-run.
func TestReadyCheckLateStartIsNotConfirmed(t *testing.T) {
	s := newSession(Options{Logf: func(string, ...any) {}}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	s.initChat()
	offline := wire.GUID{Low: 0x2222, High: 0x0800000000000000}
	s.party.SelfGUID = readyTestInitiator
	s.party.InParty = true
	s.party.RosterValid = true
	s.party.LeaderGUID = readyTestInitiator
	s.party.PartyGUID = readyTestParty
	s.party.Index = 0
	s.party.Order = []wire.GUID{readyTestInitiator, offline}
	s.party.Members[readyTestInitiator] = &party.Member{GUID: readyTestInitiator, Name: "Leader", Connected: true}
	s.party.Members[offline] = &party.Member{GUID: offline, Name: "Offline", Connected: false}
	old := groupConfirmWait
	groupConfirmWait = 30 * time.Millisecond
	t.Cleanup(func() { groupConfirmWait = old })
	offlineResp := []byte{0x03, 0x80, 0x22, 0x11, 0x08, 0x03, 0x80, 0x22, 0x22, 0x08, 0x00}
	s.fightSender = &talkFake{t: t, send: func(uint32, []byte) error {
		// The offline member's answer is the check's pre-run: it follows the request.
		s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckResponse, Payload: offlineResp}}
		return nil
	}}

	if _, err := s.readyCheck(context.Background()); err == nil {
		t.Fatal("readyCheck succeeded without a start")
	}
	if err := s.handleParty(worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}); err != nil {
		t.Fatalf("late start: %v", err)
	}
	rc := s.party.ReadyCheckOf(readyTestParty)
	if rc == nil {
		t.Fatal("the late start was not recorded")
	}
	if rc.Requested != 0 {
		t.Fatalf("the late start confirmed the retired request: requested=%d", rc.Requested)
	}
	if !rc.Active || rc.Complete {
		t.Fatalf("the late start = %+v, want a running check", rc)
	}
}

// TestReadyCheckHandlesTheQueuedStartBeforeTheNextRequest: a packet waits in the session's event queue until a wait
// takes it, so a start can reach the socket and stay unseen while the party looks quiet. The call handles what the
// readers already delivered before it arms its request, so the queued start is the timed-out request's check and the
// new request is not confirmed by it after the quiet boundary retired that request.
func TestReadyCheckHandlesTheQueuedStartBeforeTheNextRequest(t *testing.T) {
	s := newSession(Options{Logf: func(string, ...any) {}}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	s.initChat()
	peer := wire.GUID{Low: 0x2222, High: 0x0800000000000000}
	s.party.SelfGUID = readyTestInitiator
	s.party.InParty = true
	s.party.RosterValid = true
	s.party.LeaderGUID = readyTestInitiator
	s.party.PartyGUID = readyTestParty
	s.party.Index = 0
	s.party.Order = []wire.GUID{readyTestInitiator, peer}
	s.party.Members[readyTestInitiator] = &party.Member{GUID: readyTestInitiator, Name: "Leader", Connected: true}
	s.party.Members[peer] = &party.Member{GUID: peer, Name: "Mate", Connected: true}
	old := groupConfirmWait
	groupConfirmWait = 30 * time.Millisecond
	t.Cleanup(func() { groupConfirmWait = old })
	sent := 0
	s.fightSender = &talkFake{t: t, send: func(uint32, []byte) error {
		sent++
		return nil
	}}

	// The first request's wait ends with no start, so the party's quiet period starts.
	if _, err := s.readyCheck(context.Background()); err == nil {
		t.Fatal("the first request was confirmed without a start")
	}
	// Its start reaches the socket afterwards and waits in the queue, unhandled.
	s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
	// The party stays quiet past the model's five-second window.
	time.Sleep(6 * time.Second)

	// The second request must not be confirmed by the start the queue still holds: it is the first request's.
	if _, err := s.readyCheck(context.Background()); err == nil {
		t.Fatal("the second request was confirmed by the first request's queued start")
	}
	if sent != 2 {
		t.Fatalf("sent %d packet(s), want 2", sent)
	}
	rc := s.party.ReadyCheckOf(readyTestParty)
	if rc == nil || !rc.Active {
		t.Fatalf("the queued start was not handled: %+v", rc)
	}
	if rc.Requested != 0 {
		t.Fatalf("the queued start confirmed a request: requested=%d", rc.Requested)
	}
}

// TestReadyCheckRetryAfterASilentRefusalStaysIndeterminate: a request the core refused without an answer (another
// check ran) leaves no start, and its wait retires it. The core may then accept the retry, but its start and the
// retired request's delayed start are the same packet: the core names the initiator, not the request, and refuses
// silently. The retry's call therefore reports the check as unconfirmed, and the retired request stays a candidate,
// so a later request of the party is unconfirmed the same way. Only when the delayed start and the request's own
// start have both arrived does the second start reach the ordering boundary and confirm the request (see the party
// model's one rule).
func TestReadyCheckRetryAfterASilentRefusalStaysIndeterminate(t *testing.T) {
	s := newSession(Options{Logf: func(string, ...any) {}}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	s.initChat()
	peer := wire.GUID{Low: 0x2222, High: 0x0800000000000000}
	s.party.SelfGUID = readyTestInitiator
	s.party.InParty = true
	s.party.RosterValid = true
	s.party.LeaderGUID = readyTestInitiator
	s.party.PartyGUID = readyTestParty
	s.party.Index = 0
	s.party.Order = []wire.GUID{readyTestInitiator, peer}
	s.party.Members[readyTestInitiator] = &party.Member{GUID: readyTestInitiator, Name: "Leader", Connected: true}
	s.party.Members[peer] = &party.Member{GUID: peer, Name: "Mate", Connected: true}
	old := groupConfirmWait
	groupConfirmWait = 30 * time.Millisecond
	t.Cleanup(func() { groupConfirmWait = old })
	sent := 0
	s.fightSender = &talkFake{t: t, send: func(uint32, []byte) error {
		sent++
		switch sent {
		case 2:
			// The check that refused the first request ended before the retry arrived: the core starts the retry.
			s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
		case 3:
			// The retry's start was still in flight, so this request's start leaves two requests with one start
			// apiece unseen: it answers neither.
			s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
		case 4:
			// Both starts outstanding after the ambiguity arrive: the first settles the older request without
			// confirming anyone, the second is the sole request's.
			s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
			s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
		}
		return nil
	}}

	for call := 1; call <= 3; call++ {
		if _, err := s.readyCheck(context.Background()); err == nil {
			t.Fatalf("call %d was confirmed by a start that may answer an older request", call)
		}
	}
	rc, err := s.readyCheck(context.Background())
	if err != nil {
		t.Fatalf("the request whose start the ordering boundary reached lost its own start: %v", err)
	}
	if rc == nil || !rc.Active || rc.Requested == 0 {
		t.Fatalf("the fourth check = %+v, want a running check confirmed by its own request", rc)
	}
	if sent != 4 {
		t.Fatalf("sent %d packet(s), want 4", sent)
	}
}

// TestReadyCheckRequestKeepsItsStartAcrossAnEarlierFinish: the core refuses a second start while one runs, but the
// request can reach it just after that check ended, so the finish is still in flight when the core starts the
// request's check. The finish must end only the check it names; the request it finds armed is the new one, whose start
// is on the way.
func TestReadyCheckRequestKeepsItsStartAcrossAnEarlierFinish(t *testing.T) {
	s := newSession(Options{Logf: func(string, ...any) {}}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	s.initChat()
	peer := wire.GUID{Low: 0x2222, High: 0x0800000000000000}
	s.party.SelfGUID = readyTestInitiator
	s.party.InParty = true
	s.party.RosterValid = true
	s.party.LeaderGUID = readyTestInitiator
	s.party.PartyGUID = readyTestParty
	s.party.Index = 0
	s.party.Order = []wire.GUID{readyTestInitiator, peer}
	s.party.Members[readyTestInitiator] = &party.Member{GUID: readyTestInitiator, Name: "Leader", Connected: true}
	s.party.Members[peer] = &party.Member{GUID: peer, Name: "Mate", Connected: true}
	old := groupConfirmWait
	groupConfirmWait = 30 * time.Millisecond
	t.Cleanup(func() { groupConfirmWait = old })
	s.fightSender = &talkFake{t: t, send: func(uint32, []byte) error {
		// The check that was running ends, and the core starts the request's check.
		s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckCompleted, Payload: []byte{0x00, 0x03, 0x80, 0x22, 0x11, 0x08}}}
		s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
		return nil
	}}

	// That check is running when the request goes out.
	if err := s.handleParty(worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}); err != nil {
		t.Fatalf("the running check's start: %v", err)
	}
	rc, err := s.readyCheck(context.Background())
	if err != nil {
		t.Fatalf("the accepted readyCheck lost its start: %v", err)
	}
	if rc == nil || !rc.Active || rc.Requested == 0 {
		t.Fatalf("the accepted check = %+v, want a running check confirmed by its own request", rc)
	}
	if rc.Complete {
		t.Fatalf("the earlier check's finish completed the new check: %+v", rc)
	}
}

// TestReadyCheckUnseenFinishDoesNotCompleteTheNewCheck: a character that joined during a check sees its finish with
// no start. When that finish arrives after this client's request, it belongs to the joined check: with another member
// online the core could not have ended the request's check before broadcasting its start, so the returned check must
// stay running.
func TestReadyCheckUnseenFinishDoesNotCompleteTheNewCheck(t *testing.T) {
	s := newSession(Options{Logf: func(string, ...any) {}}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	s.initChat()
	peer := wire.GUID{Low: 0x2222, High: 0x0800000000000000}
	s.party.SelfGUID = readyTestInitiator
	s.party.InParty = true
	s.party.RosterValid = true
	s.party.LeaderGUID = readyTestInitiator
	s.party.PartyGUID = readyTestParty
	s.party.Index = 0
	s.party.Order = []wire.GUID{readyTestInitiator, peer}
	s.party.Members[readyTestInitiator] = &party.Member{GUID: readyTestInitiator, Name: "Leader", Connected: true}
	s.party.Members[peer] = &party.Member{GUID: peer, Name: "Mate", Connected: true}
	old := groupConfirmWait
	groupConfirmWait = 30 * time.Millisecond
	t.Cleanup(func() { groupConfirmWait = old })
	s.fightSender = &talkFake{t: t, send: func(uint32, []byte) error {
		// The joined check's finish, then the start of the check the request produces.
		s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckCompleted, Payload: []byte{0x00, 0x03, 0x80, 0x22, 0x11, 0x08}}}
		s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
		return nil
	}}
	rc, err := s.readyCheck(context.Background())
	if err != nil {
		t.Fatalf("readyCheck: %v", err)
	}
	if rc == nil || !rc.Active || rc.Complete || rc.Requested == 0 {
		t.Fatalf("the joined check's finish reached the new check: %+v", rc)
	}
	if len(rc.Answers) != 0 {
		t.Fatalf("the joined check's packets entered the new check: %+v", rc.Answers)
	}
}

// TestReadyCheckRefusesOutsideAGroup: the call sends nothing without a roster, and its text names the method.
func TestReadyCheckRefusesOutsideAGroup(t *testing.T) {
	s := newSession(Options{}, &Report{Counts: make(map[string]int)}, context.Background())
	defer s.pumpCancel()
	_, err := s.readyCheck(context.Background())
	if err == nil || !strings.Contains(err.Error(), "ready_check: not in a group") {
		t.Fatalf("readyCheck outside a group: %v", err)
	}
}

// TestServeReadyCheckRegistered: the daemon's table carries the new method as implemented.
func TestServeReadyCheckRegistered(t *testing.T) {
	ported, _ := ServeRPCMethods()
	for _, name := range ported {
		if name == "ready_check" {
			return
		}
	}
	t.Fatalf("ready_check is not in the serve table: %v", ported)
}
