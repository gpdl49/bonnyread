-- Create "item_slots" table
CREATE TABLE `item_slots` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `monitored` bool NOT NULL DEFAULT (false), `coverage` text NOT NULL DEFAULT ('none'), `version` integer NOT NULL DEFAULT (1), `item_id` integer NOT NULL, `title_slot_id` integer NOT NULL, `slot_definition_id` text NOT NULL, CONSTRAINT `item_slots_items_item` FOREIGN KEY (`item_id`) REFERENCES `items` (`id`) ON DELETE CASCADE, CONSTRAINT `item_slots_title_slots_title_slot` FOREIGN KEY (`title_slot_id`) REFERENCES `title_slots` (`id`) ON DELETE CASCADE, CONSTRAINT `item_slots_slot_definitions_slot_definition` FOREIGN KEY (`slot_definition_id`) REFERENCES `slot_definitions` (`id`) ON DELETE RESTRICT, CONSTRAINT `item_slot_version_positive` CHECK (version >= 1));
-- Create index "itemslot_item_id_slot_definition_id" to table: "item_slots"
CREATE UNIQUE INDEX `itemslot_item_id_slot_definition_id` ON `item_slots` (`item_id`, `slot_definition_id`);
-- Create index "itemslot_title_slot_id" to table: "item_slots"
CREATE INDEX `itemslot_title_slot_id` ON `item_slots` (`title_slot_id`);
