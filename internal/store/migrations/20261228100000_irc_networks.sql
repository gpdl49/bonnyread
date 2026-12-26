-- Add IRC columns to "indexers" table
ALTER TABLE `indexers` ADD COLUMN `irc_definition_id` text NOT NULL DEFAULT ('');
ALTER TABLE `indexers` ADD COLUMN `enable_irc` bool NOT NULL DEFAULT (false);
ALTER TABLE `indexers` ADD COLUMN `irc_settings` json NULL;
-- Create "irc_networks" table
CREATE TABLE `irc_networks` (`id` text NOT NULL, `name` text NOT NULL, `server` text NOT NULL, `port` integer NOT NULL DEFAULT (6697), `tls` bool NOT NULL DEFAULT (true), `tls_pin` text NOT NULL DEFAULT (''), `pass` text NOT NULL DEFAULT (''), `nick` text NOT NULL, `auth_mechanism` text NOT NULL DEFAULT ('none'), `auth_account` text NOT NULL DEFAULT (''), `auth_password` text NOT NULL DEFAULT (''), `invite_command` text NOT NULL DEFAULT (''), `bouncer_addr` text NOT NULL DEFAULT (''), `bot_mode` bool NOT NULL DEFAULT (false), `enabled` bool NOT NULL DEFAULT (true), `proxy_id` text NULL, `version` integer NOT NULL DEFAULT (1), `holder_node` text NOT NULL DEFAULT (''), `state` text NOT NULL DEFAULT (''), `state_error` text NOT NULL DEFAULT (''), `state_since_ms` integer NOT NULL DEFAULT (0), `channel_states` json NULL, PRIMARY KEY (`id`));
-- Create "irc_channels" table
CREATE TABLE `irc_channels` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `name` text NOT NULL, `key` text NOT NULL DEFAULT (''), `announcers` json NULL, `enabled` bool NOT NULL DEFAULT (true), `indexer_id` text NOT NULL, `network_id` text NOT NULL, CONSTRAINT `irc_channels_indexers_irc_channels` FOREIGN KEY (`indexer_id`) REFERENCES `indexers` (`id`) ON DELETE CASCADE, CONSTRAINT `irc_channels_irc_networks_channels` FOREIGN KEY (`network_id`) REFERENCES `irc_networks` (`id`) ON DELETE CASCADE);
-- Create index "ircchannel_network_id_name_indexer_id" to table: "irc_channels"
CREATE UNIQUE INDEX `ircchannel_network_id_name_indexer_id` ON `irc_channels` (`network_id`, `name`, `indexer_id`);
-- Create index "ircchannel_indexer_id" to table: "irc_channels"
CREATE INDEX `ircchannel_indexer_id` ON `irc_channels` (`indexer_id`);
