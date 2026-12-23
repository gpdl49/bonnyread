-- Add the opt-out for linked OS accounts without rebuilding users.
ALTER TABLE `users` ADD COLUMN `allow_local_pairing` bool NOT NULL DEFAULT (true);
-- Create "device_credentials" table
CREATE TABLE `device_credentials` (`id` text NOT NULL, `user_id` text NOT NULL, `name` text NOT NULL, `secret_hash` blob NOT NULL, `hint` text NOT NULL, `principal_version` integer NOT NULL, `created_at` datetime NOT NULL, `last_used_at` datetime NOT NULL, `revoked_at` datetime NULL, PRIMARY KEY (`id`));
-- Create index "devicecredential_user_id" to table: "device_credentials"
CREATE INDEX `devicecredential_user_id` ON `device_credentials` (`user_id`);
-- Create "local_os_identities" table
CREATE TABLE `local_os_identities` (`id` text NOT NULL, `user_id` text NOT NULL, PRIMARY KEY (`id`));
