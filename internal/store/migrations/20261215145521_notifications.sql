-- Create "notification_deliveries" table
CREATE TABLE `notification_deliveries` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `event_id` text NOT NULL, `event_type` text NOT NULL, `delivery_id` text NOT NULL, `test` bool NOT NULL DEFAULT (false), `attempt` integer NOT NULL DEFAULT (0), `status` text NOT NULL DEFAULT ('queued'), `http_status` integer NULL, `error` text NOT NULL DEFAULT (''), `output` text NOT NULL DEFAULT (''), `updated_at` datetime NOT NULL, `finished_at` datetime NULL, `target_id` text NOT NULL, CONSTRAINT `notification_deliveries_notification_targets_deliveries` FOREIGN KEY (`target_id`) REFERENCES `notification_targets` (`id`) ON DELETE CASCADE);
-- Create index "notification_deliveries_delivery_id_key" to table: "notification_deliveries"
CREATE UNIQUE INDEX `notification_deliveries_delivery_id_key` ON `notification_deliveries` (`delivery_id`);
-- Create index "notificationdelivery_target_id_event_id" to table: "notification_deliveries"
CREATE UNIQUE INDEX `notificationdelivery_target_id_event_id` ON `notification_deliveries` (`target_id`, `event_id`);
-- Create index "notificationdelivery_target_id_finished_at_id" to table: "notification_deliveries"
CREATE INDEX `notificationdelivery_target_id_finished_at_id` ON `notification_deliveries` (`target_id`, `finished_at`, `id`);
-- Create "notification_job_failures" table
CREATE TABLE `notification_job_failures` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `finalized_at` datetime NOT NULL);
-- Create index "notificationjobfailure_finalized_at" to table: "notification_job_failures"
CREATE INDEX `notificationjobfailure_finalized_at` ON `notification_job_failures` (`finalized_at`);
-- Create "notification_subscriptions" table
CREATE TABLE `notification_subscriptions` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `event_pattern` text NOT NULL, `filter` json NOT NULL, `target_id` text NOT NULL, CONSTRAINT `notification_subscriptions_notification_targets_subscriptions` FOREIGN KEY (`target_id`) REFERENCES `notification_targets` (`id`) ON DELETE CASCADE);
-- Create index "notificationsubscription_target_id" to table: "notification_subscriptions"
CREATE INDEX `notificationsubscription_target_id` ON `notification_subscriptions` (`target_id`);
-- Create "notification_targets" table
CREATE TABLE `notification_targets` (`id` text NOT NULL, `name` text NOT NULL, `impl` text NOT NULL, `owner_user_id` text NOT NULL DEFAULT (''), `enabled` bool NOT NULL DEFAULT (true), `urls` json NOT NULL, `signing_secret` text NOT NULL DEFAULT (''), `script_path` text NOT NULL DEFAULT (''), `script_args` json NOT NULL, `script_timeout` integer NOT NULL DEFAULT (60), `min_severity` text NOT NULL DEFAULT ('warning'), `failures` integer NOT NULL DEFAULT (0), `disabled_until` datetime NULL, `last_error` text NOT NULL DEFAULT (''), `version` integer NOT NULL DEFAULT (1), PRIMARY KEY (`id`));
