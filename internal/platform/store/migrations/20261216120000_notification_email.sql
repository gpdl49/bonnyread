-- Additive columns only. Atlas proposed a table rebuild, but DROP TABLE inside
-- the migration transaction would cascade to notification subscriptions and
-- deliveries (PRAGMA foreign_keys is a no-op inside a transaction).
-- Add column "email" to table: "notification_targets"
ALTER TABLE `notification_targets` ADD COLUMN `email` json NULL;
-- Add column "smtp_username" to table: "notification_targets"
ALTER TABLE `notification_targets` ADD COLUMN `smtp_username` text NOT NULL DEFAULT ('');
-- Add column "smtp_password" to table: "notification_targets"
ALTER TABLE `notification_targets` ADD COLUMN `smtp_password` text NOT NULL DEFAULT ('');
-- Add column "templates" to table: "notification_targets"
ALTER TABLE `notification_targets` ADD COLUMN `templates` json NULL;
