package repo

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func seedRequestSeries(t *testing.T, db *store.Store) *ent.Entity {
	t.Helper()
	ctx := t.Context()
	var row *ent.Entity
	if err := db.Transact(ctx, func(tx *store.Tx) (err error) {
		row, err = storetest.SeedTVSeries(t, ctx, tx.Catalog, storetest.TVSeriesFixture())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return row
}

func eachTVAcquisitionEngine(t *testing.T, test func(*testing.T, store.DatabaseConfig)) {
	t.Run("sqlite", func(t *testing.T) { test(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { test(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}
