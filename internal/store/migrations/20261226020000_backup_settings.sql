-- Create "backup_settings" table
CREATE TABLE `backup_settings` (`id` text NOT NULL, `external_backup_acknowledged_at` datetime NULL, `external_backup_acknowledged_by` text NULL, `version` integer NOT NULL DEFAULT (1), PRIMARY KEY (`id`));
