package workflow

import (
	"context"
	"strconv"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
)

// CancelTitleSearches cancels queued and running searches before their
// catalogue targets disappear and retires any cached season offers.
func CancelTitleSearches(ctx context.Context, db *store.Store, tx *store.Tx, searches []string, placements []int64) error {
	active := []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
		rivertype.JobStateRetryable, rivertype.JobStateScheduled}
	for _, search := range searches {
		params := river.NewJobListParams().Kinds(Args{}.Kind()).States(active...).
			Where("args ->> 'target' = @target AND (args ->> 'action' = 'search' OR args ->> 'action' = @tv)",
				river.NamedArgs{"target": search, "tv": TVSearchAction})
		if err := visitRemovedTitleJobs(ctx, db, tx, params, func(job *rivertype.JobRow) error {
			_, err := db.Queue.JobCancelTx(ctx, tx.SQL, job.ID)
			return err
		}); err != nil {
			return err
		}
	}
	for _, id := range placements {
		params := river.NewJobListParams().Kinds(Args{}.Kind()).
			Where("args ->> 'action' = @action AND args ->> 'tvSeasonPlacement' = @placement",
				river.NamedArgs{"action": TVSeasonSearchAction, "placement": strconv.FormatInt(id, 10)})
		if err := visitRemovedTitleJobs(ctx, db, tx, params, func(job *rivertype.JobRow) error {
			switch job.State {
			case rivertype.JobStateCompleted, rivertype.JobStateCancelled, rivertype.JobStateDiscarded:
			default:
				if _, err := db.Queue.JobCancelTx(ctx, tx.SQL, job.ID); err != nil {
					return err
				}
			}
			_, err := tx.Catalog.IndexerSearch.Delete().Where(indexersearch.SearchIDEQ(SeasonOfferKey(job.ID, job.CreatedAt))).Exec(ctx)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func visitRemovedTitleJobs(ctx context.Context, db *store.Store, tx *store.Tx, params *river.JobListParams, visit func(*rivertype.JobRow) error) error {
	for {
		result, err := db.Queue.JobListTx(ctx, tx.SQL, params)
		if err != nil {
			return err
		}
		for _, job := range result.Jobs {
			if err := visit(job); err != nil {
				return err
			}
		}
		if len(result.Jobs) == 0 || result.LastCursor == nil {
			return nil
		}
		params = params.After(result.LastCursor)
	}
}

func SeasonOfferKey(jobID int64, createdAt time.Time) string {
	return "tv-season:" + strconv.FormatInt(jobID, 10) + ":" + createdAt.UTC().Format(time.RFC3339Nano)
}
