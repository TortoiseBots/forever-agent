package party

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// The ready check (#288): the leader's CMSG_DO_READY_CHECK and the three answers the core broadcasts
// (Group.cpp:1472-1560, PartyPackets.cpp:416-460). The layouts are derived by hand from DoReadyCheck::Read,
// ReadyCheckStarted::Write, ReadyCheckResponseClient::Read, ReadyCheckResponse::Write and
// ReadyCheckCompleted::Write: the optional party index is one MSB-first bit flushed to its own byte, a packed GUID
// is a uint16 mask then the non-zero bytes low first (ObjectGuid.cpp:1087-1111), and the started packet's duration
// is the int64 milliseconds PacketUtilities.h's Duration writes.
var (
	readyPartyGUID     = wire.GUID{Low: 0x1122, High: 0x0800000000000000} // packed 0x8003, 0x22, 0x11, 0x08
	readyInitiatorGUID = wire.GUID{Low: 0x3344, High: 0x0100000000000000} // packed 0x8003, 0x44, 0x33, 0x01
)

// readyCheckStartedPayload is index 0, the party GUID, the initiator and 45,000 ms.
var readyCheckStartedPayload = []byte{
	0x00,                         // the party index (GROUP_CATEGORY_HOME)
	0x03, 0x80, 0x22, 0x11, 0x08, // the party GUID
	0x03, 0x80, 0x44, 0x33, 0x01, // the initiator's GUID
	0xC8, 0xAF, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // 45,000 ms as int64
}

// TestBuildDoReadyCheckLayout checks CMSG_DO_READY_CHECK (PartyPackets.cpp:416-421): the optional-index bit, then
// the index byte. This client sends the index present, the shape CMSG_REQUEST_PARTY_MEMBER_STATS and
// CMSG_SET_LOOT_METHOD use; the index is the roster's group category (home 0, instance 1).
func TestBuildDoReadyCheckLayout(t *testing.T) {
	for _, tc := range []struct {
		index uint8
		want  []byte
	}{
		{0, []byte{0x80, 0x00}}, // GROUP_CATEGORY_HOME
		{1, []byte{0x80, 0x01}}, // GROUP_CATEGORY_INSTANCE
	} {
		if got := BuildDoReadyCheck(tc.index); !bytes.Equal(got, tc.want) {
			t.Fatalf("index %d: got % X, want % X", tc.index, got, tc.want)
		}
	}
}

// TestParseReadyCheckStarted checks SMSG_READY_CHECK_STARTED (PartyPackets.cpp:423-431): the index byte, the
// party GUID, the initiator's GUID and the duration.
func TestParseReadyCheckStarted(t *testing.T) {
	got, err := ParseReadyCheckStarted(readyCheckStartedPayload)
	if err != nil {
		t.Fatalf("ParseReadyCheckStarted: %v", err)
	}
	want := ReadyCheckStarted{Index: 0, PartyGUID: readyPartyGUID, Initiator: readyInitiatorGUID, Duration: 45 * time.Second}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if _, err := ParseReadyCheckStarted(append(append([]byte(nil), readyCheckStartedPayload...), 0x00)); err == nil {
		t.Fatal("a trailing byte was accepted")
	}
	if _, err := ParseReadyCheckStarted(readyCheckStartedPayload[:len(readyCheckStartedPayload)-1]); err == nil {
		t.Fatal("a short payload was accepted")
	}
}

// TestParseReadyCheckResponse checks SMSG_READY_CHECK_RESPONSE (PartyPackets.cpp:441-450): the party GUID, the
// answering player's GUID, then the ready bit flushed to a byte.
func TestParseReadyCheckResponse(t *testing.T) {
	ready := []byte{
		0x03, 0x80, 0x22, 0x11, 0x08, // the party GUID
		0x03, 0x80, 0x44, 0x33, 0x01, // the answering player
		0x80, // ready
	}
	got, err := ParseReadyCheckResponse(ready)
	if err != nil {
		t.Fatalf("ParseReadyCheckResponse: %v", err)
	}
	if want := (ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: readyInitiatorGUID, Ready: true}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	notReady := append([]byte(nil), ready...)
	notReady[len(notReady)-1] = 0x00
	got, err = ParseReadyCheckResponse(notReady)
	if err != nil {
		t.Fatalf("ParseReadyCheckResponse not ready: %v", err)
	}
	if got.Ready {
		t.Fatal("a zero ready bit read as ready")
	}
	if _, err := ParseReadyCheckResponse(ready[:len(ready)-1]); err == nil {
		t.Fatal("a short payload was accepted")
	}
}

// TestParseReadyCheckCompleted checks SMSG_READY_CHECK_COMPLETED (PartyPackets.cpp:452-460): the index byte and the
// party GUID.
func TestParseReadyCheckCompleted(t *testing.T) {
	p := []byte{
		0x00,                         // the party index
		0x03, 0x80, 0x22, 0x11, 0x08, // the party GUID
	}
	got, err := ParseReadyCheckCompleted(p)
	if err != nil {
		t.Fatalf("ParseReadyCheckCompleted: %v", err)
	}
	if want := (ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if _, err := ParseReadyCheckCompleted(append(append([]byte(nil), p...), 0x00)); err == nil {
		t.Fatal("a trailing byte was accepted")
	}
}

// TestApplyReadyCheck: the model counts the starts, keeps the answers and ends the check on the completed packet.
// A response before a start is still an answer the stream saw, but it does not invent a check.
func TestApplyReadyCheck(t *testing.T) {
	s := NewState()
	s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 0, PartyGUID: readyPartyGUID, Initiator: readyInitiatorGUID, Duration: 45 * time.Second})
	if s.ReadyChecks != 1 || s.ReadyCheck == nil || !s.ReadyCheck.Active {
		t.Fatalf("after the start: checks=%d state=%+v", s.ReadyChecks, s.ReadyCheck)
	}
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: readyInitiatorGUID, Ready: true})
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: readyPartyGUID, Ready: false})
	if s.ReadyCheck.Answers[readyInitiatorGUID] != true || s.ReadyCheck.Answers[readyPartyGUID] != false {
		t.Fatalf("answers: %+v", s.ReadyCheck.Answers)
	}
	if len(s.ReadyCheck.Answered) != 2 || s.ReadyCheck.Answered[0] != readyInitiatorGUID || s.ReadyCheck.Answered[1] != readyPartyGUID {
		t.Fatalf("answer order: %v", s.ReadyCheck.Answered)
	}
	if ready, notReady := s.ReadyCheck.Counts(); ready != 1 || notReady != 1 {
		t.Fatalf("counts: %d ready, %d not ready, want 1/1", ready, notReady)
	}
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID})
	if s.ReadyCheck.Active || !s.ReadyCheck.Complete {
		t.Fatalf("after the finish: %+v", s.ReadyCheck)
	}

	empty := NewState()
	empty.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: readyInitiatorGUID, Ready: true})
	if empty.ReadyCheck != nil || empty.ReadyCheckAnswers != 1 {
		t.Fatalf("a response without a start: state=%+v answers=%d", empty.ReadyCheck, empty.ReadyCheckAnswers)
	}
}

// TestApplyReadyCheckBeforeTheStart: Group::StartReadyCheck broadcasts the offline members' answers and may finish
// a one-member check before it broadcasts the started packet (Group.cpp:1484-1493), so a client sees those packets
// first. They belong to the check this client asked for and are applied when that request's start arrives.
func TestApplyReadyCheckBeforeTheStart(t *testing.T) {
	s := NewState()
	s.PartyGUID = readyPartyGUID
	s.RosterValid = true
	s.SelfGUID = readyInitiatorGUID
	offline := wire.GUID{Low: 0x2222, High: 0x0800000000000000}
	s.Members[readyInitiatorGUID] = &Member{GUID: readyInitiatorGUID}
	s.Members[offline] = &Member{GUID: offline}
	s.BeginReadyCheck(0)
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: offline, Ready: false})
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID})
	if s.ReadyCheck != nil {
		t.Fatalf("a pre-start answer invented a check: %+v", s.ReadyCheck)
	}
	s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 0, PartyGUID: readyPartyGUID, Initiator: readyInitiatorGUID, Duration: 35 * time.Second})
	rc := s.ReadyCheck
	if rc == nil || rc.Active || !rc.Complete {
		t.Fatalf("after the start: %+v", rc)
	}
	if ready, ok := rc.Answers[offline]; !ok || ready {
		t.Fatalf("the pre-start answer was not applied: %+v", rc.Answers)
	}
	if ready, notReady := rc.Counts(); ready != 0 || notReady != 1 {
		t.Fatalf("counts: %d ready, %d not ready, want 0/1", ready, notReady)
	}
	// A packet from another party stays out of this check.
	other := wire.GUID{Low: 0xBEEF, High: 0x1B00000000000000}
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: other, Player: offline, Ready: true})
	if ready := rc.Answers[offline]; ready {
		t.Fatalf("another party's answer changed the check: %+v", rc.Answers)
	}
	// A second check in the same party follows the same order, but only for its own request: the client asks
	// again, and its answer and finish arrive before its start while the previous finished check is still the
	// model's most recent one. The pre-run's answers are not-ready answers of offline members: the core marks
	// them so itself (Group.cpp:1543-1551).
	s.BeginReadyCheck(0)
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: offline, Ready: false})
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{PartyGUID: readyPartyGUID})
	s.ApplyReadyCheckStarted(ReadyCheckStarted{PartyGUID: readyPartyGUID, Initiator: readyInitiatorGUID})
	second := s.ReadyCheck
	if second == rc {
		t.Fatal("the second start did not replace the first check")
	}
	if !second.Complete || second.Active {
		t.Fatalf("the second check did not take the pre-start finish: %+v", second)
	}
	if ready, ok := second.Answers[offline]; !ok || ready {
		t.Fatalf("the second check did not take the pre-start answer: %+v", second.Answers)
	}
}

// TestReadyCheckUnmatchedFinishDoesNotEndTheNext: EndReadyCheck broadcasts the finish to every member
// (Group.cpp:1496-1511), so a character that joined or reconnected during a check sees its finish without ever
// seeing its start. That finish must stay an event; if the model handed it to the next start, --ready-wait would
// report success and leave before the new check's answers arrived. The answers such a member sees mid-check are the
// same: never the next check's answers.
func TestReadyCheckUnmatchedFinishDoesNotEndTheNext(t *testing.T) {
	s := NewState()
	s.PartyGUID = readyPartyGUID
	s.RosterValid = true
	s.SelfGUID = readyInitiatorGUID
	midCheckAnswer := wire.GUID{Low: 0x3333, High: 0x0800000000000000}
	s.Members[readyInitiatorGUID] = &Member{GUID: readyInitiatorGUID}
	s.Members[midCheckAnswer] = &Member{GUID: midCheckAnswer}
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: midCheckAnswer, Ready: true})
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID})
	s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 0, PartyGUID: readyPartyGUID, Initiator: readyInitiatorGUID})
	rc := s.ReadyCheck
	if rc == nil {
		t.Fatal("the start was not applied")
	}
	if rc.Complete || !rc.Active {
		t.Fatalf("an earlier check's finish ended the new check: %+v", rc)
	}
	if len(rc.Answers) != 0 {
		t.Fatalf("an earlier check's answer entered the new check: %+v", rc.Answers)
	}
	if s.ReadyCheckAnswers != 1 || s.ReadyCheckCompletes != 1 {
		t.Fatalf("the packets were not counted: answers=%d completes=%d", s.ReadyCheckAnswers, s.ReadyCheckCompletes)
	}
	// The new check's own finish, after its start, still ends it.
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID})
	if rc.Active || !rc.Complete {
		t.Fatalf("the new check's own finish was lost: %+v", rc)
	}
}

// TestReadyCheckRequestScopesTheEarlyPackets: the packets before a start are held for the check this client asked
// for. A request replaces an earlier one, so a finish or an answer held from before the request can never be
// handed to the check it starts.
func TestReadyCheckRequestScopesTheEarlyPackets(t *testing.T) {
	s := NewState()
	s.PartyGUID = readyPartyGUID
	s.RosterValid = true
	s.SelfGUID = readyInitiatorGUID
	offline := wire.GUID{Low: 0x2222, High: 0x0800000000000000}
	s.Members[readyInitiatorGUID] = &Member{GUID: readyInitiatorGUID}
	s.Members[offline] = &Member{GUID: offline}
	// A check this client did not start and never saw start: its answer and finish arrive first.
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: offline, Ready: false})
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID})
	// The client now asks for its own check; the start that answers the request must not inherit either packet.
	s.BeginReadyCheck(0)
	s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 0, PartyGUID: readyPartyGUID, Initiator: readyInitiatorGUID})
	rc := s.ReadyCheck
	if rc == nil || !rc.Active || rc.Complete || len(rc.Answers) != 0 {
		t.Fatalf("the earlier check's packets reached the new one: %+v", rc)
	}
	// A request whose start never came (the core refuses a second start, Group.cpp:1474-1475) is cancelled, and
	// its held answer cannot reach the next request either.
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID})
	seq, err := s.BeginReadyCheck(0)
	if err != nil {
		t.Fatalf("BeginReadyCheck: %v", err)
	}
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: offline, Ready: true})
	s.CancelReadyCheck(seq)
	s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 0, PartyGUID: readyPartyGUID, Initiator: readyInitiatorGUID})
	if next := s.ReadyCheck; next == rc || len(next.Answers) != 0 || next.Complete {
		t.Fatalf("a cancelled request's answer reached the next check: %+v", next)
	}
}

// TestBeginReadyCheckRefusedWhileARequestIsUnresolved: one request per party is armed at a time, so a second call
// while the first waits is refused before anything is sent. A wait that ended (CancelReadyCheck) leaves its request
// pending: a start that arrives afterwards may still be that request's. With two requests outstanding, a start
// answers neither (the ordering table's codex-r3 rows), so the retry's caller is told the check was not confirmed
// instead of being handed the older request's check.
func TestBeginReadyCheckRefusedWhileARequestIsUnresolved(t *testing.T) {
	s := NewState()
	s.PartyGUID = readyPartyGUID
	s.RosterValid = true
	s.SelfGUID = readyInitiatorGUID
	seq, err := s.BeginReadyCheck(0)
	if err != nil || seq == 0 {
		t.Fatalf("the first request: seq=%d err=%v", seq, err)
	}
	if second, err := s.BeginReadyCheck(0); !errors.Is(err, ErrReadyCheckPending) || second != 0 {
		t.Fatalf("a second request armed while the first waited: seq=%d err=%v", second, err)
	}
	s.CancelReadyCheck(seq)
	seq, err = s.BeginReadyCheck(0)
	if err != nil || seq == 0 {
		t.Fatalf("the retry after the wait retired the first request: seq=%d err=%v", seq, err)
	}
	s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 0, PartyGUID: readyPartyGUID, Initiator: readyInitiatorGUID})
	if rc := s.ReadyCheck; rc == nil || !rc.Active || rc.Requested != 0 {
		t.Fatalf("a start that may answer either request answered one: %+v want no request", rc)
	}
}

// TestReadyCheckUnseenFinishDoesNotCompleteTheNext: a character that joined during a check sees that check's finish
// with no start (the core broadcasts the finish to every member, Group.cpp:1496-1511). That finish can arrive after
// a request is armed; it belongs to the check the character joined, not to the one the request produces, which the
// core cannot have ended before broadcasting its start while another member is online.
func TestReadyCheckUnseenFinishDoesNotCompleteTheNext(t *testing.T) {
	s := NewState()
	s.PartyGUID = readyPartyGUID
	s.RosterValid = true
	s.SelfGUID = readyInitiatorGUID
	peer := wire.GUID{Low: 0x5555, High: 0x0800000000000000}
	s.Members[readyInitiatorGUID] = &Member{GUID: readyInitiatorGUID, Connected: true}
	s.Members[peer] = &Member{GUID: peer, Connected: true}
	s.BeginReadyCheck(0)
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID})
	s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 0, PartyGUID: readyPartyGUID, Initiator: readyInitiatorGUID})
	rc := s.ReadyCheck
	if rc == nil || rc.Requested == 0 || !rc.Active || rc.Complete {
		t.Fatalf("an unseen check's finish completed the new check: %+v", rc)
	}
	if len(rc.Answers) != 0 {
		t.Fatalf("the unseen check's packets entered the new check: %+v", rc.Answers)
	}
	// The new check's own finish still ends it.
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID})
	if rc.Active || !rc.Complete {
		t.Fatalf("the new check's own finish was lost: %+v", rc)
	}
}

// TestReadyCheckAnswerAfterTheFinishDropsIt: a check's finish is its last packet (Group.cpp:1484-1493). A finish
// held for this request that a later answer for the same party follows is therefore the previous check's finish,
// still in flight when the request went out; it must not end the check this request starts.
func TestReadyCheckAnswerAfterTheFinishDropsIt(t *testing.T) {
	s := NewState()
	s.PartyGUID = readyPartyGUID
	s.RosterValid = true
	s.SelfGUID = readyInitiatorGUID
	offline := wire.GUID{Low: 0x2222, High: 0x0800000000000000}
	s.Members[readyInitiatorGUID] = &Member{GUID: readyInitiatorGUID}
	s.Members[offline] = &Member{GUID: offline}
	s.BeginReadyCheck(0)
	// The previous check's finish, then this request's own offline answer.
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID})
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: offline, Ready: false})
	s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 0, PartyGUID: readyPartyGUID, Initiator: readyInitiatorGUID})
	rc := s.ReadyCheck
	if rc == nil || !rc.Active || rc.Complete {
		t.Fatalf("the previous check's finish ended this one: %+v", rc)
	}
	if ready, ok := rc.Answers[offline]; !ok || ready {
		t.Fatalf("this request's answer was lost with the stale finish: %+v", rc.Answers)
	}
}

// TestReadyCheckKeyedByParty: the core broadcasts ready-check packets to every member, whichever of the member's
// groups is active (Group.cpp:975-985), so a home check and an instance check can interleave. Each answer, finish
// and start belongs to its own party's check.
func TestReadyCheckKeyedByParty(t *testing.T) {
	s := NewState()
	home, inst := readyPartyGUID, wire.GUID{Low: 0x7777, High: 0x0B00000000000000}
	player := wire.GUID{Low: 0x8888, High: 0x0800000000000000}
	s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 0, PartyGUID: home, Initiator: readyInitiatorGUID})
	s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 1, PartyGUID: inst, Initiator: readyInitiatorGUID})
	homeCheck, instCheck := s.ReadyCheckOf(home), s.ReadyCheckOf(inst)
	if homeCheck == nil || instCheck == nil || homeCheck == instCheck {
		t.Fatalf("the two starts were not kept apart: home=%+v inst=%+v", homeCheck, instCheck)
	}
	if s.ReadyCheck != instCheck {
		t.Fatalf("ReadyCheck is not the last start: %+v", s.ReadyCheck)
	}
	// The home check's answer and finish arrive while the instance check is the most recent start.
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: home, Player: player, Ready: true})
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{PartyGUID: home})
	if homeCheck.Active || !homeCheck.Complete {
		t.Fatalf("the home check did not finish: %+v", homeCheck)
	}
	if instCheck.Complete || !instCheck.Active {
		t.Fatalf("the home finish ended the instance check: %+v", instCheck)
	}
	if _, ok := instCheck.Answers[player]; ok {
		t.Fatalf("the home answer entered the instance check: %+v", instCheck.Answers)
	}
	if ready, ok := homeCheck.Answers[player]; !ok || !ready {
		t.Fatalf("the home answer missed its check: %+v", homeCheck.Answers)
	}
	// The instance check's own answer and finish land on it.
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: inst, Player: player, Ready: false})
	s.ApplyReadyCheckCompleted(ReadyCheckCompleted{PartyGUID: inst})
	if instCheck.Active || !instCheck.Complete {
		t.Fatalf("the instance check did not finish: %+v", instCheck)
	}
	if ready, ok := instCheck.Answers[player]; !ok || ready {
		t.Fatalf("the instance answer missed its check: %+v", instCheck.Answers)
	}
	if s.ReadyCheckOf(wire.GUID{Low: 0x9999}) != nil {
		t.Fatal("an unknown party has a check")
	}
}

// TestApplyReadyCheckBoundsToTheRoster: with a valid roster only its members' answers enter the model, so an answer
// for an unknown GUID cannot grow or skew the counts.
func TestApplyReadyCheckBoundsToTheRoster(t *testing.T) {
	s := NewState()
	s.RosterValid = true
	s.Members[readyPartyGUID] = &Member{GUID: readyPartyGUID}
	s.ApplyReadyCheckStarted(ReadyCheckStarted{PartyGUID: readyPartyGUID, Initiator: readyPartyGUID})
	unknown := wire.GUID{Low: 0x9999, High: 0x0800000000000000}
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: unknown, Ready: true})
	if _, ok := s.ReadyCheck.Answers[unknown]; ok || s.ReadyCheckAnswers != 1 {
		t.Fatalf("an unknown GUID entered the check: %+v (packets %d)", s.ReadyCheck.Answers, s.ReadyCheckAnswers)
	}
	s.ApplyReadyCheckResponse(ReadyCheckResponse{PartyGUID: readyPartyGUID, Player: readyPartyGUID, Ready: false})
	if got, ok := s.ReadyCheck.Answers[readyPartyGUID]; !ok || got {
		t.Fatalf("the member's answer was not recorded: %+v", s.ReadyCheck.Answers)
	}
}

// TestReadyCheckOrdering is the ready-check model's table (see the model comment above readyChain in model.go). Each
// row plays one order of the events a ready check can produce across an OLD and a NEW request/instance and states
// what the model must report: which check answers which request, which answers are held for the next start, which
// held finish survives, and which check is complete. The event vocabulary:
//
//	begin LABEL        our CMSG_DO_READY_CHECK; LABEL names the request
//	begin-refused      a second request while one is armed (the client's explicit refusal; the core answers a
//	                   refused start with nothing at all)
//	timeout LABEL      the caller's wait ends without a start (CancelReadyCheck)
//	start LABEL        a start this client's own request produced; LABEL names the check
//	fstart LABEL       a start another member produced
//	answer LABEL MEMBER ready|notready   an SMSG_READY_CHECK_RESPONSE
//	finish LABEL       an SMSG_READY_CHECK_COMPLETED
//	idle DURATION      the party's check stream stays silent that long (the table's clock advances; the session is
//	                   idle when no check of the party runs and no request of it is armed)
//	drop LABEL         the request's send failed before anything was written (DropReadyCheck)
//	kick               an SMSG_GROUP_UNINVITE of this character (ApplyKicked)
//	roster             a valid roster of the same party after the kick (a re-invite)
//
// The Codex cases of rounds 2-7 are named rows: codex-r2 (an old finish must not erase the retry),
// codex-r3 (a silently refused request then the retry's start; an unseen finish must not complete the next check),
// codex-r4 (a delayed old start must not confirm the retry; an unseen instance's answers must not carry over),
// codex-r6 (two accepted starts straddle the retry: an ambiguous start keeps the retry a candidate, it confirms no
// later request, and the second accepted start confirms the sole remaining request),
// codex-r7 (one silently refused request is retired by a quiet party: a later request is confirmed after the
// window, and neither a short quiet period nor a running check retires anything).
func TestReadyCheckOrdering(t *testing.T) {
	self := readyInitiatorGUID
	online := wire.GUID{Low: 0x6001, High: 0x0800000000000000}
	offline := wire.GUID{Low: 0x6002, High: 0x0800000000000000}
	offline2 := wire.GUID{Low: 0x6003, High: 0x0800000000000000}
	guidOf := map[string]wire.GUID{"self": self, "online": online, "offline": offline, "offline2": offline2}
	nameOf := map[wire.GUID]string{self: "self", online: "online", offline: "offline", offline2: "offline2"}

	type checkWant struct {
		active   bool
		complete bool
		answers  map[string]bool // member name -> ready
	}
	type want struct {
		confirmed  []string // check labels whose start answers the request of the same label
		armed      string   // request label whose caller still waits
		pending    int      // requests the model has not seen a start for
		held       []string // held answers, as member names, in order
		heldFinish bool     // a pre-run finish is held for the next start
		checks     map[string]checkWant
	}
	type row struct {
		name   string
		online bool // whether the roster member "online" is connected in this row
		events []string
		want   want
	}

	rows := []row{
		{
			name:   "start-answers-the-sole-request",
			online: true,
			events: []string{"begin old", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks:    map[string]checkWant{"old": {active: true}},
			},
		},
		{
			name:   "silent-refusal-times-out",
			online: true,
			events: []string{"begin old", "timeout old"},
			want:   want{pending: 1},
		},
		{
			name:   "second-request-while-armed-is-refused",
			online: true,
			events: []string{"begin old", "begin-refused"},
			want:   want{armed: "old", pending: 1},
		},
		{
			name:   "offline-answer-is-held-until-the-start",
			online: false,
			events: []string{"begin old", "answer old offline notready"},
			want:   want{armed: "old", pending: 1, held: []string{"offline"}},
		},
		{
			name:   "pre-run-finish-is-held-until-the-start",
			online: false,
			events: []string{"begin old", "answer old offline notready", "finish old"},
			want:   want{armed: "old", pending: 1, held: []string{"offline"}, heldFinish: true},
		},
		{
			name:   "pre-run-answer-and-finish-before-the-start",
			online: false,
			events: []string{"begin old", "answer old offline notready", "finish old", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks: map[string]checkWant{"old": {
					complete: true, answers: map[string]bool{"offline": false},
				}},
			},
		},
		{
			name:   "codex-r3-unseen-finish-does-not-complete-the-next-check",
			online: true,
			events: []string{"begin old", "finish old", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks:    map[string]checkWant{"old": {active: true}},
			},
		},
		{
			name:   "offline-answer-before-the-start",
			online: true,
			events: []string{"begin old", "answer old offline notready", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks: map[string]checkWant{"old": {
					active: true, answers: map[string]bool{"offline": false},
				}},
			},
		},
		{
			name:   "codex-r4-unseen-answers-do-not-carry-over",
			online: true,
			events: []string{"begin old", "answer old online ready", "finish old", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks:    map[string]checkWant{"old": {active: true}},
			},
		},
		{
			name:   "online-notready-answer-is-an-unseen-tail",
			online: true,
			events: []string{"begin old", "answer old online notready", "finish old", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks:    map[string]checkWant{"old": {active: true}},
			},
		},
		{
			name:   "offline-answer-then-an-unseen-finish-clears-the-held-answer",
			online: true,
			events: []string{"begin old", "answer old offline notready", "finish old", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks:    map[string]checkWant{"old": {active: true}},
			},
		},
		{
			name:   "answer-after-a-held-finish-drops-it-and-the-earlier-answers",
			online: false,
			events: []string{"begin old", "finish old", "answer old offline notready", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks: map[string]checkWant{"old": {
					active: true, answers: map[string]bool{"offline": false},
				}},
			},
		},
		{
			name:   "answers-before-the-old-finish-are-discarded-with-it",
			online: false,
			events: []string{"begin old", "answer old offline notready", "finish old", "answer old offline2 notready", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks: map[string]checkWant{"old": {
					active: true, answers: map[string]bool{"offline2": false},
				}},
			},
		},
		{
			name:   "codex-r4-delayed-old-start-does-not-confirm-the-retry",
			online: true,
			events: []string{"begin old", "timeout old", "begin new", "start old"},
			want: want{
				armed:   "new",
				pending: 1,
				checks:  map[string]checkWant{"old": {active: true}},
			},
		},
		{
			name:   "codex-r3-silent-refusal-retry-start-is-indeterminate",
			online: true,
			events: []string{"begin old", "timeout old", "begin new", "start new"},
			want: want{
				armed:   "new",
				pending: 1,
				checks:  map[string]checkWant{"new": {active: true}},
			},
		},
		{
			name:   "codex-r2-old-finish-keeps-the-retry-armed",
			online: true,
			events: []string{"start i1", "begin old", "timeout old", "begin new", "finish i1"},
			want: want{
				armed:   "new",
				pending: 2,
				checks:  map[string]checkWant{"i1": {complete: true}},
			},
		},
		{
			name:   "codex-r2-retry-start-after-the-old-finish-is-indeterminate",
			online: true,
			events: []string{"start i1", "begin old", "timeout old", "begin new", "finish i1", "start new"},
			want: want{
				armed:   "new",
				pending: 1,
				checks: map[string]checkWant{
					"i1":  {complete: true},
					"new": {active: true},
				},
			},
		},
		{
			name:   "codex-r6-retry-start-does-not-confirm-a-third-request",
			online: true,
			// The retry stays a candidate, so a third request cannot be sent while it waits. Once it timed out too,
			// the second accepted start (B's, still in flight) may answer B or the third request: it confirms
			// neither. The core refused the third while B's check was active.
			events: []string{"begin old", "timeout old", "begin new", "start old", "begin-refused",
				"timeout new", "begin third", "start new"},
			want: want{
				armed:   "third",
				pending: 1,
				checks: map[string]checkWant{
					"old": {active: true},
					"new": {active: true},
				},
			},
		},
		{
			name:   "codex-r6-second-accepted-start-confirms-the-retry",
			online: true,
			// Both requests were accepted: the first start answers one of them and leaves one candidate, and the
			// second start is the ordering boundary at which the older request can no longer produce a start. The
			// retry is that request and is confirmed.
			events: []string{"begin old", "timeout old", "begin new", "start old", "start new"},
			want: want{
				confirmed: []string{"new"},
				checks: map[string]checkWant{
					"old": {active: true},
					"new": {active: true},
				},
			},
		},
		{
			name:   "codex-r7-a-quiet-party-retires-the-refused-request",
			online: true,
			// The request was refused silently while the party was busy. Its caller timed out and no check of the
			// party runs, so the quiet period starts; after the window the request cannot still produce a start and
			// is retired, and the next request is confirmed by its own start.
			events: []string{"begin old", "timeout old", "idle 6s", "begin new", "start new"},
			want: want{
				confirmed: []string{"new"},
				checks:    map[string]checkWant{"new": {active: true}},
			},
		},
		{
			name:   "codex-r7-the-finished-check-and-a-quiet-party-retire-it",
			online: true,
			// The same, with the check that refused the request seen to its finish: the finish ends the last check
			// of the party, the caller has retired, and the quiet window runs from the finish.
			events: []string{"start i1", "begin old", "timeout old", "finish i1", "idle 6s", "begin new", "start new"},
			want: want{
				confirmed: []string{"new"},
				checks: map[string]checkWant{
					"i1":  {complete: true},
					"new": {active: true},
				},
			},
		},
		{
			name:   "codex-r7-a-retired-caller-starts-the-quiet-period",
			online: true,
			// The check ended while the caller still waited, so the quiet period starts when its wait ends; the later
			// request is confirmed once that period has passed.
			events: []string{"start i1", "begin old", "finish i1", "timeout old", "idle 6s", "begin new", "start new"},
			want: want{
				confirmed: []string{"new"},
				checks: map[string]checkWant{
					"i1":  {complete: true},
					"new": {active: true},
				},
			},
		},
		{
			name:   "codex-r7-the-quiet-boundary-drops-the-held-pre-run",
			online: true,
			// The offline answer was held for the refused request's start; the retirement drops it with the request, so
			// the new check starts from an empty answer list.
			events: []string{"begin old", "timeout old", "answer old offline notready", "idle 6s", "begin new", "start new"},
			want: want{
				confirmed: []string{"new"},
				checks:    map[string]checkWant{"new": {active: true}},
			},
		},
		{
			name:   "codex-r7-a-short-quiet-period-keeps-the-candidate",
			online: true,
			// Shorter than the window, the quiet period proves nothing: a start the request produced may still be
			// on its way, so the later request is not confirmed.
			events: []string{"begin old", "timeout old", "idle 1s", "begin new", "start new"},
			want: want{
				armed:   "new",
				pending: 1,
				checks:  map[string]checkWant{"new": {active: true}},
			},
		},
		{
			name:   "codex-r7-a-running-check-keeps-the-candidate",
			online: true,
			// The party is not quiet while a check of it runs, however long the caller waits.
			events: []string{"start i1", "begin old", "timeout old", "idle 6s", "begin new", "start new"},
			want: want{
				armed:   "new",
				pending: 1,
				checks: map[string]checkWant{
					"i1":  {active: true},
					"new": {active: true},
				},
			},
		},
		{
			name:   "kick-drops-the-running-check-and-the-chain",
			online: true,
			// A kick leaves no member behind: the check of that group can never end for this character, and a
			// re-invite to the same group must not inherit it as running. The dropped chain leaves no candidate, so
			// the next request is confirmed by its own start.
			events: []string{"start i1", "begin old", "timeout old", "kick", "roster", "idle 6s", "begin new", "start new"},
			want: want{
				confirmed: []string{"new"},
				checks: map[string]checkWant{
					"i1":  {active: false},
					"new": {active: true},
				},
			},
		},
		{
			name:   "a-failed-send-leaves-no-candidate",
			online: true,
			// The request never reached the core, so nothing can answer it and it must not count as a candidate: the
			// next request is confirmed by its own start without waiting out a quiet window.
			events: []string{"begin old", "drop old", "begin new", "start new"},
			want: want{
				confirmed: []string{"new"},
				checks:    map[string]checkWant{"new": {active: true}},
			},
		},
		{
			name:   "foreign-start-does-not-consume-the-request",
			online: true,
			events: []string{"begin old", "fstart i1", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks: map[string]checkWant{
					"i1":  {active: true},
					"old": {active: true},
				},
			},
		},
		{
			name:   "request-after-a-finished-instance-is-confirmed",
			online: true,
			events: []string{"start i1", "finish i1", "begin old", "start old"},
			want: want{
				confirmed: []string{"old"},
				checks: map[string]checkWant{
					"i1":  {complete: true},
					"old": {active: true},
				},
			},
		},
		{
			name:   "finish-with-no-request-is-an-event",
			online: true,
			events: []string{"finish i1"},
			want:   want{},
		},
		{
			name:   "a-full-check-answers-and-finishes",
			online: true,
			events: []string{"begin old", "start old", "answer old online ready", "finish old"},
			want: want{
				confirmed: []string{"old"},
				checks: map[string]checkWant{"old": {
					complete: true, answers: map[string]bool{"online": true},
				}},
			},
		},
		{
			name:   "old-and-new-checks-in-sequence",
			online: true,
			events: []string{
				"begin old", "start old", "answer old online ready", "finish old",
				"begin new", "start new", "answer new online notready", "finish new",
			},
			want: want{
				confirmed: []string{"old", "new"},
				checks: map[string]checkWant{
					"old": {complete: true, answers: map[string]bool{"online": true}},
					"new": {complete: true, answers: map[string]bool{"online": false}},
				},
			},
		},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			clock := time.Unix(1_800_000_000, 0)
			s := NewState()
			s.now = func() time.Time { return clock }
			s.PartyGUID = readyPartyGUID
			s.Index = 0
			s.RosterValid = true
			s.SelfGUID = self
			s.Order = []wire.GUID{self, online, offline, offline2}
			s.Members[self] = &Member{GUID: self, Name: "Self", Connected: true}
			s.Members[online] = &Member{GUID: online, Name: "Online", Connected: tc.online}
			s.Members[offline] = &Member{GUID: offline, Name: "Offline", Connected: false}
			s.Members[offline2] = &Member{GUID: offline2, Name: "Offline2", Connected: false}

			seq := map[string]uint64{}
			checks := map[string]*ReadyCheck{}
			for _, ev := range tc.events {
				f := strings.Fields(ev)
				switch f[0] {
				case "begin":
					got, err := s.BeginReadyCheck(0)
					if err != nil {
						t.Fatalf("%s: %v", ev, err)
					}
					seq[f[1]] = got
				case "begin-refused":
					if got, err := s.BeginReadyCheck(0); !errors.Is(err, ErrReadyCheckPending) || got != 0 {
						t.Fatalf("%s: seq=%d err=%v, want the pending refusal", ev, got, err)
					}
				case "timeout":
					q, ok := seq[f[1]]
					if !ok || q == 0 {
						t.Fatalf("%s: no request %q", ev, f[1])
					}
					s.CancelReadyCheck(q)
				case "start", "fstart":
					initiator := self
					if f[0] == "fstart" {
						initiator = online
					}
					s.ApplyReadyCheckStarted(ReadyCheckStarted{Index: 0, PartyGUID: readyPartyGUID, Initiator: initiator})
					checks[f[1]] = s.ReadyCheck
				case "answer":
					s.ApplyReadyCheckResponse(ReadyCheckResponse{
						PartyGUID: readyPartyGUID,
						Player:    guidOf[f[2]],
						Ready:     f[3] == "ready",
					})
				case "finish":
					s.ApplyReadyCheckCompleted(ReadyCheckCompleted{Index: 0, PartyGUID: readyPartyGUID})
				case "drop":
					q, ok := seq[f[1]]
					if !ok || q == 0 {
						t.Fatalf("%s: no request %q", ev, f[1])
					}
					s.DropReadyCheck(q)
				case "kick":
					s.ApplyKicked(0)
				case "roster":
					// A re-invite to the same group: the roster makes BeginReadyCheck applicable again.
					s.RosterValid = true
					s.InParty = true
				case "idle":
					d, err := time.ParseDuration(f[1])
					if err != nil {
						t.Fatalf("%s: %v", ev, err)
					}
					clock = clock.Add(d)
				default:
					t.Fatalf("%s: unknown event", ev)
				}
			}

			// Which request a check answers: exactly the listed labels, and only their own request.
			gotConfirmed := map[string]bool{}
			for label, rc := range checks {
				if rc.Requested != 0 {
					gotConfirmed[label] = true
					if want, ok := seq[label]; !ok || rc.Requested != want {
						t.Errorf("%s: check answers request %d, want its own request %d", label, rc.Requested, want)
					}
				}
			}
			for _, label := range tc.want.confirmed {
				if !gotConfirmed[label] {
					t.Errorf("%s: the check did not answer its request", label)
				}
			}
			for label := range gotConfirmed {
				if !contains(tc.want.confirmed, label) {
					t.Errorf("%s: the check answers a request it must not", label)
				}
			}

			// The chain: the outstanding requests, the waiting caller and the held pre-run packets.
			c := s.readyChainFor(readyPartyGUID)
			var pending int
			var armed string
			var held []string
			var heldFinish bool
			if c != nil {
				pending = c.pending
				for label, q := range seq {
					if q == c.armed {
						armed = label
					}
				}
				for _, a := range c.answers {
					held = append(held, nameOf[a.Player])
				}
				heldFinish = c.complete != nil
			}
			if pending != tc.want.pending {
				t.Errorf("pending %d, want %d", pending, tc.want.pending)
			}
			if armed != tc.want.armed {
				t.Errorf("armed %q, want %q", armed, tc.want.armed)
			}
			if len(held) != len(tc.want.held) {
				t.Fatalf("held answers %v, want %v", held, tc.want.held)
			}
			for i := range held {
				if held[i] != tc.want.held[i] {
					t.Fatalf("held answers %v, want %v", held, tc.want.held)
				}
			}
			if heldFinish != tc.want.heldFinish {
				t.Errorf("held finish %v, want %v", heldFinish, tc.want.heldFinish)
			}

			// The checks a start produced.
			for label, w := range tc.want.checks {
				rc, ok := checks[label]
				if !ok {
					t.Errorf("%s: no such start", label)
					continue
				}
				if rc.Active != w.active || rc.Complete != w.complete {
					t.Errorf("%s: active=%v complete=%v, want active=%v complete=%v",
						label, rc.Active, rc.Complete, w.active, w.complete)
				}
				got := map[string]bool{}
				for g, ready := range rc.Answers {
					got[nameOf[g]] = ready
				}
				if len(got) != len(w.answers) {
					t.Errorf("%s: answers %v, want %v", label, got, w.answers)
					continue
				}
				for name, ready := range w.answers {
					if r, ok := got[name]; !ok || r != ready {
						t.Errorf("%s: answers %v, want %v", label, got, w.answers)
						break
					}
				}
			}
		})
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
