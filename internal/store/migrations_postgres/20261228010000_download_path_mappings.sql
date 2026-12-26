-- Create "download_path_mappings" table
CREATE TABLE "download_path_mappings" ("id" character varying NOT NULL, "client" character varying NOT NULL, "position" bigint NOT NULL, "remote_prefix" character varying NOT NULL, "local_prefix" character varying NOT NULL, PRIMARY KEY ("id"));
-- Create index "downloadpathmapping_client_position" to table: "download_path_mappings"
CREATE UNIQUE INDEX "downloadpathmapping_client_position" ON "download_path_mappings" ("client", "position");
-- Create index "downloadpathmapping_client_remote_prefix" to table: "download_path_mappings"
CREATE UNIQUE INDEX "downloadpathmapping_client_remote_prefix" ON "download_path_mappings" ("client", "remote_prefix");
-- Create index "downloadpathmapping_client_local_prefix" to table: "download_path_mappings"
CREATE UNIQUE INDEX "downloadpathmapping_client_local_prefix" ON "download_path_mappings" ("client", "local_prefix");
