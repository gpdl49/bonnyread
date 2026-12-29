-- Blocklist identity, scope and per-reason expiry (05-downloads.md DLD-090,
-- DLD-091): the torrent info hash, the originating Download's targets and
-- the user's expiry rule per reason.
-- Modify "blocklists" table
ALTER TABLE "blocklists" ADD COLUMN "info_hash" character varying NOT NULL DEFAULT '', ADD COLUMN "targets" jsonb NULL;
-- Create index "blocklist_info_hash" to table: "blocklists"
CREATE INDEX "blocklist_info_hash" ON "blocklists" ("info_hash");
-- Create index "blocklist_reason" to table: "blocklists"
CREATE INDEX "blocklist_reason" ON "blocklists" ("reason");
-- Create "blocklist_expiries" table
CREATE TABLE "blocklist_expiries" ("reason" character varying NOT NULL, "expire_after_seconds" bigint NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("reason"));
