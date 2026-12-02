-- Synthetic route fixture C: a sequence-scoped DELETE must clear only those seqs, not the whole map.
DELETE FROM {SHARED}.playerbot_dungeon_routes WHERE map_id = 189 AND seq IN (1, 3);
