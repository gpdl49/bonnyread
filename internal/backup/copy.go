package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"entgo.io/ent/dialect/sql/schema"
	"entgo.io/ent/schema/field"
)

// CopyToPostgres copies the current catalog and durable River rows in one
// transaction. reference is a freshly migrated SQLite catalog that defines
// which PostgreSQL rows are default migration seeds.
func CopyToPostgres(ctx context.Context, source, target, reference *sql.DB, targetVersion string) (map[string]int64, error) {
	tables, err := logicalTables()
	if err != nil {
		return nil, err
	}
	src, err := source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer src.Rollback()
	seeds, err := reference.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer seeds.Rollback()
	dst, err := target.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer dst.Rollback()
	// Exclude App catalog writers before taking locks on their data tables.
	if _, err := dst.ExecContext(ctx, "LOCK TABLE bonnyread_atlas_revisions IN EXCLUSIVE MODE"); err != nil {
		return nil, err
	}
	var version string
	err = dst.QueryRowContext(ctx, "SELECT version FROM bonnyread_atlas_revisions ORDER BY version DESC LIMIT 1").Scan(&version)
	if err != nil || version != targetVersion {
		return nil, errors.New("PostgreSQL target must have this build's catalog schema")
	}
	riverTables := []string{"river_job", "river_queue", "river_leader"}
	tableNames := slices.Clone(riverTables)
	for _, table := range tables {
		tableNames = append(tableNames, table.Name)
	}
	if _, err := dst.ExecContext(ctx, "LOCK TABLE "+strings.Join(tableNames, ", ")+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return nil, err
	}
	for _, table := range riverTables {
		n, err := countCopyRows(ctx, dst, table)
		if err != nil {
			return nil, err
		}
		if n != 0 {
			return nil, fmt.Errorf("%s: %w", table, ErrImportTargetNotEmpty)
		}
	}
	for _, table := range tables {
		if !slices.Contains(migrationSeededTables, table.Name) {
			continue
		}
		if err := checkCopySeeds(ctx, dst, seeds, table); err != nil {
			return nil, fmt.Errorf("%s: %w", table.Name, err)
		}
	}
	if err := clearMigrationSeeds(ctx, dst, tables); err != nil {
		return nil, err
	}

	counts := make(map[string]int64, len(tables)+2)
	for _, table := range tables {
		n, err := copyCatalogTable(ctx, src, dst, table)
		if err != nil {
			return nil, fmt.Errorf("copy %s: %w", table.Name, err)
		}
		counts[table.Name] = n
	}
	for _, river := range riverCopyTables {
		n, err := copyRiverTable(ctx, src, dst, river)
		if err != nil {
			return nil, fmt.Errorf("copy %s: %w", river.name, err)
		}
		counts[river.name] = n
	}
	for table, want := range counts {
		got, err := countCopyRows(ctx, dst, table)
		if err != nil {
			return nil, err
		}
		if got != want {
			return nil, fmt.Errorf("%s: copied %d rows, target contains %d", table, want, got)
		}
	}
	if err := dst.Commit(); err != nil {
		return nil, err
	}
	return counts, nil
}

func countCopyRows(ctx context.Context, tx *sql.Tx, table string) (int64, error) {
	var count int64
	err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+identifier(table)).Scan(&count)
	return count, err
}

func checkCopySeeds(ctx context.Context, target, reference *sql.Tx, table *schema.Table) error {
	got, err := countCopyRows(ctx, target, table.Name)
	if err != nil || got == 0 {
		return err
	}
	want, err := countCopyRows(ctx, reference, table.Name)
	if err != nil {
		return err
	}
	if got != want {
		return ErrImportTargetNotEmpty
	}
	readSeeds := func(tx *sql.Tx) ([]byte, error) {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		_, err := readLogicalRows(ctx, tx, table, false, func(row []any) error {
			for i, column := range table.Columns {
				switch column.Type {
				case field.TypeTime:
					// Seed times vary with the installation.
					row[i] = nil
				case field.TypeJSON:
					if row[i] != nil {
						var canonical any
						decoder := json.NewDecoder(strings.NewReader(row[i].(string)))
						decoder.UseNumber()
						if err := decoder.Decode(&canonical); err != nil {
							return err
						}
						row[i] = canonical
					}
				}
			}
			return enc.Encode(row)
		})
		return buf.Bytes(), err
	}
	actual, err := readSeeds(target)
	if err != nil {
		return err
	}
	expected, err := readSeeds(reference)
	if err != nil {
		return err
	}
	if !bytes.Equal(actual, expected) {
		return ErrImportTargetNotEmpty
	}
	return nil
}

func copyCatalogTable(ctx context.Context, source, target *sql.Tx, table *schema.Table) (int64, error) {
	insert, err := prepareLogicalInsert(ctx, target, table, DialectPostgres)
	if err != nil {
		return 0, err
	}
	defer insert.Close()
	count, err := readLogicalRows(ctx, source, table, false, func(row []any) error {
		if _, err := insert.ExecContext(ctx, row...); err != nil {
			// Constraint errors can echo values from a row, including secrets.
			return errors.New("source row violates the PostgreSQL schema")
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if len(table.PrimaryKey) == 1 && table.PrimaryKey[0].Increment {
		if err := copySequence(ctx, source, target, table.Name, table.PrimaryKey[0].Name); err != nil {
			return 0, err
		}
	}
	return count, nil
}

func copySequence(ctx context.Context, source, target *sql.Tx, table, column string) error {
	var highWater int64
	err := source.QueryRowContext(ctx, "SELECT seq FROM sqlite_sequence WHERE name = ?", table).Scan(&highWater)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return restartPostgresSequence(ctx, target, table, column, highWater)
}

// River's job and queue records are durable. Elections, clients, migration
// ledgers and SQLite notification outbox entries are local to each backend.
type riverCopyTable struct {
	name, selectSQL, insertSQL string
}

var riverCopyTables = []riverCopyTable{
	{
		name: "river_job",
		selectSQL: `SELECT id, json(args), attempt, attempted_at, json(attempted_by),
			created_at, json(errors), finalized_at, kind, max_attempts, json(metadata), priority,
			queue, state, scheduled_at, json(tags), unique_key, unique_states FROM river_job ORDER BY id`,
		insertSQL: `INSERT INTO river_job (
			id, args, attempt, attempted_at, attempted_by, created_at, errors, finalized_at, kind,
			max_attempts, metadata, priority, queue, state, scheduled_at, tags, unique_key, unique_states)
			VALUES ($1,$2,$3,$4,ARRAY(SELECT jsonb_array_elements_text(NULLIF($5::jsonb, 'null'::jsonb))),
			$6,ARRAY(SELECT jsonb_array_elements(NULLIF($7::jsonb, 'null'::jsonb))),$8,$9,$10,$11,$12,$13,$14,$15,
			ARRAY(SELECT jsonb_array_elements_text($16::jsonb)),$17,$18::int::bit(8))`,
	},
	{
		name:      "river_queue",
		selectSQL: "SELECT name, created_at, json(metadata), paused_at, updated_at FROM river_queue ORDER BY name",
		insertSQL: "INSERT INTO river_queue (name, created_at, metadata, paused_at, updated_at) VALUES ($1,$2,$3,$4,$5)",
	},
}

func copyRiverTable(ctx context.Context, source, target *sql.Tx, table riverCopyTable) (int64, error) {
	rows, err := source.QueryContext(ctx, table.selectSQL)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	values, pointers := make([]any, len(columns)), make([]any, len(columns))
	for i := range values {
		pointers[i] = &values[i]
	}
	stmt, err := target.PrepareContext(ctx, table.insertSQL)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	var count int64
	for rows.Next() {
		if err := rows.Scan(pointers...); err != nil {
			return 0, err
		}
		if _, err := stmt.ExecContext(ctx, values...); err != nil {
			return 0, errors.New("source row violates the PostgreSQL River schema")
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	_ = rows.Close()
	if table.name == "river_job" {
		if err := copySequence(ctx, source, target, table.name, "id"); err != nil {
			return 0, err
		}
	}
	return count, nil
}
