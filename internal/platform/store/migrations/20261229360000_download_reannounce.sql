-- The reannounce loop of a new private torrent its tracker reports
-- unregistered (05-downloads.md DLD-102).
ALTER TABLE `downloads` ADD COLUMN `reannounce_attempts` integer NOT NULL DEFAULT (0);
ALTER TABLE `downloads` ADD COLUMN `reannounced_at` datetime NULL;
