-- Add column "enqueued_at" to table: "metadata_refreshes"
ALTER TABLE `metadata_refreshes` ADD COLUMN `enqueued_at` datetime NULL;
-- Create "metadata_source_states" table
CREATE TABLE `metadata_source_states` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `source` text NOT NULL, `credential_id` integer NOT NULL DEFAULT (0), `change_cursor` datetime NULL, `last_polled_at` datetime NULL, `health` text NOT NULL DEFAULT ('ok'), `degraded_reason` text NULL);
-- Create index "metadatasourcestate_source_credential_id" to table: "metadata_source_states"
CREATE UNIQUE INDEX `metadatasourcestate_source_credential_id` ON `metadata_source_states` (`source`, `credential_id`);
