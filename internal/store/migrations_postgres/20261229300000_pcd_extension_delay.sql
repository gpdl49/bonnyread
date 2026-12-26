-- Modify "delay_profiles" table
ALTER TABLE "delay_profiles" ADD COLUMN "ddl_delay_seconds" bigint NOT NULL DEFAULT 0, ADD COLUMN "tags" jsonb NULL, ADD COLUMN "slots" jsonb NULL;
-- Modify "quality_profiles" table
ALTER TABLE "quality_profiles" ADD COLUMN "delay_profile_id" bigint NULL;
