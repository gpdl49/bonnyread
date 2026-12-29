// Command migrationgen writes or checks versioned ent/Atlas catalog migrations.
//
// ent never plans DROP TABLE. Pass -drop-table for each table whose ent schema
// was removed (SQLite only; write the PostgreSQL drop by hand); the table must
// exist in the replayed migration directory and must no longer be part of the
// ent schema.
//
// Pass -rehash after renaming a migration file (for example to give it a
// version later than every existing one) to rewrite atlas.sum for the
// selected dialect.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"

	"ariga.io/atlas/sql/migrate"
	atlas "ariga.io/atlas/sql/schema"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"

	entmigrate "github.com/gpdl49/bonnyread/internal/platform/store/ent/migrate"
)

func main() {
	name := flag.String("name", "first_live", "migration name")
	engine := flag.String("dialect", dialect.SQLite, "sqlite or postgres")
	check := flag.Bool("check", false, "fail on schema drift without writing a migration")
	version := flag.String("version", "", "migration version for -drop-table (default: current UTC time)")
	var drops tableList
	flag.Var(&drops, "drop-table", "table to drop; repeatable; SQLite only; the ent schema must no longer define it")
	rehash := flag.Bool("rehash", false, "only rewrite atlas.sum for the selected dialect's directory")
	flag.Parse()
	ctx := context.Background()
	if *rehash || len(drops) > 0 {
		if err := maintain(ctx, *engine, *name, *version, drops, *rehash, "internal/platform/store"); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *version != "" {
		log.Fatal("-version is only supported with -drop-table")
	}
	if err := run(ctx, *engine, *name, *check, os.Getenv("BONNYREAD_TEST_POSTGRES_DSN"), "internal/platform/store"); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, engine, name string, check bool, dsn, root string) error {
	path := root + "/migrations"
	if engine == dialect.Postgres {
		path += "_postgres"
	}
	dir, err := migrate.NewLocalDir(path)
	if err != nil {
		return err
	}
	options := []schema.MigrateOption{schema.WithDir(dir), schema.WithFormatter(migrate.DefaultFormatter), schema.WithMigrationMode(schema.ModeReplay)}
	if check {
		options = append(options, schema.WithDiffHook(func(next schema.Differ) schema.Differ {
			return schema.DiffFunc(func(current, desired *atlas.Schema) ([]atlas.Change, error) {
				changes, err := next.Diff(current, desired)
				if err == nil && len(changes) != 0 {
					return nil, fmt.Errorf("%s migration replay differs from ent schema (%d changes)", engine, len(changes))
				}
				return changes, err
			})
		}))
	}
	var generator *schema.Atlas
	switch engine {
	case dialect.SQLite:
		dev, err := sql.Open("sqlite", "file:atlas-dev?mode=memory&_pragma=foreign_keys(1)")
		if err != nil {
			return err
		}
		defer dev.Close()
		dev.SetMaxOpenConns(1)
		generator, err = schema.NewMigrate(entsql.OpenDB(engine, dev), options...)
		if err != nil {
			return err
		}
	case dialect.Postgres:
		devURL, cleanup, err := postgresDev(ctx, dsn)
		if err != nil {
			return err
		}
		defer cleanup()
		generator, err = schema.NewMigrateURL(devURL, options...)
		if err != nil {
			return errors.New("could not configure Atlas PostgreSQL development connection")
		}
	default:
		return errors.New("migration dialect must be sqlite or postgres")
	}
	if err != nil {
		return err
	}
	return generator.NamedDiff(ctx, name, entmigrate.Tables...)
}

func postgresDev(ctx context.Context, dsn string) (string, func(), error) {
	if dsn == "" {
		return "", nil, errors.New("set BONNYREAD_TEST_POSTGRES_DSN for PostgreSQL migration generation")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return "", nil, errors.New("PostgreSQL development DSN must be a URL")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return "", nil, errors.New("invalid PostgreSQL development DSN")
	}
	admin := stdlib.OpenDB(*config)
	name := "atlas_" + uuid.New().String()
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+quoted); err != nil {
		admin.Close()
		return "", nil, errors.New("could not create an isolated PostgreSQL development schema")
	}
	params := parsed.Query()
	params.Set("search_path", name)
	parsed.RawQuery = params.Encode()
	return parsed.String(), func() {
		defer admin.Close()
		_, _ = admin.ExecContext(context.Background(), "DROP SCHEMA "+quoted+" CASCADE")
	}, nil
}

type tableList []string

func (l *tableList) String() string { return strings.Join(*l, ",") }

func (l *tableList) Set(value string) error {
	if value == "" {
		return errors.New("table name must not be empty")
	}
	*l = append(*l, value)
	return nil
}

// maintain rewrites atlas.sum (-rehash) or writes a SQLite DROP TABLE
// migration (-drop-table).
func maintain(ctx context.Context, engine, name, version string, drops []string, rehash bool, root string) error {
	path := root + "/migrations"
	if engine == dialect.Postgres {
		path += "_postgres"
	}
	dir, err := migrate.NewLocalDir(path)
	if err != nil {
		return err
	}
	if rehash {
		sum, err := dir.Checksum()
		if err != nil {
			return err
		}
		return migrate.WriteSumFile(dir, sum)
	}
	if engine != dialect.SQLite {
		return errors.New("-drop-table supports SQLite only; write the PostgreSQL DROP TABLE migration by hand")
	}
	dev, err := sql.Open("sqlite", "file:atlas-dev?mode=memory&_pragma=foreign_keys(1)")
	if err != nil {
		return err
	}
	defer dev.Close()
	dev.SetMaxOpenConns(1)
	return dropTables(ctx, dev, dir, name, version, drops)
}

// dropTables replays the directory, checks each requested table against the
// replayed schema and the ent schema, and writes a DROP TABLE migration.
func dropTables(ctx context.Context, dev *sql.DB, dir migrate.Dir, name, version string, drops []string) error {
	driver, err := atlassqlite.Open(dev)
	if err != nil {
		return err
	}
	executor, err := migrate.NewExecutor(driver, dir, &migrate.NopRevisionReadWriter{})
	if err != nil {
		return err
	}
	if err := executor.ExecuteN(ctx, 0); err != nil {
		return fmt.Errorf("replay migrations: %w", err)
	}
	current, err := driver.InspectSchema(ctx, "", nil)
	if err != nil {
		return err
	}
	desired := make(map[string]bool, len(entmigrate.Tables))
	for _, table := range entmigrate.Tables {
		desired[table.Name] = true
	}
	changes := make([]atlas.Change, 0, len(drops))
	for _, drop := range drops {
		if desired[drop] {
			return fmt.Errorf("table %q is still defined by the ent schema", drop)
		}
		table, ok := current.Table(drop)
		if !ok {
			return fmt.Errorf("table %q does not exist after replaying the migration directory", drop)
		}
		changes = append(changes, &atlas.DropTable{T: table})
	}
	plan, err := driver.PlanChanges(ctx, name, changes)
	if err != nil {
		return err
	}
	plan.Version = version
	return migrate.NewPlanner(driver, dir, migrate.PlanFormat(migrate.DefaultFormatter)).WritePlan(plan)
}
