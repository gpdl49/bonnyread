-- Add column "wanted_until_ms" to table: "leases"
ALTER TABLE `leases` ADD COLUMN `wanted_until_ms` integer NOT NULL DEFAULT (0);
-- Create "lease_members" table
CREATE TABLE `lease_members` (`id` text NOT NULL, `pool` text NOT NULL, `node_id` text NOT NULL, `heartbeat_at_ms` integer NOT NULL DEFAULT (0), PRIMARY KEY (`id`));
-- Create index "leasemember_pool_heartbeat_at_ms" to table: "lease_members"
CREATE INDEX `leasemember_pool_heartbeat_at_ms` ON `lease_members` (`pool`, `heartbeat_at_ms`);
