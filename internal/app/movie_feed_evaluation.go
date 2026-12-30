package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"context"
	"strconv"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// prepareMovieFeedEvaluation supplies the movie evaluator until R8 moves it
// to kinds/movie. The feed worker owns its fence and completion transaction.
func (app *App) prepareMovieFeedEvaluation(ctx context.Context) (context.Context, managed.EvaluateDiscovered) {
	clientSpace := app.downloadSpace(ctx)
	ctx = app.withTorrentSpace(ctx)
	return ctx, func(ctx context.Context, tx *store.Tx, load managed.LoadDiscovered, links map[string]string) error {
		movies, err := catalogrow.MonitoredMovies(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		torrentEnabled, err := torrenttransport.Configured(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		evals := make(map[int64]*movieEvaluation, len(movies))
		for _, movie := range movies {
			if evals[movie.ID], err = loadMovieEvaluation(ctx, app.releaseParser, tx.Catalog, movie, evaluate.RSS); err != nil {
				return err
			}
			evals[movie.ID].torrentConfigured = torrentEnabled
			if err := evals[movie.ID].loadSpace(ctx, tx.Catalog, clientSpace); err != nil {
				return err
			}
		}
		rows, err := load()
		if err != nil {
			return err
		}
		var candidates []grabCandidate
		for _, row := range rows {
			release := row.Release
			if release.Protocol == "" {
				release.Protocol = managed.IndexerProtocol(row.Edges.Indexer)
			}
			// Keyed by movie item id (RDM-005); diagnostic only.
			verdicts := map[int]model.Release{}
			for _, movie := range movies {
				verdict := evals[movie.ID].verdict(ctx, row.ReleaseKey, row.IndexerID, release)
				verdicts[int(movie.ID)] = verdict
				if err := writeReleaseDecision(ctx, tx, movie, releasedecision.SourceRss, row.IndexerID, verdict, nil); err != nil {
					return err
				}
			}
			if err := row.Update().SetVerdicts(verdicts).Exec(ctx); err != nil {
				return err
			}
			release.Download = links[strconv.Itoa(row.ID)]
			candidates = append(candidates, newGrabCandidate(row.ReleaseKey, row.IndexerID, release, pendinggrab.SourceRss, row.DiscoveredAt))
		}
		// Automatic grab of the best accepted release per movie slot (§5.1).
		for _, movie := range movies {
			if _, err := app.autograb(ctx, tx, movie.ID, grabdecision.SourceRss, candidates, clientSpace, time.Now()); err != nil {
				return err
			}
		}
		return nil
	}
}

func (app *App) addIndexerWorkers(workers *river.Workers) {
	river.AddWorker(workers, app.managed.DispatchWorker())
	river.AddWorker(workers, app.managed.RSSWorker())
	river.AddWorker(workers, app.managed.CapsWorker())
	river.AddWorker(workers, app.managed.EvaluateWorker(app.prepareMovieFeedEvaluation))
	river.AddWorker(workers, app.managed.AutomaticWorker())
	app.addAutograbWorkers(workers)
}
