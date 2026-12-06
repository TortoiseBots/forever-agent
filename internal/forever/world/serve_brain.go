package world

// The brain on a serving session (#313 piece 1 phase 4). The client brain (internal/brain) plays the
// player's own character on Forever: a brain.Game over the loop's session reads the model, casts through
// the cast port (cast_port.go) and gets the server's own spell table injected as its spell data, so no
// rule reads the Turtle spell table. The controller belongs to the daemon and outlives a reconnect; the
// game reads whatever session is installed.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pjerra/forever-agent/internal/brain"
	"github.com/pjerra/forever-agent/internal/events"
	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/objects"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/rpc"
	"github.com/pjerra/forever-agent/internal/spells"
	"github.com/pjerra/forever-agent/internal/spellstate"
	"github.com/pjerra/forever-agent/internal/trace"
	neutral "github.com/pjerra/forever-agent/internal/world"
)

// brainReadTimeout bounds one of the brain's reads off the loop: a read queued behind a long cast is
// dropped (an empty answer) instead of stalling the tick.
const brainReadTimeout = 2 * time.Second

// sessionSpellData is brain.SpellData over the session's Forever spell table, read at each lookup, so a
// reconnect's session brings its table without rebuilding the brain.
type sessionSpellData struct{ st *serveState }

// Lookup is the spell's row in the brain's metadata shape.
func (d sessionSpellData) Lookup(id uint32) (spells.Meta, bool) {
	tab := d.st.brainSpells.Load()
	if tab == nil {
		return spells.Meta{}, false
	}
	sp, ok := tab.Lookup(id)
	if !ok {
		return spells.Meta{}, false
	}
	return sp.Meta(), true
}

// Name is the table's name for the spell.
func (d sessionSpellData) Name(id uint32) string {
	if tab := d.st.brainSpells.Load(); tab != nil {
		return tab.Name(id)
	}
	return ""
}

// IDsByName are the table's ids of a name.
func (d sessionSpellData) IDsByName(name string) []uint32 {
	if tab := d.st.brainSpells.Load(); tab != nil {
		return tab.IDsByName(name)
	}
	return nil
}

// maxBrainGUIDs bounds the GUID map: the oldest assignments are dropped past it, so a daemon that stays up
// does not grow the map with every unit it ever saw. A dropped unit is mapped again when it is next in view,
// which is all a decision of the current tick needs.
const maxBrainGUIDs = 1 << 16

// brainGUIDs maps a Forever GUID onto the brain's neutral GUID and back. The neutral type is 64 bits
// wide and a Forever GUID is 128, so the map is the authority: a value is assigned once per wire GUID
// and kept, and the target calls translate through it. A read closure converts its rows on the session
// loop while the brain's own goroutine translates targets, so every method takes the lock.
type brainGUIDs struct {
	mu      sync.Mutex
	toWire  map[neutral.GUID]wire.GUID
	toBrain map[wire.GUID]neutral.GUID
	order   []wire.GUID // assignment order, oldest first
}

// brain is the neutral GUID of a wire GUID, assigned on first sight; 0 stays 0.
func (m *brainGUIDs) brain(g wire.GUID) neutral.GUID {
	if g.IsZero() {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.toBrain == nil {
		m.toBrain = map[wire.GUID]neutral.GUID{}
		m.toWire = map[neutral.GUID]wire.GUID{}
	}
	if b, ok := m.toBrain[g]; ok {
		return b
	}
	b := neutral.GUID(g.Low ^ g.High*0x9E3779B97F4A7C15)
	for {
		if b == 0 {
			b = 1
		}
		if other, taken := m.toWire[b]; !taken || other == g {
			break
		}
		b++
	}
	if len(m.order) >= maxBrainGUIDs {
		oldest := m.order[0]
		m.order = m.order[1:]
		if b, ok := m.toBrain[oldest]; ok {
			delete(m.toWire, b)
			delete(m.toBrain, oldest)
		}
	}
	m.toBrain[g] = b
	m.toWire[b] = g
	m.order = append(m.order, g)
	return b
}

// wire is the wire GUID a neutral GUID was made from, or the empty GUID.
func (m *brainGUIDs) wire(g neutral.GUID) wire.GUID {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.toWire[g]
}

// brainGame is brain.Game over a serving session. call posts an action to the session loop and read a
// read (both answer while the link is down, which an action does not); a test may pass ones that run
// inline on a session it owns. state is the session's spell state, which a brain reads off the loop.
type brainGame struct {
	call  func(context.Context, func(*session) (any, error)) (any, error)
	read  func(context.Context, func(*session) (any, error)) (any, error)
	state func() *spellstate.State
	// emit appends an event without the loop: the controller's own start and stop events run on the
	// caller's goroutine, which is the loop's during brain_start and brain_stop, so a queued append
	// there would wait on the very goroutine that is running it.
	emit  func(Event)
	guids brainGUIDs
	none  *spellstate.State // the empty answer before a session existed
	// brain is the daemon's brain this game drives: a cast registers its cancel there, so brain_stop ends the
	// wait at once even when the tick's own deadline ran out first (castContext ignores that deadline).
	brain *serveBrain
}

// newBrainGame makes the game of a serving daemon.
func newBrainGame(st *serveState) *brainGame {
	return &brainGame{
		call:  st.call,
		read:  st.callDead,
		state: func() *spellstate.State { return st.brainState.Load() },
		emit:  st.brainEvent,
		none:  spellstate.New(nil),
	}
}

// brainEvent appends one event to the installed session's log. The log is made at install, on the loop;
// its Append takes its own lock, so the brain's goroutine and the controller's caller may both append.
func (st *serveState) brainEvent(e Event) {
	if s := st.session.Load(); s != nil {
		s.event(e)
	}
}

// readValue runs one read closure and returns its value; an error (a dead loop, the timeout) is an empty read.
func (g *brainGame) readValue(fn func(*session) any) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), brainReadTimeout)
	defer cancel()
	return g.read(ctx, func(s *session) (any, error) { return fn(s), nil })
}

// Self is the player's own unit row.
func (g *brainGame) Self() (neutral.Unit, bool) {
	v, err := g.readValue(func(s *session) any {
		self := s.selfOrMover()
		if self.IsZero() || s.world == nil {
			return nil
		}
		o, ok := s.world.Object(self)
		if !ok {
			return nil
		}
		return g.unit(s, o, self, s.Now())
	})
	u, ok := v.(neutral.Unit)
	return u, ok && err == nil
}

// Units lists the units in view, nearest first, the player excluded, with the reaction filled in.
func (g *brainGame) Units() []neutral.Unit {
	v, err := g.readValue(func(s *session) any {
		if s.world == nil {
			return []neutral.Unit(nil)
		}
		self := s.selfOrMover()
		now := s.Now()
		seen := s.world.Units(s.MoverX(), s.MoverY(), s.MoverZ())
		templates := make([]int32, 0, len(seen))
		for _, o := range seen {
			templates = append(templates, o.Info.FactionTemplate)
		}
		hostile := s.reactionsFor(templates) // one batch; the core's own direction
		out := make([]neutral.Unit, 0, len(seen))
		for _, o := range seen {
			if o.GUID == self {
				continue
			}
			u := g.unit(s, o, self, now)
			u.Hostile = hostile[o.Info.FactionTemplate]
			out = append(out, u)
		}
		return out
	})
	if err != nil {
		return nil
	}
	out, _ := v.([]neutral.Unit)
	return out
}

// Party is the group roster.
func (g *brainGame) Party() []brain.Member {
	v, err := g.readValue(func(s *session) any {
		info := s.servePartyInfo()
		out := make([]brain.Member, 0, len(info.Members))
		for _, m := range info.Members {
			out = append(out, brain.Member{Name: m.Name, GUID: g.guids.brain(wire.GUID(m.GUID)), Online: m.Online, Dead: m.Dead})
		}
		return out
	})
	if err != nil {
		return nil
	}
	out, _ := v.([]brain.Member)
	return out
}

// Selected is the unit the player has targeted: the serving runtime's selection, else the model's own
// target field.
func (g *brainGame) Selected() neutral.GUID {
	v, _ := g.readValue(func(s *session) any {
		var target wire.GUID
		if s.serveRT != nil {
			target = s.serveRT.target
		}
		if target.IsZero() && s.world != nil {
			if o, ok := s.world.Object(s.selfOrMover()); ok {
				target = o.Info.Target
			}
		}
		return g.guids.brain(target)
	})
	out, _ := v.(neutral.GUID)
	return out
}

// Spells is the session's spell state: the spellbook, the cooldowns, the cast and the channel.
func (g *brainGame) Spells() *spellstate.State {
	if st := g.state(); st != nil {
		return st
	}
	return g.none
}

// Items is the character's inventory.
func (g *brainGame) Items() []neutral.Item {
	v, err := g.readValue(func(s *session) any {
		inv := s.inventoryNow()
		out := make([]neutral.Item, 0, len(inv.Items))
		for _, it := range inv.Items {
			out = append(out, neutral.Item{Bag: it.Container, Slot: it.Slot, GUID: g.guids.brain(it.GUID),
				Entry: uint32(max(it.Entry, 0)), Count: it.Count})
		}
		return out
	})
	if err != nil {
		return nil
	}
	out, _ := v.([]neutral.Item)
	return out
}

// Cast casts one spell through the cast port: the spell data decides the target block, and the spell
// state refuses a cast beside a running one. A refusal the server names is an error here (the action
// failed), and the state has also recorded it for the brain's holds.
func (g *brainGame) Cast(ctx context.Context, spell uint32, target neutral.GUID) error {
	if spell == 0 {
		return errors.New("cast needs a spell id")
	}
	to := g.guids.wire(target)
	if target != 0 && to.IsZero() {
		// A non-zero target the map never assigned is a unit this session never showed: the empty GUID would
		// make the port cast at the player or the selection instead, so the call is refused here.
		return fmt.Errorf("cast: unit %s is not one this session has seen", target)
	}
	// The brain's DoTimeout bounds one tick's action; a cast is not a tick: the server answers a cast when the
	// spell's own cast time has run out (a six-second Pyroblast is a success, not a three-second failure), and
	// the port's wait is already bounded by castWaitMax. A stop still cuts the cast at once.
	cctx, cancel := castContext(ctx)
	defer cancel()
	if g.brain != nil {
		untrack := g.brain.trackCast(cancel)
		defer untrack()
	}
	// done closes when the loop's own call ends, cleanup included (the cancel packet an abandoned cast sends).
	// The queue hands a cancelled call back before the loop is done with it, so a stop that returned here would
	// report a cancel it had not yet sent; waiting for a call the loop had started is what makes the answer true.
	// A call not yet started needs no wait: the loop runs it before any other action on the character.
	done := make(chan struct{})
	var started atomic.Bool
	_, err := g.call(cctx, func(s *session) (any, error) {
		started.Store(true)
		defer close(done)
		outcome, err := s.CastPort(cctx, spell, to)
		if err != nil {
			return nil, err
		}
		if outcome != "success" {
			return nil, fmt.Errorf("cast: the server refused the spell: %s", outcome)
		}
		return nil, nil
	})
	if cctx.Err() != nil && started.Load() {
		select {
		case <-done:
		case <-time.After(castAbandonWait):
		}
	}
	return err
}

// castContext is a cast's context: the port's own hard wait (castWaitMax) instead of the caller's tick budget,
// while an explicit cancel (brain_stop, the daemon ending) still ends it. A deadline that runs out is only the
// tick's, so it is not forwarded.
func castContext(ctx context.Context) (context.Context, context.CancelFunc) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), castWaitMax)
	stop := context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			cancel()
		}
	})
	return c, func() {
		stop()
		cancel()
	}
}

// Face turns the character toward a unit in view.
func (g *brainGame) Face(ctx context.Context, target neutral.GUID) error {
	to := g.guids.wire(target)
	_, err := g.call(ctx, func(s *session) (any, error) {
		o, ok := s.world.Object(to)
		if !ok {
			return nil, fmt.Errorf("face: unit %s is not in view", to)
		}
		return nil, s.serveFace(o)
	})
	return err
}

// Target selects a unit.
func (g *brainGame) Target(ctx context.Context, target neutral.GUID) error {
	to := g.guids.wire(target)
	_, err := g.call(ctx, func(s *session) (any, error) {
		if _, ok := s.world.Object(to); !ok {
			return nil, fmt.Errorf("target: unit %s is not in view", to)
		}
		return nil, s.brainSelect(to)
	})
	return err
}

// brainSelect sends CMSG_SET_SELECTION and records the selection where serveCast reads it.
func (s *session) brainSelect(guid wire.GUID) error {
	if err := s.transport().Send(wire.CMSGSetSelection, combat.BuildSetSelection(guid)); err != nil {
		return fmt.Errorf("world: CMSG_SET_SELECTION: %w", err)
	}
	if s.serveRT != nil {
		s.serveRT.target = guid
	}
	return nil
}

// Attack starts an auto attack on the selected target: one CMSG_ATTACK_SWING, as the brain's fight loop
// expects (the Turtle session's Attack is the same one packet).
func (g *brainGame) Attack(ctx context.Context) error {
	_, err := g.call(ctx, func(s *session) (any, error) {
		var target wire.GUID
		if s.serveRT != nil {
			target = s.serveRT.target
		}
		if target.IsZero() && s.world != nil {
			if o, ok := s.world.Object(s.selfOrMover()); ok {
				target = o.Info.Target
			}
		}
		if target.IsZero() {
			return nil, errors.New("attack: no target selected")
		}
		if _, err := s.liveUnit(target); err != nil {
			return nil, err
		}
		return nil, s.transport().Send(wire.CMSGAttackSwing, combat.BuildAttackSwing(target))
	})
	return err
}

// StopAttack stops the auto attack.
func (g *brainGame) StopAttack(ctx context.Context) error {
	_, err := g.call(ctx, func(s *session) (any, error) {
		return nil, s.transport().Send(wire.CMSGAttackStop, combat.BuildAttackStop())
	})
	return err
}

// UseItem refuses: CMSG_USE_ITEM carries the item's on-use spell, and the client holds no item data
// that names it (Item.db2 has no spell column), so the brain's item actions cannot be sent on this path. The
// refusal is brain.ErrNoItemData, so the brain passes the item over instead of failing every tick.
func (g *brainGame) UseItem(_ context.Context, entry uint32) error {
	return fmt.Errorf("use_item: entry %d: %w", entry, brain.ErrNoItemData)
}

// Emit appends one brain event to the session's event log.
func (g *brainGame) Emit(e events.Event) {
	if g.emit == nil {
		return
	}
	g.emit(Event{Kind: e.Kind, SpellID: e.SpellID, Amount: e.Amount, Crit: e.Crit, Party: e.Party,
		Text: e.Text, TargetGUID: eventGUID(g.guids.wire(e.TargetGUID)), Data: e.Data})
}

var _ brain.Game = (*brainGame)(nil)

// unit converts the model's object into the brain's unit row.
func (g *brainGame) unit(s *session, o *objects.Object, self wire.GUID, now time.Time) neutral.Unit {
	x, y, z := o.Position(now)
	sx, sy, sz := s.MoverX(), s.MoverY(), s.MoverZ()
	u := neutral.Unit{
		GUID:  g.guids.brain(o.GUID),
		Type:  brainUnitType(o.Type),
		Entry: uint32(max(o.Info.Entry, 0)),
		Name:  s.world.Name(o),
		X:     x, Y: y, Z: z, O: o.O,
		Distance:   objects.Distance(sx, sy, sz, x, y, z),
		Distance2D: objects.Distance(sx, sy, 0, x, y, 0),
		Health:     uint32(max(o.Info.Health, 0)),
		MaxHealth:  uint32(max(o.Info.MaxHealth, 0)),
		PowerType:  o.Info.DisplayPower,
		Level:      uint32(max(o.Info.Level, 0)),
		Class:      o.Info.Class,
		Faction:    uint32(max(o.Info.FactionTemplate, 0)),
		Target:     g.guids.brain(o.Info.Target),
		Flags:      o.Info.Flags,
		NPCFlags:   o.Info.NpcFlags,
		InCombat:   o.InCombat,
		Dead:       o.Dead,
		Ghost:      o.Ghost,
		StandState: brainStandState(o.Info.StandState),
		// Moving is the run's own spline, as the serve rows read it: the brain's movement conditions must see the
		// walk the model is following, not a standing player.
		Moving: o.Spline != nil && !o.SplineAt.IsZero() && now.Sub(o.SplineAt) < time.Duration(o.Spline.MoveTime)*time.Millisecond,
	}
	// The power array is in the class's slot order, not by type: PowerValue resolves the display power
	// through the unit's own slot map (a warrior's rage is not slot 1, a rogue's energy is not slot 3).
	if power, maxPower := o.Info.PowerValue(); power > 0 || maxPower > 0 {
		u.Power = uint32(max(power, 0))
		u.MaxPower = uint32(max(maxPower, 0))
	}
	if s.party != nil {
		for _, m := range s.party.SnapshotOf() {
			if m.GUID == o.GUID {
				u.InParty = true
				break
			}
		}
	}
	if cs, ok := s.world.Combat(o.GUID); ok && cs.Cast != nil {
		cast := &neutral.Cast{SpellID: uint32(max(cs.Cast.SpellID, 0)), Name: s.spellName(cs.Cast.SpellID),
			Target: g.guids.brain(cs.Cast.Target)}
		ends := cs.Cast.Ends().Sub(now).Milliseconds()
		cast.EndsInMS = &ends
		u.Casting = cast
	}
	for _, a := range s.world.AurasOf(o.GUID, now) {
		au := neutral.Aura{Slot: int(a.Slot), SpellID: uint32(max(a.SpellID, 0)), Name: s.spellName(a.SpellID),
			Stacks: int(max(a.Applications, 1))}
		if meta, ok := s.spellTable().Lookup(uint32(a.SpellID)); ok {
			au.Harmful = meta.Flags().Has(spells.FlagHarmful)
		}
		if a.HasDuration {
			if left := a.ExpiresAt.Sub(now).Milliseconds(); left > 0 {
				au.RemainingMS = &left
			}
		}
		u.Auras = append(u.Auras, au)
	}
	if o.GUID == self {
		if pts, target := s.comboPoints(); pts > 0 {
			u.ComboPoints, u.ComboTarget = pts, g.guids.brain(target)
		}
	}
	return u
}

// brainUnitType names a unit's object type the way the 1.12 snapshot does: "player" or "creature". The
// other model types keep their own name.
func brainUnitType(t uint8) string {
	switch t {
	case objects.TypePlayer, objects.TypeActivePlayer:
		return "player"
	case objects.TypeUnit:
		return "creature"
	}
	return objects.TypeName(t)
}

// brainStandState names byte 0 of UNIT_FIELD_BYTES_1 as the stand_state event does.
func brainStandState(v uint8) string {
	switch v {
	case 0:
		return "stand"
	case 1:
		return "sit"
	case 2, 4, 5, 6:
		return "sit_chair"
	case 3:
		return "sleep"
	case 7:
		return "dead"
	case 8:
		return "kneel"
	}
	return fmt.Sprintf("unknown(%d)", v)
}

// serveBrain is the daemon's brain: one controller over the serving session, started by brain_start.
type serveBrain struct {
	st   *serveState
	ctl  *brain.Controller
	stop context.CancelFunc

	// casts are the casts waiting now, by sequence: a stop ends them before the controller's own context, so a
	// cast whose tick deadline already ran out (castContext ignores it) still ends with the stop.
	mu       sync.Mutex
	casts    map[uint64]context.CancelFunc
	nextCast uint64
	// stopping holds the driver guard from the moment brain_stop takes the brain until its loop-side spell
	// cleanup has run: the controller is already not running then, and a driver that started in that gap could
	// have its own spell cancelled by the cleanup.
	stopping atomic.Bool
	// stopMu serializes the stop sequence: two stops at once must not clear the guard while the other's cleanup
	// still runs.
	stopMu sync.Mutex
}

// newServeBrain builds the daemon's brain over st; the controller starts idle.
func newServeBrain(st *serveState) *serveBrain {
	root, cancel := context.WithCancel(context.Background())
	cfg := brain.DefaultConfig()
	cfg.Data = sessionSpellData{st: st}
	g := newBrainGame(st)
	b := &serveBrain{st: st, stop: cancel, casts: make(map[uint64]context.CancelFunc)}
	g.brain = b
	b.ctl = brain.NewController(root, g, cfg)
	return b
}

// trackCast registers a cast's cancel and returns the call that unregisters it.
func (b *serveBrain) trackCast(cancel context.CancelFunc) func() {
	b.mu.Lock()
	n := b.nextCast
	b.nextCast++
	b.casts[n] = cancel
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(b.casts, n)
		b.mu.Unlock()
	}
}

// cancelCasts ends every cast waiting now: the stop is the brain's (brain_stop, Close), so no spell stays on the
// wire while another driver takes the character.
func (b *serveBrain) cancelCasts() {
	b.mu.Lock()
	for _, cancel := range b.casts {
		cancel()
	}
	b.mu.Unlock()
}

// Close stops the brain and its controller; the daemon calls it on exit.
func (b *serveBrain) Close() {
	b.cancelCasts()
	b.stop()
	b.ctl.Close()
}

// driverError names the loop action already driving the character, or nil. A brain started beside one would send
// its own casts and movement for the same character, so the two would fight for it: brain_start refuses instead,
// as the Turtle daemon does when a dungeon run owns its brain (brain_methods.go, brainLease). The module's own
// runs are read from its cards, which are this character's bindings and their run states; a character the module
// does not hold at all is a bare session, where a brain needs no module. A status read that fails while the
// caller is still there proves nothing about the runs it could not list, so it refuses too: a run the read
// could not see must not start beside this brain. A read that failed because the caller went away is the
// caller's error, never "nothing is driving".
func (b *serveBrain) driverError(ctx context.Context, s *session) error {
	if lead := b.st.runningFollowLead(); lead != "" {
		return &rpc.Error{Code: rpc.CodeGame, Message: "brain_start: follow_start is driving the character (following " + lead + "); follow_stop it first"}
	}
	ctl, err := s.serveDungeonCtl()
	if err != nil {
		return nil
	}
	rep, err := ctl.Status(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &rpc.Error{Code: rpc.CodeGame, Message: "brain_start: the dungeon module did not answer (" + err.Error() + "), so a run beside it cannot be ruled out; try again once the module answers"}
	}
	for _, card := range rep.Cards {
		if card.Run == nil || (card.Run.State != "running" && card.Run.State != "paused") {
			continue
		}
		return &rpc.Error{Code: rpc.CodeGame, Message: "brain_start: dungeon_run is driving the character (" + card.Run.Lead +
			"'s run of " + card.Run.Plan + " is " + card.Run.State + "); dungeon_stop it first"}
	}
	return nil
}

// brainRunning says whether a client brain owns the character now: the other driver starts (follow_start,
// dungeon_run) refuse beside it, the way brain_start refuses beside them. A brain whose stop is still ending its
// spell owns the character too, until the stop's cleanup has run.
func (st *serveState) brainRunning() bool {
	return st.brain != nil && (st.brain.stopping.Load() || st.brain.ctl.Running())
}

// brainDriverError refuses a run verb that would drive the character beside a running brain. `name` is the
// method the user called, so the refusal names the door it came through.
func (st *serveState) brainDriverError(name string) error {
	if !st.brainRunning() {
		return nil
	}
	return &rpc.Error{Code: rpc.CodeGame, Message: name + ": brain_start is driving the character (brain_stop it first)"}
}

// moduleRunDrives reports whether a raw module command line starts or resumes a run: `.tb run start` and
// `.tb run resume` make the module drive the character just as the typed verbs do, so the raw doors (gm, bot,
// chat, commander cmd) must refuse them beside a running brain too. The core accepts a leading `.` or `!` as the
// command mark, the bot door also takes `.bot`, and its command parser resolves a prefix, so every spelling is
// read the same way.
func moduleRunDrives(text string) bool {
	f := strings.Fields(strings.ToLower(text))
	if len(f) < 2 {
		return false
	}
	// The marks are spelled from pieces, like serveTBPrefix: this package builds no `.tb` command line
	// (dungeon_send_test.go), it only reads the ones a caller names.
	switch f[0] {
	case "." + "tb", "!" + "tb", "tb", serveBotPrefix, "!" + "bot", "bot":
		f = f[1:]
	default:
		return false
	}
	if len(f) < 2 || !moduleWordIs(f[0], "run") {
		return false
	}
	return moduleWordIs(f[1], "start") || moduleWordIs(f[1], "resume")
}

// moduleWordIs reports whether a typed command word is that word or a prefix of it: the core's parser resolves
// prefixes, so `ru start` reaches `run start`. A short prefix may be ambiguous and refused by the core anyway;
// refusing it beside a running brain costs nothing, while missing it lets a run drive.
func moduleWordIs(word, full string) bool {
	return word != "" && len(word) <= len(full) && strings.HasPrefix(full, word)
}

// start serves brain_start: the parameters are the Turtle daemon's, and the brain refuses bad ones as it
// does there (ErrRunning is a game error, the rest invalid parameters).
func (b *serveBrain) start(p serveBrainStartParams) (brain.Status, error) {
	if p.RunID != "" && !trace.ValidRunID(p.RunID) {
		return brain.Status{}, &rpc.Error{Code: rpc.CodeInvalidParams, Message: "run_id must be letters, digits, dot, underscore or dash, at most 64 characters"}
	}
	if b.st.brainSpells.Load() == nil {
		return brain.Status{}, &rpc.Error{Code: rpc.CodeNotInWorld, Message: "brain_start needs the character in the world"}
	}
	st, err := b.ctl.Start(brain.Params{Strategies: p.Strategies, Role: p.Role, Tank: p.Tank,
		NoMove: p.NoMove, Rotation: p.Rotation, RunID: p.RunID})
	if err != nil {
		if errors.Is(err, brain.ErrRunning) {
			return brain.Status{}, &rpc.Error{Code: rpc.CodeGame, Message: err.Error()}
		}
		return brain.Status{}, &rpc.Error{Code: rpc.CodeInvalidParams, Message: err.Error()}
	}
	return st, nil
}

// serveBrainStartParams is brain_start's input: the Turtle daemon's fields minus the trace settings (a
// serving session has no trace file of its own).
type serveBrainStartParams struct {
	Strategies []string `json:"strategies"`
	Role       string   `json:"role,omitempty"`
	Tank       string   `json:"tank,omitempty"`
	NoMove     bool     `json:"no_move,omitempty"`
	Rotation   string   `json:"rotation,omitempty"`
	RunID      string   `json:"run_id,omitempty"`
}

// registerBrainMethods wires brain_start, brain_stop and brain_status: the client brain plays the serving
// character (tune_list and tune_set stay refused, serve_rpc_methods.go).
func registerBrainMethods(srv *rpc.Server, st *serveState, b *serveBrain) {
	// The method table is built from a bare serveState (ServeRPCMethods), which has no brain: the names
	// must exist there, and a call on such a state is an internal error, never a nil dereference.
	needBrain := func() (brain.Status, error) {
		return brain.Status{}, &rpc.Error{Code: rpc.CodeInternal, Message: "internal: no brain on this serve state"}
	}
	srv.Register("brain_start", serveCallTyped(st, func(s *session, ctx context.Context, p serveBrainStartParams) (brain.Status, error) {
		if b == nil {
			return needBrain()
		}
		if s.selfGUID().IsZero() {
			return brain.Status{}, &rpc.Error{Code: rpc.CodeNotInWorld, Message: "brain_start needs the character in the world"}
		}
		if st.lifecycle() != serveOnline {
			return brain.Status{}, st.actionError()
		}
		if b.stopping.Load() {
			return brain.Status{}, &rpc.Error{Code: rpc.CodeGame, Message: "brain_start: a brain_stop is still ending the brain's spell (brain_status shows it idle); try again"}
		}
		if err := b.driverError(ctx, s); err != nil {
			return brain.Status{}, err
		}
		// The driver read may have taken a while: a caller that went away, or a link that dropped under it,
		// must not leave a brain the call never answered for.
		if err := ctx.Err(); err != nil {
			return brain.Status{}, err
		}
		if err := st.actionError(); err != nil {
			return brain.Status{}, err
		}
		bs, err := b.start(p)
		if err != nil {
			return brain.Status{}, err
		}
		// A stop that began while the controller was starting would otherwise be undone by this start: the brain
		// is stopped again, before the stop's cleanup runs under it.
		if b.stopping.Load() {
			b.ctl.Stop()
			return brain.Status{}, &rpc.Error{Code: rpc.CodeGame, Message: "brain_start: a brain_stop is still ending the brain's spell; try again"}
		}
		// A cancel that landed while the controller was committing would otherwise leave a brain running that
		// the caller was told nothing about: the start it asked for is undone instead.
		if cerr := ctx.Err(); cerr != nil {
			b.ctl.Stop()
			return brain.Status{}, cerr
		}
		return bs, nil
	}))
	// brain_status and brain_stop answer on the RPC goroutine, not the session loop: the status needs no
	// session, and a stop must reach the controller while the link is down (the brain outlives a reconnect)
	// and without waiting behind a world action.
	srv.Register("brain_status", rpc.Typed(func(_ context.Context, _ serveEmpty) (brain.Status, error) {
		if b == nil {
			return needBrain()
		}
		return b.ctl.Status(), nil
	}))
	srv.Register("brain_stop", rpc.Typed(func(_ context.Context, _ serveEmpty) (brain.Status, error) {
		if b == nil {
			return needBrain()
		}
		b.stopMu.Lock()
		defer b.stopMu.Unlock()
		// A brain that is not running owns no spell: an idle stop, or a retry after another driver took over,
		// must not touch whatever is being cast now.
		if !b.ctl.Running() {
			return b.ctl.Stop(), nil
		}
		// A cast waiting now ends with the stop (its wait may already have outlived the tick's own deadline), so
		// the controller does not sit on it and the spell does not outlive the stop on the server.
		b.stopping.Store(true)
		b.cancelCasts()
		status := b.ctl.Stop()
		// A channel the brain started is not a cast wait any more (its GO was the cast's answer), and a cast the
		// loop had not reached is not cancelled by its own cleanup: the stop cancels whatever spell the character
		// still has in flight, on the loop and after the brain's own calls, so no driver inherits it. The guard
		// stays held until this call is done.
		if s := b.st.session.Load(); s != nil {
			ctx, cancel := context.WithTimeout(context.Background(), castAbandonWait)
			_, _ = b.st.call(ctx, func(s *session) (any, error) { return nil, s.cancelOwnSpell(ctx) })
			cancel()
		}
		b.stopping.Store(false)
		return status, nil
	}))
}
