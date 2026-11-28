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
	s.fightSender = &talkFake{t: t, send: func(uint32, []byte) error { return nil }}
	s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckCompleted, Payload: []byte{0x00, 0x03, 0x80, 0x22, 0x11, 0x08}}}
	s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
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
		return nil
	}}
	s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayloadAt(1)}}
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

// TestReadyCheckLateStartKeepsOfflineAnswers: if the core's SMSG_READY_CHECK_STARTED arrives after readyCheck's 5s
// wait has timed out, pre-start offline answers held for the request are still attached when the late start arrives.
func TestReadyCheckLateStartKeepsOfflineAnswers(t *testing.T) {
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
	s.fightSender = &talkFake{t: t, send: func(uint32, []byte) error { return nil }}

	offlineResp := []byte{0x03, 0x80, 0x22, 0x11, 0x08, 0x03, 0x80, 0x22, 0x22, 0x08, 0x00}
	s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckResponse, Payload: offlineResp}}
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
	if ready, ok := rc.Answers[offline]; !ok || ready {
		t.Fatalf("pre-start offline answer was lost after timeout: %+v", rc.Answers)
	}
}

// TestReadyCheckRetryStartsItsOwnInstance: a request whose start never came keeps its held answer and one-member
// finish. A retry after that timeout is a request of its own, so the first request's delayed start (which carries
// those packets) answers the first request and never confirms the retry.
func TestReadyCheckRetryStartsItsOwnInstance(t *testing.T) {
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
	s.fightSender = &talkFake{t: t, send: func(uint32, []byte) error { return nil }}

	// The first request's pre-start offline answer and one-member finish arrive; its start stays in flight.
	s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckResponse,
		Payload: []byte{0x03, 0x80, 0x22, 0x11, 0x08, 0x03, 0x80, 0x22, 0x22, 0x08, 0x00}}}
	s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckCompleted,
		Payload: []byte{0x00, 0x03, 0x80, 0x22, 0x11, 0x08}}}
	if _, err := s.readyCheck(context.Background()); err == nil {
		t.Fatal("the first readyCheck succeeded without a start")
	}
	// The retry goes out before that start; the start belongs to the first request.
	s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
	if _, err := s.readyCheck(context.Background()); err == nil {
		t.Fatal("the retry claimed the first request's start")
	}
	rc := s.party.ReadyCheckOf(readyTestParty)
	if rc == nil || rc.Active || !rc.Complete {
		t.Fatalf("the first request's check = %+v, want the one-member finish applied", rc)
	}
	if ready, ok := rc.Answers[offline]; !ok || ready {
		t.Fatalf("the first request's held answer was lost: %+v", rc.Answers)
	}
}

// TestReadyCheckRefusedWhileACheckRuns: the core refuses a second start while one runs and answers with nothing
// (Group.cpp:1474-1475), so a request sent during a check would spend its 5 s wait and stay armed for that check's
// finish to erase it — or, had the core accepted it the moment the check ended, for the finish still in flight to
// erase the check it started. The call refuses at once instead, before anything is sent; once the finish has
// arrived, the next request is armed and its own start confirms it.
func TestReadyCheckRefusedWhileACheckRuns(t *testing.T) {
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
	old := groupConfirmWait
	groupConfirmWait = 30 * time.Millisecond
	t.Cleanup(func() { groupConfirmWait = old })
	sent := 0
	s.fightSender = &talkFake{t: t, send: func(uint32, []byte) error { sent++; return nil }}

	// A check is already running, so the core refuses a second start and answers nothing.
	if err := s.handleParty(worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}); err != nil {
		t.Fatalf("the running check's start: %v", err)
	}
	if _, err := s.readyCheck(context.Background()); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("readyCheck during a running check: %v, want an immediate refusal", err)
	}
	if sent != 0 {
		t.Fatalf("the refused ready check sent %d packet(s)", sent)
	}
	// Its finish ends it; the next request is armed, goes out, and its own start confirms it.
	if err := s.handleParty(worldconn.Packet{Core: wire.SMSGReadyCheckCompleted, Payload: []byte{0x00, 0x03, 0x80, 0x22, 0x11, 0x08}}); err != nil {
		t.Fatalf("the running check's finish: %v", err)
	}
	s.events <- event{side: sideInstance, p: worldconn.Packet{Core: wire.SMSGReadyCheckStarted, Payload: readyStartedPayload()}}
	rc, err := s.readyCheck(context.Background())
	if err != nil {
		t.Fatalf("the accepted readyCheck lost its start: %v", err)
	}
	if rc == nil || !rc.Active || rc.Requested == 0 {
		t.Fatalf("the accepted check = %+v, want a running check confirmed by its own request", rc)
	}
	if sent != 1 {
		t.Fatalf("the accepted ready check sent %d packet(s), want 1", sent)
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
