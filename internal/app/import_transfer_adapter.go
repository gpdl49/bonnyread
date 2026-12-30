package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
)

// The Clean step of a released import source (06-import.md IMP-044). Each runs
// after the Record transaction that enqueued it.
const (
	releaseSourceAction   = workflow.ReleaseSourceAction
	tvReleaseSourceAction = workflow.TVReleaseSourceAction
)

func (app *App) inspectPayload(ctx context.Context, category, id, storage string) (placement.Effect, error) {
	return importing.InspectPayload(ctx, app.files, category, id, storage)
}
