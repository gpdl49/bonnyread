package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

// OpenCatalogAt opens the SQLite catalog in directory and applies the embedded
// catalog migrations up to and including version only. River is not
// installed. Logical imports use it to load an export from an older schema.
func OpenCatalogAt(ctx context.Context, directory, version string) (*storage.SQLite, error) {
	versions, err := SchemaVersions()
	if err != nil {
		return nil, err
	}
	if !slices.Contains(versions, version) {
		return nil, fmt.Errorf("%w: %q", backup.ErrSchemaUnknown, version)
	}
	state, err := storage.Open(ctx, directory)
	if err != nil {
		return nil, err
	}
	if err := migrateCatalogTo(ctx, state.DB, version); err != nil {
		_ = state.Close()
		return nil, fmt.Errorf("migrate catalog to %s: %w", version, err)
	}
	return state, nil
}

// logicalScratch opens each older-schema scratch catalog in its own
// directory under parent. Close removes the directory.
func logicalScratch(parent string) func(context.Context, string) (*backup.LogicalScratch, error) {
	return func(ctx context.Context, version string) (*backup.LogicalScratch, error) {
		directory, err := os.MkdirTemp(parent, ".logical-upgrade-*")
		if err != nil {
			return nil, err
		}
		state, err := OpenCatalogAt(ctx, directory, version)
		if err != nil {
			return nil, errors.Join(err, os.RemoveAll(directory))
		}
		return &backup.LogicalScratch{
			DB:      state.DB,
			Dir:     directory,
			Migrate: func(ctx context.Context) error { return migrateCatalog(ctx, state.DB) },
			Close:   func() error { return errors.Join(state.Close(), os.RemoveAll(directory)) },
		}, nil
	}
}
