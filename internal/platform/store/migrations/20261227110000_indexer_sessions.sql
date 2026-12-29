-- Create "indexer_sessions" table
CREATE TABLE `indexer_sessions` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `indexer_id` text NOT NULL, `fingerprint` text NOT NULL DEFAULT (''), `cookies` json NULL, `user_agent` text NOT NULL DEFAULT (''), `obtained_at_ms` integer NOT NULL DEFAULT (0), `obtained_by` text NOT NULL DEFAULT (''), `revision` text NOT NULL DEFAULT (''), `captcha` text NULL, `captcha_at_ms` integer NOT NULL DEFAULT (0), `lock_holder` text NULL, `lock_until_ms` integer NOT NULL DEFAULT (0));
-- Create index "indexersession_indexer_id" to table: "indexer_sessions"
CREATE UNIQUE INDEX `indexersession_indexer_id` ON `indexer_sessions` (`indexer_id`);
