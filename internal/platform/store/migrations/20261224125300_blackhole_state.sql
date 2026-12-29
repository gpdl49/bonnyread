-- Create "blackhole_states" table
CREATE TABLE `blackhole_states` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `namespace_id` uuid NOT NULL, `roots` json NOT NULL, `torrent_digest` blob NOT NULL, `settle_ns` integer NOT NULL, `phase` text NOT NULL, `baseline` json NOT NULL, `revision` integer NOT NULL DEFAULT (1), `download_id` text NOT NULL, CONSTRAINT `blackhole_states_downloads_download` FOREIGN KEY (`download_id`) REFERENCES `downloads` (`id`) ON DELETE RESTRICT);
-- Create index "blackholestate_download_id" to table: "blackhole_states"
CREATE UNIQUE INDEX `blackholestate_download_id` ON `blackhole_states` (`download_id`);
