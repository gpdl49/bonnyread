-- Create "schedules" table
CREATE TABLE `schedules` (`id` text NOT NULL, `job_kind` text NOT NULL, `args` json NULL, `spec_kind` text NOT NULL, `spec` text NOT NULL DEFAULT (''), `tz` text NOT NULL DEFAULT (''), `jitter_pct` integer NOT NULL DEFAULT (0), `enabled` bool NOT NULL DEFAULT (true), `next_run_at_ms` integer NOT NULL DEFAULT (0), `last_enqueued_at_ms` integer NOT NULL DEFAULT (0), `last_job_id` integer NULL, `owner_type` text NOT NULL DEFAULT (''), `owner_id` text NOT NULL DEFAULT (''), `node_id` text NOT NULL DEFAULT (''), `overlap` text NOT NULL DEFAULT ('skip'), `system` bool NOT NULL DEFAULT (false), `overridden` bool NOT NULL DEFAULT (false), PRIMARY KEY (`id`));
-- Create index "schedule_enabled_next_run_at_ms" to table: "schedules"
CREATE INDEX `schedule_enabled_next_run_at_ms` ON `schedules` (`enabled`, `next_run_at_ms`);
-- Create index "schedule_owner_type_owner_id" to table: "schedules"
CREATE INDEX `schedule_owner_type_owner_id` ON `schedules` (`owner_type`, `owner_id`);
-- Create index "schedule_node_id" to table: "schedules"
CREATE INDEX `schedule_node_id` ON `schedules` (`node_id`);
