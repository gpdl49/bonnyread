-- Extraction staging and the external processing hold (05-downloads.md §10,
-- §11): the staging and hold columns on "downloads" and ProcessingRule.
-- Plain ALTERs: a table rebuild would cascade into download_targets inside
-- the migration transaction.
ALTER TABLE `downloads` ADD COLUMN `output_path` text NULL;
ALTER TABLE `downloads` ADD COLUMN `staging_path` text NULL;
ALTER TABLE `downloads` ADD COLUMN `extract_attempts` integer NOT NULL DEFAULT (0);
ALTER TABLE `downloads` ADD COLUMN `processing_rule_id` text NULL;
ALTER TABLE `downloads` ADD COLUMN `processing_at` datetime NULL;
ALTER TABLE `downloads` ADD COLUMN `processing_deadline` datetime NULL;
ALTER TABLE `downloads` ADD COLUMN `processing_files` json NULL;
-- Create "processing_rules" table
CREATE TABLE `processing_rules` (`id` text NOT NULL, `name` text NOT NULL, `enabled` bool NOT NULL DEFAULT (true), `priority` integer NOT NULL DEFAULT (0), `scope` json NULL, `timeout_seconds` integer NOT NULL DEFAULT (21600), `on_timeout` text NOT NULL DEFAULT ('import_blocked'), `on_failed` text NOT NULL DEFAULT ('import_blocked'), `position` integer NOT NULL DEFAULT (0), `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create index "processingrule_enabled" to table: "processing_rules"
CREATE INDEX `processingrule_enabled` ON `processing_rules` (`enabled`);
