-- Create "tv_pack_grabs" table
CREATE TABLE `tv_pack_grabs` (`id` text NOT NULL, `created_at` datetime NOT NULL, `search_job_id` integer NOT NULL, `search_created_at` datetime NOT NULL, `requester_id` text NOT NULL, `placement_path` text NOT NULL, `release_id` text NOT NULL, `indexer_id` text NOT NULL, `release_title` text NOT NULL, `release_size_bytes` integer NOT NULL, `nzb_url` text NOT NULL, `full_season` bool NOT NULL, `title_slot_id` integer NOT NULL, `season_id` integer NOT NULL, `root_folder_id` text NOT NULL, PRIMARY KEY (`id`), CONSTRAINT `tv_pack_grabs_title_slots_title_slot` FOREIGN KEY (`title_slot_id`) REFERENCES `title_slots` (`id`) ON DELETE RESTRICT, CONSTRAINT `tv_pack_grabs_entities_season` FOREIGN KEY (`season_id`) REFERENCES `entities` (`id`) ON DELETE RESTRICT, CONSTRAINT `tv_pack_grabs_root_folders_root_folder` FOREIGN KEY (`root_folder_id`) REFERENCES `root_folders` (`id`) ON DELETE RESTRICT);
-- Create index "tvpackgrab_search_job_id_search_created_at_release_id" to table: "tv_pack_grabs"
CREATE UNIQUE INDEX `tvpackgrab_search_job_id_search_created_at_release_id` ON `tv_pack_grabs` (`search_job_id`, `search_created_at`, `release_id`);
-- Create index "tvpackgrab_title_slot_id_release_id" to table: "tv_pack_grabs"
CREATE UNIQUE INDEX `tvpackgrab_title_slot_id_release_id` ON `tv_pack_grabs` (`title_slot_id`, `release_id`);
-- Create "tv_pack_grab_targets" table
CREATE TABLE `tv_pack_grab_targets` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `episode` integer NOT NULL, `gain` bool NOT NULL, `grab_id` text NOT NULL, `item_slot_id` integer NOT NULL, CONSTRAINT `tv_pack_grab_targets_tv_pack_grabs_targets` FOREIGN KEY (`grab_id`) REFERENCES `tv_pack_grabs` (`id`) ON DELETE CASCADE, CONSTRAINT `tv_pack_grab_targets_item_slots_item_slot` FOREIGN KEY (`item_slot_id`) REFERENCES `item_slots` (`id`) ON DELETE RESTRICT);
-- Create index "tvpackgrabtarget_item_slot_id" to table: "tv_pack_grab_targets"
CREATE UNIQUE INDEX `tvpackgrabtarget_item_slot_id` ON `tv_pack_grab_targets` (`item_slot_id`);
-- Create index "tvpackgrabtarget_grab_id_episode" to table: "tv_pack_grab_targets"
CREATE UNIQUE INDEX `tvpackgrabtarget_grab_id_episode` ON `tv_pack_grab_targets` (`grab_id`, `episode`);
