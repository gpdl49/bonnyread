package store

import (
	"database/sql"
	"testing"

	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

func TestRequestAvailabilityMigration(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		var db *sql.DB
		engine := dialect.SQLite
		if config.IsPostgres() {
			engine = dialect.Postgres
			pool, conn, err := config.openPostgres(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			t.Cleanup(func() { _ = conn.Close() })
			db = conn
		} else {
			state, err := storage.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = state.Close() })
			db = state.DB
		}
		if err := migrateCatalogDialect(ctx, db, engine, "20261229440000"); err != nil {
			t.Fatal(err)
		}
		for _, insert := range []string{
			`INSERT INTO items (id, created_at, updated_at, kind, title, clean_title, sort_key)
			 VALUES (42, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'movie', 'Fixture', 'fixture', 0)`,
			`INSERT INTO slot_definitions (id, created_at, updated_at, media_kind, name, quality_family, score_domain, discriminator)
			 VALUES ('movie-hd', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'movie', 'HD', 'video', 'movie', 'HD')`,
			`INSERT INTO intents (created_at, updated_at, origin, status, target_key, item_id, slot_definition_id)
			 VALUES (CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'user_request', 'approved', 'i:42', 42, 'movie-hd')`,
		} {
			if _, err := db.ExecContext(ctx, insert); err != nil {
				t.Fatal(err)
			}
		}
		if err := migrateCatalogDialect(ctx, db, engine, "20261230450000"); err != nil {
			t.Fatal(err)
		}
		var marker sql.NullBool
		err := db.QueryRowContext(ctx, "SELECT availability_notified FROM intents WHERE target_key = 'i:42'").Scan(&marker)
		if err != nil || marker.Valid {
			t.Fatalf("legacy request must be identifiable by the startup backfill: %+v, %v", marker, err)
		}
		var notices int
		err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM events WHERE type = 'request.available'").Scan(&notices)
		if err != nil || notices != 0 {
			t.Fatalf("the migration published %d notices, err %v", notices, err)
		}
	})
}
