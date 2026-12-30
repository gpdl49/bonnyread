package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// R8d binds the metadata refresh callback at composition.
func (app *App) applyTVMetadataRoot(ctx context.Context, root *ent.MetadataRefresh) (refresh.Result, error) {
	return app.tvCatalogue().ApplyMetadataRoot(ctx, root)
}
