-- Modify "custom_formats" table
ALTER TABLE "custom_formats" ADD COLUMN "pcd_entity_id" bigint NULL;
-- Create index "customformat_pcd_entity_id" to table: "custom_formats"
CREATE INDEX "customformat_pcd_entity_id" ON "custom_formats" ("pcd_entity_id");
-- Modify "delay_profiles" table
ALTER TABLE "delay_profiles" ADD COLUMN "origin" character varying NOT NULL DEFAULT 'local', ADD COLUMN "pcd_entity_id" bigint NULL;
-- Create index "delayprofile_pcd_entity_id" to table: "delay_profiles"
CREATE INDEX "delayprofile_pcd_entity_id" ON "delay_profiles" ("pcd_entity_id");
-- Modify "quality_profiles" table
ALTER TABLE "quality_profiles" ADD COLUMN "pcd_entity_id" bigint NULL;
-- Create index "qualityprofile_pcd_entity_id" to table: "quality_profiles"
CREATE INDEX "qualityprofile_pcd_entity_id" ON "quality_profiles" ("pcd_entity_id");
