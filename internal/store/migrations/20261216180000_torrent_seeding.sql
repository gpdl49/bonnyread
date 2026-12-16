-- Additive columns only. Atlas proposed table rebuilds, but DROP TABLE inside
-- the migration transaction would cascade to rows that reference these tables
-- (PRAGMA foreign_keys is a no-op inside a transaction).
-- Add column "retention" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `retention` text NOT NULL DEFAULT ('none');
-- Add column "torrent_target" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `torrent_target` text NULL;
-- Add column "seed_obligation" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `seed_obligation` json NULL;
-- Add column "private" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `private` bool NULL;
-- Add column "torrent_observation" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `torrent_observation` json NULL;
-- Add column "observed_at" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `observed_at` datetime NULL;
-- Add column "no_progress_seconds" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `no_progress_seconds` integer NOT NULL DEFAULT (0);
-- Add column "progress_mark_bytes" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `progress_mark_bytes` integer NOT NULL DEFAULT (0);
-- Add column "removal" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `removal` text NULL;
-- Add column "data_deleted" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `data_deleted` bool NOT NULL DEFAULT (false);
-- Add column "retention_detail" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `retention_detail` text NULL;
-- Add column "failed_at" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `failed_at` datetime NULL;
-- Create index "download_retention" to table: "downloads"
CREATE INDEX `download_retention` ON `downloads` (`retention`);
-- Add column "removal" to table: "torrent_clients"
ALTER TABLE `torrent_clients` ADD COLUMN `removal` text NOT NULL DEFAULT ('remove');
-- Add column "remove_linked_data" to table: "torrent_clients"
ALTER TABLE `torrent_clients` ADD COLUMN `remove_linked_data` bool NOT NULL DEFAULT (false);
-- Add column "seed_mode" to table: "torrent_clients"
ALTER TABLE `torrent_clients` ADD COLUMN `seed_mode` text NOT NULL DEFAULT ('ratio_or_time');
-- Add column "seed_ratio" to table: "torrent_clients"
ALTER TABLE `torrent_clients` ADD COLUMN `seed_ratio` real NOT NULL DEFAULT (1);
-- Add column "seed_seconds" to table: "torrent_clients"
ALTER TABLE `torrent_clients` ADD COLUMN `seed_seconds` integer NOT NULL DEFAULT (259200);
-- Add column "stall_public_seconds" to table: "torrent_clients"
ALTER TABLE `torrent_clients` ADD COLUMN `stall_public_seconds` integer NOT NULL DEFAULT (21600);
-- Add column "stall_private_seconds" to table: "torrent_clients"
ALTER TABLE `torrent_clients` ADD COLUMN `stall_private_seconds` integer NOT NULL DEFAULT (86400);
-- Add column "seed_poll_seconds" to table: "torrent_clients"
ALTER TABLE `torrent_clients` ADD COLUMN `seed_poll_seconds` integer NOT NULL DEFAULT (300);
