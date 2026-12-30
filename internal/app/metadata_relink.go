package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) RelinkMetadata(ctx context.Context, request metadata.RelinkRequest) (metadata.RelinkImpact, error) {
	switch request.Kind {
	case "tv":
		return app.tvCatalogue().RelinkMetadata(ctx, request)
	case "movie":
		worker := movie.MetadataRefresh{Store: app.store, Source: app.metadataSources.TMDb(), Now: app.clock}
		return worker.RelinkMetadata(ctx, request)
	default:
		return metadata.RelinkImpact{}, metadata.ErrInvalidRelink
	}
}

func (app *App) wakeIdentityWork(ctx context.Context, tx *store.Tx, row *ent.Event) error {
	switch {
	case row.Topic == "movie" && row.Type == metadatarepo.EntityMerged:
		id, err := metadatarepo.IdentityEventTarget(row)
		if err != nil {
			return err
		}
		return app.movieSearch().WakeFold(ctx, tx, id)
	case row.Topic == "tv" && (row.Type == metadatarepo.EntityMerged || row.Type == metadatarepo.IdentityRekeyed):
		id, err := metadatarepo.IdentityEventTarget(row)
		if err != nil {
			return err
		}
		return app.tvSearch().WakeFold(ctx, tx, id)
	default:
		return nil
	}
}
