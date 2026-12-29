-- Modify "leases" table
ALTER TABLE "leases" ADD COLUMN "wanted_until_ms" bigint NOT NULL DEFAULT 0;
-- Create "lease_members" table
CREATE TABLE "lease_members" ("id" character varying NOT NULL, "pool" character varying NOT NULL, "node_id" character varying NOT NULL, "heartbeat_at_ms" bigint NOT NULL DEFAULT 0, PRIMARY KEY ("id"));
-- Create index "leasemember_pool_heartbeat_at_ms" to table: "lease_members"
CREATE INDEX "leasemember_pool_heartbeat_at_ms" ON "lease_members" ("pool", "heartbeat_at_ms");
