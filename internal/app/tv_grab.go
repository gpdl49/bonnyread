package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) grabTVRelease(ctx context.Context, tx *store.Tx, search *ent.TVSearch, resultID string) (httpapi.Reply, error) {
	job, err := app.tvSearch().GrabRelease(ctx, tx, search, resultID, requestPrincipal(ctx).UserID)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	return acceptedJob(job)
}
