-- Modify "users" table
ALTER TABLE "users" ADD COLUMN "allow_local_pairing" boolean NOT NULL DEFAULT true;
-- Create "device_credentials" table
CREATE TABLE "device_credentials" ("id" character varying NOT NULL, "user_id" character varying NOT NULL, "name" character varying NOT NULL, "secret_hash" bytea NOT NULL, "hint" character varying NOT NULL, "principal_version" bigint NOT NULL, "created_at" timestamptz NOT NULL, "last_used_at" timestamptz NOT NULL, "revoked_at" timestamptz NULL, PRIMARY KEY ("id"));
-- Create index "devicecredential_user_id" to table: "device_credentials"
CREATE INDEX "devicecredential_user_id" ON "device_credentials" ("user_id");
-- Create "local_os_identities" table
CREATE TABLE "local_os_identities" ("id" character varying NOT NULL, "user_id" character varying NOT NULL, PRIMARY KEY ("id"));
