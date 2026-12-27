-- bonnyread: D25 tables=tv_pack_downloads,new_tv_pack_downloads: an automatic season pack grab from the TV grab transaction has no season search or requester, so that provenance becomes optional (D30, EVL-093)
-- Disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- Create "new_tv_pack_downloads" table
CREATE TABLE `new_tv_pack_downloads` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `search_job_id` integer NULL, `search_created_at` datetime NULL, `requester_id` text NULL, `placement_path` text NOT NULL, `release_id` text NOT NULL, `full_season` bool NOT NULL, `offer_snapshot` json NULL, `download_id` text NOT NULL, `title_slot_id` integer NOT NULL, `season_id` integer NOT NULL, `root_folder_id` text NOT NULL, CONSTRAINT `tv_pack_downloads_downloads_tv_pack` FOREIGN KEY (`download_id`) REFERENCES `downloads` (`id`) ON DELETE CASCADE, CONSTRAINT `tv_pack_downloads_title_slots_title_slot` FOREIGN KEY (`title_slot_id`) REFERENCES `title_slots` (`id`) ON DELETE RESTRICT, CONSTRAINT `tv_pack_downloads_entities_season` FOREIGN KEY (`season_id`) REFERENCES `entities` (`id`) ON DELETE RESTRICT, CONSTRAINT `tv_pack_downloads_root_folders_root_folder` FOREIGN KEY (`root_folder_id`) REFERENCES `root_folders` (`id`) ON DELETE RESTRICT);
-- Copy rows from old table "tv_pack_downloads" to new temporary table "new_tv_pack_downloads"
INSERT INTO `new_tv_pack_downloads` (`id`, `search_job_id`, `search_created_at`, `requester_id`, `placement_path`, `release_id`, `full_season`, `offer_snapshot`, `download_id`, `title_slot_id`, `season_id`, `root_folder_id`) SELECT `id`, `search_job_id`, `search_created_at`, `requester_id`, `placement_path`, `release_id`, `full_season`, `offer_snapshot`, `download_id`, `title_slot_id`, `season_id`, `root_folder_id` FROM `tv_pack_downloads`;
-- Drop "tv_pack_downloads" table after copying rows
DROP TABLE `tv_pack_downloads`;
-- Rename temporary table "new_tv_pack_downloads" to "tv_pack_downloads"
ALTER TABLE `new_tv_pack_downloads` RENAME TO `tv_pack_downloads`;
-- Create index "tv_pack_downloads_download_id_key" to table: "tv_pack_downloads"
CREATE UNIQUE INDEX `tv_pack_downloads_download_id_key` ON `tv_pack_downloads` (`download_id`);
-- Create index "tvpackdownload_search_job_id_search_created_at_release_id" to table: "tv_pack_downloads"
CREATE UNIQUE INDEX `tvpackdownload_search_job_id_search_created_at_release_id` ON `tv_pack_downloads` (`search_job_id`, `search_created_at`, `release_id`);
-- Create index "tvpackdownload_title_slot_id_release_id" to table: "tv_pack_downloads"
CREATE UNIQUE INDEX `tvpackdownload_title_slot_id_release_id` ON `tv_pack_downloads` (`title_slot_id`, `release_id`);
-- Enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;
