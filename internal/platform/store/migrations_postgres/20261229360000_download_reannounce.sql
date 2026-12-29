-- The reannounce loop of a new private torrent its tracker reports
-- unregistered (05-downloads.md DLD-102).
-- Modify "downloads" table
ALTER TABLE "downloads" ADD COLUMN "reannounce_attempts" bigint NOT NULL DEFAULT 0, ADD COLUMN "reannounced_at" timestamptz NULL;
