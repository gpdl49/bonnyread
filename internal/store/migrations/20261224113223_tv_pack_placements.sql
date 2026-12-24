-- Create "tv_pack_placements" table
CREATE TABLE `tv_pack_placements` (`id` uuid NOT NULL, `ordinal` integer NOT NULL, `root_marker` uuid NOT NULL, `source_path` text NOT NULL, `library_path` text NOT NULL, `sha256` text NOT NULL, `size_bytes` integer NOT NULL, `item_slot_ids` json NOT NULL, `file_id` integer NULL, `cleaned` bool NOT NULL DEFAULT (false), `grab_id` text NOT NULL, PRIMARY KEY (`id`), CONSTRAINT `tv_pack_placements_tv_pack_grabs_grab` FOREIGN KEY (`grab_id`) REFERENCES `tv_pack_grabs` (`id`) ON DELETE RESTRICT);
-- Create index "tvpackplacement_grab_id_ordinal" to table: "tv_pack_placements"
CREATE UNIQUE INDEX `tvpackplacement_grab_id_ordinal` ON `tv_pack_placements` (`grab_id`, `ordinal`);
-- Create index "tvpackplacement_grab_id_library_path" to table: "tv_pack_placements"
CREATE UNIQUE INDEX `tvpackplacement_grab_id_library_path` ON `tv_pack_placements` (`grab_id`, `library_path`);
