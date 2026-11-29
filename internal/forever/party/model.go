package party

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// MaxEvents bounds the group-event ring the model keeps for the command output.
const MaxEvents = 128

// MaxReadyChecks bounds the ready checks the model keeps: the parties this character is in (home and instance) plus
// slack for a group switch. A hostile server cannot grow the model with invented party GUIDs.
const MaxReadyChecks = 4

// MaxReadyChains bounds the parties whose ready-check requests the model tracks: the home and the instance group,
// with slack for a group switch. The bound keeps a party GUID a hostile server invented from growing the model.
const MaxReadyChains = 4

// readyIdleWindow is how long the party must stay quiet -- no check of it running, no request of it armed -- before
// the ready-check chain retires the requests whose start it never saw. The core decides a request on its next world
// tick and emits an accepted request's start at once, on the session's own connection, so no start a retired request
// produced can still be on its way after that long; the window is the five seconds the session gives a start before
// it reports the check unconfirmed.
const readyIdleWindow = 5 * time.Second

// EventKind names one group event.
type EventKind int

const (
	EventInvite EventKind = iota + 1
	EventInviteResult
	EventInviteDeclined
	EventJoined
	EventUpdate
	EventMemberState
	EventKicked
	EventLeft
	EventDestroyed
	EventLeaderChanged
	EventCommandResult
	EventLostInvite
	EventInvalidRoster
	EventUnexpectedRoster
	EventReadyCheckStarted
	EventReadyCheckResponse
	EventReadyCheckCompleted
)

// ReadyCheck is one ready check of one party: the core starts one per group state and broadcasts the answers until
// every member has one (Group.cpp:1472-1560). Answers keeps what each member said, Answered their order, so a
// reader can name who answered and who never did. Checks are keyed by PartyGUID (see State.ReadyCheckOf), so a home
// and an instance check never replace each other, and a reader that confirmed a start waits on that check object,
// never on whatever check happens to be the party's current one later.
type ReadyCheck struct {
	Active    bool
	Complete  bool
	Index     int8
	PartyGUID wire.GUID
	Initiator wire.GUID
	Duration  time.Duration
	// Requested is the sequence number of this client's ready-check request this check answers (see
	// BeginReadyCheck), and 0 when the start cannot answer a request without guessing: another member started it,
	// or more than one request of the party had no start seen yet (see the ready-check model).
	// A caller that asked for a check waits on its own number, never on whatever start arrives next.
	Requested uint64
	Answers   map[wire.GUID]bool
	Answered  []wire.GUID
}

// Counts returns how many of the recorded answers are ready and how many are not.
func (r *ReadyCheck) Counts() (ready, notReady int) {
	if r == nil {
		return 0, 0
	}
	for _, isReady := range r.Answers {
		if isReady {
			ready++
		}
	}
	return ready, len(r.Answers) - ready
}

// Event is one change the model made from a packet.
type Event struct {
	Kind      EventKind
	Text      string
	Operation uint8 // the PartyOperation of a command result
	Result    uint8 // the PartyResult of a command result
	Name      string
}

// State is the party the client believes it is in. It is bounded: at most MaxRaidMembers members, MaxEvents
// events and MaxLog-sized strings (the caller sanitises before printing).
//
// Trust: an update replaces the roster only after validateRoster accepts it and, when a transition is pending, the
// transition's consistency check passes; a rejected or unexpected one is counted, ends the party (RosterValid false,
// nothing actionable) and leaves the members it displaced only in Stale, a diagnostic copy. A member state merges
// only into a member the last accepted roster listed, so a hostile server cannot grow the model with states for
// unknown GUIDs. A state with Status == StatusOffline marks the member disconnected and merges nothing else (the
// server sends zeros there, GroupHandler.cpp:617-634).
type State struct {
	InParty   bool
	Raid      bool // the roster carries the group's raid flag (FlagRaid), whatever its size
	Destroyed bool
	// SelfGUID is the character's own GUID, set from the world's ThisIsYou create block. A roster without it is
	// not the client's party, so a hostile roster cannot make the client act as if it were.
	SelfGUID wire.GUID
	// RosterValid is true only for the last roster that passed validateRoster and the pending transition's check
	// (this character in it exactly once at MyIndex, a normal party type, a party GUID, no empty or duplicate GUIDs,
	// the leader listed, at most MaxRaidMembers). Party chat, member-stat requests, the uninvite and CMSG_LEAVE_GROUP
	// are gated on it: an invalid or unexpected snapshot clears it, so a stale roster is never acted on.
	RosterValid        bool
	LastInvalid        string // why the most recent roster was rejected, "" when it was valid
	LastUnexpected     string // why the most recent roster did not match the transition that produced it, "" when none
	InvalidRosters     int    // rejected rosters, counted
	UnexpectedRosters  int    // rosters that failed the transition's check, counted
	Flags              uint16
	Index              uint8
	Type               uint8
	MyIndex            int32
	PartyGUID          wire.GUID
	LeaderGUID         wire.GUID
	Sequence           uint32
	LeaderFactionGroup uint8
	HasLoot            bool
	Loot               LootSettings
	HasDifficulty      bool
	Difficulty         Difficulty
	Listed             int // members the last update listed
	// Stale is the last roster a rejected or unexpected update displaced: a diagnostic copy only. RosterValid is
	// false and Members is empty while it is set, so nothing acts on it; it exists to say what was dropped.
	Stale *Roster

	Members map[wire.GUID]*Member
	Order   []wire.GUID

	Invite *Invite
	// ReadyCheck is the most recently started ready check, nil before the first one. The check of a given party is
	// ReadyCheckOf: a start for another party (the home and the instance group are both broadcast to a member)
	// replaces the field but not that party's tracked check.
	ReadyCheck *ReadyCheck
	// checks holds one check per party, oldest start first, at most MaxReadyChecks of them.
	checks []*ReadyCheck
	// readyChains holds one chain per party this client asked for a ready check in: the requests whose start the
	// model has not seen, the armed one, and the pre-start packets held for the next start (see the model above).
	readyChains []*readyChain
	// readySeq numbers the requests. A start records the number of the request it answers in
	// ReadyCheck.Requested, and 0 when it cannot answer one without guessing.
	readySeq uint64
	// now is the clock the ready-check chain measures a quiet party with (see the model above). NewState sets it to
	// time.Now; the tests replace it, so a quiet period needs no wall-clock wait.
	now func() time.Time

	// pending is the first roster a transition must produce: the accepted invite's leader, or the name of an
	// outgoing invite the server confirmed. The first roster after the transition is checked against it, and a
	// roster that fails is "unexpected": not actionable, reported. This is a consistency check, not a defence
	// against a lying server (a server that lies can send a roster that matches).
	pending *pendingRoster

	// held is the roster that arrived before this character's own GUID was known: a character that logs in already
	// grouped gets SMSG_PARTY_UPDATE before its own create block (or the active-mover notice that names its GUID).
	// One roster is held (a newer one replaces it) and applied when SetSelf learns the GUID; it is not invalid.
	held *Update

	events []Event
	next   int

	Updates       int
	States        int
	OrphanStates  int
	PartialStates int
	// ReadyChecks counts the starts; ReadyCheckAnswers and ReadyCheckCompletes count the packets that follow.
	ReadyChecks         int
	ReadyCheckAnswers   int
	ReadyCheckCompletes int
	CommandResults      int
	Declines            int
	Kicks               int
	Destroys            int
	HeldRosters         int // rosters that arrived before this character's own GUID was known (applied by SetSelf)
	LeaderChanges       int
	Invites             int

	// Marks is the group's raid target icons, indexed by Mark: what the client shows and the mark commands read
	// back. The core sends one single update per change and the whole list on request (Group.cpp:820-852).
	Marks [8]wire.GUID
	// MarksKnown says a mark packet has been applied, so a reader can tell "no icons set" from "nothing heard yet".
	MarksKnown  bool
	MarkUpdates int // SMSG_SEND_RAID_TARGET_UPDATE_SINGLE packets applied (or refused for a bad symbol)
	MarkLists   int // SMSG_SEND_RAID_TARGET_UPDATE_ALL packets applied
}

// Roster is a diagnostic copy of a roster that was displaced. It is never actionable.
type Roster struct {
	LeaderGUID wire.GUID
	Members    []Member
}

// pendingRoster is what the first roster after a transition must contain: the inviter's GUID as the leader (an
// accepted invite), or the invited name somewhere in the roster (an outgoing invite the server confirmed).
type pendingRoster struct {
	leader wire.GUID
	name   string
	why    string
}

// The ready-check model
//
// INSTANCE. A ready-check instance is one Group::StartReadyCheck run in a group (Group.cpp:1472-1493). Seen from
// this client it is unseen (its start was never delivered: the character joined or reconnected during it), pre-run
// (offline members' answers, maybe the finish, no start yet), running (start seen, finish not) or finished. The core
// starts at most one instance per group at a time: StartReadyCheck returns silently while m_readyCheckStarted is set
// (Group.cpp:1474-1475), and HandleDoReadyCheckOpcode returns silently when the sender is not the leader or an
// assistant, or when the party index names no group (GroupHandler.cpp:584-605). An instance emits, in this order:
// the offline members' not-ready answers (Group.cpp:1543-1551); the finish, when marking them completed the check
// (the starter is marked without a packet, Group.cpp:1484-1486); the start; the online members' answers; the finish
// if it has not gone out yet (Group.cpp:1496-1511). The protocol carries no instance id. An instance is identified
// by its initiator and its place in the party's start order: instances of one party are serialized on the wire, so
// a packet belongs to the newest start of its party that precedes it. A packet seen before any start of the party is
// the pre-run of the instance this client's own request produces only when it has the pre-run's shape -- a not-ready
// answer of a member the roster holds offline, or the finish while no member but this one is connected; any other
// pre-start packet is the tail of an instance whose start this client never saw (it joined or reconnected during
// it), and the start that follows cannot make that tail its check's. Both pre-run shapes are judged from the last
// roster's Connected bits, the same trust the roster already carries: a roster that lags a member's disconnect or
// reconnect can misclassify one packet.
//
// REQUEST. A request is one CMSG_DO_READY_CHECK this client sent (BeginReadyCheck). It is armed while its caller
// waits, then answered (a start is attributed to it), retired (its wait ended without a start, CancelReadyCheck), or
// settled (a start of its party consumed it without answering its caller). The core handles one connection's
// packets in send order and refuses a request silently -- it has no refusal packet -- so a start with
// initiator == self answers one of the requests sent before it, and which one is not observable: the accepted
// request and the refused ones look the same. (The only explicit refusal is the client's own, for a second armed
// request.)
// THE ONE RULE: a start consumes exactly one of the requests of its party, and it answers a caller only at the
// ordering boundary: that start arrives with one request left unaccounted for (pending == 1). Starts are delivered
// in the order their requests were accepted, so once every older request's start has been seen no older request can
// still produce one, and the arriving start can only be that sole request's. With two or more requests unaccounted
// for the start may answer any of them, so it answers none: the caller is told the check was not confirmed instead
// of being handed an older request's check, and every request whose start the model has not seen stays a candidate
// -- one start settles one of them, never the rest (until a quiet boundary retires them, see RECOVERY). Requests and
// instances are keyed by party, so a home check and an instance check never mix.
//
// RECOVERY. Nothing on the wire tells a request the core refused from one it accepted and answered: the only
// evidence is a start, and a refused request never gets one. A candidate left by a silent refusal would therefore
// stay forever, each later request raising the count to two and its start lowering it back to one without answering
// its caller. The model retires such requests at the party's quiet boundary. The party is quiet when no check of it
// runs and no request of it is armed; quiet begins when the last of those ends (a caller's wait ended, or a check's
// finish ended the instance) and a start or an armed request breaks it. Once the party has been quiet for
// readyIdleWindow, no start a request sent before that boundary produced can still be on its way: the core decides a
// request on its next world tick and emits an accepted one's start at once, on this session's own connection, so
// only a stalled connection or a stalled world tick could hold one longer -- and such a connection delivers the next
// request no better. The session handles every packet its readers already delivered before it arms a request, so a
// start waiting in the session's queue never counts as a quiet party. A world tick stalled longer than the caller's
// wait plus this window is the known limit: its start can arrive after the boundary and be read as the next request's
// confirmation; the check reported is still a real check of the same party. The next BeginReadyCheck retires every
// request whose start the model has not seen, with the held pre-run packets, and arms its own. A party change drops
// the chain with its candidates (dropReadyChains) and needs no boundary.
type readyChain struct {
	party    wire.GUID
	index    int8                 // the party index the requests named (the roster's group category)
	pending  int                  // requests of this party sent whose start the model has not seen
	armed    uint64               // the request whose caller still waits; 0 once its wait ended
	answers  []ReadyCheckResponse // held not-ready answers of offline members
	complete *ReadyCheckCompleted // held finish of the same pre-run
	tail     bool                 // a packet of an instance whose start was never seen is in progress
	quiet    time.Time            // when the party became quiet with requests unaccounted for (see RECOVERY); zero until then
}

// NewState returns an empty party.
func NewState() *State {
	return &State{Members: make(map[wire.GUID]*Member, MaxPartyMembers), events: make([]Event, 0, MaxEvents), now: time.Now}
}

// clock returns the state's clock: the wall clock unless a test replaced it.
func (s *State) clock() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

func (s *State) addEvent(e Event) {
	if len(s.events) < MaxEvents {
		s.events = append(s.events, e)
		return
	}
	s.events[s.next] = e
	s.next = (s.next + 1) % MaxEvents
}

// Events returns the retained events, oldest first.
func (s *State) Events() []Event {
	if len(s.events) < MaxEvents {
		return append([]Event(nil), s.events...)
	}
	out := make([]Event, 0, MaxEvents)
	out = append(out, s.events[s.next:]...)
	out = append(out, s.events[:s.next]...)
	return out
}

// SetSelf records the character's own GUID, from the ThisIsYou create block (or the active-mover notice). A roster
// is only valid once this is known, so a roster that arrived earlier was held (applyUpdate) and is applied here.
func (s *State) SetSelf(guid wire.GUID) {
	if guid.IsZero() {
		return
	}
	s.SelfGUID = guid
	held := s.held
	if held == nil {
		return
	}
	s.held = nil
	s.apply(*held)
}

// DropHeld discards a roster held before this character's own GUID was known and reports whether one was held. A map
// change calls it: a roster read before SMSG_NEW_WORLD belongs to the map the character left, and the server sends
// the party update again for the new map (docs/forever/MAPCHANGE-R1-NOTES.md), so applying the old snapshot would
// make the new map's model act on a stale group.
func (s *State) DropHeld() bool {
	if s.held == nil {
		return false
	}
	s.held = nil
	return true
}

// validateRoster checks a roster before it can become actionable. It returns "" for a valid roster, else the reason.
// Every field it checks is one Group::SendUpdateToPlayer writes from the group's own state: PartyType is
// GROUP_TYPE_NORMAL for a created group and GROUP_TYPE_NONE only in SendUpdateDestroyGroupToPlayer alongside the
// destroyed flag (Group.cpp:855-857, :927-940); PartyGUID is the group's m_guid, set in Create (Group.cpp:150);
// MyIndex is the written member slot's position in the list and -1 only when the player has no slot, which
// SendUpdateToPlayer never sends because it returns first (Group.cpp:843-849, :862-875). The remaining rules are
// this package's: no empty or duplicate GUIDs, this character present exactly once at MyIndex, the leader listed.
func (s *State) validateRoster(u Update) string {
	if len(u.Members) > MaxRaidMembers {
		return fmt.Sprintf("%d members is over the raid limit of %d", len(u.Members), MaxRaidMembers)
	}
	if u.Type != GroupTypeNormal {
		return fmt.Sprintf("party type %d is not a normal group", u.Type)
	}
	if u.PartyGUID.IsZero() {
		return "the party GUID is empty"
	}
	seen := make(map[wire.GUID]bool, len(u.Members))
	for i := range u.Members {
		g := u.Members[i].GUID
		if g.IsZero() {
			return fmt.Sprintf("member %d has an empty GUID", i+1)
		}
		if seen[g] {
			return fmt.Sprintf("member %d repeats a GUID", i+1)
		}
		seen[g] = true
	}
	if s.SelfGUID.IsZero() {
		return "this character's own GUID is not known yet"
	}
	if !seen[s.SelfGUID] {
		return "this character's own GUID is not in the roster"
	}
	if int(u.MyIndex) < 0 || int(u.MyIndex) >= len(u.Members) {
		return fmt.Sprintf("MyIndex %d is outside the %d member(s)", u.MyIndex, len(u.Members))
	}
	if u.Members[u.MyIndex].GUID != s.SelfGUID {
		return fmt.Sprintf("member %d (MyIndex) is not this character", u.MyIndex+1)
	}
	if !seen[u.LeaderGUID] {
		return "the leader GUID is not in the roster"
	}
	return ""
}

// rosterConsistency applies the pending transition's check to the first roster after it and consumes the
// expectation. A roster that fails is "unexpected": the caller ends the party and reports it. This is a consistency
// check (does the roster belong to the transition the client made?), not a defence against a lying server: a
// server that lies can send a roster that matches.
func (s *State) rosterConsistency(u Update) string {
	p := s.pending
	if p == nil {
		return ""
	}
	if !p.leader.IsZero() {
		s.pending = nil
		if u.LeaderGUID != p.leader {
			return p.why + ": the leader is not the inviter"
		}
		return ""
	}
	if p.name == "" {
		s.pending = nil
		return ""
	}
	for i := range u.Members {
		if strings.EqualFold(u.Members[i].Name, p.name) {
			s.pending = nil
			return ""
		}
	}
	if len(u.Members) == 1 {
		// The group the server creates when the invite goes out: a roster naming this character alone (the live
		// run's first roster: type normal, MyIndex 0, one member). The invitee has not answered yet, so the roster
		// is consistent with the transition and the check stays armed for the next one.
		return ""
	}
	s.pending = nil
	return p.why + ": the invited name is not in the roster"
}

// rejectRoster ends the party on a roster the client cannot act on. The members the last accepted roster held are
// kept only in Stale, a diagnostic copy; Members is emptied and RosterValid is false, so every outbound party action
// that is gated on it stops.
func (s *State) rejectRoster(reason string) {
	if s.RosterValid {
		s.Stale = &Roster{LeaderGUID: s.LeaderGUID, Members: s.SnapshotOf()}
	}
	s.InParty = false
	s.Raid = false
	s.RosterValid = false
	s.Members = make(map[wire.GUID]*Member, MaxPartyMembers)
	s.Order = nil
	s.LeaderGUID = wire.EmptyGUID
}

// ApplyUpdate merges SMSG_PARTY_UPDATE and reports whether it produced a valid, modelled roster. A destroyed update
// ends the party. A roster that fails validateRoster, or the pending transition's check, is counted, ends the party
// (see rejectRoster) and is reported: a hostile or stale roster must not make the client act on a group that is not
// its own. A raid-sized roster is validated by the same rules and modelled like a party, up to MaxRaidMembers;
// Raid is the roster's raid flag (FlagRaid), not the member count.
func (s *State) ApplyUpdate(u Update) bool {
	s.Updates++
	return s.apply(u)
}

// apply is ApplyUpdate's body once the update is counted.
func (s *State) apply(u Update) bool {
	s.Listed = len(u.Members)
	if u.Flags&FlagDestroyed != 0 {
		s.Destroys++
		s.markDestroyed("group destroyed update")
		return false
	}
	if s.SelfGUID.IsZero() {
		// Logging in already grouped: the roster comes before anything names this character's GUID. Hold it (one,
		// replaced by a newer one) instead of calling it invalid; SetSelf applies it.
		held := u
		s.held = &held
		s.HeldRosters++
		return false
	}
	if reason := s.validateRoster(u); reason != "" {
		s.InvalidRosters++
		s.LastInvalid = reason
		s.LastUnexpected = ""
		s.pending = nil
		s.rejectRoster(reason)
		s.addEvent(Event{Kind: EventInvalidRoster, Text: "invalid roster: " + reason})
		return false
	}
	if reason := s.rosterConsistency(u); reason != "" {
		s.UnexpectedRosters++
		s.LastInvalid = ""
		s.LastUnexpected = reason
		s.rejectRoster(reason)
		s.addEvent(Event{Kind: EventUnexpectedRoster, Text: "unexpected roster: " + reason})
		return false
	}
	s.LastUnexpected = ""
	s.Destroyed = false
	s.RosterValid = true
	s.LastInvalid = ""
	s.Stale = nil
	s.Flags = u.Flags
	s.Index = u.Index
	s.Type = u.Type
	s.MyIndex = u.MyIndex
	if s.PartyGUID != u.PartyGUID {
		// A roster of another group is another group's icon list: the slots cannot carry over. The ready checks are
		// keyed by party, so both groups' checks stay tracked: the core broadcasts a check to every member, whichever
		// of the member's groups is active (Group.cpp:975-985). Until the roster named the other group its start
		// could not be keyed to it, which is why an unmatched finish is never applied to a later start.
		s.clearMarks()
	}
	s.PartyGUID = u.PartyGUID
	s.LeaderGUID = u.LeaderGUID
	s.Sequence = u.Sequence
	s.LeaderFactionGroup = u.LeaderFactionGroup
	s.HasLoot = u.HasLoot
	if u.HasLoot {
		s.Loot = u.Loot
	}
	s.HasDifficulty = u.HasDifficulty
	if u.HasDifficulty {
		s.Difficulty = u.Difficulty
	}
	s.Raid = u.Flags&FlagRaid != 0
	old := s.Members
	members := make(map[wire.GUID]*Member, len(u.Members))
	order := make([]wire.GUID, 0, len(u.Members))
	for i := range u.Members {
		entry := u.Members[i]
		m := entry
		m.Assistant = m.Flags&FlagAssistant != 0
		if prev, ok := old[m.GUID]; ok && prev.Full {
			// Keep what a full state taught us about health, power, level and position.
			m.Full = prev.Full
			m.Status = prev.Status
			m.Level = prev.Level
			m.Health = prev.Health
			m.MaxHealth = prev.MaxHealth
			m.PowerType = prev.PowerType
			m.CurrentPower = prev.CurrentPower
			m.MaxPower = prev.MaxPower
			m.ZoneID = prev.ZoneID
			m.X, m.Y, m.Z = prev.X, prev.Y, prev.Z
			m.VehicleSeat = prev.VehicleSeat
			m.Auras = prev.Auras
		}
		members[m.GUID] = &m
		order = append(order, m.GUID)
	}
	s.InParty = true // a valid roster always lists this character
	s.Members = members
	s.Order = order
	s.addEvent(Event{Kind: EventUpdate, Text: fmt.Sprintf("%d member(s), leader %s", len(order), memberName(s.LeaderName()))})
	return true
}

// ApplyMemberState merges a full member state into a listed member. It returns false (and counts the state) when
// the roster does not hold the GUID: the update is the authority on who is in the party.
func (s *State) ApplyMemberState(ms MemberState) bool {
	s.States++
	if !s.InParty || !s.RosterValid {
		s.OrphanStates++
		return false
	}
	m, ok := s.Members[ms.GUID]
	if !ok {
		s.OrphanStates++
		return false
	}
	if ms.Status == StatusOffline {
		m.Connected = false
		m.Full = false
		s.addEvent(Event{Kind: EventMemberState, Text: "offline"})
		return true
	}
	m.Full = true
	// A state that is not the offline one is a member the party still has: the flag the roster updates carry can go
	// stale when a bot logs out and back in (a likely reading of Run B's ten-minute stall, 2026-11-24; the run log has
	// no roster dump, so the cause is not proven).
	m.Connected = true
	m.Status = ms.Status
	m.Level = ms.Level
	m.Health = ms.Health
	m.MaxHealth = ms.MaxHealth
	m.PowerType = ms.PowerType
	m.CurrentPower = ms.CurrentPower
	m.MaxPower = ms.MaxPower
	m.ZoneID = ms.ZoneID
	m.X, m.Y, m.Z = ms.X, ms.Y, ms.Z
	m.VehicleSeat = ms.VehicleSeat
	m.Auras = ms.Auras
	s.addEvent(Event{Kind: EventMemberState, Text: fmt.Sprintf("%s %d/%d hp, %d/%d power, level %d", memberName(m.Name), ms.Health, ms.MaxHealth, ms.CurrentPower, ms.MaxPower, ms.Level)})
	return true
}

// ApplyMarkSingle merges one raid target update. A non-empty target is first cleared from every other icon, as
// Group::SetTargetIcon does before it stores the new slot (Group.cpp:825-831): the core sends its own clear updates
// for the old icon, but a target must never show two icons even if one of them is lost. A symbol outside 0..7 is
// counted and refused (SetTargetIcon drops it too, Group.cpp:822-823).
func (s *State) ApplyMarkSingle(u MarkUpdate) bool {
	s.MarkUpdates++
	if u.Mark < MarkStar || u.Mark > MarkSkull {
		return false
	}
	if !u.Target.IsZero() {
		for i := range s.Marks {
			if Mark(i) != u.Mark && s.Marks[i] == u.Target {
				s.Marks[i] = wire.EmptyGUID
			}
		}
	}
	s.Marks[u.Mark] = u.Target
	s.MarksKnown = true
	return true
}

// ApplyMarkAll replaces every icon with the full list: the answer to a list request is the group's whole target
// state, so a slot the list omits (or names empty) is not set.
func (s *State) ApplyMarkAll(l MarkList) bool {
	s.MarkLists++
	for _, e := range l.Marks {
		if e.Mark < MarkStar || e.Mark > MarkSkull {
			return false
		}
	}
	var marks [MaxMarks]wire.GUID
	for _, e := range l.Marks {
		marks[e.Mark] = e.Target
	}
	s.Marks = marks
	s.MarksKnown = true
	return true
}

// MarkOf returns the icon a target holds.
func (s *State) MarkOf(guid wire.GUID) (Mark, bool) {
	if guid.IsZero() {
		return 0, false
	}
	for i := range s.Marks {
		if s.Marks[i] == guid {
			return Mark(i), true
		}
	}
	return 0, false
}

// clearMarks forgets every icon: the icons belong to one group, so the group's end drops them with it.
func (s *State) clearMarks() {
	s.Marks = [MaxMarks]wire.GUID{}
	s.MarksKnown = false
}

// ApplyInvite stores an incoming invite.
func (s *State) ApplyInvite(inv Invite) {
	s.Invites++
	stored := inv
	s.Invite = &stored
	s.addEvent(Event{Kind: EventInvite, Name: inv.InviterName, Text: fmt.Sprintf("from %s", inv.InviterName)})
}

// AcceptInvite answers the stored invite: it forgets it and arms the transition check, so the first roster after
// the accept must name the inviter as its leader. It returns the inviter's GUID and false when nothing is pending.
func (s *State) AcceptInvite() (wire.GUID, bool) {
	inv := s.Invite
	if inv == nil {
		return wire.EmptyGUID, false
	}
	s.Invite = nil
	s.pending = &pendingRoster{leader: inv.InviterGUID, why: "the accepted invite"}
	return inv.InviterGUID, true
}

// ClearInvite forgets the stored invite, after it was accepted, declined or answered.
func (s *State) ClearInvite() { s.Invite = nil }

// ApplyDeclined records SMSG_GROUP_DECLINE.
func (s *State) ApplyDeclined(name string) {
	s.Declines++
	s.Invite = nil
	// A decline answers the invite, so no roster will follow it: the outgoing invite's expectation is dropped.
	if s.pending != nil && s.pending.name != "" && strings.EqualFold(s.pending.name, name) {
		s.pending = nil
	}
	s.addEvent(Event{Kind: EventInviteDeclined, Name: name, Text: name + " declined"})
}

// ApplyKicked records SMSG_GROUP_UNINVITE.
func (s *State) ApplyKicked(reason uint8) {
	s.Kicks++
	s.InParty = false
	s.RosterValid = false
	s.LastInvalid = ""
	s.LastUnexpected = ""
	s.pending = nil
	s.held = nil
	s.Stale = nil
	s.Members = make(map[wire.GUID]*Member, MaxPartyMembers)
	s.Order = nil
	if rc := s.ReadyCheckOf(s.PartyGUID); rc != nil {
		// The kicked character is no longer a member, so the check of this group can have no further answer or
		// finish for it. A re-invite to the same group (its GUID is unchanged) must not inherit a running check.
		rc.Active = false
	}
	// The requests this client sent to the group it was kicked from can never be answered by a start of that group.
	s.dropReadyChains(s.PartyGUID)
	s.clearMarks()
	s.addEvent(Event{Kind: EventKicked, Text: fmt.Sprintf("kicked (reason %d)", reason)})
}

// ApplyDestroyed records SMSG_GROUP_DESTROYED.
func (s *State) ApplyDestroyed() {
	s.Destroys++
	s.markDestroyed("SMSG_GROUP_DESTROYED")
}

func (s *State) markDestroyed(why string) {
	s.Destroyed = true
	s.InParty = false
	s.Raid = false
	s.RosterValid = false
	s.LastInvalid = ""
	s.LastUnexpected = ""
	s.pending = nil
	// The group the held roster named no longer exists; applying it when this character's GUID arrives would put
	// the model in a party the server has destroyed.
	s.held = nil
	s.Stale = nil
	s.Members = make(map[wire.GUID]*Member, MaxPartyMembers)
	s.Order = nil
	s.LeaderGUID = wire.EmptyGUID
	if rc := s.ReadyCheckOf(s.PartyGUID); rc != nil {
		// The group that ran this check is gone; nothing will broadcast its finish, so the check is history.
		rc.Active = false
	}
	// The destroyed party was the one this client asked for a check in; its requests and held packets can no
	// longer be answered by a start of that party.
	s.dropReadyChains(s.PartyGUID)
	s.clearMarks()
	s.addEvent(Event{Kind: EventDestroyed, Text: why})
}

// ApplyLeaderChanged records SMSG_GROUP_NEW_LEADER. Names compare case-insensitively, as the rest of the party
// code does (the server's player-name lookup normalises first, ObjectAccessor.cpp:89-97).
func (s *State) ApplyLeaderChanged(l LeaderChanged) {
	s.LeaderChanges++
	if s.LeaderGUID != wire.EmptyGUID {
		// The packet carries the name, not the GUID; find the member by name to keep the model's leader GUID right.
		for _, m := range s.Members {
			if strings.EqualFold(m.Name, l.Name) {
				s.LeaderGUID = m.GUID
				break
			}
		}
	}
	s.addEvent(Event{Kind: EventLeaderChanged, Name: l.Name, Text: "leader is now " + l.Name})
}

// ErrReadyCheckPending refuses a second ready-check request while the party's own is still armed: one caller waits
// per party, so a second request cannot be told apart from the first in the answer. The caller retries after its
// wait ended (CancelReadyCheck).
var ErrReadyCheckPending = errors.New("a ready check request is still unresolved")

// ErrReadyCheckNoParty refuses a request without a valid roster: there is no group to ask for a check.
var ErrReadyCheckNoParty = errors.New("no valid party roster")

// BeginReadyCheck records that this client asked the core for a ready check, in the party at the given party index,
// and returns the request's sequence number. The request joins its party's chain: it becomes armed for its caller
// and pending until a start of the party is seen. The pre-start packets that follow are held for that start (see
// ApplyReadyCheckResponse). A party that has been quiet for readyIdleWindow retires the requests whose start the
// model never saw before this one is armed (see RECOVERY in the model above).
func (s *State) BeginReadyCheck(index uint8) (uint64, error) {
	if !s.RosterValid || s.PartyGUID.IsZero() {
		return 0, ErrReadyCheckNoParty
	}
	if c := s.readyChainFor(s.PartyGUID); c != nil && c.armed != 0 {
		return 0, ErrReadyCheckPending
	}
	s.readySeq++
	c := s.armReadyChain(s.PartyGUID, int8(index))
	if c.pending > 0 && !c.quiet.IsZero() && !s.readyCheckRunning(c.party) &&
		s.clock().Sub(c.quiet) >= readyIdleWindow {
		// The party has been quiet long enough: no start a request sent before this boundary produced can still be
		// on its way, so the requests the model never saw a start for were refused and are retired with the packets
		// held for them.
		c.pending = 0
		c.answers, c.complete, c.tail = nil, nil, false
	}
	c.quiet = time.Time{}
	c.pending++
	c.armed = s.readySeq
	return s.readySeq, nil
}

// CancelReadyCheck retires the request with the given sequence number: its wait ended without a start. The request
// stays pending, because a start it produced may still be on the way; it is settled by the next start of its party or
// by the party's quiet boundary (see RECOVERY in the model above), and until then it is one more request a start
// might answer. With no check of the party running, the caller's retirement starts the party's quiet period.
func (s *State) CancelReadyCheck(seq uint64) {
	for _, c := range s.readyChains {
		if c.armed == seq {
			c.armed = 0
			if c.pending > 0 && !s.readyCheckRunning(c.party) && c.quiet.IsZero() {
				c.quiet = s.clock()
			}
			return
		}
	}
}

// DropReadyCheck forgets the request with the given sequence number because nothing was written: its send failed
// before the core could see it, so no start can ever answer it and it must not stay a candidate a later start might
// be read as. Unlike a retired request it leaves its party's chain at once. The party can be quiet again after the
// drop, so with other requests still unaccounted for the quiet period starts here (see RECOVERY in the model above).
func (s *State) DropReadyCheck(seq uint64) {
	for _, c := range s.readyChains {
		if c.armed == seq {
			c.armed = 0
			if c.pending > 0 {
				c.pending--
			}
			if c.pending > 0 && !s.readyCheckRunning(c.party) && c.quiet.IsZero() {
				c.quiet = s.clock()
			}
			return
		}
	}
}

// readyCheckRunning reports whether the model holds a running check of the party.
func (s *State) readyCheckRunning(party wire.GUID) bool {
	rc := s.ReadyCheckOf(party)
	return rc != nil && rc.Active
}

// readyChainFor returns the party's request chain, or nil when the model tracks none.
func (s *State) readyChainFor(party wire.GUID) *readyChain {
	for _, c := range s.readyChains {
		if c.party == party {
			return c
		}
	}
	return nil
}

// armReadyChain returns the party's chain, creating it (bounded) when the party has none.
func (s *State) armReadyChain(party wire.GUID, index int8) *readyChain {
	if c := s.readyChainFor(party); c != nil {
		c.index = index
		return c
	}
	if len(s.readyChains) >= MaxReadyChains {
		s.readyChains = s.readyChains[1:]
	}
	c := &readyChain{party: party, index: index}
	s.readyChains = append(s.readyChains, c)
	return c
}

// dropReadyChains forgets every request of a party, for a group this character has left or lost.
func (s *State) dropReadyChains(party wire.GUID) {
	kept := s.readyChains[:0]
	for _, c := range s.readyChains {
		if c.party != party {
			kept = append(kept, c)
		}
	}
	s.readyChains = kept
}

// ReadyCheckOf returns the check of the given party, or nil when the model saw none. Checks are keyed by party, so a
// start in the home group never displaces the instance group's check or the other way round.
func (s *State) ReadyCheckOf(partyGUID wire.GUID) *ReadyCheck {
	for _, rc := range s.checks {
		if rc.PartyGUID == partyGUID {
			return rc
		}
	}
	return nil
}

// storeReadyCheck makes rc the party's current check, forgetting a previous check for the same party (a new start
// replaces it) and the oldest check when the bound is reached. The check just stored is never the one dropped.
func (s *State) storeReadyCheck(rc *ReadyCheck) {
	for i, c := range s.checks {
		if c.PartyGUID == rc.PartyGUID {
			s.checks = append(s.checks[:i], s.checks[i+1:]...)
			break
		}
	}
	if len(s.checks) >= MaxReadyChecks {
		drop := 0
		if s.checks[0].PartyGUID == s.PartyGUID {
			// Keep the check of the party the roster currently names; the next-oldest is the diagnostic history.
			drop = 1
		}
		s.checks = append(s.checks[:drop], s.checks[drop+1:]...)
	}
	s.checks = append(s.checks, rc)
}

// ApplyReadyCheckStarted records SMSG_READY_CHECK_STARTED: a new instance of the party's check replaces that
// party's last check and opens a fresh answer list. The core starts at most one instance per group at a time
// (Group.cpp:1474-1475), so a start is the party's next instance in order. A start with this client's own initiator
// consumes exactly one request of the party's chain; it answers that request only when it is the sole one whose
// start the model has not seen (see the one rule above), and an ambiguous start leaves the rest of the requests as
// candidates, so a caller whose start may still arrive keeps waiting. The held pre-run packets belong to this
// instance and are applied to the new check; the ones read as another instance's tail (see ApplyReadyCheckResponse)
// never enter it.
func (s *State) ApplyReadyCheckStarted(r ReadyCheckStarted) {
	s.ReadyChecks++
	rc := &ReadyCheck{
		Active:    true,
		Index:     r.Index,
		PartyGUID: r.PartyGUID,
		Initiator: r.Initiator,
		Duration:  r.Duration,
		Answers:   make(map[wire.GUID]bool, MaxPartyMembers),
	}
	s.storeReadyCheck(rc)
	s.ReadyCheck = rc
	if c := s.readyChainFor(r.PartyGUID); c != nil {
		// A check of the party runs from this start on: the party is not quiet until it ends.
		c.quiet = time.Time{}
		if r.Initiator == s.SelfGUID && r.Index == c.index && c.pending > 0 {
			// The start answers exactly one of this client's requests sent before it, and names none of them. It
			// answers a caller only at the ordering boundary: one request left, so every older request has already
			// produced a start the model saw and the request that remains is the armed one's. Otherwise it settles
			// one request without answering any caller, and every other request stays a candidate: an older start
			// the model has not seen yet may still arrive, so the caller keeps waiting.
			if c.pending == 1 && c.armed != 0 {
				rc.Requested = c.armed
				c.armed = 0
			}
			c.pending--
			for _, a := range c.answers {
				s.recordReadyResponse(rc, a)
			}
			if c.complete != nil {
				rc.Active = false
				rc.Complete = true
			}
		}
		// Whatever the held packets were, the start opens a new instance: they can only have belonged to an
		// earlier one, and the next pre-start packet starts a new pre-run.
		c.answers, c.complete, c.tail = nil, nil, false
	}
	s.addEvent(Event{Kind: EventReadyCheckStarted, Text: "ready check started"})
}

// readyPreRunResponse reports whether an answer can belong to the pre-run this client's own request produces. The
// core's pre-run is SetOfflineMembersReadyChecked, which broadcasts Ready=false for each member it finds offline
// (Group.cpp:1543-1551); the starter is marked without a packet. So a pre-run answer is a not-ready answer of a
// member the roster holds offline. A ready answer, this character's own, or an unknown member's cannot be one.
func (s *State) readyPreRunResponse(r ReadyCheckResponse) bool {
	if !s.RosterValid || r.Ready || r.Player == s.SelfGUID {
		return false
	}
	m, ok := s.Members[r.Player]
	return ok && !m.Connected
}

// readyPreRunFinish reports whether the core's StartReadyCheck can finish an instance before broadcasting its start:
// it marks the offline members first and the starter last, and EndReadyCheck runs as soon as every member is marked
// (Group.cpp:1484-1486), so the finish precedes the start only when no member other than the starter is online. A
// finish that arrives before a start and does not meet this is another instance's.
func (s *State) readyPreRunFinish() bool {
	if !s.RosterValid {
		return false
	}
	for _, m := range s.Members {
		if m.GUID != s.SelfGUID && m.Connected {
			return false
		}
	}
	return true
}

// ApplyReadyCheckResponse records SMSG_READY_CHECK_RESPONSE. An answer merges into its party's running instance;
// with none, it is held only when it has the shape of the pre-run of the instance this client's own request will
// start. Any other answer before a start is the tail of an instance whose start this client never saw (it joined or
// reconnected during that instance); it drops the held pre-run and keeps the rest of the tail out until the tail's
// finish. The held finish is dropped by an answer that follows it: a pre-run's answers precede its finish, so that
// finish was an earlier instance's and so were the held answers before it.
func (s *State) ApplyReadyCheckResponse(r ReadyCheckResponse) {
	s.ReadyCheckAnswers++
	text := "not ready"
	if r.Ready {
		text = "ready"
	}
	name := ""
	if m, ok := s.Members[r.Player]; ok {
		name = m.Name
	}
	s.addEvent(Event{Kind: EventReadyCheckResponse, Text: text, Name: name})
	if rc := s.ReadyCheckOf(r.PartyGUID); rc != nil && rc.Active {
		s.recordReadyResponse(rc, r)
		return
	}
	c := s.readyChainFor(r.PartyGUID)
	if c == nil || c.pending == 0 {
		return // no request of this party to hold it for: the packet is an event only
	}
	if c.complete != nil {
		c.complete = nil
		c.answers = nil
	}
	if c.tail || !s.readyPreRunResponse(r) {
		c.answers = nil
		c.tail = true
		return
	}
	if len(c.answers) < MaxRaidMembers {
		c.answers = append(c.answers, r)
	}
}

// recordReadyResponse merges one answer into a check, bounded to the roster and to MaxRaidMembers.
func (s *State) recordReadyResponse(rc *ReadyCheck, r ReadyCheckResponse) {
	// A valid roster bounds the answers to its members; the raid bound also keeps a hostile server from growing the
	// map with unknown GUIDs when no roster is held.
	if s.RosterValid {
		if _, ok := s.Members[r.Player]; !ok {
			return
		}
	}
	if _, seen := rc.Answers[r.Player]; !seen {
		if len(rc.Answers) >= MaxRaidMembers {
			return
		}
		rc.Answered = append(rc.Answered, r.Player)
	}
	rc.Answers[r.Player] = r.Ready
}

// ApplyReadyCheckCompleted records SMSG_READY_CHECK_COMPLETED. It reports whether a tracked check ended. A finish
// ends the running instance of its party and nothing else: it never clears or settles a request, because a request
// armed before this finish arrived may have been accepted the moment that instance ended, with its start still on
// the way. With no running instance the finish is an instance's last packet:
//   - while the model holds the tail of an instance whose start it never saw, the finish ends that tail; the tail's
//     answers were never held, and the next packets may be this client's own pre-run;
//   - otherwise it can be the pre-run finish of the instance this client's request will start, but only when the
//     group's shape allows it (no member other than this one is online, see readyPreRunFinish); then it is held for
//     the start. Any other finish is an instance this client never saw start, and it also discards the held answers
//     that preceded it (a pre-run's answers precede its finish, so they belonged to that instance).
//
// With no check of the party left running and no request armed, the finish starts the party's quiet period, which
// retires the requests whose start the model never saw (see RECOVERY in the model above).
func (s *State) ApplyReadyCheckCompleted(r ReadyCheckCompleted) bool {
	s.ReadyCheckCompletes++
	applied := false
	if rc := s.ReadyCheckOf(r.PartyGUID); rc != nil && rc.Active {
		rc.Active = false
		rc.Complete = true
		applied = true
	} else if c := s.readyChainFor(r.PartyGUID); c != nil && c.pending > 0 {
		switch {
		case c.tail:
			// The unseen instance ends here; none of its packets were this client's check's.
			c.tail = false
			c.answers, c.complete = nil, nil
		case s.readyPreRunFinish():
			// The pre-run's finish: held for the start, with the answers that preceded it.
			if c.complete == nil {
				fin := r
				c.complete = &fin
			}
		default:
			// Another instance's finish; the held answers before it were that instance's pre-run.
			c.answers, c.complete = nil, nil
		}
	}
	if c := s.readyChainFor(r.PartyGUID); c != nil && c.pending > 0 && c.armed == 0 &&
		!s.readyCheckRunning(r.PartyGUID) && c.quiet.IsZero() {
		// The check that could still have refused an unaccounted request ended and no caller waits: the party's
		// quiet period starts here (see RECOVERY).
		c.quiet = s.clock()
	}
	s.addEvent(Event{Kind: EventReadyCheckCompleted, Text: "ready check finished"})
	return applied
}

// ApplyCommandResult records SMSG_PARTY_COMMAND_RESULT and, for a failed invite, records the failure. A successful
// invite arms the transition check: the first roster after it must list the invited name. A successful leave clears
// the model (the server sends the empty update too).
func (s *State) ApplyCommandResult(c CommandResult) {
	s.CommandResults++
	s.addEvent(Event{Kind: EventCommandResult, Name: c.Name, Operation: c.Operation, Result: c.Result,
		Text: fmt.Sprintf("%s %s: %s", OperationName(c.Operation), c.Name, resultText(c.Result))})
	switch {
	case c.Operation == 0 && c.Result == 0 && c.Name != "": // PARTY_OP_INVITE, ok
		s.pending = &pendingRoster{name: c.Name, why: "the confirmed invite"}
	case c.Operation == OperationLeave && c.Result == 0: // PARTY_OP_LEAVE, ok
		s.InParty = false
		s.RosterValid = false
		s.LastInvalid = ""
		s.LastUnexpected = ""
		s.pending = nil
		s.Stale = nil
		s.Members = make(map[wire.GUID]*Member, MaxPartyMembers)
		s.Order = nil
		if rc := s.ReadyCheckOf(s.PartyGUID); rc != nil {
			// This client is no longer a member of the group, so its check can have no further answers or finish.
			rc.Active = false
		}
		s.dropReadyChains(s.PartyGUID)
		s.clearMarks()
		s.addEvent(Event{Kind: EventLeft, Text: "left the group"})
	}
}

func resultText(r uint8) string {
	if n := ResultName(r); n != "" {
		return n
	}
	return fmt.Sprintf("result %d", r)
}

// LeaderName returns the roster name of the leader, or the last name the leader-change packet carried.
func (s *State) LeaderName() string {
	for _, m := range s.Members {
		if m.GUID == s.LeaderGUID {
			return m.Name
		}
	}
	return ""
}

// SnapshotOf returns the members in roster order.
func (s *State) SnapshotOf() []Member {
	out := make([]Member, 0, len(s.Order))
	for _, g := range s.Order {
		if m, ok := s.Members[g]; ok {
			out = append(out, *m)
		}
	}
	return out
}

// memberName names a member in an event; an unnamed member is a dash, never a GUID.
func memberName(name string) string {
	if name == "" {
		return "-"
	}
	return name
}
