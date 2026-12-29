-- Modify "notification_targets" table
ALTER TABLE "notification_targets" ADD COLUMN "email" jsonb NULL, ADD COLUMN "smtp_username" character varying NOT NULL DEFAULT '', ADD COLUMN "smtp_password" character varying NOT NULL DEFAULT '', ADD COLUMN "templates" jsonb NULL;
