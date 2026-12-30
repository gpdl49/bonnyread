package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

func bhCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestBlackholeUpgradeOldDownload(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, cfg DatabaseConfig) {
		ctx, stateDir := t.Context(), t.TempDir()
		var db *sql.DB
		var closeOld func()
		engine := dialect.SQLite
		if cfg.IsPostgres() {
			engine = dialect.Postgres
			conn, closeDB, err := cfg.OpenPostgresDB(ctx)
			bhCheck(t, err)
			db, closeOld = conn, closeDB
		} else {
			state, err := storage.Open(ctx, stateDir)
			bhCheck(t, err)
			db = state.DB
			closeOld = func() { bhCheck(t, state.Close()) }
		}
		defer func() {
			if closeOld != nil {
				closeOld()
			}
		}()
		dir, err := catalogMigrationDir(engine)
		bhCheck(t, err)
		files, err := dir.Files()
		bhCheck(t, err)
		var previous, pending string
		for i, file := range files {
			if i > 0 && strings.HasSuffix(file.Name(), "_blackhole_state.sql") {
				previous, pending = files[i-1].Version(), file.Version()
				bhCheck(t, LintCatalogMigration(file.Name(), file.Bytes(), false))
				break
			}
		}
		if previous == "" {
			t.Fatal("missing blackhole migration or predecessor")
		}
		bhCheck(t, migrateCatalogDialect(ctx, db, engine, previous))
		bhCheck(t, migrateTestRiver(ctx, db, cfg.IsPostgres()))
		_, err = db.ExecContext(ctx, `INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (1, 'tmdb:1', 'Fixture', 2024, '1080p')`)
		bhCheck(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO downloads (id,movie_id,release_title,release_id,nzb_url,phase,retention,version)
			VALUES ('old',1,'fixture','r1','fixture','imported','none',7)`)
		bhCheck(t, err)
		// The legacy movie drop needs a root and a profile to place the movie.
		bootstrapLegacyMovieRoot(t, db, cfg.IsPostgres())
		previous, pending = legacyDropPredecessor(t, engine), dropLegacyMoviesVersion
		closeOld()
		closeOld = nil
		upgraded, err := OpenConfigured(ctx, stateDir, cfg, BackupOptions{})
		bhCheck(t, err)
		defer upgraded.Close()
		var version, count int
		err = upgraded.State.DB.QueryRowContext(ctx, `SELECT version,(SELECT count(*) FROM blackhole_states) FROM downloads WHERE id='old' AND phase='imported' AND retention='none' AND NOT add_intent AND removal IS NULL AND NOT data_deleted`).Scan(&version, &count)
		bhCheck(t, err)
		if version != 7 || count != 0 {
			t.Fatal(version, count)
		}
		if cfg.IsPostgres() {
			if err := upgraded.State.Backup(ctx, filepath.Join(stateDir, "physical.db")); !errors.Is(err, ErrExternalBackup) {
				t.Fatal("PostgreSQL physical backup contract", err)
			}
			return
		}
		snapshots, err := filepath.Glob(filepath.Join(backup.BackupsDir(stateDir), "pre-"+pending+"-*.db"))
		bhCheck(t, err)
		if len(snapshots) != 1 {
			t.Fatal("expected one pre-migration SQLite snapshot", snapshots)
		}
		snapshot, err := sql.Open("sqlite", snapshots[0])
		bhCheck(t, err)
		defer snapshot.Close()
		bhCheck(t, backup.QuickCheck(ctx, snapshot))
		versionBefore, err := backup.CurrentSchemaVersion(ctx, snapshot)
		bhCheck(t, err)
		bhCheck(t, snapshot.QueryRowContext(ctx, "SELECT version FROM downloads WHERE id='old'").Scan(&version))
		if versionBefore != previous || version != 7 {
			t.Fatal("snapshot does not contain pre-migration catalog", versionBefore, version)
		}
	})
}
