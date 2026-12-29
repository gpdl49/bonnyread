-- Add upstream pin bookkeeping without rebuilding the referenced table.
ALTER TABLE `pcd_databases` ADD COLUMN `pinned_commit` text NULL;
ALTER TABLE `pcd_databases` ADD COLUMN `applied_ops` json NULL;
ALTER TABLE `pcd_databases` ADD COLUMN `pin_revision` integer NOT NULL DEFAULT (1);
