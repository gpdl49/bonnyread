package store

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/blackhole"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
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

func TestBlackholeStoreRestartAndFences(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("blackhole publication requires Darwin or Linux")
	}
	eachTVAcquisitionEngine(t, func(t *testing.T, cfg DatabaseConfig) {
		ctx := t.Context()
		dir := t.TempDir()
		open := func() *Store {
			s, err := OpenConfigured(ctx, dir, cfg, BackupOptions{})
			bhCheck(t, err)
			workers := river.NewWorkers()
			river.AddWorker(workers, &conformanceWorker{})
			bhCheck(t, s.ConfigureQueue(workers))
			return s
		}
		s := open()
		defer func() { s.Close() }()
		id := uuid.New()
		bhCheck(t, s.Catalog.Download.Create().SetID(id.String()).SetReleaseTitle("fixture").SetReleaseID("release").SetNzbURL("fixture").Exec(ctx))
		_, err := s.Queue.Insert(ctx, conformanceJob{}, nil)
		bhCheck(t, err)
		job := claimConformanceJob(t, ctx, s)
		subject := "download:" + id.String()
		f, err := s.Claim(ctx, subject, job.JobRow)
		bhCheck(t, err)
		b := localBlackholeStore{db: s, namespace: uuid.New(), id: id, fence: f, attempt: job.JobRow}
		root := func(path string) *os.Root {
			r, err := os.OpenRoot(path)
			bhCheck(t, err)
			t.Cleanup(func() { r.Close() })
			return r
		}
		roots := blackhole.Roots{Watch: root(t.TempDir()), Completed: root(t.TempDir())}
		publish := func() error {
			_, err := blackhole.Submit(ctx, b, roots, id, []byte("original"), time.Minute)
			return err
		}
		results := make(chan error, 2)
		for range 2 {
			go func() { results <- publish() }()
		}
		a, c := <-results, <-results
		if (a == nil) == (c == nil) || (a != nil && !ent.IsConstraintError(a)) || (c != nil && !ent.IsConstraintError(c)) {
			t.Fatal(a, c)
		}
		intent, rev, err := b.load(ctx)
		bhCheck(t, err)
		if intent.Phase != blackhole.Intent || rev != 1 {
			t.Fatal(intent, rev)
		}
		ref := id.String() + ".torrent"
		bhCheck(t, roots.Watch.Remove(ref)) // simulated watcher
		bhCheck(t, s.Close())
		s = open()
		b.db = s
		roots = blackhole.Roots{Watch: root(roots.Watch.Name()), Completed: root(roots.Completed.Name())}
		if err := publish(); !ent.IsConstraintError(err) {
			t.Fatal(err)
		}
		if _, err := roots.Watch.Lstat(ref); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("replayed consumed item", err)
		}
		_, _, err = b.observeAt(ctx, roots, time.Now())
		bhCheck(t, err)
		if err := b.save(ctx, intent, rev); !errors.Is(err, ErrStaleClaim) {
			t.Fatal("stale revision", err)
		}
		published, _, err := b.load(ctx)
		bhCheck(t, err)
		want := intent
		want.Phase = blackhole.Published
		if published != want {
			t.Fatal(published, want)
		}
		// Two pollers based on the same revision can commit only once.
		_, revision, err := b.load(ctx)
		bhCheck(t, err)
		for range 2 {
			go func() { results <- b.save(ctx, published, revision) }()
		}
		a, c = <-results, <-results
		if (a == nil) == (c == nil) || (a != nil && !errors.Is(a, ErrStaleClaim)) || (c != nil && !errors.Is(c, ErrStaleClaim)) {
			t.Fatal("concurrent observation commits", a, c)
		}
		name := id.String() + ".mkv"
		bhCheck(t, roots.Completed.WriteFile(name, []byte("done"), 0600))
		start := time.Now().UTC()
		poll := func(seconds int, want string, bad bool) {
			t.Helper()
			entry, _, err := b.observeAt(ctx, roots, start.Add(time.Duration(seconds)*time.Second))
			if entry != want || (err != nil) != bad {
				t.Fatal(seconds, entry, err)
			}
		}
		poll(0, "", false)
		bhCheck(t, s.Close())
		s = open()
		b.db = s
		poll(59, "", false)
		poll(60, name, false)
		poll(10, "", false)
		x, rev, err := b.load(ctx)
		bhCheck(t, err)
		if !x.Baseline.Since.IsZero() || !x.Baseline.Last.Equal(start.Add(time.Minute)) {
			t.Fatal("rollback baseline", x.Baseline)
		}
		poll(70, "", false) // recovering the clock cannot settle the entry
		bhCheck(t, roots.Completed.WriteFile(id.String(), []byte("other"), 0600))
		poll(75, "", true)
		x, _, err = b.load(ctx)
		bhCheck(t, err)
		if x.Baseline != (blackhole.Baseline{Last: start.Add(75 * time.Second)}) {
			t.Fatal("ambiguity retained baseline", x)
		}
		bhCheck(t, roots.Completed.Remove(id.String()))
		poll(76, "", false)
		original := roots.Completed
		roots.Completed = root(t.TempDir())
		poll(140, "", true)
		roots.Completed = original
		poll(141, "", false)
		old := b
		b.fence, err = s.Claim(ctx, subject, job.JobRow)
		bhCheck(t, err)
		_, rev, err = b.load(ctx)
		bhCheck(t, err)
		if entry, _, err := old.observeAt(ctx, roots, start.Add(time.Hour)); entry != "" || !errors.Is(err, ErrStaleClaim) {
			t.Fatal("stale fence", entry, err)
		}
		other := b
		other.namespace = uuid.New()
		if _, _, err := other.observeAt(ctx, roots, start); !ent.IsNotFound(err) {
			t.Fatal("foreign namespace", err)
		}
		_, after, err := b.load(ctx)
		bhCheck(t, err)
		if after != rev {
			t.Fatal("stale write", after, rev)
		}
		row, err := s.Catalog.Download.Get(ctx, id.String())
		bhCheck(t, err)
		if row.Retention != "none" || row.Removal != nil || row.DataDeleted || row.Phase != "submitting" {
			t.Fatal(row)
		}

		// Crash immediately after a second UUID's unique intent commits.
		// Recovery cannot infer publication from completed-folder contents.
		second := uuid.New()
		bhCheck(t, s.Catalog.Download.Create().SetID(second.String()).SetReleaseTitle("second").SetReleaseID("other").SetNzbURL("fixture").Exec(ctx))
		b.id = second
		b.fence, err = s.Claim(ctx, "download:"+second.String(), job.JobRow)
		bhCheck(t, err)
		intent.ID = second
		bhCheck(t, b.InsertIntent(ctx, intent))
		bhCheck(t, roots.Completed.WriteFile(second.String(), []byte("done"), 0600))
		_, _, err = b.observeAt(ctx, roots, time.Now())
		if !errors.Is(err, blackhole.ErrIndeterminate) {
			t.Fatal(err)
		}
		bhCheck(t, s.Close())
		s = open()
		b.db = s
		unresolved, _, err := b.load(ctx)
		bhCheck(t, err)
		if unresolved.Phase != blackhole.Indeterminate || unresolved.Baseline != (blackhole.Baseline{}) {
			t.Fatal(unresolved)
		}
		if err := b.InsertIntent(ctx, intent); !ent.IsConstraintError(err) {
			t.Fatal(err)
		}
		if entry, _, err := b.observeAt(ctx, roots, time.Now()); entry != "" || !errors.Is(err, blackhole.ErrIndeterminate) {
			t.Fatal(entry, err)
		}
		if _, err := roots.Watch.Lstat(second.String() + ".torrent"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	})
}

func TestBlackholeBackupRoundTrip(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, cfg DatabaseConfig) {
		ctx := t.Context()
		source, err := OpenConfigured(ctx, t.TempDir(), cfg, BackupOptions{})
		bhCheck(t, err)
		defer source.Close()
		id := uuid.NewString()
		bhCheck(t, source.Catalog.Download.Create().SetID(id).SetReleaseTitle("fixture").SetReleaseID("release").SetNzbURL("fixture").Exec(ctx))
		now := time.Now().UTC().Truncate(time.Second)
		roots := blackhole.RootIDs{Watch: blackhole.FileID{Device: 1, Inode: 2}, Completed: blackhole.FileID{Device: 1, Inode: 3}}
		baseline := blackhole.Baseline{Tree: [32]byte{1}, Since: now.Add(-time.Minute), Last: now}
		want := source.Catalog.BlackholeState.Create().SetDownloadID(id).SetNamespaceID(uuid.New()).SetRoots(roots).
			SetTorrentDigest(make([]byte, 32)).SetSettleNs(int64(time.Minute)).SetPhase("published").SetBaseline(baseline).SetRevision(7).SaveX(ctx)
		version, err := backup.CurrentSchemaVersion(ctx, source.State.DB)
		bhCheck(t, err)
		meta := backup.Meta{AppVersion: "test", Node: "test", SchemaVersion: version, CreatedAt: now}
		check := func(target *Store) {
			t.Helper()
			got, err := target.Catalog.BlackholeState.Query().WithDownload().Only(ctx)
			bhCheck(t, err)
			parent, err := got.Edges.DownloadOrErr()
			bhCheck(t, err)
			if got.ID != want.ID || got.DownloadID != want.DownloadID || parent.ID != id || got.NamespaceID != want.NamespaceID ||
				got.Roots != want.Roots || !bytes.Equal(got.TorrentDigest, want.TorrentDigest) || got.SettleNs != want.SettleNs ||
				got.Phase != want.Phase || got.Baseline != want.Baseline || got.Revision != want.Revision {
				t.Fatal("backup changed durable blackhole state or its Download", got, parent.ID)
			}
		}
		for _, sanitised := range []bool{false, true} {
			engine, targetConfig := backup.DialectSQLite, DatabaseConfig{}
			if cfg.IsPostgres() {
				engine, targetConfig = backup.DialectPostgres, PostgreSQL(storetest.PostgresDSN(t))
			}
			options := backup.LogicalOptions{Meta: meta, Dialect: engine, Sanitised: sanitised, ConfirmSanitised: sanitised}
			archive := filepath.Join(t.TempDir(), "logical.tar.zst")
			_, err := backup.ExportLogical(ctx, source.State.DB, archive, options)
			bhCheck(t, err)
			target, err := OpenConfigured(ctx, t.TempDir(), targetConfig, BackupOptions{})
			bhCheck(t, err)
			defer target.Close()
			file, err := os.Open(archive)
			bhCheck(t, err)
			_, _, err = backup.ImportLogical(ctx, target.State.DB, file, options)
			file.Close()
			bhCheck(t, err)
			check(target)
		}
		if !cfg.IsPostgres() {
			archive := filepath.Join(t.TempDir(), "physical.tar.zst")
			bhCheck(t, backup.CreatePhysicalSQLite(ctx, source.State.DB, archive, meta))
			versions, err := SchemaVersions()
			bhCheck(t, err)
			stateDir := t.TempDir()
			_, err = backup.StageRestore(ctx, backup.StageOptions{StateDir: stateDir, Archive: archive, SchemaVersions: versions})
			bhCheck(t, err)
			_, err = backup.ApplyPendingRestore(ctx, stateDir, now)
			bhCheck(t, err)
			target, err := Open(ctx, stateDir)
			bhCheck(t, err)
			defer target.Close()
			check(target)
		}
	})
}

func TestBlackholeAcceptsOwningMovieFence(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, cfg DatabaseConfig) {
		ctx := t.Context()
		s, err := OpenConfigured(ctx, t.TempDir(), cfg, BackupOptions{})
		bhCheck(t, err)
		defer s.Close()
		workers := river.NewWorkers()
		river.AddWorker(workers, &conformanceWorker{})
		bhCheck(t, s.ConfigureQueue(workers))
		id := uuid.New()
		bhCheck(t, s.Catalog.RootFolder.Create().SetID("movies").SetPath("/library/movies").SetMediaKind(rootfolder.MediaKindMovie).
			SetMarker(uuid.New()).SetDefaultImport(true).Exec(ctx))
		var movie *Movie
		bhCheck(t, s.Transact(ctx, func(tx *Tx) (err error) {
			if movie, err = CreateMovie(ctx, tx, MovieInput{Title: "Fenced", Year: 2024, Slot: "1080p"}); err != nil {
				return err
			}
			if err := tx.Catalog.Download.Create().SetID(id.String()).SetReleaseTitle("fixture").SetReleaseID("release").
				SetNzbURL("fixture").SetTorrentTarget("target").Exec(ctx); err != nil {
				return err
			}
			_, err = tx.AddDownloadTargets(ctx, id.String(), movie.ItemSlotID)
			return err
		}))
		_, err = s.Queue.Insert(ctx, conformanceJob{}, nil)
		bhCheck(t, err)
		job := claimConformanceJob(t, ctx, s)
		owner, other := fmt.Sprintf("movie:%d", movie.ID), fmt.Sprintf("movie:%d", movie.ID+1)
		for subject, ok := range map[string]bool{owner: true, other: false, "download:" + uuid.NewString(): false} {
			f, err := s.Claim(ctx, subject, job.JobRow)
			bhCheck(t, err)
			b := localBlackholeStore{db: s, namespace: uuid.New(), id: id, fence: f, attempt: job.JobRow}
			err = s.Transact(ctx, func(tx *Tx) error {
				if err := b.check(ctx, tx); err != nil {
					return err
				}
				// A Download routed by its client target stays eligible.
				return b.checkEligibleDownload(ctx, tx)
			})
			if (err == nil) != ok {
				t.Errorf("%s: %v", subject, err)
			}
		}
	})
}
