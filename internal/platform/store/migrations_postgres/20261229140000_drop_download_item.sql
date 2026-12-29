-- bonnyread: D25 tables=downloads,download_targets: a Download has no item column; its items are its targets' items (D20, DLD-047)
-- Give any Download without a target one on its item's first slot before the item column goes.
INSERT INTO "download_targets" ("download_id", "item_id", "slot_definition_id", "item_slot_id", "outcome", "media_file_id", "created_at") SELECT d."id", s."item_id", s."slot_definition_id", s."id", CASE WHEN d."phase" = 'imported' THEN 'imported' ELSE 'pending' END, CASE WHEN d."phase" = 'imported' THEN (SELECT min(f."id") FROM "catalog_files" f WHERE f."download_id" = d."id") END, CURRENT_TIMESTAMP FROM "downloads" d JOIN "item_slots" s ON s."id" = (SELECT min(s2."id") FROM "item_slots" s2 WHERE s2."item_id" = d."item_id") WHERE NOT EXISTS (SELECT 1 FROM "download_targets" t WHERE t."download_id" = d."id");
-- Drop index "download_item_id_release_id" from table: "downloads"
DROP INDEX "download_item_id_release_id";
-- Drop column "item_id" from table: "downloads"
ALTER TABLE "downloads" DROP COLUMN "item_id";
