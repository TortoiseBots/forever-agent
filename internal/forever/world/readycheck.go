package world

// The ready check as the playing character (#288): the leader sends CMSG_DO_READY_CHECK and every member's answer and
// the finish reach the session's event stream from handleParty. The core takes the start from the leader or an
// assistant (GroupHandler.cpp:584-605) and answers a refused one with nothing, so the method waits for the broadcast
// start before it returns.

import (
	"context"

	"github.com/pjerra/forever-agent/internal/forever/party"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// readyCheck starts a ready check and waits for the start the core broadcasts to the group, returning that start's
// check. This character must lead the group; a raid is allowed, as GroupHandler.cpp's leader-or-assistant rule is the
// raid's own. The answers and the finish arrive later as party events (ready_check_response,
// ready_check_completed); the returned check is the one a reader must wait on, never a later check of the party.
func (s *session) readyCheck(ctx context.Context) (*party.ReadyCheck, error) {
	const what = "ready_check"
	if err := s.raidLeaderRank(what); err != nil {
		return nil, err
	}
	partyGUID, index := s.party.PartyGUID, s.party.Index
	// The answers and a one-member finish the core sends before the start belong to the check asked for here, and
	// to no later one. A retry after a timed-out request is its own request: it gets its own number, so an earlier
	// request's start never confirms it.
	seq := s.party.BeginReadyCheck(index)
	if err := s.Send(wire.CMSGDoReadyCheck, party.BuildDoReadyCheck(index)); err != nil {
		s.party.CancelReadyCheck(seq)
		return nil, err
	}
	s.opts.logf("party: sent a ready check for %d member(s) (index %d)", len(s.party.Members), index)
	err := s.waitGroupConfirm(ctx, what, groupConfirmWait, func() bool {
		rc := s.party.ReadyCheckOf(partyGUID)
		return seq != 0 && rc != nil && rc.Requested == seq
	})
	if err != nil {
		// Keep the pending request armed so a late core start (with pre-start offline answers) still matches it;
		// the request keeps its number and a retry gets a new one.
		return nil, err
	}
	return s.party.ReadyCheckOf(partyGUID), nil
}
