package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

// A request stored by the first request migration keeps its values through all
// later ones. Its fulfilment choices stay NULL, which fulfilment refuses.
func TestUserRequestUpgradeKeepsRows(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, engine := t.Context(), dialect.SQLite
		var db *sql.DB
		if config.IsPostgres() {
			engine = dialect.Postgres
			opened, closeDB, err := config.OpenPostgresDB(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer closeDB()
			db = opened
		} else {
			opened, err := storage.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Close()
			db = opened.DB
		}
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(files, func(f migrate.File) bool { return strings.HasSuffix(f.Name(), "_user_requests.sql") })
		var order []string
		for i, file := range files[at:] {
			if at+i > 0 && files[at+i-1].Version() >= file.Version() {
				t.Fatalf("%s does not sort after its predecessor", file.Name())
			}
			_, name, _ := strings.Cut(strings.TrimSuffix(file.Name(), ".sql"), "_")
			order = append(order, name)
		}
		want := []string{"user_requests", "user_request_quota_bypass", "user_request_decline_reason", "user_request_fulfilment", "tv_follows", "user_request_policy", "user_request_fulfilment_root"}
		if len(order) < len(want) || !slices.Equal(order[:len(want)], want) {
			t.Fatalf("request migration order = %v", order)
		}
		if err := migrateCatalogDialect(ctx, db, engine, files[at].Version()); err != nil {
			t.Fatal(err)
		}
		for _, insert := range []string{
			"INSERT INTO users (id,kind,username,username_folded,role,created_at,updated_at) VALUES ('u','human','u','u','requester',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)",
			"INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title) VALUES (8,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'series','S','s','s')",
			"INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator) VALUES ('tv',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'tv','HD','video','tv','HD')",
			"INSERT INTO user_requests (created_at,updated_at,include_specials,quota_units,status,requested_by,slot_id,entity_id) VALUES (CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,false,3,'pending','u','tv',8)",
		} {
			if _, err := db.ExecContext(ctx, insert); err != nil {
				t.Fatal(err)
			}
		}
		if err := migrateCatalogDialect(ctx, db, engine, files[len(files)-1].Version()); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM intents WHERE origin = 'user_request' AND target_key = 'e:8' AND entity_id = 8
			AND slot_definition_id = 'tv' AND requested_by = 'u' AND quota_units = 3 AND status = 'pending' AND NOT ignore_quota
			AND decline_reason IS NULL AND fulfilled_at IS NULL AND preset IS NULL AND NOT search_on_fulfil AND fulfilment_root_id IS NULL`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("upgraded requests = %d, %v", count, err)
		}
		// No migration picks a default slot. The application does that at start.
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM slot_definitions WHERE id = 'tv' AND NOT default_for_requests AND requestable_by IS NULL AND auto_approve_for IS NULL").Scan(&count); err != nil || count != 1 {
			t.Fatalf("upgraded slots = %d, %v", count, err)
		}
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM request_quota").Scan(&count); err != nil || count != 0 {
			t.Fatalf("upgrade created %d quota overrides, %v", count, err)
		}
	})
}
