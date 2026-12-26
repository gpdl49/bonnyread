-- Modify "identities" table
ALTER TABLE "identities" ADD COLUMN "media_server_id" character varying NULL;
-- Modify "sessions" table
ALTER TABLE "sessions" ADD COLUMN "identity_id" character varying NULL;
-- Create "media_servers" table
CREATE TABLE "media_servers" ("id" character varying NOT NULL, "kind" character varying NOT NULL, "name" character varying NOT NULL, "url" character varying NOT NULL, "machine_identifier" character varying NULL, "sign_in_policy" character varying NOT NULL DEFAULT 'off', "default_role" character varying NOT NULL DEFAULT 'requester', "default_scope" jsonb NULL, "ca_certificates" character varying NULL, "version" bigint NOT NULL DEFAULT 1, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
