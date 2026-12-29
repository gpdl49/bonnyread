package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func TestCatalogSubtitleUpgrade(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		engine := dialect.SQLite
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
		at := slices.IndexFunc(files, func(f migrate.File) bool { return strings.HasSuffix(f.Name(), "_catalog_subtitle_sidecars.sql") })
		if at < 1 {
			t.Fatal("missing the sidecar migration or its predecessor")
		}
		if err := LintCatalogMigration(files[at].Name(), files[at].Bytes(), false); err != nil {
			t.Fatal(err)
		}
		if err := migrateCatalogDialect(ctx, db, engine, files[at-1].Version()); err != nil {
			t.Fatal(err)
		}
		catalog := ent.NewClient(ent.Driver(entsql.OpenDB(engine, db)))
		catalog.RootFolder.Create().SetID("tv").SetMediaKind("tv").SetPath("/synthetic-tv").SetMarker(uuid.New()).ExecX(ctx)
		for _, statement := range []string{
			`INSERT INTO catalog_files (id, created_at, updated_at, root_folder_id, path, size_bytes)
				VALUES (17, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'tv', 'episode.mkv', 6)`,
			`INSERT INTO subtitles (id, media_file_id, origin, stream_index, language, format, forced)
				VALUES (42, 17, 'embedded', 1, 'en', 'srt', true)`,
		} {
			if _, err := db.ExecContext(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if err := migrateCatalogDialect(ctx, db, engine, ""); err != nil {
			t.Fatal(err)
		}
		file := catalog.CatalogFile.GetX(ctx, 17)
		track := catalog.Subtitle.GetX(ctx, 42)
		if file.SubtitleProbeKey != nil || track.MediaFileID != file.ID ||
			track.StreamIndex == nil || *track.StreamIndex != 1 || track.Language != "en" || !track.Forced {
			t.Fatalf("upgrade changed the existing records: %+v, %+v", file, track)
		}
		if catalog.CatalogExtraFile.Query().ExistX(ctx) {
			t.Fatal("migration inferred a sidecar owner")
		}
	})
}
