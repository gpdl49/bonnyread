-- Add Cardigann definition and settings columns without rebuilding the referenced table.
ALTER TABLE `indexers` ADD COLUMN `definition_id` text NOT NULL DEFAULT ('');
ALTER TABLE `indexers` ADD COLUMN `settings` json NULL;
