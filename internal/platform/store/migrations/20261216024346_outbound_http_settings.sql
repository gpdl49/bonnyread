-- Add column "proxy_id" to table: "indexers"
ALTER TABLE `indexers` ADD COLUMN `proxy_id` text NULL;
-- Add column "solver_id" to table: "indexers"
ALTER TABLE `indexers` ADD COLUMN `solver_id` text NULL;
-- Add column "proxy_id" to table: "notification_targets"
ALTER TABLE `notification_targets` ADD COLUMN `proxy_id` text NULL;
-- Create "egress_proxies" table
CREATE TABLE `egress_proxies` (`id` text NOT NULL, `name` text NOT NULL, `kind` text NOT NULL, `url` text NOT NULL, `username` text NOT NULL DEFAULT (''), `password` text NOT NULL DEFAULT (''), `is_default` bool NOT NULL DEFAULT (false), `version` integer NOT NULL DEFAULT (1), PRIMARY KEY (`id`));
-- Create index "egress_proxies_name_key" to table: "egress_proxies"
CREATE UNIQUE INDEX `egress_proxies_name_key` ON `egress_proxies` (`name`);
-- Create index "egressproxy_is_default" to table: "egress_proxies"
CREATE UNIQUE INDEX `egressproxy_is_default` ON `egress_proxies` (`is_default`) WHERE is_default;
-- Create "solvers" table
CREATE TABLE `solvers` (`id` text NOT NULL, `name` text NOT NULL, `kind` text NOT NULL, `url` text NOT NULL, `max_sessions` integer NOT NULL DEFAULT (2), `timeout_seconds` integer NOT NULL DEFAULT (30), `version` integer NOT NULL DEFAULT (1), PRIMARY KEY (`id`));
-- Create index "solvers_name_key" to table: "solvers"
CREATE UNIQUE INDEX `solvers_name_key` ON `solvers` (`name`);
-- Create "solver_clearances" table
CREATE TABLE `solver_clearances` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `origin` text NOT NULL, `egress` text NOT NULL, `cookie` text NOT NULL DEFAULT (''), `user_agent` text NOT NULL DEFAULT (''), `expires_at_ms` integer NOT NULL DEFAULT (0), `revision` text NOT NULL DEFAULT (''), `lock_holder` text NULL, `lock_solver_id` text NULL, `lock_until_ms` integer NOT NULL DEFAULT (0));
-- Create index "solverclearance_origin_egress" to table: "solver_clearances"
CREATE UNIQUE INDEX `solverclearance_origin_egress` ON `solver_clearances` (`origin`, `egress`);
-- Create index "solverclearance_lock_solver_id_lock_until_ms" to table: "solver_clearances"
CREATE INDEX `solverclearance_lock_solver_id_lock_until_ms` ON `solver_clearances` (`lock_solver_id`, `lock_until_ms`);
