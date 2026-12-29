-- Add column "root_folder_id" to table: "download_targets"
ALTER TABLE `download_targets` ADD COLUMN `root_folder_id` text NULL;
-- Add column "library_path" to table: "download_targets"
ALTER TABLE `download_targets` ADD COLUMN `library_path` text NULL;
