-- Add column "target_edition_id" to table: "item_slots"
ALTER TABLE `item_slots` ADD COLUMN `target_edition_id` integer NULL;
-- Add column "edition_locked" to table: "item_slots"
ALTER TABLE `item_slots` ADD COLUMN `edition_locked` bool NOT NULL DEFAULT (false);
-- Add column "part" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `part` integer NULL;
-- Add column "part_count" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `part_count` integer NULL;
-- Add column "quality_family" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `quality_family` text NULL;
-- Add column "edition_id" to table: "catalog_file_links"
ALTER TABLE `catalog_file_links` ADD COLUMN `edition_id` integer NULL;
-- Add column "track_id" to table: "catalog_file_links"
ALTER TABLE `catalog_file_links` ADD COLUMN `track_id` integer NULL;
-- Add column "part" to table: "catalog_file_links"
ALTER TABLE `catalog_file_links` ADD COLUMN `part` integer NULL;
-- Add column "coverage" to table: "catalog_file_links"
ALTER TABLE `catalog_file_links` ADD COLUMN `coverage` json NULL;
-- Create "editions" table
CREATE TABLE `editions` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `kind` text NOT NULL, `title` text NOT NULL, `format` text NOT NULL DEFAULT (''), `language` text NULL, `release_at` datetime NULL, `media` json NULL, `is_audio` bool NOT NULL DEFAULT (false), `status` text NULL, `track_count` integer NOT NULL DEFAULT (0), `item_id` integer NOT NULL, CONSTRAINT `editions_items_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE CASCADE);
-- Create index "edition_item_id" to table: "editions"
CREATE INDEX `edition_item_id` ON `editions` (`item_id`);
-- Create "tracks" table
CREATE TABLE `tracks` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `medium` integer NOT NULL, `position` integer NOT NULL, `number_text` text NOT NULL DEFAULT (''), `title` text NOT NULL, `duration_ms` integer NOT NULL DEFAULT (0), `edition_id` integer NOT NULL, `artist_id` integer NULL, CONSTRAINT `tracks_editions_edition` FOREIGN KEY (`edition_id`) REFERENCES `editions` (`id`) ON DELETE CASCADE, CONSTRAINT `tracks_entities_artist` FOREIGN KEY (`artist_id`) REFERENCES `entities` (`id`) ON DELETE SET NULL);
-- Create index "track_edition_id_medium_position" to table: "tracks"
CREATE UNIQUE INDEX `track_edition_id_medium_position` ON `tracks` (`edition_id`, `medium`, `position`);
