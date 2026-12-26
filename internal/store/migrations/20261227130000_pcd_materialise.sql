-- Add column "pcd_entity_id" to table: "custom_formats"
ALTER TABLE `custom_formats` ADD COLUMN `pcd_entity_id` integer NULL;
-- Create index "customformat_pcd_entity_id" to table: "custom_formats"
CREATE INDEX `customformat_pcd_entity_id` ON `custom_formats` (`pcd_entity_id`);
-- Add column "pcd_entity_id" to table: "quality_profiles"
ALTER TABLE `quality_profiles` ADD COLUMN `pcd_entity_id` integer NULL;
-- Create index "qualityprofile_pcd_entity_id" to table: "quality_profiles"
CREATE INDEX `qualityprofile_pcd_entity_id` ON `quality_profiles` (`pcd_entity_id`);
-- Add column "origin" to table: "delay_profiles"
ALTER TABLE `delay_profiles` ADD COLUMN `origin` text NOT NULL DEFAULT ('local');
-- Add column "pcd_entity_id" to table: "delay_profiles"
ALTER TABLE `delay_profiles` ADD COLUMN `pcd_entity_id` integer NULL;
-- Create index "delayprofile_pcd_entity_id" to table: "delay_profiles"
CREATE INDEX `delayprofile_pcd_entity_id` ON `delay_profiles` (`pcd_entity_id`);
