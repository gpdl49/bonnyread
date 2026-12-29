-- Create "media_settings" table
CREATE TABLE `media_settings` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `media_kind` text NOT NULL, `propers_repacks` text NOT NULL DEFAULT ('prefer_and_upgrade'), `version` integer NOT NULL DEFAULT (1));
-- Create index "mediasettings_media_kind" to table: "media_settings"
CREATE UNIQUE INDEX `mediasettings_media_kind` ON `media_settings` (`media_kind`);
