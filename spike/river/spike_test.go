//go:build linux || darwin

package riverspike

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/gpdl49/bonnyread/spike/river/ent"
	"github.com/gpdl49/bonnyread/spike/river/ent/event"
	"github.com/gpdl49/bonnyread/spike/river/ent/item"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertest"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestAtomicEnqueueAndCompletionRollback(t *testing.T) {
	ctx, dir, s := fixture(t)
	item := createItem(t, ctx, s)
	reader, queueReader := openReader(t, dir)
	abort := errors.New("abort after both writes")

	var abortedJobID int64
	err := s.transact(ctx, func(tx *sql.Tx, client *ent.Client) error {
		var err error
		abortedJobID, err = s.enqueueTx(ctx, tx, client, item)
		require.NoError(t, err)
		assertDomain(t, ctx, client, item, "queued", "queued")
		assertDomain(t, ctx, reader, item, "new")
		_, err = queueReader.JobGet(ctx, abortedJobID)
		require.ErrorIs(t, err, rivertype.ErrNotFound)
		return abort
	})
	require.ErrorIs(t, err, abort)
	assertDomain(t, ctx, reader, item, "new")
	_, err = queueReader.JobGet(ctx, abortedJobID)
	require.ErrorIs(t, err, rivertype.ErrNotFound)

	jobID, err := s.enqueue(ctx, item)
	require.NoError(t, err)
	assertDomain(t, ctx, reader, item, "queued", "queued")
	assertJob(t, ctx, queueReader, jobID, rivertype.JobStateAvailable)

	claimed := claim(t, ctx, s, "worker-1", time.Now())
	require.Equal(t, jobID, claimed.ID)
	job := &river.Job[processArgs]{JobRow: claimed, Args: processArgs{ItemID: item}}
	workCtx := rivertest.WorkContext(ctx, s.river)
	err = s.transact(ctx, func(tx *sql.Tx, client *ent.Client) error {
		require.NoError(t, s.completeTx(workCtx, tx, client, job))
		uncommitted, err := s.river.JobGetTx(ctx, tx, jobID)
		require.NoError(t, err)
		require.Equal(t, rivertype.JobStateCompleted, uncommitted.State)
		assertDomain(t, ctx, client, item, "completed", "queued", "completed")
		assertJob(t, ctx, queueReader, jobID, rivertype.JobStateRunning)
		assertDomain(t, ctx, reader, item, "queued", "queued")
		return abort
	})
	require.ErrorIs(t, err, abort)
	assertJob(t, ctx, queueReader, jobID, rivertype.JobStateRunning)
	assertDomain(t, ctx, reader, item, "queued", "queued")

	worker := &processWorker{store: s}
	require.NoError(t, worker.Work(workCtx, job))
	assertJob(t, ctx, queueReader, jobID, rivertype.JobStateCompleted)
	assertDomain(t, ctx, reader, item, "completed", "queued", "completed")
}

func TestFileRestartRunsPersistedJob(t *testing.T) {
	ctx, cancelContext := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancelContext()
	dir := t.TempDir()
	s, err := openStore(ctx, dir)
	require.NoError(t, err)
	item := createItem(t, ctx, s)
	jobID, err := s.enqueue(ctx, item)
	require.NoError(t, err)
	require.NoError(t, s.close())

	s, err = openStore(ctx, dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.close()) })
	assertDomain(t, ctx, s.ent, item, "queued", "queued")
	assertJob(t, ctx, s.river, jobID, rivertype.JobStateAvailable)

	events, cancel := s.river.Subscribe(river.EventKindJobCompleted, river.EventKindJobFailed)
	defer cancel()
	require.NoError(t, s.river.Start(ctx))
	stop := func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, s.river.Stop(stopCtx))
	}
	defer stop()
	select {
	case event := <-events:
		require.NotNil(t, event)
		require.Equal(t, jobID, event.Job.ID)
		require.Equal(t, river.EventKindJobCompleted, event.Kind, "%+v", event.Job.Errors)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	assertJob(t, ctx, s.river, jobID, rivertype.JobStateCompleted)
	assertDomain(t, ctx, s.ent, item, "completed", "queued", "completed")
}

func TestStaleClaimCannotWrite(t *testing.T) {
	ctx, _, s := fixture(t)
	item := createItem(t, ctx, s)
	jobID, err := s.enqueue(ctx, item)
	require.NoError(t, err)

	now := time.Now().UTC()
	old := claim(t, ctx, s, "old-worker", now)
	require.Equal(t, jobID, old.ID)
	driver := s.river.Driver()
	_, err = driver.GetExecutor().JobRescueMany(ctx, &riverdriver.JobRescueManyParams{
		ID: []int64{jobID}, Error: [][]byte{[]byte(`{}`)}, FinalizedAt: []*time.Time{nil},
		ScheduledAt: []time.Time{now.Add(time.Second)}, State: []string{string(rivertype.JobStateAvailable)},
		StuckHorizon: now.Add(time.Second),
	})
	require.NoError(t, err)
	current := claim(t, ctx, s, "new-worker", now.Add(2*time.Second))
	require.Equal(t, jobID, current.ID)
	require.Equal(t, old.Attempt+1, current.Attempt)
	workCtx := rivertest.WorkContext(ctx, s.river)
	worker := &processWorker{store: s}
	args := processArgs{ItemID: item}
	stale := &river.Job[processArgs]{JobRow: old, Args: args}
	require.ErrorIs(t, worker.Work(workCtx, stale), errStaleClaim)
	// A recycled attempt number still cannot authorize the old claim.
	old.Attempt = current.Attempt
	require.ErrorIs(t, worker.Work(workCtx, stale), errStaleClaim)
	assertDomain(t, ctx, s.ent, item, "queued", "queued")
	persisted, err := s.river.JobGet(ctx, jobID)
	require.NoError(t, err)
	require.Equal(t, current, persisted)

	require.NoError(t, worker.Work(workCtx, &river.Job[processArgs]{JobRow: current, Args: args}))
	assertJob(t, ctx, s.river, jobID, rivertype.JobStateCompleted)
	assertDomain(t, ctx, s.ent, item, "completed", "queued", "completed")
	require.ErrorIs(t, worker.Work(workCtx, stale), errStaleClaim)
	assertDomain(t, ctx, s.ent, item, "completed", "queued", "completed")
}

func TestWriterLock(t *testing.T) {
	const childDir = "BONNYREAD_SPIKE_LOCK_TEST_DIR"
	if dir := os.Getenv(childDir); dir != "" {
		s, err := openStore(t.Context(), dir)
		if s != nil {
			defer s.close()
		}
		require.ErrorIs(t, err, errWriterLocked)
		return
	}
	ctx, dir, _ := fixture(t)
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWriterLock$")
	child.Env = append(os.Environ(), childDir+"="+dir)
	output, err := child.CombinedOutput()
	require.NoError(t, err, "%s", output)
}

func TestImmediateTransactionBlocksSecondSQLiteWriter(t *testing.T) {
	ctx, dir, s := fixture(t)
	dsn := url.URL{Scheme: "file", Path: filepath.Join(dir, "spike.sqlite")}
	dsn.RawQuery = "_txlock=immediate&_pragma=busy_timeout(0)"
	// Bypass the runtime's file lock to test SQLite's own writer lock.
	contender, err := sql.Open("sqlite", dsn.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, contender.Close()) })

	require.NoError(t, s.transact(ctx, func(_ *sql.Tx, _ *ent.Client) error {
		tx, err := contender.BeginTx(ctx, nil)
		if tx != nil {
			defer tx.Rollback()
		}
		var sqliteErr *sqlite.Error
		require.ErrorAs(t, err, &sqliteErr)
		require.Equal(t, sqlite3.SQLITE_BUSY, sqliteErr.Code())
		return nil
	}))
	tx, err := contender.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
}

func TestMigrationOwnership(t *testing.T) {
	ctx := t.Context()
	dsn := url.URL{Scheme: "file", Path: filepath.Join(t.TempDir(), "migrations.sqlite")}
	dsn.RawQuery = "_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	db.SetMaxOpenConns(1)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	migrator, err := rivermigrate.New(riversqlite.New(db), nil)
	require.NoError(t, err)

	require.NoError(t, migrateApp(ctx, client))
	item, err := client.Item.Create().SetStatus("new").Save(ctx)
	require.NoError(t, err)
	var queueTables int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name GLOB 'river_*'").Scan(&queueTables))
	require.Zero(t, queueTables)

	first, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil)
	require.NoError(t, err)
	require.NotEmpty(t, first.Versions)
	before, err := migrator.ExistingVersions(ctx)
	require.NoError(t, err)
	require.Equal(t, migrator.AllVersions(), before)
	require.NoError(t, migrateApp(ctx, client))
	again, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil)
	require.NoError(t, err)
	require.Empty(t, again.Versions)
	after, err := migrator.ExistingVersions(ctx)
	require.NoError(t, err)
	require.Equal(t, before, after)
	assertDomain(t, ctx, client, item.ID, "new")
}

func fixture(t *testing.T) (context.Context, string, *store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	dir := t.TempDir()
	s, err := openStore(ctx, dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.close()) })
	return ctx, dir, s
}

func openReader(t *testing.T, dir string) (*ent.Client, *river.Client[*sql.Tx]) {
	t.Helper()
	dsn := url.URL{Scheme: "file", Path: filepath.Join(dir, "spike.sqlite")}
	dsn.RawQuery = "mode=ro&_pragma=query_only(1)"
	db, err := sql.Open("sqlite", dsn.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	client, err := river.NewClient(riversqlite.New(db), &river.Config{})
	require.NoError(t, err)
	return ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db))), client
}

func createItem(t *testing.T, ctx context.Context, s *store) int {
	t.Helper()
	item, err := s.ent.Item.Create().SetStatus("new").Save(ctx)
	require.NoError(t, err)
	return item.ID
}

func claim(t *testing.T, ctx context.Context, s *store, owner string, now time.Time) *rivertype.JobRow {
	t.Helper()
	result, err := s.river.Driver().GetExecutor().JobGetAvailable(ctx, &riverdriver.JobGetAvailableParams{
		ClientID: owner, Queue: river.QueueDefault, MaxToLock: 1, MaxAttemptedBy: 10, Now: &now,
	})
	require.NoError(t, err)
	require.Empty(t, result.DecodeErrors)
	require.Len(t, result.Jobs, 1)
	return result.Jobs[0]
}

func assertDomain(t *testing.T, ctx context.Context, client *ent.Client, id int, status string, kinds ...string) {
	t.Helper()
	domainItem, err := client.Item.Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, status, domainItem.Status)
	events, err := client.Event.Query().Where(event.HasItemWith(item.IDEQ(id))).Order(ent.Asc(event.FieldID)).All(ctx)
	require.NoError(t, err)
	require.Len(t, events, len(kinds))
	for i, row := range events {
		require.Equal(t, kinds[i], row.Kind)
	}
}

func assertJob(t *testing.T, ctx context.Context, client *river.Client[*sql.Tx], id int64, state rivertype.JobState) {
	t.Helper()
	job, err := client.JobGet(ctx, id)
	require.NoError(t, err)
	require.Equal(t, state, job.State)
}
