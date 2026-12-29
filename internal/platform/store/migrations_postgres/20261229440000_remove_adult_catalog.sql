-- bonnyread: D25 tables=adult_catalog_guard,forward_auth_settings,group_mapping_rules,items,media_servers,oidc_providers,request_quota,role_assignments: D34 removes the adult catalog kinds and access flag
-- Reject legacy rows the new catalog cannot represent before changing the schema.
CREATE TABLE adult_catalog_guard (
    table_name text NOT NULL,
    CONSTRAINT "D34: removed adult catalog data exists; migration stopped" CHECK (table_name = '')
);
INSERT INTO adult_catalog_guard (table_name)
SELECT 'titles' WHERE EXISTS (SELECT 1 FROM titles WHERE media_kind = 'adult' OR kind IN ('scene', 'adult_movie'))
UNION ALL
SELECT 'items' WHERE EXISTS (SELECT 1 FROM items WHERE kind IN ('scene', 'adult_movie'))
UNION ALL
SELECT 'entities' WHERE EXISTS (SELECT 1 FROM entities WHERE kind IN ('studio', 'performer'))
UNION ALL
SELECT 'backlog_rules' WHERE EXISTS (SELECT 1 FROM backlog_rules WHERE media_kind = 'adult')
UNION ALL
SELECT 'delay_slots' WHERE EXISTS (SELECT 1 FROM delay_slots WHERE media_kind = 'adult')
UNION ALL
SELECT 'quality_profiles' WHERE EXISTS (SELECT 1 FROM quality_profiles WHERE media_kind = 'adult')
UNION ALL
SELECT 'request_quota' WHERE EXISTS (SELECT 1 FROM request_quota WHERE media_kind = 'adult')
UNION ALL
SELECT 'root_folders' WHERE EXISTS (SELECT 1 FROM root_folders WHERE media_kind = 'adult')
UNION ALL
SELECT 'slot_definitions' WHERE EXISTS (SELECT 1 FROM slot_definitions WHERE media_kind = 'adult')
UNION ALL
SELECT 'slot_profiles' WHERE EXISTS (SELECT 1 FROM slot_profiles WHERE media_kind = 'adult')
UNION ALL
SELECT 'import_lists' WHERE EXISTS (SELECT 1 FROM import_lists WHERE media_kind = 'adult' OR provider = 'stashdb_filter')
UNION ALL
SELECT 'credentials' WHERE EXISTS (SELECT 1 FROM credentials WHERE source IN ('stashdb', 'tpdb', 'theporndb'))
UNION ALL
SELECT 'external_ids' WHERE EXISTS (SELECT 1 FROM external_ids WHERE provider IN ('stashdb', 'tpdb', 'theporndb'))
UNION ALL
SELECT 'exclusions' WHERE EXISTS (SELECT 1 FROM exclusions WHERE provider IN ('stashdb', 'tpdb', 'theporndb'))
UNION ALL
SELECT 'metadata_docs' WHERE EXISTS (SELECT 1 FROM metadata_docs WHERE source IN ('stashdb', 'tpdb', 'theporndb')
       OR kind IN ('scene', 'performer', 'studio')
       OR redirect_source IN ('stashdb', 'tpdb', 'theporndb')
       OR redirect_kind IN ('scene', 'performer', 'studio'))
UNION ALL
SELECT 'metadata_refreshes' WHERE EXISTS (SELECT 1 FROM metadata_refreshes WHERE policy = 'adult_followed' OR root_source IN ('stashdb', 'tpdb', 'theporndb')
       OR root_kind IN ('scene', 'performer', 'studio'))
UNION ALL
SELECT 'metadata_source_states' WHERE EXISTS (SELECT 1 FROM metadata_source_states WHERE source IN ('stashdb', 'tpdb', 'theporndb'))
UNION ALL
SELECT 'forward_auth_settings' WHERE EXISTS (SELECT 1 FROM forward_auth_settings WHERE jsonb_exists(default_scope -> 'kinds', 'adult'))
UNION ALL
SELECT 'group_mapping_rules' WHERE EXISTS (SELECT 1 FROM group_mapping_rules WHERE jsonb_exists(scope -> 'kinds', 'adult'))
UNION ALL
SELECT 'media_servers' WHERE EXISTS (SELECT 1 FROM media_servers WHERE jsonb_exists(default_scope -> 'kinds', 'adult'))
UNION ALL
SELECT 'oidc_providers' WHERE EXISTS (SELECT 1 FROM oidc_providers WHERE jsonb_exists(default_scope -> 'kinds', 'adult'))
UNION ALL
SELECT 'role_assignments' WHERE EXISTS (SELECT 1 FROM role_assignments WHERE jsonb_exists(kinds, 'adult'));
DROP TABLE adult_catalog_guard;

-- Preserve all other assignment scopes, including existing JSON mappings.
-- Modify "role_assignments" table
ALTER TABLE "role_assignments" DROP COLUMN "adult";
UPDATE forward_auth_settings SET default_scope = default_scope - 'adult' WHERE default_scope ? 'adult';
UPDATE group_mapping_rules SET scope = scope - 'adult' WHERE scope ? 'adult';
UPDATE media_servers SET default_scope = default_scope - 'adult' WHERE default_scope ? 'adult';
UPDATE oidc_providers SET default_scope = default_scope - 'adult' WHERE default_scope ? 'adult';

ALTER TABLE items
    DROP CONSTRAINT item_container_by_kind,
    ADD CONSTRAINT item_container_by_kind CHECK ((kind = 'movie' AND container_id IS NULL) OR (kind <> 'movie' AND container_id IS NOT NULL));
ALTER TABLE request_quota
    DROP CONSTRAINT quota_kind,
    ADD CONSTRAINT quota_kind CHECK (media_kind IN ('tv','movie','music','book','comic'));
