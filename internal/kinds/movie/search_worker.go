package movie

import (
	"context"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/library/movieavailability"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (work searchAttempt) search(ctx context.Context) error {
	ctx = evaluation.WithCompiledRules(ctx, &work.service.rules)
	search, err := work.service.store.Catalog.Search.Get(ctx, work.job.Args.Target)
	if ent.IsNotFound(err) {
		return river.JobCancel(err)
	}
	if err != nil {
		return err
	}
	movie, err := catalogrow.MovieByID(ctx, work.service.store.Catalog, search.ItemID)
	if ent.IsNotFound(err) {
		return river.JobSnooze(time.Second)
	}
	if err != nil {
		return err
	}
	work.itemID = movie.ID
	if !movie.Monitored {
		return river.JobCancel(work.service.refusals.AdoptedReadOnly())
	}
	// A user search clears the hold before enqueueing. A hold at execution
	// time belongs to a later deletion, or to a search queued by a request.
	if movie.SearchHold {
		return work.complete(ctx, func(tx *store.Tx) error {
			if err := tx.Catalog.Search.UpdateOneID(work.job.Args.Target).SetState("failed").Exec(ctx); err != nil {
				return err
			}
			return managed.SearchCompleted(ctx, tx, work.job.Args.Target, "search_hold")
		})
	}
	if work.job.Args.Automatic {
		now := work.service.clock()
		status, err := movieavailability.ForItem(ctx, work.service.store.Catalog, movie.ID, movie.TitleSlotID, now)
		if err != nil {
			return err
		}
		if !status.Available {
			return river.JobSnooze(min(status.WakeAt().Sub(now), 24*time.Hour))
		}
	}
	indexers, err := work.service.store.Catalog.Indexer.Query().WithState().Order(ent.Asc(indexer.FieldPriority, indexer.FieldID)).All(ctx)
	if err != nil {
		return err
	}
	if len(indexers) > 0 || work.job.Args.Automatic {
		return work.searchManaged(ctx, movie, indexers)
	}
	found, err := work.service.managed.LegacyIndexer().Search(ctx, acquisition.Movie{ID: movie.MetadataID, Title: movie.Title, Year: movie.Year})
	if err != nil {
		return err
	}
	eval, err := loadEvaluationSnapshot(ctx, work.service.engine, work.service.store.Catalog, movie, evaluate.Interactive)
	if err != nil {
		return err
	}
	if err := eval.loadSpace(ctx, work.service.store.Catalog, work.service.downloadSpace(ctx), work.service.availableBytes); err != nil {
		return err
	}
	releases := make([]model.Release, 0, len(found))
	for _, release := range found {
		releases = append(releases, eval.SearchVerdict(ctx, release.GUID, downloads.FixtureIndexerID, release))
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		if err := tx.Catalog.Search.UpdateOneID(work.job.Args.Target).SetState("succeeded").SetReleases(releases).Exec(ctx); err != nil {
			return err
		}
		if err := writeReleaseDecisions(ctx, tx, movie, releasedecision.SourceSearch, downloads.FixtureIndexerID, releases); err != nil {
			return err
		}
		if err := managed.SearchCompleted(ctx, tx, work.job.Args.Target, "searched"); err != nil {
			return err
		}
		return tx.Publish(ctx, "searches", "search.indexer_completed", map[string]any{
			"type": "search.indexer_completed", "searchId": work.job.Args.Target, "indexerId": downloads.FixtureIndexerID, "outcome": "success", "count": len(releases),
			"_userId": work.job.Args.Requester,
		})
	})
}

type searchAttempt struct {
	service *Search
	job     *river.Job[workflow.Args]
	fence   store.Fence
	shared  workflow.Attempt
	itemID  int64
}

func (s *Search) Work(ctx context.Context, shared workflow.Attempt) error {
	return (searchAttempt{service: s, job: shared.Job, fence: shared.Fence, shared: shared}).search(ctx)
}

func (work searchAttempt) complete(ctx context.Context, fn func(*store.Tx) error) error {
	return work.shared.Complete(ctx, work.service.store, func(tx *store.Tx) error {
		search, err := tx.Catalog.Search.Get(ctx, work.job.Args.Target)
		if ent.IsNotFound(err) {
			return river.JobCancel(err)
		}
		if err != nil {
			return err
		}
		if search.ItemID != work.itemID {
			return river.JobSnooze(time.Second)
		}
		return fn(tx)
	})
}
