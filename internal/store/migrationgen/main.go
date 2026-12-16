// Command migrationgen writes or checks versioned ent/Atlas catalog migrations.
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

	"ariga.io/atlas/sql/migrate"
	atlas "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"

	entmigrate "github.com/gpdl49/bonnyread/internal/store/ent/migrate"
)

func main() {
	name := flag.String("name", "first_live", "migration name")
	engine := flag.String("dialect", dialect.SQLite, "sqlite or postgres")
	check := flag.Bool("check", false, "fail on schema drift without writing a migration")
	flag.Parse()
	if err := run(context.Background(), *engine, *name, *check, os.Getenv("BONNYREAD_TEST_POSTGRES_DSN"), "internal/store"); err != nil {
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
