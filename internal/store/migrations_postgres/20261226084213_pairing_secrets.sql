-- Modify "device_credentials" table
ALTER TABLE "device_credentials" ADD COLUMN "cap" jsonb NULL;
-- Create "pairing_secrets" table
CREATE TABLE "pairing_secrets" ("id" character varying NOT NULL, "purpose" character varying NOT NULL, "secret_hash" character varying NOT NULL, "code_hash" character varying NULL, "user_id" character varying NULL, "cap" jsonb NULL, "created_at" timestamptz NOT NULL, "expires_at" timestamptz NOT NULL, "claimed_at" timestamptz NULL, "consumed_at" timestamptz NULL, PRIMARY KEY ("id"));
-- Create index "pairing_secrets_code_hash_key" to table: "pairing_secrets"
CREATE UNIQUE INDEX "pairing_secrets_code_hash_key" ON "pairing_secrets" ("code_hash");
-- Create index "pairing_secrets_secret_hash_key" to table: "pairing_secrets"
CREATE UNIQUE INDEX "pairing_secrets_secret_hash_key" ON "pairing_secrets" ("secret_hash");
-- Create index "pairingsecret_expires_at" to table: "pairing_secrets"
CREATE INDEX "pairingsecret_expires_at" ON "pairing_secrets" ("expires_at");
-- Create index "pairingsecret_purpose_consumed_at" to table: "pairing_secrets"
CREATE INDEX "pairingsecret_purpose_consumed_at" ON "pairing_secrets" ("purpose", "consumed_at");
