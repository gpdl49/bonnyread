package managed

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"net/url"
	"slices"

	"context"
	"errors"
	"strconv"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerdiscoveredrelease"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type IndexerDispatchArgs struct{}

func (IndexerDispatchArgs) Kind() string { return "indexer_dispatch" }

type IndexerEvaluateArgs struct {
	IDs []int `json:"ids"`
	// Links carries payload URLs by discovered release ID for evaluation
	// and holds. The discovery audit rows stay link-free (EVL-093).
	Links      map[string]string `json:"links,omitempty"`
	GapIndexer string            `json:"gapIndexer,omitempty"`
	GapAt      time.Time         `json:"gapAt,omitzero"`
}

func (IndexerEvaluateArgs) Kind() string { return "indexer_evaluate_rss" }

type IndexerAutomaticArgs struct{}

func (IndexerAutomaticArgs) Kind() string { return "indexer_automatic_search" }

func IndexerPendingUnique() river.UniqueOpts {
	return river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
		rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}}
}

type indexerDispatchWorker struct {
	river.WorkerDefaults[IndexerDispatchArgs]
	app *Service
}

func (w *indexerDispatchWorker) Work(ctx context.Context, job *river.Job[IndexerDispatchArgs]) error {
	fence, err := w.app.store.Claim(ctx, "indexer:rss-dispatch", job.JobRow)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		// RSS polls come from the platform scheduler (rss:indexer:<id>);
		// this job only expires indexer records.
		now := time.Now().UTC()
		if _, err := tx.Catalog.IndexerDiscoveredRelease.Delete().Where(
			indexerdiscoveredrelease.DiscoveredAtLT(now.Add(-14 * 24 * time.Hour))).Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.Catalog.IndexerSearch.Delete().Where(indexersearch.ExpiresAtLTE(now)).Exec(ctx); err != nil {
			return err
		}
		return nil
	})
}

type indexerRSSWorker struct {
	river.WorkerDefaults[IndexerRSSArgs]
	app *Service
}

func (w *indexerRSSWorker) Work(ctx context.Context, job *river.Job[IndexerRSSArgs]) error {
	row, err := w.app.store.Catalog.Indexer.Query().Where(indexer.IDEQ(job.Args.ID)).WithState().Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil || !row.EnableRss || len(row.MovieCategories) == 0 && len(acquisition.TVCategories(row)) == 0 {
		return err
	}
	state := row.Edges.State
	if state == nil || IndexerFacetBlocked(state.Facets["rss"], time.Now()) {
		return nil
	}
	fence, err := w.app.store.Claim(ctx, "indexer:rss:"+row.ID, job.JobRow)
	if err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 24*time.Second)
	defer cancel()
	releases, gap, pollErr := w.app.PollIndexerRSS(probeCtx, row)
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		if err := CurrentIndexer(ctx, tx.Catalog, row); errors.Is(err, ErrIndexerChanged) {
			return nil
		} else if err != nil {
			return err
		}
		if err := w.app.RecordIndexerOutcome(ctx, tx, state.ID, "rss", pollErr); err != nil {
			return err
		}
		if pollErr != nil {
			return nil
		}
		return w.app.storeIndexerRSS(ctx, tx, row, releases, gap)
	})
}

func (app *Service) PollIndexerRSS(ctx context.Context, row *ent.Indexer) ([]acquisition.Release, bool, error) {
	caps, err := app.IndexerCaps(ctx, row, "rss", false)
	if err != nil {
		return nil, false, err
	}
	client, err := app.OutboundIndexer(ctx, row, "rss")
	if err != nil {
		return nil, false, err
	}
	defer client.CloseIdleConnections()
	categories := acquisition.ExpandCategories(append(slices.Clone(row.MovieCategories), acquisition.TVCategories(row)...), caps)
	state := row.Edges.State
	reached, capped := false, false
	cutoff := time.Now().Add(-24 * time.Hour)
	releases, exhausted, err := app.IndexerPages(ctx, row, client, "rss", caps, acquisition.RecentQuery(categories), categories,
		func(release acquisition.Release) bool {
			reached = release.Key == state.RssGUID || (state.RssPublishedAt != nil &&
				!release.PublishedAt.IsZero() && release.PublishedAt.Before(*state.RssPublishedAt))
			capped = !release.PublishedAt.IsZero() && release.PublishedAt.Before(cutoff)
			return reached || capped
		})
	gap := !reached && state.RssGUID != "" && (!exhausted || capped)
	return releases, gap, err
}

func (app *Service) storeIndexerRSS(ctx context.Context, tx *store.Tx, row *ent.Indexer, releases []acquisition.Release, gap bool) error {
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
		release.Key = RSSReleaseKey(row, release)
		key := ManagedResultID(row.ID, release.Key)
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
		if link != "" {
			links[strconv.Itoa(saved.ID)] = link
		}
	}
	newGap := gap && !state.RssGap
	if len(ids) > 0 || newGap {
		args := IndexerEvaluateArgs{IDs: ids, Links: links}
		if newGap {
			args.GapIndexer, args.GapAt = row.ID, app.clock()
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, nil); err != nil {
			return err
		}
	}
	if newGap {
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
	river.WorkerDefaults[IndexerEvaluateArgs]
	app     *Service
	prepare []PrepareDiscovered
}

func (w *indexerEvaluateWorker) Work(ctx context.Context, job *river.Job[IndexerEvaluateArgs]) error {
	rows, err := w.app.store.Catalog.IndexerDiscoveredRelease.Query().
		Where(indexerdiscoveredrelease.IDIn(job.Args.IDs...)).WithIndexer().All(ctx)
	if err != nil || len(rows) == 0 && job.Args.GapIndexer == "" {
		return err
	}
	fence, err := w.app.store.Claim(ctx, "indexer:rss-evaluate", job.JobRow)
	if err != nil {
		return err
	}
	commits := make([]CommitDiscovered, 0, len(w.prepare))
	for _, prepare := range w.prepare {
		prepared, err := prepare(ctx, rows, job.Args.Links)
		if err != nil {
			return err
		}
		if prepared != nil && prepared.Commit != nil {
			commits = append(commits, prepared.Commit)
		}
	}
	if job.Args.GapIndexer != "" {
		if err := w.app.queueRSSCatchup(ctx, fence, job); err != nil {
			return err
		}
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		for _, commit := range commits {
			if err := commit(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	})
}

type indexerAutomaticWorker struct {
	river.WorkerDefaults[IndexerAutomaticArgs]
}

// Work completes a job left from before the backlog rules replaced the
// 15-minute automatic search (DLD-113): the search queue now decides when a
// movie is searched.
func (w *indexerAutomaticWorker) Work(context.Context, *river.Job[IndexerAutomaticArgs]) error {
	return nil
}

func (app *Service) IndexerPages(ctx context.Context, row *ent.Indexer, client acquisition.IndexerDriver, purpose string,
	caps acquisition.Caps, query url.Values, categories []int, stop func(acquisition.Release) bool) ([]acquisition.Release, bool, error) {
	if row.Driver == indexer.DriverNewznab || row.Driver == indexer.DriverTorznab {
		query = acquisition.SupportedIndexerQuery(caps, row.SearchParameters, query)
	}
	var releases []acquisition.Release
	seen := map[string]bool{}
	pageSize := caps.MaxPage
	if pageSize <= 0 {
		pageSize = acquisition.DefaultIndexerPageSize
	}
	for pageNumber, offset := 0, 0; pageNumber < maxIndexerPages && offset < MaxIndexerResults; pageNumber++ {
		limit := min(pageSize, MaxIndexerResults-offset)
		fetch := func() (acquisition.Page, error) {
			var page acquisition.Page
			err := app.IndexerRequest(ctx, row, purpose, func() error {
				var err error
				page, err = client.Query(ctx, query, offset, limit)
				return err
			})
			return page, err
		}
		var page acquisition.Page
		var err error
		if purpose == "rss" {
			page, err = fetch()
		} else {
			now := app.clock()
			page, err = app.QueryMemo(ctx, row, query, offset, limit, now, fetch)
		}
		if err != nil {
			return releases, false, err
		}
		newKeys := 0
		for _, release := range page.Releases[:min(len(page.Releases), limit)] {
			if stop != nil && stop(release) {
				return releases, true, nil
			}
			if seen[release.Key] {
				continue
			}
			seen[release.Key] = true
			newKeys++
			if !acquisition.MatchesCategory(release.Categories, categories) {
				continue
			}
			release.Protocol = IndexerProtocol(row)
			release.Priority = row.Priority
			release = WithEvaluationIndexer(release, row)
			if release.Protocol != model.ProtocolTorrent && qbittorrent.Magnet(release.Download) {
				release.Download = ""
			}
			releases = append(releases, release)
		}
		offset += min(page.Count, limit)
		if page.Count == 0 || (page.Total != nil && offset >= *page.Total) {
			return releases, true, nil
		}
		if newKeys == 0 {
			// A repeated page did not establish that RSS reached its cursor.
			return releases, false, nil
		}
		if page.Total == nil && page.Count < limit {
			return releases, true, nil
		}
	}
	return releases, false, nil
}

func ManagedResultID(id, key string) string {
	return "managed:" + id + ":" + key
}

const MaxIndexerResults = 1000
const maxIndexerPages = 20

type CommitDiscovered func(context.Context, *store.Tx) error
type PreparedDiscovered struct {
	Commit          CommitDiscovered
	EvaluatedTitles int
}
type PrepareDiscovered func(context.Context, []*ent.IndexerDiscoveredRelease, map[string]string) (*PreparedDiscovered, error)

func (app *Service) DispatchWorker() river.Worker[IndexerDispatchArgs] {
	return &indexerDispatchWorker{app: app}
}

func (app *Service) RSSWorker() river.Worker[IndexerRSSArgs] {
	return &indexerRSSWorker{app: app}
}

func (app *Service) EvaluateWorker(prepare ...PrepareDiscovered) river.Worker[IndexerEvaluateArgs] {
	return &indexerEvaluateWorker{app: app, prepare: prepare}
}

func (*Service) AutomaticWorker() river.Worker[IndexerAutomaticArgs] {
	return &indexerAutomaticWorker{}
}

func (app *Service) RegisterIndexerJobs(r *registry.Registrar, prepare ...PrepareDiscovered) error {
	dispatch, rss, automatic := IndexerDispatchKind(), IndexerRSSKind(), IndexerAutomaticKind()
	return errors.Join(
		registry.Job(r, app.DispatchWorker(), registry.JobOptions{Schedule: &dispatch}),
		registry.Job(r, app.RSSWorker(), registry.JobOptions{Schedule: &rss}),
		app.RegisterCaps(r),
		registry.Job(r, app.EvaluateWorker(prepare...), registry.JobOptions{}),
		registry.Job(r, app.AutomaticWorker(), registry.JobOptions{Schedule: &automatic}),
	)
}

func IndexerDispatchKind() schedule.Kind {
	return schedule.Kind{Name: IndexerDispatchArgs{}.Kind(), UniqueOpts: IndexerPendingUnique()}
}

func IndexerRSSKind() schedule.Kind {
	return schedule.Kind{Name: IndexerRSSArgs{}.Kind(), MinInterval: 10 * time.Minute}
}

func IndexerAutomaticKind() schedule.Kind {
	return schedule.Kind{Name: IndexerAutomaticArgs{}.Kind(), UniqueOpts: IndexerPendingUnique()}
}

func DispatchSchedule() schedule.Def {
	return schedule.Def{Key: "system:indexer.dispatch", Kind: IndexerDispatchArgs{}.Kind(), SpecKind: schedule.Interval,
		Spec: time.Minute.String(), Overlap: schedule.Skip, RunOnStart: true}
}

func (app *Service) ReconcileRSSSchedules(ctx context.Context, tx *store.Tx) error {
	rows, err := tx.Catalog.Indexer.Query().All(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := app.SyncIndexerSchedule(ctx, tx, row); err != nil {
			return err
		}
	}
	return nil
}
