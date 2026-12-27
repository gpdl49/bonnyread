-- Modify "downloads" table
ALTER TABLE "downloads" ADD COLUMN "output_path" character varying NULL, ADD COLUMN "staging_path" character varying NULL, ADD COLUMN "extract_attempts" bigint NOT NULL DEFAULT 0, ADD COLUMN "processing_rule_id" character varying NULL, ADD COLUMN "processing_at" timestamptz NULL, ADD COLUMN "processing_deadline" timestamptz NULL, ADD COLUMN "processing_files" jsonb NULL;
-- Create "processing_rules" table
CREATE TABLE "processing_rules" ("id" character varying NOT NULL, "name" character varying NOT NULL, "enabled" boolean NOT NULL DEFAULT true, "priority" bigint NOT NULL DEFAULT 0, "scope" jsonb NULL, "timeout_seconds" bigint NOT NULL DEFAULT 21600, "on_timeout" character varying NOT NULL DEFAULT 'import_blocked', "on_failed" character varying NOT NULL DEFAULT 'import_blocked', "position" bigint NOT NULL DEFAULT 0, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "processingrule_enabled" to table: "processing_rules"
CREATE INDEX "processingrule_enabled" ON "processing_rules" ("enabled");
