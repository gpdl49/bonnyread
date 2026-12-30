package tv

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func ProjectAllSceneMappings(ctx context.Context, tx *store.Tx) error {
	return mappings.Project(ctx, tx.Catalog)
}
