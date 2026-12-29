-- Add git lifecycle columns without rebuilding the referenced table.
ALTER TABLE `pcd_databases` ADD COLUMN `repo_url` text NULL;
ALTER TABLE `pcd_databases` ADD COLUMN `branch` text NOT NULL DEFAULT ('main');
ALTER TABLE `pcd_databases` ADD COLUMN `update_policy` text NOT NULL DEFAULT ('auto');
ALTER TABLE `pcd_databases` ADD COLUMN `check_interval_min` integer NOT NULL DEFAULT (60);
ALTER TABLE `pcd_databases` ADD COLUMN `priority` integer NULL;
ALTER TABLE `pcd_databases` ADD COLUMN `remote_head` text NULL;
ALTER TABLE `pcd_databases` ADD COLUMN `checked_at` datetime NULL;
ALTER TABLE `pcd_databases` ADD COLUMN `manifest` text NULL;
ALTER TABLE `pcd_databases` ADD COLUMN `schema_version` text NULL;
ALTER TABLE `pcd_databases` ADD COLUMN `health` text NOT NULL DEFAULT ('ok');
ALTER TABLE `pcd_databases` ADD COLUMN `last_error` text NULL;
-- Add column "problems" to table: "pcd_entities"
ALTER TABLE `pcd_entities` ADD COLUMN `problems` json NULL;
-- Create "pcd_blobs" table
CREATE TABLE `pcd_blobs` (`sha256` text NOT NULL, `content` blob NOT NULL, PRIMARY KEY (`sha256`));
-- Create "pcd_pulls" table
CREATE TABLE `pcd_pulls` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `from_commit` text NULL, `to_commit` text NULL, `trigger` text NOT NULL, `status` text NOT NULL, `stats` json NULL, `started_at` datetime NOT NULL, `finished_at` datetime NULL, `database_id` integer NOT NULL, CONSTRAINT `pcd_pulls_pcd_databases_database` FOREIGN KEY (`database_id`) REFERENCES `pcd_databases` (`id`) ON DELETE CASCADE);
-- Create index "pcdpull_database_id_started_at" to table: "pcd_pulls"
CREATE INDEX `pcdpull_database_id_started_at` ON `pcd_pulls` (`database_id`, `started_at`);
-- Create "pcd_tree_files" table
CREATE TABLE `pcd_tree_files` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `owner` text NOT NULL, `owner_key` text NOT NULL, `commit` text NOT NULL, `path` text NOT NULL, `blob_id` text NOT NULL, CONSTRAINT `pcd_tree_files_pcd_blobs_blob` FOREIGN KEY (`blob_id`) REFERENCES `pcd_blobs` (`sha256`) ON DELETE RESTRICT);
-- Create index "pcdtreefile_owner_owner_key_commit_path" to table: "pcd_tree_files"
CREATE UNIQUE INDEX `pcdtreefile_owner_owner_key_commit_path` ON `pcd_tree_files` (`owner`, `owner_key`, `commit`, `path`);
-- Create index "pcdtreefile_blob_id" to table: "pcd_tree_files"
CREATE INDEX `pcdtreefile_blob_id` ON `pcd_tree_files` (`blob_id`);
