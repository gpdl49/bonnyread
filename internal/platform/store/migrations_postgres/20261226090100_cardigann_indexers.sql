-- Modify "indexers" table
ALTER TABLE "indexers" ADD COLUMN "definition_id" character varying NOT NULL DEFAULT '', ADD COLUMN "settings" jsonb NULL;
