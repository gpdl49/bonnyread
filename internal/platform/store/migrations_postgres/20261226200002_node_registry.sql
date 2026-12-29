-- Create "nodes" table
CREATE TABLE "nodes" ("id" character varying NOT NULL, "hostname" character varying NOT NULL DEFAULT '', "version" character varying NOT NULL DEFAULT '', "schema_version" character varying NOT NULL DEFAULT '', "roles" jsonb NULL, "tools" jsonb NULL, "started_at_ms" bigint NOT NULL DEFAULT 0, "heartbeat_at_ms" bigint NOT NULL DEFAULT 0, "stopped_at_ms" bigint NOT NULL DEFAULT 0, PRIMARY KEY ("id"));
-- Create index "node_heartbeat_at_ms" to table: "nodes"
CREATE INDEX "node_heartbeat_at_ms" ON "nodes" ("heartbeat_at_ms");
