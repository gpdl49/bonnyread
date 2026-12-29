-- Create "identity_settings" table
CREATE TABLE `identity_settings` (`id` text NOT NULL, `breached_password_online` bool NOT NULL DEFAULT (false), `version` integer NOT NULL DEFAULT (1), PRIMARY KEY (`id`));
