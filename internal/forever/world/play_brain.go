package world

// The player run's class brain (#313 piece 1 phase 5). `forever dungeon-play --brain <preset|rotation>` hands the
// leader's own casts to internal/brain: brain.Game over this session's model, the session's Forever spell table
// injected as the brain's data, and every cast through the cast port (cast_port.go). The run's fight tick keeps the
// auto-attack swing and asks the brain for one action after it, on the run's own goroutine; there is no controller
// thread, so a brain action never races the driver's reads.
//
// The brain's movement is off (Params.NoMove): the run's walker owns where the leader stands, and the game implements
// no Mover/Sight/Ground, so a positioning or hazard strategy stays quiet. A brain without a PetGame half would never
// see the leader's pet; the game's Pet halves are the serve read and orders, so hunters and warlocks cast Call Pet,
// Revive Pet, Mend Pet (and warlocks summon) as the brain's pet strategy asks.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pjerra/forever-agent/internal/brain"
	"github.com/pjerra/forever-agent/internal/forever/driver"
	"github.com/pjerra/forever-agent/internal/forever/wire"
	"github.com/pjerra/forever-agent/internal/spells"
	"github.com/pjerra/forever-agent/internal/spellstate"
	neutral "github.com/pjerra/forever-agent/internal/world"
)

const (
	// playCastRefusalLimit is how many identical refusals of one spell in a row are a verdict, not a moment: the
	// sixth attempt sends nothing.
	playCastRefusalLimit = 5
	// playCastRefusalHold is how long a spell that reached the limit stays off. It is longer than any in-fight
	// retry window, so a brain cannot turn one refusal into a packet loop; a new fight after it may try again.
	playCastRefusalHold = 30 * time.Second
)

// castRefusal is the run's memory of one spell's refusals by the server.
type castRefusal struct {
	reason string
	count  int
	until  time.Time
}

type castTargetKey struct {
	spell  uint32
	target wire.GUID
}

const maxCastTargetRefusals = 64

func targetSpecificRefusal(outcome string) bool {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(outcome)), "_", " ")
	switch norm {
	case "bad targets", "bad implicit targets", "targets dead", "target dead",
		"out of range", "too close", "line of sight", "target not in line of sight",
		"not infront", "not in front", "unit not infront", "unit not in front",
		"immune", "target enemy", "target friendly", "target gone":
		return true
	}
	return false
}

// Cast is the Player port's cast: one spell through the session's cast port, at target (zero is the caster). A
// refusal the server names is the outcome; the fifth identical refusal in a row holds the spell, and a later call
// answers an error before anything is sent. Target-specific refusals are tracked per (spell, target) and exclude
// confirmed dead, departed, or unattackable targets so alternating targets or unrelated deaths do not defeat or
// falsely trigger the spell-wide hold.
func (p *playPlayer) Cast(ctx context.Context, spell uint32, target wire.GUID) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s := p.s
	now := s.Now()
	if h, ok := p.castRefused[spell]; ok && !h.until.IsZero() {
		if now.Before(h.until) {
			return "", fmt.Errorf("cast: spell %d is held after %d refusals (%s)", spell, h.count, h.reason)
		}
		delete(p.castRefused, spell)
	}
	tkey := castTargetKey{spell: spell, target: target}
	if !target.IsZero() {
		if h, ok := p.castTargetRefused[tkey]; ok && !h.until.IsZero() {
			if now.Before(h.until) {
				return "", fmt.Errorf("cast: spell %d is held on %s after %d refusals (%s)", spell, target, h.count, h.reason)
			}
			delete(p.castTargetRefused, tkey)
		}
	}
	outcome, err := p.castPort(ctx, spell, target)
	if err != nil {
		return outcome, err
	}
	if outcome == "success" {
		delete(p.castRefused, spell)
		if !target.IsZero() {
			delete(p.castTargetRefused, tkey)
		}
		return outcome, nil
	}
	if targetSpecificRefusal(outcome) && !target.IsZero() {
		if s.world != nil {
			if _, liveErr := s.liveUnit(target); liveErr != nil {
				return outcome, nil
			}
		}
		if p.castTargetRefused == nil {
			p.castTargetRefused = map[castTargetKey]castRefusal{}
		}
		h := p.castTargetRefused[tkey]
		if h.reason != outcome {
			h = castRefusal{reason: outcome}
		}
		h.count++
		if h.count >= playCastRefusalLimit {
			h.until = now.Add(playCastRefusalHold)
			s.opts.logf("play: spell %d on %s: the server refused it %q %d times in a row; holding it for %s",
				spell, target, outcome, h.count, playCastRefusalHold)
		}
		if len(p.castTargetRefused) >= maxCastTargetRefusals {
			for k, v := range p.castTargetRefused {
				if v.until.IsZero() || !now.Before(v.until) {
					delete(p.castTargetRefused, k)
				}
			}
			if len(p.castTargetRefused) >= maxCastTargetRefusals {
				for k := range p.castTargetRefused {
					delete(p.castTargetRefused, k)
					break
				}
			}
		}
		p.castTargetRefused[tkey] = h
		return outcome, nil
	}
	if !target.IsZero() {
		delete(p.castTargetRefused, tkey)
	}
	h := p.castRefused[spell]
	if h.reason != outcome {
		h = castRefusal{reason: outcome}
	}
	h.count++
	if h.count >= playCastRefusalLimit {
		h.until = now.Add(playCastRefusalHold)
		s.opts.logf("play: spell %d: the server refused it %q %d times in a row; holding it for %s",
			spell, outcome, h.count, playCastRefusalHold)
	}
	p.castRefused[spell] = h
	return outcome, nil
}

// castContextUntil is a cast's context bounded by deadline, not by the caller's (shorter) action budget, while an
// explicit cancel still ends it: a REST tick's pet raise may take ten seconds inside a longer rest.
func castContextUntil(ctx context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
	c, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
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

// tickBrain runs one brain action, after the fight tick's swing (longCast: the cast may wait its spell out) or from
// REST (longCast false: the cast keeps the rest's remaining deadline, brainRestDeadline). The brain records its own
// decisions and failures as events; a tick that cannot act is not the fight's error.
func (p *playPlayer) tickBrain(ctx context.Context, longCast bool) {
	if p.brain == nil {
		return
	}
	p.brain.SetRestOK(!longCast)
	p.brainLongCast = longCast
	p.brain.Tick(ctx)
	p.brainLongCast = false
}

// useBrain resolves --brain's value to a preset (or a rotation on the preset that carries it or whose class list it
// replaces), builds the brain on this session, and turns it on for the run's fights. route supplies the bosses'
// tactics as encounters, so an interrupt or dispel row the plan names is the brain's own rule.
func (p *playPlayer) useBrain(value string, route *driver.Route, runID string) error {
	params, err := playBrainParams(p.s, route, value, runID)
	if err != nil {
		return err
	}
	cfg := brain.DefaultConfig()
	cfg.Data = playSpellData{s: p.s}
	cfg.Now = p.s.Now
	b, err := brain.New(newPlayBrainGame(p), cfg, params)
	if err != nil {
		return err
	}
	p.brain = b
	p.s.opts.logf("play: brain %s (%s)", strings.TrimSpace(value), strings.Join(b.Strategies(), ", "))
	return nil
}

// playBrainParams resolves the --brain value: a preset name plays as it is; a rotation file name plays the preset
// that carries it or whose class list it replaces, with the rotation in place of that list. The plan's boss tactics
// become the brain's encounters, which is what makes a leader interrupt or dispel where the plan says so.
func playBrainParams(s *session, route *driver.Route, value, runID string) (brain.Params, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return brain.Params{}, errors.New("a preset or rotation name is required")
	}
	params := brain.Params{NoMove: true, RunID: runID, Encounters: playEncounters(route)}
	// rot:NAME is an explicit rotation choice: a preset that happens to share the name is not what the caller
	// asked for (frost_mage is both), so the rotation is loaded even then.
	if !strings.HasPrefix(strings.ToLower(v), "rot:") {
		presets, _ := brain.Strategies()
		for _, name := range presets {
			if strings.EqualFold(name, v) {
				params.Strategies = []string{name}
				// On Forever a class default preset plays its Forever rotation when one is written for it: the
				// files are checked against the Forever spell data, so the Turtle preset's class list would name
				// spells this server does not have. rot:forever_<spec>_<class> still forces a file either way.
				if classDefaultPreset(name) {
					if rot, ok := foreverRotation(name); ok {
						params.Rotation = rot.Name
					}
				}
				return params, nil
			}
		}
	}
	rot, err := brain.RotationNamed(v)
	if err != nil {
		return brain.Params{}, fmt.Errorf("%q is not a preset or a rotation (%v)", v, err)
	}
	preset, apply, err := brain.PresetForRotation(rot)
	if err != nil {
		return brain.Params{}, err
	}
	params.Strategies = []string{preset}
	if apply {
		params.Rotation = rot.Name
	}
	return params, nil
}

// classDefaultPreset says a preset is the brain's default for a class's damage role: the nine
// class defaults the forever_ rotation files are written for.
func classDefaultPreset(name string) bool {
	for _, roles := range brain.ClassPresets {
		if p, ok := roles["dps"]; ok && strings.EqualFold(p, name) {
			return true
		}
	}
	return false
}

// foreverRotation is the Forever rotation file written for a class default preset: the forever_*
// file whose `replaces` are the class list of that preset. A file for another preset is not one,
// and two files for the same preset are no default at all (the preset plays as it is).
func foreverRotation(preset string) (*brain.Rotation, bool) {
	var found *brain.Rotation
	for _, name := range brain.RotationNames() {
		if !strings.HasPrefix(name, "forever_") {
			continue
		}
		rot, err := brain.RotationNamed(name)
		if err != nil {
			continue
		}
		if p, apply, err := brain.PresetForRotation(rot); err != nil || !apply || p != preset {
			continue
		}
		if found != nil {
			return nil, false
		}
		found = rot
	}
	return found, found != nil
}

// playEncounters are the route's bosses that carry tactics, in the brain's shape: the boss and every unit the plan
// kills before it switch the encounter on, and its tactics (kill_first, never_target, interrupt, dispel, no_dispel)
// are the rules the brain bends while it is on.
func playEncounters(route *driver.Route) []brain.Encounter {
	if route == nil {
		return nil
	}
	var out []brain.Encounter
	for _, leg := range route.Legs {
		b := leg.Boss
		if b == nil || b.Tactics.Empty() {
			continue
		}
		entries := make([]uint32, 0, 1+len(b.First))
		entries = append(entries, b.Entry)
		entries = append(entries, b.First...)
		out = append(out, brain.Encounter{Name: route.Name + "/" + leg.Name, Entries: entries, Tactics: *b.Tactics})
	}
	return out
}

// playSpellData is brain.SpellData over the session's Forever table. It reads the table at each lookup, so the data
// the run injected (or the server's own) is always the one the rules see.
type playSpellData struct{ s *session }

// Lookup is the spell's row in the brain's metadata shape.
func (d playSpellData) Lookup(id uint32) (spells.Meta, bool) {
	sp, ok := d.s.spellTable().Lookup(id)
	if !ok {
		return spells.Meta{}, false
	}
	return sp.Meta(), true
}

// Name is the table's name for the spell.
func (d playSpellData) Name(id uint32) string { return d.s.spellTable().Name(id) }

// IDsByName are the table's ids of a name.
func (d playSpellData) IDsByName(name string) []uint32 { return d.s.spellTable().IDsByName(name) }

// playBrainGame is brain.Game over the player's session. The session's reads run inline: the fight tick and the
// brain are the run's one goroutine, so there is no loop to post to, and a cast is the cast port's own wait.
type playBrainGame struct {
	*brainGame
	p *playPlayer
}

// newPlayBrainGame builds the game of a player run over its session.
func newPlayBrainGame(p *playPlayer) *playBrainGame {
	s := p.s
	call := func(_ context.Context, fn func(*session) (any, error)) (any, error) { return fn(s) }
	return &playBrainGame{
		brainGame: &brainGame{
			call:  call,
			read:  call,
			state: s.ownSpellState,
			emit:  func(e Event) { s.event(e) },
			none:  spellstate.New(nil),
		},
		p: p,
	}
}

// Selected is the run's own fight target: the brain fights what the leader's fight is fighting, whichever way the
// model's selection lags.
func (g *playBrainGame) Selected() neutral.GUID {
	if !g.p.target.IsZero() {
		return g.guids.brain(g.p.target)
	}
	return g.brainGame.Selected()
}

// Units is the model's units with the run's own fight target and any in-combat unknown-reaction attacker of the party
// marked as the fight: the driver's kill order is authoritative, and on live ForeverCore (empty faction data) a mob
// attacking the player or a party member has no known reaction either. The run's target counts from the moment the
// run names it, before the walk into the swing. A dead unit, a player, an interactive NPC, or a unit the server's
// faction data calls friendly or neutral stays out.
func (g *playBrainGame) Units() []neutral.Unit {
	out := g.brainGame.Units()
	var targetID neutral.GUID
	if !g.p.target.IsZero() {
		targetID = g.guids.brain(g.p.target)
	}
	party := g.partyTargetGUIDs(out)
	for i := range out {
		if targetID != 0 && out[i].GUID == targetID {
			if g.mayBeTheFight(out[i]) {
				out[i].Hostile = true
				out[i].InCombat = true
			}
			continue
		}
		if !out[i].Hostile && out[i].InCombat && party[out[i].Target] && g.mayBeTheFight(out[i]) {
			out[i].Hostile = true
		}
	}
	return out
}

func (g *playBrainGame) partyTargetGUIDs(out []neutral.Unit) map[neutral.GUID]bool {
	targets := map[neutral.GUID]bool{}
	if self := g.p.s.selfOrMover(); !self.IsZero() {
		targets[g.guids.brain(self)] = true
	}
	p := g.p.s.party
	if p == nil || !p.RosterValid {
		return targets
	}
	deadInView := map[neutral.GUID]bool{}
	for i := range out {
		if out[i].Dead || (out[i].MaxHealth > 0 && out[i].Health == 0) {
			deadInView[out[i].GUID] = true
		}
	}
	for _, m := range p.SnapshotOf() {
		if !m.Connected || (m.Full && m.Health == 0) {
			continue
		}
		id := g.guids.brain(m.GUID)
		if !deadInView[id] {
			targets[id] = true
		}
	}
	return targets
}

// mayBeTheFight says whether the run's own target can be forced into the fight. A dead unit, a player, an
// interactive NPC and a unit the server's faction data calls friendly or neutral cannot. A unit whose reaction
// the server does not name can: that is the live ForeverCore shape (empty faction data) where the run's own kill
// order is the only evidence there is.
func (g *playBrainGame) mayBeTheFight(u neutral.Unit) bool {
	if u.Dead || (u.Health == 0 && u.MaxHealth > 0) || u.Type == "player" || u.NPCFlags != 0 ||
		u.Flags&(unitFlagNonAttackable|unitFlagNotAttackable|unitFlagNonAttackable2) != 0 {
		return false
	}
	if u.Faction == 0 {
		return true
	}
	reactions := g.p.s.reactionsFor([]int32{int32(u.Faction)})
	hostile, known := reactions[int32(u.Faction)]
	return !known || hostile
}

// Focus is the driver's kill order: ValFight takes this unit before the tank's target, a mob on the player or the
// selection, so ordinary damage and pet attacks stay on the skull the party was ordered onto. An interrupt or a heal
// names its own unit in its cast.
func (g *playBrainGame) Focus() neutral.GUID {
	if g.p.target.IsZero() {
		return 0 // outside the run's fight (the REST tick): no skull to follow
	}
	return g.guids.brain(g.p.target)
}

// Hit is the brain's HitGame over the session's own combat packets: the run has seen the tank land damage on the mob
// its opening delay waits for.
func (g *playBrainGame) Hit(attacker, victim neutral.GUID) bool {
	a, b := g.guids.wire(attacker), g.guids.wire(victim)
	if a.IsZero() || b.IsZero() {
		return false
	}
	return g.p.s.Hit(a, b)
}

// Attack and Target are the run's: the fight tick starts the swing and holds the skull, and a brain that selected
// another unit would fight beside the order the party was given. A cast names its own unit in its target block, so
// neither call is needed for a spell.
func (g *playBrainGame) Attack(context.Context) error               { return nil }
func (g *playBrainGame) Target(context.Context, neutral.GUID) error { return nil }
func (g *playBrainGame) StopAttack(context.Context) error           { return nil }

// Cast casts one spell through the player port, which is the session's cast port. A cast's wait is the port's own
// (a six-second Pyroblast is not a three-second tick failure); an explicit cancel still ends it.
func (g *playBrainGame) Cast(ctx context.Context, spell uint32, target neutral.GUID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if spell == 0 {
		return errors.New("cast needs a spell id")
	}
	to := g.guids.wire(target)
	if target != 0 && to.IsZero() {
		return fmt.Errorf("cast: unit %s is not one this session has seen", target)
	}
	cctx, cancel := ctx, func() {}
	switch {
	case g.p.brainLongCast:
		cctx, cancel = castContext(ctx)
	case !g.p.brainRestDeadline.IsZero():
		// A REST cast may outlive the brain's action budget (Revive Pet, a summon), but never the rest itself.
		cctx, cancel = castContextUntil(ctx, g.p.brainRestDeadline)
	}
	defer cancel()
	outcome, err := g.p.Cast(cctx, spell, to)
	if err != nil {
		return err
	}
	if outcome != "success" {
		return brain.CastRefusedError{Spell: spell, Target: target, Reason: outcome}
	}
	return nil
}

// Pet is the leader's pet as the brain needs it: the serve read's row, in the brain's shape.
func (g *playBrainGame) Pet() (brain.PetState, bool) {
	info := g.p.s.servePet()
	if !info.Present {
		return brain.PetState{}, false
	}
	st := brain.PetState{
		GUID:      g.guids.brain(wire.GUID(info.GUID)),
		Dead:      info.Dead,
		Health:    uint32(max(info.Health, 0)),
		MaxHealth: uint32(max(info.MaxHealth, 0)),
		Happiness: uint8(max(min(info.Happiness, 255), 0)),
		React:     info.React,
		Command:   info.Command,
		BarKnown:  info.Bar,
		Enabled:   info.Enabled,
		Target:    g.guids.brain(wire.GUID(info.Target)),
		InCombat:  info.InCombat,
		Distance:  info.Distance,
	}
	for _, sp := range info.Spells {
		st.Spells = append(st.Spells, brain.PetSpell{ID: sp.SpellID, Name: sp.Name, Autocast: sp.Autocast, OnBar: sp.Slot >= 0})
	}
	return st, true
}

// petOrder sends one pet order through the serve action's own refusals (no pet, a dead pet, a mounted character, the
// bar unknown or lacking the button), so a refusal is the brain's to read, never a packet the run sends anyway.
func (g *playBrainGame) petOrder(ctx context.Context, p servePetActionParams) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := g.p.s.servePetAction(ctx, p); err != nil {
		return fmt.Errorf("pet: %w", err)
	}
	return nil
}

// PetAttack sends the pet at a unit.
func (g *playBrainGame) PetAttack(ctx context.Context, target neutral.GUID) error {
	to := g.guids.wire(target)
	if to.IsZero() {
		return errors.New("pet: attack needs a target")
	}
	return g.petOrder(ctx, servePetActionParams{Action: "attack", Target: GUID(to)})
}

// PetFollow calls the pet back.
func (g *playBrainGame) PetFollow(ctx context.Context) error {
	return g.petOrder(ctx, servePetActionParams{Action: "follow"})
}

// PetReact sets the pet's reaction.
func (g *playBrainGame) PetReact(ctx context.Context, react string) error {
	return g.petOrder(ctx, servePetActionParams{Action: react})
}

// PetAutocast turns one of the pet's autocast buttons on or off.
func (g *playBrainGame) PetAutocast(ctx context.Context, spell uint32, on bool) error {
	action := "autocast_off"
	if on {
		action = "autocast_on"
	}
	return g.petOrder(ctx, servePetActionParams{Action: action, SpellID: int32(spell)})
}

var (
	_ brain.Game    = (*playBrainGame)(nil)
	_ brain.PetGame = (*playBrainGame)(nil)
)
