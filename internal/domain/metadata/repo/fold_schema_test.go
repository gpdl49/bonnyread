package repo

import (
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestFoldCatalogueReferences(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { checkFoldCatalogueReferences(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) {
		checkFoldCatalogueReferences(t, store.PostgreSQL(storetest.PostgresDSN(t)))
	})
}

func checkFoldCatalogueReferences(t *testing.T, config store.DatabaseConfig) {
	ctx := t.Context()
	db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	const columns = "('item_id','item_slot_id','title_slot_id','season_id','entity_id')"
	const parents = "('items','item_slots','titles','title_slots','entities')"
	query := `SELECT s.name, c.name FROM sqlite_schema s, pragma_table_info(s.name) c
		WHERE s.type = 'table' AND c.name IN ` + columns + `
		UNION
		SELECT s.name, f."from" FROM sqlite_schema s, pragma_foreign_key_list(s.name) f
		WHERE s.type = 'table' AND f."table" IN ` + parents
	if db.IsPostgres() {
		query = `SELECT table_name, column_name FROM information_schema.columns
			WHERE table_schema = current_schema() AND column_name IN ` + columns + `
			UNION
			SELECT r.relname, a.attname FROM pg_constraint k
			JOIN pg_class r ON r.oid = k.conrelid
			JOIN pg_class p ON p.oid = k.confrelid
			JOIN pg_namespace n ON n.oid = r.relnamespace
			JOIN pg_attribute a ON a.attrelid = r.oid AND a.attnum = ANY(k.conkey)
			WHERE k.contype = 'f' AND n.nspname = current_schema() AND p.relname IN ` + parents
	}
	rows, err := db.State.DB.QueryContext(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	classified := map[string]string{}
	for reason, fields := range foldReferenceRules {
		for field := range strings.FieldsSeq(fields) {
			if earlier, seen := classified[field]; seen {
				t.Fatalf("%s has two fold rules (%s, %s)", field, earlier, reason)
			}
			classified[field] = reason
		}
	}
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		field := table + "." + col
		if _, ok := classified[field]; !ok {
			t.Errorf("%s needs an explicit fold rule", field)
		}
		delete(classified, field)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for field := range classified {
		t.Errorf("obsolete fold rule for %s", field)
	}
}

var foldReferenceRules = map[string]string{
	"FoldTitles moves durable references and coalesces duplicate slots": `
		titles.item_id titles.entity_id
		title_slots.title_id catalog_files.title_slot_id item_slots.title_slot_id
		pending_grabs.title_slot_id grab_decisions.title_slot_id tv_pack_downloads.title_slot_id
		intents.title_id issues.title_id`,
	"FoldItem moves durable references and coalesces duplicate rows": `
		alt_titles.item_id editions.item_id item_slots.item_id catalog_file_links.item_slot_id
		download_targets.item_id download_targets.item_slot_id tv_searches.item_slot_id
		pending_grabs.item_id grab_slots.item_id grab_decisions.item_id release_decisions.item_id
		searches.item_id unmapped_files.item_id search_ledgers.item_id blocklists.item_id
		issues.item_id exclusions.item_id search_intents.item_id intents.item_id`,
	"FoldEntityRows transfers scope and children are positioned on canonical numbers": `
		alt_titles.entity_id intent_scope_entities.entity_id issues.entity_id exclusions.entity_id
		tv_pack_downloads.season_id pending_grabs.season_id follows.entity_id intents.entity_id
		entities.parent_id items.container_id episode_infos.season_id`,
	"External identities retain every provider value on the surviving owner": `
		external_ids.item_id external_ids.entity_id`,
	"Derived catalogue details belong to the surviving row and are written by refresh": `
		episode_infos.id series_infos.id`,
	"Provider-keyed refresh roots are consolidated by Rekey and MoveIdentities": `
		metadata_refreshes.item_id metadata_refreshes.entity_id`,
	"PCD events and patches address opaque external party IDs, independent of the library": `
		pcd_events.entity_id pcd_patches.entity_id`,
	"Artists are outside movie and TV folds": `tracks.artist_id`,
}
