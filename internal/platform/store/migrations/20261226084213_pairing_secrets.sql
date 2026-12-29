-- Add column "cap" to table: "device_credentials"
ALTER TABLE `device_credentials` ADD COLUMN `cap` json NULL;
-- Create "pairing_secrets" table
CREATE TABLE `pairing_secrets` (`id` text NOT NULL, `purpose` text NOT NULL, `secret_hash` text NOT NULL, `code_hash` text NULL, `user_id` text NULL, `cap` json NULL, `created_at` datetime NOT NULL, `expires_at` datetime NOT NULL, `claimed_at` datetime NULL, `consumed_at` datetime NULL, PRIMARY KEY (`id`));
-- Create index "pairing_secrets_secret_hash_key" to table: "pairing_secrets"
CREATE UNIQUE INDEX `pairing_secrets_secret_hash_key` ON `pairing_secrets` (`secret_hash`);
-- Create index "pairing_secrets_code_hash_key" to table: "pairing_secrets"
CREATE UNIQUE INDEX `pairing_secrets_code_hash_key` ON `pairing_secrets` (`code_hash`);
-- Create index "pairingsecret_expires_at" to table: "pairing_secrets"
CREATE INDEX `pairingsecret_expires_at` ON `pairing_secrets` (`expires_at`);
-- Create index "pairingsecret_purpose_consumed_at" to table: "pairing_secrets"
CREATE INDEX `pairingsecret_purpose_consumed_at` ON `pairing_secrets` (`purpose`, `consumed_at`);
