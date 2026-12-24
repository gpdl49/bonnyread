-- Create "tv_pack_placements" table
CREATE TABLE "tv_pack_placements" ("id" uuid NOT NULL, "ordinal" bigint NOT NULL, "root_marker" uuid NOT NULL, "source_path" character varying NOT NULL, "library_path" character varying NOT NULL, "sha256" character varying NOT NULL, "size_bytes" bigint NOT NULL, "item_slot_ids" jsonb NOT NULL, "file_id" bigint NULL, "cleaned" boolean NOT NULL DEFAULT false, "grab_id" character varying NOT NULL, PRIMARY KEY ("id"), CONSTRAINT "tv_pack_placements_tv_pack_grabs_grab" FOREIGN KEY ("grab_id") REFERENCES "tv_pack_grabs" ("id") ON UPDATE NO ACTION ON DELETE RESTRICT);
-- Create index "tvpackplacement_grab_id_library_path" to table: "tv_pack_placements"
CREATE UNIQUE INDEX "tvpackplacement_grab_id_library_path" ON "tv_pack_placements" ("grab_id", "library_path");
-- Create index "tvpackplacement_grab_id_ordinal" to table: "tv_pack_placements"
CREATE UNIQUE INDEX "tvpackplacement_grab_id_ordinal" ON "tv_pack_placements" ("grab_id", "ordinal");
