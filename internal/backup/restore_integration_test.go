package backup_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"
	_ "modernc.org/sqlite"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type movie struct {
	ID    int
	Title string
}

func binaryVersions(t *testing.T) []string {
	t.Helper()
	scratch := openStore(t, t.TempDir())
	defer scratch.Close()
	rows, err := scratch.State.DB.Query("SELECT version FROM bonnyread_atlas_revisions ORDER BY version")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var versions []string
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, version)
	}
	if len(versions) < 2 {
		t.Fatalf("expected at least two migrations, got %v", versions)
	}
	return versions
}

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	opened, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return opened
}

func exec(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func movies(t *testing.T, db *sql.DB) []movie {
	t.Helper()
	rows, err := db.Query("SELECT id, topic FROM events ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []movie
	for rows.Next() {
		var value movie
		if err := rows.Scan(&value.ID, &value.Title); err != nil {
			t.Fatal(err)
		}
		result = append(result, value)
	}
	return result
}

func moviesAt(t *testing.T, path string) []movie {
	t.Helper()
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	return movies(t, db)
}

func insertEvent(id int, title string) string {
	return fmt.Sprintf("INSERT INTO events (id, type, topic, data, created_at) VALUES (%d, 'restore.probe', '%s', '{}', '2026-12-14T00:00:00Z')", id, title)
}

func createArchive(t *testing.T, db *sql.DB) string {
	t.Helper()
	ctx := context.Background()
	schema, err := backup.CurrentSchemaVersion(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bonnyread-test.tar.zst")
	if err := backup.CreatePhysicalSQLite(ctx, db, path, backup.Meta{AppVersion: "0.0.0-test", SchemaVersion: schema, Node: "test", Kind: backup.KindManual}); err != nil {
		t.Fatal(err)
	}
	return path
}

func digest(t *testing.T, path string) [32]byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(raw)
}

type probeArgs struct{}

func (probeArgs) Kind() string { return "restore_probe" }

type probeWorker struct {
	river.WorkerDefaults[probeArgs]
	done chan struct{}
}

func (w *probeWorker) Work(context.Context, *river.Job[probeArgs]) error {
	close(w.done)
	return nil
}

// assertMigratedAndQueueUsable checks that the restored catalog is at the
// binary's head, River's migrations are complete and a job runs to completion.
func assertMigratedAndQueueUsable(t *testing.T, opened *store.Store, versions []string) {
	t.Helper()
	ctx := context.Background()
	head, err := backup.CurrentSchemaVersion(ctx, opened.State.DB)
	if err != nil {
		t.Fatal(err)
	}
	if head != versions[len(versions)-1] {
		t.Fatalf("catalog at %q, want %q", head, versions[len(versions)-1])
	}
	migrator, err := rivermigrate.New(riversqlite.New(opened.State.DB), nil)
	if err != nil {
		t.Fatal(err)
	}
	existing, err := migrator.ExistingVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(existing) != len(migrator.AllVersions()) {
		t.Fatalf("River at %d of %d migrations", len(existing), len(migrator.AllVersions()))
	}
	worker := &probeWorker{done: make(chan struct{})}
	workers := river.NewWorkers()
	river.AddWorker(workers, worker)
	if err := opened.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.Queue.Insert(ctx, probeArgs{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := opened.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-worker.done:
	case <-time.After(10 * time.Second):
		t.Fatal("River job did not run on the restored database")
	}
	stop, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := opened.Queue.Stop(stop); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreRoundTripThroughStartup(t *testing.T) {
	ctx := context.Background()
	versions := binaryVersions(t)
	dir := t.TempDir()
	live := openStore(t, dir)
	exec(t, live.State.DB, insertEvent(1, "Before"))
	archive := createArchive(t, live.State.DB)
	exec(t, live.State.DB, insertEvent(2, "After"), "UPDATE events SET topic = 'Mutated' WHERE id = 1")
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}

	staged, err := backup.StageRestore(ctx, backup.StageOptions{StateDir: dir, Archive: archive, SchemaVersions: versions})
	if err != nil {
		t.Fatal(err)
	}
	if got := moviesAt(t, filepath.Join(dir, storage.DatabaseName)); len(got) != 2 {
		t.Fatalf("staging changed the live database: %v", got)
	}
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	applied, err := backup.ApplyPendingRestore(ctx, dir, at)
	if err != nil {
		t.Fatal(err)
	}
	preRestore := filepath.Join(dir, backup.PreRestoreFilename(at))
	if applied == nil || applied.PreRestore != preRestore || applied.Manifest != staged.Manifest {
		t.Fatalf("applied %+v", applied)
	}
	if backup.RestorePending(dir) {
		t.Fatal("restore-pending survived the swap")
	}
	if again, err := backup.ApplyPendingRestore(ctx, dir, at); err != nil || again != nil {
		t.Fatalf("second swap %+v, %v", again, err)
	}

	restored := openStore(t, dir)
	defer restored.Close()
	if got, want := movies(t, restored.State.DB), []movie{{1, "Before"}}; !slices.Equal(got, want) {
		t.Fatalf("restored %v, want %v", got, want)
	}
	if got, want := moviesAt(t, preRestore), []movie{{1, "Mutated"}, {2, "After"}}; !slices.Equal(got, want) {
		t.Fatalf("pre-restore %v, want %v", got, want)
	}
	assertMigratedAndQueueUsable(t, restored, versions)
}

// TestRestoreCrashAtEachSwapStep interrupts the swap after every step and
// restarts. The replaced database has an uncheckpointed WAL that must travel
// with it, and the live name must never pair the restored file with old sidecars.
func TestRestoreCrashAtEachSwapStep(t *testing.T) {
	versions := binaryVersions(t)
	for _, step := range []string{"journal", "move-wal", "move-shm", "move", "install", "retire"} {
		t.Run(step, func(t *testing.T) {
			ctx := context.Background()
			dir, archive := crashImageWithWAL(t)
			if _, err := backup.StageRestore(ctx, backup.StageOptions{StateDir: dir, Archive: archive, SchemaVersions: versions}); err != nil {
				t.Fatal(err)
			}
			stagedDigest := digest(t, filepath.Join(dir, backup.RestorePendingDir, backup.ArchiveDatabaseName))
			at := time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
			reached := false
			reset := backup.SetRestoreStepHook(func(name string) error {
				if name == step {
					reached = true
					return errors.New("simulated crash")
				}
				return nil
			})
			_, err := backup.ApplyPendingRestore(ctx, dir, at)
			reset()
			if err == nil || !reached {
				t.Fatalf("step %s not interrupted (err %v)", step, err)
			}
			livePath := filepath.Join(dir, storage.DatabaseName)
			if _, statErr := os.Stat(livePath); statErr == nil && digest(t, livePath) == stagedDigest {
				for _, suffix := range []string{"-wal", "-shm"} {
					if _, err := os.Stat(livePath + suffix); err == nil {
						t.Fatalf("restored database paired with old %s", suffix)
					}
				}
			}

			applied, err := backup.ApplyPendingRestore(ctx, dir, at.Add(time.Hour))
			if step == "retire" {
				// The swap finished; only the retired directory was left to delete.
				if err != nil || applied != nil {
					t.Fatalf("resume after retire: %+v, %v", applied, err)
				}
			} else if err != nil || applied == nil {
				t.Fatalf("resume: %+v, %v", applied, err)
			}
			leftovers, _ := filepath.Glob(filepath.Join(dir, ".restore-*"))
			if backup.RestorePending(dir) || len(leftovers) != 0 {
				t.Fatalf("restore files left: %v", leftovers)
			}
			preRestore := filepath.Join(dir, backup.PreRestoreFilename(at))
			if got, want := moviesAt(t, preRestore), []movie{{1, "Mutated"}, {2, "After"}}; !slices.Equal(got, want) {
				t.Fatalf("pre-restore %v, want %v (WAL lost?)", got, want)
			}
			restored := openStore(t, dir)
			defer restored.Close()
			if got, want := movies(t, restored.State.DB), []movie{{1, "Before"}}; !slices.Equal(got, want) {
				t.Fatalf("restored %v, want %v", got, want)
			}
		})
	}
}

// crashImageWithWAL returns a state directory whose live database has
// committed rows only in its -wal file, as after a crash, plus an archive
// taken before those rows.
func crashImageWithWAL(t *testing.T) (string, string) {
	t.Helper()
	source := t.TempDir()
	live := openStore(t, source)
	defer live.Close()
	exec(t, live.State.DB, insertEvent(1, "Before"))
	archive := createArchive(t, live.State.DB)
	exec(t, live.State.DB, "PRAGMA wal_checkpoint(TRUNCATE)")
	exec(t, live.State.DB, insertEvent(2, "After"), "UPDATE events SET topic = 'Mutated' WHERE id = 1")
	dir := t.TempDir()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		copyFile(t, filepath.Join(source, storage.DatabaseName+suffix), filepath.Join(dir, storage.DatabaseName+suffix))
	}
	if info, err := os.Stat(filepath.Join(dir, storage.DatabaseName+"-wal")); err != nil || info.Size() == 0 {
		t.Fatalf("crash image has no WAL: %v", err)
	}
	return dir, archive
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestRestoreOlderSchemaTakesPreMigrationBackup restores an archive at the
// first catalog migration; startup must snapshot it (DEP-093) and migrate it.
func TestRestoreOlderSchemaTakesPreMigrationBackup(t *testing.T) {
	ctx := context.Background()
	versions := binaryVersions(t)
	oldDir := t.TempDir()
	old, err := storage.Open(ctx, oldDir)
	if err != nil {
		t.Fatal(err)
	}
	applyFirstMigration(t, old.DB, versions[0])
	exec(t, old.DB, insertEvent(7, "Original"))
	riverMigrator, err := rivermigrate.New(riversqlite.New(old.DB), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := riverMigrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	archive := createArchive(t, old.DB)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	current := openStore(t, dir)
	exec(t, current.State.DB, insertEvent(8, "Current"))
	if err := current.Close(); err != nil {
		t.Fatal(err)
	}
	staged, err := backup.StageRestore(ctx, backup.StageOptions{StateDir: dir, Archive: archive, SchemaVersions: versions})
	if err != nil {
		t.Fatal(err)
	}
	if staged.Manifest.SchemaVersion != versions[0] {
		t.Fatalf("staged schema %q", staged.Manifest.SchemaVersion)
	}
	if _, err := backup.ApplyPendingRestore(ctx, dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	restored := openStore(t, dir)
	defer restored.Close()
	snapshots, _ := filepath.Glob(filepath.Join(backup.BackupsDir(dir), "pre-"+versions[1]+"-*.db"))
	if len(snapshots) != 1 {
		t.Fatalf("pre-migration snapshots %v", snapshots)
	}
	if got := moviesAt(t, snapshots[0]); !slices.Equal(got, []movie{{7, "Original"}}) {
		t.Fatalf("snapshot %v", got)
	}
	if got := movies(t, restored.State.DB); !slices.Equal(got, []movie{{7, "Original"}}) {
		t.Fatalf("restored %v", got)
	}
	assertMigratedAndQueueUsable(t, restored, versions)
}

func applyFirstMigration(t *testing.T, db *sql.DB, version string) {
	t.Helper()
	ctx := context.Background()
	matches, err := filepath.Glob(filepath.Join("..", "platform", "store", "migrations", version+"_*.sql"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("migration file for %s: %v %v", version, matches, err)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	dir := &migrate.MemDir{}
	if err := dir.WriteFile(filepath.Base(matches[0]), data); err != nil {
		t.Fatal(err)
	}
	checksum, err := dir.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.WriteSumFile(dir, checksum); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE TABLE bonnyread_atlas_revisions (version TEXT PRIMARY KEY NOT NULL, revision BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	driver, err := atlassqlite.Open(tx)
	if err != nil {
		t.Fatal(err)
	}
	executor, err := migrate.NewExecutor(driver, dir, gobLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// gobLedger mirrors store's revision ledger encoding for building old catalogs.
type gobLedger struct{ tx *sql.Tx }

func (gobLedger) Ident() *migrate.TableIdent {
	return &migrate.TableIdent{Name: "bonnyread_atlas_revisions"}
}

func (l gobLedger) ReadRevisions(ctx context.Context) ([]*migrate.Revision, error) {
	rows, err := l.tx.QueryContext(ctx, "SELECT revision FROM bonnyread_atlas_revisions ORDER BY version")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var revisions []*migrate.Revision
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var revision migrate.Revision
		if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&revision); err != nil {
			return nil, err
		}
		revisions = append(revisions, &revision)
	}
	return revisions, rows.Err()
}

func (l gobLedger) ReadRevision(ctx context.Context, version string) (*migrate.Revision, error) {
	revisions, err := l.ReadRevisions(ctx)
	if err != nil {
		return nil, err
	}
	for _, revision := range revisions {
		if revision.Version == version {
			return revision, nil
		}
	}
	return nil, migrate.ErrRevisionNotExist
}

func (l gobLedger) WriteRevision(ctx context.Context, revision *migrate.Revision) error {
	var encoded bytes.Buffer
	if err := gob.NewEncoder(&encoded).Encode(revision); err != nil {
		return err
	}
	_, err := l.tx.ExecContext(ctx, "INSERT INTO bonnyread_atlas_revisions (version, revision) VALUES (?, ?) ON CONFLICT(version) DO UPDATE SET revision = excluded.revision", revision.Version, encoded.Bytes())
	return err
}

func (l gobLedger) DeleteRevision(ctx context.Context, version string) error {
	_, err := l.tx.ExecContext(ctx, "DELETE FROM bonnyread_atlas_revisions WHERE version = ?", version)
	return err
}
