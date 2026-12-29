-- Record the import source's device:inode with each imported file (06-import.md IMP-055).
-- Add column "transfer_source_key" to table: "catalog_files"
ALTER TABLE `catalog_files` ADD COLUMN `transfer_source_key` text NULL;
