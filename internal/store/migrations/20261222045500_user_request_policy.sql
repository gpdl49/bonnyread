-- Add column "preset" to table: "user_requests"
ALTER TABLE `user_requests` ADD COLUMN `preset` text NULL;
-- Add column "search_on_fulfil" to table: "user_requests"
ALTER TABLE `user_requests` ADD COLUMN `search_on_fulfil` bool NULL;
