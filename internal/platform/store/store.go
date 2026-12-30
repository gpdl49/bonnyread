// Package store owns the database catalog, migration gate and River claims.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

var ErrStaleClaim = errors.New("stale River job claim")
var ErrSubjectBusy = errors.New("another running River job holds the subject")

type Store struct {
	// PcdFormatFacts reads test title facts for materialised custom formats. Set before workers start.
	PcdFormatFacts func(domain, title string) (cond.Facts, error)
	State          *State
	postgres       *pgxpool.Pool
	// listener serves LISTEN sessions (BONNYREAD_DB_LISTEN_DSN, DEP-018); it is
	// postgres unless a separate DSN is configured.
	listener *pgxpool.Pool
	Catalog  *ent.Client
	Queue    *river.Client[*sql.Tx]
	// OnPublish participates in the caller's outbox transaction. Set before workers start.
	OnPublish func(context.Context, *Tx, *ent.Event) error
	// AvailabilityObserver captures request availability before catalog writes.
	// Set during application setup, before workers start.
	AvailabilityObserver func(context.Context, *Tx, AvailabilityImpact) error
	// NodeID is recorded as each change-log row's origin node (PLT-067).
	NodeID string
	// Audience derives a change's ACL metadata when the publisher does not
	// pass one (PLT-067). Set before workers start.
	Audience func(topic, kind string, payload json.RawMessage) *Audience

	queueCutoff atomic.Pointer[time.Time]

	bells     doorbells
	ephemeral ephemeralHub
}

// State holds the database and its shutdown and snapshot operations.
type State struct {
	DB     *sql.DB
	close  func() error
	backup func(context.Context, string) error
}

func (state *State) Close() error { return state.close() }

var ErrExternalBackup = errors.New("PostgreSQL physical backups and restores require external tooling")

func (state *State) Backup(ctx context.Context, path string) error {
	if state.backup == nil {
		return ErrExternalBackup
	}
	return state.backup(ctx, path)
}

func (store *Store) IsPostgres() bool { return store.postgres != nil }

// listenPool is the pool for LISTEN sessions (BONNYREAD_DB_LISTEN_DSN, DEP-018).
func (store *Store) listenPool() *pgxpool.Pool {
	if store.listener != nil {
		return store.listener
	}
	return store.postgres
}

func Open(ctx context.Context, directory string) (*Store, error) {
	return OpenWithBackups(ctx, directory, BackupOptions{})
}

func OpenWithBackups(ctx context.Context, directory string, options BackupOptions) (*Store, error) {
	return openSQLite(ctx, directory, options, true)
}

func openSQLite(ctx context.Context, directory string, options BackupOptions, migrate bool) (*Store, error) {
	if migrate {
		seedTestCatalog(ctx, directory)
	}
	state, err := storage.Open(ctx, directory)
	if err != nil {
		return nil, err
	}
	if migrate {
		err = migrateState(ctx, state, directory, options)
	} else {
		var reason string
		if reason, err = sqlitePending(ctx, state.DB); err == nil && reason != "" {
			err = fmt.Errorf("%w: %s", ErrMigrationsPending, reason)
		}
	}
	if err != nil {
		state.Close()
		return nil, err
	}
	return &Store{
		State:   &State{DB: state.DB, close: state.Close, backup: state.Backup},
		Catalog: newCatalog(ent.Driver(entsql.OpenDB(dialect.SQLite, state.DB))),
	}, nil
}

// IOQueue is the library and payload file-work queue (PLT-032, IMP-093).
const IOQueue = "io"

// ConfigureQueue uses one worker slot per queue, except the io queue, which
// has PLT-032's two. Concurrency keys, not the pool size, serialize file work
// for one title (IMP-093). The default queue and the state-directory lock
// serialize workflows on this SQLite deployment. River checks each worker's
// timeout before rescuing a running job.
func (store *Store) ConfigureQueue(workers *river.Workers, extraQueues ...string) error {
	queues := map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 1}}
	for _, name := range extraQueues {
		queues[name] = river.QueueConfig{MaxWorkers: 1}
		if name == IOQueue {
			queues[name] = river.QueueConfig{MaxWorkers: 2}
		}
	}
	for name, queue := range queues {
		series.SetWorkerPoolSize(name, queue.MaxWorkers)
	}
	var driver riverdriver.Driver[*sql.Tx] = riversqlite.New(store.State.DB)
	if store.IsPostgres() {
		driver = riverdatabasesql.NewWithPgxListener(store.State.DB, store.listenPool())
	}
	var err error
	store.Queue, err = river.NewClient(driver, &river.Config{
		Logger:                      slog.Default(),
		Workers:                     workers,
		Queues:                      queues,
		Middleware:                  append(telemetry.RiverMiddleware(), river.WorkerMiddlewareFunc(store.drainWorker)),
		Hooks:                       telemetry.RiverHooks(),
		JobTimeout:                  30 * time.Second,
		RescueStuckJobsAfter:        45 * time.Second,
		FetchPollInterval:           500 * time.Millisecond,
		CompletedJobRetentionPeriod: 7 * 24 * time.Hour,
		CancelledJobRetentionPeriod: 7 * 24 * time.Hour,
		DiscardedJobRetentionPeriod: 14 * 24 * time.Hour,
	})
	return err
}

// Close releases the process writer lock after the caller stops the workers.
func (store *Store) Close() error {
	return store.State.Close()
}

type transactionDriver struct{ *entsql.Driver }

func (driver transactionDriver) Tx(context.Context) (dialect.Tx, error) {
	return dialect.NopTx(driver), nil
}

func (transactionDriver) Close() error { return nil }

type Tx struct {
	availabilityObserver func(context.Context, *Tx, AvailabilityImpact) error
	availabilityObserved map[int64]struct{}
	availabilityChecks   []func() error
	pcdFormatFacts       func(domain, title string) (cond.Facts, error)
	SQL                  *sql.Tx
	Catalog              *ent.Client
	onPublish            func(context.Context, *Tx, *ent.Event) error
	postgres             bool
	node                 string
	audience             func(topic, kind string, payload json.RawMessage) *Audience
	// txid caches pg_current_xact_id() once the transaction publishes.
	txid   int64
	rung   bool
	fenced bool
}

func (store *Store) Transact(ctx context.Context, work func(*Tx) error) error {
	tx, err := store.State.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	engine := dialect.SQLite
	if store.IsPostgres() {
		engine = dialect.Postgres
		// Existing catalog operations use read-then-write invariants under
		// SQLite's immediate writer lock. Take a common row lock before any
		// reads to preserve them and order committed SSE IDs on PostgreSQL.
		if _, err := tx.ExecContext(ctx, "SELECT version FROM bonnyread_atlas_revisions ORDER BY version LIMIT 1 FOR UPDATE"); err != nil {
			return err
		}
	}
	driver := transactionDriver{entsql.NewDriver(engine, entsql.Conn{ExecQuerier: tx})}
	workTx := &Tx{SQL: tx, Catalog: newCatalog(ent.Driver(driver)), onPublish: store.OnPublish, pcdFormatFacts: store.PcdFormatFacts,
		postgres: store.IsPostgres(), node: store.NodeID, audience: store.Audience, availabilityObserver: store.AvailabilityObserver}
	if err := work(workTx); err != nil {
		return err
	}
	for _, check := range workTx.availabilityChecks {
		if err := check(); err != nil {
			return err
		}
	}
	if workTx.fenced && store.queueWorkExpired() {
		return ErrStaleClaim
	}
	return tx.Commit()
}

func (store *Store) CheckAttempt(ctx context.Context, tx *Tx, attempt *rivertype.JobRow) error {
	if store.queueWorkExpired() {
		return ErrStaleClaim
	}
	tx.fenced = true
	if store.IsPostgres() {
		// Prevent River cancellation, rescue and completion from changing
		// the attempt between the fence read and the transaction commit.
		if _, err := tx.SQL.ExecContext(ctx, "SELECT id FROM river_job WHERE id = $1 FOR UPDATE", attempt.ID); err != nil {
			return err
		}
	}
	current, err := store.Queue.JobGetTx(ctx, tx.SQL, attempt.ID)
	if errors.Is(err, rivertype.ErrNotFound) {
		return ErrStaleClaim
	}
	if err != nil {
		return err
	}
	if current.State != rivertype.JobStateRunning || current.Attempt != attempt.Attempt ||
		current.AttemptedAt == nil || attempt.AttemptedAt == nil ||
		!current.AttemptedAt.Equal(*attempt.AttemptedAt) || !slices.Equal(current.AttemptedBy, attempt.AttemptedBy) {
		return ErrStaleClaim
	}
	// River marks the cancellation request on a running row before the
	// worker receives it. Fence that interval in the same write transaction.
	var metadata struct {
		CancelAttemptedAt *time.Time `json:"cancel_attempted_at"`
	}
	if err := json.Unmarshal(current.Metadata, &metadata); err != nil {
		return fmt.Errorf("read River job cancellation metadata: %w", err)
	}
	if metadata.CancelAttemptedAt != nil {
		return ErrStaleClaim
	}
	return nil
}

type Fence struct {
	Subject    string
	Generation int64
}

func (store *Store) Claim(ctx context.Context, subject string, attempt *rivertype.JobRow) (Fence, error) {
	return store.claim(ctx, subject, attempt, false)
}

// ClaimIdle takes a subject fence only if no other running attempt holds it.
// The check and claim share a transaction so concurrent jobs cannot both
// see an idle subject and then replace each other's fences.
func (store *Store) ClaimIdle(ctx context.Context, subject string, attempt *rivertype.JobRow) (Fence, error) {
	return store.claim(ctx, subject, attempt, true)
}

func (store *Store) claim(ctx context.Context, subject string, attempt *rivertype.JobRow, idleOnly bool) (Fence, error) {
	claim := Fence{Subject: subject, Generation: 1}
	err := store.Transact(ctx, func(tx *Tx) error {
		if err := store.CheckAttempt(ctx, tx, attempt); err != nil {
			return err
		}
		prior, err := tx.Catalog.Subject.Get(ctx, subject)
		switch {
		case ent.IsNotFound(err):
			return tx.Catalog.Subject.Create().SetID(subject).SetGeneration(claim.Generation).SetJobID(attempt.ID).SetAttempt(attempt.Attempt).Exec(ctx)
		case err != nil:
			return err
		default:
			if idleOnly && prior.JobID != attempt.ID {
				holder, err := store.Queue.JobGetTx(ctx, tx.SQL, prior.JobID)
				switch {
				case errors.Is(err, rivertype.ErrNotFound):
				case err != nil:
					return err
				case holder.State == rivertype.JobStateRunning && holder.Attempt == prior.Attempt:
					return ErrSubjectBusy
				}
			}
			claim.Generation = prior.Generation + 1
			return prior.Update().SetGeneration(claim.Generation).SetJobID(attempt.ID).SetAttempt(attempt.Attempt).Exec(ctx)
		}
	})
	return claim, err
}

func (store *Store) CheckFence(ctx context.Context, tx *Tx, claim Fence, attempt *rivertype.JobRow) error {
	if err := store.CheckAttempt(ctx, tx, attempt); err != nil {
		return err
	}
	active, err := tx.Catalog.Subject.Get(ctx, claim.Subject)
	if ent.IsNotFound(err) {
		return ErrStaleClaim
	}
	if err != nil {
		return err
	}
	if active.Generation != claim.Generation || active.JobID != attempt.ID || active.Attempt != attempt.Attempt {
		return ErrStaleClaim
	}
	return nil
}

func Complete[T river.JobArgs](ctx context.Context, store *Store, claim Fence, job *river.Job[T], work func(*Tx) error) error {
	return store.Transact(ctx, func(tx *Tx) error {
		if err := store.CheckFence(ctx, tx, claim, job.JobRow); err != nil {
			return err
		}
		if err := work(tx); err != nil {
			return err
		}
		var completed *river.Job[T]
		var err error
		if store.IsPostgres() {
			completed, err = river.JobCompleteTx[*riverdatabasesql.Driver](ctx, tx.SQL, job)
		} else {
			completed, err = river.JobCompleteTx[*riversqlite.Driver](ctx, tx.SQL, job)
		}
		if err != nil {
			return err
		}
		if completed.State != rivertype.JobStateCompleted {
			return fmt.Errorf("unexpected River completion state %q", completed.State)
		}
		return nil
	})
}

func (tx *Tx) Publish(ctx context.Context, topic, kind string, payload any) error {
	return tx.PublishFor(ctx, topic, kind, payload, nil)
}

// PublishFor appends a change-log row in the transaction (PLT-063, PLT-067).
// A nil audience uses the store's Audience rule for the topic and type. On
// PostgreSQL the row records the transaction ID for ordered delivery and the
// commit rings the bonnyread_events doorbell (PLT-068–069).
func (tx *Tx) PublishFor(ctx context.Context, topic, kind string, payload any, audience *Audience) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if audience == nil && tx.audience != nil {
		audience = tx.audience(topic, kind, body)
	}
	create := tx.Catalog.Event.Create().SetType(kind).SetTopic(topic).SetData(body).SetOriginNode(tx.node)
	if audience != nil {
		acl, err := json.Marshal(audience)
		if err != nil {
			return err
		}
		create.SetAudience(acl)
	}
	if tx.postgres {
		if tx.txid == 0 {
			if err := tx.SQL.QueryRowContext(ctx, "SELECT pg_current_xact_id()::text::bigint").Scan(&tx.txid); err != nil {
				return err
			}
		}
		create.SetTxid(tx.txid)
	}
	if tx.onPublish == nil {
		err = create.Exec(ctx)
	} else {
		var row *ent.Event
		row, err = create.Save(ctx)
		if err == nil {
			err = tx.onPublish(ctx, tx, row)
		}
	}
	if err != nil {
		return err
	}
	if tx.postgres && !tx.rung {
		// PostgreSQL delivers the notice at commit and drops it on rollback.
		if _, err := tx.SQL.ExecContext(ctx, "SELECT pg_notify($1, current_schema())", EventsChannel); err != nil {
			return err
		}
		tx.rung = true
	}
	if tx.postgres && topic == "root_folders" {
		_, err = tx.SQL.ExecContext(ctx, "SELECT pg_notify($1, current_schema())", WatchRootsChannel)
	}
	return err
}
