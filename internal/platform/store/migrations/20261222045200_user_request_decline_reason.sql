-- Add column "decline_reason" to table: "user_requests"
ALTER TABLE `user_requests` ADD COLUMN `decline_reason` text NULL;
