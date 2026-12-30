package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

// bootstrapLegacyMovieRoot stands in for one start of a build before the
// legacy movie drop on a database from before root folders and profiles:
// it migrates db up to the migration before dropLegacyMoviesVersion and does what that build's
// start-up did, a default movie root that owns the root-less first-live
// files, and a movie quality profile. Then the drop's catch-up projection
// can place every seeded movie.
// legacyDropPredecessor returns the migration right before
// dropLegacyMoviesVersion.
func legacyDropPredecessor(t *testing.T, engine string) string {
	t.Helper()
	dir, err := catalogMigrationDir(engine)
	if err != nil {
		t.Fatal(err)
	}
	files, err := dir.Files()
	if err != nil {
		t.Fatal(err)
	}
	var previous string
	for _, file := range files {
		if file.Version() < dropLegacyMoviesVersion {
			previous = file.Version()
		}
	}
	return previous
}

func bootstrapLegacyMovieRoot(t *testing.T, db *sql.DB, postgres bool) {
	t.Helper()
	ctx := t.Context()
	engine := dialect.SQLite
	if postgres {
		engine = dialect.Postgres
	}
	revisions, err := readRevisionHistory(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	// Stop right before the drop, so it is the only pending migration.
	previous := legacyDropPredecessor(t, engine)
	if !slices.ContainsFunc(revisions, func(r recordedRevision) bool { return r.Version == previous }) {
		if err := migrateCatalogDialect(ctx, db, engine, previous); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO root_folders (id, path, media_kind, marker, default_import, created_at)
			SELECT 'library', '/library', 'movie', '00000000-0000-4000-8000-0000000000aa', ?, ?
			WHERE NOT EXISTS (SELECT 1 FROM root_folders WHERE media_kind = 'movie' AND default_import = ?)`, []any{true, now, true}},
		{`UPDATE media_files SET root_id = 'library' WHERE root_id = ''`, nil},
		{`INSERT INTO quality_profiles (name, media_kind, items, cutoff, created_at, updated_at)
			SELECT 'Legacy fixture', 'movie', '[]', 'WEBDL-1080p', ?, ?
			WHERE NOT EXISTS (SELECT 1 FROM quality_profiles WHERE media_kind = 'movie')`, []any{now, now}},
	} {
		if _, err := db.ExecContext(ctx, Bind(postgres, statement.query), statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.query, err)
		}
	}
}

// openBeforeLegacyDrop opens an empty database migrated to the version just
// before the legacy movie drop.
func openBeforeLegacyDrop(t *testing.T, config DatabaseConfig, state string) (*sql.DB, func() error) {
	t.Helper()
	ctx := t.Context()
	engine := dialect.SQLite
	var db *sql.DB
	var closeDB func() error
	if config.IsPostgres() {
		engine = dialect.Postgres
		pool, pg, err := config.openPostgres(ctx)
		if err != nil {
			t.Fatal(err)
		}
		db, closeDB = pg, func() error { err := pg.Close(); pool.Close(); return err }
	} else {
		lite, err := storage.Open(ctx, state)
		if err != nil {
			t.Fatal(err)
		}
		db, closeDB = lite.DB, lite.Close
	}
	dir, err := catalogMigrationDir(engine)
	if err != nil {
		t.Fatal(err)
	}
	files, err := dir.Files()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(files, func(file migrate.File) bool { return file.Version() == dropLegacyMoviesVersion })
	if at < 1 {
		t.Fatal("missing the legacy movie drop migration")
	}
	if err := migrateCatalogDialect(ctx, db, engine, files[at-1].Version()); err != nil {
		t.Fatal(err)
	}
	if err := migrateTestRiver(ctx, db, config.IsPostgres()); err != nil {
		t.Fatal(err)
	}
	return db, closeDB
}

// The drop is a pre-release D25 exception.
func TestDropLegacyMoviesIsPrereleaseException(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(files, func(file migrate.File) bool { return file.Version() == dropLegacyMoviesVersion })
		if at < 0 {
			t.Fatalf("%s: missing the legacy movie drop", engine)
		}
		if err := LintCatalogMigration(files[at].Name(), files[at].Bytes(), true); err != nil {
			t.Errorf("%s: %v", engine, err)
		}
		if err := LintCatalogMigration(files[at].Name(), files[at].Bytes(), false); err == nil {
			t.Errorf("%s: accepted after the first release", engine)
		}
	}
}

// Before the drop, every legacy movie that was never projected is moved to
// the unified catalog with its files, subtitle extras, external ids and
// downloads (RDM-005, RDM-006). Then movies, media_files and extra_files are
// gone.
func TestLegacyMovieDropProjectsEveryMovie(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		postgres := config.IsPostgres()
		db, closeDB := openBeforeLegacyDrop(t, config, state)
		open := true
		defer func() {
			if open {
				_ = closeDB()
			}
		}()
		now := time.Now().UTC()
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO root_folders (id, path, media_kind, marker, default_import, created_at)
				VALUES ('movies', '/library/movies', 'movie', '00000000-0000-4000-8000-000000000001', ?, ?)`, []any{true, now}},
			{`INSERT INTO root_folders (id, path, media_kind, marker, read_only, created_at)
				VALUES ('adopted', '/adopted', 'movie', '00000000-0000-4000-8000-000000000002', ?, ?)`, []any{true, now}},
			{`INSERT INTO quality_profiles (name, media_kind, items, cutoff, created_at, updated_at) VALUES ('Movies', 'movie', '[]', 'WEBDL-1080p', ?, ?)`, []any{now, now}},
			{`INSERT INTO items (id, created_at, updated_at, kind, title, clean_title, release_precision, sort_key, catalog_state)
				VALUES (500, ?, ?, 'movie', 'old', 'old', 'unknown', 0, 'stub')`, []any{now, now}},
			{`INSERT INTO items (id, created_at, updated_at, kind, title, clean_title, release_precision, sort_key, catalog_state)
				VALUES (501, ?, ?, 'movie', 'Adopted', 'adopted', 'unknown', 0, 'stub')`, []any{now, now}},
			{`INSERT INTO movies (id, metadata_id, title, year, slot, external_ids, runtime_minutes, item_id)
				VALUES (1, 'tmdb:603', 'Monitored  Movie', 1999, '1080p', '["imdb:tt0133093","other:1"]', 136, 500)`, nil},
			{`INSERT INTO movies (id, metadata_id, title, year, slot, slot_path, item_id)
				VALUES (2, 'library:local:abc', 'Adopted', 2001, '1080p', '/adopted/Adopted (2001)', 501)`, nil},
			{`INSERT INTO media_files (id, movie_id, path, root_id, size_bytes, source, state, mtime_ns, quality, file_key)
				VALUES (10, 1, 'Monitored Movie (1999)/movie.mkv', 'movies', 42, 'import', 'present', 7, 'Bluray-1080p', '1:2')`, nil},
			{`INSERT INTO extra_files (id, media_file_id, path, kind, managed, language, forced)
				VALUES (20, 10, 'Monitored Movie (1999)/movie.en.forced.srt', 'subtitle', ?, 'en', ?)`, []any{true, true}},
			{`INSERT INTO media_files (id, movie_id, path, root_id, size_bytes, source, state, missing_since_ms, transfer)
				VALUES (11, 2, 'Adopted (2001)/adopted.mp4', 'adopted', 9, 'library_import', 'missing', 1000, 'in_place')`, nil},
			{`INSERT INTO downloads (id, item_id, release_title, release_id, nzb_url) VALUES ('d1', 500, 'One', 'r1', 'https://indexer.invalid/1')`, nil},
		} {
			if _, err := db.ExecContext(ctx, Bind(postgres, statement.query), statement.args...); err != nil {
				t.Fatalf("%s: %v", statement.query, err)
			}
		}
		open = false
		if err := closeDB(); err != nil {
			t.Fatal(err)
		}

		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		c := upgraded.Catalog
		monitored, err := MovieByID(ctx, c, 500)
		if err != nil || !monitored.Monitored || monitored.Title != "Monitored  Movie" || monitored.Year != 1999 ||
			monitored.RuntimeMinutes == nil || *monitored.RuntimeMinutes != 136 || monitored.MetadataID != "tmdb:603" ||
			!slices.Equal(monitored.ExternalIds, []string{"tmdb:603", "imdb:tt0133093"}) ||
			monitored.RootID != "movies" || monitored.Folder != "Monitored Movie (1999)" || monitored.Slot != "1080p" {
			t.Fatalf("monitored movie = %+v, %v", monitored, err)
		}
		if got := c.Item.GetX(ctx, 500).CleanTitle; got != "monitored movie" {
			t.Errorf("clean title = %q", got)
		}
		if n := c.ExternalID.Query().Where(externalid.ProviderEQ("other")).CountX(ctx); n != 0 {
			t.Errorf("unknown provider ids were copied: %d", n)
		}
		slot := c.ItemSlot.GetX(ctx, monitored.ItemSlotID)
		if slot.Coverage != itemslot.CoverageComplete || slot.Version < 2 {
			t.Errorf("monitored item slot = %+v", slot)
		}
		files, err := MovieFilesOf(ctx, c, 500)
		if err != nil || len(files) != 1 || files[0].Path != "Monitored Movie (1999)/movie.mkv" || files[0].SizeBytes != 42 {
			t.Fatalf("monitored files = %+v, %v", files, err)
		}
		file := c.CatalogFile.GetX(ctx, files[0].ID)
		if file.MtimeNs != 7 || file.Quality != "Bluray-1080p" || file.FileKey == nil || *file.FileKey != "1:2" ||
			file.Source == nil || *file.Source != catalogfile.SourceImport || file.TitleSlotID == nil || *file.TitleSlotID != monitored.TitleSlotID {
			t.Errorf("catalog file = %+v", file)
		}
		extras := c.CatalogFileExtra.Query().AllX(ctx)
		if len(extras) != 1 || extras[0].FileID != file.ID || extras[0].Path != "Monitored Movie (1999)/movie.en.forced.srt" ||
			extras[0].Language != "en" || !extras[0].Forced || !extras[0].Managed {
			t.Errorf("subtitle extras = %+v", extras)
		}
		if slots, err := downloadrow.DownloadItemSlotIDs(ctx, c, "d1"); err != nil || len(slots) != 1 || slots[0] != monitored.ItemSlotID {
			t.Errorf("download item slots = %v, %v", slots, err)
		}

		adopted, err := MovieByID(ctx, c, 501)
		if err != nil || adopted.Monitored || adopted.RootID != "adopted" || adopted.Folder != "Adopted (2001)" ||
			adopted.SlotPath != "/adopted/Adopted (2001)" || adopted.MetadataID != LocalMovieMetadataID("Adopted", 2001) {
			t.Fatalf("adopted movie = %+v, %v", adopted, err)
		}
		missing, err := MovieFilesOf(ctx, c, 501)
		if err != nil || len(missing) != 1 {
			t.Fatalf("adopted files = %+v, %v", missing, err)
		}
		if f := c.CatalogFile.GetX(ctx, missing[0].ID); f.State != catalogfile.StateMissing || f.MissingSince == nil ||
			!f.MissingSince.Equal(time.UnixMilli(1000)) || f.Transfer == nil || *f.Transfer != catalogfile.TransferInPlace {
			t.Errorf("missing adopted file = %+v", f)
		}
		if got := c.ItemSlot.GetX(ctx, adopted.ItemSlotID).Coverage; got != itemslot.CoverageNone {
			t.Errorf("adopted coverage = %s", got)
		}
		for _, table := range []string{"movies", "media_files", "extra_files"} {
			if exists := tableExists(t, upgraded.State.DB, postgres, table); exists {
				t.Errorf("%s still exists", table)
			}
		}
	})
}

// A movie that cannot be placed blocks the drop with an error that names it
// and the fix, and nothing changes. Once the operator fixes it, the upgrade
// projects the movie.
func TestLegacyMovieDropRefusesUnprojectableMovies(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		postgres := config.IsPostgres()
		db, closeDB := openBeforeLegacyDrop(t, config, state)
		for _, statement := range []string{
			`INSERT INTO movies (id, metadata_id, title, year, slot, item_id) VALUES (1, 'tmdb:7', 'Rootless Movie', 2020, '1080p', NULL)`,
			`INSERT INTO media_files (id, movie_id, path, size_bytes, source) VALUES (3, 1, 'Rootless Movie (2020)/movie.mkv', 5, 'import')`,
		} {
			if _, err := db.ExecContext(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		// Migration movieItemIDsVersion gave every movie an item.
		var item int64
		if err := db.QueryRowContext(ctx, Bind(postgres, `INSERT INTO items (created_at, updated_at, kind, title, clean_title, release_precision, sort_key, catalog_state)
			VALUES (?, ?, 'movie', 'Rootless Movie', 'rootless movie', 'unknown', 0, 'complete') RETURNING id`), time.Now().UTC(), time.Now().UTC()).Scan(&item); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, Bind(postgres, "UPDATE movies SET item_id = ? WHERE id = 1"), item); err != nil {
			t.Fatal(err)
		}
		if err := closeDB(); err != nil {
			t.Fatal(err)
		}

		_, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err == nil {
			t.Fatal("the legacy movie tables were dropped with a movie that cannot be projected")
		}
		for _, want := range []string{`movie 1 "Rootless Movie" (2020)`, "no movie root folder", "nothing was changed", "Fix:"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not mention %q", err, want)
			}
		}

		db, closeDB = reopenTestDB(t, config, state)
		var movies, slots int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM movies").Scan(&movies); err != nil || movies != 1 {
			t.Fatalf("legacy movies after the refusal = %d, %v", movies, err)
		}
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM title_slots").Scan(&slots); err != nil || slots != 0 {
			t.Fatalf("title slots after the refusal = %d, %v", slots, err)
		}
		// The fix the error names: a build before the drop creates the
		// library root, which owns the root-less file, and a profile.
		bootstrapLegacyMovieRoot(t, db, postgres)
		if err := closeDB(); err != nil {
			t.Fatal(err)
		}
		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		m, err := MovieByID(ctx, upgraded.Catalog, item)
		if err != nil || !m.Monitored || m.RootID != "library" {
			t.Fatalf("movie after the fix = %+v, %v", m, err)
		}
		if files, err := MovieFilesOf(ctx, upgraded.Catalog, item); err != nil || len(files) != 1 {
			t.Fatalf("files after the fix = %+v, %v", files, err)
		}
	})
}

func reopenTestDB(t *testing.T, config DatabaseConfig, state string) (*sql.DB, func() error) {
	t.Helper()
	if config.IsPostgres() {
		pool, pg, err := config.openPostgres(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return pg, func() error { err := pg.Close(); pool.Close(); return err }
	}
	lite, err := storage.Open(t.Context(), state)
	if err != nil {
		t.Fatal(err)
	}
	return lite.DB, lite.Close
}

func tableExists(t *testing.T, db *sql.DB, postgres bool, table string) bool {
	t.Helper()
	query := "SELECT count(*) > 0 FROM sqlite_schema WHERE type = 'table' AND name = ?"
	if postgres {
		query = "SELECT to_regclass($1) IS NOT NULL"
	}
	var exists bool
	if err := db.QueryRowContext(t.Context(), query, table).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}
