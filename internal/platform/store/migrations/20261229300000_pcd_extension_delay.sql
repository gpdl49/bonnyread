-- Add columns to "delay_profiles" table
ALTER TABLE `delay_profiles` ADD COLUMN `ddl_delay_seconds` integer NOT NULL DEFAULT (0);
ALTER TABLE `delay_profiles` ADD COLUMN `tags` json NULL;
ALTER TABLE `delay_profiles` ADD COLUMN `slots` json NULL;
-- Add column "delay_profile_id" to table: "quality_profiles"
ALTER TABLE `quality_profiles` ADD COLUMN `delay_profile_id` integer NULL;
