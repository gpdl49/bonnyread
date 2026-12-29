package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const dbCopyUsage = "usage: bonnyread db copy --from sqlite:<path> --to postgres:<dsn>"

func runDatabaseCopy(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("bonnyread db copy", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // Flag diagnostics may echo credentials.
	from := flags.String("from", "", "stopped SQLite catalog")
	to := flags.String("to", "", "empty, migrated PostgreSQL target")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return errors.New(dbCopyUsage)
	}
	path, sqlite := strings.CutPrefix(*from, "sqlite:")
	if !sqlite || path == "" || *to == "" {
		return errors.New(dbCopyUsage)
	}
	var target store.DatabaseConfig
	if strings.HasPrefix(*to, "postgres://") || strings.HasPrefix(*to, "postgresql://") {
		var err error
		target, err = store.ParseDatabaseConfig(*to)
		if err != nil {
			return err
		}
	} else if dsn, ok := strings.CutPrefix(*to, "postgres:"); ok && strings.TrimSpace(dsn) != "" {
		target = store.PostgreSQL(dsn)
	} else {
		return errors.New(dbCopyUsage)
	}
	counts, err := store.CopySQLiteToPostgres(ctx, path, target)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "Copied and verified rows per table.")
	return json.NewEncoder(out).Encode(counts)
}

func runMigration(ctx context.Context, args []string) error {
	if len(args) != 1 || args[0] != "up" {
		return errors.New("usage: bonnyread migrate up")
	}
	database, err := databaseConfig()
	if err != nil {
		return err
	}
	if !database.IsPostgres() {
		// The SQLite catalog migrates when it opens, behind the writer lock
		// and a DEP-093 pre-migration snapshot.
		db, err := store.Open(ctx, stateDirectory())
		if err != nil {
			return err
		}
		return db.Close()
	}
	return database.MigratePostgres(ctx)
}
