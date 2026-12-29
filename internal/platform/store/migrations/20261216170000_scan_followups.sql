-- Add column "quality" to table: "media_files"
ALTER TABLE `media_files` ADD COLUMN `quality` text NOT NULL DEFAULT ('');
-- Add column "light_interval_s" to table: "library_scans"
ALTER TABLE `library_scans` ADD COLUMN `light_interval_s` integer NOT NULL DEFAULT (3600);
