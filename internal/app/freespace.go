package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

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

const movieSpaceSettings = "movie"

var errMinimumFreeSpace = errors.New("MinimumFreeSpace")

type downloaderSpace interface {
	AvailableBytes(context.Context) (*int64, error)
}

func (app *App) downloadSpace(ctx context.Context) evaluate.Space {
	sample := evaluate.Space{Location: "downloadClient"}
	if client, ok := app.downloader.(downloaderSpace); ok {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if available, err := client.AvailableBytes(ctx); err == nil && available != nil && *available >= 0 {
			sample.Available = available
		}
	}
	return sample
}

func movieSpaceSnapshot(ctx context.Context, catalog *ent.Client, download evaluate.Space) ([]evaluate.Space, int64, error) {
	reserve, err := minimumFreeBytes(ctx, catalog)
	if err != nil {
		return nil, 0, err
	}
	library := evaluate.Space{Location: "library"}
	root, err := defaultMovieRoot(ctx, catalog)
	switch {
	case err == nil:
		_, library.Available = inspectRoot(root)
	case !ent.IsNotFound(err):
		return nil, 0, err
	}
	return []evaluate.Space{download, library}, reserve, nil
}

func minimumFreeBytes(ctx context.Context, catalog *ent.Client) (int64, error) {
	row, err := catalog.EvaluationSettings.Get(ctx, movieSpaceSettings)
	if ent.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.MinimumFreeBytes, nil
}

func (app *App) GetFreeSpaceSettings(ctx context.Context) (gen.FreeSpaceSettings, error) {
	n, err := minimumFreeBytes(ctx, app.store.Catalog)
	return gen.FreeSpaceSettings{MinimumFreeBytes: n}, err
}

func (app *App) ReplaceFreeSpaceSettings(ctx context.Context, input gen.FreeSpaceSettings) (gen.FreeSpaceSettings, error) {
	if input.MinimumFreeBytes < 0 || input.MinimumFreeBytes > 1<<53-1 {
		return gen.FreeSpaceSettings{}, problem(http.StatusUnprocessableEntity, "invalid_free_space", "Enter a valid non-negative byte reserve.")
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if _, err := tx.Catalog.EvaluationSettings.UpdateOneID(movieSpaceSettings).SetMinimumFreeBytes(input.MinimumFreeBytes).Save(ctx); ent.IsNotFound(err) {
			if err := tx.Catalog.EvaluationSettings.Create().SetID(movieSpaceSettings).SetMinimumFreeBytes(input.MinimumFreeBytes).Exec(ctx); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "free_space.updated", TargetType: "evaluation_settings", TargetID: movieSpaceSettings,
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"minimumFreeBytes": input.MinimumFreeBytes}})
	})
	return input, err
}

func importSpaceCheck(read func(*os.Root) (*int64, error), size, reserve int64) func(*os.Root) error {
	return func(dir *os.Root) error {
		available, err := read(dir)
		if err != nil {
			return fmt.Errorf("read library free space: %w", err)
		}
		short, required := evaluate.SpaceShortfall(evaluate.Space{Available: available}, size, reserve)
		if short {
			return fmt.Errorf("%w: %d bytes available, %d bytes required", errMinimumFreeSpace, *available, required)
		}
		return nil
	}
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
