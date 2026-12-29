-- Disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- Create "new_media_files" table
CREATE TABLE `new_media_files` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `movie_id` integer NOT NULL, `path` text NOT NULL, `root_id` text NOT NULL DEFAULT (''), `candidate_id` text NULL, `file_key` text NULL, `transfer` text NULL, `size_bytes` integer NOT NULL, `source` text NOT NULL, `state` text NOT NULL DEFAULT ('present'), `missing_since_ms` integer NULL, `mtime_ns` integer NOT NULL DEFAULT (0));
-- Copy rows from old table "media_files" to new temporary table "new_media_files"
INSERT INTO `new_media_files` (`id`, `movie_id`, `path`, `root_id`, `candidate_id`, `file_key`, `transfer`, `size_bytes`, `source`) SELECT `id`, `movie_id`, `path`, `root_id`, `candidate_id`, `file_key`, `transfer`, `size_bytes`, `source` FROM `media_files`;
-- Drop "media_files" table after copying rows
DROP TABLE `media_files`;
-- Rename temporary table "new_media_files" to "media_files"
ALTER TABLE `new_media_files` RENAME TO `media_files`;
-- Create index "media_files_file_key_key" to table: "media_files"
CREATE UNIQUE INDEX `media_files_file_key_key` ON `media_files` (`file_key`);
-- Create index "mediafile_root_id_path" to table: "media_files"
CREATE UNIQUE INDEX `mediafile_root_id_path` ON `media_files` (`root_id`, `path`);
-- Create index "mediafile_state" to table: "media_files"
CREATE INDEX `mediafile_state` ON `media_files` (`state`);
-- Create "leases" table
CREATE TABLE `leases` (`id` text NOT NULL, `holder_node` text NOT NULL DEFAULT (''), `token` integer NOT NULL DEFAULT (0), `acquired_at_ms` integer NOT NULL DEFAULT (0), `renewed_at_ms` integer NOT NULL DEFAULT (0), `expires_at_ms` integer NOT NULL DEFAULT (0), PRIMARY KEY (`id`));
-- Create "library_scans" table
CREATE TABLE `library_scans` (`id` text NOT NULL, `status` text NOT NULL DEFAULT ('idle'), `mode` text NOT NULL DEFAULT ('full'), `trigger` text NOT NULL DEFAULT (''), `queued_at_ms` integer NULL, `started_at_ms` integer NULL, `finished_at_ms` integer NULL, `last_full_at_ms` integer NULL, `counts` json NULL, `error` text NOT NULL DEFAULT (''), `watch` bool NOT NULL DEFAULT (true), `interval_s` integer NOT NULL DEFAULT (43200), `version` integer NOT NULL DEFAULT (1), PRIMARY KEY (`id`));
-- Create "unmapped_files" table
CREATE TABLE `unmapped_files` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `root_id` text NOT NULL, `path` text NOT NULL, `folder` text NOT NULL DEFAULT (''), `reason` text NOT NULL, `movie_id` integer NULL, `size_bytes` integer NOT NULL, `mtime_ns` integer NOT NULL DEFAULT (0), `first_seen_ms` integer NOT NULL, `last_seen_ms` integer NOT NULL);
-- Create index "unmappedfile_root_id_path" to table: "unmapped_files"
CREATE UNIQUE INDEX `unmappedfile_root_id_path` ON `unmapped_files` (`root_id`, `path`);
-- Enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;
