-- Modify "notification_deliveries" table
ALTER TABLE "notification_deliveries" ADD COLUMN "refresh" jsonb NULL;
