-- Modify "downloads" table
ALTER TABLE "downloads" ADD COLUMN "item_slot_id" bigint NULL;
-- Modify "media_files" table
ALTER TABLE "media_files" ADD COLUMN "catalog_file_id" bigint NULL;
-- Modify "movies" table
ALTER TABLE "movies" ADD COLUMN "item_id" bigint NULL;
