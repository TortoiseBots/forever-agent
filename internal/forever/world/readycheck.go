package world

// The ready check as the playing character (#288): the leader sends CMSG_DO_READY_CHECK and every member's answer and
// the finish reach the session's event stream from handleParty. The core takes the start from the leader or an
// assistant (GroupHandler.cpp:584-605) and answers a refused one with nothing, so the method waits for the broadcast
// start before it returns.

import (
	"context"
	"fmt"

	"github.com/pjerra/forever-agent/internal/forever/party"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// readyCheck starts a ready check and waits for the start the core broadcasts to the group, returning that start's
// check. This character must lead the group; a raid is allowed, as GroupHandler.cpp's leader-or-assistant rule is the
// raid's own. The answers and the finish arrive later as party events (ready_check_response,
// ready_check_completed); the returned check is the one a reader must wait on, never a later check of the party.
// A wait that ends without the start retires the request (the core answers a start it refuses with nothing). A start
// that arrives afterwards may still be that request's, so a retry sent after the wait cannot be told apart from it
// and is reported as unconfirmed rather than confirmed by a start that may belong to the older request (see the
// party model's one rule). A request the core refused is retired once the party has been quiet for five seconds, so a
// call sent after that pause is confirmed by its own start (see the model's recovery boundary).
func (s *session) readyCheck(ctx context.Context) (*party.ReadyCheck, error) {
	const what = "ready_check"
	if err := s.raidLeaderRank(what); err != nil {
		return nil, err
	}
	partyGUID, index := s.party.PartyGUID, s.party.Index
	// The answers and a one-member finish the core sends before the start belong to the check asked for here, and
	// to no later one. One request per party is armed: a second call while this one waits is refused.
	seq, err := s.party.BeginReadyCheck(index)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if err := s.Send(wire.CMSGDoReadyCheck, party.BuildDoReadyCheck(index)); err != nil {
		s.party.CancelReadyCheck(seq)
		return nil, err
	}
	s.opts.logf("party: sent a ready check for %d member(s) (index %d)", len(s.party.Members), index)
	err = s.waitGroupConfirm(ctx, what, groupConfirmWait, func() bool {
		rc := s.party.ReadyCheckOf(partyGUID)
		return seq != 0 && rc != nil && rc.Requested == seq
	})
	if err != nil {
		// The core answers a refused start with nothing. The request stays in its party's chain, because a start
		// that arrives after the wait may still be its: retiring the caller keeps that start from being read as a
		// later request's confirmation.
		s.party.CancelReadyCheck(seq)
		return nil, err
	}
	return s.party.ReadyCheckOf(partyGUID), nil
}
