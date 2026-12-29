-- Create "concurrency_slots" table
CREATE TABLE `concurrency_slots` (`id` text NOT NULL, `lock_holder` text NULL, `lock_until_ms` integer NOT NULL DEFAULT (0), PRIMARY KEY (`id`));
