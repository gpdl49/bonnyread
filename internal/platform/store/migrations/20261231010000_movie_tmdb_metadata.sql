-- Add column "pending_image_evictions" to table: "metadata_docs"
ALTER TABLE `metadata_docs` ADD COLUMN `pending_image_evictions` json NULL;
-- Add column "tmdb_metadata" to table: "items"
ALTER TABLE `items` ADD COLUMN `tmdb_metadata` json NULL;
