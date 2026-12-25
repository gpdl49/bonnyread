package app

import (
	"context"
	"errors"
	"hash/fnv"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexerdiscoveredrelease"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexerschedule"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/store/ent/movie"
	"github.com/gpdl49/bonnyread/internal/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

type indexerDispatchArgs struct{}

func (indexerDispatchArgs) Kind() string { return "indexer_dispatch" }

type indexerRSSArgs struct {
	ID string `json:"indexerId" river:"unique"`
}

func (indexerRSSArgs) Kind() string { return "indexer_rss" }

type indexerCapsArgs struct {
	ID      string `json:"indexerId"`
	Version int    `json:"version"`
}

func (indexerCapsArgs) Kind() string { return "indexer_caps" }

type indexerEvaluateArgs struct {
	IDs []int `json:"ids"`
	// Links carries each new Usenet release's NZB link, API key removed, by
	// discovered release ID. The discovered rows stay link-free audit
	// records; automatic grab needs the link (EVL-093).
	Links map[string]string `json:"links,omitempty"`
}

func (indexerEvaluateArgs) Kind() string { return "indexer_evaluate_rss" }

type indexerAutomaticArgs struct{}

func (indexerAutomaticArgs) Kind() string { return "indexer_automatic_search" }

func (app *App) addIndexerWorkers(workers *river.Workers) {
	river.AddWorker(workers, &indexerDispatchWorker{app: app})
	river.AddWorker(workers, &indexerRSSWorker{app: app})
	river.AddWorker(workers, &indexerCapsWorker{app: app})
	river.AddWorker(workers, &indexerEvaluateWorker{app: app})
	river.AddWorker(workers, &indexerAutomaticWorker{app: app})
	river.AddWorker(workers, &definitionsUpdateWorker{app: app})
	app.addAutograbWorkers(workers)
}

func (app *App) scheduleIndexerJobs() {
	app.store.Queue.PeriodicJobs().AddMany([]*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) {
			return indexerDispatchArgs{}, &river.InsertOpts{UniqueOpts: indexerPendingUnique()}
		}, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(15*time.Minute), func() (river.JobArgs, *river.InsertOpts) {
			return indexerAutomaticArgs{}, &river.InsertOpts{UniqueOpts: indexerPendingUnique()}
		}, nil),
		// Daily feed check (ACQ-044); it downloads only when the pin moved.
		river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour), definitionsUpdateJob, nil),
	})
}

func indexerPendingUnique() river.UniqueOpts {
	return river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
		rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}}
}

func nextIndexerPoll(row *ent.Indexer, now time.Time) time.Time {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(row.ID))
	interval := time.Duration(row.RssIntervalMinutes) * time.Minute
	jitter := time.Duration(hash.Sum32()%201) * interval / 1000
	return now.Add(interval + jitter)
}

type indexerDispatchWorker struct {
	river.WorkerDefaults[indexerDispatchArgs]
	app *App
}

func (w *indexerDispatchWorker) Work(ctx context.Context, job *river.Job[indexerDispatchArgs]) error {
	fence, err := w.app.store.Claim(ctx, "indexer:rss-dispatch", job.JobRow)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		now := time.Now().UTC()
		rows, err := tx.Catalog.IndexerSchedule.Query().Where(indexerschedule.NextAtLTE(now)).
			Order(ent.Asc(indexerschedule.FieldNextAt)).Limit(500).WithIndexer().All(ctx)
		if err != nil {
			return err
		}
		for _, schedule := range rows {
			if _, err := w.app.store.Queue.InsertTx(ctx, tx.SQL, indexerRSSArgs{ID: schedule.IndexerID},
				&river.InsertOpts{UniqueOpts: indexerPendingUnique()}); err != nil {
				return err
			}
			if err := schedule.Update().SetNextAt(nextIndexerPoll(schedule.Edges.Indexer, now)).Exec(ctx); err != nil {
				return err
			}
		}
		if _, err := tx.Catalog.IndexerDiscoveredRelease.Delete().Where(
			indexerdiscoveredrelease.DiscoveredAtLT(now.Add(-14 * 24 * time.Hour))).Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.Catalog.IndexerSearch.Delete().Where(indexersearch.ExpiresAtLTE(now)).Exec(ctx); err != nil {
			return err
		}
		_, err = tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), "DELETE FROM indexer_usages WHERE (bucket + 1) * window_seconds < ?"), now.Add(-14*24*time.Hour).Unix())
		return err
	})
}

type indexerCapsWorker struct {
	river.WorkerDefaults[indexerCapsArgs]
	app *App
}

func (w *indexerCapsWorker) Work(ctx context.Context, job *river.Job[indexerCapsArgs]) error {
	row, err := w.app.store.Catalog.Indexer.Get(ctx, job.Args.ID)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil || row.Version != job.Args.Version {
		return err
	}
	_, err = w.app.indexerCaps(ctx, row, "automatic", false)
	var upstream *acquisition.RequestError
	if errors.As(err, &upstream) || errors.Is(err, errIndexerChanged) {
		return nil
	}
	return err
}

type indexerRSSWorker struct {
	river.WorkerDefaults[indexerRSSArgs]
	app *App
}

func (w *indexerRSSWorker) Work(ctx context.Context, job *river.Job[indexerRSSArgs]) error {
	row, err := w.app.store.Catalog.Indexer.Query().Where(indexer.IDEQ(job.Args.ID)).WithState().Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil || !row.EnableRss || len(row.MovieCategories) == 0 {
		return err
	}
	state := row.Edges.State
	if indexerFacetBlocked(state.Facets["rss"], time.Now()) {
		return nil
	}
	fence, err := w.app.store.Claim(ctx, "indexer:rss:"+row.ID, job.JobRow)
	if err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 24*time.Second)
	defer cancel()
	releases, gap, pollErr := w.app.pollIndexerRSS(probeCtx, row)
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		if err := currentIndexer(ctx, tx.Catalog, row); errors.Is(err, errIndexerChanged) {
			return nil
		} else if err != nil {
			return err
		}
		if err := w.app.recordIndexerOutcome(ctx, tx, state.ID, "rss", pollErr); err != nil {
			return err
		}
		if pollErr != nil {
			return nil
		}
		return w.app.storeIndexerRSS(ctx, tx, row, releases, gap)
	})
}

func (app *App) pollIndexerRSS(ctx context.Context, row *ent.Indexer) ([]acquisition.Release, bool, error) {
	caps, err := app.indexerCaps(ctx, row, "rss", false)
	if err != nil {
		return nil, false, err
	}
	client, err := app.outboundIndexer(ctx, row, "rss")
	if err != nil {
		return nil, false, err
	}
	defer client.CloseIdleConnections()
	categories := acquisition.ExpandCategories(row.MovieCategories, caps)
	state := row.Edges.State
	reached, capped := false, false
	cutoff := time.Now().Add(-24 * time.Hour)
	releases, exhausted, err := app.indexerPages(ctx, row, client, "rss", caps, acquisition.RecentQuery(categories), categories,
		func(release acquisition.Release) bool {
			reached = release.Key == state.RssGUID || (state.RssPublishedAt != nil &&
				!release.PublishedAt.IsZero() && release.PublishedAt.Before(*state.RssPublishedAt))
			capped = !release.PublishedAt.IsZero() && release.PublishedAt.Before(cutoff)
			return reached || capped
		})
	gap := !reached && state.RssGUID != "" && (!exhausted || capped)
	return releases, gap, err
}

func (app *App) storeIndexerRSS(ctx context.Context, tx *store.Tx, row *ent.Indexer, releases []acquisition.Release, gap bool) error {
	torrentEnabled, err := torrentConfigured(ctx, tx.Catalog)
	if err != nil {
		return err
	}
	state := row.Edges.State
	update := tx.Catalog.IndexerState.UpdateOneID(state.ID).SetRssGap(gap)
	var ids []int
	links := map[string]string{}
	for i, release := range releases {
		if i == 0 {
			update.SetRssGUID(release.Key)
			if release.PublishedAt.IsZero() {
				update.ClearRssPublishedAt()
			} else {
				update.SetRssPublishedAt(release.PublishedAt.UTC())
			}
		}
		key := managedResultID(row.ID, release.Key)
		seen, err := tx.Catalog.IndexerDiscoveredRelease.Query().Where(indexerdiscoveredrelease.IndexerIDEQ(row.ID),
			indexerdiscoveredrelease.ReleaseKeyEQ(key)).Exist(ctx)
		if err != nil {
			return err
		}
		if seen {
			continue
		}
		// This row is both the GUID deduplication key and the redacted audit record.
		link := release.Download
		release.Download = ""
		delete(release.Attributes, "magneturl")
		saved, err := tx.Catalog.IndexerDiscoveredRelease.Create().SetIndexerID(row.ID).SetReleaseKey(key).SetRelease(release).Save(ctx)
		if err != nil {
			return err
		}
		ids = append(ids, saved.ID)
		if link != "" && (release.Protocol != model.ProtocolTorrent || torrentEnabled) {
			links[strconv.Itoa(saved.ID)] = link
		}
	}
	if len(ids) > 0 {
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, indexerEvaluateArgs{IDs: ids, Links: links}, nil); err != nil {
			return err
		}
	}
	if gap && !state.RssGap {
		to := state.RssGUID
		if len(releases) > 0 {
			to = releases[0].Key
		}
		if err := tx.Publish(ctx, "health", "acquisition.rss_gap", map[string]string{
			"type": "acquisition.rss_gap", "indexer": row.ID, "from": state.RssGUID, "to": to,
		}); err != nil {
			return err
		}
	}
	return update.Exec(ctx)
}

type indexerEvaluateWorker struct {
	river.WorkerDefaults[indexerEvaluateArgs]
	app *App
}

func (w *indexerEvaluateWorker) Work(ctx context.Context, job *river.Job[indexerEvaluateArgs]) error {
	fence, err := w.app.store.Claim(ctx, "indexer:rss-evaluate", job.JobRow)
	if err != nil {
		return err
	}
	clientSpace := w.app.downloadSpace(ctx)
	ctx = w.app.withTorrentSpace(ctx)
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		movies, err := tx.Catalog.Movie.Query().Where(movie.SlotPathIsNil()).All(ctx)
		if err != nil {
			return err
		}
		torrentEnabled, err := torrentConfigured(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		evals := make(map[int]*movieEvaluation, len(movies))
		for _, movie := range movies {
			if evals[movie.ID], err = loadMovieEvaluation(ctx, tx.Catalog, movie, evaluate.RSS); err != nil {
				return err
			}
			evals[movie.ID].torrentConfigured = torrentEnabled
			if err := evals[movie.ID].loadSpace(ctx, tx.Catalog, clientSpace); err != nil {
				return err
			}
		}
		rows, err := tx.Catalog.IndexerDiscoveredRelease.Query().Where(indexerdiscoveredrelease.IDIn(job.Args.IDs...)).WithIndexer().All(ctx)
		if err != nil {
			return err
		}
		var candidates []grabCandidate
		for _, row := range rows {
			release := row.Release
			if release.Protocol == "" {
				release.Protocol = acquisition.IndexerProtocol(string(row.Edges.Indexer.Driver))
			}
			verdicts := map[int]model.Release{}
			for _, movie := range movies {
				verdicts[movie.ID] = evals[movie.ID].verdict(ctx, row.ReleaseKey, row.IndexerID, release)
				if err := writeReleaseDecision(ctx, tx, movie, releasedecision.SourceRss, row.IndexerID, verdicts[movie.ID], nil); err != nil {
					return err
				}
			}
			if err := row.Update().SetVerdicts(verdicts).Exec(ctx); err != nil {
				return err
			}
			release.Download = job.Args.Links[strconv.Itoa(row.ID)]
			candidates = append(candidates, newGrabCandidate(row.ReleaseKey, row.IndexerID, release, pendinggrab.SourceRss, row.DiscoveredAt))
		}
		// Automatic grab of the best accepted release per movie slot (§5.1).
		for _, movie := range movies {
			if _, err := w.app.autograb(ctx, tx, movie.ID, grabdecision.SourceRss, candidates, clientSpace, time.Now()); err != nil {
				return err
			}
		}
		return nil
	})
}

type indexerAutomaticWorker struct {
	river.WorkerDefaults[indexerAutomaticArgs]
	app *App
}

func (w *indexerAutomaticWorker) Work(ctx context.Context, job *river.Job[indexerAutomaticArgs]) error {
	fence, err := w.app.store.Claim(ctx, "indexer:automatic-search", job.JobRow)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		enabled, err := tx.Catalog.Indexer.Query().Where(indexer.EnableAutoSearchEQ(true)).Exist(ctx)
		if err != nil || !enabled {
			return err
		}
		movies, err := tx.Catalog.Movie.Query().Where(movie.SlotPathIsNil()).All(ctx)
		if err != nil {
			return err
		}
		for _, movie := range movies {
			wanted, err := automaticWanted(ctx, tx.Catalog, movie)
			if err != nil {
				return err
			}
			if !wanted {
				continue
			}
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			if err := tx.Catalog.Search.Create().SetID(id.String()).SetMovieID(movie.ID).Exec(ctx); err != nil {
				return err
			}
			_, err = w.app.enqueue(ctx, tx, workArgs{Action: "search", MovieID: movie.ID, Target: id.String(),
				Owner: w.app.server.OwnerName, Automatic: true}, 0)
			if err != nil {
				return err
			}
		}
		return nil
	})
}
