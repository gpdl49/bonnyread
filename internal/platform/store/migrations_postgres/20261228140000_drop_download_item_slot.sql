-- bonnyread: D25 tables=downloads: a Download has no slot column; its slots are its targets' slots (D20, DLD-047)
-- Drop column "item_slot_id" from table: "downloads"
ALTER TABLE "downloads" DROP COLUMN "item_slot_id";
