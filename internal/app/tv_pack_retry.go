package app

import (
	"context"
	"net/http"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) authorizeTVPackRetry(ctx context.Context, tx *store.Tx, id string) (*ent.Download, error) {
	row, err := app.tvSearch().AuthorizePackRetry(ctx, tx, id, requestPrincipal(ctx).UserID)
	return row, tvProblem(err)
}

func (app *App) retryTVPackReservation(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, row *ent.Download, version int64) (httpapi.Reply, error) {
	result, err := app.tvSearch().RetryPackReservation(ctx, tx, audit, row, version)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	return response(http.StatusAccepted, gen.TVPackRetryAccepted{ReservationId: result.ID, Version: result.Version})
}
