package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/storage"
)

// Staged restore layout under the state directory (PLT-112).
const (
	RestorePendingDir   = "restore-pending"
	restoreReadyName    = "READY"
	restoreJournalName  = "SWAP"
	restoreStagingGlob  = ".restore-staging-*"
	restoreDoneGlob     = ".restore-done-*"
	restoreMarkerFormat = 1
)

// liveSuffixes are the SQLite sidecars that travel with the live database.
// The main file moves last so a resumed swap always finishes the set.
var liveSuffixes = []string{"-wal", "-shm", "-journal", ""}

var (
	// ErrRestorePending means a staged restore already waits for the next start.
	ErrRestorePending = errors.New("a staged restore is already pending")
	// ErrRestoreInvalid means restore-pending is incomplete or does not match its marker.
	ErrRestoreInvalid = errors.New("staged restore is invalid")
	// ErrSchemaUnknown means the archive schema version is not a migration this binary ships.
	ErrSchemaUnknown = errors.New("backup schema version is not recognised by this binary")
)

// StageOptions configures StageRestore.
type StageOptions struct {
	// StateDir is the live state directory (DATA_DIR).
	StateDir string
	// Archive is the physical backup archive to restore.
	Archive string
	// Passphrase decrypts an age archive when required.
	Passphrase string
	// SourceName identifies a durable import upload when a worker retries.
	SourceName string
	// SchemaVersions lists every catalog migration version this binary ships.
	SchemaVersions []string
	// MaxDatabaseBytes bounds the uncompressed database; zero uses DefaultMaxDatabaseBytes.
	MaxDatabaseBytes int64
	// Now stamps the marker; zero uses the current time.
	Now time.Time
}

// Staged describes a completed restore-pending directory.
type Staged struct {
	Dir      string
	Manifest Manifest
	SHA256   string
	Size     int64
}

// restoreMarker is written last into restore-pending. Its presence means the
// directory is complete; the digest guards the database until the swap.
type restoreMarker struct {
	Format    int       `json:"format"`
	StagedAt  time.Time `json:"staged_at"`
	Archive   string    `json:"archive"`
	SHA256    string    `json:"sha256"`
	Size      int64     `json:"size"`
	Manifest  Manifest  `json:"manifest"`
	RiverHead int       `json:"river_version,omitempty"`
}

// restoreJournal fixes the pre-restore name before the first file moves, so
// an interrupted swap resumes with the same destination.
type restoreJournal struct {
	PreRestore string `json:"pre_restore"`
}

// RestorePending reports whether stateDir holds a staged restore.
func RestorePending(stateDir string) bool {
	_, err := os.Lstat(filepath.Join(stateDir, RestorePendingDir))
	return err == nil
}

// RestorePendingFrom reports whether this upload already published a restore.
func RestorePendingFrom(stateDir, sourceName string) bool {
	marker, err := readMarker(filepath.Join(stateDir, RestorePendingDir))
	return sourceName != "" && err == nil && marker.Archive == sourceName
}

// StageRestore validates a physical archive and stages it in
// <StateDir>/restore-pending while holding the state-directory writer lock.
// On any failure nothing is left behind and the live database is untouched.
func StageRestore(ctx context.Context, options StageOptions) (Staged, error) {
	if len(options.SchemaVersions) == 0 {
		return Staged{}, errors.New("binary schema versions are required")
	}
	stateDir, err := filepath.Abs(options.StateDir)
	if err != nil {
		return Staged{}, err
	}
	archive, err := filepath.Abs(options.Archive)
	if err != nil {
		return Staged{}, err
	}
	if err := os.MkdirAll(stateDir, 0750); err != nil {
		return Staged{}, fmt.Errorf("create state directory: %w", err)
	}
	lock, err := storage.LockStateDir(stateDir)
	if err != nil {
		return Staged{}, err
	}
	defer lock.Close()

	return stageRestore(ctx, stateDir, archive, options)
}

// StageRestoreWhileOpen stages under the process's already-held writer lock.
func StageRestoreWhileOpen(ctx context.Context, options StageOptions) (Staged, error) {
	if len(options.SchemaVersions) == 0 {
		return Staged{}, errors.New("binary schema versions are required")
	}
	return stageRestore(ctx, options.StateDir, options.Archive, options)
}

func stageRestore(ctx context.Context, stateDir, archive string, options StageOptions) (Staged, error) {
	pending := filepath.Join(stateDir, RestorePendingDir)
	if _, err := os.Lstat(pending); err == nil {
		return Staged{}, fmt.Errorf("%w: %s", ErrRestorePending, pending)
	} else if !errors.Is(err, os.ErrNotExist) {
		return Staged{}, err
	}
	if err := removeGlob(stateDir, restoreStagingGlob); err != nil {
		return Staged{}, err
	}
	staging, err := os.MkdirTemp(stateDir, ".restore-staging-")
	if err != nil {
		return Staged{}, fmt.Errorf("create restore staging directory: %w", err)
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(staging)
		}
	}()

	result, err := extractArchive(ctx, archive, staging, extractLimits{maxDatabase: options.MaxDatabaseBytes, passphrase: options.Passphrase})
	if err != nil {
		return Staged{}, err
	}
	if err := checkSchemaVersion(result.manifest.SchemaVersion, options.SchemaVersions); err != nil {
		return Staged{}, err
	}
	riverHead, err := inspectRestoredDatabase(ctx, result.dbPath, result.manifest.SchemaVersion, options.SchemaVersions)
	if err != nil {
		return Staged{}, err
	}

	manifestJSON, err := encodeManifest(result.manifest)
	if err != nil {
		return Staged{}, err
	}
	if err := writeFileSync(filepath.Join(staging, ManifestName), manifestJSON); err != nil {
		return Staged{}, err
	}
	now := options.Now
	if now.IsZero() {
		now = time.Now()
	}
	source := archive
	if options.SourceName != "" {
		source = options.SourceName
	}
	marker, err := json.MarshalIndent(restoreMarker{
		Format:    restoreMarkerFormat,
		StagedAt:  now.UTC(),
		Archive:   source,
		SHA256:    result.sha256,
		Size:      result.size,
		Manifest:  result.manifest,
		RiverHead: riverHead,
	}, "", "  ")
	if err != nil {
		return Staged{}, err
	}
	if err := writeFileSync(filepath.Join(staging, restoreReadyName), append(marker, '\n')); err != nil {
		return Staged{}, err
	}
	if err := syncDir(staging); err != nil {
		return Staged{}, err
	}
	if err := restoreStep("stage-publish"); err != nil {
		return Staged{}, err
	}
	if err := ctx.Err(); err != nil {
		return Staged{}, err
	}
	if err := os.Rename(staging, pending); err != nil {
		return Staged{}, fmt.Errorf("publish restore-pending: %w", err)
	}
	published = true
	if err := syncDir(stateDir); err != nil {
		return Staged{}, err
	}
	return Staged{Dir: pending, Manifest: result.manifest, SHA256: result.sha256, Size: result.size}, nil
}

func checkSchemaVersion(version string, known []string) error {
	if slices.Contains(known, version) {
		return nil
	}
	if newest := slices.MaxFunc(known, compareVersion); compareVersion(version, newest) > 0 {
		return fmt.Errorf("%w: archive schema %q > binary %q", ErrSchemaTooNew, version, newest)
	}
	return fmt.Errorf("%w: %q", ErrSchemaUnknown, version)
}

// compareVersion orders Atlas timestamp versions numerically for equal-format strings.
func compareVersion(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// inspectRestoredDatabase opens the extracted database read-only and runs
// integrity_check and foreign_key_check, then confirms its Atlas ledger is
// known to this binary and ends at the manifest's version, and that its River
// migrations are ones this binary's River can continue from.
func inspectRestoredDatabase(ctx context.Context, dbPath, manifestVersion string, known []string) (int, error) {
	db, err := sql.Open("sqlite", readOnlyURL(dbPath))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			rows.Close()
			return 0, fmt.Errorf("%w: %v", ErrIntegrity, err)
		}
		if line != "ok" {
			problems = append(problems, line)
		}
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	if len(problems) > 0 {
		return 0, fmt.Errorf("%w: %s", ErrIntegrity, problems[0])
	}
	var table string
	var rowID sql.NullInt64
	var parent string
	var foreignKey int
	switch err := db.QueryRowContext(ctx, "PRAGMA foreign_key_check").Scan(&table, &rowID, &parent, &foreignKey); {
	case err == nil:
		return 0, fmt.Errorf("%w: foreign key violation in %s referencing %s", ErrIntegrity, table, parent)
	case !errors.Is(err, sql.ErrNoRows):
		return 0, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}

	versionRows, err := db.QueryContext(ctx, "SELECT version FROM bonnyread_atlas_revisions ORDER BY version")
	if err != nil {
		return 0, fmt.Errorf("%w: database has no Bonnyread migration ledger: %v", ErrUnsupportedManifest, err)
	}
	var latest string
	for versionRows.Next() {
		var version string
		if err := versionRows.Scan(&version); err != nil {
			versionRows.Close()
			return 0, err
		}
		if !slices.Contains(known, version) {
			versionRows.Close()
			return 0, fmt.Errorf("%w: database migration %q", ErrSchemaUnknown, version)
		}
		if compareVersion(version, latest) > 0 {
			latest = version
		}
	}
	if err := versionRows.Close(); err != nil {
		return 0, err
	}
	if latest != manifestVersion {
		return 0, fmt.Errorf("%w: manifest schema %q but database is at %q", ErrUnsupportedManifest, manifestVersion, latest)
	}

	migrator, err := rivermigrate.New(riversqlite.New(db), nil)
	if err != nil {
		return 0, err
	}
	supported := make(map[int]bool)
	for _, migration := range migrator.AllVersions() {
		supported[migration.Version] = true
	}
	var riverTables int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'river_migration'").Scan(&riverTables); err != nil {
		return 0, err
	}
	head := 0
	if riverTables == 0 {
		return head, nil
	}
	riverRows, err := db.QueryContext(ctx, "SELECT version FROM river_migration WHERE line = 'main'")
	if err != nil {
		return 0, fmt.Errorf("read River migrations: %w", err)
	}
	defer riverRows.Close()
	for riverRows.Next() {
		var version int
		if err := riverRows.Scan(&version); err != nil {
			return 0, err
		}
		if !supported[version] {
			return 0, fmt.Errorf("%w: River migration %d", ErrSchemaTooNew, version)
		}
		head = max(head, version)
	}
	if err := riverRows.Err(); err != nil {
		return 0, err
	}
	return head, nil
}

func readOnlyURL(path string) string {
	return (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}).String()
}

// Applied describes a swap performed by ApplyPendingRestore.
type Applied struct {
	Manifest Manifest
	// PreRestore is the path the replaced database was kept at, or "" when
	// the state directory had no database.
	PreRestore string
}

// ApplyPendingRestore swaps a staged restore into place before the database
// is opened. It holds the writer lock for the swap and releases it on return,
// so call it immediately before store.Open. It returns nil, nil when no
// restore is pending.
//
// The swap is resumable. A journal fixes the pre-restore name, the live
// database and its sidecars move to that name, the staged file is renamed
// onto the live name, and restore-pending is retired with a rename. Any
// interruption leaves either the old database in place, or the staged
// database not yet installed with the journal recording where the old one
// went; the next call finishes the same swap. When the staged database fails
// verification before installation, moved files are put back and an error is
// returned with the live database untouched.
func ApplyPendingRestore(ctx context.Context, stateDir string, now time.Time) (*Applied, error) {
	stateDir, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, err
	}
	pending := filepath.Join(stateDir, RestorePendingDir)
	leftovers, err := restoreLeftovers(stateDir)
	if err != nil {
		return nil, err
	}
	if !RestorePending(stateDir) && len(leftovers) == 0 {
		return nil, nil
	}
	lock, err := storage.LockStateDir(stateDir)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := removeGlob(stateDir, restoreStagingGlob); err != nil {
		return nil, err
	}
	if err := removeGlob(stateDir, restoreDoneGlob); err != nil {
		return nil, err
	}
	if !RestorePending(stateDir) {
		return nil, nil
	}
	if info, err := os.Lstat(pending); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrRestoreInvalid, pending)
	}

	marker, err := readMarker(pending)
	if err != nil {
		return nil, err
	}
	journal, hasJournal, err := readJournal(pending)
	if err != nil {
		return nil, err
	}
	live := filepath.Join(stateDir, storage.DatabaseName)
	staged := filepath.Join(pending, ArchiveDatabaseName)

	if exists(staged) {
		if err := verifyDigest(ctx, staged, marker); err != nil {
			if hasJournal {
				if rollbackErr := rollbackMoves(stateDir, live, journal); rollbackErr != nil {
					return nil, errors.Join(err, rollbackErr)
				}
			}
			return nil, err
		}
		if !hasJournal {
			journal, err = newJournal(stateDir, now)
			if err != nil {
				return nil, err
			}
			if err := writeJournal(pending, journal); err != nil {
				return nil, err
			}
		}
		if err := restoreStep("journal"); err != nil {
			return nil, err
		}
		preRestore := filepath.Join(stateDir, journal.PreRestore)
		for _, suffix := range liveSuffixes {
			source, target := live+suffix, preRestore+suffix
			if !exists(source) {
				continue
			}
			if exists(target) {
				return nil, fmt.Errorf("%w: both %s and %s exist", ErrRestoreInvalid, source, target)
			}
			if err := os.Rename(source, target); err != nil {
				return nil, fmt.Errorf("keep replaced database: %w", err)
			}
			if err := syncDir(stateDir); err != nil {
				return nil, err
			}
			if err := restoreStep("move" + suffix); err != nil {
				return nil, err
			}
		}
		for _, suffix := range liveSuffixes {
			if exists(live + suffix) {
				return nil, fmt.Errorf("%w: %s still present", ErrRestoreInvalid, live+suffix)
			}
		}
		if err := os.Rename(staged, live); err != nil {
			return nil, fmt.Errorf("install restored database: %w", err)
		}
		if err := syncDir(stateDir); err != nil {
			return nil, err
		}
		if err := syncDir(pending); err != nil {
			return nil, err
		}
		if err := restoreStep("install"); err != nil {
			return nil, err
		}
	} else {
		// Installed by an interrupted earlier start; nothing has opened it,
		// because restore-pending is retired before this function returns.
		if !hasJournal {
			return nil, fmt.Errorf("%w: %s has no database and no swap journal", ErrRestoreInvalid, pending)
		}
		if err := verifyDigest(ctx, live, marker); err != nil {
			return nil, err
		}
	}

	retired := filepath.Join(stateDir, ".restore-done-"+randomSuffix())
	if err := os.Rename(pending, retired); err != nil {
		return nil, fmt.Errorf("retire restore-pending: %w", err)
	}
	if err := syncDir(stateDir); err != nil {
		return nil, err
	}
	if err := restoreStep("retire"); err != nil {
		return nil, err
	}
	_ = os.RemoveAll(retired)

	applied := &Applied{Manifest: marker.Manifest}
	if preRestore := filepath.Join(stateDir, journal.PreRestore); exists(preRestore) {
		applied.PreRestore = preRestore
	}
	return applied, nil
}

// PreRestoreFilename names the kept database for a swap at the given time.
func PreRestoreFilename(at time.Time) string {
	return fmt.Sprintf("pre-restore-%s.db", at.UTC().Format("20060102T150405Z"))
}

func newJournal(stateDir string, now time.Time) (restoreJournal, error) {
	if now.IsZero() {
		now = time.Now()
	}
	base := PreRestoreFilename(now)
	for attempt := 0; attempt < 100; attempt++ {
		name := base
		if attempt > 0 {
			name = fmt.Sprintf("%s-%d.db", base[:len(base)-len(".db")], attempt)
		}
		free := true
		for _, suffix := range liveSuffixes {
			if exists(filepath.Join(stateDir, name+suffix)) {
				free = false
				break
			}
		}
		if free {
			return restoreJournal{PreRestore: name}, nil
		}
	}
	return restoreJournal{}, fmt.Errorf("no free pre-restore name for %s", base)
}

func rollbackMoves(stateDir, live string, journal restoreJournal) error {
	preRestore := filepath.Join(stateDir, journal.PreRestore)
	for _, suffix := range liveSuffixes {
		if exists(preRestore+suffix) && !exists(live+suffix) {
			if err := os.Rename(preRestore+suffix, live+suffix); err != nil {
				return fmt.Errorf("restore replaced database: %w", err)
			}
		}
	}
	if err := syncDir(stateDir); err != nil {
		return err
	}
	return os.Remove(filepath.Join(stateDir, RestorePendingDir, restoreJournalName))
}

func readMarker(pending string) (restoreMarker, error) {
	raw, err := readSmallFile(filepath.Join(pending, restoreReadyName))
	if err != nil {
		return restoreMarker{}, fmt.Errorf("%w: %s is incomplete (remove it to keep the current database): %v", ErrRestoreInvalid, pending, err)
	}
	var marker restoreMarker
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&marker); err != nil {
		return restoreMarker{}, fmt.Errorf("%w: marker: %v", ErrRestoreInvalid, err)
	}
	if marker.Format != restoreMarkerFormat || len(marker.SHA256) != 64 || marker.Size < 0 {
		return restoreMarker{}, fmt.Errorf("%w: unsupported marker", ErrRestoreInvalid)
	}
	if err := marker.Manifest.validate("", DialectSQLite); err != nil {
		return restoreMarker{}, fmt.Errorf("%w: %v", ErrRestoreInvalid, err)
	}
	return marker, nil
}

func readJournal(pending string) (restoreJournal, bool, error) {
	raw, err := readSmallFile(filepath.Join(pending, restoreJournalName))
	if errors.Is(err, os.ErrNotExist) {
		return restoreJournal{}, false, nil
	}
	if err != nil {
		return restoreJournal{}, false, err
	}
	var journal restoreJournal
	if err := json.Unmarshal(raw, &journal); err != nil {
		return restoreJournal{}, false, fmt.Errorf("%w: journal: %v", ErrRestoreInvalid, err)
	}
	if journal.PreRestore == "" || filepath.Base(journal.PreRestore) != journal.PreRestore {
		return restoreJournal{}, false, fmt.Errorf("%w: journal names %q", ErrRestoreInvalid, journal.PreRestore)
	}
	return journal, true, nil
}

func writeJournal(pending string, journal restoreJournal) error {
	raw, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	temp := filepath.Join(pending, restoreJournalName+".tmp")
	_ = os.Remove(temp)
	if err := writeFileSync(temp, append(raw, '\n')); err != nil {
		return err
	}
	if err := os.Rename(temp, filepath.Join(pending, restoreJournalName)); err != nil {
		return err
	}
	return syncDir(pending)
}

func verifyDigest(ctx context.Context, path string, marker restoreMarker) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRestoreInvalid, err)
	}
	defer file.Close()
	digest, size, err := sha256File(ctx, file)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRestoreInvalid, err)
	}
	if size != marker.Size || digest != marker.SHA256 {
		return fmt.Errorf("%w: %s does not match its staging digest", ErrRestoreInvalid, path)
	}
	return nil
}

func restoreLeftovers(stateDir string) ([]string, error) {
	var all []string
	for _, pattern := range []string{restoreStagingGlob, restoreDoneGlob} {
		matches, err := filepath.Glob(filepath.Join(stateDir, pattern))
		if err != nil {
			return nil, err
		}
		all = append(all, matches...)
	}
	return all, nil
}

func removeGlob(directory, pattern string) error {
	matches, err := filepath.Glob(filepath.Join(directory, pattern))
	if err != nil {
		return err
	}
	for _, match := range matches {
		if err := os.RemoveAll(match); err != nil {
			return fmt.Errorf("remove abandoned restore files: %w", err)
		}
	}
	return nil
}

func writeFileSync(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", path, err)
	}
	return nil
}

func readSmallFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, MaxManifestBytes*2+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxManifestBytes*2 {
		return nil, fmt.Errorf("%s is too large", path)
	}
	return raw, nil
}

func sha256File(ctx context.Context, file *os.File) (string, int64, error) {
	hash := sha256.New()
	size, err := io.Copy(hash, &contextReader{ctx: ctx, reader: file})
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func randomSuffix() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// restoreStep lets tests interrupt the staging and swap sequences.
func restoreStep(name string) error {
	if testHookRestoreStep != nil {
		return testHookRestoreStep(name)
	}
	return nil
}

var testHookRestoreStep func(string) error
