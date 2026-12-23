package backup

import (
	"archive/tar"
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"entgo.io/ent/dialect/sql/schema"
	"github.com/klauspost/compress/zstd"

	catalogschema "github.com/gpdl49/bonnyread/internal/store/ent/migrate"
)

var (
	ErrSanitisedConfirmation = errors.New("import of a sanitised export requires explicit confirmation")
	ErrImportTargetNotEmpty  = errors.New("logical import requires an empty migrated catalog")
)

const maxLogicalLine = 64 << 20

// LogicalOptions carries the archive metadata and the two independent choices:
// redacting credentials on export and confirming their absence on import.
type LogicalOptions struct {
	Meta
	Dialect          string
	Sanitised        bool
	ConfirmSanitised bool
	// SchemaVersions lists the catalog migrations this binary ships. On import,
	// an export recorded at an older listed version is loaded into a scratch
	// catalog from OpenScratch and migrated forward. Other versions are refused.
	SchemaVersions []string
	OpenScratch    func(ctx context.Context, version string) (*LogicalScratch, error)
}

// testHookLogicalTables lets tests write an export as a binary built at an
// older catalog schema would have written it.
var testHookLogicalTables func([]*schema.Table) []*schema.Table

// logicalTables orders the ent catalog by foreign keys and the first-live
// logical references that predate ent edges. River and Atlas own their own
// state and are installed by the target's migration gate.
func logicalTables() ([]*schema.Table, error) {
	legacy := map[string][]*schema.Table{
		"downloads":           {catalogschema.MoviesTable},
		"media_files":         {catalogschema.MoviesTable},
		"extra_files":         {catalogschema.MediaFilesTable},
		"searches":            {catalogschema.MoviesTable},
		"root_folders":        {catalogschema.SlotDefinitionsTable},
		"users":               {catalogschema.ServersTable},
		"device_credentials":  {catalogschema.UsersTable},
		"local_os_identities": {catalogschema.UsersTable},
		"api_keys":            {catalogschema.UsersTable},
		"login_challenges":    {catalogschema.UsersTable},
		"role_assignments":    {catalogschema.UsersTable},
		"sessions":            {catalogschema.UsersTable},
		"totp_recovery_codes": {catalogschema.UsersTable},
		"totp_secrets":        {catalogschema.UsersTable},
	}
	state := make(map[string]int)
	var ordered []*schema.Table
	var visit func(*schema.Table) error
	visit = func(table *schema.Table) error {
		switch state[table.Name] {
		case 1:
			return fmt.Errorf("cyclic logical dependency on %s", table.Name)
		case 2:
			return nil
		}
		state[table.Name] = 1
		for _, fk := range table.ForeignKeys {
			if fk.RefTable != table {
				if err := visit(fk.RefTable); err != nil {
					return err
				}
			}
		}
		for _, other := range legacy[table.Name] {
			if err := visit(other); err != nil {
				return err
			}
		}
		state[table.Name] = 2
		ordered = append(ordered, table)
		return nil
	}
	for _, table := range catalogschema.Tables {
		if err := visit(table); err != nil {
			return nil, err
		}
	}
	return ordered, nil
}

type tableFrame struct {
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
}

func identifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func tableColumns(table *schema.Table) (names, quoted []string) {
	for _, column := range table.Columns {
		names = append(names, column.Name)
		quoted = append(quoted, identifier(column.Name))
	}
	return names, quoted
}

func validDialect(dialect string) bool {
	return dialect == DialectSQLite || dialect == DialectPostgres
}

// ExportLogical writes the ent catalog in one read transaction. A disk spool
// supplies the NDJSON member size required by tar without buffering the catalog.
func ExportLogical(ctx context.Context, db *sql.DB, destination string, options LogicalOptions) (map[string]int64, error) {
	if !validDialect(options.Dialect) {
		return nil, ErrDialectMismatch
	}
	if err := ensureAbsent(destination); err != nil {
		return nil, err
	}
	directory := filepath.Dir(destination)
	if err := os.MkdirAll(directory, 0750); err != nil {
		return nil, err
	}
	spool, err := os.CreateTemp(directory, stagingPrefix+"entities-*")
	if err != nil {
		return nil, err
	}
	defer spool.Close()
	defer os.Remove(spool.Name())
	tables, err := logicalTables()
	if err != nil {
		return nil, err
	}
	if testHookLogicalTables != nil {
		tables = testHookLogicalTables(tables)
	}
	txOptions := &sql.TxOptions{ReadOnly: true}
	if options.Dialect == DialectPostgres {
		txOptions.Isolation = sql.LevelRepeatableRead
	}
	tx, err := db.BeginTx(ctx, txOptions)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	encoder := json.NewEncoder(&logicalSpool{Writer: spool, remaining: DefaultMaxDatabaseBytes})
	counts := make(map[string]int64, len(tables))
	for _, table := range tables {
		count, err := exportTable(ctx, tx, encoder, table, options.Sanitised)
		if err != nil {
			return nil, fmt.Errorf("export %s: %w", table.Name, err)
		}
		counts[table.Name] = count
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	manifest := options.manifest()
	manifest.Content, manifest.DatabaseMember = ContentLogical, LogicalMemberName
	manifest.Dialect, manifest.Sanitised = options.Dialect, options.Sanitised
	return counts, packArchive(destination, manifest, spool, options.Passphrase)
}

// json.Encoder emits each NDJSON frame in one Write.
type logicalSpool struct {
	io.Writer
	remaining int64
}

func (spool *logicalSpool) Write(frame []byte) (int, error) {
	if len(frame) > maxLogicalLine || int64(len(frame)) > spool.remaining {
		return 0, ErrArchiveLimit
	}
	written, err := spool.Writer.Write(frame)
	spool.remaining -= int64(written)
	return written, err
}

func exportTable(ctx context.Context, tx *sql.Tx, enc *json.Encoder, table *schema.Table, sanitised bool) (int64, error) {
	names, _ := tableColumns(table)
	if err := enc.Encode(tableFrame{Table: table.Name, Columns: names}); err != nil {
		return 0, err
	}
	if sanitised && omitSanitisedTable(table.Name) {
		return 0, nil
	}
	return readLogicalRows(ctx, tx, table, sanitised, func(row []any) error { return enc.Encode(row) })
}

// readLogicalRows reuses its row buffer. Consumers must finish reading a row
// before returning from the callback.
func readLogicalRows(ctx context.Context, tx *sql.Tx, table *schema.Table, sanitised bool, consume func([]any) error) (int64, error) {
	_, columns := tableColumns(table)
	var order []string
	for _, fk := range table.ForeignKeys {
		if fk.RefTable == table {
			// Current self-reference is a series parent, always exported before its seasons.
			parent := identifier(fk.Columns[0].Name)
			order = append(order, "CASE WHEN "+parent+" IS NULL THEN 0 ELSE 1 END")
		}
	}
	for _, column := range table.PrimaryKey {
		order = append(order, identifier(column.Name))
	}
	query := "SELECT " + strings.Join(columns, ",") + " FROM " + identifier(table.Name) + " ORDER BY " + strings.Join(order, ",")
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	values, pointers := make([]any, len(columns)), make([]any, len(columns))
	for i := range values {
		pointers[i] = &values[i]
	}
	var count int64
	for rows.Next() {
		if err := rows.Scan(pointers...); err != nil {
			return 0, err
		}
		for i, column := range table.Columns {
			if sanitised {
				values[i] = sanitiseValue(table.Name, column.Name, values[i])
			}
			values[i], err = logicalValue(column, values[i])
			if err != nil {
				return 0, fmt.Errorf("%s: %w", column.Name, err)
			}
		}
		if err := consume(values); err != nil {
			return 0, err
		}
		count++
	}
	return count, rows.Err()
}

// ImportLogical streams into an empty migrated catalog and commits only after
// the complete tar, compression frame and optional age stream are verified.
func ImportLogical(ctx context.Context, db *sql.DB, source io.Reader, options LogicalOptions) (Manifest, map[string]int64, error) {
	if !validDialect(options.Dialect) {
		return Manifest{}, nil, ErrDialectMismatch
	}
	reader, encrypted, err := decryptArchive(source, options.Passphrase)
	if err != nil {
		return Manifest{}, nil, err
	}
	decoder, err := zstd.NewReader(reader, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxDecoderWindow))
	if err != nil {
		return Manifest{}, nil, err
	}
	defer decoder.Close()
	stream := &contextReader{ctx: ctx, reader: decoder}
	archive := tar.NewReader(stream)
	manifest, err := readArchiveManifest(archive, encrypted)
	if err != nil {
		return Manifest{}, nil, err
	}
	if manifest.Content != ContentLogical || manifest.DatabaseMember != LogicalMemberName ||
		manifest.FormatVersion != FormatVersion || !validDialect(manifest.Dialect) {
		return Manifest{}, nil, ErrUnsupportedManifest
	}
	older := manifest.SchemaVersion != options.SchemaVersion
	if older {
		if err := checkOlderSchema(manifest.SchemaVersion, options); err != nil {
			return Manifest{}, nil, err
		}
	}
	if manifest.Sanitised && !options.ConfirmSanitised {
		return Manifest{}, nil, ErrSanitisedConfirmation
	}
	header, err := archive.Next()
	if err != nil {
		return Manifest{}, nil, fmt.Errorf("%w: missing logical member: %v", ErrCorruptArchive, err)
	}
	if err := checkMember(header, LogicalMemberName, DefaultMaxDatabaseBytes); err != nil {
		return Manifest{}, nil, err
	}
	if older {
		counts, err := importOlderLogical(ctx, db, archive, stream, manifest, options)
		if err != nil {
			return Manifest{}, nil, err
		}
		return manifest, counts, nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Manifest{}, nil, err
	}
	defer tx.Rollback()
	tables, err := logicalTables()
	if err != nil {
		return Manifest{}, nil, err
	}
	if err := clearMigrationSeeds(ctx, tx, tables); err != nil {
		return Manifest{}, nil, err
	}
	scanner := bufio.NewScanner(archive)
	scanner.Buffer(make([]byte, 64<<10), maxLogicalLine)
	counts := make(map[string]int64, len(tables))
	pending := scanner.Scan()
	for _, table := range tables {
		var count int64
		count, pending, err = importTable(ctx, tx, scanner, pending, table, options.Dialect, manifest.Sanitised)
		if err != nil {
			return Manifest{}, nil, fmt.Errorf("import %s: %w", table.Name, err)
		}
		counts[table.Name] = count
	}
	if err := scanner.Err(); err != nil {
		return Manifest{}, nil, fmt.Errorf("%w: read logical member: %v", ErrCorruptArchive, err)
	}
	if pending {
		return Manifest{}, nil, fmt.Errorf("%w: unexpected logical record", ErrCorruptArchive)
	}
	if err := finishArchive(archive, stream); err != nil {
		return Manifest{}, nil, err
	}
	if options.Dialect == DialectPostgres {
		for _, table := range tables {
			if err := resetPostgresSequence(ctx, tx, table); err != nil {
				return Manifest{}, nil, fmt.Errorf("reset %s sequence: %w", table.Name, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return Manifest{}, nil, err
	}
	return manifest, counts, nil
}
