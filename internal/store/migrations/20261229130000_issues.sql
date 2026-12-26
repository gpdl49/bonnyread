-- Create "issues" table
CREATE TABLE `issues` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `kind` text NOT NULL, `message` text NOT NULL, `status` text NOT NULL DEFAULT ('open'), `resolved_at` datetime NULL, `title_id` integer NOT NULL, `entity_id` integer NULL, `item_id` integer NULL, `slot_definition_id` text NULL, `reported_by` text NULL, `resolved_by` text NULL, CONSTRAINT `issues_titles_title` FOREIGN KEY (`title_id`) REFERENCES `titles` (`id`) ON DELETE CASCADE, CONSTRAINT `issues_entities_entity` FOREIGN KEY (`entity_id`) REFERENCES `entities` (`id`) ON DELETE SET NULL, CONSTRAINT `issues_items_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE SET NULL, CONSTRAINT `issues_slot_definitions_slot_definition` FOREIGN KEY (`slot_definition_id`) REFERENCES `slot_definitions` (`id`) ON DELETE SET NULL, CONSTRAINT `issues_users_reporter` FOREIGN KEY (`reported_by`) REFERENCES `users` (`id`) ON DELETE SET NULL, CONSTRAINT `issues_users_resolver` FOREIGN KEY (`resolved_by`) REFERENCES `users` (`id`) ON DELETE SET NULL, CONSTRAINT `issue_resolved` CHECK ((status = 'resolved') = (resolved_at IS NOT NULL)));
-- Create index "issue_status_created_at" to table: "issues"
CREATE INDEX `issue_status_created_at` ON `issues` (`status`, `created_at`);
-- Create index "issue_title_id" to table: "issues"
CREATE INDEX `issue_title_id` ON `issues` (`title_id`);
-- Create index "issue_reported_by_created_at" to table: "issues"
CREATE INDEX `issue_reported_by_created_at` ON `issues` (`reported_by`, `created_at`);
-- Create "issue_comments" table
CREATE TABLE `issue_comments` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `message` text NOT NULL, `issue_id` integer NOT NULL, `author_id` text NULL, CONSTRAINT `issue_comments_issues_issue` FOREIGN KEY (`issue_id`) REFERENCES `issues` (`id`) ON DELETE CASCADE, CONSTRAINT `issue_comments_users_author` FOREIGN KEY (`author_id`) REFERENCES `users` (`id`) ON DELETE SET NULL);
-- Create index "issuecomment_issue_id_created_at" to table: "issue_comments"
CREATE INDEX `issuecomment_issue_id_created_at` ON `issue_comments` (`issue_id`, `created_at`);
