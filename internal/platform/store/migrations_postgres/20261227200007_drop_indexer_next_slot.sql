-- bonnyread: D25 tables=indexer_states: request spacing moved to rate_limit_key (PLT-128, PLT-132); nothing reads next_slot_ms
-- Drop "next_slot_ms" column from "indexer_states" table
ALTER TABLE "indexer_states" DROP COLUMN "next_slot_ms";
