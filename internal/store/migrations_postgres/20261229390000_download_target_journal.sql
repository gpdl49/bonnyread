-- Modify "download_targets" table
ALTER TABLE "download_targets" ADD COLUMN "root_folder_id" character varying NULL, ADD COLUMN "library_path" character varying NULL;
