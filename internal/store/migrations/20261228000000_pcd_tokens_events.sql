-- Add column "access_token" to table: "pcd_databases"
ALTER TABLE `pcd_databases` ADD COLUMN `access_token` text NULL;
-- Add column "git_author_name" to table: "pcd_databases"
ALTER TABLE `pcd_databases` ADD COLUMN `git_author_name` text NULL;
-- Add column "git_author_email" to table: "pcd_databases"
ALTER TABLE `pcd_databases` ADD COLUMN `git_author_email` text NULL;
-- Create "pcd_events" table
CREATE TABLE `pcd_events` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `patch_id` integer NULL, `type` text NOT NULL, `detail` json NULL, `at` datetime NOT NULL, `database_id` integer NOT NULL, `pull_id` integer NULL, `entity_id` integer NULL, CONSTRAINT `pcd_events_pcd_databases_database` FOREIGN KEY (`database_id`) REFERENCES `pcd_databases` (`id`) ON DELETE CASCADE, CONSTRAINT `pcd_events_pcd_pulls_pull` FOREIGN KEY (`pull_id`) REFERENCES `pcd_pulls` (`id`) ON DELETE SET NULL, CONSTRAINT `pcd_events_pcd_entities_entity` FOREIGN KEY (`entity_id`) REFERENCES `pcd_entities` (`id`) ON DELETE SET NULL);
-- Create index "pcdevent_database_id_id" to table: "pcd_events"
CREATE INDEX `pcdevent_database_id_id` ON `pcd_events` (`database_id`, `id`);
-- Create index "pcdevent_entity_id" to table: "pcd_events"
CREATE INDEX `pcdevent_entity_id` ON `pcd_events` (`entity_id`);
-- Create index "pcdevent_pull_id" to table: "pcd_events"
CREATE INDEX `pcdevent_pull_id` ON `pcd_events` (`pull_id`);
