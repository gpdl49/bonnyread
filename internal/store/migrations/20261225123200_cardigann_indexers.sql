-- Add column "definition_id" to table: "indexers"
ALTER TABLE `indexers` ADD COLUMN `definition_id` text NULL;
-- Add column "definition_settings" to table: "indexers"
ALTER TABLE `indexers` ADD COLUMN `definition_settings` json NULL;
-- Create "indexer_sessions" table
CREATE TABLE `indexer_sessions` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `cookies` json NOT NULL, `obtained_at` datetime NOT NULL, `indexer_id` text NOT NULL, CONSTRAINT `indexer_sessions_indexers_session` FOREIGN KEY (`indexer_id`) REFERENCES `indexers` (`id`) ON DELETE CASCADE);
-- Create index "indexer_sessions_indexer_id_key" to table: "indexer_sessions"
CREATE UNIQUE INDEX `indexer_sessions_indexer_id_key` ON `indexer_sessions` (`indexer_id`);
