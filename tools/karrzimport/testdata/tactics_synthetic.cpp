// Synthetic tactics fixture. The numbers and names are made up; the grammar is the source's (MobTactic rows and a
// kSummons_* array), and the not-fight-add pair (33, 4274, 4275) is exercised in the tests.
constexpr SpellTactic kSpells_t_100[] = {
    { 1, "Ignore Me", 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, Ctr::None, 0, 0, SF::None },
};

constexpr uint32_t kSummons_t_4274[] = { 4275, 9999 };
constexpr uint32_t kSummons_t_100[] = { 901, 902 };

constexpr MobTactic kMobs_t[] = {
    // entry, name, level_min, level_max, rank, type, unit_class, spawns, flags, flee_hp, cc, priority, mechanic_immune, school_immune, spells, spell_count, summons, summon_count, note
    { 100, "Boss One", 30, 30, 1, 7, 1, 1, Mob::Boss | Mob::Caster, 0, Cc::None, 1, 0x0u, 0x0u, nullptr, 0, kSummons_t_100, 2, "" },
    { 101, "Fleer", 30, 30, 1, 7, 1, 2, Mob::Flees, 15, Cc::Polymorph, 1, 0x0u, 0x0u, nullptr, 0, nullptr, 0, "flees at 15%" },
    { 102, "Caster", 30, 30, 1, 7, 8, 2, Mob::Caster | Mob::CcPriority, 0, Cc::Polymorph, 3, 0x0u, 0x0u, kSpells_t_100, 0, nullptr, 0, "" },
    { 103, "High", 30, 30, 1, 7, 1, 2, Mob::Flees, 0, Cc::Polymorph, 5, 0x0u, 0x0u, nullptr, 0, nullptr, 0, "" },
    { 104, "Mid", 30, 30, 1, 7, 1, 2, Mob::None, 0, Cc::Polymorph, 4, 0x0u, 0x0u, nullptr, 0, nullptr, 0, "" },
    { 105, "Both", 30, 30, 1, 7, 8, 1, Mob::Caster | Mob::CcPriority, 0, Cc::Polymorph, 5, 0x0u, 0x0u, nullptr, 0, nullptr, 0, "" },
    { 4274, "Synthetic Arugal", 30, 30, 1, 7, 1, 1, Mob::Boss, 0, Cc::None, 1, 0x0u, 0x0u, nullptr, 0, kSummons_t_4274, 2, "" },
};
