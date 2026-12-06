package world

// The live adapters of the player run (round P5a, #88): the driver's three player ports bound to a world session.
// Owner talks to the bot module through bot-commands v1 on the session's command channel, Group reads the party
// model and sends the group commands of G2, Player is the agent's own character (selection and attack, the fight
// tick, rest, the death watch, loot, objects, gossip). World, Walker and Clock are the commander's adapters of
// dungeon_session.go, reused unchanged.
//
// Like the commander's adapters they are thin: every read comes from the model the packet loop keeps, every send
// goes through the session, and nothing here runs on a goroutine of its own, so the run's one goroutine owns every
// call. A player run is never a GM run: the command link below admits the `.bot` verbs of the contract and the one
// read-only sight query `.tb los`, and nothing else, and does not ask for the GM guard (a player has no GM permission
// to confirm).

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/brain"
	"github.com/pjerra/forever-agent/internal/forever/chat"
	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/command"
	"github.com/pjerra/forever-agent/internal/forever/command/botcmd"
	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
	"github.com/pjerra/forever-agent/internal/forever/driver"
	"github.com/pjerra/forever-agent/internal/forever/loot"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/party"
	"github.com/pjerra/forever-agent/internal/forever/sightcmd"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/tactics"
)

// The adapters' bounds. The reply window is a variable so the tests shorten it.
var (
	// playReplyQuiet ends a `.bot` reply: the module answers in the tick it takes the line, so this long without a
	// new system line is the end of the answer (the replies carry no end marker).
	playReplyQuiet = 700 * time.Millisecond
	// playReplyDeadline bounds one whole request.
	playReplyDeadline = 8 * time.Second
	// playStatsWait bounds one party member stats request: the server answers its own members on its next update, so a
	// wait this long with no state merged is a server that has none to send.
	playStatsWait = 2 * time.Second
)

const (
	// playChaseSlice bounds one tick's walk into melee reach, so the run's own loop (units, deaths, marks) is read
	// again at least this often while the agent runs after its target.
	playChaseSlice = 1500 * time.Millisecond
	// playMaxRefusedSwings is how many swings the server may end with no contact before the agent leaves the target
	// to the bots: a unit it cannot attack (friendly, flagged) is not worth a packet per tick.
	playMaxRefusedSwings = 3
	// playUseReach is how far from the point a plan names a use_object's object may stand.
	playUseReach = 15
	// unitDynFlagLootable is UNIT_DYNFLAG_LOOTABLE, the dynamic flag the server sets on a corpse the player may
	// loot (UnitDefines.h UnitDynFlags): the §3.7 rule loots only corpses that carry it.
	unitDynFlagLootable = 0x0001
	// unknownMap is the map of a party member the client cannot place: no real map has this id, so a member on it
	// is never "on the run's map".
	unknownMap = math.MaxUint32
)

// playPortErr maps the session's failures onto the ports' named errors: a dead link, and a walk or a chase cut by a
// transfer or a teleport (the run re-reads its position and goes on).
func playPortErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, objects.ErrMapChange), errors.Is(err, objects.ErrTeleported), errors.Is(err, ErrMapChange):
		return driver.ErrMapChange
	}
	return dungeonPortErr(err)
}

// newPlayPorts binds one session to the player run's six ports. ctx is the run's own context: the group commands
// and the death calls take none in the ports' signatures, so they run on it.
func newPlayPorts(ctx context.Context, s *session) driver.PlayPorts {
	// The sight memo is the run's, like the port's own unsupported flag: a serve hosts one run after another on the
	// same session, and one run's said-aloud answer (or the lines it sent) is not the next run's.
	s.sightMu.Lock()
	s.sightSent, s.sightSaid = nil, false
	s.sightMu.Unlock()
	return driver.PlayPorts{
		Owner:  newPlayOwner(s),
		Group:  &playGroup{ctx: ctx, s: s, zoneMap: map[uint16]uint32{}},
		Player: newPlayPlayer(ctx, s),
		World:  dungeonWorld{s: s},
		Walker: dungeonWalker{s: s},
		Clock:  dungeonClock{s: s},
		Sight:  playSight{s: s},
		// The packet loop counts the module's sight refusals (feedCommand); the run reads them on its own goroutine,
		// the same one that pumps the session.
		Refusals: playRefusals{s: s},
		// The module's own read-only sight query: the pull puts the TANK in the server's line of sight before it orders.
		ServerSight: newPlayServerSight(s),
	}
}

// playRefusals is the Refusals port over the session's count of the module's "I dont see my rti attack target"
// whispers.
type playRefusals struct {
	s *session
}

var _ driver.Refusals = playRefusals{}

func (r playRefusals) SightRefusals(bot string) int {
	return r.s.sightRefusals[strings.ToLower(strings.TrimSpace(bot))]
}

// playSight is the pull's line-of-sight stand-in: the navmesh's walkability ray over the run's map (the same one
// plan-scout's walk_ray answers; the agent holds no collision geometry). A mesh that cannot say (no navmesh folder, an end
// off the mesh) is unknown, and the run leaves the judging to the module.
type playSight struct {
	s *session
}

var _ driver.Sight = playSight{}

func (w playSight) InSight(from, to driver.Vec3) (in, known bool) {
	p, err := w.s.navPlanner()
	if err != nil {
		return false, false
	}
	ray, err := p.Raycast(w.s.world.MapID(), from, to)
	if err != nil || !ray.Known {
		return false, false
	}
	return ray.Clear, true
}

// playServerSight is the ServerSight port over the module's read-only sight query: one `.tb los` line on the command
// channel and the one line the module answers it with. The line is built and read by the typed `.tb` client
// (tbcmd.LOS), so the sides, the map rule, the per-call token and the tie between the answer and the call are the
// shared reader's, the same ones the daemon's los method uses.
//
// A reply the module did not give — no line in the quiet window, a say echo (the account may not ask), a module
// without the command — is unknown, and the pull keeps its older flow. A say echo and a missing command are the same
// answer for the rest of the run: the module cannot be asked, so the port says why once and every later pull reads
// unknown at once. A module that cannot find the unit (it left the view) answered the question: that is a NO, so the
// pull's pick skips that member and asks about the next one instead of turning the server's sight off. The module
// allows five queries a second and one more every 200 ms per caller, so two queries are never sent closer than
// PlayLosQueryEvery, and a rate refusal is retried once.
type playServerSight struct {
	s       *session
	last    time.Time
	spacing time.Duration
	// unsupported says the module answers no sight query at all (an older build without the command, or an account
	// the core says the line aloud for): it is asked no more for the rest of the run, so each later pull and refusal
	// does not pay a quiet wait for the same answer. reason is what the port reports to the run's one event.
	unsupported bool
	reason      string
}

var _ driver.ServerSight = (*playServerSight)(nil)

// PlayLosQueryEvery is the least time between two sight queries (250 ms: the module's own budget is five a second, and
// the pull asks in bursts). A variable so a test shortens it.
var PlayLosQueryEvery = 250 * time.Millisecond

func newPlayServerSight(s *session) *playServerSight {
	return &playServerSight{s: s, spacing: PlayLosQueryEvery}
}

func (w *playServerSight) TankSees(bot string, target wire.GUID) (in bool, dist float64, known bool) {
	return w.ask(w.s.ctx, bot, target.String())
}

func (w *playServerSight) PointSees(at driver.Vec3, target wire.GUID) (in bool, dist float64, known bool) {
	return w.ask(w.s.ctx, spotText(at), target.String())
}

// spotText writes a spot the way sightcmd's side grammar takes one: the plan positions are float32, so the text is the
// value the plan holds, never an exponent.
func spotText(at driver.Vec3) string {
	return strconv.FormatFloat(float64(at[0]), 'f', -1, 32) + "," +
		strconv.FormatFloat(float64(at[1]), 'f', -1, 32) + "," +
		strconv.FormatFloat(float64(at[2]), 'f', -1, 32)
}

// ask sends one sight query and reads its answer. A rate refusal is waited out once and that one query is retried;
// a second rate refusal, an error and an older module's missing command are unknown. A missing command is remembered:
// the run does not ask that module again.
func (w *playServerSight) ask(ctx context.Context, a, b string) (in bool, dist float64, known bool) {
	if w.unsupported {
		return false, 0, false
	}
	// A sight line the feed saw said aloud (it arrived after the call's own window) is the same answer: the module
	// does not answer sight for this account, and the run asks nothing more.
	if w.s.sightWasSaidAloud() {
		w.stop("said-aloud")
		return false, 0, false
	}
	for attempt := 0; ; attempt++ {
		if err := w.rate(ctx); err != nil {
			return false, 0, false
		}
		rep, err := w.los(ctx, a, b)
		if err != nil {
			switch {
			case errors.Is(err, tbcmd.ErrLOSUnsupported):
				w.stop("no-command")
			case errors.Is(err, command.ErrNoPermission):
				// The line came back as this character's own say chat: a player account the module does not answer
				// sight for. It is remembered like a build without the command, and the pull keeps its older flow.
				w.stop("said-aloud")
			}
			return false, 0, false
		}
		if rep.Reason != sightcmd.Rate {
			return serverSightVerdict(rep)
		}
		if attempt > 0 {
			return false, 0, false
		}
	}
}

// stop remembers that the module answers no sight query at all, with the reason the run records once.
func (w *playServerSight) stop(reason string) {
	w.unsupported = true
	if w.reason == "" {
		w.reason = reason
	}
}

// Unsupported is why the module answers no sight query: "" while it answers, "said-aloud" when the line came back as
// the caller's own say chat, "no-command" when the build has no sight command.
func (w *playServerSight) Unsupported() string { return w.reason }

// los is one `.tb los` call over the player run's channel.
func (w *playServerSight) los(ctx context.Context, a, b string) (tbcmd.LOSReport, error) {
	c := tbcmd.NewClient(command.NewSession(&playLink{cmdLink: cmdLink{s: w.s}}))
	c.Base = w.s.commandOptions(command.Options{Quiet: playReplyQuiet, Deadline: playReplyDeadline})
	return c.LOS(ctx, a, b, nil)
}

// serverSightVerdict reads the module's answer the way the pull needs it: the server's own line and how far apart the
// two sides stand. A refusal about the world (another map, not in the world) is a NO those units cannot see each
// other; a unit the module cannot find is a NO too (it is gone, and the pick skips it). An access, rate or argument
// refusal is unknown: the module did not judge that line, so the run keeps its own flow.
func serverSightVerdict(rep tbcmd.LOSReport) (in bool, dist float64, known bool) {
	switch rep.Reason {
	case "":
		return rep.Clear && rep.SameMap && rep.InWorld, rep.DistYD, true
	case sightcmd.DifferentMaps, sightcmd.NotInWorld, sightcmd.UnknownUnit:
		return false, 0, true
	}
	return false, 0, false
}

// rate keeps the queries under the module's budget: it waits out what is left of the spacing, pumping the session so a
// late line is still packaged. A dead link ends the wait with unknown, which the caller reads as no answer.
func (w *playServerSight) rate(ctx context.Context) error {
	now := w.s.Now()
	if !w.last.IsZero() && w.spacing > 0 {
		if wait := w.spacing - now.Sub(w.last); wait > 0 {
			if err := w.s.collect(ctx, wait); err != nil {
				return err
			}
		}
	}
	w.last = w.s.Now()
	return nil
}

// --- Owner: bot-commands v1 over the command channel ---

// playSightEchoes is how many sight query lines the session keeps for the feed's echo check: a query and its echo
// are one round trip apart, and a late echo of an earlier query must not be read as a command falling through.
const playSightEchoes = 8

// playSightEchoWindow bounds the echo match: a self say that repeats a sent sight line later than this is no answer
// to that query. The query's own call window is under 10 s and a late echo is a message or two behind it, so this
// leaves room for a slow link while a much older line (say, a log replay of an earlier run's text) is not matched.
const playSightEchoWindow = 30 * time.Second

// sightSentLine is one sight query line this run sent, and when it went out.
type sightSentLine struct {
	text string
	at   time.Time
}

// noteSightSent remembers one sight line the port is about to send, so a self say of it is read as the module's
// answer (the line said aloud), not as a command falling through.
func (s *session) noteSightSent(line string) {
	s.sightMu.Lock()
	defer s.sightMu.Unlock()
	now := s.Now()
	s.sightSent = append(s.sightSent, sightSentLine{text: strings.TrimSpace(line), at: now})
	keep := s.sightSent[:0]
	for _, sent := range s.sightSent {
		if now.Sub(sent.at) <= playSightEchoWindow {
			keep = append(keep, sent)
		}
	}
	s.sightSent = keep
	if n := len(s.sightSent); n > playSightEchoes {
		s.sightSent = s.sightSent[n-playSightEchoes:]
	}
}

// noteSightSaid records the one answer a said-aloud sight query gives the run.
func (s *session) noteSightSaid() {
	s.sightMu.Lock()
	s.sightSaid = true
	s.sightMu.Unlock()
}

// clearSightSaid clears any previous said-aloud sight answer before a serve los call runs.
func (s *session) clearSightSaid() {
	s.sightMu.Lock()
	s.sightSaid = false
	s.sightMu.Unlock()
}

// sightWasSaidAloud reports whether a sight query of this run came back as the account's own say chat.
func (s *session) sightWasSaidAloud() bool {
	s.sightMu.Lock()
	defer s.sightMu.Unlock()
	return s.sightSaid
}

// sightLineSaid reports whether a chat line is one of the sight query lines this run sent inside the echo window,
// and consumes it: a line is one query's answer, so a second self say of it is not another said-aloud answer.
func (s *session) sightLineSaid(text string) bool {
	s.sightMu.Lock()
	defer s.sightMu.Unlock()
	t := strings.TrimSpace(text)
	now := s.Now()
	for i, sent := range s.sightSent {
		if now.Sub(sent.at) > playSightEchoWindow {
			continue
		}
		if t == sent.text {
			s.sightSent = append(s.sightSent[:i], s.sightSent[i+1:]...)
			return true
		}
	}
	return false
}

// playLink is the player run's command transport: the session's own pump, and a send that admits one thing, a line
// of the contract (`.bot <verb> ...`). A player is not a GM, so the GM guard is not asked for; the say-echo watch is
// still on (feedCommand), and a line the server said aloud as chat stops every later send the way it does for the GM
// channel, except the sight query's own echo: that is the module's answer for the account, not a command falling
// through, and feedCommand reads it as such.
type playLink struct {
	cmdLink
}

// playSightQuery admits the pull's read-only sight query, and only as the line sightcmd's own builder writes: two
// sides (a bot's name or a spot on the ground, then the target's guid) and a trailing per-call #token once the command
// layer has appended it. The words are read from their positions and the rebuilt line must equal the sent one, so the
// command's own name is never written here and nothing but the builder's shape gets through.
func playSightQuery(text string) bool {
	body := text
	if i := strings.LastIndex(text, " #"); i >= 0 {
		if !command.ValidToken(text[i+2:]) {
			return false
		}
		body = text[:i]
	}
	if strings.ContainsRune(body, '#') {
		return false
	}
	words := strings.Fields(body)
	if len(words) != 4 {
		return false
	}
	a, err := sightcmd.ParseSide("a", words[2])
	if err != nil || (a.Kind != sightcmd.Name && a.Kind != sightcmd.Position) {
		return false
	}
	b, err := sightcmd.ParseSide("b", words[3])
	if err != nil || b.Kind != sightcmd.Guid {
		return false
	}
	line, err := sightcmd.BuildLine(a, b, nil)
	return err == nil && line == body
}

// playLineAllowed is the closed vocabulary of the player run's command channel, held to the contract's whole grammar
// and not only its prefix: `.bot`, one verb of the contract, the bot's name where the verb takes one, and revive's one
// optional argument `here`, as single spaced words. It is admitted only when botcmd.Line, the one builder of v1 requests, would write this very line, so
// the verb's arity, the bot's normalised name, the module's chain separator and the chat validator's rules are the
// builder's own and nothing but a typed request gets through. Beside them sits the one read-only sight query,
// `.tb los`, admitted only when sightcmd's own builder would write that very line (the two shapes the pull builds).
func playLineAllowed(text string) bool {
	// The one command that is not a `.bot` verb: the module's read-only sight query, in exactly the two shapes the pull
	// builds (`.tb los <bot> <guid>` and `.tb los x,y,z <guid>`). Nothing else of `.tb` is a player run's to send.
	if playSightQuery(text) {
		return true
	}
	parts := strings.Split(text, " ")
	if len(parts) < 2 || len(parts) > 4 || parts[0] != ".bot" {
		return false
	}
	verb, ok := botcmd.ParseVerb(parts[1])
	if !ok {
		return false
	}
	bot, arg := "", ""
	if len(parts) >= 3 {
		bot = parts[2]
	}
	if len(parts) == 4 {
		// The one four-word line: `.bot revive <bot> here`, the raise that brings the bot next to the agent.
		if verb != botcmd.VerbRevive || parts[3] != "here" {
			return false
		}
		arg = parts[3]
	}
	line, err := botcmd.Line(verb, bot, arg)
	return err == nil && line == text
}

func (l *playLink) SendCommand(ctx context.Context, text string) error {
	if l.s.gmStop != nil {
		return l.s.gmStop
	}
	if !playLineAllowed(text) {
		return fmt.Errorf("world: a player run sends only bot-commands v1 lines, not %q", chat.Sanitise(text, 64))
	}
	if err := l.s.SendCommandCtx(ctx, text); err != nil {
		return err
	}
	// The line left: remember it, so the feed can tell the module's say echo of it from a command said aloud.
	if playSightQuery(text) {
		l.s.noteSightSent(text)
	}
	return nil
}

// playOwner is the Owner port over botcmd.Client on the session's command channel.
type playOwner struct {
	s *session
	c *botcmd.Client
	// who is the rows of the last `.bot who`, for the run's roster check.
	who []botcmd.WhoRow
}

func newPlayOwner(s *session) *playOwner {
	c := botcmd.NewClient(command.NewSession(&playLink{cmdLink: cmdLink{s: s}}))
	c.Base = s.commandOptions(command.Options{Quiet: playReplyQuiet, Deadline: playReplyDeadline})
	return &playOwner{s: s, c: c}
}

func retryBotNoReply[T any](ctx context.Context, o *playOwner, what string, fn func() (T, error)) (T, error) {
	v, err := fn()
	if (errors.Is(err, botcmd.ErrNoReply) || errors.Is(err, command.ErrNoReply)) && ctx.Err() == nil && o.s.linkDead() == nil {
		o.s.opts.logf("play: %s returned no reply; retrying once", what)
		return fn()
	}
	return v, err
}

func (o *playOwner) Add(ctx context.Context, bot string) (botcmd.Reply, error) {
	r, err := retryBotNoReply(ctx, o, "add", func() (botcmd.Reply, error) { return o.c.Add(ctx, bot) })
	return r, dungeonPortErr(err)
}

func (o *playOwner) Logout(ctx context.Context, bot string) (botcmd.Reply, error) {
	r, err := retryBotNoReply(ctx, o, "logout", func() (botcmd.Reply, error) { return o.c.Logout(ctx, bot) })
	return r, dungeonPortErr(err)
}

func (o *playOwner) Follow(ctx context.Context, bot string) (botcmd.Reply, error) {
	r, err := retryBotNoReply(ctx, o, "follow", func() (botcmd.Reply, error) { return o.c.Follow(ctx, bot) })
	return r, dungeonPortErr(err)
}

func (o *playOwner) Stay(ctx context.Context, bot string) (botcmd.Reply, error) {
	r, err := retryBotNoReply(ctx, o, "stay", func() (botcmd.Reply, error) { return o.c.Stay(ctx, bot) })
	return r, dungeonPortErr(err)
}

func (o *playOwner) Attack(ctx context.Context, bot string) (botcmd.Reply, error) {
	r, err := retryBotNoReply(ctx, o, "attack", func() (botcmd.Reply, error) { return o.c.Attack(ctx, bot) })
	return r, dungeonPortErr(err)
}

func (o *playOwner) Summon(ctx context.Context, bot string) (botcmd.Reply, error) {
	r, err := retryBotNoReply(ctx, o, "summon", func() (botcmd.Reply, error) { return o.c.Summon(ctx, bot) })
	return r, dungeonPortErr(err)
}

// Revive is `.bot revive <bot> [here]`: a dead bot is raised where it stands and, with here, brought next to the agent.
// It is the module's own command for a dead commanded bot in a dungeon, whose body waits for the run's regroup. A raise
// is safety-gated line by line in the driver, so it is not resent here: a missing answer goes back to the driver, which
// asks again behind its own fresh ground check and pace (play_revive.go).
func (o *playOwner) Revive(ctx context.Context, bot string, here bool) (botcmd.Reply, error) {
	r, err := o.c.Revive(ctx, bot, here)
	return r, dungeonPortErr(err)
}

// Who reads `.bot who` and answers its header as the Owner port's reply; the rows stay in Rows.
func (o *playOwner) Who(ctx context.Context) (botcmd.Reply, error) {
	rows, err := retryBotNoReply(ctx, o, "who", func() ([]botcmd.WhoRow, error) { return o.c.Who(ctx) })
	if err != nil {
		return botcmd.Reply{}, dungeonPortErr(err)
	}
	o.who = rows
	return botcmd.Reply{Verb: string(botcmd.VerbWho), OK: true, Text: fmt.Sprintf("%d bot(s)", len(rows))}, nil
}

// Rows is the rows of the last `.bot who`.
func (o *playOwner) Rows() []botcmd.WhoRow { return append([]botcmd.WhoRow(nil), o.who...) }

// Whisper says one word of the module's chat grammar A to one bot. botcmd.Whisper is the gate: the two words
// `release` and `corpse run` are the whole grammar. The module answers a whisper with nothing a reply could be
// classified from, so only the send can fail.
func (o *playOwner) Whisper(ctx context.Context, bot, word string) error {
	name, err := botcmd.Whisper(bot, word)
	if err != nil {
		return err
	}
	if err := o.s.linkDead(); err != nil {
		return dungeonPortErr(err)
	}
	lang, err := o.s.chatLanguage()
	if err != nil {
		return err
	}
	return dungeonPortErr(o.s.SendCtx(ctx, wire.CMSGChatMessageWhisper, chat.BuildWhisper(lang, name, word)))
}

// --- Group: the party model and G2's group commands ---

// playGroup is the Group port: the roster comes from the party model the packet loop keeps, and the commands are
// G2's own (each sends its packet and waits for the readback, D-7).
type playGroup struct {
	ctx context.Context
	s   *session
	// zoneMap is the map each zone was last seen on. The party's member stats carry a zone, not a map, and a member
	// out of view has no object to read a map from: a zone belongs to one map, so a member in view teaches the zone
	// and a member out of view is placed by it.
	zoneMap map[uint16]uint32
}

// Roster is the party's members, this character included, in roster order. A client with no valid roster (no
// group, a raid, a roster the model refused) has no party to read: nothing is returned rather than a guess.
func (g *playGroup) Roster() []driver.PartyMember {
	s := g.s
	s.initChat()
	if !s.party.InParty || !s.party.RosterValid {
		return nil
	}
	now := s.Now()
	cur := s.world.MapID()
	members := s.party.SnapshotOf()
	out := make([]driver.PartyMember, 0, len(members))
	for _, m := range members {
		pm := driver.PartyMember{
			Name:      m.Name,
			GUID:      m.GUID,
			Online:    m.Connected,
			Dead:      m.Status&party.StatusDead != 0,
			Ghost:     m.Status&party.StatusGhost != 0,
			HP:        int(m.Health),
			MaxHP:     int(m.MaxHealth),
			PowerType: int(m.PowerType),
			Power:     int(m.CurrentPower),
			MaxPower:  int(m.MaxPower),
			Pos:       driver.Vec3{float32(m.X), float32(m.Y), float32(m.Z)},
			Map:       unknownMap,
		}
		if s.party.Raid {
			pm.Subgroup = raidSubgroup(m)
		}
		o, inView := s.world.Object(m.GUID)
		self := m.GUID == s.party.SelfGUID
		if inView || self {
			// In view the character is on this map; the zone it stands in is now known to belong to it. A member the
			// client sees is online, whatever the roster's last push said.
			pm.Map = cur
			pm.Online = true
			if m.ZoneID != 0 {
				g.zoneMap[m.ZoneID] = cur
			}
		} else if mp, ok := g.zoneMap[m.ZoneID]; ok && m.ZoneID != 0 {
			pm.Map = mp
		}
		switch {
		case self:
			pm.Online = true
			g.fillFromModel(&pm, o, inView, now)
			if x, y, z, ok := g.selfPos(); ok {
				pm.Pos = driver.Vec3{x, y, z}
			}
			pm.Dead, pm.Ghost = s.selfDead(), s.world.GhostAt(m.GUID)
		case inView:
			g.fillFromModel(&pm, o, true, now)
			// A member the client sees takes its death state from the unit alone: the roster's Status bit is one push
			// old, and an alive bot standing next to the agent must not stay "dead" until a stats answer clears it.
			pm.Dead, pm.Ghost = s.world.DeadAt(m.GUID), s.world.GhostAt(m.GUID)
		}
		out = append(out, pm)
	}
	return out
}

// MemberFacts is every member as the two sources read it: the roster's last push and, for a member the client sees,
// the unit view. Roster merges them; the recovery's one-time dump writes both, so a stalled wait shows which source
// said what.
func (g *playGroup) MemberFacts() []driver.MemberFacts {
	s := g.s
	s.initChat()
	if !s.party.InParty || !s.party.RosterValid {
		return nil
	}
	now := s.Now()
	members := s.party.SnapshotOf()
	out := make([]driver.MemberFacts, 0, len(members))
	for _, m := range members {
		f := driver.MemberFacts{
			Name:         m.Name,
			GUID:         m.GUID,
			RosterOnline: m.Connected,
			RosterDead:   m.Status&party.StatusDead != 0,
			RosterGhost:  m.Status&party.StatusGhost != 0,
			RosterHP:     int(m.Health),
			RosterMaxHP:  int(m.MaxHealth),
			RosterZone:   m.ZoneID,
			RosterPos:    driver.Vec3{float32(m.X), float32(m.Y), float32(m.Z)},
		}
		if o, ok := s.world.Object(m.GUID); ok {
			x, y, z := o.Position(now)
			f.InView = true
			f.ViewHasUnit = o.Info.HasUnit
			f.ViewDead = s.world.DeadAt(m.GUID)
			f.ViewGhost = s.world.GhostAt(m.GUID)
			f.ViewHP, f.ViewMaxHP = int(o.Info.Health), int(o.Info.MaxHealth)
			f.ViewPos = driver.Vec3{x, y, z}
		}
		out = append(out, f)
	}
	return out
}

// RequestStats is CMSG_REQUEST_PARTY_MEMBER_STATS for the given members, then a bounded wait for their states to
// merge: the answers come back as SMSG_PARTY_MEMBER_FULL_STATE, which the packet loop applies to the model. A server
// that answers none ends the wait silent, not as an error; a dead or cut link is the link's error.
func (g *playGroup) RequestStats(ctx context.Context, guids []wire.GUID) error {
	s := g.s
	s.initChat()
	if len(guids) == 0 || !s.party.InParty || !s.party.RosterValid {
		return nil
	}
	before := s.party.States
	if err := s.SendCtx(ctx, wire.CMSGRequestPartyMemberStats, party.BuildRequestMemberStats(guids)); err != nil {
		return playPortErr(err)
	}
	want := before + len(guids)
	for end := time.Now().Add(playStatsWait); time.Now().Before(end) && s.party.States < want; {
		if err := s.collect(ctx, 100*time.Millisecond); err != nil {
			return playPortErr(err)
		}
	}
	return nil
}

// fillFromModel takes what the object model knows over the member stats, which are one packet old and a whole
// yard coarse: health, the member's own power bar, and the position.
func (g *playGroup) fillFromModel(pm *driver.PartyMember, o *objects.Object, inView bool, now time.Time) {
	if !inView || o == nil || !o.Info.HasUnit {
		return
	}
	if o.Info.MaxHealth > 0 {
		pm.HP, pm.MaxHP = int(o.Info.Health), int(o.Info.MaxHealth)
	}
	if slot, ok := o.Info.PowerSlot(uint8(pm.PowerType)); ok && o.Info.MaxPower[slot] > 0 {
		pm.Power, pm.MaxPower = int(o.Info.Power[slot]), int(o.Info.MaxPower[slot])
	}
	x, y, z := o.Position(now)
	pm.Pos = driver.Vec3{x, y, z}
}

func (g *playGroup) selfPos() (x, y, z float32, ok bool) {
	if g.s.mover == nil {
		return 0, 0, 0, false
	}
	x, y, z, _ = g.s.mover.Position()
	return x, y, z, true
}

// Leader is the current leader's guid, empty when there is no group.
func (g *playGroup) Leader() wire.GUID {
	g.s.initChat()
	if !g.s.party.InParty {
		return wire.EmptyGUID
	}
	return g.s.party.LeaderGUID
}

// LootMethod sets the loot method (no master) and waits for the roster's loot block.
func (g *playGroup) LootMethod(method party.LootMethod, threshold int) error {
	return dungeonPortErr(g.s.groupLootMethod(g.ctx, method, "", threshold))
}

// Mark sets one raid target icon and waits for its slot. A missed echo is retried once; if it is still missed with
// the link alive, the mark is logged and left non-fatal (the fight's own evidence says whether it worked).
func (g *playGroup) Mark(target wire.GUID, mark party.Mark) error {
	for attempt := range 2 {
		err := g.s.groupMark(g.ctx, target, mark)
		if err == nil {
			return nil
		}
		if !errors.Is(err, errGroupUnconfirmed) || g.ctx.Err() != nil || g.s.linkDead() != nil {
			return dungeonPortErr(err)
		}
		if attempt == 0 {
			g.s.opts.logf("play: mark %s on %s unconfirmed (%v); retrying once", party.MarkName(mark), target, err)
			continue
		}
		g.s.opts.logf("play: mark %s on %s unconfirmed after retry (%v); continuing", party.MarkName(mark), target, err)
		return nil
	}
	return nil
}

// Disband uninvites every other member (no disband packet exists) and waits for the group's end.
func (g *playGroup) Disband() error { return dungeonPortErr(g.s.groupDisband(g.ctx)) }

// ConvertRaid and RaidMove are the raid half of the group port (SPEC #108 R4b): the same two calls the commander's
// raid watch makes, sent by the session's group layer (CMSG_CONVERT_RAID, CMSG_CHANGE_SUB_GROUP), gated there by the
// raid's rank rule and read back by the party roster. They are not `.tb` lines, so they never pass the command
// transport.
func (g *playGroup) ConvertRaid(ctx context.Context) error {
	return dungeonPortErr(g.s.convertRaid(g.ctx))
}

func (g *playGroup) RaidMove(ctx context.Context, name string, subgroup int) error {
	return dungeonPortErr(g.s.raidMove(g.ctx, wire.EmptyGUID, name, subgroup, ""))
}

// RaidSwap is the move a full subgroup needs: the member trades subgroups with swapWith (CMSG_SWAP_SUB_GROUPS),
// gated and read back by the same raidMove.
func (g *playGroup) RaidSwap(ctx context.Context, name string, subgroup int, swapWith string) error {
	return dungeonPortErr(g.s.raidMove(g.ctx, wire.EmptyGUID, name, subgroup, swapWith))
}

// --- Player: the agent's own character ---

// playPlayer is the Player port. It keeps the little state a tick needs: the target it is swinging at, whether the
// swing was started, and the spells it casts between swings.
type playPlayer struct {
	ctx context.Context
	s   *session

	target    wire.GUID
	attacking bool
	plan      spellPlan
	hook      FightHook
	// brain is the class brain the fights play (--brain): one tick per fight tick, after the swing. nil keeps the
	// fight-check's fixed plan (hook), byte for byte.
	brain *brain.Brain
	// castRefused is what the cast port heard about each spell: a spell the server refused the same way five times in
	// a row is held (handsOff), so the brain's retries send no packet until the hold ends.
	castRefused       map[uint32]castRefusal
	castTargetRefused map[castTargetKey]castRefusal
	// castPort is the session's cast port. A test replaces it to script outcomes; production leaves it at the
	// session's own (CastPort).
	castPort func(context.Context, uint32, wire.GUID) (string, error)
	// brainLongCast lets the fight's brain cast wait its spell out (the port's own bound); a REST tick keeps the
	// rest's remaining budget instead (brainRestDeadline, zero outside a REST tick).
	brainLongCast     bool
	brainRestDeadline time.Time
	// stopsAtSwing and contactAtSwing are the fight log's attack-stop and contact counts when the swing started: a
	// stop the server sent after them, with no contact, is a swing it refused.
	stopsAtSwing   int
	contactAtSwing int
	refused        int
	lastErrSeq     uint64
	gaveUp         map[wire.GUID]bool
	// moveOut are the route's boss move_out cast rules (dungeonPlay sets them): a cast of one of them within its
	// yards, seen while the leader's own cast waits, ends that cast (moveOutWatch), so the fight loop reads the
	// world again and walks out of the cast instead of missing one that starts and ends inside the wait.
	moveOut []tactics.MoveOut
	// moveOutDone is the cast id of the boss cast that already ended one leader cast: while that same cast still
	// runs the watch lets the leader's casts go, so one hazard ends at most one of them.
	moveOutDone wire.GUID
	// moveOutPending says the watch just ended a cast for a boss move_out cast: the fight tick hands the loop the
	// hazard before the swing's walk, so the leader walks out instead of chasing the boss back into the cast.
	moveOutPending bool
}

func newPlayPlayer(ctx context.Context, s *session) *playPlayer {
	// The fight tick reads the fight log's attack-stop, contact and swing-error counters; a session builds one at
	// login, and the log is named for this character so its lines say "you".
	if s.fight == nil {
		s.fight = &fightLog{started: s.Now(), now: s.Now}
	}
	s.fight.self = s.self
	p := &playPlayer{
		ctx:               ctx,
		s:                 s,
		gaveUp:            map[wire.GUID]bool{},
		castRefused:       map[uint32]castRefusal{},
		castTargetRefused: map[castTargetKey]castRefusal{},
	}
	p.castPort = s.CastPort
	return p
}

// Select is CMSG_SET_SELECTION: the unit `.bot attack` takes for a bot.
func (p *playPlayer) Select(guid wire.GUID) error {
	if err := p.s.transport().Send(wire.CMSGSetSelection, combat.BuildSetSelection(guid)); err != nil {
		return playPortErr(fmt.Errorf("world: CMSG_SET_SELECTION: %w", err))
	}
	return nil
}

// Attack points the agent's own fight at a unit: the target is selected, and the swing starts on the next tick (the
// walk into reach and the swing are the tick's). A unit that is gone or dead by now is nothing to attack and is not
// an error (the pull's own loop picks the next one); one the server flags unattackable is left to the bots.
func (p *playPlayer) Attack(guid wire.GUID) error {
	s := p.s
	if guid.IsZero() || guid == s.self {
		return errors.New("world: an attack needs another unit")
	}
	if _, err := s.liveUnit(guid); err != nil {
		switch {
		case errors.Is(err, ErrTargetGone):
			p.endSwing()
			return nil
		case errors.Is(err, ErrCannotAttack):
			s.opts.logf("play: %s is not attackable; the bots take it", guid)
			p.endSwing()
			return nil
		}
		return err
	}
	if err := p.Select(guid); err != nil {
		return err
	}
	// An explicit attack is a fresh attempt: a unit the server refused in an earlier fight (an evade, a reset) is tried
	// again, and the give-up below holds only for the attempt it was made in.
	delete(p.gaveUp, guid)
	p.target, p.attacking, p.refused = guid, false, 0
	// The fight log counts a round as contact only with the unit it was told is the target: without this a stop
	// after real contact would read as a refused swing.
	s.fight.setTarget(guid)
	p.plan = s.spellPlan()
	p.hook = s.castBetweenSwings(&p.plan, guid)
	return nil
}

// endSwing forgets the target; it sends nothing.
func (p *playPlayer) endSwing() { p.target, p.attacking = wire.GUID{}, false }

// moveOutWatch ends the leader's cast in flight when the plan's boss cast starts: the fight loop is inside the cast's
// wait then, so it reads the boss's cast only after the wait, and one that starts and ends inside it would be missed
// and never walked out of. The leader's own party never trips it (a boss casting the same spell as the leader is
// another unit, and the party is skipped). One boss cast ends one leader cast: its cast id is remembered while it
// runs, so the casts after that first one go and the hazard cannot cost a cancelled packet on every attempt; once it
// has ended (no matching cast runs any more) the next boss cast is new again and ends a cast of its own. It is the
// session's castWatch: it runs on the cast's wait, between packets, on the session's own goroutine.
func (p *playPlayer) moveOutWatch(now time.Time) bool {
	s := p.s
	if len(p.moveOut) == 0 || s.world == nil {
		return false
	}
	self := s.selfOrMover()
	// hazard is the matching boss cast in range; its cast id tells this boss cast from the next one.
	var (
		hazard    wire.GUID
		matches   bool
		hazardSet bool
	)
	for _, o := range s.world.Units(s.MoverX(), s.MoverY(), s.MoverZ()) {
		// The leader and its party (and their pets) are never a hazard to leave.
		if o.GUID == self || !o.Info.HasUnit || o.Dead || s.eventParty(o.GUID) {
			continue
		}
		cs, ok := s.world.Combat(o.GUID)
		if !ok || cs.Cast == nil {
			continue
		}
		x, y, z := o.Position(now)
		dist := objects.Distance(s.MoverX(), s.MoverY(), s.MoverZ(), x, y, z)
		for _, mo := range p.moveOut {
			if mo.Cast != nil && mo.Cast.Matches(uint32(max(cs.Cast.SpellID, 0)), func(id uint32) string { return s.spellName(int32(id)) }) && dist <= mo.YardsOf() {
				matches = true
				if !hazardSet {
					hazard, hazardSet = cs.Cast.CastID, true
				}
				break
			}
		}
		if hazardSet && !hazard.IsZero() {
			break // a cast the model names ends this watch's job; the first one is the hazard to remember
		}
	}
	if !matches {
		// No boss cast of the plan is running: the next one is a new cast, never the one already answered.
		p.moveOutDone = wire.GUID{}
		return false
	}
	// A cast the model holds no id for cannot be told apart from the next one; it is not remembered (that would
	// silence the watch for good) and ends this cast as before.
	if !hazard.IsZero() && hazard == p.moveOutDone {
		return false // this boss cast already ended one leader cast: the next one goes
	}
	p.moveOutDone = hazard
	p.moveOutPending = true // the fight tick reads the hazard before the chase
	return true
}

// StopAttack ends the agent's own attack.
func (p *playPlayer) StopAttack() error {
	was := p.attacking
	p.endSwing()
	if !was {
		return nil
	}
	if err := p.s.transport().Send(wire.CMSGAttackStop, combat.BuildAttackStop()); err != nil {
		return playPortErr(fmt.Errorf("world: CMSG_ATTACK_STOP: %w", err))
	}
	return nil
}

// FightTick keeps the agent's own fight going for one tick: with a brain it asks the brain for one action first (a
// caster casts at the target from where it stands), then it closes in on the target, faces it, starts the swing when
// it is in reach and, without a brain, casts the known spells between swings (the fight-check's own hook). It sends
// nothing when the swing is already on and the target is in reach, so a tick costs no packet in the steady state.
// The server ending the attack with no contact three times leaves the target to the bots; a dead target ends the swing.
func (p *playPlayer) FightTick(ctx context.Context, target wire.GUID) error {
	s := p.s
	if target.IsZero() {
		return nil
	}
	if err := s.linkDead(); err != nil {
		return dungeonPortErr(err)
	}
	if s.betweenMaps() {
		return driver.ErrMapChange
	}
	if s.mover == nil {
		return errors.New("world: no mover (the character's create block never arrived)")
	}
	if p.gaveUp[target] {
		if p.brain != nil {
			p.tickBrain(ctx, true)
		}
		return nil
	}
	if p.target != target {
		if err := p.Attack(target); err != nil {
			return err
		}
		if p.target != target {
			if p.brain != nil {
				p.tickBrain(ctx, true)
			}
			return nil // the target is gone: nothing to swing at
		}
	}
	if s.selfDead() {
		p.endSwing()
		return nil
	}
	obj, ok := s.world.Object(target)
	if !ok || obj.Dead || (obj.Info.Health <= 0 && obj.Info.MaxHealth > 0) {
		err := p.StopAttack()
		if err == nil && p.brain != nil {
			p.tickBrain(ctx, true)
		}
		return err
	}
	if p.attacking && s.fight.attackStops > p.stopsAtSwing {
		// The server ended the attack. With contact it is the end of a fight (an evade, a death on its way); with none
		// it refused the target.
		if s.fight.contact == p.contactAtSwing {
			p.refused++
			if p.refused >= playMaxRefusedSwings {
				s.opts.logf("play: the server ended the swing on %s %d times with no contact; the bots take it", target, p.refused)
				p.gaveUp[target] = true
				p.endSwing()
				if p.brain != nil {
					p.tickBrain(ctx, true)
				}
				return nil
			}
		}
		p.attacking = false
	}
	if p.brain != nil {
		// The brain acts before the walk: a caster casts from where it stands, at the run's target, the way a player
		// mage opens at range. Ticking only after the walk made every class walk into melee first; a mage then began
		// its two-second bolt on a mob the group had nearly killed, and the bolt ended on a corpse ("bad targets").
		// The swing below is still the run's, and a class rule that needs its range is refused by the spell's own.
		p.tickBrain(ctx, true)
		if err := ctx.Err(); err != nil {
			return playPortErr(err)
		}
		if err := s.linkDead(); err != nil {
			return dungeonPortErr(err)
		}
		if s.betweenMaps() {
			return driver.ErrMapChange
		}
		if s.mover == nil {
			return errors.New("world: no mover (the character's create block never arrived)")
		}
		if s.selfDead() {
			p.endSwing()
			return nil
		}
		live, err := s.liveUnit(target)
		if err != nil {
			return p.StopAttack()
		}
		obj = live
	}
	if p.moveOutPending {
		// The brain's cast ended for a boss move_out cast: the loop reads that cast before the swing walks the
		// leader back toward the boss, into the hazard the cast asks it to leave.
		p.moveOutPending = false
		return nil
	}

	link := s.transport()
	now := link.Now()
	self := s.selfObject()
	tx, ty, tz := obj.Position(now)
	reach := meleeReach(self, obj)
	dist := objects.Distance(s.MoverX(), s.MoverY(), s.MoverZ(), tx, ty, tz)
	forced := false
	if s.fight.swingErrSeq != p.lastErrSeq {
		p.lastErrSeq = s.fight.swingErrSeq
		forced = s.fight.lastSwingErr == combat.SwingNotInRange
	}
	if dist > reach-0.3 || forced {
		stopAt := reach - 0.3
		if forced {
			stopAt = min(reach*0.85, dist-forcedStep)
			if stopAt < 0.2 {
				stopAt = 0.2
			}
		}
		goal := objects.ChaseGoal{
			Dest: func(now time.Time) (float32, float32, float32) { return obj.Position(now) },
			Arrived: func(now time.Time) bool {
				x, y, z := obj.Position(now)
				return objects.Distance(s.MoverX(), s.MoverY(), s.MoverZ(), x, y, z) <= stopAt
			},
		}
		cctx, cancel := context.WithTimeout(ctx, playChaseSlice)
		err := s.mover.ChaseTo(cctx, goal)
		cancel()
		switch {
		case err == nil:
		case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
			// The slice ended with the target still running: the run's loop reads the world and calls again.
		default:
			return playPortErr(err)
		}
		tx, ty, tz = obj.Position(link.Now())
		dist = objects.Distance(s.MoverX(), s.MoverY(), s.MoverZ(), tx, ty, tz)
	}
	want := objects.OrientationTo(s.MoverX(), s.MoverY(), tx, ty)
	if absf(normalizeAngle(s.MoverO()-want)) > 0.2 {
		if err := s.mover.Face(want); err != nil {
			return playPortErr(fmt.Errorf("world: facing the target: %w", err))
		}
	}
	if !p.attacking && dist <= reach-0.3 {
		if err := link.Send(wire.CMSGAttackSwing, combat.BuildAttackSwing(target)); err != nil {
			return playPortErr(fmt.Errorf("world: CMSG_ATTACK_SWING: %w", err))
		}
		p.attacking = true
		p.stopsAtSwing, p.contactAtSwing = s.fight.attackStops, s.fight.contact
	}
	if p.attacking && p.brain == nil && p.hook != nil {
		// Without a brain the fight-check's own plan casts between swings; the brain ticked above, before the walk.
		if err := p.hook(ctx, s); err != nil {
			return playPortErr(err)
		}
	}
	return nil
}

// Rest waits, standing still, for the agent's own health to regenerate to the fight-check's bar and returns; it sends
// no sit, eat or drink: the session has no call for any of them. The run reads the bars it needs itself (and waits for
// the rest of the party where it does). The unit that attacked the character during the wait is returned (empty when
// none did), so the caller can fight it instead of standing in a fight it ignores.
func (p *playPlayer) Rest(ctx context.Context, limit time.Duration) (wire.GUID, error) {
	if err := p.s.linkDead(); err != nil {
		return wire.EmptyGUID, dungeonPortErr(err)
	}
	if p.s.mover == nil {
		return wire.EmptyGUID, nil
	}
	start := p.s.Now()
	attacker := p.s.rest(ctx, 0.8, limit)
	if p.brain != nil {
		// Out of combat, alive and still inside the rest's (and the run's) remaining budget: the brain's pet calls
		// (Call Pet, Revive Pet) and upkeep are reachable here, never in a fight tick. An ambush, an expired run or a
		// rest that used its whole limit gets no tick, and a REST cast keeps that effective deadline.
		deadline := start.Add(limit)
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
		if ctx.Err() == nil && p.s.Now().Before(deadline) && p.Phase() == driver.PhaseAlive && !p.s.selfObject().InCombat {
			p.brainRestDeadline = deadline
			p.tickBrain(ctx, false)
			p.brainRestDeadline = time.Time{}
		}
	}
	return attacker, dungeonPortErr(p.s.linkDead())
}

// Phase is the character's own state, from the death watch (which derives it from the model on every look).
func (p *playPlayer) Phase() driver.PlayerPhase {
	s := p.s
	if s.self.IsZero() {
		return driver.PhaseAlive
	}
	s.observeSelf(s.transport().Now())
	switch s.deathState().phase {
	case DeathCorpse:
		return driver.PhaseDead
	case DeathGhost:
		return driver.PhaseGhost
	case DeathResurrecting:
		if s.world.GhostAt(s.self) {
			return driver.PhaseGhost
		}
		return driver.PhaseDead
	}
	return driver.PhaseAlive
}

// Release is CMSG_REPOP_REQUEST and the wait for the ghost (the death watch's own release). A character that is
// not dead any more has nothing to release: that is the state the call was after.
func (p *playPlayer) Release() error {
	err := p.s.Release(p.ctx)
	if errors.Is(err, ErrNotDead) {
		return nil
	}
	return playPortErr(err)
}

// RezOffer is the resurrect offer that is up and who offers it: a party member by roster name first (the model's
// own name cache may not hold a bot), else the offerer's cached name.
func (p *playPlayer) RezOffer() (driver.RezOffer, bool) {
	s := p.s
	now := s.transport().Now()
	s.observeSelf(now)
	offer := s.deathState().liveOffer(now)
	if offer == nil {
		return driver.RezOffer{}, false
	}
	s.initChat()
	if m, ok := s.party.Members[offer.Offerer]; ok && m.Name != "" {
		return driver.RezOffer{By: m.Name}, true
	}
	return driver.RezOffer{By: s.offererName(offer)}, true
}

// AcceptRez answers the offer that is up with accept and waits for the resurrection.
func (p *playPlayer) AcceptRez() error { return playPortErr(p.s.AcceptResurrect(p.ctx)) }

// DeclineRez refuses the offer that is up, so the next one may come.
func (p *playPlayer) DeclineRez() error { return playPortErr(p.s.DeclineResurrect(p.ctx)) }

// CorpseLocation asks the server where this character's corpse lies (the death watch's own query). The point is on
// ShowMap: the corpse's own map once the ghost stands on it, the entrance map's entrance otherwise. A server with no
// corpse for the character is ErrNoCorpse, an answer the recovery retries like a lost one.
func (p *playPlayer) CorpseLocation(ctx context.Context) (driver.PlayCorpse, error) {
	c, err := p.s.CorpseLocation(ctx)
	if err != nil {
		switch {
		case errors.Is(err, ErrCorpseUnknown), errors.Is(err, ErrCorpseOnTransport), errors.Is(err, ErrNotReady):
			return driver.PlayCorpse{}, driver.ErrNoCorpse
		case errors.Is(err, ErrCorpseRefresh):
			return driver.PlayCorpse{}, driver.ErrCorpseRefresh
		}
		return driver.PlayCorpse{}, playPortErr(err)
	}
	return driver.PlayCorpse{
		Pos:     driver.Vec3{c.X, c.Y, c.Z},
		Map:     uint32(c.MapID),
		ShowMap: uint32(c.ShowMapID),
	}, nil
}

// ReclaimDelay is the server's announced corpse-reclaim delay still to run: a reclaim sent before it ends is ignored
// in silence (MiscHandler.cpp:486-488). A delay beyond the model's own maximum is not waited out, so it reads as 0 and
// the reclaim answers ErrReclaimTooEarly rather than leaving the ghost standing for days.
func (p *playPlayer) ReclaimDelay() time.Duration {
	s := p.s
	now := s.transport().Now()
	s.observeSelf(now)
	d := s.deathState()
	if d.phase != DeathGhost && d.phase != DeathResurrecting {
		return 0
	}
	if !d.haveReclaim || d.reclaimBogus {
		return 0
	}
	if left := d.reclaimEnd.Sub(now); left > 0 {
		return left
	}
	return 0
}

// ReclaimCorpse sends CMSG_RECLAIM_CORPSE and waits for the resurrection. A character already alive has nothing to
// reclaim (that is the state the call was after). The delay, the radius and the map are the death model's checks, and
// sent runs as the packet really goes out (nothing is sent by a refused call).
func (p *playPlayer) ReclaimCorpse(ctx context.Context, sent func()) error {
	err := p.s.reclaimCorpse(ctx, sent)
	switch {
	case err == nil, errors.Is(err, ErrNotGhost):
		return nil
	case errors.Is(err, ErrReclaimTooEarly):
		return driver.ErrReclaimTooEarly
	case errors.Is(err, ErrCorpseTooFar):
		return driver.ErrCorpseTooFar
	case errors.Is(err, ErrCorpseUnknown):
		return driver.ErrCorpseUnknown
	case errors.Is(err, ErrCorpseRefresh):
		return driver.ErrCorpseRefresh
	}
	return playPortErr(err)
}

// LinkDead reports whether the session's link has died. A call its own deadline ended answers the context's error
// rather than ErrLinkLost, so the corpse run asks the link before it reads a spent budget as the recovery's own.
func (p *playPlayer) LinkDead() bool { return p.s.linkDead() != nil }

// Loot opens one corpse or one game object's window, votes greed on every roll the window starts (D-9), takes
// everything and closes it, all through the session's loot flow. A corpse the dynamic flag does not show lootable is
// not tried (the server would only answer a refusal), and a window that never opens is ErrCannotLoot.
func (p *playPlayer) Loot(ctx context.Context, guid wire.GUID) error {
	s := p.s
	if err := s.linkDead(); err != nil {
		return dungeonPortErr(err)
	}
	o, ok := s.world.Object(guid)
	if !ok {
		return driver.ErrCannotLoot
	}
	isObject := o.Info.HasGameObject || o.Type == objects.TypeGameObject
	if !isObject && o.Info.DynamicFlags&unitDynFlagLootable == 0 {
		return driver.ErrCannotLoot
	}
	release, err := s.lootTarget(ctx, o)
	defer release()
	if err != nil {
		if errors.Is(err, ErrLootRefused) || errors.Is(err, ErrNoLootWindow) {
			return driver.ErrCannotLoot
		}
		return playPortErr(err)
	}
	if !s.report.Loot.Opened || s.loot.window == nil {
		return driver.ErrCannotLoot
	}
	if err := s.voteRolls(ctx, s.loot.window, true, loot.RollGreed); err != nil {
		return playPortErr(err)
	}
	if err := s.takeLoot(ctx, s.loot.window, 0, true); err != nil {
		if errors.Is(err, ErrLootReleaseUnconfirmed) && s.linkDead() == nil && ctx.Err() == nil {
			// The window stays for lootTarget's deferred release, which gives it back once more and records the
			// outcome: an auto-closed window ignores both, and the run goes on either way.
			s.opts.logf("play: %v; continuing", err)
			return nil
		}
		return playPortErr(err)
	}
	return nil
}

// UseObject uses the game object of this entry that stands nearest the point (CMSG_GAMEOBJ_USE), walking into reach
// first when the run stopped short. The use's effect is the run's to read from Objects: a use that changes nothing is
// not an error here, because the step's own wait is what judges it. A use that opens a loot window gives it back.
func (p *playPlayer) UseObject(ctx context.Context, entry uint32, stand driver.Vec3) error {
	s := p.s
	if err := s.linkDead(); err != nil {
		return dungeonPortErr(err)
	}
	matches := s.objectsOfEntry(stand[0], stand[1], stand[2], playUseReach, int32(entry))
	if len(matches) == 0 {
		return fmt.Errorf("world: no game object of entry %d within %d yd of the stand", entry, playUseReach)
	}
	release, err := s.lootTarget(ctx, matches[0].obj)
	defer release()
	if err != nil && !errors.Is(err, ErrNoLootWindow) && !errors.Is(err, ErrLootRefused) {
		return playPortErr(err)
	}
	if s.loot.window != nil {
		if rerr := s.releaseLoot(ctx, s.loot.window); rerr != nil {
			if errors.Is(rerr, ErrLootReleaseUnconfirmed) && s.linkDead() == nil && ctx.Err() == nil {
				s.opts.logf("play: %v; continuing", rerr)
				return nil
			}
			return playPortErr(rerr)
		}
	}
	return nil
}

// Gossip talks to the nearest creature of the entry, reads its menu and picks the option the plan names, through the
// act runner's own steps (npc, open, select). A menu without the option is ErrNoGossipOption: the menu lags the
// event that adds an option, and the run asks again.
func (p *playPlayer) Gossip(ctx context.Context, entry uint32, option int) error {
	s := p.s
	if err := s.linkDead(); err != nil {
		return dungeonPortErr(err)
	}
	a := &actState{}
	step := func(verb string, args map[string]string) ActStep { return ActStep{Verb: verb, Args: args} }
	if err := s.actNPC(ctx, a, step(actVerbNPC, map[string]string{"entry": strconv.FormatUint(uint64(entry), 10)})); err != nil {
		return playPortErr(err)
	}
	if err := s.actOpen(ctx, a, step(actVerbOpen, nil)); err != nil {
		// A menu the NPC never opened is the step's to retry; a dead link or the run's own end is not.
		if errors.Is(err, errActNoMenu) && ctx.Err() == nil {
			return driver.ErrNoGossipMenu
		}
		return playPortErr(err)
	}
	has := false
	for _, o := range a.menu.Options {
		if int(o.ID) == option {
			has = true
			break
		}
	}
	if !has || a.quests != nil {
		_ = s.actClose(ctx, a, step(actVerbClose, nil))
		return driver.ErrNoGossipOption
	}
	return playPortErr(s.actSelect(ctx, a, step(actVerbSelec, map[string]string{"option": strconv.Itoa(option)})))
}

// Objects is the game objects in the agent's own view, with the state a plan names (the raw GOState: 0 active, 1
// ready, 2 active_alt; any other value reads as "").
func (p *playPlayer) Objects() []driver.PlayObject {
	s := p.s
	var x, y, z float32
	if s.mover != nil {
		x, y, z, _ = s.mover.Position()
	}
	objs := s.world.GameObjects(x, y, z)
	out := make([]driver.PlayObject, 0, len(objs))
	now := s.Now()
	for _, o := range objs {
		px, py, pz, known := s.world.PositionKnown(o, now)
		if !known {
			// A boat has no position this phase; a plan cannot place a step at 0,0,0.
			continue
		}
		out = append(out, driver.PlayObject{
			GUID:  o.GUID,
			Entry: uint32(o.Info.Entry),
			Pos:   driver.Vec3{px, py, pz},
			State: playObjectState(o.Info.GOState),
		})
	}
	return out
}

// playObjectState is a GOState in the words a plan names it by.
func playObjectState(st int8) string {
	switch st {
	case 0:
		return "active"
	case 1:
		return "ready"
	case 2:
		return "active_alt"
	}
	return ""
}

// compile-time interface checks: the player run's ports must stay satisfiable by these types.
var (
	_ driver.Owner         = (*playOwner)(nil)
	_ driver.GroupPort     = (*playGroup)(nil)
	_ driver.RaidGroupPort = (*playGroup)(nil)
	_ driver.PlayerPort    = (*playPlayer)(nil)
)
