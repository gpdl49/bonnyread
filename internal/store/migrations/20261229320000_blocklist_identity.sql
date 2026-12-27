-- Blocklist identity, scope and per-reason expiry (05-downloads.md DLD-090,
-- DLD-091): the torrent info hash, the originating Download's targets and
-- the user's expiry rule per reason.
ALTER TABLE `blocklists` ADD COLUMN `info_hash` text NOT NULL DEFAULT ('');
ALTER TABLE `blocklists` ADD COLUMN `targets` json NULL;
-- Create index "blocklist_info_hash" to table: "blocklists"
CREATE INDEX `blocklist_info_hash` ON `blocklists` (`info_hash`);
-- Create index "blocklist_reason" to table: "blocklists"
CREATE INDEX `blocklist_reason` ON `blocklists` (`reason`);
-- Create "blocklist_expiries" table
CREATE TABLE `blocklist_expiries` (`reason` text NOT NULL, `expire_after_seconds` integer NULL, `updated_at` datetime NOT NULL, PRIMARY KEY (`reason`));
