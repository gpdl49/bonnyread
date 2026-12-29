-- Add column "ignore_quota" to table: "user_requests"
ALTER TABLE `user_requests` ADD COLUMN `ignore_quota` bool NOT NULL DEFAULT (false);
