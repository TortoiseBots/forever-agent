-- Synthetic route fixture A: shared-style one-line INSERT with the schema prefix, plus a quoted one-line INSERT and a
-- row for another map that must be ignored.
INSERT INTO {SHARED}.playerbot_dungeon_routes (map_id, difficulty, seq, position_x, position_y, position_z) VALUES
    (189,0,0,0,0,0),(189,0,1,20,0,0),(189,0,2,40,0,0);
INSERT INTO `playerbot_dungeon_routes` (`map_id`, `difficulty`, `seq`, `position_x`, `position_y`, `position_z`) VALUES (189,0,3,60,0,0),(189,0,4,80,0,0);
INSERT INTO {SHARED}.playerbot_dungeon_routes (map_id, difficulty, seq, position_x, position_y, position_z) VALUES (1,0,0,900,900,900);
