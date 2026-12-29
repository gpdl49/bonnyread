-- Add column "only_protocol" to table: "delay_profiles"
ALTER TABLE `delay_profiles` ADD COLUMN `only_protocol` bool NOT NULL DEFAULT (false);
