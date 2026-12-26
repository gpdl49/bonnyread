-- Add column "content_hash" to table: "catalog_file_extras"
ALTER TABLE `catalog_file_extras` ADD COLUMN `content_hash` text NULL;
-- Create index "catalogfileextra_path" to table: "catalog_file_extras"
CREATE INDEX `catalogfileextra_path` ON `catalog_file_extras` (`path`);
-- Create "metadata_writer_settings" table
CREATE TABLE `metadata_writer_settings` (`id` text NOT NULL, `enabled` bool NOT NULL DEFAULT (false), `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
