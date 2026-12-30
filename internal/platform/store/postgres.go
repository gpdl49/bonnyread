package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

// DatabaseConfig is bootstrap-only. Its connection string is kept out of
// formatting and serialization, including when embedded in the App config.
// DatabaseConfig selects SQLite (empty) or PostgreSQL and how the node opens
// it. listenDSN is BONNYREAD_DB_LISTEN_DSN (DEP-018); migrateOff is BONNYREAD_MIGRATE=off
// (DEP-053, DEP-092).
type DatabaseConfig struct {
	dsn        string
	listenDSN  string
	migrateOff bool
	maxConns   int32
}

func PostgreSQL(dsn string) DatabaseConfig     { return DatabaseConfig{dsn: dsn} }
func (DatabaseConfig) String() string          { return "[database configuration]" }
func (config DatabaseConfig) GoString() string { return config.String() }
func (config DatabaseConfig) IsPostgres() bool { return config.dsn != "" }

func ParseDatabaseConfig(dsn string) (DatabaseConfig, error) {
	switch {
	case dsn == "":
		return DatabaseConfig{}, nil
	case strings.HasPrefix(dsn, "postgres://"), strings.HasPrefix(dsn, "postgresql://"):
		if _, err := pgxpool.ParseConfig(dsn); err != nil {
			return DatabaseConfig{}, errors.New("invalid PostgreSQL DSN")
		}
		return PostgreSQL(dsn), nil
	default:
		return DatabaseConfig{}, errors.New("BONNYREAD_DB_DSN must be a PostgreSQL URL or empty for SQLite")
	}
}

// WithListenDSN sets BONNYREAD_DB_LISTEN_DSN: the connection for LISTEN sessions
// (River's listener and the change doorbells). It must be a direct or
// session-pooled PostgreSQL connection (DEP-018). Empty means BONNYREAD_DB_DSN.
func (config DatabaseConfig) WithListenDSN(dsn string) (DatabaseConfig, error) {
	if dsn == "" {
		config.listenDSN = ""
		return config, nil
	}
	if !config.IsPostgres() {
		return DatabaseConfig{}, errors.New("BONNYREAD_DB_LISTEN_DSN requires a PostgreSQL BONNYREAD_DB_DSN")
	}
	parsed, err := ParseDatabaseConfig(dsn)
	if err != nil || !parsed.IsPostgres() {
		return DatabaseConfig{}, errors.New("BONNYREAD_DB_LISTEN_DSN must be a PostgreSQL URL")
	}
	config.listenDSN = dsn
	return config, nil
}

// WithMaxConns sets the main PostgreSQL pool limit.
func (config DatabaseConfig) WithMaxConns(maxConns int32) DatabaseConfig {
	config.maxConns = maxConns
	return config
}

// WithoutMigrations is BONNYREAD_MIGRATE=off: the node never applies migrations and
// refuses to open a database that lacks a migration this binary needs.
func (config DatabaseConfig) WithoutMigrations() DatabaseConfig {
	config.migrateOff = true
	return config
}

// MigrationsOff reports BONNYREAD_MIGRATE=off.
func (config DatabaseConfig) MigrationsOff() bool { return config.migrateOff }

// ErrMigrationsPending means BONNYREAD_MIGRATE=off and the database lacks migrations
// this binary needs (DEP-092).
var ErrMigrationsPending = errors.New("database migrations are pending and BONNYREAD_MIGRATE=off")

func OpenConfigured(ctx context.Context, directory string, config DatabaseConfig, backups BackupOptions) (*Store, error) {
	if !config.IsPostgres() {
		return openSQLite(ctx, directory, backups, !config.migrateOff)
	}
	if err := os.MkdirAll(directory, 0750); err != nil {
		return nil, err
	}
	pool, db, err := config.openPostgres(ctx)
	if err != nil {
		return nil, err
	}
	if config.migrateOff {
		var reason string
		if reason, err = postgresPending(ctx, db); err == nil && reason != "" {
			err = fmt.Errorf("%w: %s", ErrMigrationsPending, reason)
		}
	} else {
		err = migratePostgres(ctx, db, pool)
	}
	if err != nil {
		db.Close()
		pool.Close()
		return nil, err
	}
	listener := pool
	if config.listenDSN != "" {
		if listener, err = openListenPool(ctx, config.listenDSN); err != nil {
			db.Close()
			pool.Close()
			return nil, err
		}
	}
	return &Store{
		State: &State{DB: db, close: func() error {
			err := db.Close()
			pool.Close()
			if listener != pool {
				listener.Close()
			}
			return err
		}},
		Catalog:  newCatalog(ent.Driver(entsql.OpenDB(dialect.Postgres, db))),
		postgres: pool,
		listener: listener,
	}, nil
}

// openListenPool opens the BONNYREAD_DB_LISTEN_DSN pool. It holds only LISTEN sessions:
// River's leader/notifier listener and the change doorbells.
func openListenPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid BONNYREAD_DB_LISTEN_DSN")
	}
	config.MaxConns = 4
	config.ConnConfig.RuntimeParams["timezone"] = "UTC"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, errors.New("could not initialize the PostgreSQL LISTEN pool")
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		// pgx connection errors can contain credentials or DSN text.
		return nil, errors.New("could not connect to PostgreSQL with BONNYREAD_DB_LISTEN_DSN")
	}
	return pool, nil
}

// OpenPostgresDB opens an existing PostgreSQL database without migrating it.
func (config DatabaseConfig) OpenPostgresDB(ctx context.Context) (*sql.DB, func(), error) {
	if !config.IsPostgres() {
		return nil, nil, errors.New("PostgreSQL configuration is required")
	}
	pool, db, err := config.openPostgres(ctx)
	if err != nil {
		return nil, nil, err
	}
	return db, func() {
		_ = db.Close()
		pool.Close()
	}, nil
}

// MigratePostgres prepares a catalog without starting the application or
// creating an Owner. A copy target needs this schema and no installation data.
func (config DatabaseConfig) MigratePostgres(ctx context.Context) error {
	if !config.IsPostgres() {
		return errors.New("PostgreSQL configuration is required")
	}
	pool, db, err := config.openPostgres(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	defer db.Close()
	return migratePostgres(ctx, db, pool)
}

func (database DatabaseConfig) openPostgres(ctx context.Context) (*pgxpool.Pool, *sql.DB, error) {
	config, err := pgxpool.ParseConfig(database.dsn)
	if err != nil {
		return nil, nil, errors.New("invalid PostgreSQL DSN")
	}
	maxConns := database.maxConns
	if maxConns == 0 {
		maxConns = 20
	}
	config.MaxConns = maxConns
	config.ConnConfig.RuntimeParams["timezone"] = "UTC"
	if telemetry.Enabled() {
		config.ConnConfig.Tracer = telemetry.PostgresQueries()
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, nil, errors.New("could not initialize PostgreSQL pool")
	}
	db := stdlib.OpenDBFromPool(pool)
	var version int
	if err := db.QueryRowContext(ctx, "SELECT current_setting('server_version_num')::integer").Scan(&version); err != nil {
		db.Close()
		pool.Close()
		// pgx parse and connection errors can contain credentials or DSN text.
		return nil, nil, errors.New("could not connect to PostgreSQL")
	}
	if version < 150000 {
		db.Close()
		pool.Close()
		return nil, nil, errors.New("PostgreSQL 15 or newer is required")
	}
	return pool, db, nil
}

const migrationLock int64 = 0x426f6e6e79524541

func migratePostgres(ctx context.Context, db *sql.DB, pool *pgxpool.Pool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return errors.New("could not acquire PostgreSQL migration connection")
	}
	defer func() {
		// End the session even if acquiring the lock timed out just after
		// the server granted it.
		release, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Hijack().Close(release)
	}()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLock); err != nil {
		return fmt.Errorf("lock PostgreSQL migrations: %w", err)
	}
	if err := migrateCatalogDialect(ctx, db, dialect.Postgres, ""); err != nil {
		return fmt.Errorf("migrate PostgreSQL catalog: %w", err)
	}
	migrations, err := rivermigrate.New(riverdatabasesql.New(db), nil)
	if err != nil {
		return err
	}
	if _, err := migrations.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("migrate PostgreSQL River queue: %w", err)
	}
	return nil
}

// Bootstrap serializes startup steps that can create catalog rows and media
// markers. Other App transactions can use the catalog while this runs.
func (store *Store) Bootstrap(ctx context.Context, work func() error) error {
	if !store.IsPostgres() {
		return work()
	}
	tx, err := store.State.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "LOCK TABLE bonnyread_atlas_revisions IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		return err
	}
	return work()
}
