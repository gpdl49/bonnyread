package managed

import (
	"context"
	"slices"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

// queueRSSCatchup uses the existing wanted and search ledger rules. A gap
// gives no title list, so search wanted slots in the feed's media scopes.
// The search dispatcher admits each intent against the automatic quota.
func (app *Service) queueRSSCatchup(ctx context.Context, fence store.Fence, job *river.Job[IndexerEvaluateArgs]) error {
	row, err := app.store.Catalog.Indexer.Get(ctx, job.Args.GapIndexer)
	if ent.IsNotFound(err) || err == nil && !row.EnableRss {
		return nil
	}
	if err != nil {
		return err
	}
	var kinds []string
	if len(row.MovieCategories) > 0 {
		kinds = append(kinds, "movie")
	}
	if len(acquisition.TVCategories(row)) > 0 {
		kinds = append(kinds, "tv")
	}
	for _, kind := range kinds {
		set, err := app.backlogCandidates(ctx, app.store.Catalog, backlog.Rule{
			MediaKind: kind, CycleStartedAt: job.Args.GapAt.Add(-24 * time.Hour),
		}, app.clock())
		if err != nil {
			return err
		}
		for batch := range slices.Chunk(set.Candidates, 50) {
			if err := app.store.Transact(ctx, func(tx *store.Tx) error {
				if err := app.store.CheckFence(ctx, tx, fence, job.JobRow); err != nil {
					return err
				}
				added := false
				for _, candidate := range batch {
					if !candidate.Eligible {
						continue
					}
					fresh, err := EnqueueSearchIntent(ctx, tx, SearchIntentInput{
						ItemID: candidate.ItemID, Slot: candidate.SlotDefinitionID,
						Lane: searchintent.LaneBacklog, Reason: "rss_gap",
					})
					if err != nil {
						return err
					}
					added = added || fresh
				}
				if added {
					_, err := app.store.Queue.InsertTx(ctx, tx.SQL, SearchQueueDispatchArgs{},
						&river.InsertOpts{UniqueOpts: IndexerPendingUnique()})
					return err
				}
				return nil
			}); err != nil {
				return err
			}
		}
	}
	return nil
}
