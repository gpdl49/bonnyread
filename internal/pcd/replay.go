package pcd

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"modernc.org/sqlite"
)

// Replay decodes a PCD by executing its op files in a scratch, in-memory
// SQLite with foreign keys on, inside one transaction (PRF-020). It never
// touches the deployment database.

// ErrReplay reports an op file that failed: the pull is blocked and the
// previous pin stays in effect (PRF-024).
var ErrReplay = errors.New("PCD replay failed")

// ReplayError names the failing file and the SQLite error.
type ReplayError struct {
	File string
	Err  error
}

func (e *ReplayError) Error() string   { return fmt.Sprintf("replay %s: %v", e.File, e.Err) }
func (e *ReplayError) Unwrap() []error { return []error{ErrReplay, e.Err} }

// OpFile is one op file of one layer.
type OpFile struct {
	// Path is the file's path in its tree; for dependencies it is prefixed
	// with the dependency URL so journal entries are unambiguous.
	Path    string
	Content []byte
	// Own marks files of the database itself (ops/ and tweaks/), whose
	// renames are candidates for this pull's renames (PRF-029).
	Own bool
}

// Rename is one journaled `UPDATE … SET name` (PRF-028).
type Rename struct {
	Table   string
	OldName string
	NewName string
	File    string
}

// OrderedOps returns the op files under dir ("ops" or "tweaks") in Profilarr
// order: ascending numeric prefix, then unprefixed files in lexical order
// (PRF-002).
func OrderedOps(files map[string][]byte, dir string) []string {
	var out []string
	for p := range files {
		d, name := path.Split(p)
		if d == dir+"/" && strings.HasSuffix(name, ".sql") {
			out = append(out, p)
		}
	}
	order := func(p string) (int, bool) {
		prefix, _, ok := strings.Cut(path.Base(p), ".")
		if !ok {
			return 0, false
		}
		n, err := strconv.Atoi(prefix)
		return n, err == nil && n >= 0
	}
	slices.SortFunc(out, func(a, b string) int {
		na, oka := order(a)
		nb, okb := order(b)
		switch {
		case oka && okb && na != nb:
			return na - nb
		case oka != okb:
			if oka {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return out
}

// nameKeyedTables have a journaled name column (PRF-028).
var nameKeyedTables = []string{
	"regular_expressions", "custom_formats", "quality_profiles", "delay_profiles",
	"radarr_naming", "sonarr_naming", "radarr_media_settings", "sonarr_media_settings",
	"radarr_quality_definitions", "sonarr_quality_definitions",
}

// helperTables back the qp(), cf(), dp() and tag() lookups.
var helperTables = map[string]string{"qp": "quality_profiles", "cf": "custom_formats", "dp": "delay_profiles", "tag": "tags"}

// The helper functions are registered once per process with modernc and
// dispatch to the single active replay. Replays are serialised per process;
// each takes well under a second for Dictionarry.
var (
	replayMu     sync.Mutex
	activeReplay atomic.Pointer[replayState]
	registerOnce sync.Once
	registerErr  error
)

// replayState mirrors the name → id maps of the helper tables, kept current
// by temporary triggers that call pcd_note.
type replayState struct {
	ids map[string]map[string]int64
}

func registerHelpers() error {
	registerOnce.Do(func() {
		for fn, table := range helperTables {
			table := table
			kind := strings.TrimSuffix(strings.ReplaceAll(table, "_", " "), "s")
			registerErr = errors.Join(registerErr, sqlite.RegisterScalarFunction(fn, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
				state := activeReplay.Load()
				if state == nil {
					return nil, fmt.Errorf("%s() is available only during PCD replay", fn)
				}
				name, _ := args[0].(string)
				id, ok := state.ids[table][name]
				if !ok {
					return nil, fmt.Errorf("%s not found: %s", kind, name)
				}
				return id, nil
			}))
		}
		registerErr = errors.Join(registerErr, sqlite.RegisterScalarFunction("pcd_note", 4, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			state := activeReplay.Load()
			if state == nil {
				return nil, nil
			}
			table, _ := args[0].(string)
			if old, ok := args[1].(string); ok {
				delete(state.ids[table], old)
			}
			if name, ok := args[2].(string); ok {
				if id, ok := args[3].(int64); ok {
					state.ids[table][name] = id
				}
			}
			return nil, nil
		}))
	})
	return registerErr
}

// Scratch is a replayed PCD, open for decoding. Close releases it
// (PRF-106).
type Scratch struct {
	db      *sql.DB
	conn    *sql.Conn
	tx      *sql.Tx
	release func()
	// Renames lists every journaled rename in replay order.
	Renames []Rename
	// Unknown lists tables the replay created that the decoder does not
	// read (PRF-005: a newer minor schema).
	Unknown []string
}

// Replay executes the layers in order and returns the scratch database.
// Each layer is a list of op files, already ordered.
func Replay(ctx context.Context, layers ...[]OpFile) (*Scratch, error) {
	if err := registerHelpers(); err != nil {
		return nil, err
	}
	replayMu.Lock()
	state := &replayState{ids: map[string]map[string]int64{}}
	for _, table := range helperTables {
		state.ids[table] = map[string]int64{}
	}
	activeReplay.Store(state)
	release := func() {
		activeReplay.Store(nil)
		replayMu.Unlock()
	}
	s, err := replay(ctx, release, layers)
	if err != nil {
		release()
		return nil, err
	}
	return s, nil
}

func replay(ctx context.Context, release func(), layers [][]OpFile) (*Scratch, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	fail := func(err error) (*Scratch, error) {
		conn.Close()
		db.Close()
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		return fail(err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	s := &Scratch{db: db, conn: conn, tx: tx}
	if _, err := tx.ExecContext(ctx, `
		CREATE TEMP TABLE pcd_current_file (file TEXT NOT NULL);
		INSERT INTO pcd_current_file VALUES ('');
		CREATE TEMP TABLE pcd_rename_journal (seq INTEGER PRIMARY KEY AUTOINCREMENT,
			tbl TEXT NOT NULL, old_name TEXT NOT NULL, new_name TEXT NOT NULL, file TEXT NOT NULL)`); err != nil {
		tx.Rollback()
		return fail(err)
	}
	instrumented := map[string]bool{}
	for _, layer := range layers {
		for _, op := range layer {
			if err := s.instrument(ctx, instrumented); err != nil {
				tx.Rollback()
				return fail(err)
			}
			if _, err := tx.ExecContext(ctx, "UPDATE pcd_current_file SET file = ?", op.Path); err != nil {
				tx.Rollback()
				return fail(err)
			}
			if _, err := tx.ExecContext(ctx, string(op.Content)); err != nil {
				tx.Rollback()
				return fail(&ReplayError{File: op.Path, Err: err})
			}
		}
	}
	if err := s.readJournal(ctx); err != nil {
		tx.Rollback()
		return fail(err)
	}
	if err := s.unknownTables(ctx); err != nil {
		tx.Rollback()
		return fail(err)
	}
	s.release = release
	return s, nil
}

// instrument installs the rename and helper triggers on tables that exist
// now and have none yet, seeding the helper maps from their rows.
func (s *Scratch) instrument(ctx context.Context, done map[string]bool) error {
	existing, err := s.tables(ctx)
	if err != nil {
		return err
	}
	for _, table := range nameKeyedTables {
		key := "rename:" + table
		if done[key] || !existing[table] {
			continue
		}
		done[key] = true
		// main.<table> keeps the temp trigger on the replayed table.
		if _, err := s.tx.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP TRIGGER pcd_rename_%[1]s AFTER UPDATE OF name ON main.%[1]s
			WHEN OLD.name IS NOT NEW.name BEGIN
			INSERT INTO pcd_rename_journal (tbl, old_name, new_name, file)
			SELECT '%[1]s', OLD.name, NEW.name, file FROM pcd_current_file; END`, table)); err != nil {
			return err
		}
	}
	for _, table := range helperTables {
		key := "helper:" + table
		if done[key] || !existing[table] {
			continue
		}
		done[key] = true
		if _, err := s.tx.ExecContext(ctx, fmt.Sprintf(`
			CREATE TEMP TRIGGER pcd_helper_ins_%[1]s AFTER INSERT ON main.%[1]s BEGIN SELECT pcd_note('%[1]s', NULL, NEW.name, NEW.id); END;
			CREATE TEMP TRIGGER pcd_helper_upd_%[1]s AFTER UPDATE ON main.%[1]s BEGIN SELECT pcd_note('%[1]s', OLD.name, NEW.name, NEW.id); END;
			CREATE TEMP TRIGGER pcd_helper_del_%[1]s AFTER DELETE ON main.%[1]s BEGIN SELECT pcd_note('%[1]s', OLD.name, NULL, NULL); END;
			SELECT count(pcd_note('%[1]s', NULL, name, id)) FROM main.%[1]s`, table)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Scratch) tables(ctx context.Context) (map[string]bool, error) {
	rows, err := s.tx.QueryContext(ctx, "SELECT name FROM main.sqlite_master WHERE type = 'table'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

func (s *Scratch) readJournal(ctx context.Context) error {
	rows, err := s.tx.QueryContext(ctx, "SELECT tbl, old_name, new_name, file FROM pcd_rename_journal ORDER BY seq")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r Rename
		if err := rows.Scan(&r.Table, &r.OldName, &r.NewName, &r.File); err != nil {
			return err
		}
		s.Renames = append(s.Renames, r)
	}
	return rows.Err()
}

// knownTables are the upstream schema 1.x and extension schema tables the
// decoder reads or deliberately ignores.
var knownTables = map[string]bool{
	"tags": true, "languages": true, "regular_expressions": true, "qualities": true, "quality_api_mappings": true,
	"custom_formats": true, "quality_profiles": true, "quality_groups": true, "custom_format_conditions": true,
	"regular_expression_tags": true, "custom_format_tags": true, "quality_profile_tags": true,
	"quality_profile_languages": true, "quality_group_members": true, "quality_profile_qualities": true,
	"quality_profile_custom_formats": true, "condition_patterns": true, "condition_languages": true,
	"condition_indexer_flags": true, "condition_sources": true, "condition_resolutions": true,
	"condition_quality_modifiers": true, "condition_sizes": true, "condition_release_types": true,
	"condition_years": true, "custom_format_tests": true, "radarr_quality_definitions": true,
	"sonarr_quality_definitions": true, "radarr_naming": true, "sonarr_naming": true,
	"radarr_media_settings": true, "sonarr_media_settings": true, "delay_profiles": true,
	"test_entities": true, "test_releases": true, "sqlite_sequence": true,
	"bx_quality_profile_delay_profiles": true, "bx_delay_profile_tags": true,
	"bx_delay_profile_slots": true, "bx_delay_profile_seconds": true,
	"bx_condition_patterns": true, "bx_condition_ranges": true, "bx_condition_values": true,
}

func (s *Scratch) unknownTables(ctx context.Context) error {
	existing, err := s.tables(ctx)
	if err != nil {
		return err
	}
	for table := range existing {
		if !knownTables[table] {
			s.Unknown = append(s.Unknown, table)
		}
	}
	slices.Sort(s.Unknown)
	return nil
}

// Query runs a read on the scratch database.
func (s *Scratch) Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.tx.QueryContext(ctx, query, args...)
}

// HasColumn reports whether a scratch table has a column, for columns added
// by later schema minors.
func (s *Scratch) HasColumn(ctx context.Context, table, column string) (bool, error) {
	rows, err := s.tx.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Close discards the scratch database.
func (s *Scratch) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	err := errors.Join(s.tx.Rollback(), s.conn.Close(), s.db.Close())
	s.db = nil
	if s.release != nil {
		s.release()
	}
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}
