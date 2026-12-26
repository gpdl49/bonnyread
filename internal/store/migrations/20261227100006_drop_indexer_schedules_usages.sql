-- bonnyread: D25 tables=indexer_schedules,indexer_usages: RSS polls moved to schedules and indexer budgets to rate_limit_usage; nothing reads either table
-- Disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- Drop "indexer_schedules" table
DROP TABLE `indexer_schedules`;
-- Drop "indexer_usages" table
DROP TABLE `indexer_usages`;
-- Enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;
