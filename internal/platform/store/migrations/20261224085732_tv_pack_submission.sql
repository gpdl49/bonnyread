-- Extend the reservation in place, preserving the target foreign keys.
ALTER TABLE `tv_pack_grabs` ADD COLUMN `offer_snapshot` json NULL;
ALTER TABLE `tv_pack_grabs` ADD COLUMN `phase` text NOT NULL DEFAULT ('prepared');
ALTER TABLE `tv_pack_grabs` ADD COLUMN `add_intent` bool NOT NULL DEFAULT (false);
ALTER TABLE `tv_pack_grabs` ADD COLUMN `version` integer NOT NULL DEFAULT (1);
ALTER TABLE `tv_pack_grabs` ADD COLUMN `client_id` text NOT NULL DEFAULT ('');
ALTER TABLE `tv_pack_grabs` ADD COLUMN `held_client_id` text NOT NULL DEFAULT ('');
ALTER TABLE `tv_pack_grabs` ADD COLUMN `detail` text NOT NULL DEFAULT ('');
