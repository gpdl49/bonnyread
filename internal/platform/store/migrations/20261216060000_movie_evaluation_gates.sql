-- Add column "runtime_minutes" to table: "movies"
ALTER TABLE `movies` ADD COLUMN `runtime_minutes` integer NULL;
-- Create "evaluation_settings" table
CREATE TABLE `evaluation_settings` (`id` text NOT NULL, `minimum_free_bytes` integer NOT NULL, PRIMARY KEY (`id`));
-- Create "quality_sizes" table
CREATE TABLE `quality_sizes` (`id` text NOT NULL, `min_mb_per_minute` real NOT NULL, `preferred_mb_per_minute` real NOT NULL, `max_mb_per_minute` real NULL, PRIMARY KEY (`id`));
-- Create "release_decisions" table
CREATE TABLE `release_decisions` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `release_key` text NOT NULL, `indexer_id` text NOT NULL, `title` text NOT NULL, `target_kind` text NOT NULL, `movie_id` integer NOT NULL, `slot` text NOT NULL, `rule_id` integer NULL, `item_ids` json NOT NULL, `gain_item_ids` json NOT NULL, `verdict` text NOT NULL, `codes` json NOT NULL, `params` json NOT NULL, `rank_key` blob NULL, `profile_gen` integer NOT NULL, `library_gen` integer NOT NULL, `download_id` text NULL, `source` text NOT NULL, `created_at` datetime NOT NULL);
-- Create index "releasedecision_movie_id_slot_created_at" to table: "release_decisions"
CREATE INDEX `releasedecision_movie_id_slot_created_at` ON `release_decisions` (`movie_id`, `slot`, `created_at`);
-- Create index "releasedecision_movie_id_id" to table: "release_decisions"
CREATE INDEX `releasedecision_movie_id_id` ON `release_decisions` (`movie_id`, `id`);
-- Create index "releasedecision_release_key_indexer_id" to table: "release_decisions"
CREATE INDEX `releasedecision_release_key_indexer_id` ON `release_decisions` (`release_key`, `indexer_id`);
-- Create index "releasedecision_created_at" to table: "release_decisions"
CREATE INDEX `releasedecision_created_at` ON `release_decisions` (`created_at`);
