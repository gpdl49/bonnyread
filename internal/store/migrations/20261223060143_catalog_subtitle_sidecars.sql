-- Add column "subtitle_probe_key" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `subtitle_probe_key` text NULL;
-- Create "catalog_extra_files" table
CREATE TABLE `catalog_extra_files` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `path` text NOT NULL, `kind` text NOT NULL, `managed` bool NOT NULL, `subtitle_id` integer NOT NULL, CONSTRAINT `catalog_extra_files_subtitles_extra_file` FOREIGN KEY (`subtitle_id`) REFERENCES `subtitles` (`id`) ON DELETE CASCADE);
-- Create index "catalog_extra_files_subtitle_id_key" to table: "catalog_extra_files"
CREATE UNIQUE INDEX `catalog_extra_files_subtitle_id_key` ON `catalog_extra_files` (`subtitle_id`);
-- Create index "catalogextrafile_path" to table: "catalog_extra_files"
CREATE INDEX `catalogextrafile_path` ON `catalog_extra_files` (`path`);
