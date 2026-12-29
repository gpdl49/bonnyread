-- Modify "indexer_states" table
ALTER TABLE "indexer_states" ADD COLUMN "definition_used" character varying NOT NULL DEFAULT '', ADD COLUMN "definition_changed_at" timestamptz NULL;
-- Modify "indexers" table
ALTER TABLE "indexers" ADD COLUMN "definition_pin" character varying NOT NULL DEFAULT '';
