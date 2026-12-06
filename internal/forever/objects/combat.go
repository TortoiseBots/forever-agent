package objects

// The combat half of the world model: per-unit auras with an expiry, the current cast, who attacks whom, the
// in-combat flag, health and power, and death. Everything is fed by the parsers of internal/forever/combat under
// the round-3 trust rule: a packet the parser did not consume exactly is counted and merges nothing.

import (
	"math"
	"sort"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// maxAurasPerUnit is the server's own cap on an update's slots (MAX_AURAS, SpellAuraDefines.h:24-25). A new slot
// past it is dropped; an existing one still updates.
const maxAurasPerUnit = 300

// maxCooldownsPerUnit bounds the cooldowns the model keeps per unit; the server's own list is small and a new spell
// past the cap is dropped.
const maxCooldownsPerUnit = 128

// Aura is one aura of a unit as SMSG_AURA_UPDATE describes it.
type Aura struct {
	Slot         uint16
	SpellID      int32
	Flags        uint16
	Applications uint8
	CastLevel    uint16
	Caster       wire.GUID
	// HasDuration is true when the packet carried Duration/Remaining (the bits, not AFLAG_DURATION, decide).
	HasDuration bool
	Duration    time.Duration
	Remaining   time.Duration
	// Applied is when the record arrived; ExpiresAt is Applied + Remaining while HasDuration.
	Applied   time.Time
	ExpiresAt time.Time
}

// Active reports whether the aura is still up at now. An aura without duration never expires by itself.
func (a Aura) Active(now time.Time) bool {
	if !a.HasDuration {
		return true
	}
	return now.Before(a.ExpiresAt)
}

// CastState is the cast a unit is in the middle of (SMSG_SPELL_START), cleared by its SMSG_SPELL_GO or a failure.
type CastState struct {
	SpellID  int32
	CastID   wire.GUID
	Target   wire.GUID
	Started  time.Time
	CastTime time.Duration
}

// Ends is when the cast should finish on the client's clock (Started + CastTime).
func (c *CastState) Ends() time.Time { return c.Started.Add(c.CastTime) }

// CooldownState is one spell cooldown the server started (SMSG_SPELL_COOLDOWN's ForcedCooldown is a duration, and
// the store turns it into an expiry from the packet's arrival).
type CooldownState struct {
	SpellID int32
	// EndsAt is when the cooldown runs out; a zero value means "no known end": either an event-driven cooldown, or
	// one whose ForcedCooldown was 0. For the server 0 means "the spell's own cooldown" (SpellHistory.cpp:544-547
	// sends the real duration; Player.cpp:12595-12601 sends 0 for the weapon-switch GCD), which this client cannot
	// resolve without Spell.dbc, so the cooldown is kept as active with an unknown duration until a clear packet.
	EndsAt time.Time
}

// Active reports whether the cooldown still runs at now.
func (c CooldownState) Active(now time.Time) bool { return c.EndsAt.IsZero() || now.Before(c.EndsAt) }

// CombatState is a snapshot of one unit's combat state.
type CombatState struct {
	Attacking         wire.GUID
	AttackedBy        wire.GUID
	InCombat          bool
	Dead              bool
	Ghost             bool
	Health            int64
	MaxHealth         int64
	Power             int32
	MaxPower          int32
	PowerType         uint8
	Auras             []Aura
	Cast              *CastState
	Cooldowns         []CooldownState
	CategoryCooldowns map[uint32]time.Time
}

// unitLocked returns the object a combat packet names, or nil. It never creates an object: combat traffic for a
// GUID the model does not hold is counted with the movement orphans and dropped.
func (w *World) unitLocked(guid wire.GUID) *Object {
	o := w.objects[guid]
	if o == nil {
		w.orphans++
		return nil
	}
	return o
}

// auraLocked returns the object's aura map, creating it under the per-unit bound.
func (o *Object) auraLocked() map[uint16]*Aura {
	if o.Auras == nil {
		o.Auras = make(map[uint16]*Aura)
	}
	return o.Auras
}

// AuraChangeKind is what one slot of an aura update did to the model.
type AuraChangeKind uint8

const (
	// AuraRefreshed is a known slot whose data came again as a re-application (a reset expiry, a gained stack or a
	// changed spell), not as a snapshot repeating the running aura and not as a consumed stack (auraReapplied
	// decides). A full snapshot (UpdateAll) never reports one: it only reconciles the model, because its remaining
	// time was stamped when the server sent it and a delayed copy would read as a reset. The session writes an
	// `aura_refreshed` row for it: a re-application is a fresh landing for a rule that triggers on the aura, and the
	// core writes no `aura_applied` for it.
	AuraRefreshed AuraChangeKind = iota
	// AuraAdded is a slot the unit did not have, learned from an incremental update (a full snapshot adds its
	// slots silently: the aura may have been running before this session looked).
	AuraAdded
	// AuraRemoved is a slot the update cleared.
	AuraRemoved
)

// AuraChange is one slot an aura update changed: which unit, which slot, the aura's spell, its caster when the
// record carried one, and what happened. ApplyAuraUpdate reports them in the packet's order (and a full update's
// clearances first), so a caller can write one row per change.
type AuraChange struct {
	Unit    wire.GUID
	Slot    uint16
	SpellID int32
	Caster  wire.GUID
	Kind    AuraChangeKind
	// RemainingMS is the aura's remaining duration on an AuraAdded change (0 when the record carried none): the
	// combat row's natural-expiry time for a debuff the log must judge.
	RemainingMS int32
}

// ApplyAuraUpdate applies SMSG_AURA_UPDATE: a slot with data is an aura gained or refreshed, a slot without data is
// an aura lost (SpellAuras.cpp:232-240). It returns the slot changes; a unit the model does not hold changes
// nothing.
func (w *World) ApplyAuraUpdate(u *combat.AuraUpdate, now time.Time) []AuraChange {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.unitLocked(u.Unit)
	if o == nil {
		return nil
	}
	w.touchLocked(o, now)
	var changes []AuraChange
	// A full aura update names every aura the unit has: the client drops what is not in the list
	// (AuraUpdate::UpdateAll, SpellPackets.cpp:154-164). The listed slots are applied first (a listed slot the unit
	// already has is a refresh, not a removal and a re-add), and the slots left out are removed afterwards.
	var named map[uint16]bool
	if u.UpdateAll {
		named = make(map[uint16]bool, len(u.Auras))
	}
	for _, info := range u.Auras {
		if named != nil {
			named[info.Slot] = true
		}
		auras := o.auraLocked()
		if info.Data == nil {
			old, had := auras[info.Slot]
			delete(auras, info.Slot)
			if had {
				changes = append(changes, AuraChange{Unit: u.Unit, Slot: info.Slot, SpellID: old.SpellID, Caster: old.Caster, Kind: AuraRemoved})
			}
			continue
		}
		old, exists := auras[info.Slot]
		if !exists && len(auras) >= maxAurasPerUnit {
			continue // the cap: a new slot is dropped, an existing one still updates
		}
		a := &Aura{
			Slot:         info.Slot,
			SpellID:      info.Data.SpellID,
			Flags:        info.Data.Flags,
			Applications: info.Data.Applications,
			CastLevel:    info.Data.CastLevel,
			Applied:      now,
		}
		if info.Data.CastUnit != nil {
			a.Caster = *info.Data.CastUnit
		}
		var remainingMS int32
		if info.Data.Duration != nil && info.Data.Remaining != nil {
			a.HasDuration = true
			a.Duration = time.Duration(*info.Data.Duration) * time.Millisecond
			a.Remaining = time.Duration(*info.Data.Remaining) * time.Millisecond
			a.ExpiresAt = now.Add(a.Remaining)
			if *info.Data.Remaining > math.MaxInt32 {
				remainingMS = math.MaxInt32
			} else {
				remainingMS = int32(*info.Data.Remaining)
			}
		}
		auras[info.Slot] = a
		if u.UpdateAll {
			// A full snapshot only reconciles the model. Its remaining time
			// was stamped when the server sent it, so a delayed copy would
			// look like a reset; and a slot the model did not hold yet may be
			// an aura that was already running before this session looked.
			// Neither may claim a landing.
			continue
		}
		if exists && !auraReapplied(old, a) {
			// An incremental update repeating the running aura is no change
			// either: the model takes the new data, but nothing landed.
			continue
		}
		kind := AuraRefreshed
		if !exists {
			kind = AuraAdded
		}
		changes = append(changes, AuraChange{Unit: u.Unit, Slot: info.Slot, SpellID: a.SpellID, Caster: a.Caster, Kind: kind,
			RemainingMS: remainingMS})
	}
	if named != nil {
		for slot, a := range o.Auras {
			if named[slot] {
				continue
			}
			changes = append(changes, AuraChange{Unit: u.Unit, Slot: slot, SpellID: a.SpellID, Caster: a.Caster, Kind: AuraRemoved})
			delete(o.Auras, slot)
		}
	}
	// The ghost aura is the unit-level death signal round 6 keys on (Player.cpp:4688, :4767).
	if applyGhostLocked(o, now) {
		w.resurrections++
	}
	return changes
}

// auraReapplied reports whether an incremental update to a slot the unit already had is a re-application (a
// landing) rather than a snapshot repeating the running aura: the spell or cast level changed, a stack was gained,
// or the duration's expiry moved later by more than a second. A stack loss (a charge consumed) is never a landing,
// even when its packet's remaining time looks longer after a delay; a repeated snapshot is no landing either. A
// rule that triggers on the aura must not count a trigger that never happened. Full snapshots never reach this
// test as a landing (ApplyAuraUpdate only reconciles them).
func auraReapplied(old, cur *Aura) bool {
	if cur.Applications < old.Applications {
		// A consumed charge is never a landing, even when the packet's
		// remaining time looks longer (a delayed packet shifts the expiry by
		// its own delay).
		return false
	}
	if old.SpellID != cur.SpellID || old.CastLevel != cur.CastLevel || cur.Applications > old.Applications {
		return true
	}
	if !old.HasDuration || !cur.HasDuration {
		return false
	}
	return cur.ExpiresAt.Sub(old.ExpiresAt) > time.Second
}

// ApplyPowerUpdate applies SMSG_POWER_UPDATE to the unit's power bar. The packet names a power TYPE
// (Unit::SetPower builds the packet with `power`, Unit.cpp:10515-10520), while the value arrays are indexed by the
// class's slot, so the type is resolved through PowerSlot before anything is written.
func (w *World) ApplyPowerUpdate(p *combat.PowerUpdate, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.unitLocked(p.GUID)
	if o == nil {
		return
	}
	w.touchLocked(o, now)
	for _, v := range p.Powers {
		slot, ok := o.Info.PowerSlot(v.Type)
		if !ok || slot >= len(o.Info.Power) {
			continue // a type neither the class nor the creature layout places: never a slot guess
		}
		o.Info.Power[slot] = v.Value
	}
}

// ApplyAttackStart applies SMSG_ATTACK_START: the attacker is now attacking the victim, both are in combat.
func (w *World) ApplyAttackStart(a combat.AttackStart, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if o := w.unitLocked(a.Attacker); o != nil {
		o.Attacking = a.Victim
		o.InCombat = true
		w.touchLocked(o, now)
	}
	if o := w.unitLocked(a.Victim); o != nil {
		o.AttackedBy = a.Attacker
		o.InCombat = true
		w.touchLocked(o, now)
	}
}

// ApplyAttackStop applies SMSG_ATTACK_STOP. NowDead says the attacker is not alive (Unit.cpp:2661-2673), so it
// marks the attacker dead; a false bit says nothing about life.
func (w *World) ApplyAttackStop(a combat.AttackStop, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if o := w.unitLocked(a.Attacker); o != nil {
		o.Attacking = wire.EmptyGUID
		o.InCombat = false
		if a.NowDead {
			o.Dead = true
		}
		w.touchLocked(o, now)
	}
	if o := w.unitLocked(a.Victim); o != nil {
		if o.AttackedBy == a.Attacker {
			o.AttackedBy = wire.EmptyGUID
		}
		w.touchLocked(o, now)
	}
}

// ApplyAttackRound applies one swing's log to the attacker's in-combat state. The damage itself is not applied to
// health: the values update carries the health the server decided (COMBAT-R1-NOTES.md, "What is approximated").
func (w *World) ApplyAttackRound(r combat.AttackRound, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if o := w.unitLocked(r.Attacker); o != nil {
		o.InCombat = true
		w.touchLocked(o, now)
	}
	if o := w.unitLocked(r.Victim); o != nil {
		o.InCombat = true
		w.touchLocked(o, now)
	}
}

// ApplySpellCast applies SMSG_SPELL_START (go false) or SMSG_SPELL_GO (go true) for a cast whose caster the model
// holds: the start records the cast, the go ends it.
func (w *World) ApplySpellCast(c *combat.SpellCast, goPacket bool, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.unitLocked(c.CasterUnit)
	if o == nil {
		return
	}
	if goPacket {
		if o.Cast != nil && (o.Cast.CastID == c.CastID || o.Cast.SpellID == c.SpellID) {
			o.Cast = nil
		}
		w.touchLocked(o, now)
		return
	}
	o.Cast = &CastState{
		SpellID:  c.SpellID,
		CastID:   c.CastID,
		Target:   c.Target.Unit,
		Started:  now,
		CastTime: time.Duration(c.CastTime) * time.Millisecond,
	}
	w.touchLocked(o, now)
}

// ApplySpellFailure ends a cast the model recorded (a failure or an interruption).
func (w *World) ApplySpellFailure(f combat.SpellFailure, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.unitLocked(f.Caster)
	if o == nil {
		return
	}
	if o.Cast != nil && (o.Cast.CastID == f.CastID || o.Cast.SpellID == f.SpellID) {
		o.Cast = nil
	}
	w.touchLocked(o, now)
}

// StartCooldown starts or updates one spell cooldown and, when category is non-zero with a known end, its category
// cooldown on guid. A zero end keeps the spell active on hold until a clear or cooldown event.
func (w *World) StartCooldown(guid wire.GUID, spellID int32, end time.Time, category uint32) {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.unitLocked(guid)
	if o == nil {
		return
	}
	w.startCooldownLocked(o, spellID, end, category)
}

func (w *World) startCooldownLocked(o *Object, spellID int32, end time.Time, category uint32) {
	if spellID != 0 {
		if o.Cooldowns == nil {
			o.Cooldowns = make(map[int32]time.Time)
		}
		if _, exists := o.Cooldowns[spellID]; exists || len(o.Cooldowns) < maxCooldownsPerUnit {
			// 0 is not "no cooldown": it is the spell's own cooldown or an on-hold entry, whose length this client
			// does not have. Store it as active with no known end (a zero EndsAt) instead of an end that passed.
			o.Cooldowns[spellID] = end
		}
	}
	if category != 0 && !end.IsZero() {
		if o.CategoryCooldowns == nil {
			o.CategoryCooldowns = make(map[uint32]time.Time)
		}
		// A category shared by several spells keeps the later end: a shorter entry must not free it early.
		cur, exists := o.CategoryCooldowns[category]
		if exists && cur.After(end) {
			end = cur
		}
		if exists || len(o.CategoryCooldowns) < maxCooldownsPerUnit {
			o.CategoryCooldowns[category] = end
		}
	}
}

// ApplyCooldowns applies SMSG_SPELL_COOLDOWN: each entry starts (or replaces) that spell's cooldown for the caster.
func (w *World) ApplyCooldowns(c combat.Cooldowns, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.unitLocked(c.Caster)
	if o == nil {
		return
	}
	for _, cd := range c.List {
		end := time.Time{}
		if cd.ForcedCooldown > 0 {
			end = now.Add(time.Duration(cd.ForcedCooldown) * time.Millisecond)
		}
		w.startCooldownLocked(o, int32(cd.SpellID), end, 0)
	}
	w.touchLocked(o, now)
}

// ClearCooldown applies SMSG_CLEAR_COOLDOWN / SMSG_COOLDOWN_EVENT: the spell's cooldown is over.
func (w *World) ClearCooldown(guid wire.GUID, spellID int32, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.unitLocked(guid)
	if o == nil {
		return
	}
	delete(o.Cooldowns, spellID)
	w.touchLocked(o, now)
}

// ClearCategoryCooldown drops one category cooldown from guid.
func (w *World) ClearCategoryCooldown(guid wire.GUID, category uint32) {
	if category == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.unitLocked(guid)
	if o == nil {
		return
	}
	delete(o.CategoryCooldowns, category)
}

// ClearCooldowns applies SMSG_CLEAR_COOLDOWNS: every listed spell's cooldown is over.
func (w *World) ClearCooldowns(guid wire.GUID, spells []int32, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.unitLocked(guid)
	if o == nil {
		return
	}
	for _, id := range spells {
		delete(o.Cooldowns, id)
	}
	w.touchLocked(o, now)
}

// ExpireCooldowns removes every spell and category cooldown whose end has passed at now and returns the expired
// spell ids in ascending order. Zero-end (on-hold) entries never expire on the clock.
func (w *World) ExpireCooldowns(guid wire.GUID, now time.Time) []int32 {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.objects[guid]
	if o == nil {
		return nil
	}
	var expired []int32
	for id, end := range o.Cooldowns {
		if !end.IsZero() && !now.Before(end) {
			expired = append(expired, id)
			delete(o.Cooldowns, id)
		}
	}
	for cat, end := range o.CategoryCooldowns {
		if !end.IsZero() && !now.Before(end) {
			delete(o.CategoryCooldowns, cat)
		}
	}
	sort.Slice(expired, func(i, j int) bool { return expired[i] < expired[j] })
	return expired
}

// ApplyCancelCombat clears a unit's combat state (SMSG_CANCEL_COMBAT is empty, CombatPackets.h:135-141).
func (w *World) ApplyCancelCombat(guid wire.GUID, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	o := w.unitLocked(guid)
	if o == nil {
		return
	}
	o.InCombat = false
	o.Attacking = wire.EmptyGUID
	o.AttackedBy = wire.EmptyGUID
	w.touchLocked(o, now)
}

// Combat returns a snapshot of one unit's combat state. Auras are copied, nearest expiry last, so the caller can
// read them without the lock.
func (w *World) Combat(guid wire.GUID) (CombatState, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	o := w.objects[guid]
	if o == nil || !o.Info.HasUnit {
		return CombatState{}, false
	}
	power, maxPower := o.Info.PowerValue()
	cs := CombatState{
		Attacking:  o.Attacking,
		AttackedBy: o.AttackedBy,
		InCombat:   o.InCombat,
		Dead:       o.Dead,
		Ghost:      o.Ghost,
		Health:     o.Info.Health,
		MaxHealth:  o.Info.MaxHealth,
		Power:      power,
		MaxPower:   maxPower,
		PowerType:  o.Info.DisplayPower,
		Auras:      make([]Aura, 0, len(o.Auras)),
	}
	for _, a := range o.Auras {
		cs.Auras = append(cs.Auras, *a)
	}
	sort.Slice(cs.Auras, func(i, j int) bool {
		if cs.Auras[i].Slot != cs.Auras[j].Slot {
			return cs.Auras[i].Slot < cs.Auras[j].Slot
		}
		return cs.Auras[i].SpellID < cs.Auras[j].SpellID
	})
	if o.Cast != nil {
		c := *o.Cast
		cs.Cast = &c
	}
	cs.Cooldowns = make([]CooldownState, 0, len(o.Cooldowns))
	for id, end := range o.Cooldowns {
		cs.Cooldowns = append(cs.Cooldowns, CooldownState{SpellID: id, EndsAt: end})
	}
	sort.Slice(cs.Cooldowns, func(i, j int) bool { return cs.Cooldowns[i].SpellID < cs.Cooldowns[j].SpellID })
	if len(o.CategoryCooldowns) > 0 {
		cs.CategoryCooldowns = make(map[uint32]time.Time, len(o.CategoryCooldowns))
		for cat, end := range o.CategoryCooldowns {
			cs.CategoryCooldowns[cat] = end
		}
	}
	return cs, true
}

// AurasOf returns the auras of a unit that are still up at now, in slot order.
func (w *World) AurasOf(guid wire.GUID, now time.Time) []Aura {
	cs, ok := w.Combat(guid)
	if !ok {
		return nil
	}
	out := cs.Auras[:0]
	for _, a := range cs.Auras {
		if a.Active(now) {
			out = append(out, a)
		}
	}
	return out
}

// DeadAt reports whether a unit is known dead: health zero in its values, or a swing that said so.
func (w *World) DeadAt(guid wire.GUID) bool {
	cs, ok := w.Combat(guid)
	return ok && cs.Dead
}

// Deaths drains the guids the merges since the last call took to dead, in the order they died. The caller owns the
// slice; the model starts a new one. A unit that dies, is revived and dies again appears twice.
func (w *World) Deaths() []wire.GUID {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.deadSince) == 0 {
		return nil
	}
	out := w.deadSince
	w.deadSince = nil
	return out
}

// CombatExits drains the guids the merges since the last call took out of combat, in merge order. The caller owns the
// slice; the model starts a new one. A unit that leaves combat, fights again and leaves again appears twice.
func (w *World) CombatExits() []wire.GUID {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.leftCombat) == 0 {
		return nil
	}
	out := w.leftCombat
	w.leftCombat = nil
	return out
}

// applyDeathLocked derives the dead flag from the values a merge just stored: a unit whose health is zero is dead
// (Unit::setDeathState sets health 0, Unit.cpp:9584-9587), and a unit whose health came back is alive again (a
// creature respawn, Creature.cpp:2411-2415). It reports whether this merge is what made the unit dead.
func applyDeathLocked(o *Object) bool {
	if !o.Info.HasUnit {
		return false
	}
	if o.Info.Health <= 0 && o.Info.MaxHealth > 0 {
		was := o.Dead
		o.Dead = true
		return !was
	}
	if o.Ghost {
		// A released spirit has 1 health (Player.cpp:4714-4715): the aura, not health, says it is still dead.
		o.Dead = true
		return false
	}
	if o.Info.Health > 0 {
		o.Dead = false
	}
	return false
}

// InCombatFromFlags reports whether a unit's decoded unit flags carry UNIT_FLAG_IN_COMBAT (UnitDefines.h:186).
func InCombatFromFlags(flags uint32) bool { return flags&0x00080000 != 0 }
