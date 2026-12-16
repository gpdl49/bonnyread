package backup

import (
	"archive/tar"
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"entgo.io/ent/dialect/sql/schema"
	"entgo.io/ent/schema/field"
)

// LogicalScratch is an empty SQLite catalog migrated exactly to an older
// export's schema version. Migrate applies the remaining embedded migrations.
// Close releases the catalog and removes Dir, a private scratch directory.
type LogicalScratch struct {
	DB      *sql.DB
	Dir     string
	Migrate func(context.Context) error
	Close   func() error
}

// checkOlderSchema accepts an export whose schema differs from the target only
// when it is an older migration this binary ships and the import can upgrade it.
func checkOlderSchema(version string, options LogicalOptions) error {
	known := options.SchemaVersions
	if len(known) == 0 {
		known = []string{options.SchemaVersion}
	}
	if err := checkSchemaVersion(version, known); err != nil {
		return err
	}
	if compareVersion(version, options.SchemaVersion) > 0 {
		return fmt.Errorf("%w: archive schema %q > catalog %q", ErrSchemaTooNew, version, options.SchemaVersion)
	}
	if options.Dialect != DialectSQLite {
		return fmt.Errorf("%w: archive schema %q, catalog %q", ErrLogicalUpgradeDialect, version, options.SchemaVersion)
	}
	if options.OpenScratch == nil {
		return fmt.Errorf("%w: logical import requires catalog schema %s", ErrSchemaUnknown, options.SchemaVersion)
	}
	return nil
}

// importOlderLogical loads the remaining logical member into a scratch catalog
// at the export's schema, migrates it forward, exports it again at the current
// schema and imports that through the current-version path.
func importOlderLogical(ctx context.Context, db *sql.DB, archive *tar.Reader, stream *contextReader, manifest Manifest, options LogicalOptions) (map[string]int64, error) {
	tables, err := logicalTables()
	if err != nil {
		return nil, err
	}
	names := make([]string, len(tables))
	for i, table := range tables {
		names[i] = table.Name
	}
	// Refuse a non-empty target before the scratch work; the final import checks again.
	if err := checkImportTarget(ctx, db, names); err != nil {
		return nil, err
	}
	scratch, err := options.OpenScratch(ctx, manifest.SchemaVersion)
	if err != nil {
		return nil, fmt.Errorf("open scratch catalog at schema %s: %w", manifest.SchemaVersion, err)
	}
	defer scratch.Close()
	if err := loadOlderLogical(ctx, scratch.DB, archive, stream, tables, manifest.Sanitised); err != nil {
		return nil, err
	}
	if err := scratch.Migrate(ctx); err != nil {
		return nil, fmt.Errorf("migrate scratch catalog from schema %s: %w", manifest.SchemaVersion, err)
	}
	version, err := CurrentSchemaVersion(ctx, scratch.DB)
	if err != nil {
		return nil, err
	}
	upgraded := filepath.Join(scratch.Dir, "upgraded.tar.zst")
	meta := Meta{AppVersion: manifest.AppVersion, SchemaVersion: version, Node: manifest.Node, CreatedAt: manifest.CreatedAt}
	if _, err := ExportLogical(ctx, scratch.DB, upgraded, LogicalOptions{Meta: meta, Dialect: DialectSQLite, Sanitised: manifest.Sanitised}); err != nil {
		return nil, fmt.Errorf("export upgraded scratch catalog: %w", err)
	}
	file, err := os.Open(upgraded)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	// The original manifest's sanitised flag was confirmed above and is
	// carried by the upgraded export. No scratch is offered, so this cannot recurse.
	current := LogicalOptions{Meta: options.Meta, Dialect: options.Dialect, ConfirmSanitised: true}
	current.Passphrase = ""
	_, counts, err := ImportLogical(ctx, db, file, current)
	return counts, err
}

// loadOlderLogical imports the archive's table frames in their recorded order.
// Tables and column types come from the scratch catalog, so tables and columns
// that later migrations add, change or drop are handled by those migrations.
func loadOlderLogical(ctx context.Context, db *sql.DB, archive *tar.Reader, stream *contextReader, current []*schema.Table, sanitised bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	tables, err := scratchTables(ctx, tx)
	if err != nil {
		return err
	}
	if err := clearScratchSeeds(ctx, tx, tables, current); err != nil {
		return err
	}
	scanner := bufio.NewScanner(archive)
	scanner.Buffer(make([]byte, 64<<10), maxLogicalLine)
	seen := make(map[string]bool)
	pending := scanner.Scan()
	for pending {
		var frame tableFrame
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil || frame.Table == "" || seen[frame.Table] {
			return fmt.Errorf("%w: missing or invalid table frame", ErrCorruptArchive)
		}
		seen[frame.Table] = true
		table, err := scratchTable(ctx, tx, frame, tables)
		if err != nil {
			return fmt.Errorf("import %s: %w", frame.Table, err)
		}
		if _, pending, err = importTable(ctx, tx, scanner, true, table, DialectSQLite, sanitised); err != nil {
			return fmt.Errorf("import %s: %w", frame.Table, err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%w: read logical member: %v", ErrCorruptArchive, err)
	}
	if err := finishArchive(archive, stream); err != nil {
		return err
	}
	return tx.Commit()
}

// scratchTables lists the catalog tables of the scratch database.
func scratchTables(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type = 'table'
		AND name NOT LIKE 'sqlite\_%' ESCAPE '\' AND name <> 'bonnyread_atlas_revisions' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// clearScratchSeeds applies the empty-catalog rule of clearMigrationSeeds to
// the scratch catalog: rows outside the migration seeds are refused, and the
// seed rows its migrations inserted are deleted in reverse dependency order.
func clearScratchSeeds(ctx context.Context, tx *sql.Tx, tables []string, current []*schema.Table) error {
	if err := checkImportTarget(ctx, tx, tables); err != nil {
		return err
	}
	for i := len(current) - 1; i >= 0; i-- {
		name := current[i].Name
		if !slices.Contains(migrationSeededTables, name) || !slices.Contains(tables, name) {
			continue
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+identifier(name)); err != nil {
			return err
		}
	}
	return nil
}

// scratchTable describes a frame's table with the frame's column order and
// the column types declared by the scratch catalog's migrations.
func scratchTable(ctx context.Context, tx *sql.Tx, frame tableFrame, tables []string) (*schema.Table, error) {
	if !slices.Contains(tables, frame.Table) {
		return nil, fmt.Errorf("%w: table is not in the archive's catalog schema", ErrCorruptArchive)
	}
	rows, err := tx.QueryContext(ctx, "SELECT name, type FROM pragma_table_info(?)", frame.Table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	declared := make(map[string]string)
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return nil, err
		}
		declared[name] = kind
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	table := &schema.Table{Name: frame.Table}
	for _, name := range frame.Columns {
		kind, ok := declared[name]
		if !ok || slices.ContainsFunc(table.Columns, func(column *schema.Column) bool { return column.Name == name }) {
			return nil, fmt.Errorf("%w: column %s is not in the archive's catalog schema", ErrCorruptArchive, name)
		}
		typ, ok := declaredType(kind)
		if !ok {
			return nil, fmt.Errorf("unsupported column type %q for %s", kind, name)
		}
		table.Columns = append(table.Columns, &schema.Column{Name: name, Type: typ})
	}
	return table, nil
}

// declaredType maps the SQLite column types that Atlas generates from the ent
// schema back to the ent field types used by the logical row encoding.
func declaredType(declared string) (field.Type, bool) {
	kind, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(declared)), "(")
	switch strings.TrimSpace(kind) {
	case "integer", "int", "bigint", "smallint", "tinyint":
		return field.TypeInt64, true
	case "real", "double", "float", "numeric", "decimal":
		return field.TypeFloat64, true
	case "text", "varchar", "char", "character", "clob":
		return field.TypeString, true
	case "bool", "boolean":
		return field.TypeBool, true
	case "datetime", "timestamp", "date":
		return field.TypeTime, true
	case "json":
		return field.TypeJSON, true
	case "blob":
		return field.TypeBytes, true
	case "uuid":
		return field.TypeUUID, true
	default:
		return field.TypeInvalid, false
	}
}
