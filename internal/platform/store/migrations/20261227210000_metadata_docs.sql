-- Create "metadata_docs" table
CREATE TABLE `metadata_docs` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `source` text NOT NULL, `kind` text NOT NULL, `source_id` text NOT NULL, `doc` json NOT NULL, `doc_hash` blob NULL, `fetched_at` datetime NOT NULL, `hard_expires_at` datetime NULL, `etag` text NULL, `last_modified` text NULL, `status` text NOT NULL DEFAULT ('ok'), `redirect_source` text NULL, `redirect_kind` text NULL, `redirect_id` text NULL, `purged_at` datetime NULL);
-- Create index "metadatadoc_source_kind_source_id" to table: "metadata_docs"
CREATE UNIQUE INDEX `metadatadoc_source_kind_source_id` ON `metadata_docs` (`source`, `kind`, `source_id`);
-- Create index "metadatadoc_source_hard_expires_at" to table: "metadata_docs"
CREATE INDEX `metadatadoc_source_hard_expires_at` ON `metadata_docs` (`source`, `hard_expires_at`);
-- Create "metadata_refreshes" table
CREATE TABLE `metadata_refreshes` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `root_source` text NOT NULL, `root_kind` text NOT NULL, `root_id` text NOT NULL, `policy` text NOT NULL, `priority` text NOT NULL DEFAULT ('due'), `next_due_at` datetime NULL, `terms_deadline` datetime NULL, `last_success_at` datetime NULL, `last_attempt_at` datetime NULL, `failures` integer NOT NULL DEFAULT (0), `entity_id` integer NULL, `item_id` integer NULL, CONSTRAINT `metadata_refreshes_entities_entity` FOREIGN KEY (`entity_id`) REFERENCES `entities` (`id`) ON DELETE CASCADE, CONSTRAINT `metadata_refreshes_items_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE CASCADE, CONSTRAINT `metadata_refresh_owner` CHECK ((entity_id IS NOT NULL) <> (item_id IS NOT NULL)));
-- Create index "metadatarefresh_root_source_root_kind_root_id" to table: "metadata_refreshes"
CREATE UNIQUE INDEX `metadatarefresh_root_source_root_kind_root_id` ON `metadata_refreshes` (`root_source`, `root_kind`, `root_id`);
-- Create index "metadatarefresh_next_due_at_priority" to table: "metadata_refreshes"
CREATE INDEX `metadatarefresh_next_due_at_priority` ON `metadata_refreshes` (`next_due_at`, `priority`);
-- Create index "metadatarefresh_terms_deadline" to table: "metadata_refreshes"
CREATE INDEX `metadatarefresh_terms_deadline` ON `metadata_refreshes` (`terms_deadline`);
-- Create index "metadatarefresh_entity_id" to table: "metadata_refreshes"
CREATE INDEX `metadatarefresh_entity_id` ON `metadata_refreshes` (`entity_id`);
-- Create index "metadatarefresh_item_id" to table: "metadata_refreshes"
CREATE INDEX `metadatarefresh_item_id` ON `metadata_refreshes` (`item_id`);
