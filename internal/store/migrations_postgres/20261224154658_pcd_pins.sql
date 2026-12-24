-- Add upstream pin bookkeeping without rebuilding the referenced table.
ALTER TABLE "pcd_databases" ADD COLUMN "pinned_commit" character varying NULL, ADD COLUMN "applied_ops" jsonb NULL, ADD COLUMN "pin_revision" bigint NOT NULL DEFAULT 1;
