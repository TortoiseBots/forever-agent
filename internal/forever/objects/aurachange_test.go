package objects

// The aura update's own report: what an update changed, so the session's combat log can write one row per change
// (a snapshot repeating the running aura is no change; a re-application is one). The changes are the model's own
// answer; nothing here reads the combat log.

import (
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/combat"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

func auraData(spell int32, caster *wire.GUID) *combat.AuraData {
	return &combat.AuraData{SpellID: spell, Applications: 1, CastLevel: 1, CastUnit: caster}
}

// auraDataTimed is auraData with the duration fields an aura update carries.
func auraDataTimed(spell int32, caster *wire.GUID, durationMS, remainingMS uint32) *combat.AuraData {
	d := auraData(spell, caster)
	d.Duration, d.Remaining = &durationMS, &remainingMS
	return d
}

func TestAuraUpdateReportsChanges(t *testing.T) {
	w := unitWorld(t)
	now := time.Unix(1000, 0)
	caster := testSelf

	changes := w.ApplyAuraUpdate(&combat.AuraUpdate{Unit: testCreature, Auras: []combat.AuraInfo{
		{Slot: 1, Data: auraDataTimed(17, &caster, 40000, 5000)},
		{Slot: 2, Data: auraData(139, nil)},
	}}, now)
	if len(changes) != 2 {
		t.Fatalf("%d changes for two new auras: %+v", len(changes), changes)
	}
	for _, c := range changes {
		if c.Kind != AuraAdded || c.Unit != testCreature {
			t.Fatalf("aura change %+v, want added on the creature", c)
		}
	}
	if changes[0].SpellID != 17 || changes[0].Caster != testSelf || changes[1].SpellID != 139 {
		t.Fatalf("changes %+v", changes)
	}

	// A snapshot repeating the running aura's data changes nothing: the model takes it, but it is no landing.
	changes = w.ApplyAuraUpdate(&combat.AuraUpdate{Unit: testCreature, Auras: []combat.AuraInfo{
		{Slot: 1, Data: auraDataTimed(17, &caster, 40000, 5000)},
	}}, now.Add(time.Second))
	if len(changes) != 0 {
		t.Fatalf("a repeated snapshot reported %+v", changes)
	}

	// A re-application resets the duration (the expiry moves later): one refreshed change.
	changes = w.ApplyAuraUpdate(&combat.AuraUpdate{Unit: testCreature, Auras: []combat.AuraInfo{
		{Slot: 1, Data: auraDataTimed(17, &caster, 40000, 40000)},
	}}, now.Add(2*time.Second))
	if len(changes) != 1 || changes[0].Kind != AuraRefreshed || changes[0].SpellID != 17 {
		t.Fatalf("refresh changes %+v", changes)
	}

	// A consumed charge (one stack lost) whose delayed packet carries a longer-looking remaining time is still no
	// landing: the delay, not a re-application, moved the expiry.
	consumed := auraDataTimed(17, &caster, 40000, 45000)
	consumed.Applications = 0
	changes = w.ApplyAuraUpdate(&combat.AuraUpdate{Unit: testCreature, Auras: []combat.AuraInfo{
		{Slot: 1, Data: consumed},
	}}, now.Add(3*time.Second))
	if len(changes) != 0 {
		t.Fatalf("a consumed stack reported %+v", changes)
	}

	// A cleared slot is removed, and the row still names the aura that was there.
	changes = w.ApplyAuraUpdate(&combat.AuraUpdate{Unit: testCreature, Auras: []combat.AuraInfo{{Slot: 2}}}, now)
	if len(changes) != 1 || changes[0].Kind != AuraRemoved || changes[0].SpellID != 139 {
		t.Fatalf("removal changes %+v", changes)
	}

	// A cleared slot the unit never had changes nothing: an absent aura is not a removal.
	changes = w.ApplyAuraUpdate(&combat.AuraUpdate{Unit: testCreature, Auras: []combat.AuraInfo{{Slot: 9}}}, now)
	if len(changes) != 0 {
		t.Fatalf("a removal of an absent slot reported %+v", changes)
	}
}

// TestAuraUpdateAllReportsItsClearances: a full update names every aura the unit has, so the slots it leaves out are
// removals of their own. Its listed slot only reconciles the model, even when its remaining time looks later: a
// delayed snapshot must never become a landing.
func TestAuraUpdateAllReportsItsClearances(t *testing.T) {
	w := unitWorld(t)
	now := time.Unix(1000, 0)
	w.ApplyAuraUpdate(&combat.AuraUpdate{Unit: testCreature, Auras: []combat.AuraInfo{
		{Slot: 1, Data: auraData(17, nil)},
		{Slot: 2, Data: auraDataTimed(139, nil, 40000, 5000)},
	}}, now)
	changes := w.ApplyAuraUpdate(&combat.AuraUpdate{UpdateAll: true, Unit: testCreature, Auras: []combat.AuraInfo{
		{Slot: 2, Data: auraDataTimed(139, nil, 40000, 40000)},
	}}, now.Add(2*time.Second))
	var removed, refreshed int
	for _, c := range changes {
		switch c.Kind {
		case AuraRemoved:
			removed++
			if c.SpellID != 17 {
				t.Fatalf("the full update removed %d, want 17", c.SpellID)
			}
		case AuraRefreshed:
			refreshed++
		}
	}
	if removed != 1 || refreshed != 0 {
		t.Fatalf("changes %+v, want only the removal", changes)
	}

	// A full snapshot also adds a slot the model did not hold without a landing row: the aura may have been running
	// before this session looked, so the snapshot is no proof that it just landed.
	changes = w.ApplyAuraUpdate(&combat.AuraUpdate{UpdateAll: true, Unit: testCreature, Auras: []combat.AuraInfo{
		{Slot: 2, Data: auraDataTimed(139, nil, 40000, 39000)},
		{Slot: 3, Data: auraData(7, nil)},
	}}, now.Add(3*time.Second))
	if len(changes) != 0 {
		t.Fatalf("a full snapshot reported %+v, want no change", changes)
	}
}

// TestAuraUpdateUnknownUnitChangesNothing: a unit the model does not hold has no slots to report.
func TestAuraUpdateUnknownUnitChangesNothing(t *testing.T) {
	w := unitWorld(t)
	changes := w.ApplyAuraUpdate(&combat.AuraUpdate{Unit: wire.GUID{Low: 0x9999}, Auras: []combat.AuraInfo{
		{Slot: 1, Data: auraData(17, nil)},
	}}, time.Unix(1000, 0))
	if len(changes) != 0 {
		t.Fatalf("an unknown unit reported %+v", changes)
	}
}
