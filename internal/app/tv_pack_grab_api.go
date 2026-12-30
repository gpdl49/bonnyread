package app

import (
	"context"
	"net/http"

	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// R8d binds the authenticated pack command to the API.
func (app *App) authorizeTVPackGrabJob(ctx context.Context, tx *store.Tx, jobID string) (*rivertype.JobRow, error) {
	job, err := app.tvSearch().AuthorizePackGrabJob(ctx, tx, jobID, requestPrincipal(ctx).UserID)
	return job, tvProblem(err)
}

func (app *App) grabTVSeasonPack(ctx context.Context, tx *store.Tx, job *rivertype.JobRow, candidateID string) (httpapi.Reply, error) {
	reservation, err := app.tvSearch().GrabSeasonPack(ctx, tx, job, candidateID, requestPrincipal(ctx), jobOriginMetadata)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	return response(http.StatusAccepted, tvPackReservationBody(reservation))
}
