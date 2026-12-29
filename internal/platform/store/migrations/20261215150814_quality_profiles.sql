-- Create "blocklists" table
CREATE TABLE `blocklists` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `protocol` text NOT NULL, `indexer_id` text NOT NULL DEFAULT (''), `release_key` text NOT NULL, `title` text NOT NULL, `size_bytes` integer NULL, `reason` text NOT NULL, `movie_id` integer NULL, `download_id` text NULL, `created_at` datetime NOT NULL, `expires_at` datetime NULL);
-- Create index "blocklist_indexer_id_release_key" to table: "blocklists"
CREATE INDEX `blocklist_indexer_id_release_key` ON `blocklists` (`indexer_id`, `release_key`);
-- Create index "blocklist_title" to table: "blocklists"
CREATE INDEX `blocklist_title` ON `blocklists` (`title`);
-- Create index "blocklist_download_id" to table: "blocklists"
CREATE UNIQUE INDEX `blocklist_download_id` ON `blocklists` (`download_id`) WHERE download_id IS NOT NULL;
-- Create "custom_formats" table
CREATE TABLE `custom_formats` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `name` text NOT NULL, `description` text NOT NULL DEFAULT (''), `include_in_rename` bool NOT NULL DEFAULT (false), `origin` text NOT NULL DEFAULT ('local'), `version` integer NOT NULL DEFAULT (1));
-- Create index "custom_formats_name_key" to table: "custom_formats"
CREATE UNIQUE INDEX `custom_formats_name_key` ON `custom_formats` (`name`);
-- Create "custom_format_conditions" table
CREATE TABLE `custom_format_conditions` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `position` integer NOT NULL, `name` text NOT NULL, `type` text NOT NULL, `domain` text NOT NULL DEFAULT ('*'), `negate` bool NOT NULL DEFAULT (false), `required` bool NOT NULL DEFAULT (false), `payload` json NOT NULL, `custom_format_id` integer NOT NULL, CONSTRAINT `custom_format_conditions_custom_formats_custom_format` FOREIGN KEY (`custom_format_id`) REFERENCES `custom_formats` (`id`) ON DELETE CASCADE);
-- Create index "customformatcondition_custom_format_id_name" to table: "custom_format_conditions"
CREATE UNIQUE INDEX `customformatcondition_custom_format_id_name` ON `custom_format_conditions` (`custom_format_id`, `name`);
-- Create "profile_scores" table
CREATE TABLE `profile_scores` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `domain` text NOT NULL DEFAULT ('*'), `score` integer NOT NULL, `quality_profile_id` integer NOT NULL, `custom_format_id` integer NOT NULL, CONSTRAINT `profile_scores_quality_profiles_quality_profile` FOREIGN KEY (`quality_profile_id`) REFERENCES `quality_profiles` (`id`) ON DELETE CASCADE, CONSTRAINT `profile_scores_custom_formats_custom_format` FOREIGN KEY (`custom_format_id`) REFERENCES `custom_formats` (`id`) ON DELETE CASCADE);
-- Create index "profilescore_quality_profile_id_custom_format_id_domain" to table: "profile_scores"
CREATE UNIQUE INDEX `profilescore_quality_profile_id_custom_format_id_domain` ON `profile_scores` (`quality_profile_id`, `custom_format_id`, `domain`);
-- Create index "profilescore_custom_format_id" to table: "profile_scores"
CREATE INDEX `profilescore_custom_format_id` ON `profile_scores` (`custom_format_id`);
-- Create "quality_profiles" table
CREATE TABLE `quality_profiles` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `name` text NOT NULL, `description` text NOT NULL DEFAULT (''), `media_kind` text NOT NULL DEFAULT ('movie'), `family` text NOT NULL DEFAULT ('video'), `origin` text NOT NULL DEFAULT ('local'), `items` json NOT NULL, `cutoff` text NOT NULL, `upgrades_allowed` bool NOT NULL DEFAULT (false), `min_cf_score` integer NOT NULL DEFAULT (0), `upgrade_until_score` integer NOT NULL DEFAULT (0), `upgrade_score_increment` integer NOT NULL DEFAULT (1), `language` text NOT NULL DEFAULT (''), `version` integer NOT NULL DEFAULT (1));
-- Create index "quality_profiles_name_key" to table: "quality_profiles"
CREATE UNIQUE INDEX `quality_profiles_name_key` ON `quality_profiles` (`name`);
-- Create "slot_profiles" table
CREATE TABLE `slot_profiles` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `media_kind` text NOT NULL, `slot` text NOT NULL, `quality_profile_id` integer NOT NULL, CONSTRAINT `slot_profiles_quality_profiles_quality_profile` FOREIGN KEY (`quality_profile_id`) REFERENCES `quality_profiles` (`id`) ON DELETE RESTRICT);
-- Create index "slotprofile_media_kind_slot" to table: "slot_profiles"
CREATE UNIQUE INDEX `slotprofile_media_kind_slot` ON `slot_profiles` (`media_kind`, `slot`);
-- Create index "slotprofile_quality_profile_id" to table: "slot_profiles"
CREATE INDEX `slotprofile_quality_profile_id` ON `slot_profiles` (`quality_profile_id`);
-- Seed the default movie profile, equivalent to the first-live fixture profile:
-- only WEBDL-1080p is allowed and an H.264 release is preferred.
INSERT INTO `quality_profiles` (`id`, `created_at`, `updated_at`, `name`, `description`, `items`, `cutoff`) VALUES (1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'Bonnyread fixture 1080p', 'Default movie profile: 1080p WEB-DL only.', '[{"name":"Unknown","qualities":["Unknown"],"allowed":false},{"name":"WORKPRINT","qualities":["WORKPRINT"],"allowed":false},{"name":"CAM","qualities":["CAM"],"allowed":false},{"name":"TELESYNC","qualities":["TELESYNC"],"allowed":false},{"name":"TELECINE","qualities":["TELECINE"],"allowed":false},{"name":"REGIONAL","qualities":["REGIONAL"],"allowed":false},{"name":"DVDSCR","qualities":["DVDSCR"],"allowed":false},{"name":"SDTV","qualities":["SDTV"],"allowed":false},{"name":"DVD","qualities":["DVD"],"allowed":false},{"name":"DVD-R","qualities":["DVD-R"],"allowed":false},{"name":"WEBDL-480p","qualities":["WEBDL-480p"],"allowed":false},{"name":"WEBRip-480p","qualities":["WEBRip-480p"],"allowed":false},{"name":"Bluray-480p","qualities":["Bluray-480p"],"allowed":false},{"name":"Bluray-576p","qualities":["Bluray-576p"],"allowed":false},{"name":"HDTV-720p","qualities":["HDTV-720p"],"allowed":false},{"name":"WEBDL-720p","qualities":["WEBDL-720p"],"allowed":false},{"name":"WEBRip-720p","qualities":["WEBRip-720p"],"allowed":false},{"name":"Bluray-720p","qualities":["Bluray-720p"],"allowed":false},{"name":"HDTV-1080p","qualities":["HDTV-1080p"],"allowed":false},{"name":"WEBDL-1080p","qualities":["WEBDL-1080p"],"allowed":true},{"name":"WEBRip-1080p","qualities":["WEBRip-1080p"],"allowed":false},{"name":"Bluray-1080p","qualities":["Bluray-1080p"],"allowed":false},{"name":"Remux-1080p","qualities":["Remux-1080p"],"allowed":false},{"name":"HDTV-2160p","qualities":["HDTV-2160p"],"allowed":false},{"name":"WEBDL-2160p","qualities":["WEBDL-2160p"],"allowed":false},{"name":"WEBRip-2160p","qualities":["WEBRip-2160p"],"allowed":false},{"name":"Bluray-2160p","qualities":["Bluray-2160p"],"allowed":false},{"name":"Remux-2160p","qualities":["Remux-2160p"],"allowed":false},{"name":"BR-DISK","qualities":["BR-DISK"],"allowed":false},{"name":"Raw-HD","qualities":["Raw-HD"],"allowed":false}]', 'WEBDL-1080p');
INSERT INTO `custom_formats` (`id`, `created_at`, `updated_at`, `name`, `description`) VALUES (1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'H.264', 'Preferred codec of the default profile.');
INSERT INTO `custom_format_conditions` (`custom_format_id`, `position`, `name`, `type`, `payload`) VALUES (1, 0, 'H.264', 'codec', '{"values":["h264"]}');
INSERT INTO `profile_scores` (`quality_profile_id`, `custom_format_id`, `score`) VALUES (1, 1, 10);
INSERT INTO `slot_profiles` (`created_at`, `updated_at`, `media_kind`, `slot`, `quality_profile_id`) VALUES (CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'movie', '1080p', 1);
