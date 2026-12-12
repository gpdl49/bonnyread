-- Add adoption fields while preserving existing media rows and IDs.
ALTER TABLE `media_files` ADD COLUMN `root_id` text NOT NULL DEFAULT ('');
ALTER TABLE `media_files` ADD COLUMN `candidate_id` text NULL;
ALTER TABLE `media_files` ADD COLUMN `file_key` text NULL;
ALTER TABLE `media_files` ADD COLUMN `transfer` text NULL;
DROP INDEX `media_files_path_key`;
CREATE UNIQUE INDEX `media_files_file_key_key` ON `media_files` (`file_key`);
CREATE UNIQUE INDEX `mediafile_root_id_path` ON `media_files` (`root_id`, `path`);
-- Retain one fixture movie and allow independent adopted movie placements.
ALTER TABLE `movies` ADD COLUMN `slot_path` text NULL;
ALTER TABLE `movies` ADD COLUMN `external_ids` json NULL;
DROP INDEX `movie_kind`;
CREATE UNIQUE INDEX `movie_fixture_kind` ON `movies` (`kind`) WHERE slot_path IS NULL;
-- Register sidecars associated with an adopted media file.
CREATE TABLE `extra_files` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `media_file_id` integer NOT NULL, `path` text NOT NULL, `kind` text NOT NULL, `managed` bool NOT NULL);
CREATE UNIQUE INDEX `extrafile_media_file_id_path` ON `extra_files` (`media_file_id`, `path`);
