-- Seeding rules and the unlinked time of a seeding Download
-- (05-downloads.md DLD-096 to DLD-101).
ALTER TABLE `downloads` ADD COLUMN `unlinked_at` datetime NULL;
-- Create "seeding_rules" table
CREATE TABLE `seeding_rules` (`id` text NOT NULL, `name` text NOT NULL, `enabled` bool NOT NULL DEFAULT (true), `priority` integer NOT NULL DEFAULT (0), `scope` json NULL, `max_ratio` real NULL, `min_seed_seconds` integer NOT NULL DEFAULT (0), `max_seed_seconds` integer NULL, `max_inactive_seconds` integer NULL, `unlinked_mode` text NOT NULL DEFAULT ('provenance'), `when_unlinked` text NOT NULL DEFAULT ('keep'), `min_seeders` integer NULL, `unregistered_after_seconds` integer NOT NULL DEFAULT (3600), `action` text NOT NULL DEFAULT ('remove'), `position` integer NOT NULL DEFAULT (0), `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
