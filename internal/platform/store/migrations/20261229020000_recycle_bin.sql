-- Recycle bin settings and retired-file entries (06-import.md IMP-087, IMP-088).
-- Create "recycle_bin_settings" table
CREATE TABLE `recycle_bin_settings` (`id` text NOT NULL, `path` text NULL, `retention_days` integer NOT NULL DEFAULT (7), `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create "recycle_entries" table
CREATE TABLE `recycle_entries` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `root_folder_id` text NOT NULL, `rel_path` text NOT NULL, `bin` text NOT NULL, `bin_path` text NOT NULL, `size_bytes` integer NOT NULL, `content_key` text NOT NULL, `retired_at` datetime NOT NULL);
-- Create index "recycleentry_retired_at" to table: "recycle_entries"
CREATE INDEX `recycleentry_retired_at` ON `recycle_entries` (`retired_at`);
-- Create index "recycleentry_root_folder_id" to table: "recycle_entries"
CREATE INDEX `recycleentry_root_folder_id` ON `recycle_entries` (`root_folder_id`);
