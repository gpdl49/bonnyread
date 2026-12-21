-- Create "catalog_files" table
CREATE TABLE `catalog_files` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `path` text NOT NULL, `size_bytes` integer NOT NULL, `sha256` text NULL, `state` text NOT NULL DEFAULT ('present'), `missing_since` datetime NULL, `root_folder_id` text NOT NULL, `title_slot_id` integer NULL, CONSTRAINT `catalog_files_root_folders_root_folder` FOREIGN KEY (`root_folder_id`) REFERENCES `root_folders` (`id`) ON DELETE RESTRICT, CONSTRAINT `catalog_files_title_slots_title_slot` FOREIGN KEY (`title_slot_id`) REFERENCES `title_slots` (`id`) ON DELETE SET NULL, CONSTRAINT `catalog_file_missing_since` CHECK ((state = 'present' AND missing_since IS NULL) OR (state = 'missing' AND missing_since IS NOT NULL)), CONSTRAINT `catalog_file_relative_path` CHECK (path <> '' AND substr(path, 1, 1) <> '/'), CONSTRAINT `catalog_file_size` CHECK (size_bytes >= 0));
-- Create index "catalogfile_root_folder_id_path" to table: "catalog_files"
CREATE UNIQUE INDEX `catalogfile_root_folder_id_path` ON `catalog_files` (`root_folder_id`, `path`);
-- Create index "catalogfile_title_slot_id" to table: "catalog_files"
CREATE INDEX `catalogfile_title_slot_id` ON `catalog_files` (`title_slot_id`);
-- Create "catalog_file_links" table
CREATE TABLE `catalog_file_links` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `file_id` integer NOT NULL, `item_slot_id` integer NOT NULL, CONSTRAINT `catalog_file_links_catalog_files_file` FOREIGN KEY (`file_id`) REFERENCES `catalog_files` (`id`) ON DELETE CASCADE, CONSTRAINT `catalog_file_links_item_slots_item_slot` FOREIGN KEY (`item_slot_id`) REFERENCES `item_slots` (`id`) ON DELETE CASCADE);
-- Create index "catalogfilelink_file_id_item_slot_id" to table: "catalog_file_links"
CREATE UNIQUE INDEX `catalogfilelink_file_id_item_slot_id` ON `catalog_file_links` (`file_id`, `item_slot_id`);
-- Create index "catalogfilelink_item_slot_id" to table: "catalog_file_links"
CREATE INDEX `catalogfilelink_item_slot_id` ON `catalog_file_links` (`item_slot_id`);
