-- Create "nodes" table
CREATE TABLE `nodes` (`id` text NOT NULL, `hostname` text NOT NULL DEFAULT (''), `version` text NOT NULL DEFAULT (''), `schema_version` text NOT NULL DEFAULT (''), `roles` json NULL, `tools` json NULL, `started_at_ms` integer NOT NULL DEFAULT (0), `heartbeat_at_ms` integer NOT NULL DEFAULT (0), `stopped_at_ms` integer NOT NULL DEFAULT (0), PRIMARY KEY (`id`));
-- Create index "node_heartbeat_at_ms" to table: "nodes"
CREATE INDEX `node_heartbeat_at_ms` ON `nodes` (`heartbeat_at_ms`);
