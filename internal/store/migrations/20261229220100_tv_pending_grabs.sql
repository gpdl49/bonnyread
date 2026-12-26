-- Add column "title_slot_id" to table: "grab_decisions"
ALTER TABLE `grab_decisions` ADD COLUMN `title_slot_id` integer NULL;
-- Add column "item_slot_ids" to table: "grab_decisions"
ALTER TABLE `grab_decisions` ADD COLUMN `item_slot_ids` json NULL;
-- Add column "gain_item_slot_ids" to table: "grab_decisions"
ALTER TABLE `grab_decisions` ADD COLUMN `gain_item_slot_ids` json NULL;
-- Create index "grabdecision_title_slot_id_created_at" to table: "grab_decisions"
CREATE INDEX `grabdecision_title_slot_id_created_at` ON `grab_decisions` (`title_slot_id`, `created_at`);
-- Add column "title_slot_id" to table: "pending_grabs"
ALTER TABLE `pending_grabs` ADD COLUMN `title_slot_id` integer NULL;
-- Add column "season_id" to table: "pending_grabs"
ALTER TABLE `pending_grabs` ADD COLUMN `season_id` integer NULL;
-- Add column "item_slot_ids" to table: "pending_grabs"
ALTER TABLE `pending_grabs` ADD COLUMN `item_slot_ids` json NULL;
-- Create index "pendinggrab_title_slot_id_season_id" to table: "pending_grabs"
CREATE INDEX `pendinggrab_title_slot_id_season_id` ON `pending_grabs` (`title_slot_id`, `season_id`);
