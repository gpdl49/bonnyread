package main

import (
	"os"
	"testing"

	"entgo.io/ent/dialect"
)

func TestMigrationDrift(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		t.Run(engine, func(t *testing.T) {
			dsn := os.Getenv("BONNYREAD_TEST_POSTGRES_DSN")
			if engine == dialect.Postgres && dsn == "" {
				t.Skip("set BONNYREAD_TEST_POSTGRES_DSN to replay PostgreSQL migrations")
			}
			if err := run(t.Context(), engine, "check", true, dsn, ".."); err != nil {
				t.Fatal(err)
			}
		})
	}
}
