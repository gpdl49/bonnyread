-- Create "plugins" table
CREATE TABLE `plugins` (`id` text NOT NULL, `plugin_id` text NOT NULL, `version` text NOT NULL, `abi` integer NOT NULL, `kind` text NOT NULL, `manifest` blob NOT NULL, `sha256` text NOT NULL, `wasm` blob NOT NULL, `signature` blob NULL, `source` text NOT NULL, `granted` blob NULL, `pending_grants` blob NULL, `enabled` bool NOT NULL DEFAULT (false), `disabled_reason` text NULL, `disabled_at` datetime NULL, `installed_by` text NOT NULL DEFAULT (''), `installed_at` datetime NOT NULL, `revision` integer NOT NULL DEFAULT (1), `signer_key_id` text NULL, PRIMARY KEY (`id`), CONSTRAINT `plugins_plugin_trust_keys_signer` FOREIGN KEY (`signer_key_id`) REFERENCES `plugin_trust_keys` (`id`) ON DELETE SET NULL);
-- Create index "plugin_plugin_id_version" to table: "plugins"
CREATE UNIQUE INDEX `plugin_plugin_id_version` ON `plugins` (`plugin_id`, `version`);
-- Create index "plugin_plugin_id_enabled" to table: "plugins"
CREATE INDEX `plugin_plugin_id_enabled` ON `plugins` (`plugin_id`, `enabled`);
-- Create index "plugin_signer_key_id" to table: "plugins"
CREATE INDEX `plugin_signer_key_id` ON `plugins` (`signer_key_id`);
-- Create "plugin_kvs" table
CREATE TABLE `plugin_kvs` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `owner_type` text NOT NULL, `owner_id` text NOT NULL, `key` text NOT NULL, `value` blob NOT NULL, `expires_at_ms` integer NOT NULL DEFAULT (0));
-- Create index "pluginkv_owner_type_owner_id_key" to table: "plugin_kvs"
CREATE UNIQUE INDEX `pluginkv_owner_type_owner_id_key` ON `plugin_kvs` (`owner_type`, `owner_id`, `key`);
-- Create index "pluginkv_expires_at_ms" to table: "plugin_kvs"
CREATE INDEX `pluginkv_expires_at_ms` ON `plugin_kvs` (`expires_at_ms`);
-- Create "plugin_trust_keys" table
CREATE TABLE `plugin_trust_keys` (`id` text NOT NULL, `name` text NOT NULL, `key_id` text NOT NULL, `public_key` text NOT NULL, `added_by` text NOT NULL DEFAULT (''), `added_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create index "plugin_trust_keys_key_id_key" to table: "plugin_trust_keys"
CREATE UNIQUE INDEX `plugin_trust_keys_key_id_key` ON `plugin_trust_keys` (`key_id`);
