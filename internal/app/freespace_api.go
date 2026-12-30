package app

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/kinds/movie"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

func (app *App) downloadSpace(ctx context.Context) evaluate.Space {
	return downloads.DownloadSpace(ctx, app.downloader)
}

func (app *App) GetFreeSpaceSettings(ctx context.Context) (gen.FreeSpaceSettings, error) {
	n, err := downloads.MinimumFreeBytes(ctx, app.store.Catalog)
	return gen.FreeSpaceSettings{MinimumFreeBytes: n}, err
}

func (app *App) ReplaceFreeSpaceSettings(ctx context.Context, input gen.FreeSpaceSettings) (gen.FreeSpaceSettings, error) {
	if input.MinimumFreeBytes < 0 || input.MinimumFreeBytes > 1<<53-1 {
		return gen.FreeSpaceSettings{}, problem(http.StatusUnprocessableEntity, "invalid_free_space", "Enter a valid non-negative byte reserve.")
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := downloads.SetMinimumFreeBytes(ctx, tx, input.MinimumFreeBytes); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "free_space.updated", TargetType: "evaluation_settings", TargetID: downloads.MovieSpaceSettings,
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"minimumFreeBytes": input.MinimumFreeBytes}})
	})
	return input, err
}

var importRetryDelay = movie.ImportRetryDelay
