-- Add the DLD-039 absence counter to "downloads". Plain ALTERs: a table
-- rebuild would cascade into download_targets inside the migration transaction.
ALTER TABLE `downloads` ADD COLUMN `absent_polls` integer NOT NULL DEFAULT (0);
ALTER TABLE `downloads` ADD COLUMN `absent_since` datetime NULL;
