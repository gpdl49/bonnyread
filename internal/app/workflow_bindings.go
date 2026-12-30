package app

import (
	"context"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const tvQueue = workflow.TVQueue

// R8b and R8c replace the app attempt with shared attempt state in the kind
// actions. The job, fence and ring are the same ones held by the dispatcher.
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
	return workflow.NewWorker(app.store, app.nodeID, reindexTitle, workflow.Actions{
		// R8b replaces the movie actions and the movie side of shared actions.
		SearchMovie:        app.movieSearch().Work,
		DownloadMovie:      bind(attempt.download),
		ImportMovie:        bind(attempt.importFile),
		Reindex:            bind(attempt.reindex),
		ReleaseMovieSource: bind(attempt.releaseMovieSource),

		// R8c replaces the episode and season actions and the TV side of shared actions.
		SearchEpisode:        bind(attempt.searchTVEpisode),
		SearchSeason:         bind(attempt.searchTVSeason),
		DownloadEpisode:      bind(attempt.downloadTV),
		ImportEpisode:        bind(attempt.importTV),
		ReleaseEpisodeSource: bind(attempt.releaseTVSource),

		// R8b and R8c move the kind continuations; R8d removes these app bindings.
		Seed:          bind(attempt.seed),
		CleanupClient: bind(attempt.cleanupClient),
		CleanRetired:  bind(attempt.cleanRetired),
		WriteMetadata: bind(attempt.writeMetadata),
		Extract:       bind(attempt.extractPayload),
		Process:       bind(attempt.processingStep),
	})
}
