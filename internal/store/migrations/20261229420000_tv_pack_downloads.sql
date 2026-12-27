-- bonnyread: D25 tables=tv_pack_downloads,tv_pack_grabs,tv_pack_grab_targets,tv_pack_placements,new_tv_pack_placements,downloads,download_targets,catalog_files: TV season pack grabs move onto downloads; their gain claims become DownloadTargets and the placement journal follows the Download (D30, EVL-090)
-- Disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- Create "tv_pack_downloads" table
CREATE TABLE `tv_pack_downloads` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `search_job_id` integer NOT NULL, `search_created_at` datetime NOT NULL, `requester_id` text NOT NULL, `placement_path` text NOT NULL, `release_id` text NOT NULL, `full_season` bool NOT NULL, `offer_snapshot` json NULL, `download_id` text NOT NULL, `title_slot_id` integer NOT NULL, `season_id` integer NOT NULL, `root_folder_id` text NOT NULL, CONSTRAINT `tv_pack_downloads_downloads_tv_pack` FOREIGN KEY (`download_id`) REFERENCES `downloads` (`id`) ON DELETE CASCADE, CONSTRAINT `tv_pack_downloads_title_slots_title_slot` FOREIGN KEY (`title_slot_id`) REFERENCES `title_slots` (`id`) ON DELETE RESTRICT, CONSTRAINT `tv_pack_downloads_entities_season` FOREIGN KEY (`season_id`) REFERENCES `entities` (`id`) ON DELETE RESTRICT, CONSTRAINT `tv_pack_downloads_root_folders_root_folder` FOREIGN KEY (`root_folder_id`) REFERENCES `root_folders` (`id`) ON DELETE RESTRICT);
CREATE UNIQUE INDEX `tv_pack_downloads_download_id_key` ON `tv_pack_downloads` (`download_id`);
CREATE UNIQUE INDEX `tvpackdownload_search_job_id_search_created_at_release_id` ON `tv_pack_downloads` (`search_job_id`, `search_created_at`, `release_id`);
CREATE UNIQUE INDEX `tvpackdownload_title_slot_id_release_id` ON `tv_pack_downloads` (`title_slot_id`, `release_id`);
-- Every pack grab becomes a Download under the same ID, which is also its
-- NZBFast marker. Pack phases map onto Download phases (D30): prepared →
-- submitting, payload_ready → importing, payload_blocked → import_blocked.
INSERT INTO `downloads` (`id`, `created_at`, `updated_at`, `release_title`, `release_id`, `nzb_url`, `indexer_id`, `release_size_bytes`, `phase`, `detail`, `add_intent`, `client_id`, `held_client_id`, `version`) SELECT g.`id`, g.`created_at`, g.`created_at`, g.`release_title`, g.`release_id`, g.`nzb_url`, g.`indexer_id`, NULLIF(g.`release_size_bytes`, 0), CASE g.`phase` WHEN 'prepared' THEN 'submitting' WHEN 'payload_ready' THEN 'importing' WHEN 'payload_blocked' THEN 'import_blocked' ELSE g.`phase` END, g.`detail`, g.`add_intent`, g.`client_id`, g.`held_client_id`, g.`version` FROM `tv_pack_grabs` g;
INSERT INTO `tv_pack_downloads` (`download_id`, `search_job_id`, `search_created_at`, `requester_id`, `title_slot_id`, `season_id`, `root_folder_id`, `placement_path`, `release_id`, `full_season`, `offer_snapshot`) SELECT g.`id`, g.`search_job_id`, g.`search_created_at`, g.`requester_id`, g.`title_slot_id`, g.`season_id`, g.`root_folder_id`, g.`placement_path`, g.`release_id`, g.`full_season`, g.`offer_snapshot` FROM `tv_pack_grabs` g;
-- Create "new_tv_pack_placements" table
CREATE TABLE `new_tv_pack_placements` (`id` uuid NOT NULL, `ordinal` integer NOT NULL, `root_marker` uuid NOT NULL, `source_path` text NOT NULL, `library_path` text NOT NULL, `sha256` text NOT NULL, `size_bytes` integer NOT NULL, `item_slot_ids` json NOT NULL, `file_id` integer NULL, `cleaned` bool NOT NULL DEFAULT (false), `download_id` text NOT NULL, PRIMARY KEY (`id`), CONSTRAINT `tv_pack_placements_downloads_download` FOREIGN KEY (`download_id`) REFERENCES `downloads` (`id`) ON DELETE CASCADE);
-- Copy rows from old table "tv_pack_placements" to new temporary table "new_tv_pack_placements"
INSERT INTO `new_tv_pack_placements` (`id`, `ordinal`, `root_marker`, `source_path`, `library_path`, `sha256`, `size_bytes`, `item_slot_ids`, `file_id`, `cleaned`, `download_id`) SELECT `id`, `ordinal`, `root_marker`, `source_path`, `library_path`, `sha256`, `size_bytes`, `item_slot_ids`, `file_id`, `cleaned`, `grab_id` FROM `tv_pack_placements`;
-- Drop "tv_pack_placements" table after copying rows
DROP TABLE `tv_pack_placements`;
-- Rename temporary table "new_tv_pack_placements" to "tv_pack_placements"
ALTER TABLE `new_tv_pack_placements` RENAME TO `tv_pack_placements`;
CREATE UNIQUE INDEX `tvpackplacement_download_id_ordinal` ON `tv_pack_placements` (`download_id`, `ordinal`);
CREATE UNIQUE INDEX `tvpackplacement_download_id_library_path` ON `tv_pack_placements` (`download_id`, `library_path`);
-- A pack's targets are its gain episodes (D30, EVL-090). An unfinished pack
-- keeps its gain claims as pending targets and drops the others. A finished
-- import released its claims, so its targets come from the journal: each
-- recorded slot is imported with the file recorded for it.
INSERT INTO `download_targets` (`download_id`, `item_id`, `slot_definition_id`, `item_slot_id`, `outcome`, `created_at`) SELECT t.`grab_id`, s.`item_id`, s.`slot_definition_id`, s.`id`, 'pending', g.`created_at` FROM `tv_pack_grab_targets` t JOIN `tv_pack_grabs` g ON g.`id` = t.`grab_id` JOIN `item_slots` s ON s.`id` = t.`item_slot_id` WHERE t.`gain` AND g.`phase` <> 'imported';
INSERT INTO `download_targets` (`download_id`, `item_id`, `slot_definition_id`, `item_slot_id`, `outcome`, `media_file_id`, `created_at`) SELECT p.`download_id`, s.`item_id`, s.`slot_definition_id`, s.`id`, 'imported', (SELECT f.`id` FROM `catalog_files` f WHERE f.`id` = p.`file_id`), g.`created_at` FROM `tv_pack_placements` p JOIN `tv_pack_grabs` g ON g.`id` = p.`download_id` JOIN json_each(p.`item_slot_ids`) j JOIN `item_slots` s ON s.`id` = j.`value` WHERE g.`phase` = 'imported';
UPDATE `catalog_files` SET `download_id` = (SELECT p.`download_id` FROM `tv_pack_placements` p WHERE p.`file_id` = `catalog_files`.`id` ORDER BY p.`download_id` LIMIT 1) WHERE `download_id` IS NULL AND EXISTS (SELECT 1 FROM `tv_pack_placements` p WHERE p.`file_id` = `catalog_files`.`id`);
-- Drop "tv_pack_grab_targets" table
DROP TABLE `tv_pack_grab_targets`;
-- Drop "tv_pack_grabs" table
DROP TABLE `tv_pack_grabs`;
-- Enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;
