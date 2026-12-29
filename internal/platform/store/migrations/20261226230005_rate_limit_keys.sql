-- Create "rate_limit_key" table
CREATE TABLE `rate_limit_key` (`key` text NOT NULL, `scope` text NOT NULL, `interval_ms` integer NOT NULL DEFAULT (0), `next_slot_at` datetime NOT NULL, `cooldown_until` datetime NULL, `cooldown_reason` text NULL, `quotas` json NOT NULL, `lanes` json NOT NULL, PRIMARY KEY (`key`));
-- Create "rate_limit_usage" table
CREATE TABLE `rate_limit_usage` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `quota` text NOT NULL, `bucket_start` integer NOT NULL, `lane` text NOT NULL, `used` integer NOT NULL DEFAULT (0), `key` text NOT NULL, CONSTRAINT `rate_limit_usage_rate_limit_key_usage` FOREIGN KEY (`key`) REFERENCES `rate_limit_key` (`key`) ON DELETE CASCADE);
-- Create index "ratelimitusage_key_quota_bucket_start_lane" to table: "rate_limit_usage"
CREATE UNIQUE INDEX `ratelimitusage_key_quota_bucket_start_lane` ON `rate_limit_usage` (`key`, `quota`, `bucket_start`, `lane`);
