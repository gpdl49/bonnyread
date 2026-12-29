-- Modify "library_scans" table
ALTER TABLE "library_scans" ADD COLUMN "light_interval_s" bigint NOT NULL DEFAULT 3600;
-- Modify "media_files" table
ALTER TABLE "media_files" ADD COLUMN "quality" character varying NOT NULL DEFAULT '';
