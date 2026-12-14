-- Create "root_folders" table
CREATE TABLE `root_folders` (`id` text NOT NULL, `path` text NOT NULL, `media_kind` text NOT NULL, `slot_definition_id` text NULL, `marker` uuid NOT NULL, `auto_add` bool NOT NULL DEFAULT (false), `read_only` bool NOT NULL DEFAULT (false), `default_import` bool NOT NULL DEFAULT (false), `legacy_unmarked` bool NOT NULL DEFAULT (false), `import_method` text NOT NULL DEFAULT ('copy'), `verify_hash` bool NOT NULL DEFAULT (true), `version` integer NOT NULL DEFAULT (1), `created_at` datetime NOT NULL, `default_naming_scheme_id` text NULL, PRIMARY KEY (`id`), CONSTRAINT `root_folders_naming_schemes_default_naming_scheme` FOREIGN KEY (`default_naming_scheme_id`) REFERENCES `naming_schemes` (`id`) ON DELETE RESTRICT);
-- Create index "root_folders_path_key" to table: "root_folders"
CREATE UNIQUE INDEX `root_folders_path_key` ON `root_folders` (`path`);
-- Create index "root_folders_marker_key" to table: "root_folders"
CREATE UNIQUE INDEX `root_folders_marker_key` ON `root_folders` (`marker`);
-- Create index "rootfolder_media_kind" to table: "root_folders"
CREATE UNIQUE INDEX `rootfolder_media_kind` ON `root_folders` (`media_kind`) WHERE default_import;
-- Create index "rootfolder_default_naming_scheme_id" to table: "root_folders"
CREATE INDEX `rootfolder_default_naming_scheme_id` ON `root_folders` (`default_naming_scheme_id`);
-- Create "root_folder_bootstraps" table
CREATE TABLE `root_folder_bootstraps` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT);
