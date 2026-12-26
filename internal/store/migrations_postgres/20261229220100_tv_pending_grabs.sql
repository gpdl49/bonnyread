-- Modify "grab_decisions" table
ALTER TABLE "grab_decisions" ADD COLUMN "title_slot_id" bigint NULL, ADD COLUMN "item_slot_ids" jsonb NULL, ADD COLUMN "gain_item_slot_ids" jsonb NULL;
-- Create index "grabdecision_title_slot_id_created_at" to table: "grab_decisions"
CREATE INDEX "grabdecision_title_slot_id_created_at" ON "grab_decisions" ("title_slot_id", "created_at");
-- Modify "pending_grabs" table
ALTER TABLE "pending_grabs" ADD COLUMN "title_slot_id" bigint NULL, ADD COLUMN "season_id" bigint NULL, ADD COLUMN "item_slot_ids" jsonb NULL;
-- Create index "pendinggrab_title_slot_id_season_id" to table: "pending_grabs"
CREATE INDEX "pendinggrab_title_slot_id_season_id" ON "pending_grabs" ("title_slot_id", "season_id");
