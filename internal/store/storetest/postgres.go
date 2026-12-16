// Package storetest provides isolated PostgreSQL schemas for integration tests.
package storetest

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func PostgresDSN(t testing.TB) string {
	t.Helper()
	raw := os.Getenv("BONNYREAD_TEST_POSTGRES_DSN")
	if raw == "" {
		t.Skip("set BONNYREAD_TEST_POSTGRES_DSN to run PostgreSQL conformance")
	}
	dsn, err := url.Parse(raw)
	if err != nil || (dsn.Scheme != "postgres" && dsn.Scheme != "postgresql") {
		t.Fatal("BONNYREAD_TEST_POSTGRES_DSN must be a PostgreSQL URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatal("could not connect to the PostgreSQL test database")
	}
	schema := "bonnyread_" + uuid.New().String()
	identifier := pgx.Identifier{schema}.Sanitize()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		defer admin.Close(ctx)
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+identifier+" CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+identifier); err != nil {
		t.Fatalf("create test schema: %v", err)
	}
	params := dsn.Query()
	params.Set("search_path", identifier)
	dsn.RawQuery = params.Encode()
	return dsn.String()
}
