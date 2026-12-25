-- Add column "txid" to table: "events"
ALTER TABLE `events` ADD COLUMN `txid` integer NULL;
-- Add column "audience" to table: "events"
ALTER TABLE `events` ADD COLUMN `audience` json NULL;
-- Add column "origin_node" to table: "events"
ALTER TABLE `events` ADD COLUMN `origin_node` text NOT NULL DEFAULT ('');
-- Create index "event_txid_id" to table: "events"
CREATE INDEX `event_txid_id` ON `events` (`txid`, `id`);
