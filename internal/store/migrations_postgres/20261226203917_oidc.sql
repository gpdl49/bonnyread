-- Modify "identity_settings" table
ALTER TABLE "identity_settings" ADD COLUMN "oidc_state_key" bytea NULL;
-- Modify "role_assignments" table
ALTER TABLE "role_assignments" ADD COLUMN "source_provider_id" character varying NULL, ADD COLUMN "source_rule_id" character varying NULL;
-- Create "group_mapping_rules" table
CREATE TABLE "group_mapping_rules" ("id" character varying NOT NULL, "provider" character varying NOT NULL, "oidc_provider_id" character varying NULL, "position" bigint NOT NULL, "claim_value" character varying NOT NULL, "role" character varying NOT NULL, "scope" jsonb NULL, PRIMARY KEY ("id"));
-- Create index "groupmappingrule_provider_oidc_provider_id_position" to table: "group_mapping_rules"
CREATE UNIQUE INDEX "groupmappingrule_provider_oidc_provider_id_position" ON "group_mapping_rules" ("provider", "oidc_provider_id", "position");
-- Create "identities" table
CREATE TABLE "identities" ("id" character varying NOT NULL, "user_id" character varying NOT NULL, "provider" character varying NOT NULL, "subject" character varying NOT NULL, "oidc_provider_id" character varying NULL, "claims" jsonb NULL, "disabled" boolean NOT NULL DEFAULT false, "created_at" timestamptz NOT NULL, "last_verified_at" timestamptz NULL, PRIMARY KEY ("id"));
-- Create index "identity_provider_subject" to table: "identities"
CREATE UNIQUE INDEX "identity_provider_subject" ON "identities" ("provider", "subject");
-- Create index "identity_user_id" to table: "identities"
CREATE INDEX "identity_user_id" ON "identities" ("user_id");
-- Create "oidc_providers" table
CREATE TABLE "oidc_providers" ("id" character varying NOT NULL, "slug" character varying NOT NULL, "display_name" character varying NOT NULL, "issuer" character varying NOT NULL, "client_id" character varying NOT NULL, "client_secret" character varying NULL, "scopes" jsonb NOT NULL, "claim_map" jsonb NOT NULL, "ca_certificates" character varying NULL, "default_role" character varying NULL, "default_scope" jsonb NULL, "jit" boolean NOT NULL DEFAULT true, "version" bigint NOT NULL DEFAULT 1, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "oidc_providers_slug_key" to table: "oidc_providers"
CREATE UNIQUE INDEX "oidc_providers_slug_key" ON "oidc_providers" ("slug");
