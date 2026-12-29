-- Seeding rules and the unlinked time of a seeding Download
-- (05-downloads.md DLD-096 to DLD-101).
-- Modify "downloads" table
ALTER TABLE "downloads" ADD COLUMN "unlinked_at" timestamptz NULL;
-- Create "seeding_rules" table
CREATE TABLE "seeding_rules" ("id" character varying NOT NULL, "name" character varying NOT NULL, "enabled" boolean NOT NULL DEFAULT true, "priority" bigint NOT NULL DEFAULT 0, "scope" jsonb NULL, "max_ratio" double precision NULL, "min_seed_seconds" bigint NOT NULL DEFAULT 0, "max_seed_seconds" bigint NULL, "max_inactive_seconds" bigint NULL, "unlinked_mode" character varying NOT NULL DEFAULT 'provenance', "when_unlinked" character varying NOT NULL DEFAULT 'keep', "min_seeders" bigint NULL, "unregistered_after_seconds" bigint NOT NULL DEFAULT 3600, "action" character varying NOT NULL DEFAULT 'remove', "position" bigint NOT NULL DEFAULT 0, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
