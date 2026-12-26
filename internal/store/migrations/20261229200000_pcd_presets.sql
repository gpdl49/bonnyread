-- Create "media_settings_presets" table
CREATE TABLE `media_settings_presets` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `kind` text NOT NULL, `name` text NOT NULL, `origin` text NOT NULL DEFAULT ('upstream'), `pcd_entity_id` integer NOT NULL, `version` integer NOT NULL DEFAULT (1), `propers_repacks` text NOT NULL DEFAULT (''), `enable_media_info` bool NOT NULL DEFAULT (true));
-- Create index "mediasettingspreset_kind_name" to table: "media_settings_presets"
CREATE UNIQUE INDEX `mediasettingspreset_kind_name` ON `media_settings_presets` (`kind`, `name`);
-- Create index "mediasettingspreset_pcd_entity_id" to table: "media_settings_presets"
CREATE UNIQUE INDEX `mediasettingspreset_pcd_entity_id` ON `media_settings_presets` (`pcd_entity_id`);
-- Create "naming_presets" table
CREATE TABLE `naming_presets` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `kind` text NOT NULL, `name` text NOT NULL, `origin` text NOT NULL DEFAULT ('upstream'), `pcd_entity_id` integer NOT NULL, `version` integer NOT NULL DEFAULT (1), `rename` bool NOT NULL DEFAULT (true), `replace_illegal_characters` bool NOT NULL DEFAULT (false), `colon_replacement_format` text NOT NULL DEFAULT (''), `custom_colon_replacement_format` text NOT NULL DEFAULT (''), `movie_format` text NOT NULL DEFAULT (''), `movie_folder_format` text NOT NULL DEFAULT (''), `standard_episode_format` text NOT NULL DEFAULT (''), `daily_episode_format` text NOT NULL DEFAULT (''), `anime_episode_format` text NOT NULL DEFAULT (''), `series_folder_format` text NOT NULL DEFAULT (''), `season_folder_format` text NOT NULL DEFAULT (''), `multi_episode_style` text NOT NULL DEFAULT (''));
-- Create index "namingpreset_kind_name" to table: "naming_presets"
CREATE UNIQUE INDEX `namingpreset_kind_name` ON `naming_presets` (`kind`, `name`);
-- Create index "namingpreset_pcd_entity_id" to table: "naming_presets"
CREATE UNIQUE INDEX `namingpreset_pcd_entity_id` ON `naming_presets` (`pcd_entity_id`);
-- Create "quality_size_presets" table
CREATE TABLE `quality_size_presets` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `kind` text NOT NULL, `name` text NOT NULL, `origin` text NOT NULL DEFAULT ('upstream'), `pcd_entity_id` integer NOT NULL, `version` integer NOT NULL DEFAULT (1), `rows` json NOT NULL);
-- Create index "qualitysizepreset_kind_name" to table: "quality_size_presets"
CREATE UNIQUE INDEX `qualitysizepreset_kind_name` ON `quality_size_presets` (`kind`, `name`);
-- Create index "qualitysizepreset_pcd_entity_id" to table: "quality_size_presets"
CREATE UNIQUE INDEX `qualitysizepreset_pcd_entity_id` ON `quality_size_presets` (`pcd_entity_id`);
