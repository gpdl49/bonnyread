-- Add column "item_slot_id" to table: "downloads"
ALTER TABLE `downloads` ADD COLUMN `item_slot_id` integer NULL;
-- Add column "item_id" to table: "movies"
ALTER TABLE `movies` ADD COLUMN `item_id` integer NULL;
-- Add column "catalog_file_id" to table: "media_files"
ALTER TABLE `media_files` ADD COLUMN `catalog_file_id` integer NULL;
