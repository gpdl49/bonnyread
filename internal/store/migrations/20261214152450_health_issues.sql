-- Create "health_issues" table
CREATE TABLE `health_issues` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `check_id` text NOT NULL, `subject_key` text NOT NULL, `node_id` text NULL, `severity` text NOT NULL, `code` text NOT NULL, `args` json NULL, `docs_url` text NOT NULL DEFAULT (''), `first_seen` datetime NOT NULL, `last_seen` datetime NOT NULL, `resolved_at` datetime NULL);
-- Create index "healthissue_check_id_subject_key_node_id" to table: "health_issues"
CREATE UNIQUE INDEX `healthissue_check_id_subject_key_node_id` ON `health_issues` (`check_id`, `subject_key`, `node_id`) WHERE resolved_at IS NULL;
-- Create index "healthissue_resolved_at" to table: "health_issues"
CREATE INDEX `healthissue_resolved_at` ON `health_issues` (`resolved_at`);
