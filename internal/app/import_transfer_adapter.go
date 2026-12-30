package app

import (
	"context"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
)

func (app *App) inspectPayload(ctx context.Context, category, id, storage string) (placement.Effect, error) {
	return importing.InspectPayload(ctx, app.files, category, id, storage)
}
