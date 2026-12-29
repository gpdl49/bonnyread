-- Add column "source_provider_id" to table: "role_assignments"
ALTER TABLE `role_assignments` ADD COLUMN `source_provider_id` text NULL;
-- Add column "source_rule_id" to table: "role_assignments"
ALTER TABLE `role_assignments` ADD COLUMN `source_rule_id` text NULL;
-- Add column "oidc_state_key" to table: "identity_settings"
ALTER TABLE `identity_settings` ADD COLUMN `oidc_state_key` blob NULL;
-- Create "group_mapping_rules" table
CREATE TABLE `group_mapping_rules` (`id` text NOT NULL, `provider` text NOT NULL, `oidc_provider_id` text NULL, `position` integer NOT NULL, `claim_value` text NOT NULL, `role` text NOT NULL, `scope` json NULL, PRIMARY KEY (`id`));
-- Create index "groupmappingrule_provider_oidc_provider_id_position" to table: "group_mapping_rules"
CREATE UNIQUE INDEX `groupmappingrule_provider_oidc_provider_id_position` ON `group_mapping_rules` (`provider`, `oidc_provider_id`, `position`);
-- Create "identities" table
CREATE TABLE `identities` (`id` text NOT NULL, `user_id` text NOT NULL, `provider` text NOT NULL, `subject` text NOT NULL, `oidc_provider_id` text NULL, `claims` json NULL, `disabled` bool NOT NULL DEFAULT (false), `created_at` datetime NOT NULL, `last_verified_at` datetime NULL, PRIMARY KEY (`id`));
-- Create index "identity_provider_subject" to table: "identities"
CREATE UNIQUE INDEX `identity_provider_subject` ON `identities` (`provider`, `subject`);
-- Create index "identity_user_id" to table: "identities"
CREATE INDEX `identity_user_id` ON `identities` (`user_id`);
-- Create "oidc_providers" table
CREATE TABLE `oidc_providers` (`id` text NOT NULL, `slug` text NOT NULL, `display_name` text NOT NULL, `issuer` text NOT NULL, `client_id` text NOT NULL, `client_secret` text NULL, `scopes` json NOT NULL, `claim_map` json NOT NULL, `ca_certificates` text NULL, `default_role` text NULL, `default_scope` json NULL, `jit` bool NOT NULL DEFAULT (true), `version` integer NOT NULL DEFAULT (1), `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create index "oidc_providers_slug_key" to table: "oidc_providers"
CREATE UNIQUE INDEX `oidc_providers_slug_key` ON `oidc_providers` (`slug`);
