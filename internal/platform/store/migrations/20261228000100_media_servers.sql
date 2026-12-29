-- Add column "identity_id" to table: "sessions"
ALTER TABLE `sessions` ADD COLUMN `identity_id` text NULL;
-- Add column "media_server_id" to table: "identities"
ALTER TABLE `identities` ADD COLUMN `media_server_id` text NULL;
-- Create "media_servers" table
CREATE TABLE `media_servers` (`id` text NOT NULL, `kind` text NOT NULL, `name` text NOT NULL, `url` text NOT NULL, `machine_identifier` text NULL, `sign_in_policy` text NOT NULL DEFAULT ('off'), `default_role` text NOT NULL DEFAULT ('requester'), `default_scope` json NULL, `ca_certificates` text NULL, `version` integer NOT NULL DEFAULT (1), `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
