-- Create "definitions" table
CREATE TABLE `definitions` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `def_id` text NOT NULL, `sha256` text NOT NULL, `meta` json NOT NULL, `carried_from` text NULL, `set_id` integer NOT NULL, CONSTRAINT `definitions_definition_sets_definitions` FOREIGN KEY (`set_id`) REFERENCES `definition_sets` (`id`) ON DELETE CASCADE);
-- Create index "definition_set_id_def_id" to table: "definitions"
CREATE UNIQUE INDEX `definition_set_id_def_id` ON `definitions` (`set_id`, `def_id`);
-- Create index "definition_sha256" to table: "definitions"
CREATE INDEX `definition_sha256` ON `definitions` (`sha256`);
-- Create "definition_bodies" table
CREATE TABLE `definition_bodies` (`id` text NOT NULL, `body` text NOT NULL, PRIMARY KEY (`id`));
-- Create "definition_feeds" table
CREATE TABLE `definition_feeds` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `name` text NOT NULL, `kind` text NOT NULL, `repository` text NOT NULL, `path` text NOT NULL, `schema_version` integer NOT NULL, `pinned_commit` text NOT NULL, `pinned_tree` text NOT NULL, `enabled` bool NOT NULL DEFAULT (true), `precedence` integer NOT NULL DEFAULT (0), `proxy_id` text NULL, `last_checked_at` datetime NULL, `last_error` text NOT NULL DEFAULT (''), `version` integer NOT NULL DEFAULT (1));
-- Create index "definition_feeds_name_key" to table: "definition_feeds"
CREATE UNIQUE INDEX `definition_feeds_name_key` ON `definition_feeds` (`name`);
-- Create "definition_sets" table
CREATE TABLE `definition_sets` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `commit` text NOT NULL, `tree` text NOT NULL, `fetched_at` datetime NOT NULL, `activated_at` datetime NULL, `status` text NOT NULL DEFAULT ('staged'), `report` json NOT NULL, `feed_id` integer NOT NULL, CONSTRAINT `definition_sets_definition_feeds_sets` FOREIGN KEY (`feed_id`) REFERENCES `definition_feeds` (`id`) ON DELETE CASCADE);
-- Create index "definitionset_feed_id_commit" to table: "definition_sets"
CREATE UNIQUE INDEX `definitionset_feed_id_commit` ON `definition_sets` (`feed_id`, `commit`);
-- Create index "definitionset_feed_id_status" to table: "definition_sets"
CREATE INDEX `definitionset_feed_id_status` ON `definition_sets` (`feed_id`, `status`);
