package store

import (
	"slices"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

func TestUserRequestMigration(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		t.Run(engine, func(t *testing.T) {
			if _, err := schemaVersions(engine); err != nil {
				t.Fatal(err)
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
			if at < 1 {
				t.Fatal("missing user request migration or predecessor")
			}
			for i, file := range files[at:] {
				// Later files may use a D25 pre-release exception.
				if err := LintCatalogMigration(file.Name(), file.Bytes(), i > 0); err != nil {
					t.Fatal(err)
				}
			}
			if engine != dialect.SQLite {
				return
			}
			ctx := t.Context()
			db, err := storage.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := migrateCatalogDialect(ctx, db.DB, engine, files[at-1].Version()); err != nil {
				t.Fatal(err)
			}
			if _, err := db.DB.ExecContext(ctx, "INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (17,'tmdb:17','Old Title',2025,'HD')"); err != nil {
				t.Fatal(err)
			}
			for _, insert := range []string{
				"INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title) VALUES (8,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'series','Old Series','old series','old series')",
				"INSERT INTO titles (id,created_at,updated_at,kind,media_kind,series_type,entity_id) VALUES (9,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'series','tv','standard',8)",
			} {
				if _, err := db.DB.ExecContext(ctx, insert); err != nil {
					t.Fatal(err)
				}
			}
			titles := dumpTestTable(t, db.DB, "titles")
			before := dumpTestTable(t, db.DB, "movies")
			if err := migrateCatalogDialect(ctx, db.DB, engine, files[at].Version()); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(before, dumpTestTable(t, db.DB, "movies")) {
				t.Fatal("legacy movie changed")
			}
			if !slices.Equal(titles, dumpTestTable(t, db.DB, "titles")) {
				t.Fatal("legacy title changed")
			}
			var count int
			if err := db.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM user_requests").Scan(&count); err != nil || count != 0 {
				t.Fatalf("backfilled requests = %d, %v", count, err)
			}

			next := slices.IndexFunc(files, func(f migrate.File) bool {
				return strings.HasSuffix(f.Name(), "_user_request_quota_bypass.sql")
			})
			for _, insert := range []string{
				"INSERT INTO users (id,kind,username,username_folded,role,created_at,updated_at) VALUES ('u','human','u','u','requester',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)",
				"INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator) VALUES ('tv',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'tv','HD','video','tv','HD')",
				"INSERT INTO user_requests (created_at,updated_at,include_specials,quota_units,status,requested_by,slot_id,entity_id) VALUES (CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,false,3,'pending','u','tv',8)",
			} {
				if _, err := db.DB.ExecContext(ctx, insert); err != nil {
					t.Fatal(err)
				}
			}
			if err := migrateCatalogDialect(ctx, db.DB, engine, files[next].Version()); err != nil {
				t.Fatal(err)
			}
			if err := db.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM user_requests WHERE quota_units = 3 AND NOT ignore_quota").Scan(&count); err != nil || count != 1 {
				t.Fatalf("existing request after bypass column = %d, %v", count, err)
			}
			// The legacy movie drop needs a root and a profile to place the movie.
			bootstrapLegacyMovieRoot(t, db.DB, false)
			if err := migrateCatalogDialect(ctx, db.DB, engine, files[len(files)-1].Version()); err != nil {
				t.Fatal(err)
			}
			if err := db.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM intents WHERE origin = 'user_request' AND quota_units = 3 AND decline_reason IS NULL AND fulfilled_at IS NULL AND preset IS NULL AND NOT search_on_fulfil").Scan(&count); err != nil || count != 1 {
				t.Fatalf("existing request after decision columns = %d, %v", count, err)
			}
		})
	}
}
