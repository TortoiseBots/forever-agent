package world

import "strconv"

// CastFailure is why the server refused or broke a cast, in the neutral words the
// event log and the cast_state result have always used ("out_of_range", "not_ready",
// ...).
//
// The values are the agent's OWN stable numbering of cast-failure reasons. That
// numbering is a contract: it is what the RPC and event payloads have always carried
// as "reason" (spell_fail, cast_state.last_failure.reason), so it must not change.
// It began as the 1.12 SpellCastResult numbering, which is why the 1.12 protocol
// layer's mapping (game.CastFailureReason) is the identity and game.CastFailName can
// still give a reason its 1.12 text. Any other protocol layer must map ITS wire codes
// onto these values; a reason that has no value here yet gets a new one appended
// after the last - never renumbered, never reused.
type CastFailure uint8

// The refusals the spell state acts on (SpellDefines.h:284-433).
const (
	CastFailureInterrupted CastFailure = 35 // SPELL_FAILED_INTERRUPTED
	CastFailureNotReady    CastFailure = 60 // SPELL_FAILED_NOT_READY
	// CastFailureUnmapped is a refusal from a protocol layer whose own result codes this build does
	// not map onto the values above (the Forever core's are not the 1.12 ones). The layer names the
	// code itself; Reason keeps this sentinel so it never reads as a real 1.12 reason.
	CastFailureUnmapped CastFailure = 255
)

// castFailureNames name the reasons in code order (SpellDefines.h:284-433).
var castFailureNames = []string{
	"affecting_combat",
	"already_at_full_health",
	"already_at_full_power",
	"already_being_tamed",
	"already_have_charm",
	"already_have_summon",
	"already_open",
	"aura_bounced",
	"autotrack_interrupted",
	"bad_implicit_targets",
	"bad_targets",
	"cant_be_charmed",
	"cant_be_disenchanted",
	"cant_be_prospected",
	"cant_cast_on_tapped",
	"cant_duel_while_invisible",
	"cant_duel_while_stealthed",
	"cant_stealth",
	"caster_aurastate",
	"caster_dead",
	"charmed",
	"chest_in_use",
	"confused",
	"dont_report",
	"equipped_item",
	"equipped_item_class",
	"equipped_item_class_mainhand",
	"equipped_item_class_offhand",
	"error",
	"fizzle",
	"fleeing",
	"food_lowlevel",
	"highlevel",
	"hunger_satiated",
	"immune",
	"interrupted",
	"interrupted_combat",
	"item_already_enchanted",
	"item_gone",
	"item_not_found",
	"item_not_ready",
	"level_requirement",
	"line_of_sight",
	"lowlevel",
	"low_castlevel",
	"mainhand_empty",
	"moving",
	"need_ammo",
	"need_ammo_pouch",
	"need_exotic_ammo",
	"nopath",
	"not_behind",
	"not_fishable",
	"not_here",
	"not_infront",
	"not_in_control",
	"not_known",
	"not_mounted",
	"not_on_taxi",
	"not_on_transport",
	"not_ready",
	"not_shapeshift",
	"not_standing",
	"not_tradeable",
	"not_trading",
	"not_unsheathed",
	"not_while_ghost",
	"no_ammo",
	"no_charges_remain",
	"no_champion",
	"no_combo_points",
	"no_dueling",
	"no_endurance",
	"no_fish",
	"no_items_while_shapeshifted",
	"no_mounts_allowed",
	"no_pet",
	"no_power",
	"nothing_to_dispel",
	"nothing_to_steal",
	"only_abovewater",
	"only_daytime",
	"only_indoors",
	"only_mounted",
	"only_nighttime",
	"only_outdoors",
	"only_shapeshift",
	"only_stealthed",
	"only_underwater",
	"out_of_range",
	"pacified",
	"possessed",
	"reagents",
	"requires_area",
	"requires_spell_focus",
	"rooted",
	"silenced",
	"spell_in_progress",
	"spell_learned",
	"spell_unavailable",
	"stunned",
	"targets_dead",
	"target_affecting_combat",
	"target_aurastate",
	"target_dueling",
	"target_enemy",
	"target_enraged",
	"target_friendly",
	"target_in_combat",
	"target_is_player",
	"target_not_dead",
	"target_not_in_party",
	"target_not_looted",
	"target_not_player",
	"target_no_pockets",
	"target_no_weapons",
	"target_unskinnable",
	"thirst_satiated",
	"too_close",
	"too_many_of_item",
	"totems",
	"training_points",
	"try_again",
	"unit_not_behind",
	"unit_not_infront",
	"wrong_pet_food",
	"not_while_fatigued",
	"target_not_in_instance",
	"not_while_trading",
	"target_not_in_raid",
	"disenchant_while_looting",
	"prospect_while_looting",
	"prospect_need_more",
	"target_freeforall",
	"no_edible_corpses",
	"only_battlegrounds",
	"target_not_ghost",
	"too_many_skills",
	"transform_unusable",
	"wrong_weather",
	"damage_immune",
	"prevented_by_mechanic",
	"play_time",
	"reputation",
	"min_skill",
	"unknown"}

// String names the reason ("out_of_range"); an unknown code reads "failed_N", as
// game.CastFailName always did.
func (f CastFailure) String() string {
	if int(f) < len(castFailureNames) {
		return castFailureNames[f]
	}
	return "failed_" + strconv.Itoa(int(f))
}
