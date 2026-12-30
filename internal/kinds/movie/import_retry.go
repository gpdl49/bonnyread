package movie

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// importRetry keeps a movie import that a transient refusal stopped in
// importing with the DLD-085 backoff, and blocks it once the budget is spent.
func (work *DownloadAttempt) importRetry(ctx context.Context, row *ent.Download, detail string) error {
	delay, ok := ImportRetryDelay(time.Since(work.Job.CreatedAt))
	if !ok {
		return work.RecordAndFollow(ctx, row, nzbfast.Observation{Phase: "import_blocked", Detail: detail}, nil, "", 0)
	}
	if row.Detail != detail {
		err := work.db.Transact(ctx, func(tx *store.Tx) error {
			if err := work.db.CheckFence(ctx, tx, work.Fence, work.Job.JobRow); err != nil {
				return err
			}
			if _, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, func(update *ent.DownloadUpdateOne) {
				update.SetDetail(detail)
			}); err != nil {
				return err
			}
			return store.PublishChange(ctx, tx, "activity", "download", row.ID, "updated", row.Version+1)
		})
		if err != nil {
			return err
		}
	}
	// Snooze the same job. Enqueuing an import while it runs hits its
	// per-movie dedupe policy and would leave no follow-up.
	return river.JobSnooze(delay)
}

// ImportRetryDelay spaces the attempts of an import stopped by a transient
// rejection with the DLD-085 backoff. It returns false once the 24 h budget
// is spent.
func ImportRetryDelay(elapsed time.Duration) (time.Duration, bool) {
	return importpipeline.TransientDelay(elapsed)
}
