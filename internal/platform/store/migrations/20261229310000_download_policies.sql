-- bonnyread: D25 tables=download_policies,download_policy_settings,file_content_policies: seed the DLD-059 default download policies and file-content policies
-- Download policy engine (05-downloads.md §8, §9): the DLD-051 clocks on
-- "downloads", DownloadPolicy, its global settings, FileContentPolicy,
-- DownloadEvent and DownloadFile, and the DLD-059 default policy set.
-- Plain ALTERs: a table rebuild would cascade into download_targets inside
-- the migration transaction.
ALTER TABLE `downloads` ADD COLUMN `metadata_seconds` integer NOT NULL DEFAULT (0);
ALTER TABLE `downloads` ADD COLUMN `slow_seconds` integer NOT NULL DEFAULT (0);
ALTER TABLE `downloads` ADD COLUMN `slow_eta_seconds` integer NOT NULL DEFAULT (0);
ALTER TABLE `downloads` ADD COLUMN `unregistered_seconds` integer NOT NULL DEFAULT (0);
ALTER TABLE `downloads` ADD COLUMN `no_seeders_seconds` integer NOT NULL DEFAULT (0);
ALTER TABLE `downloads` ADD COLUMN `speed_window` json NULL;
ALTER TABLE `downloads` ADD COLUMN `policy_episodes` json NULL;
ALTER TABLE `downloads` ADD COLUMN `stopped_by_policy` bool NOT NULL DEFAULT (false);
ALTER TABLE `downloads` ADD COLUMN `blocked_since` datetime NULL;
-- Create "download_events" table
CREATE TABLE `download_events` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `at` datetime NOT NULL, `type` text NOT NULL, `reason` text NULL, `detail` text NULL, `actor` text NOT NULL DEFAULT ('system'), `user_id` text NULL, `data` json NULL, `download_id` text NOT NULL, CONSTRAINT `download_events_downloads_events` FOREIGN KEY (`download_id`) REFERENCES `downloads` (`id`) ON DELETE CASCADE);
-- Create index "downloadevent_download_id_at" to table: "download_events"
CREATE INDEX `downloadevent_download_id_at` ON `download_events` (`download_id`, `at`);
-- Create "download_files" table
CREATE TABLE `download_files` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `idx` integer NOT NULL, `path` text NOT NULL, `size` integer NOT NULL DEFAULT (0), `verdict` text NOT NULL DEFAULT ('allow'), `class` text NOT NULL DEFAULT ('other'), `download_id` text NOT NULL, CONSTRAINT `download_files_downloads_files` FOREIGN KEY (`download_id`) REFERENCES `downloads` (`id`) ON DELETE CASCADE);
-- Create index "downloadfile_download_id_idx" to table: "download_files"
CREATE UNIQUE INDEX `downloadfile_download_id_idx` ON `download_files` (`download_id`, `idx`);
-- Create "download_policies" table
CREATE TABLE `download_policies` (`id` text NOT NULL, `name` text NOT NULL, `enabled` bool NOT NULL DEFAULT (true), `priority` integer NOT NULL DEFAULT (0), `condition` text NOT NULL, `scope` json NULL, `after_seconds` integer NOT NULL, `params` json NULL, `action` text NOT NULL, `action_params` json NULL, `simulate` bool NOT NULL DEFAULT (false), `position` integer NOT NULL DEFAULT (0), `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create index "downloadpolicy_condition_enabled" to table: "download_policies"
CREATE INDEX `downloadpolicy_condition_enabled` ON `download_policies` (`condition`, `enabled`);
-- Create "download_policy_settings" table
CREATE TABLE `download_policy_settings` (`id` text NOT NULL, `simulate` bool NOT NULL DEFAULT (false), `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create "file_content_policies" table
CREATE TABLE `file_content_policies` (`id` text NOT NULL, `mode` text NOT NULL DEFAULT ('denylist'), `rules` json NULL, `source_url` text NULL, `refresh_seconds` integer NOT NULL DEFAULT (0), `on_blocked` text NOT NULL DEFAULT ('skip_files'), `push_to_client` bool NOT NULL DEFAULT (false), `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Seed the DLD-059 default policies [OPN-012]. The no-progress thresholds take
-- the torrent client's stall settings when one is configured.
INSERT INTO `download_policies` (`id`, `name`, `enabled`, `priority`, `condition`, `scope`, `after_seconds`, `params`, `action`, `action_params`, `simulate`, `position`, `created_at`, `updated_at`)
SELECT 'default-metadata', 'Magnet metadata stuck', true, 100, 'metadata', '{"protocols":["torrent"],"privacy":"any"}', 3600, NULL, 'fail', '{"blocklist":true,"search":true}', false, 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `download_policies` WHERE `id` = 'default-metadata');
INSERT INTO `download_policies` (`id`, `name`, `enabled`, `priority`, `condition`, `scope`, `after_seconds`, `params`, `action`, `action_params`, `simulate`, `position`, `created_at`, `updated_at`)
SELECT 'default-no-progress-public', 'Public torrent stalled', true, 100, 'no_progress', '{"protocols":["torrent"],"privacy":"public"}', COALESCE((SELECT `stall_public_seconds` FROM `torrent_clients` ORDER BY `id` LIMIT 1), 21600), '{"minProgressBytes":52428800}', 'fail', '{"blocklist":true,"search":true,"clientDisposition":"remove_data"}', false, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `download_policies` WHERE `id` = 'default-no-progress-public');
INSERT INTO `download_policies` (`id`, `name`, `enabled`, `priority`, `condition`, `scope`, `after_seconds`, `params`, `action`, `action_params`, `simulate`, `position`, `created_at`, `updated_at`)
SELECT 'default-no-progress-private', 'Private torrent stalled', true, 90, 'no_progress', '{"protocols":["torrent"],"privacy":"private"}', COALESCE((SELECT `stall_private_seconds` FROM `torrent_clients` ORDER BY `id` LIMIT 1), 86400), '{"minProgressBytes":52428800}', 'fail', '{"blocklist":true,"search":true,"clientDisposition":"keep"}', false, 2, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `download_policies` WHERE `id` = 'default-no-progress-private');
INSERT INTO `download_policies` (`id`, `name`, `enabled`, `priority`, `condition`, `scope`, `after_seconds`, `params`, `action`, `action_params`, `simulate`, `position`, `created_at`, `updated_at`)
SELECT 'default-unregistered', 'Unregistered while downloading', true, 100, 'unregistered', '{"protocols":["torrent"]}', 3600, NULL, 'fail', '{"blocklist":true,"search":true}', false, 3, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `download_policies` WHERE `id` = 'default-unregistered');
INSERT INTO `download_policies` (`id`, `name`, `enabled`, `priority`, `condition`, `scope`, `after_seconds`, `params`, `action`, `action_params`, `simulate`, `position`, `created_at`, `updated_at`)
SELECT 'default-slow-speed', 'Slow download', false, 50, 'slow_speed', '{"protocols":["torrent","usenet"]}', 7200, '{"minSpeed":102400,"windowSeconds":600,"ignoreWhenAltSpeed":true}', 'notify', NULL, false, 4, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `download_policies` WHERE `id` = 'default-slow-speed');
INSERT INTO `download_policies` (`id`, `name`, `enabled`, `priority`, `condition`, `scope`, `after_seconds`, `params`, `action`, `action_params`, `simulate`, `position`, `created_at`, `updated_at`)
SELECT 'default-slow-eta', 'Long ETA', false, 50, 'slow_eta', '{"protocols":["torrent","usenet"]}', 7200, '{"maxEta":172800}', 'notify', NULL, false, 5, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `download_policies` WHERE `id` = 'default-slow-eta');
INSERT INTO `download_policies` (`id`, `name`, `enabled`, `priority`, `condition`, `scope`, `after_seconds`, `params`, `action`, `action_params`, `simulate`, `position`, `created_at`, `updated_at`)
SELECT 'default-blackhole-max-age', 'Blackhole download not picked up', true, 100, 'max_age', '{"blackhole":true}', 604800, NULL, 'notify', NULL, false, 6, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `download_policies` WHERE `id` = 'default-blackhole-max-age');
INSERT INTO `download_policies` (`id`, `name`, `enabled`, `priority`, `condition`, `scope`, `after_seconds`, `params`, `action`, `action_params`, `simulate`, `position`, `created_at`, `updated_at`)
SELECT 'default-import-blocked-needs-user', 'Import needs the user', true, 100, 'import_blocked', '{}', 0, '{"reasonClass":"needs_user"}', 'notify', NULL, false, 7, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `download_policies` WHERE `id` = 'default-import-blocked-needs-user');
INSERT INTO `download_policy_settings` (`id`, `simulate`, `updated_at`) SELECT 'global', false, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `download_policy_settings` WHERE `id` = 'global');
INSERT INTO `file_content_policies` (`id`, `mode`, `rules`, `refresh_seconds`, `on_blocked`, `push_to_client`, `updated_at`)
SELECT 'movie', 'denylist', '["*.lnk","*.scr","*.zipx","*.arj","*sample*.exe","regex:(?i)\\.(mkv|mp4|avi)\\.(exe|scr|bat|cmd|lnk)$"]', 0, 'skip_files', false, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `file_content_policies` WHERE `id` = 'movie');
INSERT INTO `file_content_policies` (`id`, `mode`, `rules`, `refresh_seconds`, `on_blocked`, `push_to_client`, `updated_at`)
SELECT 'tv', 'denylist', '["*.lnk","*.scr","*.zipx","*.arj","*sample*.exe","regex:(?i)\\.(mkv|mp4|avi)\\.(exe|scr|bat|cmd|lnk)$"]', 0, 'skip_files', false, CURRENT_TIMESTAMP
WHERE NOT EXISTS (SELECT 1 FROM `file_content_policies` WHERE `id` = 'tv');
