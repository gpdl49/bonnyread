package storetest

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"
)

func MigrateRiver(ctx context.Context, db *sql.DB, postgres bool) error {
	if postgres {
		migrator, err := rivermigrate.New(riverdatabasesql.New(db), nil)
		if err == nil {
			_, err = migrator.Migrate(ctx, rivermigrate.DirectionUp, nil)
		}
		return err
	}
	migrator, err := rivermigrate.New(riversqlite.New(db), nil)
	if err == nil {
		_, err = migrator.Migrate(ctx, rivermigrate.DirectionUp, nil)
	}
	return err
}

// DumpTable returns the column names followed by every row.
func DumpTable(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	return DumpSelect(t, db, "SELECT * FROM "+table+" ORDER BY id")
}

// DumpColumns dumps only the columns of an earlier dump's header, so a
// later expand-only migration that adds a column does not count as a change.
func DumpColumns(t *testing.T, db *sql.DB, table, header string) []string {
	t.Helper()
	columns := strings.Split(header, ",")
	for i, column := range columns {
		columns[i] = `"` + column + `"`
	}
	return DumpSelect(t, db, "SELECT "+strings.Join(columns, ", ")+" FROM "+table+" ORDER BY id")
}

func DumpSelect(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	dump := []string{strings.Join(columns, ",")}
	for rows.Next() {
		values, targets := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			t.Fatal(err)
		}
		dump = append(dump, fmt.Sprintf("%#v", values))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return dump
}

// AddLaterItemSlotColumns lets today's client use item_slots on an older
// schema. The returned function removes the columns again.
func AddLaterItemSlotColumns(t *testing.T, db *sql.DB) (drop func()) {
	t.Helper()
	alter := func(changes ...string) {
		t.Helper()
		for _, change := range changes {
			if _, err := db.ExecContext(t.Context(), "ALTER TABLE item_slots "+change); err != nil {
				t.Fatal(err)
			}
		}
	}
	alter("ADD COLUMN target_edition_id bigint", "ADD COLUMN edition_locked boolean NOT NULL DEFAULT false")
	return func() {
		t.Helper()
		alter("DROP COLUMN target_edition_id", "DROP COLUMN edition_locked")
	}
}
