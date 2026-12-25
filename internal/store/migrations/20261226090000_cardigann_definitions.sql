-- Create "definitions" table
CREATE TABLE `definitions` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `def_id` text NOT NULL, `sha256` text NOT NULL, `body` text NOT NULL, `valid` bool NOT NULL, `meta` json NOT NULL, `set_id` integer NOT NULL, CONSTRAINT `definitions_definition_sets_definitions` FOREIGN KEY (`set_id`) REFERENCES `definition_sets` (`id`) ON DELETE CASCADE);
-- Create index "definition_set_id_def_id" to table: "definitions"
CREATE UNIQUE INDEX `definition_set_id_def_id` ON `definitions` (`set_id`, `def_id`);
-- Create index "definition_sha256" to table: "definitions"
CREATE INDEX `definition_sha256` ON `definitions` (`sha256`);
-- Create index "definition_def_id" to table: "definitions"
CREATE INDEX `definition_def_id` ON `definitions` (`def_id`);
-- Create "definition_feeds" table
CREATE TABLE `definition_feeds` (`id` text NOT NULL, `kind` text NOT NULL, `repo_url` text NOT NULL, `path` text NOT NULL, `schema_version` integer NULL, `ref` text NOT NULL, `follow` bool NOT NULL DEFAULT (false), `precedence` integer NOT NULL DEFAULT (0), `enabled` bool NOT NULL DEFAULT (true), `pinned_commit` text NOT NULL, `pinned_tree` text NOT NULL, `last_checked` datetime NULL, `last_error` text NOT NULL DEFAULT (''), `version` integer NOT NULL DEFAULT (1), `active_set_id` integer NULL, PRIMARY KEY (`id`), CONSTRAINT `definition_feeds_definition_sets_active_set` FOREIGN KEY (`active_set_id`) REFERENCES `definition_sets` (`id`) ON DELETE SET NULL);
-- Create "definition_sets" table
CREATE TABLE `definition_sets` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `feed_id` text NOT NULL, `commit` text NOT NULL, `tree` text NOT NULL, `fetched_at` datetime NOT NULL, `status` text NOT NULL DEFAULT ('staged'), `report` json NOT NULL);
-- Create index "definitionset_feed_id_commit" to table: "definition_sets"
CREATE UNIQUE INDEX `definitionset_feed_id_commit` ON `definition_sets` (`feed_id`, `commit`);
-- Create index "definitionset_feed_id_status" to table: "definition_sets"
CREATE INDEX `definitionset_feed_id_status` ON `definition_sets` (`feed_id`, `status`);
