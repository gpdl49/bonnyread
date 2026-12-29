package backup

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"entgo.io/ent/dialect/sql/schema"
	"entgo.io/ent/schema/field"
	"github.com/google/uuid"
)

func logicalValue(column *schema.Column, value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	switch column.Type {
	case field.TypeJSON:
		var raw json.RawMessage
		switch v := value.(type) {
		case string:
			raw = json.RawMessage(v)
		case []byte:
			raw = json.RawMessage(v)
		}
		if !json.Valid(raw) {
			return nil, fmt.Errorf("invalid stored JSON")
		}
		return string(raw), nil
	case field.TypeUUID:
		var id uuid.UUID
		if err := id.Scan(value); err != nil {
			return nil, fmt.Errorf("invalid stored UUID")
		}
		return id.String(), nil
	case field.TypeBool:
		return driverBool(value)
	case field.TypeTime:
		if v, ok := value.(time.Time); ok {
			return v.UTC(), nil
		}
		return nil, fmt.Errorf("database driver returned %T for a timestamp", value)
	}
	if raw, ok := value.([]byte); ok && column.Type != field.TypeBytes {
		return string(raw), nil
	}
	return value, nil
}

func driverBool(value any) (bool, error) {
	switch v := value.(type) {
	case bool:
		return v, nil
	case int64:
		return v != 0, nil
	default:
		return false, fmt.Errorf("database driver returned %T for a boolean", v)
	}
}

func importTable(ctx context.Context, tx *sql.Tx, scanner *bufio.Scanner, pending bool, table *schema.Table, dialect string, sanitised bool) (int64, bool, error) {
	names, _ := tableColumns(table)
	var frame tableFrame
	if !pending || json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.Table != table.Name || !slices.Equal(frame.Columns, names) {
		return 0, false, fmt.Errorf("%w: missing or invalid table frame", ErrCorruptArchive)
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+identifier(table.Name)+")").Scan(&exists); err != nil {
		return 0, false, err
	}
	if exists {
		return 0, false, ErrImportTargetNotEmpty
	}
	statement, err := prepareLogicalInsert(ctx, tx, table, dialect)
	if err != nil {
		return 0, false, err
	}
	defer statement.Close()
	var count int64
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) > 0 && line[0] == '{' {
			return count, true, nil
		}
		var row []json.RawMessage
		if json.Unmarshal(line, &row) != nil || len(row) != len(names) {
			return 0, false, fmt.Errorf("%w: invalid row", ErrCorruptArchive)
		}
		if sanitised && omitSanitisedTable(table.Name) {
			return 0, false, fmt.Errorf("%w: sanitised archive contains %s", ErrCorruptArchive, table.Name)
		}
		values := make([]any, len(row))
		for i, column := range table.Columns {
			value, err := importValue(column, row[i])
			if err != nil {
				return 0, false, fmt.Errorf("%w: invalid %s value", ErrCorruptArchive, column.Name)
			}
			if sanitised {
				value = sanitiseValue(table.Name, column.Name, value)
			}
			values[i] = value
		}
		if _, err := statement.ExecContext(ctx, values...); err != nil {
			// Driver diagnostics can include a failed row's credentials.
			return 0, false, fmt.Errorf("%w: row %d does not satisfy the target schema", ErrCorruptArchive, count+1)
		}
		count++
	}
	return count, false, scanner.Err()
}

func prepareLogicalInsert(ctx context.Context, tx *sql.Tx, table *schema.Table, dialect string) (*sql.Stmt, error) {
	_, columns := tableColumns(table)
	markers := make([]string, len(columns))
	for i := range markers {
		markers[i] = "?"
		if dialect == DialectPostgres {
			markers[i] = "$" + strconv.Itoa(i+1)
		}
	}
	query := "INSERT INTO " + identifier(table.Name) + " (" + strings.Join(columns, ",") + ") VALUES (" + strings.Join(markers, ",") + ")"
	return tx.PrepareContext(ctx, query)
}

func importValue(column *schema.Column, raw json.RawMessage) (any, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	switch column.Type {
	case field.TypeJSON:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil || !json.Valid([]byte(value)) {
			return nil, fmt.Errorf("invalid JSON column")
		}
		return value, nil
	case field.TypeBytes:
		var value []byte
		err := json.Unmarshal(raw, &value)
		return value, err
	case field.TypeTime:
		var value time.Time
		err := json.Unmarshal(raw, &value)
		return value, err
	case field.TypeBool:
		var value bool
		err := json.Unmarshal(raw, &value)
		return value, err
	case field.TypeInt, field.TypeInt64:
		var value int64
		err := json.Unmarshal(raw, &value)
		return value, err
	case field.TypeFloat64:
		var value float64
		err := json.Unmarshal(raw, &value)
		return value, err
	case field.TypeUUID, field.TypeString, field.TypeEnum:
		var value string
		err := json.Unmarshal(raw, &value)
		return value, err
	default:
		return nil, fmt.Errorf("unsupported column type %s", column.Type)
	}
}

// PostgreSQL does not advance an identity sequence when the imported row
// supplies an explicit primary key. SQLite tracks explicit IDs itself.
func resetPostgresSequence(ctx context.Context, tx *sql.Tx, table *schema.Table) error {
	if len(table.PrimaryKey) != 1 || !table.PrimaryKey[0].Increment {
		return nil
	}
	return restartPostgresSequence(ctx, tx, table.Name, table.PrimaryKey[0].Name, 0)
}

func restartPostgresSequence(ctx context.Context, tx *sql.Tx, table, column string, highWater int64) error {
	query := "SELECT pg_get_serial_sequence($1,$2), GREATEST(COALESCE(MAX(" +
		identifier(column) + "), 0), $3) + 1 FROM " + identifier(table)
	var sequence sql.NullString
	var next int64
	if err := tx.QueryRowContext(ctx, query, table, column, highWater).Scan(&sequence, &next); err != nil {
		return err
	}
	if !sequence.Valid {
		return fmt.Errorf("%s.%s has no identity sequence", table, column)
	}
	// PostgreSQL quotes and qualifies the sequence identifier. RESTART is
	// transactional, unlike setval, so a failed copy preserves the target.
	_, err := tx.ExecContext(ctx, "ALTER SEQUENCE "+sequence.String+" RESTART WITH "+strconv.FormatInt(next, 10))
	return err
}
