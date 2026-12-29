-- Record the import source's device:inode with each imported file (06-import.md IMP-055).
-- Modify "catalog_files" table
ALTER TABLE "catalog_files" ADD COLUMN "transfer_source_key" character varying NULL;
