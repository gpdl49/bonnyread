//go:build linux || darwin

// Package riverspike exercises SQLite transaction sharing in isolation.
package riverspike

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/gpdl49/bonnyread/spike/river/ent"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertype"
	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

var (
	errWriterLocked = errors.New("SQLite data directory already has a writer")
	errStaleClaim   = errors.New("stale River job claim")
)

type store struct {
	lock  *os.File
	db    *sql.DB
	ent   *ent.Client
	river *river.Client[*sql.Tx]
}

// openStore takes the data-directory lock before opening SQLite or migrating.
func openStore(ctx context.Context, dir string) (_ *store, err error) {
	lock, err := os.OpenFile(filepath.Join(dir, "bonnyread.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errWriterLocked
		}
		return nil, fmt.Errorf("lock data directory: %w", err)
	}

	s := &store{lock: lock}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.close())
		}
	}()
	dsn := url.URL{Scheme: "file", Path: filepath.Join(dir, "spike.sqlite")}
	dsn.RawQuery = "_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)"
	s.db, err = sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	s.db.SetMaxOpenConns(1)
	s.ent = ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, s.db)))
	driver := riversqlite.New(s.db)

	if err := migrateApp(ctx, s.ent); err != nil {
		return nil, fmt.Errorf("ent migration: %w", err)
	}
	migrator, err := rivermigrate.New(driver, nil)
	if err != nil {
		return nil, err
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return nil, fmt.Errorf("River migration: %w", err)
	}

	workers := river.NewWorkers()
	river.AddWorker(workers, &processWorker{store: s})
	s.river, err = river.NewClient(driver, &river.Config{
		Workers: workers,
		Queues:  map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 1}},
	})
	return s, err
}

func migrateApp(ctx context.Context, client *ent.Client) error {
	return client.Schema.Create(ctx)
}

// The caller must stop a started River client before closing its store.
func (s *store) close() error {
	var dbErr error
	if s.db != nil {
		dbErr = s.db.Close()
	}
	return errors.Join(dbErr, s.lock.Close())
}

// Ent's graph mutations can open internal transactions. The outer SQL
// transaction already owns those writes, so their commit and rollback are no-ops.
type sharedDriver struct{ *entsql.Driver }

func (d sharedDriver) Tx(context.Context) (dialect.Tx, error) { return dialect.NopTx(d), nil }
func (sharedDriver) Close() error                             { return nil }

func (s *store) transact(ctx context.Context, work func(*sql.Tx, *ent.Client) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	driver := sharedDriver{entsql.NewDriver(dialect.SQLite, entsql.Conn{ExecQuerier: tx})}
	if err := work(tx, ent.NewClient(ent.Driver(driver))); err != nil {
		return err
	}
	return tx.Commit()
}

type processArgs struct {
	ItemID int `json:"item_id"`
}

func (processArgs) Kind() string { return "process_item" }

func (s *store) enqueue(ctx context.Context, itemID int) (int64, error) {
	var jobID int64
	err := s.transact(ctx, func(tx *sql.Tx, client *ent.Client) error {
		var err error
		jobID, err = s.enqueueTx(ctx, tx, client, itemID)
		return err
	})
	if err != nil {
		return 0, err
	}
	return jobID, nil
}

func (s *store) enqueueTx(ctx context.Context, tx *sql.Tx, client *ent.Client, itemID int) (int64, error) {
	if err := writeStatus(ctx, client, itemID, "queued"); err != nil {
		return 0, err
	}
	inserted, err := s.river.InsertTx(ctx, tx, processArgs{ItemID: itemID}, nil)
	if err != nil {
		return 0, err
	}
	return inserted.Job.ID, nil
}

func writeStatus(ctx context.Context, client *ent.Client, id int, status string) error {
	if err := client.Item.UpdateOneID(id).SetStatus(status).Exec(ctx); err != nil {
		return err
	}
	return client.Event.Create().SetItemID(id).SetKind(status).Exec(ctx)
}

type processWorker struct {
	river.WorkerDefaults[processArgs]
	store *store
}

func (w *processWorker) Work(ctx context.Context, job *river.Job[processArgs]) error {
	return w.store.transact(ctx, func(tx *sql.Tx, client *ent.Client) error {
		return w.store.completeTx(ctx, tx, client, job)
	})
}

func (s *store) completeTx(ctx context.Context, tx *sql.Tx, client *ent.Client, job *river.Job[processArgs]) error {
	// BEGIN IMMEDIATE prevents a re-claim between this read and completion.
	current, err := s.river.JobGetTx(ctx, tx, job.ID)
	if errors.Is(err, rivertype.ErrNotFound) {
		return errStaleClaim
	}
	if err != nil {
		return err
	}
	if current.State != rivertype.JobStateRunning || current.Attempt != job.Attempt ||
		current.AttemptedAt == nil || job.AttemptedAt == nil || !current.AttemptedAt.Equal(*job.AttemptedAt) ||
		!slices.Equal(current.AttemptedBy, job.AttemptedBy) {
		return errStaleClaim
	}
	if err := writeStatus(ctx, client, job.Args.ItemID, "completed"); err != nil {
		return err
	}
	completed, err := river.JobCompleteTx[*riversqlite.Driver](ctx, tx, job)
	if err != nil {
		return err
	}
	if completed.State != rivertype.JobStateCompleted {
		return fmt.Errorf("River completion returned state %q", completed.State)
	}
	return nil
}
