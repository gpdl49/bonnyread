package movie

import (
	"net/url"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
)

func movieCriteria(movie *catalogrow.Movie) acquisition.Movie {
	criteria := acquisition.Movie{ID: movie.MetadataID, Title: movie.Title, Year: movie.Year, ExternalIDs: movie.ExternalIds}
	if id, ok := strings.CutPrefix(movie.MetadataID, "library:"); ok && len(criteria.ExternalIDs) == 0 {
		criteria.ExternalIDs = []string{id}
	}
	return criteria
}

func (work attempt) searchManaged(ctx context.Context, movie *catalogrow.Movie, rows []*ent.Indexer) error {
	search, complete, err := managed.LoadSearch(ctx, work.app.store.Catalog, work.job.Args.Target)
	if err != nil {
		return err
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
	eval.torrentConfigured, err = torrenttransport.Configured(ctx, work.app.store.Catalog)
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
		if metadata, err := work.app.managed.LegacyIndexer().Metadata(ctx, movie.MetadataID); err == nil {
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
	var candidates []grabCandidate
	err = managed.CollectSearch(ctx, rows, complete,
		func(ctx context.Context, row *ent.Indexer) managed.SearchResult[grabCandidate] {
			return work.app.searchMovieIndexer(ctx, row, criteria, eval, purpose)
		},
		func(ctx context.Context, result managed.SearchResult[grabCandidate]) error {
			return work.app.store.Transact(ctx, func(tx *store.Tx) error {
				if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
					return err
				}
				if err := managed.RecordSearch(ctx, tx, search, &result, work.app.managed); err != nil {
					return err
				}
				if err := writeReleaseDecisions(ctx, tx, movie, releasedecision.SourceSearch, result.Row.ID, result.Releases); err != nil {
					return err
				}
				if managed.AutomaticPurpose(purpose) {
					candidates = append(candidates, result.Offers...)
					return nil
				}
				return managed.PublishSearchResult(ctx, tx, search.ID, result.Row.ID, work.job.Args.Requester, result.Outcome)
			})
		},
	)
	if err != nil {
		return err
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		if err := tx.Catalog.Search.UpdateOneID(search.ID).SetState("succeeded").Exec(ctx); err != nil {
			return err
		}
		if !work.job.Args.Automatic {
			return managed.SearchCompleted(ctx, tx, search.ID, "searched")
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
		return managed.SearchCompleted(ctx, tx, search.ID, "searched", grabbed...)
	})
}

// searchMovieIndexer owns the movie query plan and offer ranking until R8.
func (app *App) searchMovieIndexer(ctx context.Context, row *ent.Indexer, criteria acquisition.Movie, eval *movieEvaluation, purpose string) managed.SearchResult[grabCandidate] {
	return managed.SearchIndexer(ctx, app.managed, row, purpose, row.MovieCategories,
		func(caps acquisition.Caps, categories []int) []url.Values {
			return acquisition.MovieQueries(criteria, caps, row.SearchParameters, categories)
		},
		"unsupported_movie_search",
		func(ctx context.Context, release acquisition.Release, result *managed.SearchResult[grabCandidate]) {
			if managed.AutomaticPurpose(purpose) && (release.Title == "" || release.Size <= 0 || len(release.Categories) == 0) {
				return
			}
			id := managed.ManagedResultID(row.ID, release.Key)
			result.Releases = append(result.Releases, eval.searchVerdict(ctx, id, row.ID, release))
			if managed.AutomaticPurpose(purpose) {
				result.Offers = append(result.Offers, newGrabCandidate(id, row.ID, release, pendinggrab.SourceAutomatic, time.Now()))
			}
		},
	)
}
