-- Disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- Create "new_sessions" table
CREATE TABLE `new_sessions` (`id` text NOT NULL, `expires_at` datetime NOT NULL, `user_id` text NULL, `principal_version` integer NOT NULL DEFAULT (0), `created_at` datetime NULL, PRIMARY KEY (`id`));
-- Copy rows from old table "sessions" to new temporary table "new_sessions"
INSERT INTO `new_sessions` (`id`, `expires_at`) SELECT `id`, `expires_at` FROM `sessions`;
-- Drop "sessions" table after copying rows
DROP TABLE `sessions`;
-- Rename temporary table "new_sessions" to "sessions"
ALTER TABLE `new_sessions` RENAME TO `sessions`;
-- Create index "session_user_id" to table: "sessions"
CREATE INDEX `session_user_id` ON `sessions` (`user_id`);
-- Create "api_keys" table
CREATE TABLE `api_keys` (`id` text NOT NULL, `user_id` text NOT NULL, `name` text NOT NULL, `secret_hash` blob NOT NULL, `hint` text NOT NULL, `permissions` json NOT NULL, `principal_version` integer NOT NULL, `created_by` text NULL, `created_at` datetime NOT NULL, `last_used_at` datetime NULL, `expires_at` datetime NULL, `revoked_at` datetime NULL, PRIMARY KEY (`id`));
-- Create index "apikey_user_id" to table: "api_keys"
CREATE INDEX `apikey_user_id` ON `api_keys` (`user_id`);
-- Create "audit_events" table
CREATE TABLE `audit_events` (`id` text NOT NULL, `at` datetime NOT NULL, `actor_user_id` text NULL, `actor_credential_id` text NULL, `actor_credential_kind` text NULL, `actor_system` text NULL, `action` text NOT NULL, `operation_id` text NULL, `target_type` text NULL, `target_id` text NULL, `target_name` text NULL, `diff` json NULL, `ip` text NULL, `user_agent` text NULL, `request_id` text NULL, `outcome` text NOT NULL, PRIMARY KEY (`id`));
-- Create index "auditevent_at" to table: "audit_events"
CREATE INDEX `auditevent_at` ON `audit_events` (`at`);
-- Create index "auditevent_actor_user_id_at" to table: "audit_events"
CREATE INDEX `auditevent_actor_user_id_at` ON `audit_events` (`actor_user_id`, `at`);
-- Create index "auditevent_target_type_target_id_at" to table: "audit_events"
CREATE INDEX `auditevent_target_type_target_id_at` ON `audit_events` (`target_type`, `target_id`, `at`);
-- Create "login_challenges" table
CREATE TABLE `login_challenges` (`id` text NOT NULL, `user_id` text NOT NULL, `principal_version` integer NOT NULL, `expires_at` datetime NOT NULL, `attempts` integer NOT NULL DEFAULT (0), PRIMARY KEY (`id`));
-- Create index "loginchallenge_expires_at" to table: "login_challenges"
CREATE INDEX `loginchallenge_expires_at` ON `login_challenges` (`expires_at`);
-- Create "totp_recovery_codes" table
CREATE TABLE `totp_recovery_codes` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `user_id` text NOT NULL, `code_hash` text NOT NULL, `used_at` datetime NULL, `created_at` datetime NOT NULL);
-- Create index "totprecoverycode_user_id_code_hash" to table: "totp_recovery_codes"
CREATE UNIQUE INDEX `totprecoverycode_user_id_code_hash` ON `totp_recovery_codes` (`user_id`, `code_hash`);
-- Create "totp_secrets" table
CREATE TABLE `totp_secrets` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `user_id` text NOT NULL, `secret` blob NOT NULL, `confirmed_at` datetime NULL, `last_used_step` integer NOT NULL DEFAULT (0), `created_at` datetime NOT NULL);
-- Create index "totp_secrets_user_id_key" to table: "totp_secrets"
CREATE UNIQUE INDEX `totp_secrets_user_id_key` ON `totp_secrets` (`user_id`);
-- Create "users" table
CREATE TABLE `users` (`id` text NOT NULL, `kind` text NOT NULL, `username` text NOT NULL, `username_folded` text NOT NULL, `role` text NOT NULL, `permissions` json NULL, `password_hash` text NULL, `disabled` bool NOT NULL DEFAULT (false), `principal_version` integer NOT NULL DEFAULT (1), `created_by` text NULL, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `last_login_at` datetime NULL, PRIMARY KEY (`id`));
-- Create index "users_username_folded_key" to table: "users"
CREATE UNIQUE INDEX `users_username_folded_key` ON `users` (`username_folded`);
-- Enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;
