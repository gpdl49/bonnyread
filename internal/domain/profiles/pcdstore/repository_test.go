package pcdstore

import (
	"context"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

type testStore struct {
	*store.Store
	*Repository
}

func eachEngine(t *testing.T, test func(*testing.T, store.DatabaseConfig)) {
	t.Run("sqlite", func(t *testing.T) { test(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { test(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func openTestStore(t *testing.T, ctx context.Context, dir string, config store.DatabaseConfig) *testStore {
	t.Helper()
	db, err := store.OpenConfigured(ctx, dir, config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return &testStore{Store: db, Repository: New(db, nil)}
}
