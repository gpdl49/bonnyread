-- Modify "notification_targets" table
ALTER TABLE "notification_targets" ADD COLUMN "access_token" character varying NOT NULL DEFAULT '', ADD COLUMN "recipient" character varying NOT NULL DEFAULT '', ADD COLUMN "message" jsonb NULL;
