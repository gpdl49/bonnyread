-- Modify "catalog_file_extras" table
ALTER TABLE "catalog_file_extras" ADD COLUMN "content_hash" character varying NULL;
-- Create index "catalogfileextra_path" to table: "catalog_file_extras"
CREATE INDEX "catalogfileextra_path" ON "catalog_file_extras" ("path");
-- Create "metadata_writer_settings" table
CREATE TABLE "metadata_writer_settings" ("id" character varying NOT NULL, "enabled" boolean NOT NULL DEFAULT false, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
