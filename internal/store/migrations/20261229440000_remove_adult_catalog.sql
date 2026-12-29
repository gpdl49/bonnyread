-- bonnyread: D25 tables=adult_catalog_guard,forward_auth_settings,group_mapping_rules,items,media_servers,oidc_providers,request_quota,role_assignments,sqlite_sequence: D34 removes the adult catalog kinds and access flag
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
SELECT 'forward_auth_settings' WHERE EXISTS (SELECT 1 FROM forward_auth_settings WHERE EXISTS (SELECT 1 FROM json_each(default_scope, '$.kinds') WHERE value = 'adult'))
UNION ALL
SELECT 'group_mapping_rules' WHERE EXISTS (SELECT 1 FROM group_mapping_rules WHERE EXISTS (SELECT 1 FROM json_each(scope, '$.kinds') WHERE value = 'adult'))
UNION ALL
SELECT 'media_servers' WHERE EXISTS (SELECT 1 FROM media_servers WHERE EXISTS (SELECT 1 FROM json_each(default_scope, '$.kinds') WHERE value = 'adult'))
UNION ALL
SELECT 'oidc_providers' WHERE EXISTS (SELECT 1 FROM oidc_providers WHERE EXISTS (SELECT 1 FROM json_each(default_scope, '$.kinds') WHERE value = 'adult'))
UNION ALL
SELECT 'role_assignments' WHERE EXISTS (SELECT 1 FROM role_assignments WHERE EXISTS (SELECT 1 FROM json_each(kinds) WHERE value = 'adult'));
DROP TABLE adult_catalog_guard;

-- Preserve all other assignment scopes, including existing JSON mappings.
ALTER TABLE role_assignments DROP COLUMN adult;
UPDATE forward_auth_settings SET default_scope = json_remove(default_scope, '$.adult') WHERE json_type(default_scope, '$.adult') IS NOT NULL;
UPDATE group_mapping_rules SET scope = json_remove(scope, '$.adult') WHERE json_type(scope, '$.adult') IS NOT NULL;
UPDATE media_servers SET default_scope = json_remove(default_scope, '$.adult') WHERE json_type(default_scope, '$.adult') IS NOT NULL;
UPDATE oidc_providers SET default_scope = json_remove(default_scope, '$.adult') WHERE json_type(default_scope, '$.adult') IS NOT NULL;

-- Replace the items CHECK while retaining row IDs and the AUTOINCREMENT sequence.
CREATE TABLE `new_items` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `created_at` datetime NOT NULL, `updated_at` datetime NOT NULL, `kind` text NOT NULL, `title` text NOT NULL, `clean_title` text NOT NULL, `release_at` datetime NULL, `release_precision` text NOT NULL DEFAULT ('unknown'), `runtime_min` integer NULL, `sort_key` real NOT NULL, `catalog_state` text NOT NULL DEFAULT ('stub'), `container_id` integer NULL, CONSTRAINT `items_entities_container` FOREIGN KEY (`container_id`) REFERENCES `entities` (`id`) ON DELETE RESTRICT, CONSTRAINT `item_container_by_kind` CHECK ((kind = 'movie' AND container_id IS NULL) OR (kind <> 'movie' AND container_id IS NOT NULL)));
INSERT INTO new_items (`id`, `created_at`, `updated_at`, `kind`, `title`, `clean_title`, `release_at`, `release_precision`, `runtime_min`, `sort_key`, `catalog_state`, `container_id`) SELECT `id`, `created_at`, `updated_at`, `kind`, `title`, `clean_title`, `release_at`, `release_precision`, `runtime_min`, `sort_key`, `catalog_state`, `container_id` FROM items;
DELETE FROM sqlite_sequence WHERE name = 'new_items';
INSERT INTO sqlite_sequence (name, seq) SELECT 'new_items', seq FROM sqlite_sequence WHERE name = 'items';
DROP TABLE items;
ALTER TABLE new_items RENAME TO items;
CREATE INDEX `item_container_id_sort_key` ON `items` (`container_id`, `sort_key`);
CREATE INDEX `item_kind_release_at` ON `items` (`kind`, `release_at`);
CREATE INDEX `item_kind_clean_title` ON `items` (`kind`, `clean_title`);

-- Replace the request_quota CHECK while retaining row IDs and the AUTOINCREMENT sequence.
CREATE TABLE `new_request_quota` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `media_kind` text NOT NULL, `default_subject` text NULL, `days` integer NOT NULL, `unit_limit` integer NULL, `user_id` text NULL, CONSTRAINT `request_quota_users_user` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE CASCADE, CONSTRAINT `quota_kind` CHECK (media_kind IN ('tv','movie','music','book','comic')), CONSTRAINT `quota_limit` CHECK (unit_limit IS NULL OR unit_limit >= 0), CONSTRAINT `quota_role` CHECK (default_subject IS NULL OR default_subject IN ('global','owner','admin','manager','member','requester','viewer','service')), CONSTRAINT `quota_subject` CHECK ((default_subject IS NULL) <> (user_id IS NULL)), CONSTRAINT `quota_window` CHECK (days BETWEEN 1 AND 106751));
INSERT INTO new_request_quota (`id`, `media_kind`, `default_subject`, `days`, `unit_limit`, `user_id`) SELECT `id`, `media_kind`, `default_subject`, `days`, `unit_limit`, `user_id` FROM request_quota;
DELETE FROM sqlite_sequence WHERE name = 'new_request_quota';
INSERT INTO sqlite_sequence (name, seq) SELECT 'new_request_quota', seq FROM sqlite_sequence WHERE name = 'request_quota';
DROP TABLE request_quota;
ALTER TABLE new_request_quota RENAME TO request_quota;
CREATE UNIQUE INDEX `requestquota_default_subject_media_kind` ON `request_quota` (`default_subject`, `media_kind`);
CREATE UNIQUE INDEX `requestquota_user_id_media_kind` ON `request_quota` (`user_id`, `media_kind`);

-- Validate the rebuilt tables and their references before committing.
CREATE TABLE adult_catalog_guard (valid integer NOT NULL CONSTRAINT rebuilt_catalog_foreign_keys CHECK (valid = 1));
INSERT INTO adult_catalog_guard (valid) SELECT 0 FROM pragma_foreign_key_check LIMIT 1;
DROP TABLE adult_catalog_guard;
