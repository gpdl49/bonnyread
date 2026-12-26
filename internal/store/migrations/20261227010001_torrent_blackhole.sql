-- Add column "blackhole" to table: "torrent_clients"
ALTER TABLE `torrent_clients` ADD COLUMN `blackhole` json NULL;
