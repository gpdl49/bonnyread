package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const tvQueue = workflow.TVQueue

// R8d removes the shared action adapters after the kind bindings land.
type attempt struct {
	app   *App
	job   *river.Job[workArgs]
	fence store.Fence
	keys  *jobkey.Ring
}

func (work attempt) shared() workflow.Attempt {
	return workflow.Attempt{Job: work.job, Fence: work.fence, Keys: work.keys}
}

func (work attempt) complete(ctx context.Context, fn func(*store.Tx) error) error {
	return work.shared().Complete(ctx, work.app.store, fn)
}

func (app *App) workflowWorker() *workflow.Worker {
	bind := func(run func(attempt, context.Context) error) workflow.Action {
		return func(ctx context.Context, shared workflow.Attempt) error {
			return run(attempt{app: app, job: shared.Job, fence: shared.Fence, keys: shared.Keys}, ctx)
		}
	}
	bindMovie := func(run func(*movie.DownloadAttempt, context.Context) error) workflow.Action {
		return func(ctx context.Context, shared workflow.Attempt) error {
			work := attempt{app: app, job: shared.Job, fence: shared.Fence, keys: shared.Keys}
			return run(work.movieAttempt(), ctx)
		}
	}
	bindTV := func(run func(*tv.DownloadAttempt, context.Context) error) workflow.Action {
		return func(ctx context.Context, shared workflow.Attempt) error {
			work := attempt{app: app, job: shared.Job, fence: shared.Fence, keys: shared.Keys}
			return run(work.tvAttempt(), ctx)
		}
	}
	return workflow.NewWorker(app.store, app.nodeID, moviecatalog.ReindexTitle, workflow.Actions{
		// R8d composes the kind actions with the shared dispatcher.
		SearchMovie:        app.movieSearch().Work,
		DownloadMovie:      bindMovie((*movie.DownloadAttempt).Download),
		ImportMovie:        bindMovie((*movie.DownloadAttempt).ImportFile),
		Reindex:            bindMovie((*movie.DownloadAttempt).Reindex),
		ReleaseMovieSource: bindMovie((*movie.DownloadAttempt).ReleaseMovieSource),

		// R8d composes the TV search actions with the shared dispatcher.
		SearchEpisode: func(ctx context.Context, shared workflow.Attempt) error {
			return app.tvSearch().WorkEpisode(ctx, shared)
		},
		SearchSeason: func(ctx context.Context, shared workflow.Attempt) error {
			return app.tvSearch().WorkSeason(ctx, shared)
		},
		DownloadEpisode:      bindTV((*tv.DownloadAttempt).Download),
		ImportEpisode:        bindTV((*tv.DownloadAttempt).Import),
		ReleaseEpisodeSource: bindTV((*tv.DownloadAttempt).ReleaseSource),

		// R8d composes the actions that still dispatch to both kinds.
		Seed:          bind(attempt.seed),
		CleanupClient: bind(attempt.cleanupClient),
		CleanRetired:  bind(attempt.cleanRetired),
		WriteMetadata: bind(attempt.writeMetadata),
		Extract:       bind(attempt.extractPayload),
		Process:       bind(attempt.processingStep),
	})
}
