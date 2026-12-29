-- Add per-indexer definition pins without rebuilding the referenced tables.
ALTER TABLE `indexers` ADD COLUMN `definition_pin` text NOT NULL DEFAULT ('');
ALTER TABLE `indexer_states` ADD COLUMN `definition_used` text NOT NULL DEFAULT ('');
ALTER TABLE `indexer_states` ADD COLUMN `definition_changed_at` datetime NULL;
