package store

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

type BackupOptions struct {
	Directory  string
	AppVersion string
	Node       string
	Passphrase string
}

func (options BackupOptions) directory(stateDirectory string) string {
	if options.Directory != "" {
		return options.Directory
	}
	return backup.BackupsDir(stateDirectory)
}

func preMigrationBackup(ctx context.Context, state *storage.SQLite, stateDirectory, label string, options BackupOptions) error {
	meta := backup.Meta{AppVersion: options.AppVersion, Node: options.Node, Passphrase: options.Passphrase}
	if meta.Passphrase != "" {
		var ledger bool
		if err := state.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='bonnyread_atlas_revisions')").Scan(&ledger); err != nil {
			return err
		}
		// A fresh database has no catalog revision to restore.
		if !ledger {
			return nil
		}
		var err error
		meta.SchemaVersion, err = backup.CurrentSchemaVersion(ctx, state.DB)
		if err != nil || meta.SchemaVersion == "" {
			return err
		}
	}
	_, err := backup.PreMigrationSnapshotIn(ctx, state, options.directory(stateDirectory), label, time.Now(), meta)
	return err
}

func prunePreMigrationBackups(stateDirectory string, options BackupOptions) error {
	return backup.Prune(options.directory(stateDirectory), backup.KindPreMigration, backup.PreMigrationRetention)
}

// StageLogicalImport builds a separate catalog and delegates the live swap to
// staged restore. The caller specifies whether it already owns the writer lock.
func StageLogicalImport(ctx context.Context, stateDir string, source io.Reader, options backup.LogicalOptions, live bool, sourceName string) (backup.Manifest, map[string]int64, error) {
	if backup.RestorePending(stateDir) {
		return backup.Manifest{}, nil, backup.ErrRestorePending
	}
	if err := os.MkdirAll(stateDir, 0750); err != nil {
		return backup.Manifest{}, nil, err
	}
	scratch, err := os.MkdirTemp(stateDir, ".logical-import-*")
	if err != nil {
		return backup.Manifest{}, nil, err
	}
	defer os.RemoveAll(scratch)
	catalog, err := Open(ctx, scratch)
	if err != nil {
		return backup.Manifest{}, nil, err
	}
	defer catalog.Close()
	options.SchemaVersion, err = backup.CurrentSchemaVersion(ctx, catalog.State.DB)
	if err != nil {
		return backup.Manifest{}, nil, err
	}
	options.Dialect = backup.DialectSQLite
	versions, err := SchemaVersions()
	if err != nil {
		return backup.Manifest{}, nil, err
	}
	// An export from an older embedded migration is loaded at its own schema
	// in a scratch catalog under this directory and migrated forward first.
	options.SchemaVersions = versions
	if options.OpenScratch == nil {
		options.OpenScratch = logicalScratch(scratch)
	}
	manifest, counts, err := backup.ImportLogical(ctx, catalog.State.DB, source, options)
	if err != nil {
		return backup.Manifest{}, nil, err
	}
	name := filepath.Join(scratch, "import.tar.zst")
	meta := options.Meta
	meta.Passphrase = ""
	if err := backup.CreatePhysicalSQLite(ctx, catalog.State.DB, name, meta); err != nil {
		return backup.Manifest{}, nil, fmt.Errorf("package staged logical import: %w", err)
	}
	stage := backup.StageRestore
	if live {
		stage = backup.StageRestoreWhileOpen
	}
	_, err = stage(ctx, backup.StageOptions{StateDir: stateDir, Archive: name, SchemaVersions: versions, SourceName: sourceName})
	return manifest, counts, err
}
