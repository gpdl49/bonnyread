-- Add column "requestable_by" to table: "slot_definitions"
ALTER TABLE `slot_definitions` ADD COLUMN `requestable_by` json NULL;
-- Add column "auto_approve_for" to table: "slot_definitions"
ALTER TABLE `slot_definitions` ADD COLUMN `auto_approve_for` json NULL;
-- Create "request_quota" table
CREATE TABLE `request_quota` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `media_kind` text NOT NULL, `default_subject` text NULL, `days` integer NOT NULL, `unit_limit` integer NULL, `user_id` text NULL, CONSTRAINT `request_quota_users_user` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE CASCADE, CONSTRAINT `quota_kind` CHECK (media_kind IN ('tv','movie','music','book','adult','comic')), CONSTRAINT `quota_limit` CHECK (unit_limit IS NULL OR unit_limit >= 0), CONSTRAINT `quota_role` CHECK (default_subject IS NULL OR default_subject IN ('global','owner','admin','manager','member','requester','viewer','service')), CONSTRAINT `quota_subject` CHECK ((default_subject IS NULL) <> (user_id IS NULL)), CONSTRAINT `quota_window` CHECK (days BETWEEN 1 AND 106751));
-- Create index "requestquota_default_subject_media_kind" to table: "request_quota"
CREATE UNIQUE INDEX `requestquota_default_subject_media_kind` ON `request_quota` (`default_subject`, `media_kind`);
-- Create index "requestquota_user_id_media_kind" to table: "request_quota"
CREATE UNIQUE INDEX `requestquota_user_id_media_kind` ON `request_quota` (`user_id`, `media_kind`);
