-- bonnyread: D25 tables=downloads,download_targets,catalog_files,tv_downloads: TV episode downloads move onto downloads with one DownloadTarget each (D20, DLD-047)
-- Drop index "download_item_id_release_id" from table: "downloads"
DROP INDEX `download_item_id_release_id`;
-- Add columns to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `created_at` datetime NULL;
ALTER TABLE `downloads` ADD COLUMN `updated_at` datetime NULL;
ALTER TABLE `downloads` ADD COLUMN `indexer_id` text NULL;
ALTER TABLE `downloads` ADD COLUMN `release_size_bytes` integer NULL;
ALTER TABLE `downloads` ADD COLUMN `root_folder_id` text NULL;
-- Create index "download_item_id_release_id" to table: "downloads"
CREATE INDEX `download_item_id_release_id` ON `downloads` (`item_id`, `release_id`);
-- Create index "download_release_id" to table: "downloads"
CREATE INDEX `download_release_id` ON `downloads` (`release_id`);
-- Create index "download_root_folder_id" to table: "downloads"
CREATE INDEX `download_root_folder_id` ON `downloads` (`root_folder_id`);
-- Every TV download becomes a Download with one target, its episode in its
-- ItemSlot: imported with the journaled library file when it imported, else
-- pending. Then tv_downloads is dropped. downloads is not rebuilt: migrations
-- run in one transaction with foreign keys on, so a SQLite rebuild's DROP
-- TABLE would cascade into download_targets.
UPDATE `catalog_files` SET `download_id` = (SELECT t.`id` FROM `tv_downloads` t JOIN `catalog_file_links` l ON l.`item_slot_id` = t.`item_slot_id` WHERE l.`file_id` = `catalog_files`.`id` AND t.`phase` = 'imported' AND t.`root_folder_id` = `catalog_files`.`root_folder_id` AND t.`library_path` = `catalog_files`.`path` ORDER BY t.`id` LIMIT 1) WHERE `download_id` IS NULL;
INSERT INTO `downloads` (`id`, `created_at`, `updated_at`, `item_id`, `release_title`, `release_id`, `nzb_url`, `indexer_id`, `release_size_bytes`, `phase`, `detail`, `add_intent`, `client_id`, `held_client_id`, `root_folder_id`, `source_path`, `library_path`, `sha256`, `size_bytes`, `version`) SELECT t.`id`, t.`created_at`, t.`updated_at`, s.`item_id`, t.`release_title`, t.`release_id`, t.`nzb_url`, t.`indexer_id`, t.`release_size_bytes`, t.`phase`, t.`detail`, t.`add_intent`, t.`client_id`, t.`held_client_id`, t.`root_folder_id`, t.`source_path`, t.`library_path`, t.`sha256`, t.`size_bytes`, t.`version` FROM `tv_downloads` t JOIN `item_slots` s ON s.`id` = t.`item_slot_id`;
INSERT INTO `download_targets` (`download_id`, `item_id`, `slot_definition_id`, `item_slot_id`, `outcome`, `media_file_id`, `created_at`) SELECT t.`id`, s.`item_id`, s.`slot_definition_id`, s.`id`, CASE WHEN t.`phase` = 'imported' THEN 'imported' ELSE 'pending' END, CASE WHEN t.`phase` = 'imported' THEN (SELECT min(f.`id`) FROM `catalog_files` f WHERE f.`download_id` = t.`id`) END, t.`created_at` FROM `tv_downloads` t JOIN `item_slots` s ON s.`id` = t.`item_slot_id`;
-- Drop "tv_downloads" table
DROP TABLE `tv_downloads`;
