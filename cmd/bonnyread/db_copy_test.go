package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/storage"
	"github.com/gpdl49/bonnyread/internal/store"
	catalogschema "github.com/gpdl49/bonnyread/internal/store/ent/migrate"
	"github.com/gpdl49/bonnyread/internal/store/storetest"
)

type copyFixtureJob struct {
	Movie int `json:"movie"`
}

func (copyFixtureJob) Kind() string { return "db_copy_fixture" }

type copyFixtureWorker struct {
	river.WorkerDefaults[copyFixtureJob]
}

func (*copyFixtureWorker) Work(context.Context, *river.Job[copyFixtureJob]) error { return nil }

func TestDatabaseCopyRefusesActiveSQLite(t *testing.T) {
	dir := t.TempDir()
	catalog, err := store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	var out bytes.Buffer
	err = runDatabaseCommand(t.Context(), []string{
		"copy", "--from", "sqlite:" + filepath.Join(dir, storage.DatabaseName),
		"--to", "postgres:postgres://fixture:synthetic-marker@127.0.0.1:1/fixture",
	}, nil, &out)
	if !errors.Is(err, storage.ErrWriterActive) {
		t.Fatalf("copy with an active writer: %v", err)
	}
	if strings.Contains(err.Error()+out.String(), "synthetic-marker") {
		t.Fatal("copy exposed target credentials")
	}
}

func TestDatabaseCopyPostgres(t *testing.T) {
	ctx := t.Context()
	dsn := storetest.PostgresDSN(t)
	t.Setenv("BONNYREAD_DB_DSN", dsn)
	t.Setenv("BONNYREAD_DB_DSN_FILE", "")
	dir := t.TempDir()
	catalog, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = catalog.Close() })
	workers := river.NewWorkers()
	river.AddWorker(workers, &copyFixtureWorker{})
	if err := catalog.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Catalog.Server.Create().SetInstanceID("synthetic-installation").SetOwnerName("fixture").
		SetOwnerSalt([]byte("synthetic salt")).SetOwnerHash([]byte("synthetic hash")).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	movie, err := catalog.Catalog.Movie.Create().SetMetadataID("local-test:305").SetTitle("Synthetic catalog movie").
		SetYear(2026).SetSlot("1080p").Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.Transact(ctx, func(tx *store.Tx) error {
		return tx.Publish(ctx, "movie", "created", map[string]int{"movie": movie.ID})
	}); err != nil {
		t.Fatal(err)
	}
	opts := &river.InsertOpts{
		ScheduledAt: time.Now().Add(time.Hour),
		UniqueOpts:  river.UniqueOpts{ByArgs: true},
		Tags:        []string{"copy-test"},
	}
	queued, err := catalog.Queue.Insert(ctx, copyFixtureJob{Movie: movie.ID}, opts)
	if err != nil {
		t.Fatal(err)
	}
	discarded, err := catalog.Queue.Insert(ctx, copyFixtureJob{Movie: movie.ID + 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Queue.JobDelete(ctx, discarded.Job.ID); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Close(); err != nil {
		t.Fatal(err)
	}

	args := []string{"copy", "--from", "sqlite:" + filepath.Join(dir, storage.DatabaseName), "--to", "postgres:" + dsn}
	var out bytes.Buffer
	if err := runDatabaseCommand(ctx, args, nil, &out); err == nil || !strings.Contains(err.Error(), "bonnyread migrate up") {
		t.Fatal("copy accepted an unmigrated target")
	}
	if err := run(ctx, []string{"migrate", "up"}); err != nil {
		t.Fatal(err)
	}
	target, err := store.OpenConfigured(ctx, t.TempDir(), store.PostgreSQL(dsn), store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if err := target.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}

	original, err := target.Catalog.QualityProfile.Query().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := original.Update().SetDescription("target settings").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runDatabaseCommand(ctx, args, nil, &out); !errors.Is(err, backup.ErrImportTargetNotEmpty) {
		t.Fatalf("copy over modified defaults: %v", err)
	}
	if err := original.Update().SetDescription(original.Description).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	// A database-side rule that drops a row must fail verification and roll
	// back the earlier inserts, seed replacement and sequence restarts.
	for _, ddl := range []string{
		`CREATE FUNCTION skip_copy_event() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END; $$`,
		`CREATE TRIGGER skip_copy_event BEFORE INSERT ON events FOR EACH ROW EXECUTE FUNCTION skip_copy_event()`,
	} {
		if _, err := target.State.DB.ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	if err := runDatabaseCommand(ctx, args, nil, &out); err == nil || !strings.Contains(err.Error(), "events: copied 1 rows, target contains 0") {
		t.Fatalf("row count verification = %v", err)
	}
	if n, err := target.Catalog.Movie.Query().Count(ctx); err != nil || n != 0 {
		t.Fatalf("copy left %d movies after rollback (%v)", n, err)
	}
	if _, err := target.State.DB.ExecContext(ctx, "DROP TRIGGER skip_copy_event ON events"); err != nil {
		t.Fatal(err)
	}

	if err := runDatabaseCommand(ctx, args, nil, &out); err != nil {
		t.Fatal(err)
	}
	_, countsJSON, found := strings.Cut(out.String(), "\n")
	var counts map[string]int64
	if !found || json.Unmarshal([]byte(countsJSON), &counts) != nil {
		t.Fatal("copy did not report JSON row counts")
	}
	if len(counts) != len(catalogschema.Tables)+2 || counts["servers"] != 1 || counts["movies"] != 1 || counts["events"] != 1 || counts["river_job"] != 1 {
		t.Fatalf("incomplete copy counts: %v", counts)
	}
	if err := runDatabaseCommand(ctx, args, nil, &out); !errors.Is(err, backup.ErrImportTargetNotEmpty) {
		t.Fatalf("second copy into populated target: %v", err)
	}
	moved, err := target.Catalog.Movie.Get(ctx, movie.ID)
	if err != nil || moved.Title != movie.Title {
		t.Fatalf("copied movie = %+v, %v", moved, err)
	}
	job, err := target.Queue.JobGet(ctx, queued.Job.ID)
	if err != nil || job.State != rivertype.JobStateScheduled || len(job.Tags) != 1 || job.Tags[0] != "copy-test" {
		t.Fatalf("copied job = %+v, %v", job, err)
	}
	dedupe, err := target.Queue.Insert(ctx, copyFixtureJob{Movie: movie.ID}, opts)
	if err != nil || !dedupe.UniqueSkippedAsDuplicate || dedupe.Job.ID != queued.Job.ID {
		t.Fatalf("copied River dedupe = %+v, %v", dedupe, err)
	}
	inserted, err := target.Queue.Insert(ctx, copyFixtureJob{Movie: movie.ID + 2}, nil)
	if err != nil || inserted.Job.ID <= discarded.Job.ID {
		t.Fatalf("River ID sequence reused a deleted ID: %+v, %v", inserted, err)
	}
}
