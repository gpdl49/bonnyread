-- PCD identity and patch storage (07-profiles §4). Additive: new tables only.
-- Create "pcd_databases" table
CREATE TABLE `pcd_databases` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `name` text NOT NULL, `short_name` text NOT NULL, `kind` text NOT NULL, `conflict_strategy` text NOT NULL DEFAULT ('override'), `writable` bool NOT NULL DEFAULT (false));
-- Create index "pcd_databases_name_key" to table: "pcd_databases"
CREATE UNIQUE INDEX `pcd_databases_name_key` ON `pcd_databases` (`name`);
-- Create index "pcd_databases_short_name_key" to table: "pcd_databases"
CREATE UNIQUE INDEX `pcd_databases_short_name_key` ON `pcd_databases` (`short_name`);
-- Create "pcd_entities" table
CREATE TABLE `pcd_entities` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `kind` text NOT NULL, `name` text NOT NULL, `name_fold` text NOT NULL, `origin` text NOT NULL DEFAULT ('upstream'), `upstream_present` bool NOT NULL DEFAULT (true), `revision` integer NOT NULL DEFAULT (1), `upstream_doc` text NULL, `database_id` integer NOT NULL, CONSTRAINT `pcd_entities_pcd_databases_database` FOREIGN KEY (`database_id`) REFERENCES `pcd_databases` (`id`) ON DELETE RESTRICT);
-- Create index "pcdentity_database_id_kind_name" to table: "pcd_entities"
CREATE UNIQUE INDEX `pcdentity_database_id_kind_name` ON `pcd_entities` (`database_id`, `kind`, `name`);
-- Create index "pcdentity_database_id_kind_name_fold" to table: "pcd_entities"
CREATE INDEX `pcdentity_database_id_kind_name_fold` ON `pcd_entities` (`database_id`, `kind`, `name_fold`);
-- Create "pcd_patches" table
CREATE TABLE `pcd_patches` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `layer` text NOT NULL, `op` text NOT NULL, `path` text NOT NULL, `base` text NULL, `value` text NULL, `state` text NOT NULL DEFAULT ('active'), `conflict_reason` text NULL, `pending_upstream` text NULL, `local_only` bool NOT NULL DEFAULT (false), `updated_at` datetime NOT NULL, `entity_id` integer NOT NULL, `author_id` text NULL, CONSTRAINT `pcd_patches_pcd_entities_entity` FOREIGN KEY (`entity_id`) REFERENCES `pcd_entities` (`id`) ON DELETE CASCADE, CONSTRAINT `pcd_patches_users_author` FOREIGN KEY (`author_id`) REFERENCES `users` (`id`) ON DELETE SET NULL);
-- Create index "pcdpatch_entity_id_layer_path" to table: "pcd_patches"
CREATE UNIQUE INDEX `pcdpatch_entity_id_layer_path` ON `pcd_patches` (`entity_id`, `layer`, `path`);
-- Create index "pcdpatch_state" to table: "pcd_patches"
CREATE INDEX `pcdpatch_state` ON `pcd_patches` (`state`);
-- Create index "pcdpatch_author_id" to table: "pcd_patches"
CREATE INDEX `pcdpatch_author_id` ON `pcd_patches` (`author_id`);
