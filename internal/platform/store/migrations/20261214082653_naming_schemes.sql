-- Disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- Create "new_extra_files" table
CREATE TABLE `new_extra_files` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `media_file_id` integer NOT NULL, `path` text NOT NULL, `kind` text NOT NULL, `managed` bool NOT NULL, `language` text NOT NULL DEFAULT (''), `forced` bool NOT NULL DEFAULT (false), `hearing_impaired` bool NOT NULL DEFAULT (false));
-- Copy rows from old table "extra_files" to new temporary table "new_extra_files"
INSERT INTO `new_extra_files` (`id`, `media_file_id`, `path`, `kind`, `managed`) SELECT `id`, `media_file_id`, `path`, `kind`, `managed` FROM `extra_files`;
-- Drop "extra_files" table after copying rows
DROP TABLE `extra_files`;
-- Rename temporary table "new_extra_files" to "extra_files"
ALTER TABLE `new_extra_files` RENAME TO `extra_files`;
-- Create index "extrafile_media_file_id_path" to table: "extra_files"
CREATE UNIQUE INDEX `extrafile_media_file_id_path` ON `extra_files` (`media_file_id`, `path`);
-- Create "naming_assignments" table
CREATE TABLE `naming_assignments` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `scope` text NOT NULL, `scope_ref` text NOT NULL, `scheme_id` text NOT NULL, `updated_at` datetime NOT NULL);
-- Create index "namingassignment_scope_scope_ref" to table: "naming_assignments"
CREATE UNIQUE INDEX `namingassignment_scope_scope_ref` ON `naming_assignments` (`scope`, `scope_ref`);
-- Create index "namingassignment_scheme_id" to table: "naming_assignments"
CREATE INDEX `namingassignment_scheme_id` ON `naming_assignments` (`scheme_id`);
-- Create "naming_schemes" table
CREATE TABLE `naming_schemes` (`id` text NOT NULL, `kind` text NOT NULL, `name` text NOT NULL, `templates` json NOT NULL, `options` json NOT NULL, `source_preset` json NULL, `version` integer NOT NULL DEFAULT (1), `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create index "namingscheme_kind_name" to table: "naming_schemes"
CREATE UNIQUE INDEX `namingscheme_kind_name` ON `naming_schemes` (`kind`, `name`);
-- Enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;
