package app

import (
	"context"
	"net/http"
	"time"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

func (app *App) downloadSpace(ctx context.Context) evaluate.Space {
	return downloads.DownloadSpace(ctx, app.downloader)
}

func movieSpaceSnapshot(ctx context.Context, catalog *ent.Client, download evaluate.Space) ([]evaluate.Space, int64, error) {
	reserve, err := downloads.MinimumFreeBytes(ctx, catalog)
	if err != nil {
		return nil, 0, err
	}
	library := evaluate.Space{Location: "library"}
	root, err := libraryroots.DefaultMovieRoot(ctx, catalog)
	switch {
	case err == nil:
		_, library.Available = inspectRoot(root)
	case !ent.IsNotFound(err):
		return nil, 0, err
	}
	return []evaluate.Space{download, library}, reserve, nil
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

// importRetry keeps a movie import that a transient refusal stopped in
// importing with the DLD-085 backoff, and blocks it once the budget is spent.
func (work attempt) importRetry(ctx context.Context, row *ent.Download, detail string) error {
	delay, ok := importRetryDelay(time.Since(work.job.CreatedAt))
	if !ok {
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "import_blocked", Detail: detail}, nil, "", 0)
	}
	if row.Detail != detail {
		err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
			if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
				return err
			}
			if _, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, func(update *ent.DownloadUpdateOne) {
				update.SetDetail(detail)
			}); err != nil {
				return err
			}
			return publishChange(ctx, tx, "activity", "download", row.ID, "updated", row.Version+1)
		})
		if err != nil {
			return err
		}
	}
	// Snooze the same job. Enqueuing an import while it runs hits its
	// per-movie dedupe policy and would leave no follow-up.
	return river.JobSnooze(delay)
}

// importRetryDelay spaces the attempts of an import stopped by a transient
// rejection with the DLD-085 backoff. It returns false once the 24 h budget
// is spent.
func importRetryDelay(elapsed time.Duration) (time.Duration, bool) {
	return importpipeline.TransientDelay(elapsed)
}
