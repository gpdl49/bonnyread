package tv

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/feedmatch"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/titlekey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

type tvFeedOffer struct {
	row        *ent.Indexer
	discovered *ent.IndexerDiscoveredRelease
	year       int
	candidate  Candidate
	names      []string
	refs       []feedmatch.Ref
	season     int
}

// PrepareFeed identifies the monitored season and evaluates its offers on the
// read side. Autograb checks the matched offers again under the slot locks.
func (s *Search) PrepareFeed(ctx context.Context, rows []*ent.IndexerDiscoveredRelease, links map[string]string) (*managed.PreparedDiscovered, error) {
	ctx, engine := releaseparser.WithFeedCache(WithAutomaticEvaluation(ctx), s.engine)
	var names []string
	var refs []feedmatch.Ref
	var offers []tvFeedOffer
	for _, row := range rows {
		indexer := row.Edges.Indexer
		release := row.Release
		release.Download = links[strconv.Itoa(row.ID)]
		if indexer == nil || !indexer.EnableRss || release.Download == "" || release.Attributes[irc.AttrOrigin] == irc.OriginIRC {
			continue
		}
		scope := acquisition.TVCategories(indexer)
		if len(scope) == 0 || !acquisition.MatchesCategory(release.Categories, scope) {
			continue
		}
		facts, err := engine.ParseTVRelease(release.Title)
		parsed := facts.Structure
		// Daily series use their air date and will have their own matcher.
		if err != nil || parsed.AirDate != "" || len(parsed.Seasons) != 1 ||
			(len(parsed.Episodes) == 0 && !parsed.FullSeason) ||
			(parsed.Seasons[0] == 0 && (len(parsed.Episodes) != 1 || parsed.Episodes[0] <= 0)) {
			continue
		}
		if release.Protocol == "" {
			release.Protocol = managed.IndexerProtocol(indexer)
		}
		offer := tvFeedOffer{row: indexer, discovered: row, year: parsed.Year, season: parsed.Seasons[0], names: append([]string{parsed.Title}, parsed.AllTitles...),
			candidate: NewCandidate(row.ReleaseKey, row.IndexerID, release, pendinggrab.SourceRss, row.DiscoveredAt)}
		for _, name := range offer.names {
			base, year := titlekey.SplitSeriesYear(name)
			if year != 0 {
				offer.names = append(offer.names, base)
				if offer.year == 0 {
					offer.year = year
				}
			}
		}
		for _, provider := range []struct{ id, namespace string }{{"tvdb", "series"}, {"tmdb", "tv"}, {"imdb", "series"}} {
			for _, id := range acquisition.ReleaseIDs(release.Attributes, provider.id) {
				offer.refs = append(offer.refs, feedmatch.Ref{Provider: provider.id, Namespace: provider.namespace, Value: id})
			}
		}
		names = append(names, offer.names...)
		refs = append(refs, offer.refs...)
		offers = append(offers, offer)
	}
	catalog := s.db.Catalog
	matches, err := feedmatch.Lookup(ctx, catalog, true, names, refs)
	if err != nil {
		return nil, err
	}
	type seriesSeason struct {
		series int64
		number int
	}
	var order []seriesSeason
	batches := map[seriesSeason][]tvFeedOffer{}
	var ambiguous []*ent.IndexerDiscoveredRelease
	for _, offer := range offers {
		id, conflict := matches.Owner(offer.names, offer.refs, offer.year)
		if conflict {
			ambiguous = append(ambiguous, offer.discovered)
		}
		if id == 0 {
			continue
		}
		key := seriesSeason{id, offer.season}
		if _, exists := batches[key]; !exists {
			order = append(order, key)
		}
		batches[key] = append(batches[key], offer)
	}
	type seasonPlan struct {
		placement, season int64
		candidates        []Candidate
	}
	var plans []seasonPlan
	evaluated := map[int64]bool{}
	now := time.Now().UTC()
	for _, key := range order {
		seasons, err := catalog.Entity.Query().Where(entity.ParentIDEQ(key.series), entity.NumberEQ(key.number),
			entity.KindEQ(entity.KindSeason), entity.CatalogStateEQ(entity.CatalogStateComplete)).IDs(ctx)
		if err != nil {
			return nil, err
		}
		if len(seasons) != 1 {
			continue
		}
		placements, err := catalog.TitleSlot.Query().Where(titleslot.MonitoredEQ(true),
			titleslot.HasTitleWith(title.EntityIDEQ(key.series), title.SeriesTypeEQ(title.SeriesTypeStandard))).
			Order(titleslot.ByID()).IDs(ctx)
		if err != nil {
			return nil, err
		}
		for _, placement := range placements {
			snapshot, err := s.ReadSeasonEvaluation(ctx, catalog, placement, seasons[0], now, "")
			var refusal *Problem
			if errors.As(err, &refusal) {
				continue
			}
			if err != nil {
				return nil, err
			}
			evaluated[key.series] = true
			snapshot.options = tvOptions(snapshot.options, pendinggrab.SourceRss, now)
			plan := seasonPlan{placement: placement, season: seasons[0]}
			for _, offer := range batches[key] {
				if snapshot.Evaluate(ctx, offer.row, offer.candidate.Release).Matched {
					plan.candidates = append(plan.candidates, offer.candidate)
				}
			}
			if len(plan.candidates) > 0 {
				plans = append(plans, plan)
			}
		}
	}
	return &managed.PreparedDiscovered{EvaluatedTitles: len(evaluated), Commit: func(_ context.Context, tx *store.Tx) error {
		for _, plan := range plans {
			if _, err := s.Autograb(ctx, tx, plan.placement, plan.season, grabdecision.SourceRss, plan.candidates, time.Now()); err != nil {
				return err
			}
		}
		return feedmatch.RecordAmbiguous(ctx, tx.Catalog, ambiguous)
	}}, nil
}
