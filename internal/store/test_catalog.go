package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

// testCatalog holds one fully migrated SQLite catalog for a test binary.
//
// Migrating a new catalog runs every embedded migration through the pure-Go
// SQLite driver. That takes about a second normally and 15-20 s in a
// race-instrumented build, which is more than many tests allow for their
// whole run. Test binaries therefore migrate once and give each new state
// directory a copy. The template is also shared between the test processes
// of one `go test` run through the temporary directory, keyed by the
// migrations and the River version, so only the first process pays for it.
// Other binaries never use it (testing.Testing is false), so production and
// the e2e server always migrate for real.
var testCatalog struct {
	once sync.Once
	data []byte
}

var sqliteHeader = []byte("SQLite format 3\x00")

// seedTestCatalog writes the migrated template into a state directory that
// has no catalog yet. Any failure leaves the directory alone, so Open
// migrates as usual.
func seedTestCatalog(ctx context.Context, directory string) {
	if !testing.Testing() {
		return
	}
	path := filepath.Join(directory, storage.DatabaseName)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return
	}
	testCatalog.once.Do(func() { testCatalog.data = loadTestCatalog(context.WithoutCancel(ctx)) })
	if testCatalog.data == nil {
		return
	}
	if err := os.MkdirAll(directory, 0750); err != nil {
		return
	}
	if err := os.WriteFile(path, testCatalog.data, 0600); err != nil {
		_ = os.Remove(path)
	}
}

// loadTestCatalog reads the shared template, building and publishing it
// first if no process has yet. It returns nil if anything fails.
func loadTestCatalog(ctx context.Context) []byte {
	key, ok := testCatalogKey()
	if !ok {
		return buildTestCatalog(ctx)
	}
	shared := filepath.Join(os.TempDir(), "bonnyread-test-catalog-"+key+".sqlite3")
	if data, err := os.ReadFile(shared); err == nil && bytes.HasPrefix(data, sqliteHeader) {
		return data
	}
	data := buildTestCatalog(ctx)
	if data == nil {
		return nil
	}
	// Publish atomically; a concurrent process writing the same key writes
	// the same schema.
	if file, err := os.CreateTemp(os.TempDir(), "bonnyread-test-catalog-*.part"); err == nil {
		_, writeErr := file.Write(data)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil || os.Rename(file.Name(), shared) != nil {
			_ = os.Remove(file.Name())
		}
	}
	return data
}

// testCatalogKey identifies the schema a template holds: the SQLite catalog
// migrations (atlas.sum hashes every file) and the River queue migrations,
// which come with the River module version.
func testCatalogKey() (string, bool) {
	sum, err := migrationFiles.ReadFile("migrations/atlas.sum")
	if err != nil {
		return "", false
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", false
	}
	river := ""
	for _, dep := range info.Deps {
		if dep.Path == "github.com/riverqueue/river" {
			river = dep.Version
			if dep.Replace != nil {
				river = dep.Replace.Path + "@" + dep.Replace.Version
			}
		}
	}
	if river == "" || strings.HasSuffix(river, "(devel)") {
		return "", false
	}
	digest := sha256.New()
	digest.Write(sum)
	digest.Write([]byte("\x00" + river))
	return hex.EncodeToString(digest.Sum(nil))[:16], true
}

// buildTestCatalog migrates a catalog in a scratch directory and returns the
// closed database file, or nil if anything fails.
func buildTestCatalog(ctx context.Context) []byte {
	directory, err := os.MkdirTemp("", "bonnyread-test-catalog-build-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(directory)
	state, err := storage.Open(ctx, directory)
	if err != nil {
		return nil
	}
	if err := migrateState(ctx, state, directory, BackupOptions{}); err != nil {
		_ = state.Close()
		return nil
	}
	// Closing the last connection checkpoints the WAL into the main file.
	if err := state.Close(); err != nil {
		return nil
	}
	path := filepath.Join(directory, storage.DatabaseName)
	if _, err := os.Lstat(path + "-wal"); err == nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(data, sqliteHeader) {
		return nil
	}
	return data
}
