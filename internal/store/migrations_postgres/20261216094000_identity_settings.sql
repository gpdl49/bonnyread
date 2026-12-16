-- Create "identity_settings" table
CREATE TABLE "identity_settings" ("id" character varying NOT NULL, "breached_password_online" boolean NOT NULL DEFAULT false, "version" bigint NOT NULL DEFAULT 1, PRIMARY KEY ("id"));
