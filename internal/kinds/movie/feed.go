package movie

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"context"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (s *Search) PrepareFeed(ctx context.Context) (context.Context, managed.EvaluateDiscovered) {
	clientSpace := s.downloadSpace(ctx)
	ctx = s.withTorrentSpace(ctx)
	return ctx, func(ctx context.Context, tx *store.Tx, load managed.LoadDiscovered, links map[string]string) error {
		movies, err := catalogrow.MonitoredMovies(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		torrentEnabled, err := torrenttransport.Configured(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		evals := make(map[int64]*Evaluation, len(movies))
		for _, movie := range movies {
			if evals[movie.ID], err = LoadEvaluation(ctx, s.engine, tx.Catalog, movie, evaluate.RSS); err != nil {
				return err
			}
			evals[movie.ID].torrentConfigured = torrentEnabled
			if err := evals[movie.ID].loadSpace(ctx, tx.Catalog, clientSpace, s.availableBytes); err != nil {
				return err
			}
		}
		rows, err := load()
		if err != nil {
			return err
		}
		var candidates []Candidate
		for _, row := range rows {
			release := row.Release
			if row.Edges.Indexer == nil || len(row.Edges.Indexer.MovieCategories) == 0 ||
				!acquisition.MatchesCategory(release.Categories, row.Edges.Indexer.MovieCategories) {
				continue
			}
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
			candidates = append(candidates, NewCandidate(row.ReleaseKey, row.IndexerID, release, pendinggrab.SourceRss, row.DiscoveredAt))
		}
		// Automatic grab of the best accepted release per movie slot (§5.1).
		for _, movie := range movies {
			if _, err := s.Autograb(ctx, tx, movie.ID, grabdecision.SourceRss, candidates, clientSpace, time.Now()); err != nil {
				return err
			}
		}
		return nil
	}
}
