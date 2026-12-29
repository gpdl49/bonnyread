-- Modify "events" table
ALTER TABLE "events" ADD COLUMN "txid" bigint NULL, ADD COLUMN "audience" jsonb NULL, ADD COLUMN "origin_node" character varying NOT NULL DEFAULT '';
-- Create index "event_txid_id" to table: "events"
CREATE INDEX "event_txid_id" ON "events" ("txid", "id");
