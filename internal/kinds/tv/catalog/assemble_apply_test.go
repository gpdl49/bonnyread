package catalog

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func ingestAssembled(ctx context.Context, db *store.Store, snapshot tvassemble.Snapshot) (*ent.Entity, bool, error) {
	return tvassemble.Ingest(ctx, snapshot, func(ctx context.Context, input model.TVCatalogSeries) (*ent.Entity, bool, error) {
		return IngestTVSeries(ctx, db, input)
	})
}

func refreshAssembled(ctx context.Context, db *store.Store, snapshot tvassemble.Snapshot, at time.Time) (*ent.Entity, error) {
	return tvassemble.Refresh(ctx, snapshot, at, func(ctx context.Context, input model.TVCatalogSeries) (*ent.Entity, error) {
		return RefreshTVSeries(ctx, db, input)
	})
}
