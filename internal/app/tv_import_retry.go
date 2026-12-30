package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func (app *App) retryTVImport(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id string, version int64) (httpapi.Reply, error) {
	job, err := app.tvSearch().RetryImport(ctx, tx, audit, id, version, requestPrincipal(ctx).UserID)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	return acceptedJob(job)
}
