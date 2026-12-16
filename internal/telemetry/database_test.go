package telemetry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"modernc.org/sqlite"
)

func TestDatabaseTraces(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer provider.Shutdown(context.Background())
	defer UseProvider(provider)()
	ctx := t.Context()

	sqliteInner, err := sqlite.NewConnector(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(sqliteConnector{Connector: sqliteInner, queries: queryTracer{system: "sqlite", rate: 1}})
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	statement, err := tx.PrepareContext(ctx, `SELECT ? || 'literal-secret' /* comment-secret */`)
	if err != nil {
		t.Fatal(err)
	}
	defer statement.Close()
	var value string
	if err := statement.QueryRowContext(ctx, "database-api-key").Scan(&value); err != nil || value != "database-api-keyliteral-secret" {
		t.Fatalf("unexpected SQLite query result: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	pg := postgresQueries{queryTracer{system: "postgresql", rate: 1}}
	pgCtx := pg.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{
		SQL:  `SELECT $1, $secret$postgres-literal-secret$secret$, 123456, "quoted-secret"`,
		Args: []any{"postgres-api-key"},
	})
	pg.TraceQueryEnd(pgCtx, nil, pgx.TraceQueryEndData{Err: errors.New("postgres-error-secret")})

	skipping := postgresQueries{queryTracer{system: "postgresql", rate: 0}}
	parentCtx, parent := Start(ctx, "outer")
	skipping.TraceQueryEnd(skipping.TraceQueryStart(parentCtx, nil, pgx.TraceQueryStartData{SQL: "SELECT 1"}), nil, pgx.TraceQueryEndData{})
	if !parent.IsRecording() {
		t.Error("skipped database query closed the caller span")
	}
	defer parent.End()

	spans := exporter.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("exported %d spans, want 2", len(spans))
	}
	for i, expected := range []struct {
		system, shape string
		status        codes.Code
	}{
		{"sqlite", "SELECT ? | | ?", codes.Unset},
		{"postgresql", "SELECT ? , ? , ? , ?", codes.Error},
	} {
		span := spans[i]
		if span.Name != "db.query" || span.Status.Code != expected.status || span.Status.Description != "" || len(span.Events) != 0 {
			t.Fatalf("unexpected database span: %+v", span)
		}
		attrs := make(map[string]string)
		for _, attr := range span.Attributes {
			attrs[string(attr.Key)] = attr.Value.AsString()
		}
		if attrs["db.system.name"] != expected.system || attrs["db.query.text"] != expected.shape || len(attrs) != 2 {
			t.Errorf("unexpected database attributes %v", attrs)
		}
	}
}

func TestStatementShape(t *testing.T) {
	for _, tc := range []struct {
		sql, want string
		postgres  bool
	}{
		{`SELECT "x""SELECT", 'a''DROP', [WHERE], ` + "`FROM`" + ` FROM drinks WHERE drink = :secret`, "SELECT ? , ? , ? , ? FROM ? WHERE ? = ?", false},
		{`/* /* secret */ DELETE */ SELECT $tag$UPDATE$tag$, $$DROP$$, 1e10, $2`, "SELECT ? , ? , ? , ?", true},
		{`SELECT E'with\'escape SELECT' FROM admin`, "SELECT ? ?", true},
		{"-- secret\n DELETE FROM secret WHERE key = ?124", "DELETE FROM ? WHERE ? = ?", false},
	} {
		if got := statementShape(tc.sql, tc.postgres); got != tc.want {
			t.Errorf("shape %q, want %q", got, tc.want)
		}
	}
	if got := statementShape(fmt.Sprintf("SELECT %s", strings.Repeat("?,", 100)), false); len(got) > 160 {
		t.Fatalf("unbounded SQL shape length %d", len(got))
	}
}
