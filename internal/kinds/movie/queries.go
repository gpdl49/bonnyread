package movie

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	importing "github.com/gpdl49/bonnyread/internal/domain/importing"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"time"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// VisitItems applies the read scope before visiting movies in catalogue order.
func VisitItems(ctx context.Context, client *ent.Client, principal access.Principal, visit func(*catalogrow.Movie, []catalogrow.MovieFile) error) error {
	filter, none, err := moviecatalog.ScopeFilter(ctx, client, access.ScopeFilter(principal, "library:read"))
	if err != nil {
		return err
	}
	var preds []predicate.Item
	if filter != nil {
		preds = append(preds, filter)
	}
	var movies []*catalogrow.Movie
	if !none {
		movies, err = catalogrow.Movies(ctx, client, preds...)
	}
	if err != nil {
		return err
	}
	for _, movie := range movies {
		files, err := catalogrow.MovieFilesOf(ctx, client, movie.ID)
		if err != nil {
			return err
		}
		if err := visit(movie, files); err != nil {
			return err
		}
	}
	return nil
}

type DownloadView struct {
	Row          *ent.Download
	Torrent      map[string]any
	PolicyClocks []map[string]any
}

// DownloadViews reads downloads under the caller's activity scope (IAM-062).
func DownloadViews(ctx context.Context, catalog *ent.Client, principal access.Principal) ([]DownloadView, error) {
	var rows []*ent.Download
	var err error
	if all, _ := access.ScopeFilter(principal, "activity:read").LibraryGroups(access.KindMovie); all {
		// TV episode downloads are listed by listTVDownloads.
		rows, err = catalog.Download.Query().Where(downloadrow.NotTVDownload()).WithTargets().Order(ent.Asc("id")).All(ctx)
	}
	if err != nil {
		return nil, err
	}
	policies, simulate, err := downloads.LoadPolicies(ctx, catalog)
	if err != nil {
		return nil, err
	}
	reasons, err := importing.LoadReasonPolicy(ctx, catalog)
	if err != nil {
		return nil, err
	}
	out := make([]DownloadView, 0, len(rows))
	for _, row := range rows {
		torrent := downloads.TorrentBody(row, policies)
		// Running policy clocks with their thresholds (DLD-061).
		subject := downloads.NZBFastPolicySubject("movie")
		if row.TorrentTarget != "" {
			subject = downloads.PolicySubject{Caps: dlclient.Caps{Protocol: dlclient.Torrent, Progress: true, SwarmCounts: true}, ClientID: downloads.PolicyClientTorrent, MediaKind: "movie"}
		}
		out = append(out, DownloadView{
			Row:          row,
			Torrent:      torrent,
			PolicyClocks: downloads.RunningPolicyClocks(row, policies, func(detail string) string { return string(reasons.DetailClass(detail)) }, simulate, subject),
		})
	}
	return out, nil
}
func (s *Search) Results(ctx context.Context, principal access.Principal, searchID, indexerID string) ([]model.Release, error) {
	if indexerID != "" && indexerID != downloads.FixtureIndexerID {
		exists, err := s.store.Catalog.Indexer.Query().Where(indexer.IDEQ(indexerID)).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, problem(404, "not_found", "Indexer not found")
		}
	}
	search, err := s.store.Catalog.Search.Get(ctx, searchID)
	if err != nil {
		return nil, notFound(err, "Search not found")
	}
	item, err := catalogrow.MovieByID(ctx, s.store.Catalog, search.ItemID)
	if err != nil {
		return nil, notFound(err, "Search not found")
	}
	if err := moviecatalog.Authorize(ctx, s.store.Catalog, principal, "library:execute:search", item); err != nil {
		return nil, err
	}
	if time.Since(search.CreatedAt) > time.Hour {
		return nil, problem(422, "search_expired", "Search results have expired")
	}
	var releases []model.Release
	if indexerID != downloads.FixtureIndexerID {
		enabled, err := torrenttransport.Configured(ctx, s.store.Catalog)
		if err != nil {
			return nil, err
		}
		releases, err = managed.ManagedSearchResults(ctx, s.store.Catalog, searchID, indexerID, enabled)
		if err != nil {
			return nil, err
		}
	}
	if indexerID == "" || indexerID == downloads.FixtureIndexerID {
		releases = append(releases, search.Releases...)
	}
	return releases, nil
}
func (s *Search) EnqueueReindex(ctx context.Context, tx *store.Tx, principal access.Principal) (*rivertype.JobRow, error) {
	movie, err := catalogrow.MonitoredMovie(ctx, tx.Catalog)
	if err != nil {
		return nil, notFound(err, "Monitor the movie before reindexing")
	}
	if err := moviecatalog.Authorize(ctx, tx.Catalog, principal, "library:execute:import", movie); err != nil {
		return nil, err
	}
	job, err := s.enqueue(ctx, tx, workflow.Args{Action: "reindex", ItemID: movie.ID, Target: movie.APIID(), Owner: s.owner()}, 0)
	if err != nil {
		return nil, err
	}
	return job, nil
}
