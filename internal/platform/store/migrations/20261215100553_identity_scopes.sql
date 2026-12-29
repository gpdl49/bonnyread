-- Create "library_groups" table
CREATE TABLE `library_groups` (`id` text NOT NULL, `name` text NOT NULL, `name_folded` text NOT NULL, `version` integer NOT NULL DEFAULT (1), `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create index "library_groups_name_folded_key" to table: "library_groups"
CREATE UNIQUE INDEX `library_groups_name_folded_key` ON `library_groups` (`name_folded`);
-- Create "library_group_members" table
CREATE TABLE `library_group_members` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `library_group_id` text NOT NULL, `root_folder_id` text NOT NULL, CONSTRAINT `library_group_members_library_groups_library_group` FOREIGN KEY (`library_group_id`) REFERENCES `library_groups` (`id`) ON DELETE CASCADE, CONSTRAINT `library_group_members_root_folders_root_folder` FOREIGN KEY (`root_folder_id`) REFERENCES `root_folders` (`id`) ON DELETE CASCADE);
-- Create index "librarygroupmember_library_group_id_root_folder_id" to table: "library_group_members"
CREATE UNIQUE INDEX `librarygroupmember_library_group_id_root_folder_id` ON `library_group_members` (`library_group_id`, `root_folder_id`);
-- Create index "librarygroupmember_root_folder_id" to table: "library_group_members"
CREATE INDEX `librarygroupmember_root_folder_id` ON `library_group_members` (`root_folder_id`);
-- Create "role_assignments" table
CREATE TABLE `role_assignments` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `user_id` text NOT NULL, `role` text NOT NULL, `source` text NOT NULL, `kinds` json NULL, `adult` bool NOT NULL DEFAULT (false), `library_groups` json NULL, `ownership` text NULL, `created_by` text NULL, `created_at` datetime NOT NULL);
-- Create index "roleassignment_user_id" to table: "role_assignments"
CREATE INDEX `roleassignment_user_id` ON `role_assignments` (`user_id`);
-- Backfill: each existing user keeps its built-in role as one manual assignment with the default scope (every library group; every non-adult kind, plus adult for Owners)
INSERT INTO `role_assignments` (`user_id`, `role`, `source`, `adult`, `created_at`) SELECT `id`, `role`, 'manual', `role` = 'owner', `created_at` FROM `users`;
