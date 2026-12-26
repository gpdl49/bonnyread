-- Runtime-downloaded mapping datasets (MET-025 to MET-033).
-- Add column "scene_mapping_id" to table: "alt_titles"
ALTER TABLE `alt_titles` ADD COLUMN `scene_mapping_id` integer NULL;
-- Create index "alttitle_scene_mapping_id" to table: "alt_titles"
CREATE INDEX `alttitle_scene_mapping_id` ON `alt_titles` (`scene_mapping_id`);
-- Create "anime_id_maps" table
CREATE TABLE `anime_id_maps` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `tvdb_id` integer NULL, `tvdb_season` integer NULL, `episode_offset` integer NULL, `anidb_id` integer NULL, `mal_id` integer NULL, `anilist_id` integer NULL, `tmdb_id` integer NULL, `tmdb_kind` text NULL, `dataset_id` text NOT NULL, CONSTRAINT `anime_id_maps_mapping_datasets_dataset` FOREIGN KEY (`dataset_id`) REFERENCES `mapping_datasets` (`id`) ON DELETE CASCADE);
-- Create index "animeidmap_dataset_id" to table: "anime_id_maps"
CREATE INDEX `animeidmap_dataset_id` ON `anime_id_maps` (`dataset_id`);
-- Create index "animeidmap_tvdb_id" to table: "anime_id_maps"
CREATE INDEX `animeidmap_tvdb_id` ON `anime_id_maps` (`tvdb_id`);
-- Create index "animeidmap_anidb_id" to table: "anime_id_maps"
CREATE INDEX `animeidmap_anidb_id` ON `anime_id_maps` (`anidb_id`);
-- Create index "animeidmap_mal_id" to table: "anime_id_maps"
CREATE INDEX `animeidmap_mal_id` ON `anime_id_maps` (`mal_id`);
-- Create index "animeidmap_anilist_id" to table: "anime_id_maps"
CREATE INDEX `animeidmap_anilist_id` ON `anime_id_maps` (`anilist_id`);
-- Create "mapping_datasets" table
CREATE TABLE `mapping_datasets` (`id` text NOT NULL, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `format` text NOT NULL, `repo_url` text NOT NULL DEFAULT (''), `path` text NOT NULL, `ref` text NOT NULL, `follow` bool NOT NULL DEFAULT (true), `enabled` bool NOT NULL DEFAULT (true), `refresh_interval_min` integer NOT NULL DEFAULT (360), `pinned_commit` text NOT NULL DEFAULT (''), `pinned_sha256` text NOT NULL DEFAULT (''), `commit` text NOT NULL DEFAULT (''), `blob` text NOT NULL DEFAULT (''), `sha256` text NOT NULL DEFAULT (''), `records` integer NOT NULL DEFAULT (0), `daily` json NULL, `fetched_at` datetime NULL, `checked_at` datetime NULL, `last_error` text NOT NULL DEFAULT (''), `version` integer NOT NULL DEFAULT (1), PRIMARY KEY (`id`));
-- Create "scene_mappings" table
CREATE TABLE `scene_mappings` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `tvdb_id` integer NOT NULL, `title` text NOT NULL, `parse_term` text NOT NULL, `search_term` text NOT NULL DEFAULT (''), `season` integer NULL, `scene_season` integer NULL, `filter_regex` text NOT NULL DEFAULT (''), `search_mode` text NULL, `origin` text NOT NULL, `dataset_id` text NULL, CONSTRAINT `scene_mappings_mapping_datasets_dataset` FOREIGN KEY (`dataset_id`) REFERENCES `mapping_datasets` (`id`) ON DELETE CASCADE, CONSTRAINT `scene_mapping_origin` CHECK ((origin = 'dataset') = (dataset_id IS NOT NULL)));
-- Create index "scenemapping_tvdb_id" to table: "scene_mappings"
CREATE INDEX `scenemapping_tvdb_id` ON `scene_mappings` (`tvdb_id`);
-- Create index "scenemapping_parse_term" to table: "scene_mappings"
CREATE INDEX `scenemapping_parse_term` ON `scene_mappings` (`parse_term`);
-- Create index "scenemapping_dataset_id" to table: "scene_mappings"
CREATE INDEX `scenemapping_dataset_id` ON `scene_mappings` (`dataset_id`);
