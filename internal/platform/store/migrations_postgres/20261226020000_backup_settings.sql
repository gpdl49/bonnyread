-- Create "backup_settings" table
CREATE TABLE "backup_settings" ("id" character varying NOT NULL, "external_backup_acknowledged_at" timestamptz NULL, "external_backup_acknowledged_by" character varying NULL, "version" bigint NOT NULL DEFAULT 1, PRIMARY KEY ("id"));
