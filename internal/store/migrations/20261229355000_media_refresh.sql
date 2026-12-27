-- Add column "refresh" to table: "notification_deliveries"
ALTER TABLE `notification_deliveries` ADD COLUMN `refresh` json NULL;
