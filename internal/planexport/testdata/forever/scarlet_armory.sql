-- Dungeon plan rows for a server module that runs dungeon plans, exported by forever-agent (plan-export --forever).
-- The plan file is the single source: edit it there and export again; no row here is set by hand.
-- A pack is named by creature entry and position; the rows carry no spawn id.
-- An object row (open, open_proof, use_on, loot, wait_object, wait_clear) names the entry this server uses for the object:
-- the plan's alt_entries value for it where the plan carries one, the plan's own entry otherwise.
-- Idempotent: one transaction per plan deletes the plan's own rows from the four plan tables child first, then
-- inserts the plan's rows parent first and upserts its boss rows by map and entry. The boss table is shared by
-- every plan on the map, so the export never deletes from it; a boss row's name is only set from a value the plan
-- carries, never cleared.
--
-- Tables: ai_dungeon_plan, ai_dungeon_leg, ai_dungeon_step, ai_dungeon_step_unit, ai_dungeon_boss.

-- scarlet_armory: map 189, 2 legs, 40 steps, 35 pull groups, 74 unit rows
START TRANSACTION;
DELETE FROM `ai_dungeon_step_unit` WHERE `plan` = 'scarlet_armory';
DELETE FROM `ai_dungeon_step` WHERE `plan` = 'scarlet_armory';
DELETE FROM `ai_dungeon_leg` WHERE `plan` = 'scarlet_armory';
DELETE FROM `ai_dungeon_plan` WHERE `plan` = 'scarlet_armory';
INSERT INTO `ai_dungeon_plan` (`plan`, `map`, `cc_priority`, `cc_always`, `kill_first`, `source`, `comment`) VALUES
('scarlet_armory', 189, '', '', '4292,4290,4297,4296,4303,6490,4289,4291', 'forever-agent TESTREV dungeons/scarlet_armory.json', 'plan v1, draft (not mapped, not live-checked)');
INSERT INTO `ai_dungeon_leg` (`plan`, `leg`, `name`, `comment`) VALUES
('scarlet_armory', 0, 'armory_quartermaster_daghelm', ''),
('scarlet_armory', 1, 'herod', '');
INSERT INTO `ai_dungeon_step` (`plan`, `leg`, `seq`, `kind`, `entry`, `x`, `y`, `z`, `radius`, `item`, `param`, `flags`, `timeout_s`, `entries`, `comment`) VALUES
('scarlet_armory', 0, 0, 'move', 0, 1630.460, -333.896, 18.091, 0.000, 0, 0, 0, 0, '', 'to'),
('scarlet_armory', 0, 1, 'pull', 0, 1630.400, -337.640, 18.090, 13.800, 0, 0, 0, 0, '4286', 'pull group 0'),
('scarlet_armory', 0, 2, 'pull', 0, 1650.100, -356.090, 18.020, 10.000, 0, 0, 0, 0, '4286', 'pull group 1'),
('scarlet_armory', 0, 3, 'pull', 0, 1644.070, -380.370, 18.680, 10.000, 0, 0, 0, 0, '4286', 'pull group 2'),
('scarlet_armory', 0, 4, 'pull', 0, 1643.120, -382.950, 18.760, 11.800, 0, 0, 0, 0, '4297,4286', 'pull group 3'),
('scarlet_armory', 0, 5, 'pull', 0, 1672.710, -343.740, 18.300, 17.800, 0, 0, 0, 0, '4286', 'pull group 4'),
('scarlet_armory', 0, 6, 'pull', 0, 1700.570, -357.270, 18.130, 10.000, 0, 0, 0, 0, '4286', 'pull group 5'),
('scarlet_armory', 0, 7, 'pull', 0, 1699.020, -372.040, 18.150, 10.000, 0, 0, 0, 0, '4286', 'pull group 6'),
('scarlet_armory', 0, 8, 'pull', 0, 1709.520, -380.760, 18.760, 10.000, 0, 0, 0, 0, '4286', 'pull group 7'),
('scarlet_armory', 0, 9, 'pull', 0, 1717.250, -362.900, 18.680, 10.000, 0, 0, 0, 0, '4289', 'pull group 8'),
('scarlet_armory', 0, 10, 'pull', 0, 1710.820, -338.220, 18.760, 11.500, 0, 0, 0, 0, '4286', 'pull group 9'),
('scarlet_armory', 0, 11, 'pull', 0, 1707.790, -338.490, 18.680, 10.000, 0, 0, 0, 0, '4286', 'pull group 10'),
('scarlet_armory', 0, 12, 'pull', 0, 1755.140, -363.440, 8.090, 12.400, 0, 0, 0, 0, '4292', 'pull group 11'),
('scarlet_armory', 0, 13, 'pull', 0, 1748.660, -384.870, 8.090, 13.000, 0, 0, 0, 0, '4286,4292', 'pull group 12'),
('scarlet_armory', 0, 14, 'pull', 0, 1749.420, -409.700, 8.090, 13.200, 0, 0, 0, 0, '4290,4292', 'pull group 13'),
('scarlet_armory', 0, 15, 'pull', 0, 1776.230, -411.430, 8.090, 12.800, 0, 0, 0, 0, '4290,4292', 'pull group 14'),
('scarlet_armory', 0, 16, 'pull', 0, 1776.810, -408.850, 8.010, 10.000, 0, 0, 0, 0, '4292', 'pull group 15'),
('scarlet_armory', 0, 17, 'pull', 0, 1804.280, -402.920, 8.090, 12.800, 0, 0, 0, 0, '4292,4290', 'pull group 16'),
('scarlet_armory', 0, 18, 'pull', 0, 1803.070, -426.690, 8.010, 10.000, 0, 0, 0, 0, '4289', 'pull group 17'),
('scarlet_armory', 0, 19, 'pull', 0, 1801.470, -428.980, 8.090, 13.300, 0, 0, 0, 0, '4290,4292', 'pull group 18'),
('scarlet_armory', 0, 20, 'pull', 0, 1779.160, -380.670, 8.090, 12.900, 0, 0, 0, 0, '4292,4290', 'pull group 19'),
('scarlet_armory', 0, 21, 'move', 0, 1845.400, -384.300, 18.800, 0.000, 0, 0, 0, 0, '', 'pull group 20 approach'),
('scarlet_armory', 0, 22, 'pull', 0, 1850.370, -384.000, 18.760, 12.900, 0, 0, 0, 0, '4298,4295', 'pull group 20'),
('scarlet_armory', 0, 23, 'pull', 0, 1851.130, -404.760, 18.760, 14.800, 0, 0, 0, 0, '4298,4295', 'pull group 21'),
('scarlet_armory', 0, 24, 'pull', 0, 1878.320, -384.530, 18.760, 10.000, 0, 0, 0, 0, '4295,4298', 'pull group 22'),
('scarlet_armory', 0, 25, 'pull', 0, 1898.310, -363.560, 18.760, 12.600, 0, 0, 0, 0, '4295', 'pull group 23'),
('scarlet_armory', 1, 0, 'move', 0, 1894.780, -378.765, 18.761, 0.000, 0, 0, 0, 0, '', 'to'),
('scarlet_armory', 1, 1, 'pull', 0, 1894.390, -380.890, 18.760, 10.000, 0, 0, 0, 0, '4298', 'pull group 0'),
('scarlet_armory', 1, 2, 'pull', 0, 1906.920, -386.780, 18.760, 12.100, 0, 0, 0, 0, '4292,4295', 'pull group 1'),
('scarlet_armory', 1, 3, 'pull', 0, 1928.240, -392.480, 18.090, 13.500, 0, 0, 0, 0, '4298,4295', 'pull group 2'),
('scarlet_armory', 1, 4, 'pull', 0, 1924.990, -369.010, 18.010, 10.000, 0, 0, 0, 0, '4289', 'pull group 3'),
('scarlet_armory', 1, 5, 'pull', 0, 1931.720, -363.240, 18.090, 10.000, 0, 0, 0, 0, '4298', 'pull group 4'),
('scarlet_armory', 1, 6, 'pull', 0, 1902.240, -410.220, 18.760, 13.400, 0, 0, 0, 0, '4295,4298', 'pull group 5'),
('scarlet_armory', 1, 7, 'pull', 0, 1920.640, -421.960, 18.090, 10.000, 0, 0, 0, 0, '4295', 'pull group 6'),
('scarlet_armory', 1, 8, 'pull', 0, 1926.290, -438.590, 18.090, 12.300, 0, 0, 0, 0, '4290,4295,4298', 'pull group 7'),
('scarlet_armory', 1, 9, 'pull', 0, 1875.560, -410.970, 18.760, 12.700, 0, 0, 0, 0, '4292,4298', 'pull group 8'),
('scarlet_armory', 1, 10, 'move', 0, 1854.200, -424.600, 18.700, 0.000, 0, 0, 0, 0, '', 'pull group 9 approach'),
('scarlet_armory', 1, 11, 'pull', 0, 1850.160, -426.780, 18.680, 10.000, 0, 0, 0, 0, '4289', 'pull group 9'),
('scarlet_armory', 1, 12, 'pull', 0, 1850.870, -429.480, 18.760, 12.400, 0, 0, 0, 0, '4298,4290', 'pull group 10'),
('scarlet_armory', 1, 13, 'boss', 3975, 1965.090, -431.607, 6.261, 0.000, 0, 0, 0, 0, '', 'boss');
INSERT INTO `ai_dungeon_step_unit` (`plan`, `leg`, `seq`, `idx`, `entry`, `x`, `y`, `z`, `role`, `comment`) VALUES
('scarlet_armory', 0, 1, 0, 4286, 1630.460, -333.896, 18.091, 'pack', ''),
('scarlet_armory', 0, 1, 1, 4286, 1630.350, -341.378, 18.091, 'pack', ''),
('scarlet_armory', 0, 2, 0, 4286, 1650.100, -356.093, 18.023, 'pack', ''),
('scarlet_armory', 0, 2, 1, 4286, 1650.100, -356.093, 18.023, 'patrol', ''),
('scarlet_armory', 0, 3, 0, 4286, 1644.070, -380.373, 18.678, 'pack', ''),
('scarlet_armory', 0, 3, 1, 4286, 1644.070, -380.373, 18.678, 'patrol', ''),
('scarlet_armory', 0, 4, 0, 4297, 1644.850, -382.714, 18.761, 'pack', ''),
('scarlet_armory', 0, 4, 1, 4286, 1641.390, -383.177, 18.761, 'pack', ''),
('scarlet_armory', 0, 5, 0, 4286, 1670.540, -346.561, 18.107, 'pack', ''),
('scarlet_armory', 0, 5, 1, 4286, 1678.260, -347.922, 18.107, 'pack', ''),
('scarlet_armory', 0, 5, 2, 4286, 1669.340, -336.730, 18.678, 'pack', ''),
('scarlet_armory', 0, 6, 0, 4286, 1700.570, -357.268, 18.133, 'pack', ''),
('scarlet_armory', 0, 7, 0, 4286, 1699.020, -372.043, 18.148, 'pack', ''),
('scarlet_armory', 0, 8, 0, 4286, 1710.510, -378.446, 18.761, 'pack', ''),
('scarlet_armory', 0, 8, 1, 4286, 1708.530, -383.078, 18.761, 'pack', ''),
('scarlet_armory', 0, 9, 0, 4289, 1717.250, -362.902, 18.677, 'pack', ''),
('scarlet_armory', 0, 10, 0, 4286, 1710.910, -339.664, 18.761, 'pack', ''),
('scarlet_armory', 0, 10, 1, 4286, 1710.720, -336.769, 18.761, 'pack', ''),
('scarlet_armory', 0, 11, 0, 4286, 1707.790, -338.490, 18.678, 'pack', ''),
('scarlet_armory', 0, 11, 1, 4286, 1710.150, -338.490, 18.678, 'patrol', ''),
('scarlet_armory', 0, 12, 0, 4292, 1753.600, -361.732, 8.094, 'pack', ''),
('scarlet_armory', 0, 12, 1, 4292, 1756.690, -365.143, 8.094, 'pack', ''),
('scarlet_armory', 0, 13, 0, 4286, 1747.550, -382.132, 8.094, 'pack', ''),
('scarlet_armory', 0, 13, 1, 4286, 1751.060, -385.826, 8.094, 'pack', ''),
('scarlet_armory', 0, 13, 2, 4292, 1747.380, -386.651, 8.094, 'pack', ''),
('scarlet_armory', 0, 14, 0, 4290, 1747.190, -407.454, 8.094, 'pack', ''),
('scarlet_armory', 0, 14, 1, 4292, 1751.650, -411.954, 8.095, 'pack', ''),
('scarlet_armory', 0, 15, 0, 4290, 1773.450, -411.580, 8.094, 'pack', ''),
('scarlet_armory', 0, 15, 1, 4292, 1779.010, -411.284, 8.095, 'pack', ''),
('scarlet_armory', 0, 16, 0, 4292, 1776.810, -408.846, 8.012, 'pack', ''),
('scarlet_armory', 0, 16, 1, 4292, 1776.810, -408.846, 8.012, 'patrol', ''),
('scarlet_armory', 0, 17, 0, 4292, 1802.100, -401.302, 8.095, 'pack', ''),
('scarlet_armory', 0, 17, 1, 4290, 1806.460, -404.538, 8.094, 'pack', ''),
('scarlet_armory', 0, 18, 0, 4289, 1803.070, -426.691, 8.012, 'pack', ''),
('scarlet_armory', 0, 18, 1, 4289, 1803.070, -426.691, 8.012, 'patrol', ''),
('scarlet_armory', 0, 19, 0, 4290, 1804.330, -430.560, 8.095, 'pack', ''),
('scarlet_armory', 0, 19, 1, 4292, 1798.610, -427.408, 8.094, 'pack', ''),
('scarlet_armory', 0, 20, 0, 4292, 1781.940, -381.199, 8.095, 'pack', ''),
('scarlet_armory', 0, 20, 1, 4290, 1776.380, -380.149, 8.095, 'pack', ''),
('scarlet_armory', 0, 22, 0, 4298, 1851.390, -381.298, 18.761, 'pack', ''),
('scarlet_armory', 0, 22, 1, 4295, 1847.830, -385.244, 18.760, 'pack', ''),
('scarlet_armory', 0, 22, 2, 4295, 1851.880, -385.460, 18.762, 'pack', ''),
('scarlet_armory', 0, 23, 0, 4298, 1848.920, -402.190, 18.762, 'pack', ''),
('scarlet_armory', 0, 23, 1, 4295, 1855.750, -403.744, 18.762, 'pack', ''),
('scarlet_armory', 0, 23, 2, 4295, 1848.720, -408.344, 18.761, 'pack', ''),
('scarlet_armory', 0, 24, 0, 4295, 1874.410, -382.072, 18.761, 'pack', ''),
('scarlet_armory', 0, 24, 1, 4298, 1879.850, -388.085, 18.762, 'pack', ''),
('scarlet_armory', 0, 24, 2, 4298, 1880.710, -383.422, 18.762, 'pack', ''),
('scarlet_armory', 0, 25, 0, 4295, 1895.940, -362.592, 18.761, 'pack', ''),
('scarlet_armory', 0, 25, 1, 4295, 1898.520, -365.821, 18.761, 'pack', ''),
('scarlet_armory', 0, 25, 2, 4295, 1900.460, -362.276, 18.761, 'pack', ''),
('scarlet_armory', 1, 1, 0, 4298, 1894.780, -378.765, 18.761, 'pack', ''),
('scarlet_armory', 1, 1, 1, 4298, 1893.990, -383.011, 18.762, 'pack', ''),
('scarlet_armory', 1, 2, 0, 4292, 1906.150, -384.892, 18.761, 'pack', ''),
('scarlet_armory', 1, 2, 1, 4295, 1907.680, -388.676, 18.760, 'pack', ''),
('scarlet_armory', 1, 3, 0, 4298, 1927.190, -391.242, 18.091, 'pack', ''),
('scarlet_armory', 1, 3, 1, 4295, 1926.000, -394.770, 18.091, 'pack', ''),
('scarlet_armory', 1, 3, 2, 4298, 1931.530, -391.429, 18.091, 'pack', ''),
('scarlet_armory', 1, 4, 0, 4289, 1924.990, -369.014, 18.008, 'pack', ''),
('scarlet_armory', 1, 4, 1, 4289, 1924.990, -369.014, 18.008, 'patrol', ''),
('scarlet_armory', 1, 5, 0, 4298, 1931.720, -363.245, 18.091, 'pack', ''),
('scarlet_armory', 1, 6, 0, 4295, 1904.760, -407.945, 18.761, 'pack', ''),
('scarlet_armory', 1, 6, 1, 4298, 1899.730, -412.501, 18.762, 'pack', ''),
('scarlet_armory', 1, 7, 0, 4295, 1920.640, -421.962, 18.091, 'pack', ''),
('scarlet_armory', 1, 8, 0, 4290, 1924.110, -438.246, 18.091, 'pack', ''),
('scarlet_armory', 1, 8, 1, 4295, 1927.690, -437.186, 18.091, 'pack', ''),
('scarlet_armory', 1, 8, 2, 4298, 1927.060, -440.330, 18.091, 'pack', ''),
('scarlet_armory', 1, 9, 0, 4292, 1878.240, -410.778, 18.761, 'pack', ''),
('scarlet_armory', 1, 9, 1, 4298, 1872.880, -411.156, 18.761, 'pack', ''),
('scarlet_armory', 1, 11, 0, 4289, 1850.160, -426.777, 18.678, 'pack', ''),
('scarlet_armory', 1, 11, 1, 4289, 1850.160, -426.777, 18.678, 'patrol', ''),
('scarlet_armory', 1, 12, 0, 4298, 1848.530, -430.005, 18.761, 'pack', ''),
('scarlet_armory', 1, 12, 1, 4290, 1853.210, -428.959, 18.761, 'pack', ''),
('scarlet_armory', 1, 13, 0, 3975, 1965.090, -431.607, 6.261, 'boss', '');
INSERT INTO `ai_dungeon_boss` (`map`, `entry`, `name`) VALUES
(189, 3975, '')
ON DUPLICATE KEY UPDATE `name` = IF(VALUES(`name`) <> '', VALUES(`name`), `name`);
COMMIT;
