-- Create "alt_titles" table
CREATE TABLE `alt_titles` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `title` text NOT NULL, `clean_title` text NOT NULL, `language` text NULL, `source` text NOT NULL, `usage` text NOT NULL, `season_scope` integer NULL, `entity_id` integer NULL, `item_id` integer NULL, CONSTRAINT `alt_titles_entities_entity` FOREIGN KEY (`entity_id`) REFERENCES `entities` (`id`) ON DELETE CASCADE, CONSTRAINT `alt_titles_items_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE CASCADE, CONSTRAINT `alt_title_owner` CHECK ((entity_id IS NOT NULL) <> (item_id IS NOT NULL)), CONSTRAINT `alt_title_season_scope` CHECK (season_scope IS NULL OR season_scope >= 0));
-- Create index "alttitle_clean_title" to table: "alt_titles"
CREATE INDEX `alttitle_clean_title` ON `alt_titles` (`clean_title`);
-- Create index "alttitle_entity_id_season_scope" to table: "alt_titles"
CREATE INDEX `alttitle_entity_id_season_scope` ON `alt_titles` (`entity_id`, `season_scope`);
-- Create index "alttitle_item_id" to table: "alt_titles"
CREATE INDEX `alttitle_item_id` ON `alt_titles` (`item_id`);
-- Create "entities" table
CREATE TABLE `entities` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `kind` text NOT NULL, `title` text NOT NULL, `sort_title` text NOT NULL, `clean_title` text NOT NULL, `status` text NOT NULL DEFAULT ('unknown'), `year` integer NULL, `number` integer NULL, `attrs` json NULL, `catalog_state` text NOT NULL DEFAULT ('stub'), `refreshed_at` datetime NULL, `parent_id` integer NULL, CONSTRAINT `entities_entities_children` FOREIGN KEY (`parent_id`) REFERENCES `entities` (`id`) ON DELETE RESTRICT, CONSTRAINT `entity_season_parent_and_number` CHECK (kind <> 'season' OR (parent_id IS NOT NULL AND number IS NOT NULL AND number >= 0)), CONSTRAINT `entity_series_has_no_parent` CHECK (kind <> 'series' OR parent_id IS NULL));
-- Create index "entity_kind_clean_title" to table: "entities"
CREATE INDEX `entity_kind_clean_title` ON `entities` (`kind`, `clean_title`);
-- Create index "entity_parent_id_number" to table: "entities"
CREATE INDEX `entity_parent_id_number` ON `entities` (`parent_id`, `number`);
-- Create index "entity_season_number" to table: "entities"
CREATE UNIQUE INDEX `entity_season_number` ON `entities` (`parent_id`, `number`) WHERE kind = 'season';
-- Create "episode_infos" table
CREATE TABLE `episode_infos` (`id` integer NOT NULL, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `season_number` integer NOT NULL, `episode_number` integer NOT NULL, `absolute_number` integer NULL, `scene_season` integer NULL, `scene_episode` integer NULL, `scene_absolute` integer NULL, `unverified_scene` bool NOT NULL DEFAULT (false), `aired_before_season` integer NULL, `aired_before_episode` integer NULL, `aired_after_season` integer NULL, `air_date` text NULL, `finale` text NULL, `season_id` integer NOT NULL, PRIMARY KEY (`id`), CONSTRAINT `episode_infos_entities_season` FOREIGN KEY (`season_id`) REFERENCES `entities` (`id`) ON DELETE RESTRICT, CONSTRAINT `episode_infos_items_episode_info` FOREIGN KEY (`id`) REFERENCES `items` (`id`) ON DELETE CASCADE, CONSTRAINT `episode_default_numbers` CHECK (season_number >= 0 AND episode_number >= 0), CONSTRAINT `episode_specials_placement` CHECK (season_number = 0 OR (aired_before_season IS NULL AND aired_before_episode IS NULL AND aired_after_season IS NULL)));
-- Create index "episodeinfo_season_id_episode_number" to table: "episode_infos"
CREATE UNIQUE INDEX `episodeinfo_season_id_episode_number` ON `episode_infos` (`season_id`, `episode_number`);
-- Create index "episodeinfo_season_number_episode_number" to table: "episode_infos"
CREATE INDEX `episodeinfo_season_number_episode_number` ON `episode_infos` (`season_number`, `episode_number`);
-- Create index "episodeinfo_absolute_number" to table: "episode_infos"
CREATE INDEX `episodeinfo_absolute_number` ON `episode_infos` (`absolute_number`);
-- Create index "episodeinfo_scene_season_scene_episode" to table: "episode_infos"
CREATE INDEX `episodeinfo_scene_season_scene_episode` ON `episode_infos` (`scene_season`, `scene_episode`);
-- Create index "episodeinfo_air_date" to table: "episode_infos"
CREATE INDEX `episodeinfo_air_date` ON `episode_infos` (`air_date`);
-- Create "external_ids" table
CREATE TABLE `external_ids` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `provider` text NOT NULL, `namespace` text NOT NULL, `value` text NOT NULL, `state` text NOT NULL DEFAULT ('active'), `merged_into_value` text NULL, `confirmed_at` datetime NULL, `entity_id` integer NULL, `item_id` integer NULL, CONSTRAINT `external_ids_entities_entity` FOREIGN KEY (`entity_id`) REFERENCES `entities` (`id`) ON DELETE CASCADE, CONSTRAINT `external_ids_items_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE CASCADE, CONSTRAINT `external_id_merge_target` CHECK ((state = 'merged' AND merged_into_value IS NOT NULL) OR (state <> 'merged' AND merged_into_value IS NULL)), CONSTRAINT `external_id_owner` CHECK ((entity_id IS NOT NULL) <> (item_id IS NOT NULL)));
-- Create index "externalid_provider_namespace_value" to table: "external_ids"
CREATE UNIQUE INDEX `externalid_provider_namespace_value` ON `external_ids` (`provider`, `namespace`, `value`);
-- Create index "externalid_entity_id_provider_namespace" to table: "external_ids"
CREATE UNIQUE INDEX `externalid_entity_id_provider_namespace` ON `external_ids` (`entity_id`, `provider`, `namespace`) WHERE state = 'active' AND entity_id IS NOT NULL;
-- Create index "externalid_item_id_provider_namespace" to table: "external_ids"
CREATE UNIQUE INDEX `externalid_item_id_provider_namespace` ON `external_ids` (`item_id`, `provider`, `namespace`) WHERE state = 'active' AND item_id IS NOT NULL;
-- Create index "externalid_entity_id" to table: "external_ids"
CREATE INDEX `externalid_entity_id` ON `external_ids` (`entity_id`);
-- Create index "externalid_item_id" to table: "external_ids"
CREATE INDEX `externalid_item_id` ON `external_ids` (`item_id`);
-- Create "items" table
CREATE TABLE `items` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `kind` text NOT NULL, `title` text NOT NULL, `clean_title` text NOT NULL, `release_at` datetime NULL, `release_precision` text NOT NULL DEFAULT ('unknown'), `runtime_min` integer NULL, `sort_key` real NOT NULL, `catalog_state` text NOT NULL DEFAULT ('stub'), `container_id` integer NULL, CONSTRAINT `items_entities_container` FOREIGN KEY (`container_id`) REFERENCES `entities` (`id`) ON DELETE RESTRICT, CONSTRAINT `item_container_by_kind` CHECK ((kind IN ('movie', 'adult_movie') AND container_id IS NULL) OR (kind NOT IN ('movie', 'adult_movie') AND container_id IS NOT NULL)));
-- Create index "item_container_id_sort_key" to table: "items"
CREATE INDEX `item_container_id_sort_key` ON `items` (`container_id`, `sort_key`);
-- Create index "item_kind_release_at" to table: "items"
CREATE INDEX `item_kind_release_at` ON `items` (`kind`, `release_at`);
-- Create index "item_kind_clean_title" to table: "items"
CREATE INDEX `item_kind_clean_title` ON `items` (`kind`, `clean_title`);
-- Create "series_infos" table
CREATE TABLE `series_infos` (`id` integer NOT NULL, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `original_language` text NULL, `suggested_series_type` text NOT NULL DEFAULT ('standard'), PRIMARY KEY (`id`), CONSTRAINT `series_infos_entities_series_info` FOREIGN KEY (`id`) REFERENCES `entities` (`id`) ON DELETE CASCADE);
-- Create "slot_definitions" table
CREATE TABLE `slot_definitions` (`id` text NOT NULL, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `media_kind` text NOT NULL, `name` text NOT NULL, `position` integer NOT NULL DEFAULT (0), `quality_family` text NOT NULL, `score_domain` text NOT NULL, `discriminator` text NOT NULL, `default_for_requests` bool NOT NULL DEFAULT (false), `prefer_indexer_flags` bool NOT NULL DEFAULT (false), `season_folder` bool NULL, PRIMARY KEY (`id`));
-- Create index "slotdefinition_media_kind_name" to table: "slot_definitions"
CREATE UNIQUE INDEX `slotdefinition_media_kind_name` ON `slot_definitions` (`media_kind`, `name`);
-- Create index "slotdefinition_media_kind" to table: "slot_definitions"
CREATE UNIQUE INDEX `slotdefinition_media_kind` ON `slot_definitions` (`media_kind`) WHERE default_for_requests;
-- Create "titles" table
CREATE TABLE `titles` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `kind` text NOT NULL, `media_kind` text NOT NULL, `series_type` text NULL, `use_scene_numbering` bool NULL, `include_specials` bool NOT NULL DEFAULT (false), `entity_id` integer NULL, `item_id` integer NULL, CONSTRAINT `titles_entities_entity` FOREIGN KEY (`entity_id`) REFERENCES `entities` (`id`) ON DELETE RESTRICT, CONSTRAINT `titles_items_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE RESTRICT, CONSTRAINT `title_owner` CHECK ((entity_id IS NOT NULL) <> (item_id IS NOT NULL)), CONSTRAINT `title_tv_kind` CHECK ((kind = 'series' AND media_kind = 'tv' AND entity_id IS NOT NULL AND series_type IS NOT NULL) OR (kind <> 'series' AND media_kind <> 'tv' AND series_type IS NULL AND use_scene_numbering IS NULL AND NOT include_specials)));
-- Create index "title_entity_id" to table: "titles"
CREATE UNIQUE INDEX `title_entity_id` ON `titles` (`entity_id`) WHERE entity_id IS NOT NULL;
-- Create index "title_item_id" to table: "titles"
CREATE UNIQUE INDEX `title_item_id` ON `titles` (`item_id`) WHERE item_id IS NOT NULL;
-- Create "title_slots" table
CREATE TABLE `title_slots` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `path` text NOT NULL, `quality_profile_id` integer NOT NULL, `delay_profile_override_id` integer NULL, `monitored` bool NOT NULL DEFAULT (true), `season_folder` bool NULL, `pack_policy_override` json NULL, `title_id` integer NOT NULL, `slot_definition_id` text NOT NULL, `root_folder_id` text NOT NULL, `naming_scheme_id` text NULL, CONSTRAINT `title_slots_titles_title` FOREIGN KEY (`title_id`) REFERENCES `titles` (`id`) ON DELETE CASCADE, CONSTRAINT `title_slots_slot_definitions_slot_definition` FOREIGN KEY (`slot_definition_id`) REFERENCES `slot_definitions` (`id`) ON DELETE RESTRICT, CONSTRAINT `title_slots_root_folders_root_folder` FOREIGN KEY (`root_folder_id`) REFERENCES `root_folders` (`id`) ON DELETE RESTRICT, CONSTRAINT `title_slots_naming_schemes_naming_scheme` FOREIGN KEY (`naming_scheme_id`) REFERENCES `naming_schemes` (`id`) ON DELETE RESTRICT);
-- Create index "titleslot_title_id_slot_definition_id" to table: "title_slots"
CREATE UNIQUE INDEX `titleslot_title_id_slot_definition_id` ON `title_slots` (`title_id`, `slot_definition_id`);
-- Create index "titleslot_slot_definition_id" to table: "title_slots"
CREATE INDEX `titleslot_slot_definition_id` ON `title_slots` (`slot_definition_id`);
-- Create index "titleslot_root_folder_id" to table: "title_slots"
CREATE INDEX `titleslot_root_folder_id` ON `title_slots` (`root_folder_id`);
