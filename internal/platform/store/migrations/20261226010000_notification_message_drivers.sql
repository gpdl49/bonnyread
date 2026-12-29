-- Add column "access_token" to table: "notification_targets"
ALTER TABLE `notification_targets` ADD COLUMN `access_token` text NOT NULL DEFAULT ('');
-- Add column "recipient" to table: "notification_targets"
ALTER TABLE `notification_targets` ADD COLUMN `recipient` text NOT NULL DEFAULT ('');
-- Add column "message" to table: "notification_targets"
ALTER TABLE `notification_targets` ADD COLUMN `message` json NULL;
