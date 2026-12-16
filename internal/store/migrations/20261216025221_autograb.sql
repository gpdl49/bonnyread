-- Create "delay_profiles" table
CREATE TABLE `delay_profiles` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `name` text NOT NULL, `preferred_protocol` text NOT NULL DEFAULT ('usenet'), `usenet_delay_seconds` integer NOT NULL DEFAULT (0), `torrent_delay_seconds` integer NOT NULL DEFAULT (0), `bypass_if_highest_quality` bool NOT NULL DEFAULT (false), `bypass_if_above_score` bool NOT NULL DEFAULT (false), `bypass_min_score` integer NOT NULL DEFAULT (0), `version` integer NOT NULL DEFAULT (1));
-- Create index "delay_profiles_name_key" to table: "delay_profiles"
CREATE UNIQUE INDEX `delay_profiles_name_key` ON `delay_profiles` (`name`);
-- Create "delay_slots" table
CREATE TABLE `delay_slots` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `media_kind` text NOT NULL, `slot` text NOT NULL, `delay_profile_id` integer NOT NULL, CONSTRAINT `delay_slots_delay_profiles_delay_profile` FOREIGN KEY (`delay_profile_id`) REFERENCES `delay_profiles` (`id`) ON DELETE RESTRICT);
-- Create index "delayslot_media_kind_slot" to table: "delay_slots"
CREATE UNIQUE INDEX `delayslot_media_kind_slot` ON `delay_slots` (`media_kind`, `slot`);
-- Create index "delayslot_delay_profile_id" to table: "delay_slots"
CREATE INDEX `delayslot_delay_profile_id` ON `delay_slots` (`delay_profile_id`);
-- Create "grab_decisions" table
CREATE TABLE `grab_decisions` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `slot` text NOT NULL, `release_key` text NOT NULL, `indexer_id` text NOT NULL, `title` text NOT NULL, `protocol` text NOT NULL, `source` text NOT NULL, `verdict` text NOT NULL, `codes` json NOT NULL, `findings` json NOT NULL, `quality` text NOT NULL DEFAULT (''), `score` integer NOT NULL DEFAULT (0), `rank_key` json NULL, `profile_id` integer NULL, `profile_version` integer NULL, `slot_version` integer NOT NULL, `until` datetime NULL, `download_id` text NULL, `created_at` datetime NOT NULL, `movie_id` integer NOT NULL, CONSTRAINT `grab_decisions_movies_movie` FOREIGN KEY (`movie_id`) REFERENCES `movies` (`id`) ON DELETE CASCADE);
-- Create index "grabdecision_movie_id_slot_created_at" to table: "grab_decisions"
CREATE INDEX `grabdecision_movie_id_slot_created_at` ON `grab_decisions` (`movie_id`, `slot`, `created_at`);
-- Create index "grabdecision_release_key" to table: "grab_decisions"
CREATE INDEX `grabdecision_release_key` ON `grab_decisions` (`release_key`);
-- Create index "grabdecision_created_at" to table: "grab_decisions"
CREATE INDEX `grabdecision_created_at` ON `grab_decisions` (`created_at`);
-- Create "grab_slots" table
CREATE TABLE `grab_slots` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `slot` text NOT NULL, `version` integer NOT NULL DEFAULT (1), `movie_id` integer NOT NULL, CONSTRAINT `grab_slots_movies_movie` FOREIGN KEY (`movie_id`) REFERENCES `movies` (`id`) ON DELETE CASCADE);
-- Create index "grabslot_movie_id_slot" to table: "grab_slots"
CREATE UNIQUE INDEX `grabslot_movie_id_slot` ON `grab_slots` (`movie_id`, `slot`);
-- Create "pending_grabs" table
CREATE TABLE `pending_grabs` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `slot` text NOT NULL, `release_key` text NOT NULL, `indexer_id` text NOT NULL, `title` text NOT NULL, `release` json NOT NULL, `source` text NOT NULL, `reason` text NOT NULL, `reason_params` json NULL, `first_seen_at` datetime NOT NULL, `window_start` datetime NOT NULL, `due_at` datetime NOT NULL, `expires_at` datetime NULL, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `movie_id` integer NOT NULL, CONSTRAINT `pending_grabs_movies_movie` FOREIGN KEY (`movie_id`) REFERENCES `movies` (`id`) ON DELETE CASCADE);
-- Create index "pendinggrab_movie_id_slot_release_key" to table: "pending_grabs"
CREATE UNIQUE INDEX `pendinggrab_movie_id_slot_release_key` ON `pending_grabs` (`movie_id`, `slot`, `release_key`);
-- Create index "pendinggrab_due_at" to table: "pending_grabs"
CREATE INDEX `pendinggrab_due_at` ON `pending_grabs` (`due_at`);
