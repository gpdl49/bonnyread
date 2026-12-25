-- Create "schedules" table
CREATE TABLE "schedules" ("id" character varying NOT NULL, "job_kind" character varying NOT NULL, "args" jsonb NULL, "spec_kind" character varying NOT NULL, "spec" character varying NOT NULL DEFAULT '', "tz" character varying NOT NULL DEFAULT '', "jitter_pct" bigint NOT NULL DEFAULT 0, "enabled" boolean NOT NULL DEFAULT true, "next_run_at_ms" bigint NOT NULL DEFAULT 0, "last_enqueued_at_ms" bigint NOT NULL DEFAULT 0, "last_job_id" bigint NULL, "owner_type" character varying NOT NULL DEFAULT '', "owner_id" character varying NOT NULL DEFAULT '', "node_id" character varying NOT NULL DEFAULT '', "overlap" character varying NOT NULL DEFAULT 'skip', "system" boolean NOT NULL DEFAULT false, "overridden" boolean NOT NULL DEFAULT false, PRIMARY KEY ("id"));
-- Create index "schedule_enabled_next_run_at_ms" to table: "schedules"
CREATE INDEX "schedule_enabled_next_run_at_ms" ON "schedules" ("enabled", "next_run_at_ms");
-- Create index "schedule_node_id" to table: "schedules"
CREATE INDEX "schedule_node_id" ON "schedules" ("node_id");
-- Create index "schedule_owner_type_owner_id" to table: "schedules"
CREATE INDEX "schedule_owner_type_owner_id" ON "schedules" ("owner_type", "owner_id");
