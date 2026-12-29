-- bonnyread: D25 tables=movies,items,downloads,searches,release_decisions,blocklists,unmapped_files,grab_slots,pending_grabs,grab_decisions: movie_id columns are rewritten in place to movie item ids (RDM-005)
-- A movie that no projecting build has seen gets a bare movie item here;
-- ProjectMovies completes its title, slots and external ids at start.
UPDATE `movies` SET `item_id` = max(coalesce((SELECT max(`id`) FROM `items`), 0), coalesce((SELECT `seq` FROM `sqlite_sequence` WHERE `name` = 'items'), 0)) + `id` WHERE `item_id` IS NULL;
INSERT INTO `items` (`id`, `created_at`, `updated_at`, `kind`, `title`, `clean_title`, `release_at`, `release_precision`, `runtime_min`, `sort_key`, `catalog_state`) SELECT `item_id`, strftime('%Y-%m-%d %H:%M:%S+00:00', 'now'), strftime('%Y-%m-%d %H:%M:%S+00:00', 'now'), 'movie', `title`, lower(`title`), printf('%04d-01-01 00:00:00+00:00', `year`), 'year', `runtime_minutes`, 0, 'complete' FROM `movies` WHERE `item_id` NOT IN (SELECT `id` FROM `items`);
-- Movies are never deleted, so a row naming a missing movie is a hand edit.
DELETE FROM `downloads` WHERE `movie_id` NOT IN (SELECT `id` FROM `movies`);
DELETE FROM `searches` WHERE `movie_id` NOT IN (SELECT `id` FROM `movies`);
DELETE FROM `release_decisions` WHERE `movie_id` NOT IN (SELECT `id` FROM `movies`);
UPDATE `blocklists` SET `movie_id` = NULL WHERE `movie_id` NOT IN (SELECT `id` FROM `movies`);
UPDATE `unmapped_files` SET `movie_id` = NULL WHERE `movie_id` NOT IN (SELECT `id` FROM `movies`);
-- downloads is a parent table (blackhole_states), so it is renamed, not rebuilt.
DROP INDEX `download_movie_id_release_id`;
ALTER TABLE `downloads` RENAME COLUMN `movie_id` TO `item_id`;
UPDATE `downloads` SET `item_id` = (SELECT `item_id` FROM `movies` WHERE `movies`.`id` = `downloads`.`item_id`);
CREATE UNIQUE INDEX `download_item_id_release_id` ON `downloads` (`item_id`, `release_id`);
ALTER TABLE `searches` RENAME COLUMN `movie_id` TO `item_id`;
UPDATE `searches` SET `item_id` = (SELECT `item_id` FROM `movies` WHERE `movies`.`id` = `searches`.`item_id`);
ALTER TABLE `blocklists` RENAME COLUMN `movie_id` TO `item_id`;
UPDATE `blocklists` SET `item_id` = (SELECT `item_id` FROM `movies` WHERE `movies`.`id` = `blocklists`.`item_id`) WHERE `item_id` IS NOT NULL;
ALTER TABLE `unmapped_files` RENAME COLUMN `movie_id` TO `item_id`;
UPDATE `unmapped_files` SET `item_id` = (SELECT `item_id` FROM `movies` WHERE `movies`.`id` = `unmapped_files`.`item_id`) WHERE `item_id` IS NOT NULL;
-- release_decisions also lists movie ids in item_ids and gain_item_ids.
DROP INDEX `releasedecision_movie_id_slot_created_at`;
DROP INDEX `releasedecision_movie_id_id`;
ALTER TABLE `release_decisions` RENAME COLUMN `movie_id` TO `item_id`;
UPDATE `release_decisions` SET `item_id` = (SELECT `item_id` FROM `movies` WHERE `movies`.`id` = `release_decisions`.`item_id`), `item_ids` = (SELECT json_group_array(`item_id`) FROM (SELECT `m`.`item_id` FROM json_each(`release_decisions`.`item_ids`) AS `e` JOIN `movies` AS `m` ON `m`.`id` = `e`.`value` ORDER BY `e`.`key`)), `gain_item_ids` = (SELECT json_group_array(`item_id`) FROM (SELECT `m`.`item_id` FROM json_each(`release_decisions`.`gain_item_ids`) AS `e` JOIN `movies` AS `m` ON `m`.`id` = `e`.`value` ORDER BY `e`.`key`));
CREATE INDEX `releasedecision_item_id_slot_created_at` ON `release_decisions` (`item_id`, `slot`, `created_at`);
CREATE INDEX `releasedecision_item_id_id` ON `release_decisions` (`item_id`, `id`);
-- The autograb tables reference movies by foreign key and are no parents,
-- so they are rebuilt with a foreign key to items.
CREATE TABLE `new_grab_slots` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `slot` text NOT NULL, `version` integer NOT NULL DEFAULT (1), `item_id` integer NOT NULL, CONSTRAINT `grab_slots_items_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE CASCADE);
INSERT INTO `new_grab_slots` (`id`, `slot`, `version`, `item_id`) SELECT `g`.`id`, `g`.`slot`, `g`.`version`, `m`.`item_id` FROM `grab_slots` AS `g` JOIN `movies` AS `m` ON `m`.`id` = `g`.`movie_id`;
DROP TABLE `grab_slots`;
ALTER TABLE `new_grab_slots` RENAME TO `grab_slots`;
CREATE UNIQUE INDEX `grabslot_item_id_slot` ON `grab_slots` (`item_id`, `slot`);
CREATE TABLE `new_pending_grabs` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `slot` text NOT NULL, `release_key` text NOT NULL, `indexer_id` text NOT NULL, `title` text NOT NULL, `release` json NOT NULL, `source` text NOT NULL, `reason` text NOT NULL, `reason_params` json NULL, `first_seen_at` datetime NOT NULL, `window_start` datetime NOT NULL, `due_at` datetime NOT NULL, `expires_at` datetime NULL, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `item_id` integer NOT NULL, CONSTRAINT `pending_grabs_items_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE CASCADE);
INSERT INTO `new_pending_grabs` (`id`, `slot`, `release_key`, `indexer_id`, `title`, `release`, `source`, `reason`, `reason_params`, `first_seen_at`, `window_start`, `due_at`, `expires_at`, `created_at`, `updated_at`, `item_id`) SELECT `p`.`id`, `p`.`slot`, `p`.`release_key`, `p`.`indexer_id`, `p`.`title`, `p`.`release`, `p`.`source`, `p`.`reason`, `p`.`reason_params`, `p`.`first_seen_at`, `p`.`window_start`, `p`.`due_at`, `p`.`expires_at`, `p`.`created_at`, `p`.`updated_at`, `m`.`item_id` FROM `pending_grabs` AS `p` JOIN `movies` AS `m` ON `m`.`id` = `p`.`movie_id`;
DROP TABLE `pending_grabs`;
ALTER TABLE `new_pending_grabs` RENAME TO `pending_grabs`;
CREATE UNIQUE INDEX `pendinggrab_item_id_slot_release_key` ON `pending_grabs` (`item_id`, `slot`, `release_key`);
CREATE INDEX `pendinggrab_due_at` ON `pending_grabs` (`due_at`);
CREATE TABLE `new_grab_decisions` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `slot` text NOT NULL, `release_key` text NOT NULL, `indexer_id` text NOT NULL, `title` text NOT NULL, `protocol` text NOT NULL, `source` text NOT NULL, `verdict` text NOT NULL, `codes` json NOT NULL, `findings` json NOT NULL, `quality` text NOT NULL DEFAULT (''), `score` integer NOT NULL DEFAULT (0), `rank_key` json NULL, `profile_id` integer NULL, `profile_version` integer NULL, `slot_version` integer NOT NULL, `until` datetime NULL, `download_id` text NULL, `created_at` datetime NOT NULL, `item_id` integer NOT NULL, CONSTRAINT `grab_decisions_items_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE CASCADE);
INSERT INTO `new_grab_decisions` (`id`, `slot`, `release_key`, `indexer_id`, `title`, `protocol`, `source`, `verdict`, `codes`, `findings`, `quality`, `score`, `rank_key`, `profile_id`, `profile_version`, `slot_version`, `until`, `download_id`, `created_at`, `item_id`) SELECT `d`.`id`, `d`.`slot`, `d`.`release_key`, `d`.`indexer_id`, `d`.`title`, `d`.`protocol`, `d`.`source`, `d`.`verdict`, `d`.`codes`, `d`.`findings`, `d`.`quality`, `d`.`score`, `d`.`rank_key`, `d`.`profile_id`, `d`.`profile_version`, `d`.`slot_version`, `d`.`until`, `d`.`download_id`, `d`.`created_at`, `m`.`item_id` FROM `grab_decisions` AS `d` JOIN `movies` AS `m` ON `m`.`id` = `d`.`movie_id`;
DROP TABLE `grab_decisions`;
ALTER TABLE `new_grab_decisions` RENAME TO `grab_decisions`;
CREATE INDEX `grabdecision_item_id_slot_created_at` ON `grab_decisions` (`item_id`, `slot`, `created_at`);
CREATE INDEX `grabdecision_release_key` ON `grab_decisions` (`release_key`);
CREATE INDEX `grabdecision_created_at` ON `grab_decisions` (`created_at`);
