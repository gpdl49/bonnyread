-- Add column "file_key" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `file_key` text NULL;
-- Add column "mtime_ns" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `mtime_ns` integer NOT NULL DEFAULT (0);
-- Add column "quality" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `quality` text NOT NULL DEFAULT ('');
-- Add column "source" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `source` text NULL;
-- Add column "candidate_id" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `candidate_id` text NULL;
-- Add column "transfer" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `transfer` text NULL;
-- Create index "catalogfile_file_key" to table: "catalog_files"
CREATE INDEX `catalogfile_file_key` ON `catalog_files` (`file_key`);
-- Create index "movie_item_id" to table: "movies"
CREATE INDEX `movie_item_id` ON `movies` (`item_id`);
-- Create "catalog_file_extras" table
CREATE TABLE `catalog_file_extras` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `path` text NOT NULL, `kind` text NOT NULL, `managed` bool NOT NULL, `language` text NOT NULL DEFAULT (''), `forced` bool NOT NULL DEFAULT (false), `hearing_impaired` bool NOT NULL DEFAULT (false), `created_at` datetime NOT NULL, `file_id` integer NOT NULL, CONSTRAINT `catalog_file_extras_catalog_files_file` FOREIGN KEY (`file_id`) REFERENCES `catalog_files` (`id`) ON DELETE CASCADE);
-- Create index "catalogfileextra_file_id_path" to table: "catalog_file_extras"
CREATE UNIQUE INDEX `catalogfileextra_file_id_path` ON `catalog_file_extras` (`file_id`, `path`);
