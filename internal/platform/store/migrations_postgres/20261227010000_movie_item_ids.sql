-- bonnyread: D25 tables=movies,items,downloads,searches,release_decisions,blocklists,unmapped_files,grab_slots,pending_grabs,grab_decisions: movie_id columns are rewritten in place to movie item ids (RDM-005)
-- A movie that no projecting build has seen gets a bare movie item here;
-- ProjectMovies completes its title, slots and external ids at start.
UPDATE "movies" SET "item_id" = nextval(pg_get_serial_sequence('items', 'id')) WHERE "item_id" IS NULL;
INSERT INTO "items" ("id", "created_at", "updated_at", "kind", "title", "clean_title", "release_at", "release_precision", "runtime_min", "sort_key", "catalog_state") SELECT "item_id", now(), now(), 'movie', "title", lower("title"), make_timestamptz("year"::integer, 1, 1, 0, 0, 0, 'UTC'), 'year', "runtime_minutes", 0, 'complete' FROM "movies" WHERE NOT EXISTS (SELECT 1 FROM "items" WHERE "items"."id" = "movies"."item_id");
-- Movies are never deleted, so a row naming a missing movie is a hand edit.
DELETE FROM "downloads" WHERE NOT EXISTS (SELECT 1 FROM "movies" WHERE "movies"."id" = "downloads"."movie_id");
DELETE FROM "searches" WHERE NOT EXISTS (SELECT 1 FROM "movies" WHERE "movies"."id" = "searches"."movie_id");
DELETE FROM "release_decisions" WHERE NOT EXISTS (SELECT 1 FROM "movies" WHERE "movies"."id" = "release_decisions"."movie_id");
UPDATE "blocklists" SET "movie_id" = NULL WHERE NOT EXISTS (SELECT 1 FROM "movies" WHERE "movies"."id" = "blocklists"."movie_id");
UPDATE "unmapped_files" SET "movie_id" = NULL WHERE NOT EXISTS (SELECT 1 FROM "movies" WHERE "movies"."id" = "unmapped_files"."movie_id");
DROP INDEX "download_movie_id_release_id";
ALTER TABLE "downloads" RENAME COLUMN "movie_id" TO "item_id";
UPDATE "downloads" SET "item_id" = "movies"."item_id" FROM "movies" WHERE "movies"."id" = "downloads"."item_id";
CREATE UNIQUE INDEX "download_item_id_release_id" ON "downloads" ("item_id", "release_id");
ALTER TABLE "searches" RENAME COLUMN "movie_id" TO "item_id";
UPDATE "searches" SET "item_id" = "movies"."item_id" FROM "movies" WHERE "movies"."id" = "searches"."item_id";
ALTER TABLE "blocklists" RENAME COLUMN "movie_id" TO "item_id";
UPDATE "blocklists" SET "item_id" = "movies"."item_id" FROM "movies" WHERE "movies"."id" = "blocklists"."item_id";
ALTER TABLE "unmapped_files" RENAME COLUMN "movie_id" TO "item_id";
UPDATE "unmapped_files" SET "item_id" = "movies"."item_id" FROM "movies" WHERE "movies"."id" = "unmapped_files"."item_id";
-- release_decisions also lists movie ids in item_ids and gain_item_ids.
DROP INDEX "releasedecision_movie_id_slot_created_at";
DROP INDEX "releasedecision_movie_id_id";
ALTER TABLE "release_decisions" RENAME COLUMN "movie_id" TO "item_id";
UPDATE "release_decisions" SET "item_id" = "movies"."item_id", "item_ids" = (SELECT coalesce(jsonb_agg("m"."item_id" ORDER BY "e"."ord"), '[]'::jsonb) FROM jsonb_array_elements_text("release_decisions"."item_ids") WITH ORDINALITY AS "e"("value", "ord") JOIN "movies" AS "m" ON "m"."id" = "e"."value"::bigint), "gain_item_ids" = (SELECT coalesce(jsonb_agg("m"."item_id" ORDER BY "e"."ord"), '[]'::jsonb) FROM jsonb_array_elements_text("release_decisions"."gain_item_ids") WITH ORDINALITY AS "e"("value", "ord") JOIN "movies" AS "m" ON "m"."id" = "e"."value"::bigint) FROM "movies" WHERE "movies"."id" = "release_decisions"."item_id";
CREATE INDEX "releasedecision_item_id_slot_created_at" ON "release_decisions" ("item_id", "slot", "created_at");
CREATE INDEX "releasedecision_item_id_id" ON "release_decisions" ("item_id", "id");
-- The autograb tables move their foreign key from movies to items.
ALTER TABLE "grab_slots" DROP CONSTRAINT "grab_slots_movies_movie";
DROP INDEX "grabslot_movie_id_slot";
ALTER TABLE "grab_slots" RENAME COLUMN "movie_id" TO "item_id";
UPDATE "grab_slots" SET "item_id" = "movies"."item_id" FROM "movies" WHERE "movies"."id" = "grab_slots"."item_id";
ALTER TABLE "grab_slots" ADD CONSTRAINT "grab_slots_items_item" FOREIGN KEY ("item_id") REFERENCES "items" ("id") ON UPDATE NO ACTION ON DELETE CASCADE;
CREATE UNIQUE INDEX "grabslot_item_id_slot" ON "grab_slots" ("item_id", "slot");
ALTER TABLE "pending_grabs" DROP CONSTRAINT "pending_grabs_movies_movie";
DROP INDEX "pendinggrab_movie_id_slot_release_key";
ALTER TABLE "pending_grabs" RENAME COLUMN "movie_id" TO "item_id";
UPDATE "pending_grabs" SET "item_id" = "movies"."item_id" FROM "movies" WHERE "movies"."id" = "pending_grabs"."item_id";
ALTER TABLE "pending_grabs" ADD CONSTRAINT "pending_grabs_items_item" FOREIGN KEY ("item_id") REFERENCES "items" ("id") ON UPDATE NO ACTION ON DELETE CASCADE;
CREATE UNIQUE INDEX "pendinggrab_item_id_slot_release_key" ON "pending_grabs" ("item_id", "slot", "release_key");
ALTER TABLE "grab_decisions" DROP CONSTRAINT "grab_decisions_movies_movie";
DROP INDEX "grabdecision_movie_id_slot_created_at";
ALTER TABLE "grab_decisions" RENAME COLUMN "movie_id" TO "item_id";
UPDATE "grab_decisions" SET "item_id" = "movies"."item_id" FROM "movies" WHERE "movies"."id" = "grab_decisions"."item_id";
ALTER TABLE "grab_decisions" ADD CONSTRAINT "grab_decisions_items_item" FOREIGN KEY ("item_id") REFERENCES "items" ("id") ON UPDATE NO ACTION ON DELETE CASCADE;
CREATE INDEX "grabdecision_item_id_slot_created_at" ON "grab_decisions" ("item_id", "slot", "created_at");
