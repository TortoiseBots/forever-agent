-- Synthetic route fixture B: a map-wide DELETE that resets what came before, a multi-line INSERT without a column
-- list, and an UPDATE that patches one seq's z.
DELETE FROM {SHARED}.playerbot_dungeon_routes WHERE map_id IN (43, 189);
INSERT INTO {SHARED}.playerbot_dungeon_routes VALUES
    (189,0,0,0,0,1),
    (189,0,1,20,0,0);
UPDATE {SHARED}.playerbot_dungeon_routes SET position_z = 3 WHERE map_id = 189 AND seq = 1;
