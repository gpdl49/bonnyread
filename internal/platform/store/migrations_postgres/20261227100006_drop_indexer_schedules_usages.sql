-- bonnyread: D25 tables=indexer_schedules,indexer_usages: RSS polls moved to schedules and indexer budgets to rate_limit_usage; nothing reads either table
-- Drop "indexer_schedules" table
DROP TABLE "indexer_schedules";
-- Drop "indexer_usages" table
DROP TABLE "indexer_usages";
