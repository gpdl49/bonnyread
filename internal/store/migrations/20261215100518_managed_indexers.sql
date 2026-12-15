-- Create "indexers" table
CREATE TABLE `indexers` (`id` text NOT NULL, `name` text NOT NULL, `driver` text NOT NULL, `base_url` text NOT NULL, `api_key` text NOT NULL DEFAULT (''), `enable_interactive_search` bool NOT NULL DEFAULT (true), `enable_auto_search` bool NOT NULL DEFAULT (true), `enable_rss` bool NOT NULL DEFAULT (false), `priority` integer NOT NULL DEFAULT (25), `movie_categories` json NOT NULL, `tags` json NOT NULL, `search_parameters` json NOT NULL, `limits` json NOT NULL, `rss_interval_minutes` integer NOT NULL DEFAULT (15), `version` integer NOT NULL DEFAULT (1), PRIMARY KEY (`id`));
-- Create "indexer_discovered_releases" table
CREATE TABLE `indexer_discovered_releases` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `release_key` text NOT NULL, `discovered_at` datetime NOT NULL, `release` json NOT NULL, `verdicts` json NULL, `indexer_id` text NOT NULL, CONSTRAINT `indexer_discovered_releases_indexers_releases` FOREIGN KEY (`indexer_id`) REFERENCES `indexers` (`id`) ON DELETE CASCADE);
-- Create index "indexerdiscoveredrelease_indexer_id_release_key" to table: "indexer_discovered_releases"
CREATE UNIQUE INDEX `indexerdiscoveredrelease_indexer_id_release_key` ON `indexer_discovered_releases` (`indexer_id`, `release_key`);
-- Create index "indexerdiscoveredrelease_discovered_at" to table: "indexer_discovered_releases"
CREATE INDEX `indexerdiscoveredrelease_discovered_at` ON `indexer_discovered_releases` (`discovered_at`);
-- Create "indexer_schedules" table
CREATE TABLE `indexer_schedules` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `next_at` datetime NOT NULL, `indexer_id` text NOT NULL, CONSTRAINT `indexer_schedules_indexers_schedule` FOREIGN KEY (`indexer_id`) REFERENCES `indexers` (`id`) ON DELETE CASCADE);
-- Create index "indexer_schedules_indexer_id_key" to table: "indexer_schedules"
CREATE UNIQUE INDEX `indexer_schedules_indexer_id_key` ON `indexer_schedules` (`indexer_id`);
-- Create index "indexerschedule_next_at" to table: "indexer_schedules"
CREATE INDEX `indexerschedule_next_at` ON `indexer_schedules` (`next_at`);
-- Create "indexer_searches" table
CREATE TABLE `indexer_searches` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `search_id` text NOT NULL, `releases` json NOT NULL, `outcome` json NOT NULL, `expires_at` datetime NOT NULL, `indexer_id` text NOT NULL, CONSTRAINT `indexer_searches_indexers_searches` FOREIGN KEY (`indexer_id`) REFERENCES `indexers` (`id`) ON DELETE CASCADE);
-- Create index "indexersearch_search_id_indexer_id" to table: "indexer_searches"
CREATE UNIQUE INDEX `indexersearch_search_id_indexer_id` ON `indexer_searches` (`search_id`, `indexer_id`);
-- Create index "indexersearch_expires_at" to table: "indexer_searches"
CREATE INDEX `indexersearch_expires_at` ON `indexer_searches` (`expires_at`);
-- Create "indexer_states" table
CREATE TABLE `indexer_states` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `caps` json NULL, `caps_fetched_at` datetime NULL, `facets` json NULL, `next_slot_ms` integer NOT NULL DEFAULT (0), `cooldown_ms` integer NOT NULL DEFAULT (0), `rss_guid` text NOT NULL DEFAULT (''), `rss_published_at` datetime NULL, `rss_gap` bool NOT NULL DEFAULT (false), `indexer_id` text NOT NULL, CONSTRAINT `indexer_states_indexers_state` FOREIGN KEY (`indexer_id`) REFERENCES `indexers` (`id`) ON DELETE CASCADE);
-- Create index "indexer_states_indexer_id_key" to table: "indexer_states"
CREATE UNIQUE INDEX `indexer_states_indexer_id_key` ON `indexer_states` (`indexer_id`);
-- Create "indexer_usages" table
CREATE TABLE `indexer_usages` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `kind` text NOT NULL, `window_seconds` integer NOT NULL, `bucket` integer NOT NULL, `used` integer NOT NULL DEFAULT (0), `non_rss_used` integer NOT NULL DEFAULT (0), `indexer_id` text NOT NULL, CONSTRAINT `indexer_usages_indexers_usage` FOREIGN KEY (`indexer_id`) REFERENCES `indexers` (`id`) ON DELETE CASCADE);
-- Create index "indexerusage_indexer_id_kind_window_seconds_bucket" to table: "indexer_usages"
CREATE UNIQUE INDEX `indexerusage_indexer_id_kind_window_seconds_bucket` ON `indexer_usages` (`indexer_id`, `kind`, `window_seconds`, `bucket`);
