package movie

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/feedmatch"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type movieFeedOffer struct {
	row     *ent.IndexerDiscoveredRelease
	parsed  releaseparser.MovieRelease
	release acquisition.Release
	refs    []feedmatch.Ref
}

func (s *Search) PrepareFeed(ctx context.Context, rows []*ent.IndexerDiscoveredRelease, links map[string]string) (*managed.PreparedDiscovered, error) {
	ctx, engine := releaseparser.WithFeedCache(ctx, s.engine)
	var names []string
	var refs []feedmatch.Ref
	var offers []movieFeedOffer
	for _, row := range rows {
		release := row.Release
		indexer := row.Edges.Indexer
		if indexer == nil || len(indexer.MovieCategories) == 0 || !acquisition.MatchesCategory(release.Categories, indexer.MovieCategories) {
			continue
		}
		parsed, err := engine.ParseMovie(release.Title)
		if err != nil || parsed.Title == "" || parsed.Year == 0 || parsed.Attributes.Episodic || parsed.Attributes.Extra || parsed.Attributes.Obfuscated {
			continue
		}
		names = append(names, parsed.Title)
		offer := movieFeedOffer{row: row, release: release, parsed: parsed}
		for _, id := range []struct{ provider, value string }{
			{"imdb", release.Attributes["imdbid"]}, {"imdb", release.Attributes["imdb"]}, {"imdb", parsed.IMDbID}, {"tmdb", release.Attributes["tmdbid"]},
		} {
			if id.value != "" {
				offer.refs = append(offer.refs, feedmatch.Ref{Provider: id.provider, Namespace: "movie", Value: id.value})
			}
		}
		if parsed.TMDbID > 0 {
			offer.refs = append(offer.refs, feedmatch.Ref{Provider: "tmdb", Namespace: "movie", Value: strconv.Itoa(parsed.TMDbID)})
		}
		refs = append(refs, offer.refs...)
		if offer.release.Protocol == "" {
			offer.release.Protocol = managed.IndexerProtocol(indexer)
		}
		offers = append(offers, offer)
	}
	db := s.store.Catalog
	matches, err := feedmatch.Lookup(ctx, db, false, names, refs)
	if err != nil {
		return nil, err
	}
	byMovie := map[int64][]movieFeedOffer{}
	for _, offer := range offers {
		for _, id := range matches.Owners([]string{offer.parsed.Title}, offer.refs) {
			byMovie[id] = append(byMovie[id], offer)
		}
	}
	if len(byMovie) == 0 {
		return nil, nil
	}
	var ids []int64
	for id := range byMovie {
		ids = append(ids, id)
	}
	movies, err := catalogrow.Movies(ctx, db, item.IDIn(ids...))
	if err != nil {
		return nil, err
	}
	clientSpace := s.downloadSpace(ctx)
	ctx = s.withTorrentSpace(ctx)
	torrentEnabled, err := torrenttransport.Configured(ctx, db)
	if err != nil {
		return nil, err
	}
	type moviePlan struct {
		movie      *catalogrow.Movie
		candidates []Candidate
		verdicts   map[*ent.IndexerDiscoveredRelease]model.Release
	}
	var plans []moviePlan
	evaluated := 0
	for _, movie := range movies {
		if !movie.Monitored || !slices.ContainsFunc(byMovie[movie.ID], func(offer movieFeedOffer) bool { return offer.parsed.Year == movie.Year }) {
			continue
		}
		evaluated++
		eval, err := LoadEvaluation(ctx, engine, db, movie, evaluate.RSS)
		if err != nil {
			return nil, err
		}
		if err := loadFeedIdentity(ctx, db, movie, eval); err != nil {
			return nil, err
		}
		eval.torrentConfigured = torrentEnabled
		if err := eval.loadSpace(ctx, db, clientSpace, s.availableBytes); err != nil {
			return nil, err
		}
		plan := moviePlan{movie: movie, verdicts: map[*ent.IndexerDiscoveredRelease]model.Release{}}
		for _, offer := range byMovie[movie.ID] {
			row := offer.row
			release := offer.release
			verdict := eval.verdict(ctx, row.ReleaseKey, row.IndexerID, release)
			if !verdict.Matched {
				continue
			}
			plan.verdicts[row] = verdict
			release.Download = links[strconv.Itoa(row.ID)]
			plan.candidates = append(plan.candidates, NewCandidate(row.ReleaseKey, row.IndexerID, release, pendinggrab.SourceRss, row.DiscoveredAt))
		}
		if len(plan.candidates) != 0 {
			plans = append(plans, plan)
		}
	}
	return &managed.PreparedDiscovered{EvaluatedTitles: evaluated, Commit: func(_ context.Context, tx *store.Tx) error {
		verdicts := map[int]map[int]model.Release{}
		for _, plan := range plans {
			current, err := catalogrow.MovieByID(ctx, tx.Catalog, plan.movie.ID)
			if ent.IsNotFound(err) {
				continue
			}
			if err != nil {
				return err
			}
			if !current.Monitored || current.ItemSlotID != plan.movie.ItemSlotID ||
				current.Title != plan.movie.Title || current.Year != plan.movie.Year {
				continue
			}
			for row, verdict := range plan.verdicts {
				if verdicts[row.ID] == nil {
					verdicts[row.ID] = map[int]model.Release{}
				}
				verdicts[row.ID][int(current.ID)] = verdict
				if err := writeReleaseDecision(ctx, tx, current, releasedecision.SourceRss, row.IndexerID, verdict, nil); err != nil {
					return err
				}
			}
			if _, err := s.Autograb(ctx, tx, current.ID, grabdecision.SourceRss, plan.candidates, clientSpace, time.Now()); err != nil {
				return err
			}
		}
		for id, matches := range verdicts {
			if err := tx.Catalog.IndexerDiscoveredRelease.UpdateOneID(id).SetVerdicts(matches).Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	}}, nil
}

// loadFeedIdentity adds approved aliases and provider IDs for RSS and IRC.
// The commit transaction reloads them so a removed alias cannot authorize a grab.
func loadFeedIdentity(ctx context.Context, db *ent.Client, movie *catalogrow.Movie, eval *Evaluation) error {
	aliases, err := db.AltTitle.Query().Where(alttitle.ItemIDEQ(movie.ID),
		alttitle.UsageIn(alttitle.UsageParse, alttitle.UsageAll)).Select(alttitle.FieldTitle).Strings(ctx)
	if err != nil {
		return err
	}
	eval.Target.MovieAliases, eval.Target.MovieExternalIDs = aliases, movie.ExternalIds
	return nil
}
