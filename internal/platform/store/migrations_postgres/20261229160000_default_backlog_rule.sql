-- bonnyread: D25 tables=backlog_rules: seed the default backlog rule
-- Seed the default backlog rule (DLD-113 to DLD-117): every monitored
-- (item, slot) pair that is missing, below the quality cutoff or below the
-- custom-format cutoff, with the spec defaults. It replaces the retired
-- 15-minute automatic movie search. A deployment that already named a rule
-- this way keeps its own.
INSERT INTO "backlog_rules" ("created_at", "updated_at", "name", "enabled", "reasons", "selector", "batch", "interval_s", "min_cycle_s", "post_release_grace_s", "active_download_cap", "cycle", "cycle_started_at", "version")
SELECT CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'Wanted items', true, '["missing","cutoff_unmet","cf_below_cutoff"]'::jsonb, 'balanced_weighted', 1, 600, 604800, 21600, 3, 1, CURRENT_TIMESTAMP, 1
WHERE NOT EXISTS (SELECT 1 FROM "backlog_rules" WHERE "name" = 'Wanted items');
