package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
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
