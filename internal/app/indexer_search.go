package app

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var errTorrentClientUnavailable = errors.New("torrent download client unavailable")

const (
	indexerSearchTTL  = time.Hour
	maxIndexerResults = 1000
)

func (app *App) indexerCaps(ctx context.Context, row *ent.Indexer, purpose string, force bool) (acquisition.Caps, error) {
	state, err := indexerState(ctx, app.store.Catalog, row.ID)
	if err != nil {
		return acquisition.Caps{}, err
	}
	if !force && state.CapsFetchedAt != nil && time.Since(*state.CapsFetchedAt) < 24*time.Hour {
		return state.Caps, nil
	}
	client, err := app.outboundIndexer(ctx, row, purpose)
	if err != nil {
		return acquisition.Caps{}, err
	}
	defer client.CloseIdleConnections()
	var caps acquisition.Caps
	probeErr := app.indexerRequest(ctx, row, purpose, func() error {
		var err error
		caps, err = client.Capabilities(ctx)
		return err
	})
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := currentIndexer(ctx, tx.Catalog, row); err != nil {
			return err
		}
		if probeErr == nil {
			update := tx.Catalog.IndexerState.UpdateOneID(state.ID).SetCaps(caps).SetCapsFetchedAt(time.Now().UTC())
			if force {
				// An explicit connection test can recover facets disabled by credentials.
				// Budget and transport cooldown are enforced independently.
				update.SetFacets(map[string]acquisition.FacetState{})
			}
			if err := update.Exec(ctx); err != nil {
				return err
			}
		}
		return app.recordIndexerOutcome(ctx, tx, state.ID, "api", probeErr)
	})
	if err != nil {
		return acquisition.Caps{}, err
	}
	return caps, probeErr
}

func movieCriteria(movie *store.Movie) acquisition.Movie {
	criteria := acquisition.Movie{ID: movie.MetadataID, Title: movie.Title, Year: movie.Year, ExternalIDs: movie.ExternalIds}
	if id, ok := strings.CutPrefix(movie.MetadataID, "library:"); ok && len(criteria.ExternalIDs) == 0 {
		criteria.ExternalIDs = []string{id}
	}
	return criteria
}

type indexerSearchResult struct {
	row      *ent.Indexer
	releases []model.Release
	outcome  acquisition.Outcome
	err      error
	// candidates are the automatic search's releases for automatic grab.
	candidates []grabCandidate
}

func (work attempt) searchManaged(ctx context.Context, movie *store.Movie, rows []*ent.Indexer) error {
	search, err := work.app.store.Catalog.Search.Get(ctx, work.job.Args.Target)
	if err != nil {
		return err
	}
	prior, err := work.app.store.Catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(search.ID)).All(ctx)
	if err != nil {
		return err
	}
	complete := make(map[string]bool, len(prior))
	for _, item := range prior {
		complete[item.IndexerID] = true
	}
	mode := evaluate.Interactive
	if work.job.Args.Automatic {
		mode = evaluate.Automatic
	}
	eval, err := loadMovieEvaluation(ctx, work.app.releaseParser, work.app.store.Catalog, movie, mode)
	if err != nil {
		return err
	}
	clientSpace := work.app.downloadSpace(ctx)
	ctx = work.app.withTorrentSpace(ctx)
	eval.torrentConfigured, err = torrentConfigured(ctx, work.app.store.Catalog)
	if err != nil {
		return err
	}
	if err := eval.loadSpace(ctx, work.app.store.Catalog, clientSpace); err != nil {
		return err
	}
	criteria := movieCriteria(movie)
	if len(criteria.ExternalIDs) == 0 {
		// First-live rows store the fixture catalog key. Resolve it to the
		// external IDs advertised by that catalog before planning the queries.
		if metadata, err := work.app.acquisition.Metadata(ctx, movie.MetadataID); err == nil {
			criteria.ExternalIDs = metadata.ExternalIDs
		}
	}
	purpose := "interactive"
	switch {
	case work.job.Args.Automatic && work.job.Args.Backlog:
		// A backlog search spends the backlog budget class (DLD-117, ACQ-066).
		purpose = "backlog"
	case work.job.Args.Automatic:
		purpose = "automatic"
	}
	results := make(chan indexerSearchResult, len(rows))
	pending := 0
	for _, row := range rows {
		if complete[row.ID] {
			continue
		}
		pending++
		go func() {
			probeCtx, cancel := context.WithTimeout(ctx, 24*time.Second)
			defer cancel()
			results <- work.app.searchIndexer(probeCtx, row, criteria, eval, purpose)
		}()
	}
	var firstErr error
	var candidates []grabCandidate
	for range pending {
		result := <-results
		if ctx.Err() != nil || firstErr != nil {
			continue
		}
		firstErr = work.app.store.Transact(ctx, func(tx *store.Tx) error {
			if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
				return err
			}
			if err := currentIndexer(ctx, tx.Catalog, result.row); errors.Is(err, errIndexerChanged) {
				result.releases, result.candidates = []model.Release{}, nil
				result.outcome = acquisition.Outcome{Outcome: "skipped", Reason: "settings_changed"}
				result.err = nil
			} else if err != nil {
				return err
			}
			state, err := indexerState(ctx, tx.Catalog, result.row.ID)
			if err != nil && !ent.IsNotFound(err) {
				return err
			}
			if state != nil {
				if result.outcome.Outcome != "skipped" {
					if err := work.app.recordIndexerOutcome(ctx, tx, state.ID, "search", result.err); err != nil {
						return err
					}
				}
				if err := tx.Catalog.IndexerSearch.Create().SetSearchID(search.ID).SetIndexerID(result.row.ID).
					SetExpiresAt(search.CreatedAt.Add(indexerSearchTTL)).SetReleases(result.releases).
					SetOutcome(result.outcome).Exec(ctx); err != nil {
					return err
				}
			}
			if err := writeReleaseDecisions(ctx, tx, movie, releasedecision.SourceSearch, result.row.ID, result.releases); err != nil {
				return err
			}
			if automaticPurpose(purpose) {
				candidates = append(candidates, result.candidates...)
				return nil
			}
			payload := struct {
				Type      string `json:"type"`
				SearchID  string `json:"searchId"`
				IndexerID string `json:"indexerId"`
				UserID    string `json:"_userId,omitempty"`
				acquisition.Outcome
			}{"search.indexer_completed", search.ID, result.row.ID, work.job.Args.Requester, result.outcome}
			return tx.Publish(ctx, "searches", "search.indexer_completed", payload)
		})
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if firstErr != nil {
		return firstErr
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		if err := tx.Catalog.Search.UpdateOneID(search.ID).SetState("succeeded").Exec(ctx); err != nil {
			return err
		}
		if !work.job.Args.Automatic {
			return searchCompleted(ctx, tx, search.ID, "searched")
		}
		// Automatic grab of the best accepted release (§5.1). Indexers
		// searched by an earlier attempt of this job are not offered again.
		grab, err := work.app.autograb(ctx, tx, movie.ID, grabdecision.SourceAutomatic, candidates, clientSpace, time.Now())
		if err != nil {
			return err
		}
		var grabbed []string
		if grab.Grabbed != nil {
			grabbed = append(grabbed, grab.Grabbed.ID)
		}
		return searchCompleted(ctx, tx, search.ID, "searched", grabbed...)
	})
}

func (app *App) searchIndexer(ctx context.Context, row *ent.Indexer, criteria acquisition.Movie, eval *movieEvaluation, purpose string) indexerSearchResult {
	result := indexerSearchResult{row: row, releases: []model.Release{}}
	if (purpose == "interactive" && !row.EnableInteractiveSearch) ||
		(automaticPurpose(purpose) && !row.EnableAutoSearch) || len(row.MovieCategories) == 0 {
		result.outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_or_scope_disabled"}
		return result
	}
	state := row.Edges.State
	if state != nil && indexerFacetBlocked(state.Facets["search"], time.Now()) {
		result.outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_unavailable",
			Class: state.Facets["search"].Class, RetryAt: state.Facets["search"].Until}
		return result
	}
	caps, err := app.indexerCaps(ctx, row, purpose, false)
	if err != nil {
		result.outcome, result.err = indexerOutcome(err, 0), err
		return result
	}
	client, err := app.outboundIndexer(ctx, row, purpose)
	if err != nil {
		result.outcome, result.err = indexerOutcome(err, 0), err
		return result
	}
	defer client.CloseIdleConnections()
	categories := acquisition.ExpandCategories(row.MovieCategories, caps)
	queries := acquisition.MovieQueries(criteria, caps, row.SearchParameters, categories)
	if len(queries) == 0 {
		result.outcome = acquisition.Outcome{Outcome: "skipped", Reason: "unsupported_movie_search"}
		return result
	}
	for _, query := range queries {
		releases, _, err := app.indexerPages(ctx, row, client, purpose, caps, query, categories, nil)
		for _, release := range releases {
			if automaticPurpose(purpose) && (release.Title == "" || release.Size <= 0 || len(release.Categories) == 0) {
				continue
			}
			result.releases = append(result.releases, eval.searchVerdict(ctx, managedResultID(row.ID, release.Key), row.ID, release))
			if automaticPurpose(purpose) {
				result.candidates = append(result.candidates, newGrabCandidate(managedResultID(row.ID, release.Key), row.ID,
					release, pendinggrab.SourceAutomatic, time.Now()))
			}
		}
		if err != nil || len(result.releases) > 0 {
			result.outcome, result.err = indexerOutcome(err, len(result.releases)), err
			return result
		}
	}
	result.outcome = indexerOutcome(nil, 0)
	return result
}

func (app *App) indexerPages(ctx context.Context, row *ent.Indexer, client acquisition.IndexerDriver, purpose string,
	caps acquisition.Caps, query url.Values, categories []int, stop func(acquisition.Release) bool) ([]acquisition.Release, bool, error) {
	var releases []acquisition.Release
	seen := map[string]bool{}
	for offset := 0; offset < maxIndexerResults; {
		limit := min(caps.MaxPage, maxIndexerResults-offset)
		fetch := func() (acquisition.Page, error) {
			var page acquisition.Page
			err := app.indexerRequest(ctx, row, purpose, func() error {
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
			now := time.Now()
			if app.now != nil {
				now = app.now()
			}
			page, err = app.queryMemo.do(ctx, indexerQueryKey(row, query, offset, limit), now, fetch)
		}
		if err != nil {
			return releases, false, err
		}
		for _, release := range page.Releases[:min(len(page.Releases), limit)] {
			if stop != nil && stop(release) {
				return releases, true, nil
			}
			if seen[release.Key] || !acquisition.MatchesCategory(release.Categories, categories) {
				continue
			}
			seen[release.Key] = true
			release.Protocol = indexerProtocol(row)
			release.Priority = row.Priority
			if release.Protocol != model.ProtocolTorrent && qbittorrent.Magnet(release.Download) {
				release.Download = ""
			}
			releases = append(releases, release)
		}
		offset += page.Count
		if page.Count < limit || (page.Total != nil && offset >= *page.Total) {
			return releases, offset < maxIndexerResults, nil
		}
	}
	return releases, false, nil
}

// automaticPurpose reports a search that grabs on its own: an automatic or
// a backlog search. The two differ only in the budget class they spend.
func automaticPurpose(purpose string) bool { return purpose == "automatic" || purpose == "backlog" }

func indexerOutcome(err error, count int) acquisition.Outcome {
	outcome := acquisition.Outcome{Outcome: "ok", Count: count}
	if err != nil {
		outcome.Outcome = "error"
		outcome.Class = "transient"
		var upstream *acquisition.RequestError
		if errors.As(err, &upstream) {
			outcome.Class, outcome.RetryAt = upstream.Class, upstream.RetryAt
			if upstream.Class == "budget_denied" {
				outcome.Outcome = "budget_denied"
			}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			outcome.Class = "timeout"
		}
	}
	return outcome
}

func managedResultID(id, key string) string {
	return "managed:" + id + ":" + key
}

func managedResultIndexer(resultID string) string {
	raw, ok := strings.CutPrefix(resultID, "managed:")
	id, hash, found := strings.Cut(raw, ":")
	if !ok || !found || len(hash) != 64 {
		return ""
	}
	if _, err := uuid.Parse(id); err != nil {
		return ""
	}
	return id
}

func managedSearchResults(ctx context.Context, catalog *ent.Client, searchID, indexerID string, torrentConfigured ...bool) ([]model.Release, error) {
	return managedSearchResultsAt(ctx, catalog, searchID, indexerID, time.Now(), torrentConfigured...)
}

func managedSearchResultsAt(ctx context.Context, catalog *ent.Client, searchID, indexerID string, now time.Time, torrentConfigured ...bool) ([]model.Release, error) {
	query := catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(searchID), indexersearch.ExpiresAtGT(now))
	if indexerID != "" {
		query.Where(indexersearch.IndexerIDEQ(indexerID))
	}
	rows, err := query.WithIndexer().All(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(left, right *ent.IndexerSearch) int {
		if left.Edges.Indexer != nil && right.Edges.Indexer != nil && left.Edges.Indexer.Priority != right.Edges.Indexer.Priority {
			return left.Edges.Indexer.Priority - right.Edges.Indexer.Priority
		}
		return strings.Compare(left.IndexerID, right.IndexerID)
	})
	var releases []model.Release
	for _, row := range rows {
		if row.Edges.Indexer == nil {
			continue
		}
		for _, release := range row.Releases {
			// Legacy search JSON can carry the torrent verdict reason without a protocol.
			if release.Protocol == model.ProtocolTorrent || row.Edges.Indexer.Driver == indexer.DriverTorznab ||
				slices.Contains(release.Reasons, acquisition.TorrentClientUnavailable) {
				release.Protocol = model.ProtocolTorrent
				if len(torrentConfigured) == 0 || !torrentConfigured[0] {
					acquisition.RejectTorrent(&release)
				}
			} else if release.Protocol == "" {
				release.Protocol = model.ProtocolUsenet
			}
			releases = append(releases, release)
		}
	}
	return releases, nil
}

func (app *App) fetchIndexerNZB(ctx context.Context, download *ent.Download) ([]byte, error) {
	if managedResultIndexer(download.ReleaseID) == "" {
		return app.acquisition.Fetch(ctx, download.NzbURL)
	}
	return app.fetchManagedPayload(ctx, download, false)
}

func (app *App) fetchManagedPayload(ctx context.Context, download *ent.Download, torrent bool) ([]byte, error) {
	id := managedResultIndexer(download.ReleaseID)
	row, err := readIndexer(ctx, app.store.Catalog, id)
	if err != nil {
		return nil, err
	}
	return app.fetchIndexerPayload(ctx, row, download.NzbURL, torrent)
}

func (app *App) fetchIndexerPayload(ctx context.Context, row *ent.Indexer, rawURL string, torrent bool) ([]byte, error) {
	if torrent != (indexerProtocol(row) == model.ProtocolTorrent) {
		return nil, errTorrentClientUnavailable
	}
	facet := row.Edges.State.Facets["grab"]
	if indexerFacetBlocked(facet, time.Now()) {
		return nil, &acquisition.RequestError{Class: facet.Class, RetryAt: facet.Until}
	}
	client, err := app.outboundIndexer(ctx, row, "grab")
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()
	var data []byte
	fetchErr := app.indexerRequest(ctx, row, "grab", func() error {
		var err error
		if torrent {
			data, err = client.FetchTorrent(ctx, rawURL)
		} else {
			data, err = client.FetchNZB(ctx, rawURL)
		}
		return err
	})
	if err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := currentIndexer(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return app.recordIndexerOutcome(ctx, tx, row.Edges.State.ID, "grab", fetchErr)
	}); err != nil {
		return nil, err
	}
	return data, fetchErr
}
